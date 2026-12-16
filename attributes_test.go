// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

package interceptor

import (
	"encoding/binary"
	"slices"
	"testing"
	"time"

	"github.com/pion/interceptor/internal/chainorder"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/stretchr/testify/assert"
)

func TestAttributesGetRTPHeader(t *testing.T) {
	t.Run("NilHeader", func(t *testing.T) {
		attributes := Attributes{}
		_, err := attributes.GetRTPHeader(nil)
		assert.Error(t, err)
	})

	t.Run("InvalidType", func(t *testing.T) {
		attributes := Attributes{rtpHeaderKey: "invalid"}
		_, err := attributes.GetRTPHeader(make([]byte, 12))
		assert.ErrorIs(t, err, errInvalidType)
	})

	t.Run("Cached", func(t *testing.T) {
		buf, err := (&rtp.Header{Version: 2, SequenceNumber: 7}).Marshal()
		assert.NoError(t, err)
		attributes := Attributes{}
		first, err := attributes.GetRTPHeader(buf)
		assert.NoError(t, err)
		second, err := attributes.GetRTPHeader(slices.Clone(buf))
		assert.NoError(t, err)
		assert.Same(t, first, second, "the same header bytes reuse the cached header")

		cached, err := attributes.GetRTPHeader(nil)
		assert.NoError(t, err)
		assert.Same(t, first, cached, "nil looks up the cached header")
	})

	t.Run("PacketChanged", func(t *testing.T) {
		buf, err := (&rtp.Header{Version: 2, SequenceNumber: 103, SSRC: 2}).Marshal()
		assert.NoError(t, err)
		attributes := Attributes{}
		header, err := attributes.GetRTPHeader(buf)
		assert.NoError(t, err)
		assert.Equal(t, uint16(103), header.SequenceNumber)

		// Rewrite the packet in place, as RTX decapsulation does.
		binary.BigEndian.PutUint16(buf[2:4], 101)
		binary.BigEndian.PutUint32(buf[8:12], 1)
		header, err = attributes.GetRTPHeader(buf)
		assert.NoError(t, err)
		assert.Equal(t, uint16(101), header.SequenceNumber)
		assert.Equal(t, uint32(1), header.SSRC)
	})

	t.Run("OutlivesBuffer", func(t *testing.T) {
		original := &rtp.Header{Version: 2, Extension: true, ExtensionProfile: 0xBEDE}
		assert.NoError(t, original.SetExtension(1, []byte{0x42}))
		buf, err := original.Marshal()
		assert.NoError(t, err)
		attributes := Attributes{}
		header, err := attributes.GetRTPHeader(buf)
		assert.NoError(t, err)

		clear(buf)
		assert.Equal(t, []byte{0x42}, header.GetExtension(1), "the cached header must not point into the packet buffer")
	})

	t.Run("NotPresent", func(t *testing.T) {
		for msg, nilAttributes := range map[string]bool{"NilAttributes": true, "EmptyAttributes": false} {
			t.Run(msg, func(t *testing.T) {
				var attributes Attributes
				if !nilAttributes {
					attributes = Attributes{}
				}
				hdr := &rtp.Header{
					Version:          0,
					Padding:          false,
					Extension:        false,
					Marker:           false,
					PayloadType:      0,
					SequenceNumber:   0,
					Timestamp:        0,
					SSRC:             0,
					ExtensionProfile: 0,
					Extensions:       nil,
				}
				buf, err := hdr.Marshal()
				assert.NoError(t, err)
				header, err := attributes.GetRTPHeader(buf)
				assert.NoError(t, err)
				assert.Equal(t, hdr, header)

				// If attributes were provided, make sure GetRTPHeader returns cached results.
				if !nilAttributes {
					amortizedAllocs := testing.AllocsPerRun(100, func() {
						_, _ = attributes.GetRTPHeader(buf)
					})
					assert.Zero(t, amortizedAllocs)
				}
			})
		}
	})

	t.Run("NotPresentFromFullRTPPacket", func(t *testing.T) {
		for msg, nilAttributes := range map[string]bool{"NilAttributes": true, "EmptyAttributes": false} {
			t.Run(msg, func(t *testing.T) {
				var attributes Attributes
				if !nilAttributes {
					attributes = Attributes{}
				}
				pkt := &rtp.Packet{Header: rtp.Header{
					Version:          0,
					Padding:          false,
					Extension:        false,
					Marker:           false,
					PayloadType:      0,
					SequenceNumber:   0,
					Timestamp:        0,
					SSRC:             0,
					ExtensionProfile: 0,
					Extensions:       nil,
				}, Payload: make([]byte, 1000)}
				buf, err := pkt.Marshal()
				assert.NoError(t, err)
				header, err := attributes.GetRTPHeader(buf)
				assert.NoError(t, err)
				assert.Equal(t, &pkt.Header, header)
			})
		}
	})
}

