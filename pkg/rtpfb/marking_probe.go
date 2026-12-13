// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

package rtpfb

import (
	"errors"
	"sync"
	"time"

	"github.com/pion/rtcp"
	"github.com/pion/rtp"
)

// ProbeResult describes the evidence for using a marking on the current path.
type ProbeResult uint8

const (
	// ProbeUnknown means there is insufficient feedback to use the marking.
	ProbeUnknown ProbeResult = iota
	// ProbeDelivered confirms delivery. Only ECN can be verified at the receiver.
	ProbeDelivered
	// ProbeLikelyBlocked means only the unmarked controls arrived in three trials.
	ProbeLikelyBlocked
	// ProbeECNMismatch means the returned ECN bits do not match the sent pair.
	ProbeECNMismatch
)

var errInvalidMarking = errors.New("probe requires either one nonzero DSCP or one ECN-capable codepoint")

// MarkingProbe tests a DSCP or ECN codepoint with a pair of RTP padding packets.
// Use a new probe for each path and codepoint. Keep media unmarked until ProbeDelivered.
type MarkingProbe struct {
	dscp uint8
	ecn  rtcp.ECN

	mu     sync.Mutex
	trial  *probeTrial
	misses int
	result ProbeResult
}

// NewMarkingProbe tests one field at a time so a loss can be attributed to it.
// For DSCP, pass a value from 1 to 63 and ECNNonECT. For ECN, pass DSCP 0
// and ECNECT0 or ECNECT1. ECN probing requires negotiated RFC 8888 feedback.
func NewMarkingProbe(dscp uint8, ecn rtcp.ECN) (*MarkingProbe, error) {
	validDSCP := dscp > 0 && dscp <= 63 && ecn == rtcp.ECNNonECT
	validECN := dscp == 0 && (ecn == rtcp.ECNECT0 || ecn == rtcp.ECNECT1)
	if !validDSCP && !validECN {
		return nil, errInvalidMarking
	}

	return &MarkingProbe{dscp: dscp, ecn: ecn}, nil
}

type probeTrial struct {
	ssrc            uint32
	sequence        uint16
	start, end      time.Time
	markedSeen      bool
	marked, control PacketReport
}

// Exclude earlier uses of the same sequence number and later retransmissions.
func (t *probeTrial) matches(pkt PacketReport) bool {
	return pkt.SSRC == t.ssrc && !pkt.Departure.Before(t.start) &&
		(t.end.IsZero() || !pkt.Departure.After(t.end))
}

// Send writes a marked padding packet followed by an unmarked control. Reserve
// two consecutive RTP sequence numbers starting at header.SequenceNumber.
// The writer must send synchronously through rtpfb with no payload, assigning
// any TWCC sequence numbers per packet, and return an error if marking fails.
// Wait for feedback before retrying. A new trial supersedes an unanswered one.
func (p *MarkingProbe) Send(header rtp.Header, write func(h *rtp.Header, dscp uint8, ecn rtcp.ECN) error) error {
	if p.dscp == 0 && p.ecn == rtcp.ECNNonECT {
		return errInvalidMarking
	}

	trial := &probeTrial{ssrc: header.SSRC, sequence: header.SequenceNumber, start: time.Now()}
	p.mu.Lock()
	p.trial = trial
	p.mu.Unlock()

	var err error
	dscp, ecn := p.dscp, p.ecn
	for i := range uint16(2) {
		h := header.Clone()
		h.SequenceNumber += i
		h.Marker = false
		h.Padding = true
		h.PaddingSize = max(h.PaddingSize, 1)
		if err = write(&h, dscp, ecn); err != nil {
			break
		}
		dscp, ecn = 0, rtcp.ECNNonECT
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.trial != trial {
		return err
	}
	if err != nil {
		p.trial = nil

		return err
	}
	trial.end = time.Now()
	p.evaluate()

	return nil
}

// Observe consumes the Report from CCFBAttributesKey. TWCC reports delivery
// but carry no ECN information, so only DSCP probes can use them.
func (p *MarkingProbe) Observe(report Report) {
	p.mu.Lock()
	defer p.mu.Unlock()

	trial := p.trial
	if trial == nil {
		return
	}
	for _, pkt := range report.PacketReports {
		if !trial.matches(pkt) || (pkt.IsTWCC && p.ecn != rtcp.ECNNonECT) {
			continue
		}
		switch pkt.RTPSequenceNumber {
		case trial.sequence:
			trial.markedSeen = true
			trial.marked = pkt
		case trial.sequence + 1:
			trial.control = pkt
		}
	}
	p.evaluate()
}

// Congestion can change either ECN-capable codepoint to CE.
func (t *probeTrial) validECN(sent rtcp.ECN) bool {
	return t.control.ECN == rtcp.ECNNonECT && (t.marked.ECN == sent || t.marked.ECN == rtcp.ECNCE)
}

// Feedback can arrive before both writes have succeeded or in separate reports.
func (p *MarkingProbe) evaluate() {
	trial := p.trial
	if trial.end.IsZero() || !trial.markedSeen || !trial.control.Arrived {
		return
	}

	switch {
	case !trial.marked.Arrived:
		// A missing packet in one report might just be reordered.
		p.misses++
		if p.misses >= 3 {
			p.result = ProbeLikelyBlocked
		}
	case p.ecn != rtcp.ECNNonECT && !trial.validECN(p.ecn):
		p.result = ProbeECNMismatch
		p.misses = 0
	default:
		p.result = ProbeDelivered
		p.misses = 0
	}
	p.trial = nil
}

// Result returns the current delivery estimate.
func (p *MarkingProbe) Result() ProbeResult {
	p.mu.Lock()
	defer p.mu.Unlock()

	return p.result
}
