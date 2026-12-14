// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

package twcc

import (
	"testing"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/interceptor/internal/test"
	"github.com/pion/logging"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	transportTest "github.com/pion/transport/v5/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

//nolint:maintidx
func TestSenderInterceptor(t *testing.T) {
	t.Run("before any packets", func(t *testing.T) {
		f, err := NewSenderInterceptor(WithLoggerFactory(logging.NewDefaultLoggerFactory()))
		assert.NoError(t, err)

		i, err := f.NewInterceptor("")
		assert.NoError(t, err)

		stream := test.NewMockStream(&interceptor.StreamInfo{SSRC: 1, RTPHeaderExtensions: []interceptor.RTPHeaderExtension{
			{
				URI: transportCCURI,
				ID:  1,
			},
		}}, i)
		defer func() {
			assert.NoError(t, stream.Close())
		}()

		var pkts []rtcp.Packet
		select {
		case pkts = <-stream.WrittenRTCP():
		case <-time.After(300 * time.Millisecond): // wait longer than default interval
		}
		assert.Equal(t, 0, len(pkts))
	})

	t.Run("after RTP packets", func(t *testing.T) {
		mt := &test.MockTime{}
		mt.SetNow(time.Date(2009, time.November, 10, 23, 0, 0, 0, time.UTC))
		mTick := &test.MockTicker{C: make(chan time.Time)}
		f, err := NewSenderInterceptor(
			SendNow(mt.Now),
			SendTicker(func(time.Duration) Ticker { return mTick }),
		)
		assert.NoError(t, err)

		i, err := f.NewInterceptor("")
		assert.NoError(t, err)

		stream := test.NewMockStream(&interceptor.StreamInfo{SSRC: 1, RTPHeaderExtensions: []interceptor.RTPHeaderExtension{
			{
				URI: transportCCURI,
				ID:  1,
			},
		}}, i)
		defer func() {
			assert.NoError(t, stream.Close())
		}()

		for i := range 10 {
			hdr := rtp.Header{}
			//nolint:gosec // G115
			tcc, err := (&rtp.TransportCCExtension{TransportSequence: uint16(i)}).Marshal()
			assert.NoError(t, err)
			err = hdr.SetExtension(1, tcc)
			assert.NoError(t, err)
			stream.ReceiveRTP(&rtp.Packet{Header: hdr})
		}

		// Reading a packet means the interceptor has handed it to the send
		// loop, so the tick below happens after all packets are recorded.
		for range 10 {
			assert.NoError(t, (<-stream.ReadRTP()).Err)
		}
		mTick.Tick(mt.Now())

		pkts := <-stream.WrittenRTCP()
		assert.Equal(t, 1, len(pkts))
		cc, ok := pkts[0].(*rtcp.TransportLayerCC)
		assert.True(t, ok)
		assert.Equal(t, uint32(1), cc.MediaSSRC)
		assert.Equal(t, uint16(0), cc.BaseSequenceNumber)
		assert.Equal(t, []rtcp.PacketStatusChunk{
			&rtcp.RunLengthChunk{
				PacketStatusSymbol: rtcp.TypeTCCPacketReceivedSmallDelta,
				RunLength:          10,
			},
		}, cc.PacketChunks)
	})

	t.Run("different delays between RTP packets", func(t *testing.T) {
		stream, mt, mTick := newMockedSenderStream(t)
		defer func() {
			assert.NoError(t, stream.Close())
		}()

		delays := []int{0, 10, 100, 200}
		for i, d := range delays {
			mt.SetNow(mt.Now().Add(time.Duration(d) * time.Millisecond))
			//nolint:gosec // G115
			receiveTWCC(t, stream, uint16(i))
		}

		pkts := tickAndReadFeedback(t, stream, mt, mTick)
		assert.Equal(t, 1, len(pkts))
		cc, ok := pkts[0].(*rtcp.TransportLayerCC)
		assert.True(t, ok)
		assert.Equal(t, uint16(0), cc.BaseSequenceNumber)
		assert.Equal(t, []rtcp.PacketStatusChunk{
			&rtcp.StatusVectorChunk{
				SymbolSize: rtcp.TypeTCCSymbolSizeTwoBit,
				SymbolList: []uint16{
					rtcp.TypeTCCPacketReceivedSmallDelta,
					rtcp.TypeTCCPacketReceivedSmallDelta,
					rtcp.TypeTCCPacketReceivedLargeDelta,
					rtcp.TypeTCCPacketReceivedLargeDelta,
				},
			},
		}, cc.PacketChunks)
	})

	t.Run("packet loss", func(t *testing.T) {
		stream, mt, mTick := newMockedSenderStream(t)
		defer func() {
			assert.NoError(t, stream.Close())
		}()

		sequenceNumberToDelay := map[int]int{
			0:  0,
			1:  10,
			4:  100,
			8:  200,
			9:  20,
			10: 20,
			30: 300,
		}
		sequenceNumbers := []int{0, 1, 4, 8, 9, 10, 30}
		for _, i := range sequenceNumbers {
			d := sequenceNumberToDelay[i]
			mt.SetNow(mt.Now().Add(time.Duration(d) * time.Millisecond))
			//nolint:gosec // G115
			receiveTWCC(t, stream, uint16(i))
		}

		pkts := tickAndReadFeedback(t, stream, mt, mTick)
		assert.Equal(t, 1, len(pkts))
		cc, ok := pkts[0].(*rtcp.TransportLayerCC)
		assert.True(t, ok)
		assert.Equal(t, uint16(0), cc.BaseSequenceNumber)
		assert.Equal(t, []rtcp.PacketStatusChunk{
			&rtcp.StatusVectorChunk{
				SymbolSize: rtcp.TypeTCCSymbolSizeTwoBit,
				SymbolList: []uint16{
					rtcp.TypeTCCPacketReceivedSmallDelta,
					rtcp.TypeTCCPacketReceivedSmallDelta,
					rtcp.TypeTCCPacketNotReceived,
					rtcp.TypeTCCPacketNotReceived,
					rtcp.TypeTCCPacketReceivedLargeDelta,
					rtcp.TypeTCCPacketNotReceived,
					rtcp.TypeTCCPacketNotReceived,
				},
			},
			&rtcp.StatusVectorChunk{
				SymbolSize: rtcp.TypeTCCSymbolSizeTwoBit,
				SymbolList: []uint16{
					rtcp.TypeTCCPacketNotReceived,
					rtcp.TypeTCCPacketReceivedLargeDelta,
					rtcp.TypeTCCPacketReceivedSmallDelta,
					rtcp.TypeTCCPacketReceivedSmallDelta,
					rtcp.TypeTCCPacketNotReceived,
					rtcp.TypeTCCPacketNotReceived,
					rtcp.TypeTCCPacketNotReceived,
				},
			},
			&rtcp.RunLengthChunk{
				PacketStatusSymbol: rtcp.TypeTCCPacketNotReceived,
				RunLength:          16,
			},
			&rtcp.RunLengthChunk{
				PacketStatusSymbol: rtcp.TypeTCCPacketReceivedLargeDelta,
				RunLength:          1,
			},
		}, cc.PacketChunks)
	})

	t.Run("overflow", func(t *testing.T) {
		stream, mt, mTick := newMockedSenderStream(t)
		defer func() {
			assert.NoError(t, stream.Close())
		}()

		sequenceNumbers := []int{65530, 65534, 65535, 1, 2, 10}
		for _, i := range sequenceNumbers {
			//nolint:gosec // G115
			receiveTWCC(t, stream, uint16(i))
		}

		pkts := tickAndReadFeedback(t, stream, mt, mTick)
		assert.Equal(t, 1, len(pkts))
		cc, ok := pkts[0].(*rtcp.TransportLayerCC)
		assert.True(t, ok)
		assert.Equal(t, uint16(65530), cc.BaseSequenceNumber)
		assert.Equal(t, []rtcp.PacketStatusChunk{
			&rtcp.StatusVectorChunk{
				SymbolSize: rtcp.TypeTCCSymbolSizeOneBit,
				SymbolList: []uint16{
					rtcp.TypeTCCPacketReceivedSmallDelta,
					rtcp.TypeTCCPacketNotReceived,
					rtcp.TypeTCCPacketNotReceived,
					rtcp.TypeTCCPacketNotReceived,
					rtcp.TypeTCCPacketReceivedSmallDelta,
					rtcp.TypeTCCPacketReceivedSmallDelta,
					rtcp.TypeTCCPacketNotReceived,
					rtcp.TypeTCCPacketReceivedSmallDelta,
					rtcp.TypeTCCPacketReceivedSmallDelta,
					rtcp.TypeTCCPacketNotReceived,
					rtcp.TypeTCCPacketNotReceived,
					rtcp.TypeTCCPacketNotReceived,
					rtcp.TypeTCCPacketNotReceived,
					rtcp.TypeTCCPacketNotReceived,
				},
			},
			&rtcp.StatusVectorChunk{
				SymbolSize: rtcp.TypeTCCSymbolSizeTwoBit,
				SymbolList: []uint16{
					rtcp.TypeTCCPacketNotReceived,
					rtcp.TypeTCCPacketNotReceived,
					rtcp.TypeTCCPacketReceivedSmallDelta,
				},
			},
		}, cc.PacketChunks)
	})
}

// newMockedSenderStream returns a stream bound to a SenderInterceptor whose
// clock and feedback ticker are driven by the test, so arrival deltas and
// feedback boundaries do not depend on scheduling.
func newMockedSenderStream(t *testing.T) (*test.MockStream, *test.MockTime, *test.MockTicker) {
	t.Helper()

	mt := &test.MockTime{}
	mt.SetNow(time.Date(2009, time.November, 10, 23, 0, 0, 0, time.UTC))
	mTick := &test.MockTicker{C: make(chan time.Time)}
	f, err := NewSenderInterceptor(
		SendNow(mt.Now),
		SendTicker(func(time.Duration) Ticker { return mTick }),
	)
	require.NoError(t, err)

	i, err := f.NewInterceptor("")
	require.NoError(t, err)

	stream := test.NewMockStream(&interceptor.StreamInfo{RTPHeaderExtensions: []interceptor.RTPHeaderExtension{
		{
			URI: transportCCURI,
			ID:  1,
		},
	}}, i)

	return stream, mt, mTick
}

func receiveTWCC(t *testing.T, stream *test.MockStream, sequenceNumber uint16) {
	t.Helper()

	hdr := rtp.Header{}
	tcc, err := (&rtp.TransportCCExtension{TransportSequence: sequenceNumber}).Marshal()
	require.NoError(t, err)
	require.NoError(t, hdr.SetExtension(1, tcc))
	stream.ReceiveRTP(&rtp.Packet{Header: hdr})
	// Reading the packet back means the interceptor has handed it to the
	// send loop, so its arrival time is taken before the clock moves again.
	require.NoError(t, (<-stream.ReadRTP()).Err)
}

func tickAndReadFeedback(t *testing.T, stream *test.MockStream, mt *test.MockTime, mTick *test.MockTicker) []rtcp.Packet {
	t.Helper()

	mTick.Tick(mt.Now())
	select {
	case pkts := <-stream.WrittenRTCP():
		return pkts
	case <-time.After(5 * time.Second):
		require.FailNow(t, "timed out waiting for feedback")

		return nil
	}
}

func TestSenderInterceptor_Leak(t *testing.T) {
	lim := transportTest.TimeOut(time.Second * 10)
	defer lim.Stop()

	report := transportTest.CheckRoutines(t)
	defer report()

	f, err := NewSenderInterceptor(SendInterval(200 * time.Millisecond))
	assert.NoError(t, err)

	testInterceptor, err := f.NewInterceptor("")
	assert.NoError(t, err)

	stream := test.NewMockStream(&interceptor.StreamInfo{RTPHeaderExtensions: []interceptor.RTPHeaderExtension{
		{
			URI: transportCCURI,
			ID:  1,
		},
	}}, testInterceptor)
	defer func() {
		assert.NoError(t, stream.Close())
	}()

	assert.NoError(t, testInterceptor.Close())
	for _, i := range []int{0, 1, 2, 3, 4, 5} {
		hdr := rtp.Header{}
		//nolint:gosec // G115
		tcc, err := (&rtp.TransportCCExtension{TransportSequence: uint16(i)}).Marshal()
		assert.NoError(t, err)

		assert.NoError(t, hdr.SetExtension(1, tcc))
		stream.ReceiveRTP(&rtp.Packet{Header: hdr})
	}
}

func TestSenderInterceptor_RepairKeepsMediaSSRC(t *testing.T) {
	for _, mimeType := range []string{"video/rtx", "video/flexfec-03", "video/flexfec"} {
		t.Run(mimeType, func(t *testing.T) {
			mt := &test.MockTime{}
			mt.SetNow(time.Date(2009, time.November, 10, 23, 0, 0, 0, time.UTC))
			mTick := &test.MockTicker{C: make(chan time.Time)}
			f, err := NewSenderInterceptor(
				SendNow(mt.Now),
				SendTicker(func(time.Duration) Ticker { return mTick }),
			)
			assert.NoError(t, err)

			sender, err := f.NewInterceptor("")
			assert.NoError(t, err)

			extensions := []interceptor.RTPHeaderExtension{{URI: transportCCURI, ID: 1}}
			stream := test.NewMockStream(&interceptor.StreamInfo{
				SSRC:                1,
				MimeType:            "video/VP8",
				RTPHeaderExtensions: extensions,
			}, sender)
			defer func() {
				assert.NoError(t, stream.Close())
			}()

			header := func(ssrc uint32, transportSequence uint16) rtp.Header {
				hdr := rtp.Header{Version: 2, SSRC: ssrc}
				tcc, marshalErr := (&rtp.TransportCCExtension{TransportSequence: transportSequence}).Marshal()
				assert.NoError(t, marshalErr)
				assert.NoError(t, hdr.SetExtension(1, tcc))

				return hdr
			}

			repairPacket, err := (&rtp.Packet{Header: header(2, 5), Payload: []byte{0, 0}}).Marshal()
			assert.NoError(t, err)
			repairReader := sender.BindRemoteStream(&interceptor.StreamInfo{
				SSRC:                2,
				MimeType:            mimeType,
				RTPHeaderExtensions: extensions,
			}, interceptor.RTPReaderFunc(func(b []byte, a interceptor.Attributes) (int, interceptor.Attributes, error) {
				return copy(b, repairPacket), a, nil
			}))

			for seq := range uint16(5) {
				stream.ReceiveRTP(&rtp.Packet{Header: header(1, seq)})
				assert.NoError(t, (<-stream.ReadRTP()).Err)
			}
			// The repair packet is the last one recorded before the feedback is built.
			_, _, err = repairReader.Read(make([]byte, 1500), nil)
			assert.NoError(t, err)
			mTick.Tick(mt.Now())

			pkts := <-stream.WrittenRTCP()
			assert.Equal(t, 1, len(pkts))
			cc, ok := pkts[0].(*rtcp.TransportLayerCC)
			assert.True(t, ok)
			assert.Equal(t, uint32(1), cc.MediaSSRC, "feedback must name the media stream, not the repair stream")
			assert.Equal(t, uint16(6), cc.PacketStatusCount)
		})
	}
}
