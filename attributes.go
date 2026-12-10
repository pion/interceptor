// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

package interceptor

import (
	"bytes"
	"errors"

	"github.com/pion/rtcp"
	"github.com/pion/rtp"
)

type unmarshaledDataKeyType int

const (
	rtpHeaderKey unmarshaledDataKeyType = iota
	rtcpPacketsKey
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
		cached, ok := val.(*cachedRTPHeader)
		if !ok {
			return nil, errInvalidType
		}
		if bytes.HasPrefix(raw, cached.raw) {
			return &cached.header, nil
		}
	}

	var header rtp.Header
	n, err := header.Unmarshal(raw)
	if err != nil {
		return nil, err
	}
	// Parse a copy, so extension payloads do not point into raw.
	cached := &cachedRTPHeader{raw: bytes.Clone(raw[:n])}
	if _, err = cached.header.Unmarshal(cached.raw); err != nil {
		return nil, err
	}
	if a != nil {
		a[rtpHeaderKey] = cached
	}

	return &cached.header, nil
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
