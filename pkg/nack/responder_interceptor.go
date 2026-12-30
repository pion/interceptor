// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

package nack

import (
	"maps"
	"sync"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/interceptor/internal/chainorder"
	"github.com/pion/interceptor/internal/ntp"
	"github.com/pion/interceptor/internal/rtpbuffer"
	"github.com/pion/interceptor/internal/validation"
	"github.com/pion/logging"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
)

// ResponderInterceptorFactory is a interceptor.Factory for a ResponderInterceptor.
type ResponderInterceptorFactory struct {
	opts []ResponderOption
}

// NewInterceptor constructs a new ResponderInterceptor.
func (r *ResponderInterceptorFactory) NewInterceptor(_ string) (interceptor.Interceptor, error) {
	responderInterceptor := &ResponderInterceptor{
		streamsFilter: streamSupportNack,
		size:          1024,
		streams:       map[uint32]*localStream{},
		rtxSequencers: map[uint32]rtp.Sequencer{},
		now:           time.Now,
	}

	for _, opt := range r.opts {
		if err := opt(responderInterceptor); err != nil {
			return nil, err
		}
	}

	if responderInterceptor.loggerFactory == nil {
		responderInterceptor.loggerFactory = logging.NewDefaultLoggerFactory()
	}
	if responderInterceptor.log == nil {
		responderInterceptor.log = responderInterceptor.loggerFactory.NewLogger("nack_responder")
	}
	if responderInterceptor.packetFactory == nil {
		responderInterceptor.packetFactory = rtpbuffer.NewPacketFactoryCopy()
	}

	if err := validation.IsPowerOfTwo(responderInterceptor.size); err != nil {
		return nil, err
	}

	return responderInterceptor, nil
}

// ResponderInterceptor responds to nack feedback messages.
type ResponderInterceptor struct {
	interceptor.NoOp
	streamsFilter func(info *interceptor.StreamInfo) bool
	size          uint16
	log           logging.LeveledLogger
	loggerFactory logging.LoggerFactory
	packetFactory rtpbuffer.PacketFactory
	now           func() time.Time

	streams map[uint32]*localStream
	// rtxSequencers numbers each RTX SSRC. Entries outlive their streams so
	// that a rebound stream continues its RTX sequence numbers.
	rtxSequencers map[uint32]rtp.Sequencer
	streamsMu     sync.Mutex
}

type localStream struct {
	rtpBuffer      *rtpbuffer.RTPBuffer
	rtpBufferMutex sync.RWMutex
	rtpWriter      interceptor.RTPWriter
	rtxSSRC        uint32
	rtxSequencer   rtp.Sequencer
	rtt            time.Duration
	rttSamples     int64
}

// NewResponderInterceptor returns a new ResponderInterceptorFactor.
func NewResponderInterceptor(opts ...ResponderOption) (*ResponderInterceptorFactory, error) {
	return &ResponderInterceptorFactory{opts}, nil
}

// BindRTCPReader lets you modify any incoming RTCP packets. It is called once per sender/receiver, however this might
// change in the future. The returned method will be called once per packet batch.
func (n *ResponderInterceptor) BindRTCPReader(reader interceptor.RTCPReader) interceptor.RTCPReader {
	return interceptor.RTCPReaderFunc(func(b []byte, a interceptor.Attributes) (int, interceptor.Attributes, error) {
		i, attr, err := reader.Read(b, a)
		if err != nil {
			return 0, nil, err
		}

		if attr == nil {
			attr = make(interceptor.Attributes)
		}
		pkts, err := attr.GetRTCPPackets(b[:i])
		if err != nil {
			return 0, nil, err
		}
		for _, rtcpPacket := range pkts {
			switch report := rtcpPacket.(type) {
			case *rtcp.ReceiverReport:
				n.updateRTT(report.Reports)
			case *rtcp.SenderReport:
				n.updateRTT(report.Reports)
			}
			nack, ok := rtcpPacket.(*rtcp.TransportLayerNack)
			if !ok {
				continue
			}

			go n.resendPackets(nack)
		}

		return i, attr, err
	})
}

// BindLocalStream lets you modify any outgoing RTP packets. It is called once for per LocalStream.
// The returned method will be called once per rtp packet.
func (n *ResponderInterceptor) BindLocalStream(
	info *interceptor.StreamInfo, writer interceptor.RTPWriter,
) interceptor.RTPWriter {
	if !n.streamsFilter(info) {
		return writer
	}

	// error is already checked in NewGeneratorInterceptor
	rtpBuffer, _ := rtpbuffer.NewRTPBuffer(n.size)
	stream := &localStream{
		rtpBuffer: rtpBuffer,
		rtpWriter: writer,
	}
	// The codec of a bound stream can change (e.g. ReplaceTrack), so pick the RTX
	// payload type from each packet's own payload type.
	rtxPayloadTypes := maps.Clone(info.RetransmissionPayloadTypes)

	n.streamsMu.Lock()
	if info.SSRCRetransmission != 0 && hasRTXPayloadType(info.PayloadTypeRetransmission, rtxPayloadTypes) {
		stream.rtxSSRC = info.SSRCRetransmission
		stream.rtxSequencer = n.rtxSequencers[stream.rtxSSRC]
		if stream.rtxSequencer == nil {
			stream.rtxSequencer = rtp.NewRandomSequencer()
			n.rtxSequencers[stream.rtxSSRC] = stream.rtxSequencer
		}
	}
	n.streams[info.SSRC] = stream
	n.streamsMu.Unlock()

	return interceptor.RTPWriterFunc(
		func(header *rtp.Header, payload []byte, attributes interceptor.Attributes) (int, error) {
			// If this packet doesn't belong to the main SSRC, do not add it to rtpBuffer
			if header.SSRC != info.SSRC {
				return writer.Write(header, payload, attributes)
			}

			rtxPayloadType := info.PayloadTypeRetransmission
			if rtxPayloadTypes != nil {
				// A codec missing from the map has no RTX; 0 resends it on the media SSRC.
				rtxPayloadType = rtxPayloadTypes[header.PayloadType]
			}

			pkt, err := n.packetFactory.NewPacket(header, payload, info.SSRCRetransmission, rtxPayloadType)
			if err != nil {
				return 0, err
			}

			stream.rtpBufferMutex.Lock()
			stream.rtpBuffer.Add(pkt)
			stream.rtpBufferMutex.Unlock()

			return writer.Write(header, payload, attributes)
		},
	)
}

