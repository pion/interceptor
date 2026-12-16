// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

package red

import (
	"fmt"
	"maps"
	"sync"

	"github.com/pion/interceptor"
	"github.com/pion/rtp"
)

const receiveWindowSize = 64

type receiverOutput struct {
	raw        []byte
	attributes interceptor.Attributes
}

type receiverStream struct {
	next            interceptor.RTPProcessor
	ssrc            uint32
	opusPayloadType uint8
	redPayloadType  uint8
	timestampStep   uint32
	mu              sync.Mutex
	history         receiveHistory
}

type receiveHistoryEntry struct {
	extended  int64
	timestamp uint32
	media     bool
}

type receiveHistory struct {
	entries  [receiveWindowSize]receiveHistoryEntry
	highest  int64
	received uint64 // Bit i records the packet at highest-i.
}

func (stream *receiverStream) Process(raw []byte, attributes interceptor.Attributes) error {
	header, err := attributes.GetRTPHeader(raw)
	if err != nil {
		return err
	}
	if header.SSRC != stream.ssrc {
		return stream.next.Process(raw, attributes)
	}
	if header.Padding {
		var packet rtp.Packet
		if err = packet.Unmarshal(raw); err != nil {
			return err
		}
		if len(packet.Payload) == 0 {
			return stream.processPadding(packet, attributes)
		}
	}
	if header.PayloadType == stream.redPayloadType {
		return stream.processRED(raw, attributes)
	}
	if stream.recordPacket(header, header.PayloadType == stream.opusPayloadType) {
		return stream.next.Process(raw, attributes)
	}

	return nil
}

func (stream *receiverStream) processPadding(packet rtp.Packet, attributes interceptor.Attributes) error {
	if !stream.recordPacket(&packet.Header, false) {
		return nil
	}
	if packet.PayloadType == stream.redPayloadType {
		packet.PayloadType = stream.opusPayloadType
	}
	output, err := newReceiverOutput(packet, attributes)
	if err != nil {
		return err
	}

	return stream.next.Process(output.raw, output.attributes)
}

func (stream *receiverStream) processRED(raw []byte, attributes interceptor.Attributes) error {
	outputs, err := stream.decodeRED(raw, attributes)
	if err != nil {
		return err
	}
	// Each output is a separate media packet. Deliver the remaining packets
	// even if a downstream processor rejects an earlier one.
	for _, output := range outputs {
		if nextErr := stream.next.Process(output.raw, output.attributes); err == nil {
			err = nextErr
		}
	}

	return err
}

func (stream *receiverStream) recordPacket(header *rtp.Header, media bool) bool {
	stream.mu.Lock()
	defer stream.mu.Unlock()

	position := stream.history.position(header.SequenceNumber)
	if stream.history.stale(position, position) || stream.history.contains(position) {
		return false
	}

	stream.history.commit(position, header.Timestamp, media, nil)

	return true
}

func (stream *receiverStream) decodeRED(
	raw []byte, attributes interceptor.Attributes,
) ([]receiverOutput, error) {
	packet, redPayload, err := parseREDPacket(raw, stream.opusPayloadType)
	if err != nil {
		return nil, err
	}

	stream.mu.Lock()
	defer stream.mu.Unlock()

	position := stream.history.position(packet.SequenceNumber)
	if stream.history.stale(position, position) {
		return nil, nil
	}

	outputs, recoveredSequences, err := stream.buildOutputs(
		packet,
		redPayload,
		position,
		attributes,
		!stream.history.contains(position),
	)
	if err != nil {
		return nil, err
	}
	if len(outputs) != 0 {
		stream.history.commit(position, packet.Timestamp, true, recoveredSequences)
	}

	return outputs, nil
}

func (stream *receiverStream) buildOutputs(
	packet rtp.Packet,
	redPayload Payload,
	position int64,
	attributes interceptor.Attributes,
	includePrimary bool,
) ([]receiverOutput, []receiveHistoryEntry, error) {
	candidates := stream.recoveryCandidates(packet.Header, redPayload.RedundantBlocks, position)
	outputs := make([]receiverOutput, 0, len(candidates)+1)
	recoveredSequences := make([]receiveHistoryEntry, 0, len(candidates))
	for _, candidate := range candidates {
		if stream.history.stale(position, candidate.extended) || stream.history.contains(candidate.extended) {
			continue
		}

		output, err := newReceiverOutput(
			recoveredPacket(packet.Header, candidate.block, candidate.extended),
			attributes,
		)
		if err != nil {
			return nil, nil, err
		}

		outputs = append(outputs, output)
		recoveredSequences = append(recoveredSequences, receiveHistoryEntry{
			extended:  candidate.extended,
			timestamp: candidate.timestamp,
			media:     true,
		})
	}

	if includePrimary {
		primaryPacket := rtp.Packet{
			Header:  packet.Header.Clone(),
			Payload: redPayload.PrimaryBlock.Payload,
		}
		primaryPacket.PayloadType = stream.opusPayloadType
		primaryOutput, err := newReceiverOutput(primaryPacket, attributes)
		if err != nil {
			return nil, nil, err
		}
		outputs = append(outputs, primaryOutput)
	}

	return outputs, recoveredSequences, nil
}

