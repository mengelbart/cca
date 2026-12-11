package rtcpfb

import (
	"reflect"
	"testing"
	"time"

	"github.com/mengelbart/cca"
	"github.com/mengelbart/cca/rtpcc"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
)

// roundTrip marshals and parses p.
func roundTrip(t *testing.T, p rtcp.Packet) rtcp.Packet {
	t.Helper()
	b, err := p.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	pkts, err := rtcp.Unmarshal(b)
	if err != nil || len(pkts) != 1 {
		t.Fatalf("unmarshal: %v, %d packets", err, len(pkts))
	}
	return pkts[0]
}

func delta(typ uint16, us int64) *rtcp.RecvDelta {
	return &rtcp.RecvDelta{Type: typ, Delta: us}
}

// twcc builds a report with one two-bit status vector (up to 7 packets).
func twcc(base uint16, ref uint32, symbols []uint16, deltas ...*rtcp.RecvDelta) *rtcp.TransportLayerCC {
	t := &rtcp.TransportLayerCC{
		SenderSSRC:         1,
		MediaSSRC:          2,
		BaseSequenceNumber: base,
		PacketStatusCount:  uint16(len(symbols)),
		ReferenceTime:      ref,
		PacketChunks: []rtcp.PacketStatusChunk{&rtcp.StatusVectorChunk{
			Type:       rtcp.TypeTCCStatusVectorChunk,
			SymbolSize: rtcp.TypeTCCSymbolSizeTwoBit,
			SymbolList: append(symbols, make([]uint16, 7-len(symbols))...),
		}},
		RecvDeltas: deltas,
	}
	setHeader(t)
	return t
}

// setHeader fills in the RTCP header of t.
func setHeader(t *rtcp.TransportLayerCC) {
	raw := 20 + 2*len(t.PacketChunks)
	for _, d := range t.RecvDeltas {
		raw++
		if d.Type == rtcp.TypeTCCPacketReceivedLargeDelta {
			raw++
		}
	}
	t.Header = rtcp.Header{
		Padding: raw%4 != 0,
		Count:   rtcp.FormatTCC,
		Type:    rtcp.TypeTransportSpecificFeedback,
		Length:  uint16((t.MarshalSize() / 4) - 1), //nolint:gosec // small
	}
}

func TestTWCC(t *testing.T) {
	const (
		lost  = rtcp.TypeTCCPacketNotReceived
		small = rtcp.TypeTCCPacketReceivedSmallDelta
		large = rtcp.TypeTCCPacketReceivedLargeDelta
	)
	in := twcc(10, 100, []uint16{small, lost, large, small},
		delta(small, 250), delta(large, -1000), delta(small, 2500))
	var c Converter
	fb, err := c.TWCC(roundTrip(t, in).(*rtcp.TransportLayerCC))
	if err != nil {
		t.Fatal(err)
	}
	ref := cca.Time(100 * 64 * time.Millisecond)
	want := rtpcc.Feedback{
		Key: rtpcc.KeyTransportSeq,
		Packets: []rtpcc.PacketResult{
			{Seq: 10, Received: true, Arrival: ref.Add(250 * time.Microsecond)},
			{Seq: 11},
			{Seq: 12, Received: true, Arrival: ref.Add(-750 * time.Microsecond)},
			{Seq: 13, Received: true, Arrival: ref.Add(1750 * time.Microsecond)},
		},
	}
	if !reflect.DeepEqual(fb, want) {
		t.Fatalf("got %+v\nwant %+v", fb, want)
	}
}

func TestTWCCRunLengthAndNoDelta(t *testing.T) {
	in := &rtcp.TransportLayerCC{
		SenderSSRC:         1,
		MediaSSRC:          2,
		BaseSequenceNumber: 0,
		PacketStatusCount:  5,
		ReferenceTime:      1,
		PacketChunks: []rtcp.PacketStatusChunk{
			&rtcp.RunLengthChunk{Type: rtcp.TypeTCCRunLengthChunk, PacketStatusSymbol: rtcp.TypeTCCPacketReceivedSmallDelta, RunLength: 2},
			&rtcp.RunLengthChunk{Type: rtcp.TypeTCCRunLengthChunk, PacketStatusSymbol: rtcp.TypeTCCPacketNotReceived, RunLength: 3},
		},
		RecvDeltas: []*rtcp.RecvDelta{delta(rtcp.TypeTCCPacketReceivedSmallDelta, 0), delta(rtcp.TypeTCCPacketReceivedSmallDelta, 500)},
	}
	setHeader(in)
	var c Converter
	fb, err := c.TWCC(roundTrip(t, in).(*rtcp.TransportLayerCC))
	if err != nil {
		t.Fatal(err)
	}
	if len(fb.Packets) != 5 {
		t.Fatalf("got %d packets", len(fb.Packets))
	}
	for i, p := range fb.Packets {
		if p.Seq != uint16(i) || p.Received != (i < 2) {
			t.Fatalf("packet %d: %+v", i, p)
		}
	}
	if d := fb.Packets[1].Arrival.Sub(fb.Packets[0].Arrival); d != 500*time.Microsecond {
		t.Fatalf("delta %v", d)
	}
}

func TestTWCCSeqWrap(t *testing.T) {
	const small = rtcp.TypeTCCPacketReceivedSmallDelta
	in := twcc(65534, 5, []uint16{small, small, small, small},
		delta(small, 0), delta(small, 250), delta(small, 250), delta(small, 250))
	var c Converter
	fb, err := c.TWCC(roundTrip(t, in).(*rtcp.TransportLayerCC))
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []uint16{65534, 65535, 0, 1} {
		if fb.Packets[i].Seq != want {
			t.Fatalf("packet %d: seq %d, want %d", i, fb.Packets[i].Seq, want)
		}
	}
}

