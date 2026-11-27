// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

package jitterbuffer

import (
	"math/rand/v2"
	"testing"
	"time"

	"github.com/pion/interceptor/internal/rtpbuffer"
	"github.com/pion/interceptor/internal/test"
	"github.com/pion/rtp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const dynPacketSize = 1000

func dynPacket(seq uint16) *rtp.Packet {
	return &rtp.Packet{
		Header:  rtp.Header{Version: 2, SequenceNumber: seq, Timestamp: uint32(seq) * 90},
		Payload: make([]byte, dynPacketSize-12),
	}
}

func withMockClock(jb *JitterBuffer) *test.MockTime {
	clock := &test.MockTime{}
	clock.SetNow(time.Unix(0, 0))
	jb.dynamic.now = clock.Now

	return clock
}

func pushSeqs(jb *JitterBuffer, seqs ...uint16) {
	for _, seq := range seqs {
		jb.Push(dynPacket(seq))
	}
}

func popSeqs(t *testing.T, jb *JitterBuffer, want ...uint16) {
	t.Helper()
	for _, seq := range want {
		pkt, err := jb.Pop()
		require.NoError(t, err)
		require.Equal(t, seq, pkt.SequenceNumber)
	}
}

// underflowCycle pushes count packets from seq, pops them all, then pops once
// more at the given offset from time zero. It returns the next sequence number.
func underflowCycle(t *testing.T, jb *JitterBuffer, clock *test.MockTime, seq, count uint16, at time.Duration) uint16 {
	t.Helper()
	for i := range count {
		jb.Push(dynPacket(seq + i))
	}
	require.Equal(t, Emitting, jb.state)
	for i := range count {
		popSeqs(t, jb, seq+i)
	}
	clock.SetNow(time.Unix(0, 0).Add(at))
	_, err := jb.Pop()
	require.ErrorIs(t, err, ErrNotFound)
	require.Equal(t, Buffering, jb.state)

	return seq + count
}

func TestDynamicLengthBandwidthSizing(t *testing.T) {
	assert.Equal(t, dynPacketSize, dynPacket(0).MarshalSize())

	for _, tc := range []struct {
		bitrate  int
		max      uint16
		expected uint16
	}{
		{500_000, 0, 7},
		{1_000_000, 0, 13},
		{4_000_000, 0, 50},
		{0, 0, 50},
		{100_000_000, 256, 256},
		{1_000_000_000, 0, 1024},
	} {
		jb := New(
			WithDynamicLength(DynamicLengthConfig{MinPackets: 1, MaxPackets: tc.max}),
			WithTargetDuration(100*time.Millisecond),
			WithConstantBitrate(tc.bitrate),
		)
		jb.Push(dynPacket(0))
		assert.Equal(t, tc.expected, jb.minStartCount, "bitrate %d", tc.bitrate)
	}

	t.Run("bitrate change while buffering", func(t *testing.T) {
		jb := New(WithConstantBitrate(1_000_000))
		jb.Push(dynPacket(0))
		assert.Equal(t, uint16(13), jb.minStartCount)

		jb.SetTargetBitrate(4_000_000)
		assert.Equal(t, uint16(50), jb.minStartCount)
		for seq := range uint16(49) {
			jb.Push(dynPacket(seq + 1))
			if seq < 48 {
				assert.Equal(t, Buffering, jb.state)
			}
		}
		assert.Equal(t, uint16(50), jb.minStartCount)
		assert.Equal(t, Emitting, jb.state)
	})

	t.Run("increase while emitting keeps playing until empty", func(t *testing.T) {
		jb := New(WithConstantBitrate(1_000_000))
		pushSeqs(jb, 0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12)
		require.Equal(t, Emitting, jb.state)

		jb.SetTargetBitrate(4_000_000)
		assert.Equal(t, uint16(50), jb.minStartCount)
		assert.Equal(t, Emitting, jb.state)
		pushSeqs(jb, 13)
		popSeqs(t, jb, 0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13)
		assert.Equal(t, Emitting, jb.state)

		_, err := jb.Pop()
		require.ErrorIs(t, err, ErrNotFound)
		assert.Equal(t, Buffering, jb.state)
		for seq := range uint16(49) {
			jb.Push(dynPacket(seq + 14))
		}
		assert.Equal(t, Buffering, jb.state)
		pushSeqs(jb, 63)
		assert.Equal(t, Emitting, jb.state)
	})

	t.Run("decrease while emitting keeps playing", func(t *testing.T) {
		jb := New(WithConstantBitrate(4_000_000))
		for seq := range uint16(50) {
			jb.Push(dynPacket(seq))
		}
		require.Equal(t, Emitting, jb.state)

		jb.SetTargetBitrate(1_000_000)
		assert.Equal(t, uint16(13), jb.minStartCount)
		assert.Equal(t, Emitting, jb.state)
		assert.Equal(t, uint16(50), jb.Length())
	})

	t.Run("decrease while buffering starts playout", func(t *testing.T) {
		jb := New(WithConstantBitrate(4_000_000))
		for seq := range uint16(20) {
			jb.Push(dynPacket(seq))
		}
		require.Equal(t, Buffering, jb.state)

		jb.SetTargetBitrate(1_000_000)
		assert.Equal(t, Emitting, jb.state)
	})
}

func TestDynamicLengthBitrateChangeEvent(t *testing.T) {
	jb := New(WithConstantBitrate(1_000_000))
	var seen []int
	jb.Listen(BitrateChange, func(_ Event, jb *JitterBuffer) {
		seen = append(seen, jb.TargetBitrate())
	})

	jb.SetTargetBitrate(1_000_000)
	assert.Empty(t, seen)
	assert.Zero(t, jb.Stats().BitrateChangeCount())

	jb.SetTargetBitrate(2_000_000)
	jb.SetTargetBitrate(500_000)
	assert.Equal(t, []int{2_000_000, 500_000}, seen)
	assert.Equal(t, uint32(2), jb.Stats().BitrateChangeCount())

	jb.Clear(true)
	assert.Zero(t, jb.Stats().BitrateChangeCount())
	assert.Equal(t, 500_000, jb.TargetBitrate())

	t.Run("non-dynamic buffer", func(t *testing.T) {
		jb := New(WithMinimumPacketCount(7))
		jb.SetTargetBitrate(1_000_000)
		assert.Nil(t, jb.dynamic)
		assert.Equal(t, uint32(1), jb.Stats().BitrateChangeCount())
		pushSeqs(jb, 0)
		assert.Equal(t, uint16(7), jb.minStartCount)
	})
}

// videoPacket builds packet seq of a 30fps stream at 90kHz with perFrame
// packets per frame.
func videoPacket(seq, perFrame uint16) *rtp.Packet {
	pkt := dynPacket(seq)
	pkt.Timestamp = uint32(seq/perFrame) * 3000

	return pkt
}

func TestDynamicLengthStreamTime(t *testing.T) {
	t.Run("one packet per timestamp", func(t *testing.T) {
		jb := New(WithClockRate(90000), WithTargetDuration(20*time.Millisecond))
		pushSeqs(jb, 0)
		assert.Equal(t, uint16(50), jb.minStartCount)
		for seq := range uint16(18) {
			jb.Push(dynPacket(seq + 1))
			assert.Equal(t, uint16(20), jb.minStartCount)
			assert.Equal(t, Buffering, jb.state)
		}
		pushSeqs(jb, 19)
		assert.Equal(t, Emitting, jb.state)
	})

	t.Run("several packets per frame", func(t *testing.T) {
		jb := New(WithClockRate(90000), WithTargetDuration(100*time.Millisecond))
		for seq := range uint16(4) {
			jb.Push(videoPacket(seq, 3))
		}
		assert.InDelta(t, 1000, jb.dynamic.avgTicksPerPacket, 1e-9)
		assert.Equal(t, uint16(9), jb.minStartCount)
	})

	t.Run("opening keyframe does not seed the spacing", func(t *testing.T) {
		jb := New(WithClockRate(90000), WithTargetDuration(100*time.Millisecond), WithSize(64))
		seq := uint16(0)
		for frame := range uint32(17) {
			packets := 3
			if frame == 0 {
				packets = 12
			}
			for range packets {
				pkt := dynPacket(seq)
				pkt.Timestamp = frame * 3000
				jb.Push(pkt)
				seq++
			}
		}
		assert.InDelta(t, (250+15*1000)/16.0, jb.dynamic.avgTicksPerPacket, 1e-9)
		assert.Equal(t, uint16(10), jb.minStartCount)
	})

	t.Run("target follows the stream while emitting", func(t *testing.T) {
		jb := New(WithClockRate(90000), WithTargetDuration(10*time.Millisecond))
		pushSeqs(jb, 0, 1, 2, 3, 4, 5, 6, 7, 8, 9)
		require.Equal(t, Emitting, jb.state)
		require.Equal(t, uint16(10), jb.minStartCount)

		for seq := range uint16(100) {
			pkt := dynPacket(seq + 10)
			pkt.Timestamp = 900 + uint32(seq)*45
			jb.Push(pkt)
		}
		assert.Equal(t, uint16(20), jb.minStartCount)
		assert.Equal(t, Emitting, jb.state)
	})

	t.Run("without a clock rate uses static count", func(t *testing.T) {
		jb := New(WithMinimumPacketCount(7), WithTargetDuration(20*time.Millisecond))
		pushSeqs(jb, 0, 1, 2)
		assert.Equal(t, uint16(7), jb.minStartCount)
	})

	t.Run("clock rate alone is not dynamic", func(t *testing.T) {
		jb := New(WithClockRate(90000))
		assert.Nil(t, jb.dynamic)
	})

	t.Run("bitrate takes precedence", func(t *testing.T) {
		jb := New(WithClockRate(90000), WithTargetDuration(20*time.Millisecond), WithConstantBitrate(4_000_000))
		pushSeqs(jb, 0, 1)
		assert.Equal(t, uint16(10), jb.minStartCount)
		jb.SetTargetBitrate(0)
		assert.Equal(t, uint16(20), jb.minStartCount)
	})

	t.Run("skipped packets are not measured", func(t *testing.T) {
		jb := New(WithClockRate(90000), WithTargetDuration(3*time.Millisecond))
		pushSeqs(jb, 0, 1, 2, 4, 5)
		popSeqs(t, jb, 0, 1, 2, 4, 5)
		assert.Equal(t, uint32(1), jb.stats.skippedCount)
		assert.InDelta(t, 90, jb.dynamic.avgTicksPerPacket, 1e-9)
	})

	t.Run("Clear(true) resets the measurement", func(t *testing.T) {
		jb := New(WithClockRate(90000), WithTargetDuration(20*time.Millisecond))
		pushSeqs(jb, 0, 1)
		require.Equal(t, uint16(20), jb.minStartCount)
		jb.Clear(true)
		assert.Equal(t, uint16(50), jb.minStartCount)
		assert.Zero(t, jb.dynamic.avgTicksPerPacket)
	})
}

func newGrowthBuffer(cfg DynamicLengthConfig) (*JitterBuffer, *test.MockTime) {
	jb := New(WithMinimumPacketCount(4), WithDynamicLength(cfg))

	return jb, withMockClock(jb)
}

func TestDynamicLengthUnderflowGrowth(t *testing.T) {
	cfg := DynamicLengthConfig{UnderflowsPerMinute: 3, StepPackets: 5}

	t.Run("growth", func(t *testing.T) {
		jb, clock := newGrowthBuffer(cfg)
		seq := underflowCycle(t, jb, clock, 0, 4, 0)
		assert.Equal(t, uint16(4), jb.minStartCount)
		seq = underflowCycle(t, jb, clock, seq, 4, 10*time.Second)
		assert.Equal(t, uint16(4), jb.minStartCount)
		seq = underflowCycle(t, jb, clock, seq, 4, 20*time.Second)
		assert.Equal(t, uint16(9), jb.minStartCount)

		for i := range uint16(8) {
			jb.Push(dynPacket(seq + i))
		}
		assert.Equal(t, Buffering, jb.state)
		jb.Push(dynPacket(seq + 8))
		assert.Equal(t, Emitting, jb.state)
	})

	t.Run("window expiry", func(t *testing.T) {
		jb, clock := newGrowthBuffer(cfg)
		seq := uint16(0)
		for _, at := range []time.Duration{0, 30 * time.Second, 61 * time.Second} {
			seq = underflowCycle(t, jb, clock, seq, 4, at)
		}
		assert.Equal(t, uint16(4), jb.minStartCount)
		underflowCycle(t, jb, clock, seq, 4, 62*time.Second)
		assert.Equal(t, uint16(9), jb.minStartCount)
	})

	t.Run("cap", func(t *testing.T) {
		jb, clock := newGrowthBuffer(DynamicLengthConfig{MaxPackets: 10, UnderflowsPerMinute: 1, StepPackets: 5})
		seq := uint16(0)
		for _, want := range []uint16{9, 10, 10} {
			seq = underflowCycle(t, jb, clock, seq, jb.minStartCount, 0)
			assert.Equal(t, want, jb.minStartCount)
		}
	})

	t.Run("PopAtTimestamp drain", func(t *testing.T) {
		jb := New(WithMinimumPacketCount(3), WithDynamicLength(cfg))
		pushSeqs(jb, 0, 1, 2, 3, 4)
		_, err := jb.PopAtTimestamp(0)
		require.NoError(t, err)
		_, err = jb.PopAtTimestamp(0)
		require.ErrorIs(t, err, ErrNotFound)
		assert.Equal(t, Emitting, jb.state)
		assert.Equal(t, uint32(1), jb.stats.underflowCount)
		assert.Empty(t, jb.dynamic.underflows)
	})

	t.Run("non-dynamic buffer", func(t *testing.T) {
		jb := New(WithMinimumPacketCount(1))
		pushSeqs(jb, 0)
		popSeqs(t, jb, 0)
		_, err := jb.Pop()
		require.ErrorIs(t, err, ErrNotFound)
		assert.Equal(t, Emitting, jb.state)
	})
}

func TestDynamicLengthLossSkip(t *testing.T) {
	newBuffer := func(minCount uint16, opts ...Option) *JitterBuffer {
		return New(append([]Option{WithMinimumPacketCount(minCount), WithDynamicLength(DynamicLengthConfig{})}, opts...)...)
	}

	t.Run("skip while emitting", func(t *testing.T) {
		jb := newBuffer(3)
		pushSeqs(jb, 0, 1, 2, 4, 5)
		popSeqs(t, jb, 0, 1, 2, 4)
		assert.Equal(t, uint32(1), jb.stats.skippedCount)
		assert.Equal(t, uint32(0), jb.stats.underflowCount)

		pushSeqs(jb, 3)
		popSeqs(t, jb, 5)
		assert.Equal(t, uint32(2), jb.stats.outOfOrderCount)
		_, err := jb.Pop()
		require.ErrorIs(t, err, ErrNotFound)
		assert.Equal(t, Buffering, jb.state)
		assert.Equal(t, uint32(1), jb.stats.underflowCount)
	})

	t.Run("skip while buffering", func(t *testing.T) {
		jb := newBuffer(4)
		pushSeqs(jb, 0, 2, 3, 4)
		require.Equal(t, Emitting, jb.state)
		popSeqs(t, jb, 0, 2, 3, 4)
	})

	t.Run("consecutive losses", func(t *testing.T) {
		jb := newBuffer(3)
		pushSeqs(jb, 0, 1, 2, 6)
		popSeqs(t, jb, 0, 1, 2, 6)
		assert.Equal(t, uint32(3), jb.stats.skippedCount)
	})

	t.Run("duplicates", func(t *testing.T) {
		jb := newBuffer(3)
		pushSeqs(jb, 0, 1, 1, 2)
		popSeqs(t, jb, 0, 1, 2)
		assert.Equal(t, uint32(0), jb.stats.skippedCount)
	})

	t.Run("wraparound", func(t *testing.T) {
		jb := newBuffer(3)
		pushSeqs(jb, 65534, 65535, 1, 2)
		popSeqs(t, jb, 65534, 65535, 1, 2)
		assert.Equal(t, uint32(1), jb.stats.skippedCount)
	})

	t.Run("gap beyond buffer size", func(t *testing.T) {
		jb := newBuffer(1, WithSize(16))
		pushSeqs(jb, 0)
		popSeqs(t, jb, 0)
		pushSeqs(jb, 20)
		popSeqs(t, jb, 20)
		assert.Equal(t, uint32(19), jb.stats.skippedCount)
	})

	t.Run("gap at half the sequence space", func(t *testing.T) {
		jb := newBuffer(1)
		pushSeqs(jb, 0)
		popSeqs(t, jb, 0)
		pushSeqs(jb, 30000, rtpbuffer.Uint16SizeHalf)
		popSeqs(t, jb, rtpbuffer.Uint16SizeHalf)
		assert.Equal(t, uint32(rtpbuffer.Uint16SizeHalf-1), jb.stats.skippedCount)

		jb = newBuffer(1)
		pushSeqs(jb, 0)
		popSeqs(t, jb, 0)
		pushSeqs(jb, 30000, rtpbuffer.Uint16SizeHalf+1)
		_, err := jb.Pop()
		require.ErrorIs(t, err, ErrNotFound)
		assert.Equal(t, uint32(0), jb.stats.skippedCount)
	})
}

func TestDynamicLengthConfig(t *testing.T) {
	t.Run("bitrate alone uses defaults", func(t *testing.T) {
		jb := New(WithConstantBitrate(1_000_000))
		require.NotNil(t, jb.dynamic)
		assert.Equal(t, DynamicLengthConfig{
			MinPackets:          defaultDynamicMinPackets,
			MaxPackets:          1024,
			StepPackets:         defaultDynamicStepPackets,
			UnderflowsPerMinute: defaultUnderflowsPerMinute,
		}, jb.dynamic.cfg)
		assert.Equal(t, uint16(50), jb.minStartCount)
		pushSeqs(jb, 0)
		assert.Equal(t, uint16(13), jb.minStartCount)
	})

	t.Run("config alone uses static count", func(t *testing.T) {
		jb := New(WithMinimumPacketCount(7), WithDynamicLength(DynamicLengthConfig{}))
		pushSeqs(jb, 0)
		assert.Equal(t, uint16(7), jb.minStartCount)
	})

	t.Run("clamping", func(t *testing.T) {
		jb := New(WithDynamicLength(DynamicLengthConfig{MinPackets: 20, MaxPackets: 10}))
		assert.Equal(t, uint16(10), jb.dynamic.cfg.MinPackets)

		jb = New(WithSize(64), WithDynamicLength(DynamicLengthConfig{MaxPackets: 500}))
		assert.Equal(t, uint16(64), jb.dynamic.cfg.MaxPackets)
	})

	t.Run("duration alone uses defaults", func(t *testing.T) {
		jb := New(WithTargetDuration(time.Second))
		require.NotNil(t, jb.dynamic)
		assert.Equal(t, time.Second, jb.dynamic.duration)
	})

	t.Run("option order", func(t *testing.T) {
		cfg := DynamicLengthConfig{MaxPackets: 100}
		duration := WithTargetDuration(200 * time.Millisecond)
		bitrate := WithConstantBitrate(1_000_000)
		a := New(WithDynamicLength(cfg), duration, bitrate)
		b := New(bitrate, duration, WithDynamicLength(cfg))
		pushSeqs(a, 0)
		pushSeqs(b, 0)
		assert.Equal(t, uint16(25), a.minStartCount)
		assert.Equal(t, a.minStartCount, b.minStartCount)
		assert.Equal(t, a.dynamic.cfg, b.dynamic.cfg)
	})

	t.Run("non-positive bitrate falls back", func(t *testing.T) {
		jb := New(WithMinimumPacketCount(20), WithConstantBitrate(1_000_000))
		pushSeqs(jb, 0)
		assert.Equal(t, uint16(13), jb.minStartCount)
		jb.SetTargetBitrate(-1)
		assert.Equal(t, uint16(20), jb.minStartCount)
	})

	t.Run("Clear(true) resets growth and keeps bitrate", func(t *testing.T) {
		jb := New(
			WithMinimumPacketCount(4),
			WithDynamicLength(DynamicLengthConfig{UnderflowsPerMinute: 1}),
		)
		underflowCycle(t, jb, withMockClock(jb), 0, 4, 0)
		require.Equal(t, uint16(9), jb.minStartCount)

		jb.SetTargetBitrate(1_000_000)
		jb.Clear(true)
		assert.Equal(t, uint16(4), jb.minStartCount)
		assert.Zero(t, jb.dynamic.avgPacketSize)

		pushSeqs(jb, 0)
		assert.Equal(t, uint16(13), jb.minStartCount)
	})

	t.Run("packet size average", func(t *testing.T) {
		jb := New(WithConstantBitrate(1_000_000))
		pushSeqs(jb, 0)
		small := dynPacket(1)
		small.Payload = small.Payload[:88]
		jb.Push(small)
		assert.InDelta(t, 943.75, jb.dynamic.avgPacketSize, 1e-9)
		assert.Equal(t, uint16(14), jb.minStartCount)
	})
}

type simCase struct {
	bitrate                      int
	latency, jitter, targetDelay time.Duration
	// latencyStep is added to the latency at 15s, 30s and 45s.
	latencyStep time.Duration
	loss        float64
}

func (c simCase) interval() time.Duration {
	return time.Duration(int64(time.Second) * 8 * dynPacketSize / int64(c.bitrate))
}

func (c simCase) total() int { return int(time.Minute / c.interval()) }

type simResult struct {
	delivered     []uint16
	drops         int
	underflows    uint32
	skips         uint32
	initialLength uint16
	finalLength   uint16
	extra         uint16
	// uncovered counts underflows while the length already covered the
	// worst-case lateness.
	uncovered int
}

// simRand draws reproducible values in [0, 1).
type simRand struct{ *rand.ChaCha8 }

func newSimRand(seed byte) simRand {
	var key [32]byte
	key[0] = seed

	return simRand{rand.NewChaCha8(key)}
}

func (r simRand) Float64() float64 { return float64(r.Uint64()>>11) / (1 << 53) }

// simArrival is when the packet with sequence number seq reaches the
// receiver, or -1 if it is lost.
type simArrival struct {
	seq uint16
	at  time.Duration
}

// arrivals returns when each packet reaches the receiver through a FIFO
// network, and the number lost.
func (c simCase) arrivals() ([]simArrival, int) {
	interval, total := c.interval(), c.total()
	rng := newSimRand(1)
	arrivals := make([]simArrival, total)
	drops := 0
	var prev time.Duration
	for i, seq := 0, uint16(0); i < total; i, seq = i+1, seq+1 {
		send := time.Duration(i) * interval
		steps := min(int64(send/(15*time.Second)), 3)
		delay := c.latency + time.Duration(steps)*c.latencyStep + time.Duration(rng.Float64()*float64(c.jitter))
		if rng.Float64() < c.loss && i != 0 && i != total-1 {
			arrivals[i] = simArrival{seq, -1}
			drops++

			continue
		}
		prev = max(prev, send+delay)
		arrivals[i] = simArrival{seq, prev}
	}

	return arrivals, drops
}

// simulate sends 60s of 1000-byte packets and plays them out one per packet
// interval, concealing the slots of lost packets.
func simulate(sim simCase) simResult {
	interval := sim.interval()
	arrivals, drops := sim.arrivals()
	res := simResult{drops: drops}
	last := arrivals[len(arrivals)-1]

	jb := New(
		WithConstantBitrate(sim.bitrate),
		WithTargetDuration(sim.targetDelay),
		WithDynamicLength(DynamicLengthConfig{MinPackets: 1, StepPackets: 5, UnderflowsPerMinute: 3}),
	)
	clock := withMockClock(jb)
	next, hold := 0, 0
	for now := time.Duration(0); now <= last.at+2*time.Second; now += interval {
		clock.SetNow(time.Unix(0, 0).Add(now))
		next = res.pushArrived(jb, arrivals, next, now)
		if jb.state != Emitting {
			continue
		}
		if hold > 0 {
			hold--

			continue
		}
		var done bool
		if hold, done = res.popOne(jb, sim, last.seq); done {
			break
		}
	}
	res.underflows = jb.stats.underflowCount
	res.skips = jb.stats.skippedCount
	res.finalLength = jb.minStartCount
	res.extra = jb.dynamic.extra

	return res
}

// pushArrived pushes the packets from next on that have arrived by now, and
// returns the index of the first that has not.
func (res *simResult) pushArrived(jb *JitterBuffer, arrivals []simArrival, next int, now time.Duration) int {
	for ; next < len(arrivals) && arrivals[next].at <= now; next++ {
		if arrivals[next].at < 0 {
			continue
		}
		jb.Push(dynPacket(arrivals[next].seq))
		if res.initialLength == 0 {
			res.initialLength = jb.minStartCount
		}
	}

	return next
}

// popOne plays one packet, returning how many slots to hold for packets
// skipped before it and whether it was the last.
func (res *simResult) popOne(jb *JitterBuffer, sim simCase, last uint16) (int, bool) {
	length := jb.minStartCount
	pkt, err := jb.Pop()
	if err != nil {
		if time.Duration(length-1)*sim.interval() > sim.jitter+sim.latencyStep {
			res.uncovered++
		}

		return 0, false
	}
	hold := 0
	if n := len(res.delivered); n > 0 {
		hold = int(pkt.SequenceNumber - res.delivered[n-1] - 1)
	}
	res.delivered = append(res.delivered, pkt.SequenceNumber)

	return hold, pkt.SequenceNumber == last
}

func TestDynamicLengthNetworkSimulation(t *testing.T) {
	const ms = time.Millisecond
	const unchecked = -1
	for _, tc := range []struct {
		name string
		simCase
		underflows int
		length     int
	}{
		{"latency 80ms", simCase{1_000_000, 80 * ms, 0, 100 * ms, 0, 0}, 0, 13},
		{"latency 300ms, high bandwidth", simCase{4_000_000, 300 * ms, 0, 100 * ms, 0, 0}, 0, 50},
		{"loss 5%", simCase{1_000_000, 50 * ms, 0, 100 * ms, 0, .05}, 0, 13},
		{"loss 20%", simCase{1_000_000, 50 * ms, 0, 100 * ms, 0, .20}, 0, 13},
		{"jitter 40ms", simCase{1_000_000, 50 * ms, 40 * ms, 20 * ms, 0, 0}, unchecked, unchecked},
		{"jitter 40ms, latency 200ms", simCase{1_000_000, 200 * ms, 40 * ms, 20 * ms, 0, 0}, unchecked, unchecked},
		{"jitter 40ms + loss 10%", simCase{1_000_000, 50 * ms, 40 * ms, 20 * ms, 0, .10}, unchecked, unchecked},
		{"jitter 40ms, high bandwidth", simCase{4_000_000, 50 * ms, 40 * ms, 20 * ms, 0, 0}, unchecked, unchecked},
		{"latency steps 30ms", simCase{1_000_000, 50 * ms, 0, 20 * ms, 30 * ms, 0}, 3, 8},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := simulate(tc.simCase)
			total := tc.total()

			require.NotEmpty(t, res.delivered)
			for i := 1; i < len(res.delivered); i++ {
				require.Less(t, res.delivered[i-1], res.delivered[i])
			}
			assert.EqualValues(t, total-1, res.delivered[len(res.delivered)-1])
			assert.Len(t, res.delivered, total-res.drops)
			assert.EqualValues(t, res.drops, res.skips)
			if tc.loss > 0 {
				assert.Positive(t, res.drops)
			}
			assert.Zero(t, res.extra%5)
			assert.Equal(t, res.initialLength+res.extra, res.finalLength)
			assert.Zero(t, res.uncovered)
			if tc.underflows != unchecked {
				assert.EqualValues(t, tc.underflows, res.underflows)
			}
			if tc.length != unchecked {
				assert.EqualValues(t, tc.length, res.finalLength)
			}
			t.Logf("drops %d, underflows %d, length %d -> %d", res.drops, res.underflows, res.initialLength, res.finalLength)
		})
	}
}

