package rtpcc

import "github.com/mengelbart/cca"

// ECN is the ECN codepoint of a received packet, with the values of RFC 8888.
type ECN uint8

// ECN codepoints.
const (
	NotECT ECN = 0
	ECT1   ECN = 1
	ECT0   ECN = 2
	CE     ECN = 3
)

// KeyKind selects how the packets of a Feedback are identified.
type KeyKind uint8

const (
	// KeyTransportSeq identifies packets by the transport-wide sequence
	// number (TWCC). PacketResult.SSRC is unused.
	KeyTransportSeq KeyKind = iota
	// KeyRTPSeq identifies packets by SSRC and RTP sequence number (RFC 8888).
	KeyRTPSeq
)

// PacketResult is the receiver's report about one packet.
type PacketResult struct {
	SSRC uint32 // only with KeyRTPSeq
	// Seq is the wire sequence number, the transport-wide one or the RTP one
	// depending on Feedback.Key.
	Seq uint16
	// Received is false if the packet has not been received. This is not final
	// since the packet may be reordered.
	Received bool
	// Arrival is the arrival time in the receiver's clock. Only meaningful if
	// Received. Zero if unknown.
	Arrival cca.Time
	ECN     ECN // only meaningful if Received
}

// Feedback is a congestion control feedback report in a form independent of
// the RTCP wire format. Reports may overlap with earlier ones.
type Feedback struct {
	Key     KeyKind
	Packets []PacketResult
	// ReportTime is the time the report was generated, in the same clock as
	// PacketResult.Arrival. Only valid if HasReportTime. RTT samples do not
	// subtract the ack delay derived from it.
	ReportTime    cca.Time
	HasReportTime bool
}
