// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

package jitterbuffer

import (
	"bytes"
	"sync"
	"testing"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/interceptor/internal/test"
	"github.com/pion/logging"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/stretchr/testify/assert"
)

func TestBufferStart(t *testing.T) {
	buf := bytes.Buffer{}

	factory, err := NewInterceptor(
		WithLoggerFactory(logging.NewDefaultLoggerFactory()),
	)
	assert.NoError(t, err)

	testInterceptor, err := factory.NewInterceptor("")
	assert.NoError(t, err)

	assert.Zero(t, buf.Len())

	stream := test.NewMockStream(&interceptor.StreamInfo{
		SSRC:      123456,
		ClockRate: 90000,
	}, testInterceptor)
	defer func() {
		assert.NoError(t, stream.Close())
	}()

	stream.ReceiveRTCP([]rtcp.Packet{&rtcp.PictureLossIndication{
		SenderSSRC: 123,
		MediaSSRC:  456,
	}})
	stream.ReceiveRTP(&rtp.Packet{Header: rtp.Header{
		SequenceNumber: uint16(0),
	}})

	// Give time for packets to be handled and stream written to.
	time.Sleep(50 * time.Millisecond)
	select {
	case pkt := <-stream.ReadRTP():
		assert.EqualValues(t, nil, pkt)
	default:
		// No data ready to read, this is what we expect
	}
	err = testInterceptor.Close()
	assert.NoError(t, err)
	assert.Zero(t, buf.Len())
}

func TestReceiverBuffersAndPlaysout(t *testing.T) {
	buf := bytes.Buffer{}

	factory, err := NewInterceptor(
		Log(logging.NewDefaultLoggerFactory().NewLogger("test")),
	)
	assert.NoError(t, err)

	testInterceptor, err := factory.NewInterceptor("")
	assert.NoError(t, err)

	assert.EqualValues(t, 0, buf.Len())

	stream := test.NewMockStream(&interceptor.StreamInfo{
		SSRC:      123456,
		ClockRate: 90000,
	}, testInterceptor)

	stream.ReceiveRTCP([]rtcp.Packet{&rtcp.PictureLossIndication{
		SenderSSRC: 123,
		MediaSSRC:  456,
	}})
	for s := range 61 {
		stream.ReceiveRTP(&rtp.Packet{Header: rtp.Header{
			SequenceNumber: uint16(s), //nolint:gosec // G115
		}})
	}
	// Give time for packets to be handled and stream written to.
	time.Sleep(50 * time.Millisecond)
	for s := range 10 {
		read := <-stream.ReadRTP()
		seq := read.Packet.Header.SequenceNumber
		assert.EqualValues(t, uint16(s), seq) //nolint:gosec // G115
	}
	assert.NoError(t, stream.Close())
	err = testInterceptor.Close()
	assert.NoError(t, err)
}

func newDynamicStream(t *testing.T, opts ...Option) (*test.MockStream, interceptor.Interceptor) {
	t.Helper()
	testInterceptor := newDynamicInterceptor(t, WithBufferOptions(opts...))

	return test.NewMockStream(&interceptor.StreamInfo{SSRC: 123456, ClockRate: 90000}, testInterceptor), testInterceptor
}

func newDynamicInterceptor(t *testing.T, opts ...ReceiverInterceptorOption) interceptor.Interceptor {
	t.Helper()
	factory, err := NewInterceptor(opts...)
	assert.NoError(t, err)
	testInterceptor, err := factory.NewInterceptor("")
	assert.NoError(t, err)

	return testInterceptor
}

func readSeq(t *testing.T, stream *test.MockStream) uint16 {
	t.Helper()
	select {
	case read := <-stream.ReadRTP():
		assert.NoError(t, read.Err)

		return read.Packet.SequenceNumber
	case <-time.After(time.Second):
		assert.Fail(t, "timed out waiting for packet")

		return 0
	}
}

func assertNothingReadable(t *testing.T, stream *test.MockStream) {
	t.Helper()
	time.Sleep(50 * time.Millisecond)
	select {
	case read := <-stream.ReadRTP():
		assert.Fail(t, "unexpected packet", "%v", read.Packet)
	default:
	}
}

