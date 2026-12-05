// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

package twcc

import (
	"errors"
	"math/rand"
	"strings"
	"sync"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/interceptor/internal/chainorder"
	"github.com/pion/logging"
	"github.com/pion/rtp"
)

// SenderInterceptorFactory is a interceptor.Factory for a SenderInterceptor.
type SenderInterceptorFactory struct {
	opts []Option
}

var errClosed = errors.New("interceptor is closed")

// NewInterceptor constructs a new SenderInterceptor.
func (s *SenderInterceptorFactory) NewInterceptor(_ string) (interceptor.Interceptor, error) {
	senderInterceptor := &SenderInterceptor{
		packetChan: make(chan packet),
		close:      make(chan struct{}),
		interval:   100 * time.Millisecond,
		now:        time.Now,
		newTicker: func(d time.Duration) Ticker {
			return &timeTicker{time.NewTicker(d)}
		},
	}

	for _, opt := range s.opts {
		err := opt(senderInterceptor)
		if err != nil {
			return nil, err
		}
	}

	senderInterceptor.startTime = senderInterceptor.now()

	if senderInterceptor.loggerFactory == nil {
		senderInterceptor.loggerFactory = logging.NewDefaultLoggerFactory()
	}
	if senderInterceptor.log == nil {
		senderInterceptor.log = senderInterceptor.loggerFactory.NewLogger("twcc_sender_interceptor")
	}

	return senderInterceptor, nil
}

// NewSenderInterceptor returns a new SenderInterceptorFactory configured with the given options.
func NewSenderInterceptor(opts ...Option) (*SenderInterceptorFactory, error) {
	return &SenderInterceptorFactory{opts: opts}, nil
}

// SenderInterceptor sends transport wide congestion control reports as specified in:
// https://datatracker.ietf.org/doc/html/draft-holmer-rmcat-transport-wide-cc-extensions-01
type SenderInterceptor struct {
	interceptor.NoOp

	log           logging.LeveledLogger
	loggerFactory logging.LoggerFactory

	m     sync.Mutex
	wg    sync.WaitGroup
	close chan struct{}

	interval  time.Duration
	startTime time.Time
	now       func() time.Time
	newTicker TickerFactory

	recorder   *Recorder
	packetChan chan packet
}

// An Option is a function that can be used to configure a SenderInterceptor.
type Option func(*SenderInterceptor) error

// SendInterval sets the interval at which the interceptor
// will send new feedback reports.
func SendInterval(interval time.Duration) Option {
	return func(s *SenderInterceptor) error {
		s.interval = interval

		return nil
	}
}

// WithLoggerFactory sets the logger factory for the interceptor.
func WithLoggerFactory(loggerFactory logging.LoggerFactory) Option {
	return func(s *SenderInterceptor) error {
		s.loggerFactory = loggerFactory

		return nil
	}
}

// SendNow sets an alternative for the time.Now function.
func SendNow(f func() time.Time) Option {
	return func(s *SenderInterceptor) error {
		s.now = f

		return nil
	}
}

// SendTicker sets an alternative for the time.NewTicker function.
func SendTicker(f TickerFactory) Option {
	return func(s *SenderInterceptor) error {
		s.newTicker = f

		return nil
	}
}

// BindRTCPWriter lets you modify any outgoing RTCP packets. It is called once per PeerConnection. The returned method
// will be called once per packet batch.
func (s *SenderInterceptor) BindRTCPWriter(writer interceptor.RTCPWriter) interceptor.RTCPWriter {
	s.m.Lock()
	defer s.m.Unlock()

	s.recorder = NewRecorder(rand.Uint32()) // #nosec

	if s.isClosed() {
		return writer
	}

	s.wg.Add(1)

	go s.loop(writer)

	return writer
}

type packet struct {
	hdr            *rtp.Header
	sequenceNumber uint16
	arrivalTime    int64
	ssrc           uint32
	repair         bool
}

// isRepair also recognizes RTX and FlexFEC when the caller omits the repair flag.
func isRepair(info *interceptor.StreamInfo) bool {
	if info.Repair {
		return true
	}
	_, subtype, _ := strings.Cut(strings.ToLower(info.MimeType), "/")

	return subtype == "rtx" || strings.HasPrefix(subtype, "flexfec")
}

// BindRemoteStream lets you modify any incoming RTP packets.
// It is called once for per RemoteStream. The returned method
// will be called once per rtp packet.
//
//nolint:cyclop
func (s *SenderInterceptor) BindRemoteStream(
	info *interceptor.StreamInfo, next interceptor.RTPProcessor,
) interceptor.RTPProcessor {
	var hdrExtID uint8
	for _, e := range info.RTPHeaderExtensions {
		if e.URI == transportCCURI {
			hdrExtID = uint8(e.ID) //nolint:gosec // G115

			break
		}
	}
	if hdrExtID == 0 { // Don't try to read header extension if ID is 0, because 0 is an invalid extension ID
		return next
	}
	repair := isRepair(info)

	return interceptor.RTPProcessorFunc(
		func(buf []byte, attr interceptor.Attributes) error {
			if attr == nil {
				attr = make(interceptor.Attributes)
			}
			header, err := attr.GetRTPHeader(buf)
			if err != nil {
				return err
			}
			var tccExt rtp.TransportCCExtension
			if ext := header.GetExtension(hdrExtID); ext != nil {
				err = tccExt.Unmarshal(ext)
				if err != nil {
					return err
				}

				p := packet{
					hdr:            header,
					sequenceNumber: tccExt.TransportSequence,
					arrivalTime:    s.now().Sub(s.startTime).Microseconds(),
					ssrc:           info.SSRC,
					repair:         repair,
				}
				select {
				case <-s.close:
					return errClosed
				case s.packetChan <- p:
				}
			}

			return next.Process(buf, attr)
		},
	)
}

// Close closes the interceptor.
func (s *SenderInterceptor) Close() error {
	defer s.wg.Wait()
	s.m.Lock()
	defer s.m.Unlock()

	if !s.isClosed() {
		close(s.close)
	}

	return nil
}

func (s *SenderInterceptor) isClosed() bool {
	select {
	case <-s.close:
		return true
	default:
		return false
	}
}

func (s *SenderInterceptor) loop(writer interceptor.RTCPWriter) {
	defer s.wg.Done()

	select {
	case <-s.close:
		return
	case p := <-s.packetChan:
		s.record(p)
	}

	ticker := s.newTicker(s.interval)
	for {
		select {
		case <-s.close:
			ticker.Stop()

			return
		case p := <-s.packetChan:
			s.record(p)

		case <-ticker.Ch():
			// build and send twcc
			pkts := s.recorder.BuildFeedbackPacket()
			if len(pkts) == 0 {
				continue
			}
			if _, err := writer.Write(pkts, nil); err != nil {
				s.log.Error(err.Error())
			}
		}
	}
}

// record keeps the feedback's media SSRC on a media stream once one has been seen,
// as senders may not route feedback for an RTX or FlexFEC SSRC.
func (s *SenderInterceptor) record(p packet) {
	if p.repair && s.recorder.mediaSSRC != 0 {
		s.recorder.record(p.sequenceNumber, p.arrivalTime)

		return
	}
	s.recorder.Record(p.ssrc, p.sequenceNumber, p.arrivalTime)
}

// Position returns the registry position for this interceptor.
func (*SenderInterceptorFactory) Position() interceptor.Position {
	return chainorder.TWCCSender.Position()
}
