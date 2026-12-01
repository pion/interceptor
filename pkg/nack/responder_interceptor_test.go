// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

package nack

import (
	"encoding/binary"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/interceptor"
	internalcc "github.com/pion/interceptor/internal/cc"
	"github.com/pion/interceptor/internal/ntp"
	"github.com/pion/interceptor/internal/rtpbuffer"
	"github.com/pion/interceptor/internal/test"
	"github.com/pion/interceptor/pkg/cc"
	"github.com/pion/logging"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResponderInterceptor(t *testing.T) {
	tests := []struct {
		name string
		opts []ResponderOption
	}{
		{
			name: "with copy",
			opts: []ResponderOption{
				ResponderSize(8),
				WithResponderLoggerFactory(logging.NewDefaultLoggerFactory()),
			},
		},
		{
			name: "without copy",
			opts: []ResponderOption{
				ResponderSize(8),
				ResponderLog(logging.NewDefaultLoggerFactory().NewLogger("test")),
				DisableCopy(),
			},
		},
	}

	for _, item := range tests {
		t.Run(item.name, func(t *testing.T) {
			f, err := NewResponderInterceptor(item.opts...)
			require.NoError(t, err)

			i, err := f.NewInterceptor("")
			require.NoError(t, err)

			stream := test.NewMockStream(&interceptor.StreamInfo{
				SSRC:         1,
				RTCPFeedback: []interceptor.RTCPFeedback{{Type: "nack"}},
			}, i)
			defer func() {
				require.NoError(t, stream.Close())
			}()

			for _, seqNum := range []uint16{10, 11, 12, 14, 15} {
				require.NoError(t, stream.WriteRTP(&rtp.Packet{Header: rtp.Header{SequenceNumber: seqNum, SSRC: 1}}))

				select {
				case p := <-stream.WrittenRTP():
					require.Equal(t, seqNum, p.SequenceNumber)
				case <-time.After(10 * time.Millisecond):
					assert.FailNow(t, "written rtp packet not found")
				}
			}

			stream.ReceiveRTCP([]rtcp.Packet{
				&rtcp.TransportLayerNack{
					MediaSSRC:  1,
					SenderSSRC: 2,
					Nacks: []rtcp.NackPair{
						{PacketID: 11, LostPackets: 0b1011}, // sequence numbers: 11, 12, 13, 15
					},
				},
			})

			// seq number 13 was never sent, so it can't be resent
			for _, seqNum := range []uint16{11, 12, 15} {
				select {
				case p := <-stream.WrittenRTP():
					require.Equal(t, seqNum, p.SequenceNumber)
				case <-time.After(10 * time.Millisecond):
					assert.Fail(t, "written rtp packet not found")
				}
			}

			select {
			case p := <-stream.WrittenRTP():
				assert.Fail(t, "no more rtp packets expected, found sequence number: %v", p.SequenceNumber)
			case <-time.After(10 * time.Millisecond):
			}
		})
	}
}

func TestResponderInterceptor_InvalidSize(t *testing.T) {
	f, _ := NewResponderInterceptor(ResponderSize(5))

	_, err := f.NewInterceptor("")
	require.Error(t, err, ErrInvalidSize)
}

func TestResponderInterceptor_DisableCopy(t *testing.T) {
	f, err := NewResponderInterceptor(
		ResponderSize(8),
		ResponderLog(logging.NewDefaultLoggerFactory().NewLogger("test")),
		DisableCopy(),
	)
	require.NoError(t, err)
	i, err := f.NewInterceptor("id")
	require.NoError(t, err)
	_, ok := i.(*ResponderInterceptor).packetFactory.(*rtpbuffer.PacketFactoryNoOp)
	require.True(t, ok)
}

// this test is only useful when being run with the race detector, it won't fail otherwise:
//
// go test -race ./pkg/nack/
// .
func TestResponderInterceptor_Race(t *testing.T) {
	f, err := NewResponderInterceptor(
		ResponderSize(32768),
		ResponderLog(logging.NewDefaultLoggerFactory().NewLogger("test")),
	)
	require.NoError(t, err)

	i, err := f.NewInterceptor("")
	require.NoError(t, err)

	stream := test.NewMockStream(&interceptor.StreamInfo{
		SSRC:         1,
		RTCPFeedback: []interceptor.RTCPFeedback{{Type: "nack"}},
	}, i)

	for seqNum := range uint16(500) {
		require.NoError(t, stream.WriteRTP(&rtp.Packet{Header: rtp.Header{SequenceNumber: seqNum}}))

		// 25% packet loss
		if seqNum%4 == 0 {
			time.Sleep(time.Duration(seqNum%23) * time.Millisecond)
			stream.ReceiveRTCP([]rtcp.Packet{
				&rtcp.TransportLayerNack{
					MediaSSRC:  1,
					SenderSSRC: 2,
					Nacks: []rtcp.NackPair{
						{PacketID: seqNum, LostPackets: 0},
					},
				},
			})
		}
	}
}

// this test is only useful when being run with the race detector, it won't fail otherwise:
//
// go test -race ./pkg/nack
// .
func TestResponderInterceptor_RaceConcurrentStreams(t *testing.T) {
	f, err := NewResponderInterceptor(
		ResponderSize(32768),
		ResponderLog(logging.NewDefaultLoggerFactory().NewLogger("test")),
	)
	require.NoError(t, err)

	i, err := f.NewInterceptor("")
	require.NoError(t, err)

	var wg sync.WaitGroup
	for range 5 {
		stream := test.NewMockStream(&interceptor.StreamInfo{
			SSRC:         1,
			RTCPFeedback: []interceptor.RTCPFeedback{{Type: "nack"}},
		}, i)
		wg.Add(1)
		go func() {
			for seqNum := range uint16(500) {
				require.NoError(t, stream.WriteRTP(&rtp.Packet{Header: rtp.Header{SequenceNumber: seqNum}}))
			}
			wg.Done()
		}()
	}

	wg.Wait()
}

func TestResponderInterceptor_StreamFilter(t *testing.T) {
	f, err := NewResponderInterceptor(
		ResponderSize(8),
		ResponderLog(logging.NewDefaultLoggerFactory().NewLogger("test")),
		ResponderStreamsFilter(func(info *interceptor.StreamInfo) bool {
			return info.SSRC != 1 // enable nacks only for ssrc 2
		}))

	require.NoError(t, err)

	testInterceptor, err := f.NewInterceptor("")
	require.NoError(t, err)

	streamWithoutNacks := test.NewMockStream(&interceptor.StreamInfo{
		SSRC:         1,
		RTCPFeedback: []interceptor.RTCPFeedback{{Type: "nack"}},
	}, testInterceptor)
	defer func() {
		require.NoError(t, streamWithoutNacks.Close())
	}()

	streamWithNacks := test.NewMockStream(&interceptor.StreamInfo{
		SSRC:         2,
		RTCPFeedback: []interceptor.RTCPFeedback{{Type: "nack"}},
	}, testInterceptor)
	defer func() {
		require.NoError(t, streamWithNacks.Close())
	}()

	for _, seqNum := range []uint16{10, 11, 12, 14, 15} {
		require.NoError(t, streamWithoutNacks.WriteRTP(&rtp.Packet{Header: rtp.Header{SequenceNumber: seqNum, SSRC: 1}}))
		require.NoError(t, streamWithNacks.WriteRTP(&rtp.Packet{Header: rtp.Header{SequenceNumber: seqNum, SSRC: 2}}))

		select {
		case p := <-streamWithoutNacks.WrittenRTP():
			require.Equal(t, seqNum, p.SequenceNumber)
		case <-time.After(10 * time.Millisecond):
			assert.Fail(t, "written rtp packet not found")
		}

		select {
		case p := <-streamWithNacks.WrittenRTP():
			require.Equal(t, seqNum, p.SequenceNumber)
		case <-time.After(10 * time.Millisecond):
			assert.Fail(t, "written rtp packet not found")
		}
	}

	streamWithoutNacks.ReceiveRTCP([]rtcp.Packet{
		&rtcp.TransportLayerNack{
			MediaSSRC:  1,
			SenderSSRC: 2,
			Nacks: []rtcp.NackPair{
				{PacketID: 11, LostPackets: 0b1011}, // sequence numbers: 11, 12, 13, 15
			},
		},
	})

	streamWithNacks.ReceiveRTCP([]rtcp.Packet{
		&rtcp.TransportLayerNack{
			MediaSSRC:  2,
			SenderSSRC: 2,
			Nacks: []rtcp.NackPair{
				{PacketID: 11, LostPackets: 0b1011}, // sequence numbers: 11, 12, 13, 15
			},
		},
	})

	select {
	case <-streamWithNacks.WrittenRTP():
	case <-time.After(10 * time.Millisecond):
		assert.Fail(t, "nack response expected")
	}

	select {
	case <-streamWithoutNacks.WrittenRTP():
		assert.Fail(t, "no nack response expected")
	case <-time.After(10 * time.Millisecond):
	}
}

func TestResponderInterceptor_RFC4588(t *testing.T) {
	f, err := NewResponderInterceptor()
	require.NoError(t, err)

	i, err := f.NewInterceptor("")
	require.NoError(t, err)

	stream := test.NewMockStream(&interceptor.StreamInfo{
		SSRC:                      1,
		SSRCRetransmission:        2,
		PayloadTypeRetransmission: 2,
		RTCPFeedback:              []interceptor.RTCPFeedback{{Type: "nack"}},
	}, i)
	defer func() {
		require.NoError(t, stream.Close())
	}()

	for _, seqNum := range []uint16{10, 11, 12, 14, 15} {
		require.NoError(t, stream.WriteRTP(&rtp.Packet{Header: rtp.Header{SequenceNumber: seqNum, SSRC: 1}}))

		select {
		case p := <-stream.WrittenRTP():
			require.Equal(t, seqNum, p.SequenceNumber)
		case <-time.After(10 * time.Millisecond):
			assert.Fail(t, "written rtp packet not found")
		}
	}

	stream.ReceiveRTCP([]rtcp.Packet{
		&rtcp.TransportLayerNack{
			MediaSSRC:  1,
			SenderSSRC: 2,
			Nacks: []rtcp.NackPair{
				{PacketID: 11, LostPackets: 0b1011}, // sequence numbers: 11, 12, 13, 15
			},
		},
	})

	// seq number 13 was never sent, so it can't be present
	for _, seqNum := range []uint16{11, 12, 15} {
		select {
		case p := <-stream.WrittenRTP():
			require.Equal(t, uint32(2), p.SSRC)
			require.Equal(t, uint8(2), p.PayloadType)
			require.Equal(t, binary.BigEndian.Uint16(p.Payload), seqNum)
		case <-time.After(10 * time.Millisecond):
			assert.Fail(t, "written rtp packet not found")
		}
	}

	select {
	case p := <-stream.WrittenRTP():
		assert.Fail(t, "no more rtp packets expected, found sequence number: %v", p.SequenceNumber)
	case <-time.After(10 * time.Millisecond):
	}
}

//nolint:cyclop
func TestResponderInterceptor_BypassUnknownSSRCs(t *testing.T) {
	f, err := NewResponderInterceptor(
		ResponderSize(8),
		ResponderLog(logging.NewDefaultLoggerFactory().NewLogger("test")),
	)
	require.NoError(t, err)

	i, err := f.NewInterceptor("")
	require.NoError(t, err)

	stream := test.NewMockStream(&interceptor.StreamInfo{
		SSRC:         1,
		RTCPFeedback: []interceptor.RTCPFeedback{{Type: "nack"}},
	}, i)
	defer func() {
		require.NoError(t, stream.Close())
	}()

	// Send some packets with both SSRCs to check that only SSRC=1 added to the buffer
	for _, seqNum := range []uint16{10, 11, 12, 14, 15} {
		require.NoError(t, stream.WriteRTP(&rtp.Packet{Header: rtp.Header{SequenceNumber: seqNum, SSRC: 1}}))
		// This packet should be bypassed and not added to the buffer.
		require.NoError(t, stream.WriteRTP(&rtp.Packet{Header: rtp.Header{SequenceNumber: seqNum, SSRC: 2}}))

		select {
		case p := <-stream.WrittenRTP():
			require.Equal(t, seqNum, p.SequenceNumber)
			require.Equal(t, uint32(1), p.SSRC)
		case <-time.After(10 * time.Millisecond):
			assert.Fail(t, "written rtp packet not found")
		}

		select {
		case p := <-stream.WrittenRTP():
			require.Equal(t, seqNum, p.SequenceNumber)
			require.Equal(t, uint32(2), p.SSRC)
		case <-time.After(10 * time.Millisecond):
			assert.Fail(t, "written rtp packet not found")
		}
	}

	// This packet should be bypassed and not added to the buffer.
	require.NoError(t, stream.WriteRTP(&rtp.Packet{Header: rtp.Header{SequenceNumber: 13, SSRC: 2}}))
	select {
	case p := <-stream.WrittenRTP():
		require.Equal(t, uint16(13), p.SequenceNumber)
	case <-time.After(10 * time.Millisecond):
		assert.Fail(t, "written rtp packet not found")
	}

	stream.ReceiveRTCP([]rtcp.Packet{
		&rtcp.TransportLayerNack{
			MediaSSRC:  1,
			SenderSSRC: 1,
			Nacks: []rtcp.NackPair{
				{PacketID: 11, LostPackets: 0b1011}, // sequence numbers: 11, 12, 13, 15
			},
		},
	})

	// seq number 13 was sent with different ssrc, it should not be present
	for _, seqNum := range []uint16{11, 12, 15} {
		select {
		case p := <-stream.WrittenRTP():
			require.Equal(t, uint32(1), p.SSRC)
			require.Equal(t, seqNum, p.SequenceNumber)
		case <-time.After(10 * time.Millisecond):
			assert.Fail(t, "written rtp packet not found")
		}
	}
}

func TestResponderInterceptor_UnbindReleasesBufferedPackets(t *testing.T) {
	f, err := NewResponderInterceptor(
		ResponderSize(8),
		ResponderLog(logging.NewDefaultLoggerFactory().NewLogger("test")),
	)
	require.NoError(t, err)

	i, err := f.NewInterceptor("")
	require.NoError(t, err)

	resp, ok := i.(*ResponderInterceptor)
	require.True(t, ok)

	info := &interceptor.StreamInfo{
		SSRC:         1,
		RTCPFeedback: []interceptor.RTCPFeedback{{Type: "nack"}},
	}

	writer := resp.BindLocalStream(info, interceptor.RTPWriterFunc(
		func(header *rtp.Header, payload []byte, _ interceptor.Attributes) (int, error) {
			return len(payload), nil
		},
	))

	// Send some packets to fill the buffer
	for seqNum := range uint16(5) {
		_, err := writer.Write(&rtp.Header{SequenceNumber: seqNum, SSRC: 1}, []byte("payload"), interceptor.Attributes{})
		require.NoError(t, err)
	}

	// Get a reference to the stream's buffer to check after unbind
	resp.streamsMu.Lock()
	stream := resp.streams[info.SSRC]
	resp.streamsMu.Unlock()
	require.NotNil(t, stream)

	// Grab references to the packets before unbind
	stream.rtpBufferMutex.RLock()
	var packets []*rtpbuffer.RetainablePacket
	for seqNum := range uint16(5) {
		pkt := stream.rtpBuffer.Get(seqNum)
		if pkt != nil {
			packets = append(packets, pkt)
		}
	}
	stream.rtpBufferMutex.RUnlock()
	require.NotEmpty(t, packets, "should have buffered packets")

	// Release our Get() references
	for _, pkt := range packets {
		pkt.Release()
	}

	// Unbind should release all buffered packets
	resp.UnbindLocalStream(info)

	// Verify stream was removed
	resp.streamsMu.Lock()
	_, exists := resp.streams[info.SSRC]
	resp.streamsMu.Unlock()
	require.False(t, exists, "stream should be removed after UnbindLocalStream")

	// Verify packets were released (Retain should fail)
	for _, pkt := range packets {
		err := pkt.Retain()
		require.Error(t, err, "packet should be released after UnbindLocalStream")
	}
}

func TestResponderInterceptor_CloseReleasesAllStreams(t *testing.T) {
	f, err := NewResponderInterceptor(
		ResponderSize(8),
		ResponderLog(logging.NewDefaultLoggerFactory().NewLogger("test")),
	)
	require.NoError(t, err)

	i, err := f.NewInterceptor("")
	require.NoError(t, err)

	resp, ok := i.(*ResponderInterceptor)
	require.True(t, ok)

	// Bind two streams
	var allPackets []*rtpbuffer.RetainablePacket
	for ssrc := uint32(1); ssrc <= 2; ssrc++ {
		info := &interceptor.StreamInfo{
			SSRC:         ssrc,
			RTCPFeedback: []interceptor.RTCPFeedback{{Type: "nack"}},
		}

		writer := resp.BindLocalStream(info, interceptor.RTPWriterFunc(
			func(header *rtp.Header, payload []byte, _ interceptor.Attributes) (int, error) {
				return len(payload), nil
			},
		))

		for seqNum := range uint16(4) {
			_, err := writer.Write(&rtp.Header{SequenceNumber: seqNum, SSRC: ssrc}, []byte("data"), interceptor.Attributes{})
			require.NoError(t, err)
		}

		// Get references to packets to verify release later
		resp.streamsMu.Lock()
		stream := resp.streams[ssrc]
		resp.streamsMu.Unlock()

		stream.rtpBufferMutex.RLock()
		for seqNum := range uint16(4) {
			pkt := stream.rtpBuffer.Get(seqNum)
			if pkt != nil {
				allPackets = append(allPackets, pkt)
			}
		}
		stream.rtpBufferMutex.RUnlock()
	}

	// Release our Get() references
	for _, pkt := range allPackets {
		pkt.Release()
	}

	require.NotEmpty(t, allPackets, "should have packets from both streams")

	// Close should release all
	require.NoError(t, resp.Close())

	// All streams should be gone
	resp.streamsMu.Lock()
	require.Empty(t, resp.streams, "streams map should be empty after Close")
	resp.streamsMu.Unlock()

	// All packets should be released
	for _, pkt := range allPackets {
		err := pkt.Retain()
		require.Error(t, err, "packet should be released after Close")
	}
}

// reentrantRTPWriter tries to re-acquire localStream.rtpBufferMutex inside Write.
// If BindLocalStream's wrapper calls writer.Write while holding that mutex, this
// will deadlock.
type reentrantRTPWriter struct {
	stream *localStream
	called chan struct{}
}

func (w *reentrantRTPWriter) Write(header *rtp.Header, payload []byte, attrs interceptor.Attributes) (int, error) {
	// signal to the test that Write was entered.
	if w.called != nil {
		select {
		case <-w.called:
			// already closed
		default:
			close(w.called)
		}
	}

	// re-enter the same mutex.
	w.stream.rtpBufferMutex.Lock()
	defer w.stream.rtpBufferMutex.Unlock()

	return len(payload), nil
}

// this fails if writer.Write is called while holding rtpBufferMutex and
// will pass when the mutex is released before calling writer.Write.
func TestResponderInterceptor_NoDeadlockWithReentrantRTPWriter(t *testing.T) {
	f, err := NewResponderInterceptor(
		ResponderSize(8),
		ResponderLog(logging.NewDefaultLoggerFactory().NewLogger("test")),
	)
	require.NoError(t, err)

	i, err := f.NewInterceptor("")
	require.NoError(t, err)

	resp, ok := i.(*ResponderInterceptor)
	require.True(t, ok, "expected *ResponderInterceptor, got %T", i)

	info := &interceptor.StreamInfo{
		SSRC:         1,
		RTCPFeedback: []interceptor.RTCPFeedback{{Type: "nack"}},
	}

	writer := &reentrantRTPWriter{
		called: make(chan struct{}),
	}

	// BindLocalStream wraps the writer and stores a localStream in resp.streams.
	wrapped := resp.BindLocalStream(info, writer)

	// fill the writer with the actual localStream instance.
	resp.streamsMu.Lock()
	writer.stream = resp.streams[info.SSRC]
	resp.streamsMu.Unlock()
	require.NotNil(t, writer.stream, "localStream should not be nil")

	header := &rtp.Header{SSRC: 1, SequenceNumber: 1}
	payload := []byte{0x01}

	done := make(chan struct{})
	go func() {
		_, _ = wrapped.Write(header, payload, interceptor.Attributes{})
		close(done)
	}()

	// make sure the reentrant writer was actually invoked.
	select {
	case <-writer.called:
		// good: reentrant path hit
	case <-time.After(time.Second):
		assert.Fail(t, "wrapped writer was never called")
	}

	select {
	case <-done:
		// no deadlock with reentrant writer
	case <-time.After(time.Second):
		assert.Fail(t, "ResponderInterceptor.Write deadlocked with reentrant RTP writer")
	}
}

func writeRTPAndDrain(t *testing.T, stream *test.MockStream, ssrc uint32, seqNums ...uint16) {
	t.Helper()

	for _, seqNum := range seqNums {
		require.NoError(t, stream.WriteRTP(&rtp.Packet{
			Header:  rtp.Header{SequenceNumber: seqNum, SSRC: ssrc},
			Payload: []byte{0xAA, 0xBB},
		}))

		select {
		case p := <-stream.WrittenRTP():
			require.Equal(t, seqNum, p.SequenceNumber)
		case <-time.After(10 * time.Millisecond):
			require.FailNow(t, "written rtp packet not found")
		}
	}
}

func nackAndReadRTP(t *testing.T, stream *test.MockStream, mediaSSRC uint32, seqNums ...uint16) []*rtp.Packet {
	t.Helper()

	// One NACK per sequence number, read back before the next one: resendPackets
	// runs in its own goroutine per NACK, so this keeps the resend order fixed.
	packets := make([]*rtp.Packet, 0, len(seqNums))
	nacked := map[uint16]bool{}
	for _, seqNum := range seqNums {
		if nacked[seqNum] {
			// Wait out the RTT + 5 ms resend suppression (no RTT is known here).
			time.Sleep(20 * time.Millisecond)
		}
		nacked[seqNum] = true
		stream.ReceiveRTCP([]rtcp.Packet{
			&rtcp.TransportLayerNack{
				MediaSSRC: mediaSSRC,
				Nacks:     []rtcp.NackPair{{PacketID: seqNum}},
			},
		})

		select {
		case p := <-stream.WrittenRTP():
			packets = append(packets, p)
		case <-time.After(100 * time.Millisecond):
			require.FailNow(t, "retransmitted rtp packet not found", "sequence number %d", seqNum)
		}
	}

	return packets
}

func TestResponderInterceptor_RFC4588_SequenceNumbers(t *testing.T) {
	f, err := NewResponderInterceptor()
	require.NoError(t, err)

	i, err := f.NewInterceptor("")
	require.NoError(t, err)

	stream := test.NewMockStream(&interceptor.StreamInfo{
		SSRC:                      1,
		SSRCRetransmission:        2,
		PayloadTypeRetransmission: 2,
		RTCPFeedback:              []interceptor.RTCPFeedback{{Type: "nack"}},
	}, i)
	defer func() {
		require.NoError(t, stream.Close())
	}()

	writeRTPAndDrain(t, stream, 1, 1, 2, 3, 4, 5)

	// 4 is NACKed twice, it must be sent twice with different RTX sequence numbers.
	osns := []uint16{2, 4, 4}
	packets := nackAndReadRTP(t, stream, 1, osns...)

	first := packets[0].SequenceNumber
	for idx, p := range packets {
		assert.Equal(t, uint32(2), p.SSRC)
		assert.Equal(t, uint8(2), p.PayloadType)
		assert.Equal(t, first+uint16(idx), p.SequenceNumber, "RTX sequence numbers are not consecutive")
		require.GreaterOrEqual(t, len(p.Payload), 2)
		assert.Equal(t, osns[idx], binary.BigEndian.Uint16(p.Payload), "wrong original sequence number")
		assert.Equal(t, []byte{0xAA, 0xBB}, p.Payload[2:])
	}
	assert.NotEqual(t, packets[1].SequenceNumber, packets[2].SequenceNumber,
		"packet NACKed twice was sent twice with the same RTX sequence number")
}

func TestResponderInterceptor_RFC4588_SequenceNumbersPerStream(t *testing.T) {
	f, err := NewResponderInterceptor()
	require.NoError(t, err)

	responder, err := f.NewInterceptor("")
	require.NoError(t, err)

	streamA := test.NewMockStream(&interceptor.StreamInfo{
		SSRC:                      1,
		SSRCRetransmission:        2,
		PayloadTypeRetransmission: 2,
		RTCPFeedback:              []interceptor.RTCPFeedback{{Type: "nack"}},
	}, responder)
	defer func() {
		require.NoError(t, streamA.Close())
	}()
	streamB := test.NewMockStream(&interceptor.StreamInfo{
		SSRC:                      3,
		SSRCRetransmission:        4,
		PayloadTypeRetransmission: 2,
		RTCPFeedback:              []interceptor.RTCPFeedback{{Type: "nack"}},
	}, responder)
	defer func() {
		require.NoError(t, streamB.Close())
	}()

	// Interleave the streams so a shared sequencer would leave gaps in both.
	for _, seqNum := range []uint16{1, 2, 3} {
		writeRTPAndDrain(t, streamA, 1, seqNum)
		writeRTPAndDrain(t, streamB, 3, seqNum)
	}

	for _, tc := range []struct {
		stream    *test.MockStream
		mediaSSRC uint32
		rtxSSRC   uint32
	}{
		{streamA, 1, 2},
		{streamB, 3, 4},
	} {
		osns := []uint16{1, 2, 3}
		packets := nackAndReadRTP(t, tc.stream, tc.mediaSSRC, osns...)

		first := packets[0].SequenceNumber
		for idx, p := range packets {
			assert.Equal(t, tc.rtxSSRC, p.SSRC)
			assert.Equal(t, first+uint16(idx), p.SequenceNumber, "RTX sequence numbers of SSRC %d are not consecutive", tc.rtxSSRC)
			assert.Equal(t, osns[idx], binary.BigEndian.Uint16(p.Payload))
		}
	}
}

func TestResponderInterceptor_NonRTXSequenceNumbers(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts []ResponderOption
		info *interceptor.StreamInfo
	}{
		{
			name: "no RTX stream",
			info: &interceptor.StreamInfo{
				SSRC:         1,
				RTCPFeedback: []interceptor.RTCPFeedback{{Type: "nack"}},
			},
		},
		{
			name: "RTX stream without copy",
			opts: []ResponderOption{DisableCopy()},
			info: &interceptor.StreamInfo{
				SSRC:                      1,
				SSRCRetransmission:        2,
				PayloadTypeRetransmission: 2,
				RTCPFeedback:              []interceptor.RTCPFeedback{{Type: "nack"}},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, err := NewResponderInterceptor(tc.opts...)
			require.NoError(t, err)

			i, err := f.NewInterceptor("")
			require.NoError(t, err)

			stream := test.NewMockStream(tc.info, i)
			defer func() {
				require.NoError(t, stream.Close())
			}()

			writeRTPAndDrain(t, stream, 1, 1, 2, 3, 4, 5)

			seqNums := []uint16{2, 4, 4}
			packets := nackAndReadRTP(t, stream, 1, seqNums...)
			for idx, p := range packets {
				assert.Equal(t, uint32(1), p.SSRC)
				assert.Equal(t, seqNums[idx], p.SequenceNumber)
				assert.Equal(t, []byte{0xAA, 0xBB}, p.Payload)
			}
		})
	}
}

