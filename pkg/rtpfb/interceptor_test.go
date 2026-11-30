// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

package rtpfb

import (
	"fmt"
	"testing"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/interceptor/internal/ntp"
	"github.com/pion/interceptor/internal/test"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type ackListEntry struct {
	ts   time.Time
	ssrc uint32
	ack  acknowledgement
}

type mockHistory struct {
	log  []PacketReport
	acks []ackListEntry

	// rtts returns the RTT and match result for an acknowledgement. If nil,
	// the mock reports a match with a zero RTT.
	rtts func(ack acknowledgement) (time.Duration, bool)
}

func (m *mockHistory) rtt(ack acknowledgement) (time.Duration, bool) {
	if m.rtts == nil {
		return 0, true
	}

	return m.rtts(ack)
}

// addOutgoing implements packetLog.
func (m *mockHistory) addOutgoing(
	ssrc uint32,
	rtpSequenceNumber uint16,
	isTWCC bool,
	twccSequenceNumber uint16,
	size int,
	departure time.Time,
) {
	m.log = append(m.log, PacketReport{
		SSRC:               ssrc,
		RTPSequenceNumber:  rtpSequenceNumber,
		IsTWCC:             isTWCC,
		TWCCSequenceNumber: twccSequenceNumber,
		Size:               size,
		Departure:          departure,
	})
}

// buildReport implements packetLog.
func (m *mockHistory) buildReport() []PacketReport {
	return nil
}

// onCCFBFeedback implements packetLog.
func (m *mockHistory) onCCFBFeedback(ts time.Time, ssrc uint32, ack acknowledgement) (time.Duration, bool) {
	m.acks = append(m.acks, ackListEntry{
		ts:   ts,
		ssrc: ssrc,
		ack:  ack,
	})

	return m.rtt(ack)
}

// onTWCCFeedback implements packetLog.
func (m *mockHistory) onTWCCFeedback(ts time.Time, ack acknowledgement) (time.Duration, bool) {
	m.acks = append(m.acks, ackListEntry{
		ts:   ts,
		ssrc: 0,
		ack:  ack,
	})

	return m.rtt(ack)
}

func (m *mockHistory) twccInRange(start, count uint16) []uint16 {
	history := newHistory()
	for _, packet := range m.log {
		history.addOutgoing(packet.SSRC, packet.RTPSequenceNumber, packet.IsTWCC,
			packet.TWCCSequenceNumber, packet.Size, packet.Departure)
	}

	return history.twccInRange(start, count)
}

func TestInterceptor(t *testing.T) {
	mockTimeStamp := time.Time{}.Add(120 * time.Second)
	t.Run("calls_add_outgoing", func(t *testing.T) {
		cases := []struct {
			twcc     bool
			packets  []uint16
			expected []PacketReport
		}{
			{
				twcc:     false,
				packets:  []uint16{},
				expected: []PacketReport{},
			},
			{
				twcc:    false,
				packets: []uint16{7, 8, 9},
				expected: []PacketReport{
					{SequenceNumber: 0, RTPSequenceNumber: 7, Size: 12, Departure: mockTimeStamp},
					{SequenceNumber: 0, RTPSequenceNumber: 8, Size: 12, Departure: mockTimeStamp},
					{SequenceNumber: 0, RTPSequenceNumber: 9, Size: 12, Departure: mockTimeStamp},
				},
			},
			{
				twcc:     true,
				packets:  []uint16{},
				expected: []PacketReport{},
			},
			{
				twcc:    true,
				packets: []uint16{7, 8, 9},
				expected: []PacketReport{
					{SequenceNumber: 0, RTPSequenceNumber: 7, IsTWCC: true, TWCCSequenceNumber: 7, Size: 20, Departure: mockTimeStamp},
					{SequenceNumber: 0, RTPSequenceNumber: 8, IsTWCC: true, TWCCSequenceNumber: 8, Size: 20, Departure: mockTimeStamp},
					{SequenceNumber: 0, RTPSequenceNumber: 9, IsTWCC: true, TWCCSequenceNumber: 9, Size: 20, Departure: mockTimeStamp},
				},
			},
		}

		for i, tc := range cases {
			t.Run(fmt.Sprintf("%v", i), func(t *testing.T) {
				mh := &mockHistory{
					log: []PacketReport{},
				}
				mt := func() time.Time {
					return mockTimeStamp
				}
				f, err := NewInterceptor(timeFactory(mt), setHistory(mh))
				assert.NoError(t, err)
				i, err := f.NewInterceptor("")
				assert.NoError(t, err)

				info := &interceptor.StreamInfo{}
				if tc.twcc {
					info.RTPHeaderExtensions = append(info.RTPHeaderExtensions, interceptor.RTPHeaderExtension{
						URI: transportCCURI,
						ID:  2,
					})
				}
				stream := test.NewMockStream(info, i)

				for _, pkt := range tc.packets {
					packet := &rtp.Packet{Header: rtp.Header{SequenceNumber: pkt}}
					if tc.twcc {
						ext := rtp.TransportCCExtension{
							TransportSequence: pkt,
						}
						var buf []byte
						buf, err = ext.Marshal()
						assert.NoError(t, err)
						err = packet.SetExtension(2, buf)
						assert.NoError(t, err)
					}
					err = stream.WriteRTP(packet)
					assert.NoError(t, err)
				}

				assert.Equal(t, tc.expected, mh.log)
			})
		}
	})

	t.Run("calls_on_feedback", func(t *testing.T) {
		cases := []struct {
			feedback rtcp.Packet
			expected []ackListEntry
		}{
			{
				feedback: &rtcp.CCFeedbackReport{
					SenderSSRC: 0,
					ReportBlocks: []rtcp.CCFeedbackReportBlock{
						{
							MediaSSRC:     0,
							BeginSequence: 17,
							MetricBlocks: []rtcp.CCFeedbackMetricBlock{
								{
									Received:          true,
									ECN:               0,
									ArrivalTimeOffset: 0,
								},
							},
						},
					},
					ReportTimestamp: 0,
				},
				expected: []ackListEntry{
					{
						ts:   mockTimeStamp,
						ssrc: 0,
						ack: acknowledgement{
							sequenceNumber: 17,
							arrived:        true,
							arrival:        ntp.ToTime32(0, mockTimeStamp),
							ecn:            0,
						},
					},
				},
			},
		}
		for i, tc := range cases {
			t.Run(fmt.Sprintf("%v", i), func(t *testing.T) {
				mh := &mockHistory{
					log:  []PacketReport{},
					acks: []ackListEntry{},
				}
				mt := func() time.Time {
					return mockTimeStamp
				}
				f, err := NewInterceptor(timeFactory(mt), setHistory(mh))
				assert.NoError(t, err)
				i, err := f.NewInterceptor("")
				assert.NoError(t, err)

				info := &interceptor.StreamInfo{}
				stream := test.NewMockStream(info, i)

				stream.ReceiveRTCP([]rtcp.Packet{tc.feedback})
				<-stream.ReadRTCP()

				assert.Equal(t, tc.expected, mh.acks)
			})
		}
	})
}

func TestProcessFeedbackRTT(t *testing.T) {
	mockTimeStamp := time.Time{}.Add(120 * time.Second)

	// ccfbReport builds a report acknowledging a single packet. The arrival
	// time offset determines the ack delay: ato/1024 seconds.
	ccfbReport := func(seqNr uint16, ato uint16) *rtcp.CCFeedbackReport {
		return &rtcp.CCFeedbackReport{
			ReportBlocks: []rtcp.CCFeedbackReportBlock{
				{
					MediaSSRC:     0,
					BeginSequence: seqNr,
					MetricBlocks: []rtcp.CCFeedbackMetricBlock{
						{Received: true, ArrivalTimeOffset: ato},
					},
				},
			},
			ReportTimestamp: 0,
		}
	}
	twccReport := &rtcp.TransportLayerCC{
		BaseSequenceNumber: 1,
		PacketStatusCount:  1,
		PacketChunks: []rtcp.PacketStatusChunk{
			&rtcp.RunLengthChunk{
				PacketStatusSymbol: rtcp.TypeTCCPacketReceivedSmallDelta,
				RunLength:          1,
			},
		},
		RecvDeltas: []*rtcp.RecvDelta{
			{Type: rtcp.TypeTCCPacketReceivedSmallDelta, Delta: 0},
		},
	}

	cases := []struct {
		name     string
		packets  []rtcp.Packet
		rtts     func(ack acknowledgement) (time.Duration, bool)
		expected time.Duration
	}{
		{
			name:    "no_match_returns_zero",
			packets: []rtcp.Packet{ccfbReport(1, 512)},
			rtts: func(acknowledgement) (time.Duration, bool) {
				return 0, false
			},
			expected: 0,
		},
		{
			name:    "subtracts_ack_delay",
			packets: []rtcp.Packet{ccfbReport(1, 512)},
			rtts: func(acknowledgement) (time.Duration, bool) {
				return 800 * time.Millisecond, true
			},
			expected: 300 * time.Millisecond,
		},
		{
			name:    "ack_delay_is_per_report",
			packets: []rtcp.Packet{ccfbReport(1, 512), ccfbReport(2, 1024)},
			rtts: func(ack acknowledgement) (time.Duration, bool) {
				if ack.sequenceNumber == 1 {
					return 800 * time.Millisecond, true
				}

				return 1200 * time.Millisecond, true
			},
			expected: 200 * time.Millisecond,
		},
		{
			name:    "ack_delay_larger_than_rtt_clamps_to_zero",
			packets: []rtcp.Packet{ccfbReport(1, 1024)},
			rtts: func(acknowledgement) (time.Duration, bool) {
				return 500 * time.Millisecond, true
			},
			expected: 0,
		},
		{
			name:    "twcc_rtt_is_not_corrected",
			packets: []rtcp.Packet{twccReport},
			rtts: func(acknowledgement) (time.Duration, bool) {
				return 300 * time.Millisecond, true
			},
			expected: 300 * time.Millisecond,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mh := &mockHistory{rtts: tc.rtts}
			mt := func() time.Time {
				return mockTimeStamp
			}
			f, err := NewInterceptor(timeFactory(mt), setHistory(mh))
			assert.NoError(t, err)
			i, err := f.NewInterceptor("")
			assert.NoError(t, err)

			ic, ok := i.(*Interceptor)
			assert.True(t, ok)
			rtt, _ := ic.processFeedback(mockTimeStamp, tc.packets)
			assert.Equal(t, tc.expected, rtt)
		})
	}
}

