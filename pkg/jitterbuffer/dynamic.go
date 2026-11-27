// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

package jitterbuffer

import (
	"math"
	"time"

	"github.com/pion/rtp"
)

const (
	defaultDynamicMinPackets   = 1
	defaultDynamicStepPackets  = 5
	defaultUnderflowsPerMinute = 3
	defaultTargetDuration      = 100 * time.Millisecond
	underflowWindow            = time.Minute
	packetSizeEWMAWeight       = 16
	packetSpacingEWMAWeight    = 16
)

// DynamicLengthConfig configures WithDynamicLength. Zero fields use defaults.
type DynamicLengthConfig struct {
	// MinPackets is the smallest length. Default 1.
	MinPackets uint16
	// MaxPackets is the largest length. Default and cap: the buffer size (see WithSize).
	MaxPackets uint16
	// StepPackets is how much the length grows per adjustment. Default 5.
	StepPackets uint16
	// UnderflowsPerMinute is the number of underflows within a trailing minute
	// that grows the length. Default 3.
	UnderflowsPerMinute uint16
}

// WithDynamicLength makes the buffer length adapt to the stream:
//
//   - The base length covers the target duration (see WithTargetDuration) of
//     media. With a positive target bitrate (see WithConstantBitrate and
//     SetTargetBitrate) it is ceil(bitrate * duration / (8 * average packet
//     MarshalSize())). Otherwise, if WithTargetDuration and WithClockRate are
//     both given, it is ceil(duration * packets per second of media), measured
//     from RTP timestamps. Otherwise it is the static count from
//     WithMinimumPacketCount.
//   - Each time UnderflowsPerMinute underflows occur within a trailing minute,
//     StepPackets is added to the length permanently. The total is clamped to
//     [MinPackets, MaxPackets].
//   - Changes to the length never interrupt playout. Only an underflow (a pop
//     from an empty buffer) returns the buffer to Buffering, so playout resumes
//     once it has refilled to the current length.
//   - A lost packet is skipped at playout time instead of stalling Pop.
//
// Clear(true) resets the growth and the measured packet size and spacing; the
// target bitrate, duration and clock rate are kept.
func WithDynamicLength(cfg DynamicLengthConfig) Option {
	return func(jb *JitterBuffer) {
		jb.dynamicCfg = &cfg
	}
}

// WithConstantBitrate sizes a dynamic buffer from a bitrate in bits per second
// (see WithDynamicLength), enabling dynamic mode with the default
// configuration if WithDynamicLength is not given. It sets the initial target
// bitrate; SetTargetBitrate may change it later.
func WithConstantBitrate(bps int) Option {
	return func(jb *JitterBuffer) {
		jb.bitrate = bps
		jb.enableDynamic()
	}
}

// WithTargetDuration sets how much media a dynamic buffer holds before playout
// starts (see WithDynamicLength), enabling dynamic mode with the default
// configuration if WithDynamicLength is not given. Without a target bitrate the
// length is measured in stream time, which needs WithClockRate. When sizing
// from a bitrate the default is 100ms.
func WithTargetDuration(duration time.Duration) Option {
	return func(jb *JitterBuffer) {
		jb.targetDuration = duration
		jb.enableDynamic()
	}
}

// WithClockRate sets the RTP clock rate in Hz used to size a dynamic buffer
// from stream time (see WithTargetDuration). It does not enable dynamic mode
// by itself. The ReceiverInterceptor sets it from each stream's ClockRate.
func WithClockRate(hz uint32) Option {
	return func(jb *JitterBuffer) {
		jb.clockRate = hz
	}
}

func withDynamicDefaults() Option {
	return func(jb *JitterBuffer) {
		jb.enableDynamic()
	}
}

func (jb *JitterBuffer) enableDynamic() {
	if jb.dynamicCfg == nil {
		jb.dynamicCfg = &DynamicLengthConfig{}
	}
}

type dynamicLength struct {
	cfg           DynamicLengthConfig
	duration      time.Duration
	clockRate     uint32
	baseCount     uint16
	extra         uint16
	underflows    []time.Time
	avgPacketSize float64
	// avgTicksPerPacket is the average RTP timestamp advance per packet, taken
	// from packets in sequence order. Packets sharing a timestamp (one video
	// frame) split the advance to the next timestamp between them. The first
	// samples are averaged equally, so a stream opening with a large keyframe
	// does not seed it.
	avgTicksPerPacket float64
	spacingSamples    uint16
	lastTimestamp     uint32
	timestampPackets  uint32
	now               func() time.Time
}

