// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

package ccfb

import (
	"testing"
	"time"

	"github.com/pion/rtcp"
	"github.com/stretchr/testify/assert"
)

type input struct {
	ts  time.Time
	nr  uint16
	ecn uint8
}

func TestStreamLogAdd(t *testing.T) {
	tests := []struct {
		name         string
		inputs       []input
		expectedNext int64
		expectedLast int64
		expectedLog  map[int64]*packetReport
	}{
		{
			name:         "emptyLog",
			inputs:       []input{},
			expectedNext: 0,
			expectedLast: 0,
			expectedLog:  map[int64]*packetReport{},
		},
		//nolint
		{
			name: "addInOrderSequence",
			inputs: []input{
				{
					ts:  time.Time{},
					nr:  0,
					ecn: 0,
				},
				{
					ts:  time.Time{}.Add(10 * time.Millisecond),
					nr:  1,
					ecn: 0,
				},
				{
					ts:  time.Time{}.Add(20 * time.Millisecond),
					nr:  2,
					ecn: 0,
				},
				{
					ts:  time.Time{}.Add(30 * time.Millisecond),
					nr:  3,
					ecn: 0,
				},
			},
			expectedNext: 0,
			expectedLast: 3,
			expectedLog: map[int64]*packetReport{
				0: {
					arrivalTime: time.Time{},
					ecn:         0,
				},
				1: {
					arrivalTime: time.Time{}.Add(10 * time.Millisecond),
					ecn:         0,
				},
				2: {
					arrivalTime: time.Time{}.Add(20 * time.Millisecond),
					ecn:         0,
				},
				3: {
					arrivalTime: time.Time{}.Add(30 * time.Millisecond),
					ecn:         0,
				},
			},
		},
		//nolint
		{
			name: "reorderedSequence",
			inputs: []input{
				{
					ts:  time.Time{},
					nr:  0,
					ecn: 0,
				},
				{
					ts:  time.Time{}.Add(10 * time.Millisecond),
					nr:  2,
					ecn: 0,
				},
				{
					ts:  time.Time{}.Add(20 * time.Millisecond),
					nr:  1,
					ecn: 0,
				},
				{
					ts:  time.Time{}.Add(30 * time.Millisecond),
					nr:  3,
					ecn: 0,
				},
			},
			expectedNext: 0,
			expectedLast: 3,
			expectedLog: map[int64]*packetReport{
				0: {
					arrivalTime: time.Time{},
					ecn:         0,
				},
				1: {
					arrivalTime: time.Time{}.Add(20 * time.Millisecond),
					ecn:         0,
				},
				2: {
					arrivalTime: time.Time{}.Add(10 * time.Millisecond),
					ecn:         0,
				},
				3: {
					arrivalTime: time.Time{}.Add(30 * time.Millisecond),
					ecn:         0,
				},
			},
		},
		{
			name: "reorderedWrappingSequence",
			inputs: []input{
				{
					ts:  time.Time{},
					nr:  65534,
					ecn: 0,
				},
				{
					ts:  time.Time{}.Add(10 * time.Millisecond),
					nr:  0,
					ecn: 0,
				},
				{
					ts:  time.Time{}.Add(20 * time.Millisecond),
					nr:  65535,
					ecn: 0,
				},
				{
					ts:  time.Time{}.Add(30 * time.Millisecond),
					nr:  2,
					ecn: 0,
				},
				{
					ts:  time.Time{}.Add(40 * time.Millisecond),
					nr:  1,
					ecn: 0,
				},
				{
					ts:  time.Time{}.Add(50 * time.Millisecond),
					nr:  3,
					ecn: 0,
				},
			},
			expectedNext: 65534,
			expectedLast: 65539,
			expectedLog: map[int64]*packetReport{
				65534: {
					arrivalTime: time.Time{},
					ecn:         0,
				},
				65535: {
					arrivalTime: time.Time{}.Add(20 * time.Millisecond),
					ecn:         0,
				},
				65536: {
					arrivalTime: time.Time{}.Add(10 * time.Millisecond),
					ecn:         0,
				},
				65537: {
					arrivalTime: time.Time{}.Add(40 * time.Millisecond),
					ecn:         0,
				},
				65538: {
					arrivalTime: time.Time{}.Add(30 * time.Millisecond),
					ecn:         0,
				},
				65539: {
					arrivalTime: time.Time{}.Add(50 * time.Millisecond),
					ecn:         0,
				},
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			sl := newStreamLog(0)
			for _, input := range test.inputs {
				sl.add(input.ts, input.nr, input.ecn)
			}
			assert.Equal(t, test.expectedNext, sl.nextSequenceNumberToReport)
			assert.Equal(t, test.expectedLast, sl.lastSequenceNumberReceived)
			assert.Equal(t, test.expectedLog, sl.log)
		})
	}
}

