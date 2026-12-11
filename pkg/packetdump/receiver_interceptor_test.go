// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

package packetdump

import (
	"bytes"
	"testing"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/interceptor/internal/test"
	"github.com/pion/logging"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/stretchr/testify/assert"
)

func TestReceiverFilterEverythingOut(t *testing.T) {
	buf := bytes.Buffer{}

	factory, err := NewReceiverInterceptor(
		RTPWriter(&buf),
		RTCPWriter(&buf),
		Log(logging.NewDefaultLoggerFactory().NewLogger("test")),
		RTPFilter(func(*rtp.Packet) bool {
			return false
		}),
		RTCPFilter(func([]rtcp.Packet) bool {
			return false
		}),
	)
	assert.NoError(t, err)

	testInterceptor, err := factory.NewInterceptor("")
	assert.NoError(t, err)

	assert.Zero(t, buf.Len())

	stream := test.NewMockStream(&interceptor.StreamInfo{
		SSRC:      123456,
		ClockRate: 90000,
	}, testInterceptor)
	defer func() {
		assert.NoError(t, stream.Close())
	}()

	stream.ReceiveRTCP([]rtcp.Packet{&rtcp.PictureLossIndication{
		SenderSSRC: 123,
		MediaSSRC:  456,
	}})
	stream.ReceiveRTP(&rtp.Packet{Header: rtp.Header{
		SequenceNumber: uint16(0),
	}})

	// Give time for packets to be handled and stream written to.
	time.Sleep(50 * time.Millisecond)

	err = testInterceptor.Close()
	assert.NoError(t, err)

	// Every packet should have been filtered out – nothing should be written.
	assert.Zero(t, buf.Len())
}

func TestReceiverFilterNothing(t *testing.T) {
	buf := bytes.Buffer{}

	factory, err := NewReceiverInterceptor(
		RTPWriter(&buf),
		RTCPWriter(&buf),
		Log(logging.NewDefaultLoggerFactory().NewLogger("test")),
		RTPFilter(func(*rtp.Packet) bool {
			return true
		}),
		RTCPFilter(func([]rtcp.Packet) bool {
			return true
		}),
	)
	assert.NoError(t, err)

	testInterceptor, err := factory.NewInterceptor("")
	assert.NoError(t, err)

	assert.EqualValues(t, 0, buf.Len())

	stream := test.NewMockStream(&interceptor.StreamInfo{
		SSRC:      123456,
		ClockRate: 90000,
	}, testInterceptor)
	defer func() {
		assert.NoError(t, stream.Close())
	}()

	stream.ReceiveRTCP([]rtcp.Packet{&rtcp.PictureLossIndication{
		SenderSSRC: 123,
		MediaSSRC:  456,
	}})
	stream.ReceiveRTP(&rtp.Packet{Header: rtp.Header{
		SequenceNumber: uint16(0),
	}})

	// Give time for packets to be handled and stream written to.
	time.Sleep(50 * time.Millisecond)

	err = testInterceptor.Close()
	assert.NoError(t, err)

	assert.NotZero(t, buf.Len())
}

func TestReceiverCustomBinaryFormatter(t *testing.T) {
	rtpBuf := bytes.Buffer{}
	rtcpBuf := bytes.Buffer{}

	factory, err := NewReceiverInterceptor(
		RTPWriter(&rtpBuf),
		RTCPWriter(&rtcpBuf),
		Log(logging.NewDefaultLoggerFactory().NewLogger("test")),
		// custom binary formatter to dump only seqno mod 256
		RTPBinaryFormatter(func(p *rtp.Packet, _ interceptor.Attributes) ([]byte, error) {
			return []byte{byte(p.SequenceNumber & 0xFF)}, nil
		}),
		// custom binary formatter to dump only DestinationSSRCs mod 256
		RTCPBinaryFormatter(func(p rtcp.Packet, _ interceptor.Attributes) ([]byte, error) {
			b := make([]byte, 0)
			for _, ssrc := range p.DestinationSSRC() {
				b = append(b, byte(ssrc))
			}

			return b, nil
		}),
	)
	assert.NoError(t, err)

	testInterceptor, err := factory.NewInterceptor("")
	assert.NoError(t, err)

	assert.EqualValues(t, 0, rtpBuf.Len())
	assert.EqualValues(t, 0, rtcpBuf.Len())

	stream := test.NewMockStream(&interceptor.StreamInfo{
		SSRC:      123456,
		ClockRate: 90000,
	}, testInterceptor)
	defer func() {
		assert.NoError(t, stream.Close())
	}()

	stream.ReceiveRTCP([]rtcp.Packet{&rtcp.PictureLossIndication{
		SenderSSRC: 123,
		MediaSSRC:  45,
	}})
	stream.ReceiveRTP(&rtp.Packet{Header: rtp.Header{
		SequenceNumber: uint16(123),
	}})

	// Give time for packets to be handled and stream written to.
	time.Sleep(50 * time.Millisecond)

	err = testInterceptor.Close()
	assert.NoError(t, err)

	// check that there is custom formatter results in buffer
	assert.Equal(t, []byte{123}, rtpBuf.Bytes())
	assert.Equal(t, []byte{45}, rtcpBuf.Bytes())
}

