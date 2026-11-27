// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

// Package main simulates a video stream whose encoding follows the network, as
// when an SFU moves a subscriber between simulcast or SVC layers, and plays it
// out through three dynamic jitter buffers that are sized in different ways.
package main

import (
	"fmt"
	"math/rand/v2"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/pion/interceptor/pkg/jitterbuffer"
	"github.com/pion/rtp"
)

const (
	clockRate  = 90000
	fps        = 30
	frameTicks = clockRate / fps
	maxPayload = 1188

	targetDelay = 150 * time.Millisecond

	baseLatency = 50 * time.Millisecond
	maxJitter   = 20 * time.Millisecond
	// Every holdCheck, with probability holdChance, the network delivers
	// nothing for between minHold and maxHold, as a Wi-Fi link does while
	// retransmitting. These holds are what the jitter buffer has to cover.
	holdCheck  = 100 * time.Millisecond
	holdChance = 0.07
	minHold    = 40 * time.Millisecond
	maxHold    = 140 * time.Millisecond
	// The bottleneck drops packets that would queue for longer than maxQueue.
	maxQueue = 200 * time.Millisecond

	// The SFU sees the link capacity selectorLag late. It moves down to the
	// best layer within headroom at once, but up only after the capacity has
	// allowed it for upswitchDelay.
	selectorLag   = 300 * time.Millisecond
	upswitchDelay = 2 * time.Second
	headroom      = 0.85

	keyframeInterval = 2 * time.Second
	keyframeScale    = 3

	// While a buffer holds more than its target, playout runs 1/catchUpRate
	// faster to bring the delay back down, as audio time-stretching does.
	catchUpRate = 20

	tick           = time.Millisecond
	reportInterval = 2 * time.Second
	// The buffers count underflows over a trailing minute of wall-clock time,
	// and the simulation runs much faster than real time, so it must last less
	// than a minute to behave as it would live.
	simDuration = 36 * time.Second
)

type layer struct {
	name    string
	bitrate int
}

// capacity is the link bitrate until a point in time.
type capacity struct {
	until time.Duration
	bps   int
}

type scenario struct {
	layers   []layer
	schedule []capacity
}

// newScenario starts the stream on the middle layer, moves it up once the link
// allows, drops it to the lowest layer during a long congestion, then recovers.
func newScenario() *scenario {
	return &scenario{
		layers: []layer{{"low", 250_000}, {"mid", 800_000}, {"high", 2_500_000}},
		schedule: []capacity{
			{4 * time.Second, 1_200_000},
			{20 * time.Second, 5_000_000},
			{27 * time.Second, 600_000},
			{simDuration, 5_000_000},
		},
	}
}

func (sc *scenario) capacityAt(at time.Duration) int {
	for _, c := range sc.schedule {
		if at < c.until {
			return c.bps
		}
	}

	return sc.schedule[len(sc.schedule)-1].bps
}

// bestLayer returns the index of the best layer within headroom of the
// capacity the SFU sees at a point in time.
func (sc *scenario) bestLayer(at time.Duration) int {
	estimate := headroom * float64(sc.capacityAt(max(at-selectorLag, 0)))
	best := 0
	for i, l := range sc.layers {
		if float64(l.bitrate) <= estimate {
			best = i
		}
	}

	return best
}

type selector struct {
	scenario *scenario
	current  int
	// upSince is when a higher layer became affordable, or -1.
	upSince time.Duration
}

func (s *selector) choose(at time.Duration) int {
	best := s.scenario.bestLayer(at)
	switch {
	case best < s.current:
		s.current, s.upSince = best, -1
	case best == s.current:
		s.upSince = -1
	case s.upSince < 0:
		s.upSince = at
	case at-s.upSince >= upswitchDelay:
		s.current, s.upSince = best, -1
	}

	return s.current
}

// random draws reproducible values in [0, 1).
type random struct{ *rand.ChaCha8 }

func newRandom(seed byte) random {
	var key [32]byte
	key[0] = seed

	return random{rand.NewChaCha8(key)}
}

func (r random) Float64() float64 { return float64(r.Uint64()>>11) / (1 << 53) }

type hold struct{ start, end time.Duration }

func networkHolds(rng random) []hold {
	var holds []hold
	for at := time.Duration(0); at < simDuration+time.Second; at += holdCheck {
		if rng.Float64() < holdChance {
			length := minHold + time.Duration(rng.Float64()*float64(maxHold-minHold))
			holds = append(holds, hold{at, at + length})
		}
	}

	return holds
}

type packet struct {
	*rtp.Packet
	layer   layer
	sent    time.Duration
	arrival time.Duration
}

type event struct {
	at  time.Duration
	msg string
}

type stream struct {
	packets  []packet
	switches []event
	drops    int
	holds    int
}

// sender encodes and packetizes video, choosing a layer for every frame, and
// passes the packets through a FIFO bottleneck link.
type sender struct {
	scenario           *scenario
	rng                random
	holds              []hold
	payload            []byte
	seq                uint16
	linkFree, previous time.Duration
	out                stream
}