type nackBitrateEstimator struct {
	cc.BandwidthEstimator
	bitrate int
}

func (e *nackBitrateEstimator) GetTargetBitrate() int { return e.bitrate }

func (*nackBitrateEstimator) WriteRTCP([]rtcp.Packet, interceptor.Attributes) error { return nil }

func TestResponderInterceptor_TargetBitrate(t *testing.T) {
	estimator := &nackBitrateEstimator{bitrate: 8000}
	ccFactory, err := cc.NewInterceptor(func() (cc.BandwidthEstimator, error) { return estimator, nil })
	require.NoError(t, err)
	controller, err := ccFactory.NewInterceptor("")
	require.NoError(t, err)
	reader := controller.BindRTCPReader(interceptor.RTCPReaderFunc(
		func(buffer []byte, attributes interceptor.Attributes) (int, interceptor.Attributes, error) {
			return len(buffer), attributes, nil
		}))
	feedback, err := rtcp.Marshal([]rtcp.Packet{&rtcp.ReceiverReport{}})
	require.NoError(t, err)
	_, attributes, err := reader.Read(feedback, nil)
	require.NoError(t, err)
	targetBitrate, ok := attributes.Get(internalcc.TargetBitrateKey{}).(func() int)
	require.True(t, ok)

	factory, err := NewResponderInterceptor()
	require.NoError(t, err)
	instance, err := factory.NewInterceptor("")
	require.NoError(t, err)
	responder, ok := instance.(*ResponderInterceptor)
	require.True(t, ok)
	t.Cleanup(func() { require.NoError(t, responder.Close()) })
	now := time.Unix(1700000000, 0)
	responder.now = func() time.Time { return now }
	writes := 0
	for _, ssrc := range []uint32{1, 2} {
		writer := responder.BindLocalStream(&interceptor.StreamInfo{
			SSRC: ssrc, RTCPFeedback: []interceptor.RTCPFeedback{{Type: "nack"}},
		}, interceptor.RTPWriterFunc(func(_ *rtp.Header, _ []byte, _ interceptor.Attributes) (int, error) {
			writes++

			return 125, nil
		}))
		for seq := range uint16(32) {
			_, err = writer.Write(&rtp.Header{SSRC: ssrc, SequenceNumber: seq}, make([]byte, 113), nil)
			require.NoError(t, err)
		}
	}
	writes = 0
	var sequence uint16
	request := func(ssrc uint32) {
		sequence++
		responder.resendPackets(&rtcp.TransportLayerNack{
			MediaSSRC: ssrc, Nacks: []rtcp.NackPair{{PacketID: sequence}},
		}, targetBitrate)
	}
	request(1)
	now = now.Add(time.Millisecond)
	request(2)
	require.Equal(t, 2, writes)
	now = now.Add(time.Millisecond)
	request(1)
	require.Equal(t, 2, writes, "both streams share the budget")
	now = now.Add(497 * time.Millisecond)
	request(1)
	request(2)
	request(1)
	require.Equal(t, 4, writes, "500 bytes fill the 8 kbps window")
	estimator.bitrate = 16000
	request(1)
	require.Equal(t, 5, writes, "the getter observes target increases without another RTCP read")
	estimator.bitrate = 4000
	request(2)
	require.Equal(t, 5, writes, "lowering the target preserves the used budget")
	now = now.Add(time.Second)
	request(2)
	require.Equal(t, 6, writes, "expired samples no longer consume the budget")
	estimator.bitrate = 0
	now = now.Add(time.Millisecond)
	request(1)
	require.Equal(t, 6, writes, "zero target rejects additional startup samples")
	now = now.Add(time.Millisecond)
	request(2)
	require.Equal(t, 6, writes, "zero target keeps rejecting additional retransmissions")
	responder.resendPackets(&rtcp.TransportLayerNack{
		MediaSSRC: 1, Nacks: []rtcp.NackPair{{PacketID: 31}},
	}, nil)
	require.Equal(t, 7, writes, "without an estimator no bitrate is invented")
	now = now.Add(497 * time.Millisecond)
	var admitted atomic.Int32
	var workers sync.WaitGroup
	for range 32 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			if responder.rate.allow(now, 125, 8000) {
				admitted.Add(1)
			}
		}()
	}
	workers.Wait()
	require.EqualValues(t, 3, admitted.Load(), "concurrent requests cannot overspend the shared budget")
}