func TestOverflowStall(t *testing.T) {
	t.Run("static buffer plays the packet that overflowed", func(t *testing.T) {
		jb := New(WithSize(4), WithMinimumPacketCount(4))
		pushSeqs(jb, 0, 1, 2, 3, 4)
		require.Equal(t, uint32(1), jb.stats.overflowCount)
		popSeqs(t, jb, 0, 1, 2, 3, 4)
	})

	t.Run("dynamic buffer does not skip the packet that overflowed", func(t *testing.T) {
		jb := New(WithSize(4), WithMinimumPacketCount(4), WithDynamicLength(DynamicLengthConfig{}))
		pushSeqs(jb, 0, 1, 2, 3, 4, 5)
		popSeqs(t, jb, 0, 1, 2, 3, 4, 5)
		assert.Zero(t, jb.stats.skippedCount)
		assert.Zero(t, jb.stats.underflowCount)
	})

	t.Run("packet pushed out of the window while waiting is skipped", func(t *testing.T) {
		jb := New(WithSize(4), WithMinimumPacketCount(4), WithDynamicLength(DynamicLengthConfig{}))
		pushSeqs(jb, 0, 1, 2, 3, 4, 8)
		popSeqs(t, jb, 0, 1, 2, 3, 8)
		assert.Equal(t, uint32(1), jb.stats.overflowCount)
		assert.Equal(t, uint32(4), jb.stats.skippedCount)
	})

	t.Run("one overflow is counted once", func(t *testing.T) {
		jb := New(WithSize(4), WithMinimumPacketCount(4))
		events := 0
		jb.Listen(BufferOverflow, func(Event, *JitterBuffer) { events++ })
		pushSeqs(jb, 0, 1, 2, 3, 4, 5, 6)
		assert.Equal(t, uint32(1), jb.stats.overflowCount)
		assert.Equal(t, 1, events)

		popSeqs(t, jb, 0, 1, 2, 3, 4, 5, 6)
		assert.Equal(t, uint32(1), jb.stats.overflowCount)

		pushSeqs(jb, 7, 8, 9, 10, 11)
		assert.Equal(t, uint32(2), jb.stats.overflowCount)
	})
}