//nolint:maintidx
func TestStreamLogMetricsAfter(t *testing.T) {
	tests := []struct {
		name   string
		inputs []input

		expectedLast int64

		expectedNextBefore int64
		expectedLogBefore  map[int64]*packetReport

		expectedNextAfter int64
		expectedLogAfter  map[int64]*packetReport

		expectedMetrics rtcp.CCFeedbackReportBlock
	}{
		{
			name:               "emptyLog",
			inputs:             []input{},
			expectedNextBefore: 0,
			expectedLast:       0,
			expectedLogBefore:  map[int64]*packetReport{},
			expectedNextAfter:  0,
			expectedLogAfter:   map[int64]*packetReport{},
			expectedMetrics: rtcp.CCFeedbackReportBlock{
				MediaSSRC:     0,
				BeginSequence: 0,
				MetricBlocks:  []rtcp.CCFeedbackMetricBlock{},
			},
		},
		//nolint
		{
			name: "addInOrderSequence",
			inputs: []input{
				{
					ts:  time.Time{},
					nr:  0,
					ecn: 0,
				},
				{
					ts:  time.Time{}.Add(10 * time.Millisecond),
					nr:  1,
					ecn: 0,
				},
				{
					ts:  time.Time{}.Add(20 * time.Millisecond),
					nr:  2,
					ecn: 0,
				},
				{
					ts:  time.Time{}.Add(30 * time.Millisecond),
					nr:  3,
					ecn: 0,
				},
			},
			expectedNextBefore: 0,
			expectedLast:       3,
			expectedLogBefore: map[int64]*packetReport{
				0: {
					arrivalTime: time.Time{},
					ecn:         0,
				},
				1: {
					arrivalTime: time.Time{}.Add(10 * time.Millisecond),
					ecn:         0,
				},
				2: {
					arrivalTime: time.Time{}.Add(20 * time.Millisecond),
					ecn:         0,
				},
				3: {
					arrivalTime: time.Time{}.Add(30 * time.Millisecond),
					ecn:         0,
				},
			},
			expectedNextAfter: 4,
			expectedLogAfter:  map[int64]*packetReport{},
			expectedMetrics: rtcp.CCFeedbackReportBlock{
				MetricBlocks: []rtcp.CCFeedbackMetricBlock{
					{
						Received:          true,
						ECN:               0,
						ArrivalTimeOffset: 1024,
					},
					{
						Received:          true,
						ECN:               0,
						ArrivalTimeOffset: 1013,
					},
					{
						Received:          true,
						ECN:               0,
						ArrivalTimeOffset: 1003,
					},
					{
						Received:          true,
						ECN:               0,
						ArrivalTimeOffset: 993,
					},
				},
			},
		},
		//nolint
		{
			name: "reorderedSequence",
			inputs: []input{
				{
					ts:  time.Time{},
					nr:  0,
					ecn: 0,
				},
				{
					ts:  time.Time{}.Add(10 * time.Millisecond),
					nr:  2,
					ecn: 0,
				},
				{
					ts:  time.Time{}.Add(20 * time.Millisecond),
					nr:  1,
					ecn: 0,
				},
				{
					ts:  time.Time{}.Add(30 * time.Millisecond),
					nr:  3,
					ecn: 0,
				},
			},
			expectedNextBefore: 0,
			expectedLast:       3,
			expectedLogBefore: map[int64]*packetReport{
				0: {
					arrivalTime: time.Time{},
					ecn:         0,
				},
				1: {
					arrivalTime: time.Time{}.Add(20 * time.Millisecond),
					ecn:         0,
				},
				2: {
					arrivalTime: time.Time{}.Add(10 * time.Millisecond),
					ecn:         0,
				},
				3: {
					arrivalTime: time.Time{}.Add(30 * time.Millisecond),
					ecn:         0,
				},
			},
			expectedNextAfter: 4,
			expectedLogAfter:  map[int64]*packetReport{},
			expectedMetrics: rtcp.CCFeedbackReportBlock{
				MetricBlocks: []rtcp.CCFeedbackMetricBlock{
					{
						Received:          true,
						ECN:               0,
						ArrivalTimeOffset: 1024,
					},
					{
						Received:          true,
						ECN:               0,
						ArrivalTimeOffset: 1003,
					},
					{
						Received:          true,
						ECN:               0,
						ArrivalTimeOffset: 1013,
					},
					{
						Received:          true,
						ECN:               0,
						ArrivalTimeOffset: 993,
					},
				},
			},
		},
		{
			name: "reorderedWrappingSequence",
			inputs: []input{
				{
					ts:  time.Time{},
					nr:  65534,
					ecn: 0,
				},
				{
					ts:  time.Time{}.Add(10 * time.Millisecond),
					nr:  0,
					ecn: 0,
				},
				{
					ts:  time.Time{}.Add(20 * time.Millisecond),
					nr:  65535,
					ecn: 0,
				},
				{
					ts:  time.Time{}.Add(30 * time.Millisecond),
					nr:  2,
					ecn: 0,
				},
				{
					ts:  time.Time{}.Add(40 * time.Millisecond),
					nr:  1,
					ecn: 0,
				},
				{
					ts:  time.Time{}.Add(50 * time.Millisecond),
					nr:  3,
					ecn: 0,
				},
			},
			expectedNextBefore: 65534,
			expectedLast:       65539,
			expectedLogBefore: map[int64]*packetReport{
				65534: {
					arrivalTime: time.Time{},
					ecn:         0,
				},
				65535: {
					arrivalTime: time.Time{}.Add(20 * time.Millisecond),
					ecn:         0,
				},
				65536: {
					arrivalTime: time.Time{}.Add(10 * time.Millisecond),
					ecn:         0,
				},
				65537: {
					arrivalTime: time.Time{}.Add(40 * time.Millisecond),
					ecn:         0,
				},
				65538: {
					arrivalTime: time.Time{}.Add(30 * time.Millisecond),
					ecn:         0,
				},
				65539: {
					arrivalTime: time.Time{}.Add(50 * time.Millisecond),
					ecn:         0,
				},
			},
			expectedNextAfter: 65540,
			expectedLogAfter:  map[int64]*packetReport{},
			expectedMetrics: rtcp.CCFeedbackReportBlock{
				BeginSequence: 65534,
				MetricBlocks: []rtcp.CCFeedbackMetricBlock{
					{
						Received:          true,
						ECN:               0,
						ArrivalTimeOffset: 1024,
					},
					{
						Received:          true,
						ECN:               0,
						ArrivalTimeOffset: 1003,
					},
					{
						Received:          true,
						ECN:               0,
						ArrivalTimeOffset: 1013,
					},
					{
						Received:          true,
						ECN:               0,
						ArrivalTimeOffset: 983,
					},
					{
						Received:          true,
						ECN:               0,
						ArrivalTimeOffset: 993,
					},
					{
						Received:          true,
						ECN:               0,
						ArrivalTimeOffset: 972,
					},
				},
			},
		},
		{
			name: "addMissingPacketSequence",
			inputs: []input{
				{
					ts:  time.Time{},
					nr:  0,
					ecn: 0,
				},
				{
					ts:  time.Time{}.Add(20 * time.Millisecond),
					nr:  2,
					ecn: 0,
				},
				{
					ts:  time.Time{}.Add(30 * time.Millisecond),
					nr:  3,
					ecn: 0,
				},
			},
			expectedNextBefore: 0,
			expectedLast:       3,
			expectedLogBefore: map[int64]*packetReport{
				0: {
					arrivalTime: time.Time{},
					ecn:         0,
				},
				2: {
					arrivalTime: time.Time{}.Add(20 * time.Millisecond),
					ecn:         0,
				},
				3: {
					arrivalTime: time.Time{}.Add(30 * time.Millisecond),
					ecn:         0,
				},
			},
			expectedNextAfter: 4,
			expectedLogAfter:  map[int64]*packetReport{},
			expectedMetrics: rtcp.CCFeedbackReportBlock{
				MetricBlocks: []rtcp.CCFeedbackMetricBlock{
					{
						Received:          true,
						ECN:               0,
						ArrivalTimeOffset: 1024,
					},
					{
						Received:          false,
						ECN:               0,
						ArrivalTimeOffset: 0,
					},
					{
						Received:          true,
						ECN:               0,
						ArrivalTimeOffset: 1003,
					},
					{
						Received:          true,
						ECN:               0,
						ArrivalTimeOffset: 993,
					},
				},
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			sl := newStreamLog(0)
			for _, input := range test.inputs {
				sl.add(input.ts, input.nr, input.ecn)
			}

			assert.Equal(t, test.expectedNextBefore, sl.nextSequenceNumberToReport)
			assert.Equal(t, test.expectedLast, sl.lastSequenceNumberReceived)
			assert.Equal(t, test.expectedLogBefore, sl.log)

			metrics := sl.metricsAfter(time.Time{}.Add(time.Second), 500)

			assert.Equal(t, test.expectedNextAfter, sl.nextSequenceNumberToReport)
			assert.Equal(t, test.expectedLast, sl.lastSequenceNumberReceived)
			assert.Equal(t, test.expectedLogAfter, sl.log)

			assert.Equal(t, test.expectedMetrics, metrics)
		})
	}
}