func TestReceiverDynamicLengthBitrate(t *testing.T) {
	bitrates := map[uint32]int{1: 1_000_000, 2: 2_000_000}
	sets := map[uint32]func(int){}
	var mu sync.Mutex
	testInterceptor := newDynamicInterceptor(t,
		WithBufferOptions(WithTargetDuration(100*time.Millisecond)),
		WithTargetBitrate(func(info *interceptor.StreamInfo, set func(bps int)) {
			set(bitrates[info.SSRC])
			mu.Lock()
			sets[info.SSRC] = set
			mu.Unlock()
		}),
	)
	low := test.NewMockStream(&interceptor.StreamInfo{SSRC: 1, ClockRate: 90000}, testInterceptor)
	high := test.NewMockStream(&interceptor.StreamInfo{SSRC: 2, ClockRate: 90000}, testInterceptor)
	for seq := range uint16(13) {
		low.ReceiveRTP(dynPacket(seq))
		high.ReceiveRTP(dynPacket(seq))
	}
	assert.Equal(t, uint16(0), readSeq(t, low))
	assertNothingReadable(t, high)

	mu.Lock()
	setHigh := sets[2]
	mu.Unlock()
	setHigh(1_000_000)
	high.ReceiveRTP(dynPacket(13))
	assert.Equal(t, uint16(0), readSeq(t, high))

	assert.NoError(t, high.Close())
	assert.NotPanics(t, func() { setHigh(4_000_000) })
	assert.NoError(t, low.Close())
	assert.NoError(t, testInterceptor.Close())
}

func TestReceiverDynamicLengthStreamTime(t *testing.T) {
	stream, testInterceptor := newDynamicStream(t, WithTargetDuration(20*time.Millisecond))
	for seq := range uint16(19) {
		stream.ReceiveRTP(dynPacket(seq))
	}
	assertNothingReadable(t, stream)

	stream.ReceiveRTP(dynPacket(19))
	assert.Equal(t, uint16(0), readSeq(t, stream))

	assert.NoError(t, stream.Close())
	assert.NoError(t, testInterceptor.Close())
}

func TestReceiverDynamicLengthLoss(t *testing.T) {
	stream, testInterceptor := newDynamicStream(t, WithMinimumPacketCount(5), WithDynamicLength(DynamicLengthConfig{}))
	for seq := range uint16(30) {
		if seq != 10 {
			stream.ReceiveRTP(dynPacket(seq))
		}
	}
	for seq := range uint16(26) {
		if seq != 10 {
			assert.Equal(t, seq, readSeq(t, stream))
		}
	}
	assertNothingReadable(t, stream)

	assert.NoError(t, stream.Close())
	assert.NoError(t, testInterceptor.Close())
}

func TestReceiverKeepsAttributesOfBufferedPackets(t *testing.T) {
	type seqKey struct{}
	testInterceptor := newDynamicInterceptor(t, WithBufferOptions(WithMinimumPacketCount(2)))

	var played []uint16
	processor := testInterceptor.BindRemoteStream(
		&interceptor.StreamInfo{SSRC: 1, ClockRate: 90000},
		interceptor.RTPProcessorFunc(func(packet []byte, attributes interceptor.Attributes) error {
			header, err := attributes.GetRTPHeader(packet)
			assert.NoError(t, err)
			assert.Equal(t, header.SequenceNumber, attributes.Get(seqKey{}), "attributes of another packet")
			played = append(played, header.SequenceNumber)

			return nil
		}),
	)

	attributes := interceptor.Attributes{}
	for seq := uint16(100); seq < 104; seq++ {
		raw, err := (&rtp.Packet{Header: rtp.Header{Version: 2, SSRC: 1, SequenceNumber: seq}}).Marshal()
		assert.NoError(t, err)
		clear(attributes)
		attributes.Set(seqKey{}, seq)
		_, err = attributes.GetRTPHeader(raw)
		assert.NoError(t, err)
		assert.NoError(t, processor.Process(raw, attributes))
	}
	assert.Equal(t, []uint16{100, 101, 102}, played)
	assert.NoError(t, testInterceptor.Close())
}
