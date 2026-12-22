package rtpcc

import (
	"slices"
	"testing"
	"time"

	"github.com/mengelbart/cca"
)

const ms = time.Millisecond

func at(d time.Duration) cca.Time { return cca.Time(d) }

func twcc(rs ...PacketResult) Feedback { return Feedback{Key: KeyTransportSeq, Packets: rs} }

func recv(seq uint16, arrival time.Duration) PacketResult {
	return PacketResult{Seq: seq, Received: true, Arrival: at(arrival)}
}

func ackedSeqs(cc *fakeController) []uint64 {
	var out []uint64
	for _, p := range cc.acked {
		out = append(out, p.Seq)
	}
	return out
}

func TestFeedbackTWCC(t *testing.T) {
	s, cc := newTestSender()
	for i := range 4 {
		s.OnSent(at(time.Duration(i)*10*ms), 1, uint16(100+i), 1000)
	}
	// Packet 2 is reported out of order and packet 3 as not received.
	s.OnFeedback(at(60*ms), twcc(recv(2, 1025*ms), recv(0, 1005*ms), PacketResult{Seq: 3}, recv(1, 1015*ms)))

	if got := ackedSeqs(cc); !slices.Equal(got, []uint64{0, 1, 2}) {
		t.Fatalf("acked %v", got)
	}
	if want := (cca.AckedPacket{Seq: 2, Size: 1000, SentAt: at(20 * ms), Arrival: at(1025 * ms)}); cc.acked[2] != want {
		t.Fatalf("acked[2] = %+v, want %+v", cc.acked[2], want)
	}
	if want := []string{"rtt", "acked", "acked", "acked"}; !slices.Equal(cc.calls, want) {
		t.Fatalf("calls %v", cc.calls)
	}
	for _, p := range cc.priors {
		if p != 4000 {
			t.Fatalf("priorInFlight %v", cc.priors)
		}
	}
	// No ack delay without a report time.
	if want := (rttSample{at(20 * ms), at(60 * ms), 40 * ms}); cc.rttSamples[0] != want {
		t.Fatalf("rtt sample %+v, want %+v", cc.rttSamples[0], want)
	}
	if s.rtt.SmoothedRTT() != 40*ms {
		t.Fatalf("smoothed RTT %v", s.rtt.SmoothedRTT())
	}
	if s.BytesInFlight() != 1000 {
		t.Fatalf("BytesInFlight = %d", s.BytesInFlight())
	}
	if _, ok := s.Packet(3); !ok {
		t.Fatal("not received packet dropped")
	}
}

type arrivalSampler struct {
	fakeController
	arrival        cca.Time
	arrivalSamples int
}

func (c *arrivalSampler) OnRTTSampleWithArrival(sentAt, now cca.Time, rtt time.Duration, arrival cca.Time) {
	c.arrival = arrival
	c.arrivalSamples++
	c.OnRTTSample(sentAt, now, rtt)
}

func TestFeedbackRTTSampleArrival(t *testing.T) {
	cc := &arrivalSampler{}
	s := NewSender(func(cca.Config) cca.Controller { return cc }, 1200, nil)
	s.OnSent(at(0), 1, 0, 1000)
	s.OnSent(at(10*ms), 1, 1, 1000)
	s.OnFeedback(at(50*ms), twcc(recv(1, time.Second), recv(0, time.Second-10*ms)))
	if cc.arrival != at(time.Second) {
		t.Fatalf("sample arrival = %v, want arrival of largest newly acked packet", cc.arrival)
	}
	if want := (rttSample{at(10 * ms), at(50 * ms), 40 * ms}); cc.rttSamples[0] != want {
		t.Fatalf("RTT sample = %+v, want %+v", cc.rttSamples[0], want)
	}

	s.OnSent(at(60*ms), 1, 2, 1000)
	s.OnFeedback(at(110*ms), twcc(recv(2, 0)))
	if cc.arrivalSamples != 1 || len(cc.rttSamples) != 2 {
		t.Fatalf("sample without arrival: %d arrival samples, RTT samples %v", cc.arrivalSamples, cc.rttSamples)
	}
}

func TestFeedbackCCFB(t *testing.T) {
	s, cc := newTestSender()
	s.OnSent(at(-100*ms), 3, 0, 100)
	s.OnFeedback(at(-80*ms), Feedback{Key: KeyRTPSeq, Packets: []PacketResult{{SSRC: 3, Seq: 0, Received: true}}})
	cc.calls, cc.acked, cc.rttSamples = nil, nil, nil

	s.OnSent(at(0), 1, 500, 1000)
	s.OnSent(at(10*ms), 2, 7, 800)
	s.OnSent(at(20*ms), 1, 501, 1000)
	fb := Feedback{
		Key: KeyRTPSeq,
		Packets: []PacketResult{
			{SSRC: 1, Seq: 500, Received: true, Arrival: at(5000 * ms)},
			{SSRC: 2, Seq: 7, Received: true, Arrival: at(5008 * ms)},
			{SSRC: 1, Seq: 501},
		},
		ReportTime:    at(5018 * ms),
		HasReportTime: true,
	}
	s.OnFeedback(at(50*ms), fb)

	if got := ackedSeqs(cc); !slices.Equal(got, []uint64{1, 2}) {
		t.Fatalf("acked %v", got)
	}
	// Largest acked is seq 2, sent at 10ms. The report delay is not subtracted.
	if want := (rttSample{at(10 * ms), at(50 * ms), 40 * ms}); cc.rttSamples[0] != want {
		t.Fatalf("rtt sample %+v, want %+v", cc.rttSamples[0], want)
	}
	if s.BytesInFlight() != 1000 {
		t.Fatalf("BytesInFlight = %d", s.BytesInFlight())
	}
}