func newDynamicLength(
	cfg DynamicLengthConfig, duration time.Duration, clockRate uint32, baseCount, bufferSize uint16,
) *dynamicLength {
	if cfg.MinPackets == 0 {
		cfg.MinPackets = defaultDynamicMinPackets
	}
	if cfg.MaxPackets == 0 || cfg.MaxPackets > bufferSize {
		cfg.MaxPackets = bufferSize
	}
	cfg.MinPackets = min(cfg.MinPackets, cfg.MaxPackets)
	if cfg.StepPackets == 0 {
		cfg.StepPackets = defaultDynamicStepPackets
	}
	if cfg.UnderflowsPerMinute == 0 {
		cfg.UnderflowsPerMinute = defaultUnderflowsPerMinute
	}

	return &dynamicLength{
		cfg: cfg, duration: max(duration, 0), clockRate: clockRate, baseCount: baseCount, now: time.Now,
	}
}

func (d *dynamicLength) observe(packet *rtp.Packet) {
	size := float64(packet.MarshalSize())
	if d.avgPacketSize == 0 {
		d.avgPacketSize = size
	} else {
		d.avgPacketSize += (size - d.avgPacketSize) / packetSizeEWMAWeight
	}
}

// observeTimestamp is called for each packet in sequence order.
func (d *dynamicLength) observeTimestamp(timestamp uint32) {
	if d.timestampPackets > 0 && timestamp == d.lastTimestamp {
		d.timestampPackets++

		return
	}
	if advance := timestamp - d.lastTimestamp; d.timestampPackets > 0 && advance < math.MaxInt32 {
		ticks := float64(advance) / float64(d.timestampPackets)
		d.spacingSamples = min(d.spacingSamples+1, packetSpacingEWMAWeight)
		d.avgTicksPerPacket += (ticks - d.avgTicksPerPacket) / float64(d.spacingSamples)
	}
	d.lastTimestamp = timestamp
	d.timestampPackets = 1
}

// breakTimestamps stops the next packet being measured against the previous
// one, as packets between them were skipped.
func (d *dynamicLength) breakTimestamps() {
	d.timestampPackets = 0
}

func (d *dynamicLength) target(bitrate int) uint16 {
	base := min(d.baseCount, d.cfg.MaxPackets)
	if packets, ok := d.sizedBase(bitrate); ok {
		base = uint16(min(packets, float64(d.cfg.MaxPackets)))
	}
	total := base + min(d.extra, d.cfg.MaxPackets-base)

	return max(total, d.cfg.MinPackets)
}

func (d *dynamicLength) sizedBase(bitrate int) (float64, bool) {
	if bitrate > 0 && d.avgPacketSize > 0 {
		duration := d.duration
		if duration == 0 {
			duration = defaultTargetDuration
		}

		return math.Ceil(float64(bitrate) * duration.Seconds() / (8 * d.avgPacketSize)), true
	}
	if d.duration > 0 && d.clockRate > 0 && d.avgTicksPerPacket > 0 {
		ticks := float64(int64(d.duration) * int64(d.clockRate) / int64(time.Second))

		return math.Ceil(ticks / d.avgTicksPerPacket), true
	}

	return 0, false
}

func (d *dynamicLength) onUnderflow() {
	now := d.now()
	expired := 0
	for expired < len(d.underflows) && !now.Before(d.underflows[expired].Add(underflowWindow)) {
		expired++
	}
	d.underflows = append(d.underflows[expired:], now)
	if len(d.underflows) < int(d.cfg.UnderflowsPerMinute) {
		return
	}
	d.extra += min(d.cfg.StepPackets, d.cfg.MaxPackets-d.extra)
	d.underflows = d.underflows[:0]
}

func (d *dynamicLength) reset() {
	d.extra = 0
	d.avgPacketSize = 0
	d.avgTicksPerPacket = 0
	d.spacingSamples = 0
	d.timestampPackets = 0
	d.underflows = d.underflows[:0]
}