func TestAttributesSetRTPHeader(t *testing.T) {
	t.Run("SetAndReplace", func(t *testing.T) {
		attributes := Attributes{}
		first := &rtp.Header{PayloadType: 111}
		second := &rtp.Header{PayloadType: 63}

		attributes.SetRTPHeader(first)
		header, err := attributes.GetRTPHeader(nil)
		assert.NoError(t, err)
		assert.Same(t, first, header)

		attributes.SetRTPHeader(second)
		header, err = attributes.GetRTPHeader(nil)
		assert.NoError(t, err)
		assert.Same(t, second, header)

		raw, err := first.Marshal()
		assert.NoError(t, err)
		header, err = attributes.GetRTPHeader(raw)
		assert.NoError(t, err)
		assert.Equal(t, first, header)
	})

	t.Run("Clear", func(t *testing.T) {
		attributes := Attributes{}
		attributes.SetRTPHeader(&rtp.Header{PayloadType: 63})
		attributes.SetRTPHeader(nil)

		expected := &rtp.Header{Version: 2, PayloadType: 111}
		raw, err := expected.Marshal()
		assert.NoError(t, err)
		header, err := attributes.GetRTPHeader(raw)
		assert.NoError(t, err)
		assert.Equal(t, expected, header)
	})

	t.Run("NilAttributes", func(t *testing.T) {
		var attributes Attributes
		assert.NotPanics(t, func() {
			attributes.SetRTPHeader(&rtp.Header{})
			attributes.SetRTPHeader(nil)
		})
	})
}

func TestAttributesGetRTCPPackets(t *testing.T) {
	t.Run("NilPacket", func(t *testing.T) {
		attributes := Attributes{}
		_, err := attributes.GetRTCPPackets(nil)
		assert.Error(t, err)
	})

	t.Run("Present", func(t *testing.T) {
		attributes := Attributes{
			rtcpPacketsKey: []rtcp.Packet{
				&rtcp.TransportLayerCC{
					Header:             rtcp.Header{Padding: false, Count: 0, Type: 0, Length: 0},
					SenderSSRC:         0,
					MediaSSRC:          0,
					BaseSequenceNumber: 0,
					PacketStatusCount:  0,
					ReferenceTime:      0,
					FbPktCount:         0,
					PacketChunks:       []rtcp.PacketStatusChunk{},
					RecvDeltas:         []*rtcp.RecvDelta{},
				},
			},
		}
		packets, err := attributes.GetRTCPPackets(nil)
		assert.NoError(t, err)
		assert.Equal(t, attributes[rtcpPacketsKey], packets)
	})

	t.Run("NotPresent", func(t *testing.T) {
		for msg, nilAttributes := range map[string]bool{"NilAttributes": true, "EmptyAttributes": false} {
			t.Run(msg, func(t *testing.T) {
				var attributes Attributes
				if !nilAttributes {
					attributes = Attributes{}
				}
				sr := &rtcp.SenderReport{
					SSRC:        0,
					NTPTime:     0,
					RTPTime:     0,
					PacketCount: 0,
					OctetCount:  0,
				}
				buf, err := sr.Marshal()
				assert.NoError(t, err)
				packets, err := attributes.GetRTCPPackets(buf)
				assert.NoError(t, err)
				assert.Equal(t, []rtcp.Packet{sr}, packets)

				// If attributes were provided, make sure GetRTCPPackets returns cached results.
				if !nilAttributes {
					amortizedAllocs := testing.AllocsPerRun(100, func() {
						_, _ = attributes.GetRTCPPackets(buf)
					})
					assert.Zero(t, amortizedAllocs)
				}
			})
		}
	})
}

type bindRemoteStreamFunc func(*StreamInfo, RTPProcessor) RTPProcessor

type testRemoteInterceptor struct {
	NoOp
	bind bindRemoteStreamFunc
}

func (i *testRemoteInterceptor) BindRemoteStream(info *StreamInfo, next RTPProcessor) RTPProcessor {
	return i.bind(info, next)
}