func TestReceiverReportBeforeFirstAcknowledgement(t *testing.T) {
	factory, err := NewInterceptor()
	require.NoError(t, err)
	feedback, err := factory.NewInterceptor("test")
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, feedback.Close()) })
	writer := feedback.BindLocalStream(&interceptor.StreamInfo{}, interceptor.RTPWriterFunc(func(
		header *rtp.Header, payload []byte, _ interceptor.Attributes,
	) (int, error) {
		return header.MarshalSize() + len(payload), nil
	}))
	_, err = writer.Write(&rtp.Header{Version: 2, SSRC: 123, SequenceNumber: 17}, nil, nil)
	require.NoError(t, err)

	wire, err := (&rtcp.ReceiverReport{SSRC: 456}).Marshal()
	require.NoError(t, err)
	reader := feedback.BindRTCPReader(interceptor.RTCPReaderFunc(func(
		buffer []byte, attributes interceptor.Attributes,
	) (int, interceptor.Attributes, error) {
		return copy(buffer, wire), attributes, nil
	}))
	_, attributes, err := reader.Read(make([]byte, 1500), nil)
	require.NoError(t, err)
	assert.Nil(t, attributes.Get(CCFBAttributesKey), "ordinary RTCP must not declare the first RTP packet lost")

	wire, err = (&rtcp.CCFeedbackReport{
		SenderSSRC: 456,
		ReportBlocks: []rtcp.CCFeedbackReportBlock{{
			MediaSSRC: 123, BeginSequence: 17,
			MetricBlocks: []rtcp.CCFeedbackMetricBlock{{Received: true, ArrivalTimeOffset: 0x1FFF}},
		}},
	}).Marshal()
	require.NoError(t, err)
	_, attributes, err = reader.Read(make([]byte, 1500), nil)
	require.NoError(t, err)
	report, ok := attributes.Get(CCFBAttributesKey).(Report)
	require.True(t, ok, "the packet must remain in history for the actual acknowledgement")
	require.Len(t, report.PacketReports, 1)
	assert.Equal(t, uint16(17), report.PacketReports[0].RTPSequenceNumber)
	assert.True(t, report.PacketReports[0].Arrived)
}