func TestFeedbackWireSeqWrap(t *testing.T) {
	s, cc := newTestSender()
	s.nextSeq = 1<<16 - 2
	for range 4 {
		s.OnSent(0, 1, 0, 100) // seqs 65534, 65535, 65536, 65537
	}
	s.OnFeedback(at(10*ms), twcc(recv(65535, 0), recv(1, 0)))
	if got := ackedSeqs(cc); !slices.Equal(got, []uint64{65535, 65537}) {
		t.Fatalf("acked %v", got)
	}
	// Wire values never sent are ignored.
	s.OnFeedback(at(20*ms), twcc(recv(5, 0), recv(2, 0)))
	if len(cc.acked) != 2 {
		t.Fatalf("acked %v", ackedSeqs(cc))
	}
}

func TestFeedbackUnknownWireSeq(t *testing.T) {
	s, cc := newTestSender()
	s.OnFeedback(at(ms), twcc(recv(0, 0))) // nothing sent yet
	s.OnSent(0, 1, 0, 100)
	s.OnFeedback(at(ms), twcc(recv(65535, 0))) // would precede the first packet
	if len(cc.calls) != 0 {
		t.Fatalf("calls %v", cc.calls)
	}
}

func TestFeedbackOverlap(t *testing.T) {
	s, cc := newTestSender()
	for i := range 3 {
		s.OnSent(at(time.Duration(i)*ms), 1, uint16(i), 100)
	}
	s.OnFeedback(at(10*ms), twcc(recv(0, 0), recv(1, 0)))
	cc.calls = nil
	s.OnFeedback(at(20*ms), twcc(recv(0, 0), recv(1, 0), recv(2, 0)))
	if got := ackedSeqs(cc); !slices.Equal(got, []uint64{0, 1, 2}) {
		t.Fatalf("acked %v", got)
	}
	if want := []string{"rtt", "acked"}; !slices.Equal(cc.calls, want) {
		t.Fatalf("calls %v", cc.calls)
	}
	cc.calls = nil
	s.OnFeedback(at(30*ms), twcc(recv(0, 0), recv(2, 0)))
	if len(cc.calls) != 0 {
		t.Fatalf("calls for duplicate report: %v", cc.calls)
	}
	if s.BytesInFlight() != 0 {
		t.Fatalf("BytesInFlight = %d", s.BytesInFlight())
	}
}

func TestFeedbackNoRTTSampleWithoutAdvance(t *testing.T) {
	s, cc := newTestSender()
	for i := range 3 {
		s.OnSent(at(time.Duration(i)*ms), 1, uint16(i), 100)
	}
	s.OnFeedback(at(50*ms), twcc(recv(2, 0)))
	// Packet 0 is acknowledged late and is below the largest acknowledged.
	s.OnFeedback(at(52*ms), twcc(recv(0, 0)))
	if len(cc.rttSamples) != 1 {
		t.Fatalf("rtt samples %v", cc.rttSamples)
	}
	if want := []string{"rtt", "acked", "acked"}; !slices.Equal(cc.calls, want) {
		t.Fatalf("calls %v", cc.calls)
	}
	if got := ackedSeqs(cc); !slices.Equal(got, []uint64{2, 0}) {
		t.Fatalf("acked %v", got)
	}
}

func TestFeedbackECN(t *testing.T) {
	s, cc := newTestSender()
	for i := range 4 {
		s.OnSent(at(time.Duration(i)*ms), 1, uint16(i), 100)
	}
	ceMark := recv(1, 0)
	ceMark.ECN = CE
	ect := recv(2, 0)
	ect.ECN = ECT0
	s.OnFeedback(at(10*ms), twcc(recv(0, 0), ceMark, ect))
	if want := []string{"rtt", "ce", "acked", "acked", "acked"}; !slices.Equal(cc.calls, want) {
		t.Fatalf("calls %v", cc.calls)
	}
	if !slices.Equal(cc.ceLargest, []uint64{2}) {
		t.Fatalf("OnECNCE %v", cc.ceLargest)
	}

	// A repeated CE mark is ignored with its packet.
	cc.calls = nil
	s.OnFeedback(at(30*ms), twcc(ceMark, recv(3, 0)))
	if want := []string{"rtt", "acked"}; !slices.Equal(cc.calls, want) {
		t.Fatalf("calls %v", cc.calls)
	}
}

type clockResetter struct {
	fakeController
	resets int
}

func (c *clockResetter) ResetArrivalClock() { c.resets++ }

func TestFeedbackArrivalClockReset(t *testing.T) {
	cc := &clockResetter{}
	s := NewSender(func(cca.Config) cca.Controller { return cc }, 1200, nil)
	for i := range 4 {
		s.OnSent(at(time.Duration(i)*ms), 1, uint16(i), 1000)
	}
	ccfb := func(seq uint16, arrival time.Duration) Feedback {
		r := PacketResult{SSRC: 1, Seq: seq, Received: true}
		if arrival > 0 {
			r.Arrival = at(arrival)
		}
		return Feedback{Key: KeyRTPSeq, Packets: []PacketResult{r}}
	}
	for i, tc := range []struct {
		fb   Feedback
		want int
	}{
		{twcc(recv(0, time.Second)), 0},
		{ccfb(1, 0), 0}, // no arrival time
		{ccfb(3, 2*time.Second), 1},
		{ccfb(2, 2*time.Second), 1},
	} {
		s.OnFeedback(at(time.Duration(10+i)*ms), tc.fb)
		if cc.resets != tc.want {
			t.Fatalf("report %d: %d resets, want %d", i, cc.resets, tc.want)
		}
	}
}
