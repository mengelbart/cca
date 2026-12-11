// Package rtcpfb converts pion RTCP congestion control feedback into
// rtpcc.Feedback and writes the transport-wide sequence number header
// extension. It does not depend on pion/interceptor.
//
// All times are in the receiver's clock as cca.Time, in nanoseconds:
//
//   - TWCC arrival times count from the epoch of the 24 bit reference time,
//     which has a resolution of 64 ms.
//   - CCFB arrival and report times count from the epoch of the 32 bit report
//     timestamp, the middle 32 bits of an NTP timestamp (units of 1/65536 s).
//
// The epochs differ between the two formats and are only meaningful relative
// to other times from the same stream of reports. A Converter extends the
// wrapping wire timestamps to monotonic values.
package rtcpfb

import (
	"errors"
	"fmt"
	"time"

	"github.com/mengelbart/cca"
	"github.com/mengelbart/cca/rtpcc"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
)

// TransportCCURI is the URI of the transport-wide sequence number header extension.
const TransportCCURI = "http://www.ietf.org/id/draft-holmer-rmcat-transport-wide-cc-extensions-01"

const (
	twccRefUnit = 64 * time.Millisecond
	// atoUnavailable marks an arrival time offset that is unknown.
	atoUnavailable = 0x1FFF
)

var errMalformedTWCC = errors.New("rtcpfb: malformed transport-wide feedback")

// Converter converts RTCP feedback to rtpcc.Feedback. It remembers the last
// timestamps to extend wrapping ones, so use one Converter per remote peer.
// It is not safe for concurrent use.
type Converter struct {
	twccRef  unwrapper
	ccfbTime unwrapper
}

// Packet converts a single RTCP packet. It returns false if p is not a
// TWCC or CCFB report.
func (c *Converter) Packet(p rtcp.Packet) (rtpcc.Feedback, bool, error) {
	switch p := p.(type) {
	case *rtcp.TransportLayerCC:
		fb, err := c.TWCC(p)
		return fb, true, err
	case *rtcp.CCFeedbackReport:
		return c.CCFB(p), true, nil
	}
	return rtpcc.Feedback{}, false, nil
}

// TWCC converts a transport-wide congestion control report. The result has
// rtpcc.KeyTransportSeq and no report time.
//
// Arrival is the reference time (64 ms units) plus the sum of the receive
// deltas up to the packet, counted from the reference time epoch. It is zero
// for packets reported as received without a delta.
func (c *Converter) TWCC(fb *rtcp.TransportLayerCC) (rtpcc.Feedback, error) {
	out := rtpcc.Feedback{Key: rtpcc.KeyTransportSeq}
	ref := c.twccRef.unwrap(uint64(fb.ReferenceTime), 24)
	arrival := cca.Time(time.Duration(ref) * twccRefUnit)

	out.Packets = make([]rtpcc.PacketResult, 0, fb.PacketStatusCount)
	deltas := fb.RecvDeltas
	add := func(symbol uint16) error {
		if len(out.Packets) >= int(fb.PacketStatusCount) {
			return nil
		}
		r := rtpcc.PacketResult{Seq: fb.BaseSequenceNumber + uint16(len(out.Packets))} //nolint:gosec // bounded by PacketStatusCount
		switch symbol {
		case rtcp.TypeTCCPacketNotReceived:
		case rtcp.TypeTCCPacketReceivedWithoutDelta:
			r.Received = true
		case rtcp.TypeTCCPacketReceivedSmallDelta, rtcp.TypeTCCPacketReceivedLargeDelta:
			if len(deltas) == 0 {
				return errMalformedTWCC
			}
			arrival = arrival.Add(time.Duration(deltas[0].Delta) * time.Microsecond)
			deltas = deltas[1:]
			r.Received, r.Arrival = true, arrival
		default:
			return fmt.Errorf("%w: status symbol %d", errMalformedTWCC, symbol)
		}
		out.Packets = append(out.Packets, r)
		return nil
	}

	for _, chunk := range fb.PacketChunks {
		switch chunk := chunk.(type) {
		case *rtcp.RunLengthChunk:
			for range chunk.RunLength {
				if err := add(chunk.PacketStatusSymbol); err != nil {
					return rtpcc.Feedback{}, err
				}
			}
		case *rtcp.StatusVectorChunk:
			for _, s := range chunk.SymbolList {
				if err := add(s); err != nil {
					return rtpcc.Feedback{}, err
				}
			}
		default:
			return rtpcc.Feedback{}, errMalformedTWCC
		}
	}
	if len(out.Packets) < int(fb.PacketStatusCount) {
		return rtpcc.Feedback{}, errMalformedTWCC
	}
	return out, nil
}

// CCFB converts an RFC 8888 congestion control feedback report. The result
// has rtpcc.KeyRTPSeq and a report time.
//
// ReportTime is the report timestamp (units of 1/65536 s) and Arrival is
// ReportTime minus the arrival time offset (units of 1/1024 s). An offset of
// 0x1FFF means unavailable and gives a zero Arrival.
func (c *Converter) CCFB(fb *rtcp.CCFeedbackReport) rtpcc.Feedback {
	ts := c.ccfbTime.unwrap(uint64(fb.ReportTimestamp), 32)
	report := cca.Time(ts>>16*int64(time.Second) + (ts&0xffff)*int64(time.Second)>>16)
	out := rtpcc.Feedback{Key: rtpcc.KeyRTPSeq, ReportTime: report, HasReportTime: true}
	for _, b := range fb.ReportBlocks {
		for i, m := range b.MetricBlocks {
			r := rtpcc.PacketResult{
				SSRC:     b.MediaSSRC,
				Seq:      b.BeginSequence + uint16(i), //nolint:gosec // wraps like the wire sequence number
				Received: m.Received,
			}
			if m.Received {
				r.ECN = rtpcc.ECN(m.ECN)
				if m.ArrivalTimeOffset != atoUnavailable {
					r.Arrival = report.Add(-time.Duration(int64(m.ArrivalTimeOffset) * int64(time.Second) >> 10))
				}
			}
			out.Packets = append(out.Packets, r)
		}
	}
	return out
}

// unwrapper extends a wrapping counter to int64 by choosing the value nearest
// to the previous one.
type unwrapper struct {
	last int64
	set  bool
}

func (u *unwrapper) unwrap(v uint64, bits uint) int64 {
	mod := int64(1) << bits
	x := int64(v) & (mod - 1) //nolint:gosec // masked to bits
	if u.set {
		x = u.last + ((x-u.last+mod/2)&(mod-1) - mod/2)
	}
	u.last, u.set = x, true
	return x
}

// SetTransportSeq sets the transport-wide sequence number extension with the
// given ID on h, replacing an existing one.
func SetTransportSeq(h *rtp.Header, id uint8, seq uint16) error {
	return h.SetExtension(id, []byte{byte(seq >> 8), byte(seq)})
}

// TransportSeq returns the transport-wide sequence number extension with the
// given ID, if present.
func TransportSeq(h *rtp.Header, id uint8) (uint16, bool) {
	b := h.GetExtension(id)
	if len(b) != 2 {
		return 0, false
	}
	return uint16(b[0])<<8 | uint16(b[1]), true
}