func TestInterceptorCountsRTPPadding(t *testing.T) {
	for _, twcc := range []bool{false, true} {
		for _, padding := range []uint8{0, 1, 255} {
			for _, payloadSize := range []int{0, 3} {
				t.Run(fmt.Sprintf("twcc=%v/padding=%d/payload=%d", twcc, padding, payloadSize), func(t *testing.T) {
					history := &mockHistory{}
					factory, err := NewInterceptor(setHistory(history))
					require.NoError(t, err)
					instance, err := factory.NewInterceptor("")
					require.NoError(t, err)
					t.Cleanup(func() { assert.NoError(t, instance.Close()) })
					info := &interceptor.StreamInfo{}
					packet := &rtp.Packet{Header: rtp.Header{
						Version: 2, SSRC: 1, SequenceNumber: 17, Padding: padding != 0, PaddingSize: padding,
					}, Payload: make([]byte, payloadSize)}
					if twcc {
						info.RTPHeaderExtensions = []interceptor.RTPHeaderExtension{{URI: transportCCURI, ID: 2}}
						require.NoError(t, packet.SetExtension(2, []byte{0, 7}))
					}
					serialized, err := packet.Marshal()
					require.NoError(t, err)
					writer := instance.BindLocalStream(info, interceptor.RTPWriterFunc(func(header *rtp.Header, payload []byte, _ interceptor.Attributes) (int, error) {
						received := &rtp.Packet{Header: *header, Payload: payload}
						wire, marshalErr := received.Marshal()
						assert.Equal(t, serialized, wire)

						return len(wire), marshalErr
					}))
					written, err := writer.Write(&packet.Header, packet.Payload, nil)
					require.NoError(t, err)
					assert.Equal(t, len(serialized), written)
					require.Len(t, history.log, 1)
					assert.Equal(t, len(serialized), history.log[0].Size)
				})
			}
		}
	}
}

