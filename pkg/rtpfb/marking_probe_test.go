// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

package rtpfb

import (
	"io"
	"testing"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/stretchr/testify/require"
)

func TestMarkingProbeInvalid(t *testing.T) {
	for _, tc := range []struct {
		dscp uint8
		ecn  rtcp.ECN
	}{{0, rtcp.ECNNonECT}, {64, rtcp.ECNNonECT}, {0, rtcp.ECNCE}, {0, 4}, {34, rtcp.ECNECT0}} {
		_, err := NewMarkingProbe(tc.dscp, tc.ecn)
		require.ErrorIs(t, err, errInvalidMarking)
	}

	var zero MarkingProbe
	require.ErrorIs(t, zero.Send(rtp.Header{}, nil), errInvalidMarking)
}

func TestMarkingProbeCCFB(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		dscp                   uint8
		ecn, received, control rtcp.ECN
		want                   ProbeResult
	}{
		{"DSCP", 34, 0, 0, 0, ProbeDelivered},
		{"ECT0", 0, rtcp.ECNECT0, rtcp.ECNECT0, 0, ProbeDelivered},
		{"ECT1", 0, rtcp.ECNECT1, rtcp.ECNECT1, 0, ProbeDelivered},
		{"congestion", 0, rtcp.ECNECT1, rtcp.ECNCE, 0, ProbeDelivered},
		{"cleared", 0, rtcp.ECNECT0, 0, 0, ProbeECNMismatch},
		{"changed", 0, rtcp.ECNECT1, rtcp.ECNECT0, 0, ProbeECNMismatch},
		{"marked control", 0, rtcp.ECNECT0, rtcp.ECNECT0, rtcp.ECNECT0, ProbeECNMismatch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probe, err := NewMarkingProbe(tc.dscp, tc.ecn)
			require.NoError(t, err)
			factory, err := NewInterceptor()
			require.NoError(t, err)
			feedback, err := factory.NewInterceptor("test")
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, feedback.Close()) })
			writer := feedback.BindLocalStream(&interceptor.StreamInfo{}, interceptor.RTPWriterFunc(func(
				h *rtp.Header, payload []byte, _ interceptor.Attributes,
			) (int, error) {
				require.True(t, h.Padding)
				require.False(t, h.Marker)
				require.Empty(t, payload)
				require.Positive(t, h.PaddingSize)

				return h.MarshalSize() + int(h.PaddingSize), nil
			}))

			for i, want := range []ProbeResult{ProbeUnknown, ProbeUnknown, ProbeLikelyBlocked, tc.want} {
				hdr := rtp.Header{Version: 2, SSRC: 123, SequenceNumber: uint16(2*i + 1), Marker: true}
				err = probe.Send(hdr, func(h *rtp.Header, dscp uint8, ecn rtcp.ECN) error {
					if h.SequenceNumber == hdr.SequenceNumber {
						require.Equal(t, tc.dscp, dscp)
						require.Equal(t, tc.ecn, ecn)
					} else {
						require.Zero(t, dscp)
						require.Equal(t, rtcp.ECNNonECT, ecn)
					}
					_, writeErr := writer.Write(h, nil, nil)

					return writeErr
				})
				require.NoError(t, err)
				report := readProbeFeedback(t, feedback, hdr, []rtcp.CCFeedbackMetricBlock{
					{Received: i == 3, ECN: tc.received}, {Received: true, ECN: tc.control},
				})
				probe.Observe(report)
				probe.Observe(report)
				require.Equal(t, want, probe.Result())
			}
		})
	}
}

func readProbeFeedback(t *testing.T, feedback interceptor.Interceptor, hdr rtp.Header,
	metrics []rtcp.CCFeedbackMetricBlock,
) Report {
	t.Helper()
	wire, err := (&rtcp.CCFeedbackReport{
		SenderSSRC: 456,
		ReportBlocks: []rtcp.CCFeedbackReportBlock{{
			MediaSSRC: hdr.SSRC, BeginSequence: hdr.SequenceNumber, MetricBlocks: metrics,
		}},
	}).Marshal()
	require.NoError(t, err)
	reader := feedback.BindRTCPReader(interceptor.RTCPReaderFunc(func(
		buffer []byte, attrs interceptor.Attributes,
	) (int, interceptor.Attributes, error) {
		return copy(buffer, wire), attrs, nil
	}))
	_, attrs, err := reader.Read(make([]byte, 1500), nil)
	require.NoError(t, err)
	report, ok := attrs.Get(CCFBAttributesKey).(Report)
	require.True(t, ok)

	return report
}

