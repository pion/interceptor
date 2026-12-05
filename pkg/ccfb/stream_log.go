// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

package ccfb

import (
	"time"

	"github.com/pion/interceptor/internal/sequencenumber"
	"github.com/pion/rtcp"
)

const (
	maxReportsPerReportBlock = 16384

	// reorderWindow is how far below the report pointer a late packet may be
	// and still be reported.
	reorderWindow = 64
)

type streamLog struct {
	ssrc                       uint32
	sequence                   sequencenumber.Unwrapper
	init                       bool
	nextSequenceNumberToReport int64                   // lowest sequence number not yet covered by a report
	lastSequenceNumberReceived int64                   // highest received
	log                        map[int64]*packetReport // received, not yet reported
	reported                   map[int64]*packetReport // received and reported, within reorderWindow
}

func newStreamLog(ssrc uint32) *streamLog {
	return &streamLog{
		ssrc:                       ssrc,
		sequence:                   sequencenumber.Unwrapper{},
		init:                       false,
		nextSequenceNumberToReport: 0,
		lastSequenceNumberReceived: 0,
		log:                        map[int64]*packetReport{},
		reported:                   map[int64]*packetReport{},
	}
}

func (l *streamLog) add(ts time.Time, sequenceNumber uint16, ecn uint8) {
	unwrappedSequenceNumber := l.sequence.Unwrap(sequenceNumber)
	if !l.init {
		l.init = true
		l.nextSequenceNumberToReport = unwrappedSequenceNumber
	}
	if unwrappedSequenceNumber < l.nextSequenceNumberToReport-reorderWindow {
		return
	}
	if _, ok := l.reported[unwrappedSequenceNumber]; ok {
		return
	}
	l.log[unwrappedSequenceNumber] = &packetReport{
		arrivalTime: ts,
		ecn:         ecn,
	}
	if l.lastSequenceNumberReceived < unwrappedSequenceNumber {
		l.lastSequenceNumberReceived = unwrappedSequenceNumber
	}
	if pending := l.lastSequenceNumberReceived - l.nextSequenceNumberToReport + 1; pending > maxReportsPerReportBlock {
		l.advance(l.lastSequenceNumberReceived - maxReportsPerReportBlock + 1)
	}
}

// advance moves the report pointer forward to next and drops unreported packets below next.
func (l *streamLog) advance(next int64) {
	for seq := range l.log {
		if seq < next {
			delete(l.log, seq)
		}
	}
	l.nextSequenceNumberToReport = max(l.nextSequenceNumberToReport, next)
	l.prune()
}

// prune drops packets that are more than reorderWindow below the report pointer.
func (l *streamLog) prune() {
	for seq := range l.log {
		if seq < l.nextSequenceNumberToReport-reorderWindow {
			delete(l.log, seq)
		}
	}
	for seq := range l.reported {
		if seq < l.nextSequenceNumberToReport-reorderWindow {
			delete(l.reported, seq)
		}
	}
}

// firstUnreported returns the lowest sequence number the next report has to start at.
func (l *streamLog) firstUnreported() int64 {
	first := l.nextSequenceNumberToReport
	for seq := range l.log {
		if seq < first {
			first = seq
		}
	}

	return first
}

// pending returns the number of metric blocks needed to report all unreported packets.
func (l *streamLog) pending() int64 {
	if len(l.log) == 0 {
		return 0
	}

	return l.lastSequenceNumberReceived - l.firstUnreported() + 1
}

// metricsAfter reports from the lowest unreported packet to the highest
// received one, repeating already reported sequence numbers after late packets.
// If that exceeds maxReportBlocks:
//   - new packets alone do not fit: report the newest, drop the rest and all late packets.
//   - otherwise: report the first maxReportBlocks, leave the rest for the next report.
func (l *streamLog) metricsAfter(reference time.Time, maxReportBlocks int64) rtcp.CCFeedbackReportBlock {
	if l.lastSequenceNumberReceived-l.nextSequenceNumberToReport+1 > maxReportBlocks {
		l.advance(l.lastSequenceNumberReceived - maxReportBlocks + 1)
	}
	numReports := min(l.pending(), maxReportBlocks)
	if numReports <= 0 {
		return rtcp.CCFeedbackReportBlock{
			MediaSSRC:     l.ssrc,
			BeginSequence: uint16(l.nextSequenceNumberToReport), //nolint:gosec // G115
			MetricBlocks:  []rtcp.CCFeedbackMetricBlock{},
		}
	}
	begin := l.firstUnreported()
	metricBlocks := make([]rtcp.CCFeedbackMetricBlock, numReports)
	for i := range numReports {
		seq := begin + i
		report, ok := l.log[seq]
		if ok {
			delete(l.log, seq)
			l.reported[seq] = report
		} else {
			report, ok = l.reported[seq]
		}
		if ok {
			metricBlocks[i] = rtcp.CCFeedbackMetricBlock{
				Received:          true,
				ECN:               rtcp.ECN(report.ecn),
				ArrivalTimeOffset: getArrivalTimeOffset(reference, report.arrivalTime),
			}
		}
	}
	l.nextSequenceNumberToReport = max(l.nextSequenceNumberToReport, begin+numReports)
	l.prune()

	return rtcp.CCFeedbackReportBlock{
		MediaSSRC:     l.ssrc,
		BeginSequence: uint16(begin), //nolint:gosec // G115
		MetricBlocks:  metricBlocks,
	}
}

func getArrivalTimeOffset(base time.Time, arrival time.Time) uint16 {
	if base.Before(arrival) {
		return 0x1FFF
	}
	ato := uint16(base.Sub(arrival).Seconds() * 1024.0)
	if ato > 0x1FFD {
		return 0x1FFE
	}

	return ato
}
