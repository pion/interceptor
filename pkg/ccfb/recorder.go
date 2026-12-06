// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

package ccfb

import (
	"cmp"
	"slices"
	"time"

	"github.com/pion/interceptor/internal/ntp"
	"github.com/pion/rtcp"
)

const (
	reportHeaderSize = 12
	// maxReportBlockHeaderSize includes up to two bytes of padding.
	maxReportBlockHeaderSize = 10
	metricBlockSize          = 2
)

type packetReport struct {
	arrivalTime time.Time
	ecn         uint8
}

// Recorder records incoming RTP packets and their arrival times. Recorder can
// be used to create feedback reports as defined by RFC 8888.
type Recorder struct {
	ssrc    uint32
	streams map[uint32]*streamLog
}

// NewRecorder creates a new Recorder.
func NewRecorder() *Recorder {
	return &Recorder{
		streams: map[uint32]*streamLog{},
	}
}

// AddPacket writes a packet to the underlying stream.
func (r *Recorder) AddPacket(ts time.Time, ssrc uint32, seq uint16, ecn uint8) {
	stream, ok := r.streams[ssrc]
	if !ok {
		stream = newStreamLog(ssrc)
		r.streams[ssrc] = stream
	}
	stream.add(ts, seq, ecn)
}

// BuildReport creates a new rtcp.CCFeedbackReport of at most maxSize bytes
// containing packets that were added by AddPacket and missing packets that were
// not included in a previous report. Streams without unreported packets are
// omitted. The space is shared between streams by need. Packets that do not fit
// remain for the next call.
func (r *Recorder) BuildReport(now time.Time, maxSize int) *rtcp.CCFeedbackReport {
	report := &rtcp.CCFeedbackReport{
		SenderSSRC:      r.ssrc,
		ReportBlocks:    []rtcp.CCFeedbackReportBlock{},
		ReportTimestamp: ntp.ToNTP32(now),
	}

	type streamNeed struct {
		log  *streamLog
		need int64
	}
	needs := []streamNeed{}
	for _, log := range r.streams {
		if need := min(log.pending(), maxReportsPerReportBlock); need > 0 {
			needs = append(needs, streamNeed{log: log, need: need})
		}
	}
	slices.SortFunc(needs, func(a, b streamNeed) int {
		return cmp.Or(cmp.Compare(a.need, b.need), cmp.Compare(a.log.ssrc, b.log.ssrc))
	})

	available := func(streams int) int64 {
		return int64(maxSize-reportHeaderSize-streams*maxReportBlockHeaderSize) / metricBlockSize
	}
	for len(needs) > 0 && available(len(needs)) < int64(len(needs)) {
		needs = needs[:len(needs)-1]
	}

	remaining := available(len(needs))
	for i, n := range needs {
		share := min(n.need, remaining/int64(len(needs)-i))
		remaining -= share
		report.ReportBlocks = append(report.ReportBlocks, n.log.metricsAfter(now, share))
	}

	return report
}

func (r *Recorder) hasPending() bool {
	for _, log := range r.streams {
		if log.pending() > 0 {
			return true
		}
	}

	return false
}