func TestMarkingProbeInconclusive(t *testing.T) {
	header := rtp.Header{Version: 2, SSRC: 123, SequenceNumber: 65535}
	probe, err := NewMarkingProbe(0, rtcp.ECNECT1)
	require.NoError(t, err)
	var stale Report
	for range 4 {
		var report Report
		err = probe.Send(header, func(h *rtp.Header, _ uint8, _ rtcp.ECN) error {
			report.PacketReports = append(report.PacketReports, PacketReport{
				SSRC: h.SSRC, RTPSequenceNumber: h.SequenceNumber, Departure: time.Now(),
			})

			return nil
		})
		require.NoError(t, err)
		probe.Observe(stale)
		probe.Observe(report)
		require.Equal(t, ProbeUnknown, probe.Result())
		report.PacketReports[0].Arrived = true
		report.PacketReports[1].Arrived = true
		report.PacketReports[0].Departure = time.Time{}
		report.PacketReports[1].Departure = time.Time{}
		stale = report
	}

	err = probe.Send(header, func(h *rtp.Header, _ uint8, ecn rtcp.ECN) error {
		probe.Observe(Report{PacketReports: []PacketReport{{
			SSRC: h.SSRC, RTPSequenceNumber: h.SequenceNumber, Departure: time.Now(), Arrived: true, ECN: ecn,
		}}})
		if ecn != rtcp.ECNNonECT {
			return nil
		}

		return io.ErrClosedPipe
	})
	require.ErrorIs(t, err, io.ErrClosedPipe)
	require.Equal(t, ProbeUnknown, probe.Result())
}

func TestMarkingProbeTWCC(t *testing.T) {
	for _, tc := range []struct {
		dscp uint8
		ecn  rtcp.ECN
		want ProbeResult
	}{{34, rtcp.ECNNonECT, ProbeDelivered}, {0, rtcp.ECNECT1, ProbeUnknown}} {
		probe, err := NewMarkingProbe(tc.dscp, tc.ecn)
		require.NoError(t, err)
		feedback := &Interceptor{history: newHistory(), timestamp: time.Now}
		info := &interceptor.StreamInfo{
			RTPHeaderExtensions: []interceptor.RTPHeaderExtension{{URI: transportCCURI, ID: 3}},
		}
		writer := feedback.BindLocalStream(info, interceptor.RTPWriterFunc(func(
			h *rtp.Header, _ []byte, _ interceptor.Attributes,
		) (int, error) {
			return h.MarshalSize() + int(h.PaddingSize), nil
		}))
		hdr := rtp.Header{Version: 2, SSRC: 123, SequenceNumber: 65535}
		err = probe.Send(hdr, func(h *rtp.Header, dscp uint8, ecn rtcp.ECN) error {
			seq := uint16(10)
			if dscp == 0 && ecn == rtcp.ECNNonECT {
				require.Zero(t, h.SequenceNumber)
				seq++
			}
			ext, extErr := (&rtp.TransportCCExtension{TransportSequence: seq}).Marshal()
			require.NoError(t, extErr)
			require.NoError(t, h.SetExtension(3, ext))
			_, writeErr := writer.Write(h, nil, nil)

			return writeErr
		})
		require.NoError(t, err)
		_, reports := feedback.processFeedback(time.Now(), []rtcp.Packet{&rtcp.TransportLayerCC{
			BaseSequenceNumber: 10, PacketStatusCount: 2,
			PacketChunks: []rtcp.PacketStatusChunk{&rtcp.RunLengthChunk{
				PacketStatusSymbol: rtcp.TypeTCCPacketReceivedWithoutDelta, RunLength: 2,
			}},
		}})
		require.Len(t, reports, 2)
		probe.Observe(Report{PacketReports: reports})
		require.Equal(t, tc.want, probe.Result())
	}
}
