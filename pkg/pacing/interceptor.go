// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

// Package pacing implements a pacing interceptor.
package pacing

import (
	"errors"
	"maps"
	"sync"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/interceptor/internal/chainorder"
	"github.com/pion/interceptor/internal/rtpbuffer"
	"github.com/pion/logging"
	"github.com/pion/rtp"
)

var (
	errPacerClosed   = errors.New("pacer closed")
	errPacerOverflow = errors.New("pacer queue overflow")
)

type pacerFactory func(initialRate, burst int) pacer

type pacer interface {
	SetRate(rate, burst int)
	Budget(time.Time) float64
	AllowN(time.Time, int) bool
}

// Option is a configuration option for pacing interceptors.
type Option func(*Interceptor) error

// InitialRate configures the initial pacing rate for interceptors created by
// the interceptor factory.
func InitialRate(rate int) Option {
	return func(i *Interceptor) error {
		i.rate = rate

		return nil
	}
}

// Interval configures the pacing interval for interceptors created by the
// interceptor factory.
func Interval(interval time.Duration) Option {
	return func(i *Interceptor) error {
		i.interval = interval

		return nil
	}
}

// WithLoggerFactory sets a logger factory for the interceptor.
func WithLoggerFactory(loggerFactory logging.LoggerFactory) Option {
	return func(i *Interceptor) error {
		i.loggerFactory = loggerFactory

		return nil
	}
}

func setPacerFactory(f pacerFactory) Option {
	return func(i *Interceptor) error {
		i.pacerFactory = f

		return nil
	}
}

// InterceptorFactory is a factory for pacing interceptors. It also keeps a map
// of interceptors created in the past by ID.
type InterceptorFactory struct {
	lock         sync.Mutex
	opts         []Option
	interceptors map[string]*Interceptor
}

// NewInterceptor returns a new InterceptorFactory.
func NewInterceptor(opts ...Option) *InterceptorFactory {
	return &InterceptorFactory{
		lock:         sync.Mutex{},
		opts:         opts,
		interceptors: map[string]*Interceptor{},
	}
}

// SetRate updates the pacing rate of the pacing interceptor with the given ID.
func (f *InterceptorFactory) SetRate(id string, r int) {
	f.lock.Lock()
	defer f.lock.Unlock()

	i, ok := f.interceptors[id]
	if !ok {
		return
	}
	i.setRate(r)
}

func (f *InterceptorFactory) remove(id string) {
	f.lock.Lock()
	defer f.lock.Unlock()
	delete(f.interceptors, id)
}

// NewInterceptor creates a new pacing interceptor.
func (f *InterceptorFactory) NewInterceptor(id string) (interceptor.Interceptor, error) {
	f.lock.Lock()
	defer f.lock.Unlock()

	interceptor := &Interceptor{
		NoOp:      interceptor.NoOp{},
		interval:  5 * time.Millisecond,
		queueSize: 1_000_000,
		pacerFactory: func(initialRate, burst int) pacer {
			return newRateLimitPacer(initialRate, burst)
		},
		limit:    nil,
		queue:    nil,
		rateLock: sync.Mutex{},
		rate:     1_000_000,
		mtu:      1500,
		closed:   make(chan struct{}),
		wg:       sync.WaitGroup{},
		id:       id,
		onClose:  f.remove,
	}
	for _, opt := range f.opts {
		if err := opt(interceptor); err != nil {
			return nil, err
		}
	}
	if interceptor.loggerFactory == nil {
		interceptor.loggerFactory = logging.NewDefaultLoggerFactory()
	}
	interceptor.log = interceptor.loggerFactory.NewLogger("pacer_interceptor")
	interceptor.limit = interceptor.pacerFactory(
		interceptor.rate,
		burst(interceptor.rate, interceptor.interval, 8*interceptor.mtu),
	)
	interceptor.queue = make(chan packet, interceptor.queueSize)

	f.interceptors[id] = interceptor

	interceptor.wg.Add(1)
	go func() {
		defer interceptor.wg.Done()
		interceptor.loop()
	}()

	return interceptor, nil
}

// Interceptor implements packet pacing using a token bucket filter and sends
// packets at a fixed interval.
type Interceptor struct {
	interceptor.NoOp
	log           logging.LeveledLogger
	loggerFactory logging.LoggerFactory

	// config
	interval     time.Duration
	queueSize    int
	pacerFactory pacerFactory

	// limiter and queue
	limit     pacer
	queue     chan packet
	queueLock sync.Mutex

	rateLock sync.Mutex
	rate     int
	mtu      int

	// shutdown
	closed  chan struct{}
	wg      sync.WaitGroup
	id      string
	onClose func(string)
}

