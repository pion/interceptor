// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

// Package chainorder defines the binding order of the built-in interceptors.
package chainorder

import "cmp"

// Position binds relative to an anchor. Its zero value is the application end.
type Position struct {
	rank Anchor
	side int
}

// Before selects the network side of the same anchor.
func (p Position) Before() Position {
	p.side = -1

	return p
}

// After selects the application side of the same anchor.
func (p Position) After() Position {
	p.side = 1

	return p
}

func Compare(p, other Position) int {
	return cmp.Or(cmp.Compare(p.order(), other.order()), cmp.Compare(p.side, other.side))
}

func (p Position) order() Anchor {
	if p.rank == 0 {
		return application
	}

	return p.rank
}

// Anchor values run from network to application.
type Anchor int

const (
	Network Anchor = iota + 1
	PacketDumpReceiver
	PacketDumpSender
	// Stats observes RTCP emitted by the generators.
	Stats
	// Feedback reads the outgoing TWCC extension.
	RTPFeedback
	TWCCSender
	CCFBSender
	// Retransmission and FEC packets need TWCC numbers and pacing.
	TWCCHeaderExtension
	Pacing
	FlexFECEncoder
	NACKResponder
	// Receiver reports count packets as they arrived on the wire.
	ReceiverReport
	// Repaired RTP enters the incoming chain here.
	NACKGenerator
	// Sender reports count the primary stream before repair packets are generated.
	SenderReport
	IntervalPLI
	// Arrival observers see packets before buffering.
	JitterBuffer
	application
)

func (a Anchor) Position() Position {
	return Position{rank: a}
}