func TestReceiverRTCPPerPacketFilter(t *testing.T) {
	buf := bytes.Buffer{}

	factory, err := NewReceiverInterceptor(
		RTCPWriter(&buf),
		Log(logging.NewDefaultLoggerFactory().NewLogger("test")),
		RTCPPerPacketFilter(func(packet rtcp.Packet) bool {
			_, isPli := packet.(*rtcp.PictureLossIndication)

			return isPli
		}),
		RTCPBinaryFormatter(func(p rtcp.Packet, _ interceptor.Attributes) ([]byte, error) {
			assert.IsType(t, &rtcp.PictureLossIndication{}, p)

			return []byte{123}, nil
		}),
	)
	assert.NoError(t, err)

	testInterceptor, err := factory.NewInterceptor("")
	assert.NoError(t, err)

	assert.EqualValues(t, 0, buf.Len())

	stream := test.NewMockStream(&interceptor.StreamInfo{
		SSRC:      123456,
		ClockRate: 90000,
	}, testInterceptor)
	defer func() {
		assert.NoError(t, stream.Close())
	}()

	stream.ReceiveRTCP([]rtcp.Packet{&rtcp.PictureLossIndication{
		SenderSSRC: 123,
		MediaSSRC:  456,
	}})
	stream.ReceiveRTCP([]rtcp.Packet{&rtcp.ReceiverReport{
		SSRC: 789,
	}})
	// Give time for packets to be handled and stream written to.
	time.Sleep(50 * time.Millisecond)

	err = testInterceptor.Close()
	assert.NoError(t, err)

	// Only single PictureLossIndication should have been written.
	assert.Equal(t, []byte{123}, buf.Bytes())
}

func TestReceiverDumpsPacketWhenReadBufferIsReused(t *testing.T) {
	pkts := make([][]byte, 2)
	for i := range pkts {
		header := rtp.Header{Version: 2, SequenceNumber: uint16(i)}
		assert.NoError(t, header.SetExtension(1, []byte{byte(i), byte(i)}))
		raw, err := (&rtp.Packet{Header: header, Payload: []byte{byte(i), byte(i), byte(i)}}).Marshal()
		assert.NoError(t, err)
		pkts[i] = raw
	}

	overwritten := make(chan struct{})
	var dumped []*rtp.Packet
	factory, err := NewReceiverInterceptor(
		RTPWriter(&bytes.Buffer{}),
		RTPFormatter(func(pkt *rtp.Packet, _ interceptor.Attributes) string {
			<-overwritten
			dumped = append(dumped, pkt.Clone())

			return ""
		}),
	)
	assert.NoError(t, err)

	testInterceptor, err := factory.NewInterceptor("")
	assert.NoError(t, err)

	next := 0
	reader := testInterceptor.BindRemoteStream(&interceptor.StreamInfo{}, interceptor.RTPReaderFunc(
		func(b []byte, attributes interceptor.Attributes) (int, interceptor.Attributes, error) {
			n := copy(b, pkts[next])
			if next == 1 {
				close(overwritten)
			}
			next++

			return n, attributes, nil
		},
	))

	buf := make([]byte, 1500)
	for range pkts {
		_, _, err = reader.Read(buf, nil)
		assert.NoError(t, err)
	}
	assert.NoError(t, testInterceptor.Close())

	assert.Len(t, dumped, len(pkts))
	for i, pkt := range dumped {
		assert.Equal(t, []byte{byte(i), byte(i)}, pkt.GetExtension(1))
		assert.Equal(t, []byte{byte(i), byte(i), byte(i)}, pkt.Payload)
	}
}

func TestReceiverDumpsRTCPWhenReadBufferIsReused(t *testing.T) {
	batches := make([][]byte, 2)
	for i := range batches {
		data := []byte{byte(i), byte(i), byte(i), byte(i)}
		raw, err := rtcp.Marshal([]rtcp.Packet{
			&rtcp.ApplicationDefined{SSRC: 1, Name: "test", Data: data},
			&rtcp.ReceiverReport{SSRC: 1, ProfileExtensions: data},
		})
		assert.NoError(t, err)
		batches[i] = raw
	}

	overwritten := make(chan struct{})
	var dumped [][]rtcp.Packet
	factory, err := NewReceiverInterceptor(
		RTCPWriter(&bytes.Buffer{}),
		RTCPFormatter(func(pkts []rtcp.Packet, _ interceptor.Attributes) string {
			<-overwritten
			dumped = append(dumped, pkts)

			return ""
		}),
	)
	assert.NoError(t, err)

	testInterceptor, err := factory.NewInterceptor("")
	assert.NoError(t, err)

	next := 0
	reader := testInterceptor.BindRTCPReader(interceptor.RTCPReaderFunc(
		func(b []byte, attributes interceptor.Attributes) (int, interceptor.Attributes, error) {
			n := copy(b, batches[next])
			if next == 1 {
				close(overwritten)
			}
			next++

			return n, attributes, nil
		},
	))

	buf := make([]byte, 1500)
	for range batches {
		_, _, err = reader.Read(buf, nil)
		assert.NoError(t, err)
	}
	assert.NoError(t, testInterceptor.Close())

	assert.Len(t, dumped, len(batches))
	for i, pkts := range dumped {
		data := []byte{byte(i), byte(i), byte(i), byte(i)}
		assert.Len(t, pkts, 2)
		app, ok := pkts[0].(*rtcp.ApplicationDefined)
		assert.True(t, ok)
		assert.Equal(t, data, app.Data)
		rr, ok := pkts[1].(*rtcp.ReceiverReport)
		assert.True(t, ok)
		assert.Equal(t, data, rr.ProfileExtensions)
	}
}
