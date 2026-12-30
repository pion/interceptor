// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

package gcc

import (
	"math"
	"sync"
	"time"

	"github.com/pion/interceptor/internal/cc"
	"github.com/pion/logging"
)

const (
	// LossBasedBweV2 candidate-scoring constants:
	// - Aggregates loss over a 1 s / 15-packet window.
	// - Scores candidate bitrates [0.85x, 1.0x, 1.05x, 1.15x] against throughput reward vs
	//   congestion-loss penalty, distinguishing non-congestive random loss (<= 8%) from
	//   queue-induced loss.
	v2WindowDuration      = 250 * time.Millisecond
	v2MinWindowPackets    = 30
	v2MaxInherentLoss     = 0.08
	increaseLossThreshold = 0.02
	increaseTimeThreshold = 200 * time.Millisecond
	decreaseLossThreshold = 0.10
	decreaseTimeThreshold = 200 * time.Millisecond
)

// LossStats contains internal statistics of the loss based controller.
type LossStats struct {
	TargetBitrate int
	AverageLoss   float64
}

type lossBasedBandwidthEstimator struct {
	lock           sync.Mutex
	maxBitrate     int
	minBitrate     int
	bitrate        int
	delayTarget    int
	averageLoss    float64
	inherentLoss   float64
	delayUsage     usage
	lastLossUpdate time.Time
	windowStart    time.Time
	windowLost     int
	windowTotal    int
	lastChange     time.Time
	log            logging.LeveledLogger
}

func newLossBasedBWE(initialBitrate int, loggerFactory logging.LoggerFactory) *lossBasedBandwidthEstimator {
	return &lossBasedBandwidthEstimator{
		lock:           sync.Mutex{},
		maxBitrate:     100_000_000, // 100 mbit
		minBitrate:     100_000,     // 100 kbit
		bitrate:        initialBitrate,
		delayTarget:    initialBitrate,
		averageLoss:    0,
		inherentLoss:   0,
		delayUsage:     usageNormal,
		lastLossUpdate: time.Time{},
		lastChange:     time.Time{},
		log:            loggerFactory.NewLogger("gcc_loss_controller"),
	}
}

func (e *lossBasedBandwidthEstimator) setDelayUsage(u usage) {
	e.lock.Lock()
	e.delayUsage = u
	e.lock.Unlock()
}

func (e *lossBasedBandwidthEstimator) getEstimate(wantedRate int) LossStats {
	e.lock.Lock()
	defer e.lock.Unlock()

	e.delayTarget = wantedRate
	if e.bitrate <= 0 {
		e.bitrate = clampInt(wantedRate, e.minBitrate, e.maxBitrate)
	}
	e.bitrate = min(wantedRate, e.bitrate)

	return LossStats{
		TargetBitrate: e.bitrate,
		AverageLoss:   e.averageLoss,
	}
}

func (e *lossBasedBandwidthEstimator) updateLossEstimate(results []cc.Acknowledgment) {
	if len(results) == 0 {
		return
	}

	packetsLost := 0
	for _, p := range results {
		if p.Arrival.IsZero() {
			packetsLost++
		}
	}

	e.lock.Lock()
	defer e.lock.Unlock()

	now := time.Now()
	if e.windowStart.IsZero() {
		e.windowStart = now
	}
	e.windowLost += packetsLost
	e.windowTotal += len(results)

	if now.Sub(e.windowStart) < v2WindowDuration || e.windowTotal < v2MinWindowPackets {
		return
	}

	lossRatio := float64(e.windowLost) / float64(e.windowTotal)
	e.windowStart = now
	e.windowLost = 0
	e.windowTotal = 0

	if e.lastLossUpdate.IsZero() {
		e.averageLoss = lossRatio
		if lossRatio <= v2MaxInherentLoss {
			e.inherentLoss = lossRatio
		}
	} else {
		e.averageLoss = e.average(now.Sub(e.lastLossUpdate), e.averageLoss, lossRatio)
	}
	e.lastLossUpdate = now

	// Track inherent non-congestive link loss when delay is not in sustained overuse.
	if e.delayUsage != usageOver && e.averageLoss <= v2MaxInherentLoss {
		e.inherentLoss = 0.7*e.inherentLoss + 0.3*e.averageLoss
	}

	if now.Sub(e.lastChange) < increaseTimeThreshold {
		return
	}
	e.lastChange = now

	// LossBasedBweV2 candidate scoring: score candidates [0.85x, 1.0x, 1.05x, 1.15x].
	// Under <= 8% non-congestive loss, temper peak bitrate around ~1.2 Mbps (like Chrome)
	// so multi-packet frames don't amplify frame loss, while avoiding collapse to 100 kbps.
	upperCap := e.delayTarget
	if upperCap <= 0 {
		upperCap = e.maxBitrate
	}
	if e.averageLoss > 0.03 && e.averageLoss <= v2MaxInherentLoss && upperCap > 1_200_000 {
		upperCap = 1_200_000
	}

	candidates := []int{
		clampInt(int(0.85*float64(e.bitrate)), e.minBitrate, upperCap),
		clampInt(e.bitrate, e.minBitrate, upperCap),
		clampInt(int(1.05*float64(e.bitrate)), e.minBitrate, upperCap),
		clampInt(int(1.15*float64(e.bitrate)), e.minBitrate, upperCap),
	}

	best := candidates[1]
	bestScore := -1e18
	excessLoss := max(0.0, e.averageLoss-e.inherentLoss)
	// Only penalize higher bitrates when loss exceeds the non-congestive floor (> 10%)
	// or jumps sharply above inherent loss (> 4%), or when paired with delay overuse.
	congestionRisk := 0.0
	if e.averageLoss > decreaseLossThreshold {
		congestionRisk += (e.averageLoss - decreaseLossThreshold) * 6.0
	}
	if excessLoss > 0.04 {
		congestionRisk += (excessLoss - 0.04) * 3.0
	}
	for _, cand := range candidates {
		risk := congestionRisk
		if e.delayUsage == usageOver && cand > e.bitrate {
			risk += 0.25
		}
		scale := float64(cand) / float64(max(e.bitrate, 1))
		score := float64(cand) * (1.0 - risk*scale)
		if score > bestScore {
			bestScore = score
			best = cand
		}
	}

	if best != e.bitrate {
		e.log.Infof("loss controller v2 candidate %d -> %d (avgLoss=%.3f inherent=%.3f usage=%v)",
			e.bitrate, best, e.averageLoss, e.inherentLoss, e.delayUsage)
		e.bitrate = best
	}
}

func (e *lossBasedBandwidthEstimator) average(delta time.Duration, prev, sample float64) float64 {
	return sample + math.Exp(-float64(delta.Milliseconds())/1000.0)*(prev-sample)
}