func TestTWCCReferenceTimeWrap(t *testing.T) {
	const small = rtcp.TypeTCCPacketReceivedSmallDelta
	var c Converter
	var last cca.Time
	for i, ref := range []uint32{0xfffffe, 0xffffff, 0, 1} {
		in := twcc(uint16(i), ref, []uint16{small}, delta(small, 250))
		fb, err := c.TWCC(roundTrip(t, in).(*rtcp.TransportLayerCC))
		if err != nil {
			t.Fatal(err)
		}
		got := fb.Packets[0].Arrival
		if i > 0 {
			if d := got.Sub(last); d != 64*time.Millisecond {
				t.Fatalf("report %d: arrival advanced by %v", i, d)
			}
		}
		last = got
	}
	// A report that is slightly older than the last one stays before it.
	in := twcc(9, 0xffffff, []uint16{small}, delta(small, 250))
	fb, err := c.TWCC(roundTrip(t, in).(*rtcp.TransportLayerCC))
	if err != nil {
		t.Fatal(err)
	}
	if d := last.Sub(fb.Packets[0].Arrival); d != 128*time.Millisecond {
		t.Fatalf("reordered report is %v before", d)
	}
}

func TestTWCCMalformed(t *testing.T) {
	const small = rtcp.TypeTCCPacketReceivedSmallDelta
	var c Converter
	if _, err := c.TWCC(twcc(0, 0, []uint16{small})); err == nil {
		t.Fatal("missing delta accepted")
	}
	in := twcc(0, 0, nil)
	in.PacketChunks = nil
	in.PacketStatusCount = 3
	if _, err := c.TWCC(in); err == nil {
		t.Fatal("short status list accepted")
	}
}

func TestCCFB(t *testing.T) {
	in := &rtcp.CCFeedbackReport{
		SenderSSRC:      9,
		ReportTimestamp: 10 << 16, // 10 s
		ReportBlocks: []rtcp.CCFeedbackReportBlock{
			{MediaSSRC: 100, BeginSequence: 65534, MetricBlocks: []rtcp.CCFeedbackMetricBlock{
				{Received: true, ECN: rtcp.ECNECT0, ArrivalTimeOffset: 512},
				{Received: false},
				{Received: true, ECN: rtcp.ECNCE, ArrivalTimeOffset: 0},
				{Received: true, ArrivalTimeOffset: 0x1FFF},
			}},
			{MediaSSRC: 200, BeginSequence: 7, MetricBlocks: []rtcp.CCFeedbackMetricBlock{
				{Received: true, ECN: rtcp.ECNECT1, ArrivalTimeOffset: 1024},
			}},
		},
	}
	var c Converter
	pkt, ok, err := c.Packet(roundTrip(t, in))
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	rt := cca.Time(10 * time.Second)
	want := rtpcc.Feedback{
		Key:           rtpcc.KeyRTPSeq,
		ReportTime:    rt,
		HasReportTime: true,
		Packets: []rtpcc.PacketResult{
			{SSRC: 100, Seq: 65534, Received: true, ECN: rtpcc.ECT0, Arrival: rt.Add(-500 * time.Millisecond)},
			{SSRC: 100, Seq: 65535},
			{SSRC: 100, Seq: 0, Received: true, ECN: rtpcc.CE, Arrival: rt},
			{SSRC: 100, Seq: 1, Received: true},
			{SSRC: 200, Seq: 7, Received: true, ECN: rtpcc.ECT1, Arrival: rt.Add(-time.Second)},
		},
	}
	if !reflect.DeepEqual(pkt, want) {
		t.Fatalf("got %+v\nwant %+v", pkt, want)
	}
}

func TestCCFBReportTimeWrap(t *testing.T) {
	var c Converter
	var last cca.Time
	for i, ts := range []uint32{0xffff0000, 0xffffffff, 0, 0x10000} {
		fb := c.CCFB(&rtcp.CCFeedbackReport{ReportTimestamp: ts})
		if i > 0 && !fb.ReportTime.After(last) {
			t.Fatalf("report %d: time %v not after %v", i, fb.ReportTime, last)
		}
		last = fb.ReportTime
	}
	if want := cca.Time(65537 * time.Second); last.Sub(want) != 0 {
		t.Fatalf("got %v, want %v", last, want)
	}
}

func TestPacketIgnoresOther(t *testing.T) {
	var c Converter
	if _, ok, err := c.Packet(&rtcp.PictureLossIndication{}); ok || err != nil {
		t.Fatal(ok, err)
	}
}

func TestTransportSeq(t *testing.T) {
	h := &rtp.Header{Version: 2}
	if _, ok := TransportSeq(h, 4); ok {
		t.Fatal("extension present")
	}
	for _, seq := range []uint16{0, 1, 0xffff} {
		if err := SetTransportSeq(h, 4, seq); err != nil {
			t.Fatal(err)
		}
		if got, ok := TransportSeq(h, 4); !ok || got != seq {
			t.Fatalf("got %d, %v, want %d", got, ok, seq)
		}
	}
	buf, err := h.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	var parsed rtp.Header
	if _, err := parsed.Unmarshal(buf); err != nil {
		t.Fatal(err)
	}
	if got, _ := TransportSeq(&parsed, 4); got != 0xffff {
		t.Fatalf("after marshal: %d", got)
	}
}