// hasRTXPayloadType reports whether any packet of a stream can be retransmitted as RTX:
// with a payload type map, when the map has an RTX payload type, otherwise when
// rtxPayloadType is set.
func hasRTXPayloadType(rtxPayloadType uint8, rtxPayloadTypes map[uint8]uint8) bool {
	if rtxPayloadTypes == nil {
		return rtxPayloadType != 0
	}
	for _, payloadType := range rtxPayloadTypes {
		if payloadType != 0 {
			return true
		}
	}

	return false
}

// UnbindLocalStream is called when the Stream is removed. It can be used to clean up any data related to that track.
func (n *ResponderInterceptor) UnbindLocalStream(info *interceptor.StreamInfo) {
	n.streamsMu.Lock()
	stream, ok := n.streams[info.SSRC]
	delete(n.streams, info.SSRC)
	n.streamsMu.Unlock()

	if ok {
		stream.rtpBufferMutex.Lock()
		stream.rtpBuffer.Clear()
		stream.rtpBufferMutex.Unlock()
	}
}

// Close releases all resources held by the ResponderInterceptor.
func (n *ResponderInterceptor) Close() error {
	n.streamsMu.Lock()
	streams := n.streams
	n.streams = map[uint32]*localStream{}
	n.streamsMu.Unlock()

	for _, stream := range streams {
		stream.rtpBufferMutex.Lock()
		stream.rtpBuffer.Clear()
		stream.rtpBufferMutex.Unlock()
	}

	return nil
}

func (n *ResponderInterceptor) resendPackets(nack *rtcp.TransportLayerNack) {
	n.streamsMu.Lock()
	stream, ok := n.streams[nack.MediaSSRC]
	n.streamsMu.Unlock()
	if !ok {
		return
	}

	for i := range nack.Nacks {
		nack.Nacks[i].Range(func(seq uint16) bool {
			// save the packet under the buffer lock
			stream.rtpBufferMutex.Lock()
			packet := stream.rtpBuffer.Get(seq)
			interval := stream.rtt + 5*time.Millisecond
			stream.rtpBufferMutex.Unlock()

			if packet != nil {
				if !packet.BeginResend(n.now(), interval) {
					packet.Release()

					return true
				}
				n.resendPacket(stream, packet)
			}

			return true
		})
	}
}

func (n *ResponderInterceptor) resendPacket(stream *localStream, packet *rtpbuffer.RetainablePacket) {
	// Downstream writers may update extensions for this transmission.
	header := packet.Header().Clone()
	if stream.rtxSequencer != nil && header.SSRC == stream.rtxSSRC {
		// SRTP derives the rollover counter from the sequence numbers it encrypts,
		// so number each RTX packet as it is sent, not when it was stored.
		header.SequenceNumber = stream.rtxSequencer.NextSequenceNumber()
	}
	resend := rtpbuffer.NewResend(func(sent bool) {
		packet.EndResend(n.now(), sent)
		packet.Release()
	})
	attributes := interceptor.Attributes{rtpbuffer.ResendKey{}: resend}
	_, err := stream.rtpWriter.Write(&header, packet.Payload(), attributes)
	if err != nil {
		n.log.Warnf("failed resending nacked packet: %+v", err)
	}
	resend.Release(err == nil)
}

func (n *ResponderInterceptor) updateRTT(reports []rtcp.ReceptionReport) {
	n.streamsMu.Lock()
	defer n.streamsMu.Unlock()
	for _, report := range reports {
		stream := n.streams[report.SSRC]
		rtt := ntp.ToNTP32(n.now()) - report.LastSenderReport - report.Delay
		if stream != nil && report.LastSenderReport != 0 && rtt < 1<<31 {
			stream.rtpBufferMutex.Lock()
			stream.rttSamples++
			stream.rtt += (time.Duration(rtt)*time.Second/(1<<16) - stream.rtt) / time.Duration(stream.rttSamples)
			stream.rtpBufferMutex.Unlock()
		}
	}
}

// Position returns the registry position for this interceptor.
func (*ResponderInterceptorFactory) Position() interceptor.Position {
	return chainorder.NACKResponder.Position()
}
