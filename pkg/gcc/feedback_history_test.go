// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

package gcc_test

import (
	"encoding/binary"
	"testing"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/interceptor/pkg/gcc"
	"github.com/pion/interceptor/pkg/twcc"
	"github.com/pion/rtp"
	"github.com/stretchr/testify/require"
)

const transportCCURI = "http://www.ietf.org/id/draft-holmer-rmcat-transport-wide-cc-extensions-01"

type seqRecorder struct{ seqs []uint16 }

func (s *seqRecorder) Write(header *rtp.Header, payload []byte, _ interceptor.Attributes) (int, error) {
	if ext := header.GetExtension(1); len(ext) >= 2 {
		s.seqs = append(s.seqs, binary.BigEndian.Uint16(ext))
	}

	return len(payload), nil
}

// lossHeard sends sent packets, then reports packets [from, from+n) with
// every other one lost, as a receiver would once that feedback reaches the
// sender, and returns the loss the estimator reports (0: it heard none).
func lossHeard(t *testing.T, sent, from, n int) float64 {
	t.Helper()

	streamInfo := &interceptor.StreamInfo{
		SSRC:                1,
		RTPHeaderExtensions: []interceptor.RTPHeaderExtension{{URI: transportCCURI, ID: 1}},
	}
	bwe, err := gcc.NewSendSideBWE(gcc.SendSideBWEPacer(gcc.NewNoOpPacer()))
	require.NoError(t, err)
	defer func() { require.NoError(t, bwe.Close()) }()

	rec := &seqRecorder{}
	writer := (&twcc.HeaderExtensionInterceptor{}).BindLocalStream(streamInfo, bwe.AddStream(streamInfo, rec))
	payload := make([]byte, 1200)
	for i := range sent {
		_, err = writer.Write(&rtp.Header{SSRC: 1}, payload, nil)
		require.NoError(t, err)
		if i%5 == 4 {
			time.Sleep(10 * time.Millisecond) // a frame of 5 packets every 10 ms
		}
	}
	require.Len(t, rec.seqs, sent)

	// The receiver reports every 20 packets, as it would every few tens
	// of ms.
	recorder := twcc.NewRecorder(2)
	arrival := time.Now().UnixMicro()
	for i := from; i < from+n; i++ {
		if i%2 == 0 {
			recorder.Record(1, rec.seqs[i], arrival+int64(i/5)*12000+int64(i%5)*200)
		}
		if (i-from)%20 == 19 {
			require.NoError(t, bwe.WriteRTCP(recorder.BuildFeedbackPacket(), nil))
			time.Sleep(20 * time.Millisecond)
		}
	}

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if loss, _ := bwe.GetStats()["averageLoss"].(float64); loss > 0 {
			return loss
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Logf("stats %v", bwe.GetStats())

	return 0
}

func TestSendSideBWEHearsFeedbackOnRecentPackets(t *testing.T) {
	require.Positive(t, lossHeard(t, 400, 300, 100))
}

// More packets in flight than the sender remembers: 400 packets of 1200
// bytes is 3.8 Mbit/s for a 1 s round trip, or 6 Mbit/s at 640 ms.
func TestSendSideBWEHearsFeedbackWithManyPacketsInFlight(t *testing.T) {
	require.Positive(t, lossHeard(t, 400, 0, 100))
}