// Without RTX, a retransmission keeps the original packet's padding, so the
// padding must be charged against the retransmission budget.
func TestResponderInterceptor_TargetBitrateCountsPadding(t *testing.T) {
	factory, err := NewResponderInterceptor()
	require.NoError(t, err)
	instance, err := factory.NewInterceptor("")
	require.NoError(t, err)
	responder, ok := instance.(*ResponderInterceptor)
	require.True(t, ok)
	t.Cleanup(func() { require.NoError(t, responder.Close()) })
	now := time.Unix(1700000000, 0)
	responder.now = func() time.Time { return now }

	var resent []*rtp.Header
	writer := responder.BindLocalStream(&interceptor.StreamInfo{
		SSRC: 1, RTCPFeedback: []interceptor.RTCPFeedback{{Type: "nack"}},
	}, interceptor.RTPWriterFunc(func(header *rtp.Header, _ []byte, _ interceptor.Attributes) (int, error) {
		clone := header.Clone()
		resent = append(resent, &clone)

		return 0, nil
	}))
	for seq := range uint16(10) {
		_, err = writer.Write(&rtp.Header{
			SSRC: 1, SequenceNumber: seq, Padding: true, PaddingSize: 255,
		}, nil, nil)
		require.NoError(t, err)
	}
	resent = nil

	// At 16 kbps the budget for the 500ms window is 1000 bytes. Each
	// padding-only packet is 12+255 = 267 bytes, so 3 of them fit (801
	// bytes). If only the 12 byte header was counted, all 10 would fit.
	responder.resendPackets(&rtcp.TransportLayerNack{
		MediaSSRC: 1, Nacks: []rtcp.NackPair{{PacketID: 0, LostPackets: 0x1FF}},
	}, func() int { return 16000 })

	require.Len(t, resent, 3)
	for _, header := range resent {
		assert.Equal(t, uint8(255), header.PaddingSize, "padding is retransmitted without RTX")
	}
}