func TestRemoveOldestPackets(t *testing.T) {
	sl := newStreamLog(0)
	sl.add(time.Time{}.Add(time.Second), 1, 0)
	now := time.Now().Add(10 * time.Second)
	for i := 2; i < 16386; i++ {
		now = now.Add(10 * time.Millisecond)
		sl.add(now, uint16(i), 0) //nolint:gosec // G115
	}
	metrics := sl.metricsAfter(now, maxReportsPerReportBlock)
	assert.Equal(t, uint16(2), metrics.BeginSequence)
	assert.Lenf(t, metrics.MetricBlocks, 16384, "%v != %v", len(metrics.MetricBlocks), 16384)
}

func TestStreamLogDoesNotLeakBelowReportPointer(t *testing.T) {
	const maxReportBlocks = 4
	base := time.Time{}

	t.Run("cap on throughput", func(t *testing.T) {
		sl := newStreamLog(0)
		for i := range 2 * maxReportBlocks {
			sl.add(base, uint16(i), 0) //nolint:gosec // G115
		}
		sl.metricsAfter(base.Add(time.Second), maxReportBlocks)
		sl.metricsAfter(base.Add(time.Second), maxReportBlocks)
		assert.Empty(t, sl.log)
	})

	t.Run("cap grown by packet loss", func(t *testing.T) {
		sl := newStreamLog(0)
		sl.add(base, 0, 0)
		for i := 2; i < 2*maxReportBlocks; i++ { // seq 1 is never received
			sl.add(base, uint16(i), 0) //nolint:gosec // G115
		}
		sl.metricsAfter(base.Add(time.Second), maxReportBlocks)
		sl.metricsAfter(base.Add(time.Second), maxReportBlocks)
		assert.Empty(t, sl.log)
	})

	t.Run("late packet below the pointer", func(t *testing.T) {
		sl := newStreamLog(0)
		sl.add(base, 0, 0)
		sl.add(base, 1, 0)
		sl.add(base, 2, 0)
		sl.metricsAfter(base.Add(time.Second), maxReportBlocks)

		sl.add(base, 1, 0) // duplicate of an already-reported sequence
		assert.Empty(t, sl.log)
	})
}