// sendStream returns simDuration of video as the packets that arrive, in
// arrival order.
func (sc *scenario) sendStream() stream {
	holds := networkHolds(newRandom(2))
	snd := &sender{
		scenario: sc, rng: newRandom(1), holds: holds, payload: make([]byte, maxPayload),
		out: stream{holds: len(holds)},
	}
	sel := &selector{scenario: sc, current: sc.bestLayer(0), upSince: -1}
	current, lastKeyframe := -1, time.Duration(0)
	var timestamp uint32
	for sent := time.Duration(0); sent < simDuration; sent += time.Second / fps {
		keyframe := sent-lastKeyframe >= keyframeInterval
		if next := sel.choose(sent); next != current {
			if current >= 0 {
				snd.out.switches = append(snd.out.switches, event{sent, fmt.Sprintf(
					"sender: switching %s -> %s (link %.1f Mbps)",
					sc.layers[current].name, sc.layers[next].name, float64(sc.capacityAt(sent))/1e6)})
			}
			current, keyframe = next, true
		}
		if keyframe {
			lastKeyframe = sent
		}
		snd.sendFrame(sc.layers[current], timestamp, sent, keyframe)
		timestamp += frameTicks
	}

	return snd.out
}

func (s *sender) sendFrame(encoding layer, timestamp uint32, sent time.Duration, keyframe bool) {
	size := float64(encoding.bitrate) / fps / 8 * (0.8 + 0.4*s.rng.Float64())
	if keyframe {
		size *= keyframeScale
	}
	count := (int(size) + maxPayload - 1) / maxPayload
	for i := range count {
		s.transmit(packet{
			Packet: &rtp.Packet{
				Header: rtp.Header{
					Version: 2, SequenceNumber: s.seq, Timestamp: timestamp, Marker: i == count-1,
				},
				Payload: s.payload[:int(size)/count],
			},
			layer: encoding,
			sent:  sent,
		})
		s.seq++
	}
}

// transmit queues pkt at the bottleneck, dropping it if the queue is too long,
// and records when it arrives.
func (s *sender) transmit(pkt packet) {
	start := max(pkt.sent, s.linkFree)
	if start-pkt.sent > maxQueue {
		s.out.drops++

		return
	}
	bps := s.scenario.capacityAt(start)
	s.linkFree = start + time.Duration(float64(pkt.MarshalSize()*8)/float64(bps)*float64(time.Second))
	arrival := s.linkFree + baseLatency + time.Duration(s.rng.Float64()*float64(maxJitter))
	for len(s.holds) > 0 && s.holds[0].end <= arrival {
		s.holds = s.holds[1:]
	}
	if len(s.holds) > 0 && s.holds[0].start <= arrival {
		arrival = s.holds[0].end
	}
	pkt.arrival = max(s.previous, arrival)
	s.previous = pkt.arrival
	s.out.packets = append(s.out.packets, pkt)
}

// receiver plays packets out of a jitter buffer in real time, paced by their
// RTP timestamps, restarting the playout clock after every rebuffer.
type receiver struct {
	name   string
	buffer *jitterbuffer.JitterBuffer
	// signaled receivers learn each layer switch with its first packet, as
	// from an SFU notification or a layer allocation header extension.
	signaled bool
	layer    layer

	anchored    bool
	base, next  uint32
	start       time.Duration
	stallStart  time.Duration
	underflows  int
	stalled     time.Duration
	longest     time.Duration
	played      int
	latencySum  time.Duration
	startupTime time.Duration
}

func (r *receiver) push(pkt packet, log func(string)) {
	if r.signaled && pkt.layer != r.layer {
		r.layer = pkt.layer
		r.buffer.SetTargetBitrate(pkt.layer.bitrate)
		log(fmt.Sprintf("%s: told %s layer is %.2f Mbps, target %d packets",
			r.name, pkt.layer.name, float64(pkt.layer.bitrate)/1e6, r.buffer.TargetLength()))
	}
	r.buffer.Push(pkt.Packet)
}

// due returns when the packet with timestamp should play. Timestamps only
// reach the playout clock at or after its base.
func (r *receiver) due(timestamp uint32) time.Duration {
	return r.start + time.Duration(timestamp-r.base)*time.Second/clockRate
}

// anchor starts the playout clock at the first packet ready to play,
// reporting whether there was one.
func (r *receiver) anchor(now time.Duration, log func(string)) bool {
	head, err := r.buffer.Peek(true)
	if err != nil {
		return false
	}
	r.anchored, r.base, r.next, r.start = true, head.Timestamp, head.Timestamp, now
	if r.played == 0 {
		r.startupTime = now
	} else {
		stall := now - r.stallStart
		r.stalled += stall
		r.longest = max(r.longest, stall)
		log(fmt.Sprintf("%s: playing again after %s", r.name, stall.Round(time.Millisecond)))
	}

	return true
}