func TestRetransmissionRate_StartupBurst(t *testing.T) {
	for _, tc := range []struct{ bitrate, admitted int }{{0, 1}, {8000, 1}, {192000, 10}} {
		var rate retransmissionRate
		for _, elapsed := range []time.Duration{0, time.Second} {
			now := time.Unix(1700000000, 0).Add(elapsed)
			admitted := 0
			for range 1000 {
				if rate.allow(now, 1200, tc.bitrate) {
					admitted++
				}
			}
			require.Equal(t, tc.admitted, admitted, "target=%d, elapsed=%s", tc.bitrate, elapsed)
		}
	}
}

func TestResponderInterceptor_PendingRTT(t *testing.T) {
	factory, err := NewResponderInterceptor()
	require.NoError(t, err)
	instance, err := factory.NewInterceptor("")
	require.NoError(t, err)
	responder, ok := instance.(*ResponderInterceptor)
	require.True(t, ok)
	t.Cleanup(func() { require.NoError(t, responder.Close()) })
	now := time.Unix(1700000000, 0)
	responder.now = func() time.Time { return now }
	var pending *rtpbuffer.Resend
	writes := 0
	writer := responder.BindLocalStream(&interceptor.StreamInfo{
		SSRC: 1, RTCPFeedback: []interceptor.RTCPFeedback{{Type: "nack"}},
	}, interceptor.RTPWriterFunc(func(_ *rtp.Header, _ []byte, attributes interceptor.Attributes) (int, error) {
		if resend, ok := attributes[rtpbuffer.ResendKey{}].(*rtpbuffer.Resend); ok {
			resend.Retain()
			pending = resend
			writes++
		}

		return 12, nil
	}))
	_, err = writer.Write(&rtp.Header{SSRC: 1, SequenceNumber: 1}, nil, nil)
	require.NoError(t, err)
	responder.updateRTT([]rtcp.ReceptionReport{
		{SSRC: 1, LastSenderReport: ntp.ToNTP32(now.Add(-time.Second)), Delay: 7 << 13},
		{SSRC: 1, LastSenderReport: ntp.ToNTP32(now.Add(-time.Second)), Delay: 5 << 13},
	})
	nack := &rtcp.TransportLayerNack{MediaSSRC: 1, Nacks: []rtcp.NackPair{{PacketID: 1}}}
	request := func() { responder.resendPackets(nack, nil) }
	request()
	require.Equal(t, 1, writes, "the first retry need not wait for an RTT")
	now = now.Add(time.Second)
	var workers sync.WaitGroup
	for range 1000 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			request()
		}()
	}
	workers.Wait()
	require.Equal(t, 1, writes, "pending packets stay suppressed even after an RTT")
	pending.Release(true)
	now = now.Add(254 * time.Millisecond)
	request()
	require.Equal(t, 1, writes, "RTT + 5 ms starts at completion, not enqueue")
	now = now.Add(time.Millisecond)
	request()
	require.Equal(t, 2, writes)
	pending.Release(false)
	request()
	require.Equal(t, 3, writes, "dropped retries do not start another RTT interval")
	pending.Release(true)
}

