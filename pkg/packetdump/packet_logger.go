// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

package packetdump

import (
	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
)

// PacketLogger logs RTP and RTCP Packets.
// Arguments may be reused by the caller after a Log method returns, so
// implementations must copy anything they retain.
type PacketLogger interface {
	LogRTPPacket(header *rtp.Header, payload []byte, attributes interceptor.Attributes)
	LogRTCPPackets(pkts []rtcp.Packet, attributes interceptor.Attributes)
}
