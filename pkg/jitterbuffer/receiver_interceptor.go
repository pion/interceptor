// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

package jitterbuffer

import (
	"errors"
	"slices"
	"sync"

	"github.com/pion/interceptor"
	"github.com/pion/interceptor/internal/chainorder"
	"github.com/pion/logging"
	"github.com/pion/rtp"
)

// InterceptorFactory is a interceptor.Factory for a GeneratorInterceptor.
type InterceptorFactory struct {
	opts []ReceiverInterceptorOption
}

// NewInterceptor constructs a new ReceiverInterceptor.
func (g *InterceptorFactory) NewInterceptor(_ string) (interceptor.Interceptor, error) {
	receiverInterceptor := &ReceiverInterceptor{
		buffers: make(map[uint32]*JitterBuffer),
	}

	for _, opt := range g.opts {
		if err := opt(receiverInterceptor); err != nil {
			return nil, err
		}
	}

	if receiverInterceptor.loggerFactory == nil {
		receiverInterceptor.loggerFactory = logging.NewDefaultLoggerFactory()
	}
	if receiverInterceptor.log == nil {
		receiverInterceptor.log = receiverInterceptor.loggerFactory.NewLogger("jitterbuffer")
	}

	return receiverInterceptor, nil
}

// ReceiverInterceptor places a JitterBuffer in the chain to smooth packet arrival
// and allow for network jitter
//
//	The Interceptor is designed to fit in a RemoteStream
//	pipeline and buffer incoming packets for a short period (currently
//	defaulting to 50 packets) before emitting packets to be consumed by the
//	next step in the pipeline.
//
//	The caller must ensure they are prepared to handle an
//	ErrPopWhileBuffering in the case that insufficient packets have been
//	received by the jitter buffer. The caller should retry the operation
//	at some point later as the buffer may have been filled in the interim.
//
//	The caller should also be aware that an ErrBufferUnderrun may be
//	returned in the case that the initial buffering was sufficient and
//	playback began but the caller is consuming packets (or they are not
//	arriving) quickly enough.
type ReceiverInterceptor struct {
	interceptor.NoOp
	buffers         map[uint32]*JitterBuffer
	bufferOptions   []Option
	registerBitrate func(info *interceptor.StreamInfo, set func(bps int))
	m               sync.Mutex
	log             logging.LeveledLogger
	loggerFactory   logging.LoggerFactory
}

// NewInterceptor returns a new InterceptorFactory.
func NewInterceptor(opts ...ReceiverInterceptorOption) (*InterceptorFactory, error) {
	return &InterceptorFactory{opts}, nil
}

// BindRemoteStream lets you modify any incoming RTP packets. It is called once for per RemoteStream.
// The returned method will be called once per rtp packet.
func (i *ReceiverInterceptor) BindRemoteStream(
	info *interceptor.StreamInfo, next interceptor.RTPProcessor,
) interceptor.RTPProcessor {
	opts := append([]Option{WithClockRate(info.ClockRate)}, i.bufferOptions...)
	if i.registerBitrate != nil {
		opts = append(opts, withDynamicDefaults())
	}
	buffer := New(opts...)

	i.m.Lock()
	i.buffers[info.SSRC] = buffer
	i.m.Unlock()

	if i.registerBitrate != nil {
		i.registerBitrate(info, func(bps int) {
			i.m.Lock()
			defer i.m.Unlock()
			if i.buffers[info.SSRC] == buffer {
				buffer.SetTargetBitrate(bps)
			}
		})
	}

	return interceptor.RTPProcessorFunc(func(b []byte, attr interceptor.Attributes) error {
		packet := &rtp.Packet{}
		// The buffer keeps the packet, and b is only valid during this call.
		if err := packet.Unmarshal(slices.Clone(b)); err != nil {
			return err
		}

		arrived := packet.SequenceNumber

		i.m.Lock()
		buffer.Push(packet)
		rPacket, err := buffer.popRetainable()
		var out []byte
		samePacket := false
		if err == nil {
			samePacket = rPacket.Header().SequenceNumber == arrived
			out, err = (&rtp.Packet{Header: *rPacket.Header(), Payload: rPacket.Payload()}).Marshal()
			rPacket.Release()
		}
		i.m.Unlock()

		switch {
		case errors.Is(err, ErrPopWhileBuffering) || errors.Is(err, ErrNotFound):
			// Nothing is ready to play out yet.
			return nil
		case err != nil:
			return err
		}

		// attr describes the packet that arrived, which is not necessarily the one played out.
		if !samePacket {
			attr = make(interceptor.Attributes)
		}

		return next.Process(out, attr)
	})
}

// UnbindRemoteStream is called when the Stream is removed. It can be used to clean up any data related to that track.
func (i *ReceiverInterceptor) UnbindRemoteStream(info *interceptor.StreamInfo) {
	i.m.Lock()
	defer i.m.Unlock()
	if buffer, ok := i.buffers[info.SSRC]; ok {
		buffer.Clear(true)
		delete(i.buffers, info.SSRC)
	}
}

// Close closes the interceptor.
func (i *ReceiverInterceptor) Close() error {
	i.m.Lock()
	defer i.m.Unlock()
	for ssrc, buffer := range i.buffers {
		buffer.Clear(true)
		delete(i.buffers, ssrc)
	}

	return nil
}

// Position returns the registry position for this interceptor.
func (*InterceptorFactory) Position() interceptor.Position { return chainorder.JitterBuffer.Position() }