func TestResponderInterceptor_RFC4588_PendingAndRateLimited(t *testing.T) {
	factory, err := NewResponderInterceptor()
	require.NoError(t, err)
	instance, err := factory.NewInterceptor("")
	require.NoError(t, err)
	responder, ok := instance.(*ResponderInterceptor)
	require.True(t, ok)
	t.Cleanup(func() { require.NoError(t, responder.Close()) })
	now := time.Unix(1700000000, 0)
	responder.now = func() time.Time { return now }

	var pending *rtpbuffer.Resend
	var sent []uint16
	writer := responder.BindLocalStream(&interceptor.StreamInfo{
		SSRC:                      1,
		SSRCRetransmission:        2,
		PayloadTypeRetransmission: 2,
		RTCPFeedback:              []interceptor.RTCPFeedback{{Type: "nack"}},
	}, interceptor.RTPWriterFunc(func(header *rtp.Header, _ []byte, attributes interceptor.Attributes) (int, error) {
		if resend, ok := attributes[rtpbuffer.ResendKey{}].(*rtpbuffer.Resend); ok {
			resend.Retain()
			pending = resend
			sent = append(sent, header.SequenceNumber)
		}

		return 12, nil
	}))
	for seq := uint16(1); seq <= 2; seq++ {
		_, err = writer.Write(&rtp.Header{SSRC: 1, SequenceNumber: seq}, []byte{0xAA}, nil)
		require.NoError(t, err)
	}

	request := func(seq uint16, targetBitrate func() int) {
		responder.resendPackets(&rtcp.TransportLayerNack{
			MediaSSRC: 1, Nacks: []rtcp.NackPair{{PacketID: seq}},
		}, targetBitrate)
	}
	request(1, nil)
	require.Len(t, sent, 1)

	var workers sync.WaitGroup
	for range 32 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			request(1, nil)
		}()
	}
	workers.Wait()
	require.Len(t, sent, 1, "retries of one stored RTX packet share its pending state")

	pending.Release(true)
	now = now.Add(time.Millisecond)
	request(1, nil)
	require.Len(t, sent, 1, "retries of one stored RTX packet share its last resend time")

	// The startup burst admits one packet at a zero target, then rejects.
	zero := func() int { return 0 }
	now = now.Add(time.Second)
	request(1, zero)
	require.Len(t, sent, 2)
	pending.Release(true)
	request(2, zero)
	require.Len(t, sent, 2, "rate limited")

	request(2, nil)
	require.Len(t, sent, 3)
	pending.Release(true)
	assert.Equal(t, []uint16{sent[0], sent[0] + 1, sent[0] + 2}, sent,
		"suppressed and rate limited retries do not consume RTX sequence numbers")
}