type testPositionedFactory struct {
	at   Position
	bind bindRemoteStreamFunc
}

func (f *testPositionedFactory) NewInterceptor(string) (Interceptor, error) {
	return &testRemoteInterceptor{bind: f.bind}, nil
}

func (f *testPositionedFactory) Position() Position { return f.at }

func TestChainRecoveredEntrySkipsArrivalObservers(t *testing.T) {
	var seen []string
	observe := func(name string) bindRemoteStreamFunc {
		return func(_ *StreamInfo, next RTPProcessor) RTPProcessor {
			return RTPProcessorFunc(func(b []byte, a Attributes) error {
				seen = append(seen, name)

				return next.Process(b, a)
			})
		}
	}

	registry := &Registry{}
	for _, observer := range []struct {
		name string
		at   Position
	}{
		{"application", PositionApplication},
		{"jitterbuffer", chainorder.JitterBuffer.Position()},
		{"nack", chainorder.NACKGenerator.Position()},
		{"before-nack", chainorder.NACKGenerator.Position().Before()},
		{"receiver-report", chainorder.ReceiverReport.Position()},
		{"ccfb", chainorder.CCFBSender.Position()},
		{"twcc", chainorder.TWCCSender.Position()},
		{"stats", chainorder.Stats.Position()},
		{"network", PositionNetwork},
	} {
		registry.Add(&testPositionedFactory{at: observer.at, bind: observe(observer.name)})
	}
	chain, err := registry.Build("")
	assert.NoError(t, err)

	var delivered []Attributes
	bound := chain.BindRemoteStream(&StreamInfo{SSRC: 1}, RTPProcessorFunc(
		func(_ []byte, a Attributes) error {
			delivered = append(delivered, a)

			return nil
		},
	))
	processor, ok := bound.(RTPRecoveryProcessor)
	assert.True(t, ok)

	assert.NoError(t, processor.Process(make([]byte, 12), nil))
	assert.Equal(t, []string{
		"network", "stats", "twcc", "ccfb", "receiver-report",
		"before-nack", "nack", "jitterbuffer", "application",
	}, seen)

	seen = nil
	assert.NoError(t, processor.ProcessRecovered(make([]byte, 12), Attributes{"key": "value"}))
	assert.Equal(t, []string{"before-nack", "nack", "jitterbuffer", "application"}, seen)
	assert.Len(t, delivered, 2)
	assert.Equal(t, "value", delivered[1].Get("key"))
}

func TestNewChainHasNoRecoveryEntry(t *testing.T) {
	var seen []string
	observe := func(name string) Interceptor {
		return &testRemoteInterceptor{bind: func(_ *StreamInfo, next RTPProcessor) RTPProcessor {
			return RTPProcessorFunc(func(b []byte, a Attributes) error {
				seen = append(seen, name)

				return next.Process(b, a)
			})
		}}
	}
	chain := NewChain([]Interceptor{observe("first"), observe("second")})
	deliver := RTPProcessorFunc(func([]byte, Attributes) error { return nil })

	// NewChain does not know where recovered RTP enters.
	_, ok := chain.BindRemoteStream(&StreamInfo{SSRC: 1}, deliver).(RTPRecoveryProcessor)
	assert.False(t, ok)

	repair := chain.BindRemoteStream(&StreamInfo{SSRC: 2, Repair: true}, deliver)
	assert.NoError(t, repair.Process(make([]byte, 12), nil))
	assert.Equal(t, []string{"first", "second"}, seen)

	registry := &Registry{}
	registry.Add(&testPositionedFactory{at: chainorder.TWCCSender.Position(), bind: func(_ *StreamInfo, next RTPProcessor) RTPProcessor {
		return next
	}})
	inner, err := registry.Build("")
	assert.NoError(t, err)
	nested := NewChain([]Interceptor{inner, observe("receiver-report")})
	_, ok = nested.BindRemoteStream(&StreamInfo{SSRC: 1}, deliver).(RTPRecoveryProcessor)
	assert.False(t, ok)
}

func TestAttributesArrivalTime(t *testing.T) {
	attributes := Attributes{}
	_, ok := attributes.GetArrivalTime()
	assert.False(t, ok)

	arrival := time.Date(2026, time.December, 14, 23, 0, 0, 0, time.UTC)
	attributes.SetArrivalTime(arrival)
	got, ok := attributes.GetArrivalTime()
	assert.True(t, ok)
	assert.Equal(t, arrival, got)
}
