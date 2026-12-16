// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

package interceptor

import (
	"bytes"
	"encoding/binary"
	"errors"
	"time"

	"github.com/pion/rtcp"
	"github.com/pion/rtp"
)

type unmarshaledDataKeyType int

const (
	rtpHeaderKey unmarshaledDataKeyType = iota
	rtcpPacketsKey
	arrivalTimeKey
)

var errInvalidType = errors.New("found value of invalid type in attributes map")

// Attributes are a generic key/value store used by interceptors.
type Attributes map[any]any

// Get returns the attribute associated with key.
func (a Attributes) Get(key any) any {
	return a[key]
}

// Set sets the attribute associated with key to the given value.
func (a Attributes) Set(key any, val any) {
	a[key] = val
}

// SetRTPHeader stores a header for GetRTPHeader(nil). The next lookup with
// packet bytes parses those bytes. A nil header clears the cache.
// Calling SetRTPHeader on nil attributes is safe.
func (a Attributes) SetRTPHeader(header *rtp.Header) {
	if a == nil {
		return
	}
	if header == nil {
		delete(a, rtpHeaderKey)

		return
	}

	a[rtpHeaderKey] = header
}

// cachedRTPHeader is a header parsed from its own copy of the header bytes,
// so it stays valid after the packet buffer is reused.
type cachedRTPHeader struct {
	raw    []byte
	header rtp.Header
}

// GetRTPHeader returns the RTP header of raw. The parsed header is cached in the
// attributes and reused while raw starts with the same header bytes, so a packet
// that was modified or replaced is parsed again. If the provided attributes is
// nil, GetRTPHeader will always unmarshal but will not cache the result.
// The returned header does not reference raw, and must not be modified.
func (a Attributes) GetRTPHeader(raw []byte) (*rtp.Header, error) {
	if val, ok := a[rtpHeaderKey]; ok {
		switch cached := val.(type) {
		case *cachedRTPHeader:
			if raw == nil || bytes.HasPrefix(raw, cached.raw) {
				return &cached.header, nil
			}
		case *rtp.Header:
			if raw == nil {
				return cached, nil
			}
		default:
			return nil, errInvalidType
		}
	}

	// Parse a copy of the header bytes, so extension payloads do not point into raw.
	cached := &cachedRTPHeader{raw: bytes.Clone(raw[:rtpHeaderSize(raw)])}
	if _, err := cached.header.Unmarshal(cached.raw); err != nil {
		return nil, err
	}
	if a != nil {
		a[rtpHeaderKey] = cached
	}

	return &cached.header, nil
}

// rtpHeaderSize returns the size of the RTP header at the start of raw, as
// rtp.Header.Unmarshal reads it, or len(raw) if raw is too short to hold it.
func rtpHeaderSize(raw []byte) int {
	const fixedSize, csrcSize, extensionHeaderSize = 12, 4, 4
	if len(raw) < fixedSize {
		return len(raw)
	}
	size := fixedSize + csrcSize*int(raw[0]&0x0F)
	if raw[0]&0x10 != 0 {
		if len(raw) < size+extensionHeaderSize {
			return len(raw)
		}
		size += extensionHeaderSize + 4*int(binary.BigEndian.Uint16(raw[size+2:]))
	}

	return min(size, len(raw))
}

// GetRTCPPackets gets the RTCP packets if present. If the packet slice is not
// present, it will be unmarshalled from the raw byte slice and stored in the
// attributes. If the provided attributes is nil, GetRTCPPackets will always
// unmarshal but will not cache the result.
func (a Attributes) GetRTCPPackets(raw []byte) ([]rtcp.Packet, error) {
	if val, ok := a[rtcpPacketsKey]; ok {
		if packets, ok := val.([]rtcp.Packet); ok {
			return packets, nil
		}

		return nil, errInvalidType
	}
	pkts, err := rtcp.Unmarshal(raw)
	if err != nil {
		return nil, err
	}
	if a != nil {
		a[rtcpPacketsKey] = pkts
	}

	return pkts, nil
}

// SetArrivalTime sets when the packet was received from the network.
func (a Attributes) SetArrivalTime(arrival time.Time) {
	a[arrivalTimeKey] = arrival
}

// GetArrivalTime returns the time set by SetArrivalTime, if any.
func (a Attributes) GetArrivalTime() (time.Time, bool) {
	arrival, ok := a[arrivalTimeKey].(time.Time)

	return arrival, ok
}
