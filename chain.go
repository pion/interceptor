// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

package interceptor

// Chain is an interceptor that runs all child interceptors in order.
type Chain struct {
	interceptors []Interceptor
	// recoveryIndex is the number of interceptors that observe incoming RTP before repair.
	// Recovered RTP enters the incoming chain after them.
	recoveryIndex int
	// recovery is set when a Registry built the chain, so it knows where recovered RTP enters.
	recovery bool
}

// NewChain returns a new Chain interceptor.
func NewChain(interceptors []Interceptor) *Chain {
	return &Chain{interceptors: interceptors}
}

// BindRTCPReader lets you modify any incoming RTCP packets. It is called once per sender/receiver, however this might
// change in the future. The returned method will be called once per packet batch.
func (i *Chain) BindRTCPReader(reader RTCPReader) RTCPReader {
	for _, interceptor := range i.interceptors {
		reader = interceptor.BindRTCPReader(reader)
	}

	return reader
}

// BindRTCPWriter lets you modify any outgoing RTCP packets. It is called once per PeerConnection. The returned method
// will be called once per packet batch.
func (i *Chain) BindRTCPWriter(writer RTCPWriter) RTCPWriter {
	for _, interceptor := range i.interceptors {
		writer = interceptor.BindRTCPWriter(writer)
	}

	return writer
}

// BindLocalStream lets you modify any outgoing RTP packets. It is called once for per LocalStream. The returned method
// will be called once per rtp packet.
func (i *Chain) BindLocalStream(ctx *StreamInfo, writer RTPWriter) RTPWriter {
	for _, interceptor := range i.interceptors {
		writer = interceptor.BindLocalStream(ctx, writer)
	}

	return writer
}

// UnbindLocalStream is called when the Stream is removed. It can be used to clean up any data related to that track.
func (i *Chain) UnbindLocalStream(ctx *StreamInfo) {
	for _, interceptor := range i.interceptors {
		interceptor.UnbindLocalStream(ctx)
	}
}

// BindRemoteStream lets you modify any incoming RTP packets.
// It is called once for per RemoteStream. Process runs every interceptor, from the
// network toward the application. For a Chain built by a Registry, the returned
// processor is an RTPRecoveryProcessor: ProcessRecovered skips the interceptors
// placed before the NACK generator, which already observed the repair packet.
// A repair stream (StreamInfo.Repair) is bound only to those interceptors.
func (i *Chain) BindRemoteStream(ctx *StreamInfo, next RTPProcessor) RTPProcessor {
	if !i.recovery {
		// The chain does not know where recovered RTP enters, so it offers no ProcessRecovered.
		for idx := len(i.interceptors) - 1; idx >= 0; idx-- {
			next = i.interceptors[idx].BindRemoteStream(ctx, next)
		}
		// Hide the ProcessRecovered of a nested chain.
		if _, ok := next.(RTPRecoveryProcessor); ok {
			return RTPProcessorFunc(next.Process)
		}

		return next
	}

	bound := i.remoteInterceptors(ctx)
	// Bind from the application end, so each interceptor gets the one after it.
	for idx := len(bound) - 1; idx >= i.recoveryIndex; idx-- {
		next = bound[idx].BindRemoteStream(ctx, next)
	}
	recovered := next
	for idx := i.recoveryIndex - 1; idx >= 0; idx-- {
		next = bound[idx].BindRemoteStream(ctx, next)
	}

	return &chainProcessor{arrival: next, recovered: recovered}
}

// remoteInterceptors returns the interceptors bound to an incoming stream.
func (i *Chain) remoteInterceptors(ctx *StreamInfo) []Interceptor {
	if ctx != nil && ctx.Repair && i.recovery {
		return i.interceptors[:i.recoveryIndex]
	}

	return i.interceptors
}

type chainProcessor struct {
	arrival, recovered RTPProcessor
}

func (p *chainProcessor) Process(packet []byte, attributes Attributes) error {
	return p.arrival.Process(packet, attributes)
}

func (p *chainProcessor) ProcessRecovered(packet []byte, attributes Attributes) error {
	return p.recovered.Process(packet, attributes)
}

// UnbindRemoteStream is called when the Stream is removed. It can be used to clean up any data related to that track.
func (i *Chain) UnbindRemoteStream(ctx *StreamInfo) {
	for _, interceptor := range i.remoteInterceptors(ctx) {
		interceptor.UnbindRemoteStream(ctx)
	}
}

// Close closes the Interceptor, cleaning up any data if necessary.
func (i *Chain) Close() error {
	var errs []error
	for _, interceptor := range i.interceptors {
		errs = append(errs, interceptor.Close())
	}

	return flattenErrs(errs)
}