func TestStreamLogReportsEachPacketOnce(t *testing.T) {
	base := time.Time{}
	sl := newStreamLog(0)
	sl.add(base, 0, 0)
	sl.add(base, 2, 0) // seq 1 is never received
	sl.add(base, 3, 0)
	first := sl.metricsAfter(base.Add(time.Second), 500)
	assert.Equal(t, uint16(0), first.BeginSequence)
	assert.Len(t, first.MetricBlocks, 4)
	assert.False(t, first.MetricBlocks[1].Received)

	sl.add(base, 4, 0)
	sl.add(base, 5, 0)
	second := sl.metricsAfter(base.Add(time.Second), 500)
	assert.Equal(t, uint16(4), second.BeginSequence)
	assert.Len(t, second.MetricBlocks, 2)

	third := sl.metricsAfter(base.Add(time.Second), 500)
	assert.Empty(t, third.MetricBlocks)
}

func TestStreamLogReportsLatePacket(t *testing.T) {
	base := time.Time{}
	sl := newStreamLog(0)
	sl.add(base, 0, 0)
	sl.add(base.Add(20*time.Millisecond), 2, 0)
	sl.add(base.Add(30*time.Millisecond), 3, 0)
	sl.metricsAfter(base.Add(time.Second), 500)

	sl.add(base.Add(40*time.Millisecond), 1, 0)
	sl.add(base.Add(50*time.Millisecond), 4, 0)
	metrics := sl.metricsAfter(base.Add(time.Second), 500)
	assert.Equal(t, rtcp.CCFeedbackReportBlock{
		MediaSSRC:     0,
		BeginSequence: 1,
		MetricBlocks: []rtcp.CCFeedbackMetricBlock{
			{Received: true, ArrivalTimeOffset: 983},
			{Received: true, ArrivalTimeOffset: 1003},
			{Received: true, ArrivalTimeOffset: 993},
			{Received: true, ArrivalTimeOffset: 972},
		},
	}, metrics)

	sl.add(base, 1, 0) // duplicate of a reported late packet
	assert.Empty(t, sl.metricsAfter(base.Add(time.Second), 500).MetricBlocks)
}