func TestPaddingCountedInPacketSize(t *testing.T) {
	const twccExtID = 3

	ccfbFeedback := func() rtcp.Packet {
		return &rtcp.CCFeedbackReport{
			SenderSSRC: 456,
			ReportBlocks: []rtcp.CCFeedbackReportBlock{{
				MediaSSRC: 123, BeginSequence: 17,
				MetricBlocks: []rtcp.CCFeedbackMetricBlock{{Received: true, ArrivalTimeOffset: 0}},
			}},
		}
	}
	twccFeedback := func() rtcp.Packet {
		pkt := &rtcp.TransportLayerCC{
			SenderSSRC:         456,
			MediaSSRC:          123,
			BaseSequenceNumber: 0,
			PacketStatusCount:  1,
			PacketChunks: []rtcp.PacketStatusChunk{
				&rtcp.RunLengthChunk{
					PacketStatusSymbol: rtcp.TypeTCCPacketReceivedSmallDelta,
					RunLength:          1,
				},
			},
			RecvDeltas: []*rtcp.RecvDelta{
				{Type: rtcp.TypeTCCPacketReceivedSmallDelta, Delta: 0},
			},
		}
		pkt.Header = rtcp.Header{
			Padding: true,
			Count:   rtcp.FormatTCC,
			Type:    rtcp.TypeTransportSpecificFeedback,
			Length:  uint16(pkt.MarshalSize()/4 - 1), //nolint:gosec
		}

		return pkt
	}

	for _, tc := range []struct {
		name     string
		info     *interceptor.StreamInfo
		withTWCC bool
		feedback func() rtcp.Packet
	}{
		{
			name:     "ccfb",
			info:     &interceptor.StreamInfo{},
			feedback: ccfbFeedback,
		},
		{
			name: "twcc",
			info: &interceptor.StreamInfo{
				RTPHeaderExtensions: []interceptor.RTPHeaderExtension{{URI: transportCCURI, ID: twccExtID}},
			},
			withTWCC: true,
			feedback: twccFeedback,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			factory, err := NewInterceptor()
			require.NoError(t, err)
			feedback, err := factory.NewInterceptor("test")
			require.NoError(t, err)
			t.Cleanup(func() { assert.NoError(t, feedback.Close()) })

			writer := feedback.BindLocalStream(tc.info, interceptor.RTPWriterFunc(func(
				header *rtp.Header, payload []byte, _ interceptor.Attributes,
			) (int, error) {
				return header.MarshalSize() + len(payload) + int(header.PaddingSize), nil
			}))

			hdr := &rtp.Header{
				Version:        2,
				Padding:        true,
				PaddingSize:    255,
				SSRC:           123,
				SequenceNumber: 17,
			}
			if tc.withTWCC {
				ext, extErr := (&rtp.TransportCCExtension{TransportSequence: 0}).Marshal()
				require.NoError(t, extErr)
				require.NoError(t, hdr.SetExtension(twccExtID, ext))
			}
			_, err = writer.Write(hdr, nil, nil)
			require.NoError(t, err)

			wire, err := tc.feedback().Marshal()
			require.NoError(t, err)
			reader := feedback.BindRTCPReader(interceptor.RTCPReaderFunc(func(
				buffer []byte, attributes interceptor.Attributes,
			) (int, interceptor.Attributes, error) {
				return copy(buffer, wire), attributes, nil
			}))
			_, attributes, err := reader.Read(make([]byte, 1500), nil)
			require.NoError(t, err)

			report, ok := attributes.Get(CCFBAttributesKey).(Report)
			require.True(t, ok)
			require.Len(t, report.PacketReports, 1)
			assert.True(t, report.PacketReports[0].Arrived)
			assert.Equal(t, hdr.MarshalSize()+255, report.PacketReports[0].Size)
		})
	}
}