func (r *receiver) playout(now time.Duration, sent []time.Duration, log func(string)) {
	if r.buffer.State() != jitterbuffer.Emitting || (!r.anchored && !r.anchor(now, log)) {
		return
	}
	if r.buffer.Length() > r.buffer.TargetLength() {
		r.start -= tick / catchUpRate
	}
	for {
		head, err := r.buffer.Peek(true)
		if err != nil {
			// The playback queue is empty, so either the next packet has not arrived or a
			// lost packet is blocking future packets
			// If the frame isn't needed yet (r.next is the next timestamp that will be needed)
			// we can return early and keep waiting for more packets
			if now < r.due(r.next) {
				return
			}
			// Pop skips past lost packets to any that arrived after them, and
			// underflows only when there are none.
			if head, err = r.buffer.Pop(); err != nil {
				r.anchored, r.stallStart = false, now
				r.underflows++
				log(fmt.Sprintf("%s: underflow, rebuffering to %d packets", r.name, r.buffer.TargetLength()))

				return
			}
		} else {
			if now < r.due(head.Timestamp) {
				return
			}
			_, _ = r.buffer.Pop()
		}
		r.next = head.Timestamp + frameTicks
		r.played++
		r.latencySum += now - sent[head.SequenceNumber]
	}
}

func newReceivers(start layer) []*receiver {
	cfg := jitterbuffer.DynamicLengthConfig{}

	return []*receiver{
		{name: "fixed", buffer: jitterbuffer.New(
			jitterbuffer.WithDynamicLength(cfg),
			jitterbuffer.WithTargetDuration(targetDelay),
			jitterbuffer.WithConstantBitrate(start.bitrate),
		)},
		{name: "signaled", signaled: true, layer: start, buffer: jitterbuffer.New(
			jitterbuffer.WithDynamicLength(cfg),
			jitterbuffer.WithTargetDuration(targetDelay),
			jitterbuffer.WithConstantBitrate(start.bitrate),
		)},
		{name: "measured", buffer: jitterbuffer.New(
			jitterbuffer.WithDynamicLength(cfg),
			jitterbuffer.WithTargetDuration(targetDelay),
			jitterbuffer.WithClockRate(clockRate),
		)},
	}
}

func main() {
	sc := newScenario()
	video := sc.sendStream()
	sent := make([]time.Duration, 1<<16)
	for _, pkt := range video.packets {
		sent[pkt.SequenceNumber] = pkt.sent
	}
	receivers := newReceivers(video.packets[0].layer)

	fmt.Printf("video at %d fps, layers", fps)
	for _, l := range sc.layers {
		fmt.Printf(" %s %.2f Mbps", l.name, float64(l.bitrate)/1e6)
	}
	fmt.Printf("; target delay %s, network holds up to %s\n\n", targetDelay, maxHold)

	sc.run(video, sent, receivers)
	fmt.Printf("\n%d packets arrived, %d dropped at the bottleneck, %d network holds\n",
		len(video.packets), video.drops, video.holds)
	summarize(receivers)
}

// run delivers each packet to every receiver when it arrives and plays them
// out, logging events as they happen and a status line every reportInterval.
func (sc *scenario) run(video stream, sent []time.Duration, receivers []*receiver) {
	packets, events := video.packets, video.switches
	next, layerNow := 0, packets[0].layer
	for now := time.Duration(0); now < simDuration; now += tick {
		log := func(msg string) { fmt.Printf("%6.2fs  %s\n", now.Seconds(), msg) }
		for len(events) > 0 && events[0].at <= now {
			log(events[0].msg)
			events = events[1:]
		}
		for ; next < len(packets) && packets[next].arrival <= now; next++ {
			layerNow = packets[next].layer
			for _, r := range receivers {
				r.push(packets[next], log)
			}
		}
		for _, r := range receivers {
			r.playout(now, sent, log)
		}
		if now%reportInterval == 0 {
			log(report(sc.capacityAt(now), layerNow, receivers))
		}
	}
}

func report(bps int, layerNow layer, receivers []*receiver) string {
	parts := []string{fmt.Sprintf("link %.1f Mbps, receiving %-4s |", float64(bps)/1e6, layerNow.name)}
	for _, r := range receivers {
		parts = append(parts, fmt.Sprintf("%s %-9s %3d/%-3d", r.name, r.buffer.State(), r.buffer.Length(), r.buffer.TargetLength()))
	}

	return strings.Join(parts, "  ")
}

func summarize(receivers []*receiver) {
	fmt.Println()
	out := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', tabwriter.AlignRight)
	_, _ = fmt.Fprintln(out, "buffer\tstartup\tunderflows\tstalled\tlongest stall\tmean latency\tbitrate changes\t")
	for _, r := range receivers {
		latency := time.Duration(0)
		if r.played > 0 {
			latency = r.latencySum / time.Duration(r.played)
		}
		_, _ = fmt.Fprintf(out, "%s\t%s\t%d\t%s\t%s\t%s\t%d\t\n",
			r.name, r.startupTime.Round(time.Millisecond), r.underflows, r.stalled.Round(time.Millisecond),
			r.longest.Round(time.Millisecond), latency.Round(time.Millisecond), r.buffer.Stats().BitrateChangeCount())
	}
	_ = out.Flush()
}