func TestStreamLogDropsPacketsBeyondReorderWindow(t *testing.T) {
	base := time.Time{}
	sl := newStreamLog(0)
	sl.add(base, 0, 0)
	sl.add(base, reorderWindow+2, 0)
	sl.metricsAfter(base.Add(time.Second), 500)

	sl.add(base, 1, 0)
	assert.Empty(t, sl.log)
	assert.Empty(t, sl.metricsAfter(base.Add(time.Second), 500).MetricBlocks)
}

func TestStreamLogCutsLateReportAtMaxReportBlocks(t *testing.T) {
	base := time.Time{}
	sl := newStreamLog(0)
	for i := range uint16(100) {
		if i != 32 && i != 40 && i != 90 {
			sl.add(base, i, 0)
		}
	}
	sl.metricsAfter(base.Add(time.Second), 500)

	// Reporting 90..99 needs 10 metric blocks, so the report is cut after 90..94.
	sl.add(base, 90, 0)
	cut := sl.metricsAfter(base.Add(time.Second), 5)
	assert.Equal(t, uint16(90), cut.BeginSequence)
	assert.Len(t, cut.MetricBlocks, 5)
	for _, block := range cut.MetricBlocks {
		assert.True(t, block.Received)
	}
	assert.Equal(t, int64(100), sl.nextSequenceNumberToReport)

	// 32 is beyond the reorder window, so 33..35 are not reported as lost.
	sl.add(base, 32, 0)
	assert.Empty(t, sl.metricsAfter(base.Add(time.Second), 500).MetricBlocks)

	sl.add(base, 40, 0)
	late := sl.metricsAfter(base.Add(time.Second), 500)
	assert.Equal(t, uint16(40), late.BeginSequence)
	assert.Len(t, late.MetricBlocks, 60)
	for _, block := range late.MetricBlocks {
		assert.True(t, block.Received)
	}
}

func TestStreamLogKeepsLatePacketsWhenNewPacketsExceedMaxReportBlocks(t *testing.T) {
	base := time.Time{}
	sl := newStreamLog(0)
	for i := range uint16(10) {
		if i != 5 {
			sl.add(base, i, 0)
		}
	}
	sl.metricsAfter(base.Add(time.Second), 500)

	sl.add(base, 5, 0)
	for i := range uint16(10) {
		sl.add(base, 10+i, 0)
	}
	for _, begin := range []uint16{5, 10, 15} {
		metrics := sl.metricsAfter(base.Add(time.Second), 5)
		assert.Equal(t, begin, metrics.BeginSequence)
		assert.Len(t, metrics.MetricBlocks, 5)
		for _, block := range metrics.MetricBlocks {
			assert.True(t, block.Received)
		}
	}
	assert.Empty(t, sl.metricsAfter(base.Add(time.Second), 5).MetricBlocks)
	assert.Empty(t, sl.log)
}