// burst calculates the burst size required to reach the given rate at the
// given pacing interval. It is one interval's worth of tokens plus minBurst
// bits of headroom, so that a packet of minBurst bits can always be sent and
// the tokens left over after a tick are carried into the next one instead of
// being clamped away.
func burst(rate int, interval time.Duration, minBurst int) int {
	if interval <= 0 {
		interval = time.Millisecond
	}

	return minBurst + int(float64(rate)*interval.Seconds())
}

// setRate updates the pacing rate and burst of the rate limiter.
func (i *Interceptor) setRate(r int) {
	i.rateLock.Lock()
	defer i.rateLock.Unlock()

	i.rate = r
	i.limit.SetRate(r, burst(r, i.interval, 8*i.mtu))
}

func (i *Interceptor) growMTU(bytes int) {
	i.rateLock.Lock()
	defer i.rateLock.Unlock()

	if bytes <= i.mtu {
		return
	}
	i.mtu = bytes
	i.limit.SetRate(i.rate, burst(i.rate, i.interval, 8*bytes))
}

// BindLocalStream implements interceptor.Interceptor.
func (i *Interceptor) BindLocalStream(
	info *interceptor.StreamInfo,
	writer interceptor.RTPWriter,
) interceptor.RTPWriter {
	return interceptor.RTPWriterFunc(func(
		header *rtp.Header,
		payload []byte,
		attributes interceptor.Attributes,
	) (int, error) {
		i.queueLock.Lock()
		defer i.queueLock.Unlock()
		select {
		case <-i.closed:
			return 0, errPacerClosed
		default:
		}
		resend, _ := attributes[rtpbuffer.ResendKey{}].(*rtpbuffer.Resend)
		hdr := header.Clone()
		pay := make([]byte, len(payload))
		copy(pay, payload)
		attr := maps.Clone(attributes)
		resend.Retain()
		select {
		case i.queue <- packet{
			writer:     writer,
			header:     &hdr,
			payload:    pay,
			attributes: attr,
			resend:     resend,
		}:
		default:
			resend.Release(false)

			return 0, errPacerOverflow
		}

		return header.MarshalSize() + len(payload) + int(header.PaddingSize), nil
	})
}

// Close implements interceptor.Interceptor.
func (i *Interceptor) Close() error {
	i.queueLock.Lock()
	select {
	case <-i.closed:
	default:
		close(i.closed)
		close(i.queue)
		i.onClose(i.id)
	}
	i.queueLock.Unlock()
	i.wg.Wait()

	return nil
}

func (i *Interceptor) loop() {
	ticker := time.NewTicker(i.interval)
	defer ticker.Stop()
	queue := make([]packet, 0)
	defer func() { i.releaseQueue(queue) }()
	for {
		select {
		case now := <-ticker.C:
			for len(queue) > 0 && i.limit.Budget(now) >= 8*float64(queue[0].len()) {
				next := queue[0]
				i.limit.AllowN(now, 8*next.len())
				_, err := next.writer.Write(next.header, next.payload, next.attributes)
				if err != nil {
					i.log.Warnf("error on writing RTP packet: %v", err)
				}
				queue[0], queue = packet{}, queue[1:]
				next.resend.Release(err == nil)
			}
		case pkt, ok := <-i.queue:
			if !ok {
				return
			}
			i.growMTU(pkt.len())
			queue = append(queue, pkt)
		case <-i.closed:
			return
		}
	}
}

func (i *Interceptor) releaseQueue(queue []packet) {
	for _, pkt := range queue {
		pkt.resend.Release(false)
	}
	for pkt := range i.queue {
		pkt.resend.Release(false)
	}
}

type packet struct {
	writer     interceptor.RTPWriter
	header     *rtp.Header
	payload    []byte
	attributes interceptor.Attributes
	resend     *rtpbuffer.Resend
}

func (p *packet) len() int {
	return p.header.MarshalSize() + len(p.payload) + int(p.header.PaddingSize)
}

// Position returns the registry position for this interceptor.
func (*InterceptorFactory) Position() interceptor.Position { return chainorder.Pacing.Position() }