func parseREDPacket(raw []byte, opusPayloadType uint8) (rtp.Packet, Payload, error) {
	var packet rtp.Packet
	if err := packet.Unmarshal(raw); err != nil {
		return rtp.Packet{}, Payload{}, err
	}

	var redPayload Payload
	if err := redPayload.Unmarshal(packet.Payload); err != nil {
		return rtp.Packet{}, Payload{}, fmt.Errorf("%w: %w", errInvalidREDPayload, err)
	}
	if redPayload.PrimaryBlock.PayloadType != opusPayloadType {
		return rtp.Packet{}, Payload{}, fmt.Errorf(
			"%w: got %d, expected %d",
			errUnexpectedPrimaryPayloadType,
			redPayload.PrimaryBlock.PayloadType,
			opusPayloadType,
		)
	}
	if len(redPayload.PrimaryBlock.Payload) == 0 {
		return rtp.Packet{}, Payload{}, errEmptyPrimaryPayload
	}

	return packet, redPayload, nil
}

func recoveredPacket(header rtp.Header, block Block, extendedSequence int64) rtp.Packet {
	return rtp.Packet{
		Header: rtp.Header{
			Version:        header.Version,
			PayloadType:    block.PayloadType,
			SequenceNumber: uint16(extendedSequence & 0xffff), //nolint:gosec // Masking restores the wrapped value.
			Timestamp:      header.Timestamp - uint32(block.TimestampOffset),
			SSRC:           header.SSRC,
		},
		Payload: block.Payload,
	}
}

func newReceiverOutput(packet rtp.Packet, attributes interceptor.Attributes) (receiverOutput, error) {
	raw, err := packet.Marshal()
	if err != nil {
		return receiverOutput{}, err
	}

	outputAttributes := maps.Clone(attributes)
	if outputAttributes == nil {
		outputAttributes = interceptor.Attributes{}
	}
	cachedHeader := packet.Header.Clone()
	outputAttributes.SetRTPHeader(&cachedHeader)

	return receiverOutput{raw: raw, attributes: outputAttributes}, nil
}

func (history *receiveHistory) position(sequenceNumber uint16) int64 {
	if history.received == 0 {
		return int64(sequenceNumber)
	}

	return history.highest + int64(int16(sequenceNumber-uint16(history.highest))) //nolint:gosec // Wrapping is intended.
}

func (history *receiveHistory) contains(extended int64) bool {
	age := history.highest - extended

	return age >= 0 && history.received>>age&1 == 1
}

// entry returns the slot for extended; ok reports whether that sequence number was received.
// Slots are only meaningful when ok is true; unwritten slots carry a zero sequence number.
func (history *receiveHistory) entry(extended int64) (receiveHistoryEntry, bool) {
	return history.entries[extended&(receiveWindowSize-1)], history.contains(extended)
}

func (history *receiveHistory) stale(position, extended int64) bool {
	return max(history.highest, position)-extended >= receiveWindowSize
}

func (history *receiveHistory) receivedWith(extended int64) uint64 {
	if extended > history.highest {
		return history.received<<(extended-history.highest) | 1
	}

	return history.received | 1<<(history.highest-extended)
}

func (history *receiveHistory) commit(
	position int64, timestamp uint32, media bool, recovered []receiveHistoryEntry,
) {
	history.received = history.receivedWith(position)
	history.highest = max(history.highest, position)

	for _, entry := range recovered {
		history.received |= 1 << (history.highest - entry.extended)
		history.mark(entry)
	}
	history.mark(receiveHistoryEntry{extended: position, timestamp: timestamp, media: media})
}

func (history *receiveHistory) mark(entry receiveHistoryEntry) {
	history.entries[entry.extended&(receiveWindowSize-1)] = entry
}
