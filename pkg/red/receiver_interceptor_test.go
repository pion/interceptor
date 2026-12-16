// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

package red

import (
	"bytes"
	"testing"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/interceptor/pkg/jitterbuffer"
	"github.com/pion/interceptor/pkg/nack"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type capturedPacket struct {
	packet     rtp.Packet
	attributes interceptor.Attributes
}

type capturedPackets []capturedPacket

func (packets *capturedPackets) Process(raw []byte, attributes interceptor.Attributes) error {
	var packet rtp.Packet
	if err := packet.Unmarshal(bytes.Clone(raw)); err != nil {
		return err
	}
	*packets = append(*packets, capturedPacket{packet: packet, attributes: attributes})

	return nil
}

func newTestReceiver(
	t *testing.T, info *interceptor.StreamInfo, downstream interceptor.RTPProcessor,
) interceptor.RTPProcessor {
	t.Helper()

	// These synthetic fixtures declare continuous 20 ms packetization.
	return newTestReceiverWithOptions(t, info, downstream, ReceiverPacketDuration(20*time.Millisecond))
}

func newTestReceiverWithOptions(
	tb testing.TB, info *interceptor.StreamInfo, downstream interceptor.RTPProcessor, opts ...ReceiverOption,
) interceptor.RTPProcessor {
	tb.Helper()

	factory, err := NewReceiverInterceptor(opts...)
	require.NoError(tb, err)

	receiver, err := factory.NewInterceptor("")
	require.NoError(tb, err)
	tb.Cleanup(func() {
		require.NoError(tb, receiver.Close())
	})

	return receiver.BindRemoteStream(info, downstream)
}

func marshalPacket(t *testing.T, packet rtp.Packet) []byte {
	t.Helper()

	raw, err := packet.Marshal()
	require.NoError(t, err)

	return raw
}

func marshalREDPayload(t *testing.T, payload Payload) []byte {
	t.Helper()

	raw, err := payload.Marshal()
	require.NoError(t, err)

	return raw
}

func paddingOnlyPacket(sequenceNumber uint16, timestamp uint32, paddingSize byte) rtp.Packet {
	return rtp.Packet{Header: rtp.Header{
		Version:        2,
		Padding:        true,
		PayloadType:    testREDPayloadType,
		SequenceNumber: sequenceNumber,
		Timestamp:      timestamp,
		SSRC:           testSSRC,
		PaddingSize:    paddingSize,
	}}
}

func TestReceiverInterceptorForwardsPaddingOnlyPackets(t *testing.T) {
	opusPadding := paddingOnlyPacket(3, 1_920, 1)
	opusPadding.PayloadType = testOpusPayloadType

	var outputs capturedPackets
	processor := newTestReceiver(t, opusStreamInfo(), &outputs)
	for _, packet := range []rtp.Packet{
		paddingOnlyPacket(1, 960, 50),
		paddingOnlyPacket(1, 960, 50),
		timestampREDPacket(t, 2, 960),
		opusPadding,
	} {
		require.NoError(t, processor.Process(marshalPacket(t, packet), interceptor.Attributes{"custom": "value"}))
	}

	require.Len(t, outputs, 3)
	for index, paddingSize := range []byte{50, 0, 1} {
		packet := outputs[index].packet
		assert.Equal(t, uint16(index+1), packet.SequenceNumber) //nolint:gosec // G115
		assert.Equal(t, uint8(testOpusPayloadType), packet.PayloadType)
		assert.Equal(t, paddingSize, packet.Header.PaddingSize)
		assert.Equal(t, paddingSize != 0, len(packet.Payload) == 0)
		assert.Equal(t, "value", outputs[index].attributes.Get("custom"))
	}
}

func paddingBetweenMedia() []rtp.Packet {
	return []rtp.Packet{
		makePlainPacket(1, 960, []byte{1}),
		makePlainPacket(2, 1_920, []byte{2}),
		paddingOnlyPacket(3, 1_920, 50),
		makePlainPacket(4, 2_880, []byte{4}),
	}
}

func TestReceiverInterceptorPaddingOnlyPacketsWithNACK(t *testing.T) {
	info := opusStreamInfo()
	info.RTCPFeedback = []interceptor.RTCPFeedback{{Type: "nack"}}
	factory, err := nack.NewGeneratorInterceptor(nack.GeneratorInterval(time.Millisecond))
	require.NoError(t, err)
	generator, err := factory.NewInterceptor("")
	require.NoError(t, err)

	var outputs capturedPackets
	processor := newTestReceiverWithOptions(t, info, generator.BindRemoteStream(info, &outputs))
	for _, packet := range append(paddingBetweenMedia(), makePlainPacket(6, 4_800, []byte{6})) {
		require.NoError(t, processor.Process(marshalPacket(t, packet), interceptor.Attributes{}))
	}

	written := make(chan []rtcp.Packet, 1)
	generator.BindRTCPWriter(interceptor.RTCPWriterFunc(
		func(packets []rtcp.Packet, _ interceptor.Attributes) (int, error) {
			select {
			case written <- packets:
			default:
			}

			return 0, nil
		},
	))
	defer func() {
		require.NoError(t, generator.Close())
	}()

	select {
	case packets := <-written:
		require.Len(t, packets, 1)
		report, ok := packets[0].(*rtcp.TransportLayerNack)
		require.True(t, ok)
		assert.Equal(t, rtcp.NackPairsFromSequenceNumbers([]uint16{5}), report.Nacks)
	case <-time.After(5 * time.Second):
		require.Fail(t, "no NACK for the lost packet")
	}
}

func TestReceiverInterceptorPaddingOnlyPacketsWithJitterBuffer(t *testing.T) {
	factory, err := jitterbuffer.NewInterceptor(
		jitterbuffer.WithBufferOptions(jitterbuffer.WithMinimumPacketCount(1)),
	)
	require.NoError(t, err)
	buffer, err := factory.NewInterceptor("")
	require.NoError(t, err)
	defer func() {
		require.NoError(t, buffer.Close())
	}()

	var outputs capturedPackets
	info := opusStreamInfo()
	processor := newTestReceiverWithOptions(t, info, buffer.BindRemoteStream(info, &outputs))
	packets := paddingBetweenMedia()
	for _, packet := range packets {
		require.NoError(t, processor.Process(marshalPacket(t, packet), interceptor.Attributes{}))
	}

	require.Len(t, outputs, len(packets))
	assert.Equal(t, uint16(4), outputs[len(outputs)-1].packet.SequenceNumber)
}

func TestReceiverInterceptorPassesThroughAnotherSSRC(t *testing.T) {
	packet := makePlainPacket(1, 960, []byte{1})
	packet.PayloadType = testREDPayloadType
	packet.SSRC++
	raw := marshalPacket(t, packet)
	attributes := interceptor.Attributes{"custom": "value"}
	var outputs capturedPackets
	processor := newTestReceiver(t, opusStreamInfo(), &outputs)

	require.NoError(t, processor.Process(raw, attributes))
	require.Len(t, outputs, 1)
	assert.Equal(t, raw, marshalPacket(t, outputs[0].packet))
	assert.Equal(t, "value", outputs[0].attributes.Get("custom"))
}

func TestReceiverInterceptorRejectsInvalidPackets(t *testing.T) {
	header := rtp.Header{
		Version:        2,
		PayloadType:    testREDPayloadType,
		SequenceNumber: 1,
		SSRC:           testSSRC,
	}
	malformedPadding := marshalPacket(t, paddingOnlyPacket(1, 960, 4))
	malformedPadding[len(malformedPadding)-1] = 0
	validPacket := makeREDPacket(t, rtp.Header{
		Version:        2,
		SequenceNumber: 2,
		Timestamp:      1_920,
		SSRC:           testSSRC,
	}, nil, []byte{2})
	tests := []struct {
		name    string
		raw     []byte
		err     error
		message string
	}{
		{
			name: "EmptyREDWithoutPadding",
			raw:  marshalPacket(t, rtp.Packet{Header: header}),
			err:  errInvalidREDPayload,
		},
		{
			name: "TruncatedREDHeader",
			raw:  marshalPacket(t, rtp.Packet{Header: header, Payload: []byte{followBit}}),
			err:  errInvalidREDPayload,
		},
		{
			name: "PrimaryPayloadType",
			raw: marshalPacket(t, rtp.Packet{Header: header, Payload: marshalREDPayload(t, Payload{
				PrimaryBlock: Block{PayloadType: testOpusPayloadType - 1, Payload: []byte{1}},
			})}),
			err: errUnexpectedPrimaryPayloadType,
		},
		{
			name: "EmptyPrimaryPayload",
			raw: marshalPacket(t, rtp.Packet{Header: header, Payload: marshalREDPayload(t, Payload{
				PrimaryBlock: Block{PayloadType: testOpusPayloadType},
			})}),
			err: errEmptyPrimaryPayload,
		},
		{
			name:    "MalformedRTPPadding",
			raw:     malformedPadding,
			message: "invalid RTP padding",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var outputs capturedPackets
			processor := newTestReceiver(t, opusStreamInfo(), &outputs)

			err := processor.Process(test.raw, nil)
			assert.Empty(t, outputs)
			if test.err != nil {
				assert.ErrorIs(t, err, test.err)
			} else {
				assert.ErrorContains(t, err, test.message)
				assert.NotErrorIs(t, err, errInvalidREDPayload)
			}

			require.NoError(t, processor.Process(marshalPacket(t, validPacket), nil))
			require.Len(t, outputs, 1)
			packet := outputs[0].packet
			assert.Equal(t, uint16(2), packet.SequenceNumber)
			assert.Equal(t, testOpusPayloadType, packet.PayloadType)
			assert.Equal(t, []byte{2}, packet.Payload)
		})
	}
}

func TestInterceptorsBypassIneligibleStreams(t *testing.T) {
	tests := []struct {
		name   string
		change func(*interceptor.StreamInfo)
	}{
		{"NonOpus", func(info *interceptor.StreamInfo) { info.MimeType = "video/VP8" }},
		{"NoREDPayloadType", func(info *interceptor.StreamInfo) { info.PayloadTypeForwardErrorCorrection = 0 }},
		{"SamePayloadType", func(info *interceptor.StreamInfo) { info.PayloadTypeForwardErrorCorrection = info.PayloadType }},
		{"InvalidOpusPayloadType", func(info *interceptor.StreamInfo) { info.PayloadType = maxPayloadType + 1 }},
		{"InvalidREDPayloadType", func(info *interceptor.StreamInfo) { info.PayloadTypeForwardErrorCorrection = maxPayloadType + 1 }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			info := opusStreamInfo()
			test.change(info)

			writer := &capturedWriter{}
			assert.Same(t, writer, newTestSender(t, info, writer))

			var outputs capturedPackets
			assert.Same(t, &outputs, newTestReceiverWithOptions(t, info, &outputs))
		})
	}
}
