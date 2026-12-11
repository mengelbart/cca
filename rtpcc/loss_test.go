package rtpcc

import (
	"slices"
	"testing"
	"time"
)

// sendN sends n 1000 byte packets 1 ms apart starting at 0.
func sendN(n int) (*Sender, *fakeController) {
	s, cc := newTestSender()
	for i := range n {
		s.OnSent(at(time.Duration(i)*ms), 1, uint16(i), 1000)
	}
	return s, cc
}

func ackSeqs(seqs ...uint16) Feedback {
	var rs []PacketResult
	for _, q := range seqs {
		rs = append(rs, PacketResult{Seq: q, Received: true})
	}
	return twcc(rs...)
}

func TestLossPacketThreshold(t *testing.T) {
	s, cc := sendN(6)
	// Acking 3 loses 0 by the packet threshold only.
	s.OnFeedback(at(40*ms), ackSeqs(3))
	if !slices.Equal(cc.lost, []uint64{0}) {
		t.Fatalf("lost %v", cc.lost)
	}
	if want := []string{"rtt", "lost", "acked"}; !slices.Equal(cc.calls, want) {
		t.Fatalf("calls %v", cc.calls)
	}
	if cc.lostSizes[0] != 1000 || s.BytesInFlight() != 4000 {
		t.Fatalf("size %v in flight %d", cc.lostSizes, s.BytesInFlight())
	}
	if _, ok := s.Packet(0); ok {
		t.Fatal("lost packet still in flight")
	}
	// Packets 1 and 2 are within both thresholds, so a loss time is pending.
	if _, ok := s.LossTime(); !ok {
		t.Fatal("no loss time")
	}
}

func TestLossReordering(t *testing.T) {
	s, cc := sendN(4)
	// Packets 0 and 1 arrive reordered, within both thresholds.
	s.OnFeedback(at(40*ms), ackSeqs(2))
	s.OnFeedback(at(41*ms), ackSeqs(0, 1))
	if len(cc.lost) != 0 || len(cc.spurious) != 0 {
		t.Fatalf("lost %v spurious %v", cc.lost, cc.spurious)
	}
	if s.BytesInFlight() != 1000 {
		t.Fatalf("in flight %d", s.BytesInFlight())
	}
}

func TestLossTimeThreshold(t *testing.T) {
	s, cc := sendN(3)
	// The RTT of 39 ms (sent at 2 ms) gives a loss delay of 43.875 ms.
	s.OnFeedback(at(41*ms), ackSeqs(2))
	if len(cc.lost) != 0 {
		t.Fatalf("lost %v", cc.lost)
	}
	delay := 39*ms + 39*ms/8
	lt, ok := s.LossTime()
	if !ok || lt != at(delay) {
		t.Fatalf("loss time %v, %v", lt, ok)
	}
	s.OnTimeout(at(delay - 1))
	if len(cc.lost) != 0 {
		t.Fatalf("lost early %v", cc.lost)
	}
	s.OnTimeout(at(delay))
	if !slices.Equal(cc.lost, []uint64{0}) {
		t.Fatalf("lost %v", cc.lost)
	}
	lt, ok = s.LossTime()
	if !ok || lt != at(delay+ms) {
		t.Fatalf("loss time %v, %v", lt, ok)
	}
	s.OnTimeout(at(delay + ms))
	if !slices.Equal(cc.lost, []uint64{0, 1}) || s.BytesInFlight() != 0 {
		t.Fatalf("lost %v in flight %d", cc.lost, s.BytesInFlight())
	}
	if _, ok := s.LossTime(); ok {
		t.Fatal("loss time pending")
	}
}

func TestLossTimeThresholdAtFeedback(t *testing.T) {
	s, cc := sendN(3)
	s.OnFeedback(at(41*ms), ackSeqs(2))
	// A later report without new acknowledgements still runs detection.
	s.OnFeedback(at(50*ms), twcc(PacketResult{Seq: 0}))
	if !slices.Equal(cc.lost, []uint64{0, 1}) {
		t.Fatalf("lost %v", cc.lost)
	}
}

func TestNoLossWithoutHigherAck(t *testing.T) {
	s, cc := sendN(3)
	s.OnFeedback(at(40*ms), ackSeqs(0))
	s.OnTimeout(at(time.Second))
	if len(cc.lost) != 0 {
		t.Fatalf("lost %v", cc.lost)
	}
	if _, ok := s.LossTime(); ok {
		t.Fatal("loss time pending")
	}
}

func TestSpuriousLoss(t *testing.T) {
	s, cc := sendN(5)
	s.OnFeedback(at(40*ms), ackSeqs(3))
	if !slices.Equal(cc.lost, []uint64{0}) {
		t.Fatalf("lost %v", cc.lost)
	}
	cc.calls = nil
	s.OnFeedback(at(42*ms), ackSeqs(0))
	if !slices.Equal(cc.spurious, []uint64{0}) {
		t.Fatalf("spurious %v", cc.spurious)
	}
	if want := []string{"spurious"}; !slices.Equal(cc.calls, want) {
		t.Fatalf("calls %v", cc.calls)
	}
	// The packet is not acked again and bytes in flight do not change.
	if len(cc.acked) != 1 || s.BytesInFlight() != 3000 {
		t.Fatalf("acked %v in flight %d", cc.acked, s.BytesInFlight())
	}
	s.OnFeedback(at(43*ms), ackSeqs(0))
	if len(cc.spurious) != 1 {
		t.Fatalf("spurious %v", cc.spurious)
	}
}

func TestCallbackOrder(t *testing.T) {
	s, cc := sendN(8)
	s.OnFeedback(at(40*ms), ackSeqs(3))
	cc.calls = nil
	// Packet 0 is spurious, 4 and 5 are new acks and 1 and 2 are lost.
	s.OnFeedback(at(42*ms), twcc(
		PacketResult{Seq: 0, Received: true},
		PacketResult{Seq: 4, Received: true, ECN: CE},
		PacketResult{Seq: 5, Received: true}))
	if want := []string{"rtt", "ce", "lost", "lost", "spurious", "acked", "acked"}; !slices.Equal(cc.calls, want) {
		t.Fatalf("calls %v", cc.calls)
	}
}

func TestSpuriousLossRTP(t *testing.T) {
	s, cc := sendN(5)
	s.OnFeedback(at(40*ms), Feedback{Key: KeyRTPSeq, Packets: []PacketResult{{SSRC: 1, Seq: 3, Received: true}}})
	if !slices.Equal(cc.lost, []uint64{0}) {
		t.Fatalf("lost %v", cc.lost)
	}
	s.OnFeedback(at(42*ms), Feedback{Key: KeyRTPSeq, Packets: []PacketResult{{SSRC: 1, Seq: 0, Received: true}}})
	if !slices.Equal(cc.spurious, []uint64{0}) {
		t.Fatalf("spurious %v", cc.spurious)
	}
}

func TestLostStateExpires(t *testing.T) {
	s, cc := newTestSender()
	s.OnSent(at(0), 1, 0, 100)
	s.OnFeedback(at(40*ms), ackSeqs(0))
	for i := 1; i <= 4; i++ {
		s.OnSent(at(40*ms), 1, uint16(i), 1000)
	}
	s.OnFeedback(at(80*ms), ackSeqs(4))
	if !slices.Equal(cc.lost, []uint64{1}) {
		t.Fatalf("lost %v", cc.lost)
	}
	// The loss delay is 45 ms, so declared-lost packets are kept for 135 ms.
	s.OnTimeout(at(80*ms + 135*ms))
	if _, ok := s.lost[1]; !ok {
		t.Fatal("expired too early")
	}
	s.OnTimeout(at(80*ms + 136*ms))
	if _, ok := s.lost[1]; ok {
		t.Fatal("not expired")
	}
	if _, ok := s.lostAt[1]; ok {
		t.Fatal("lostAt kept")
	}
	if _, ok := s.byRTP[rtpKey{1, 1}]; ok {
		t.Fatal("RTP key kept")
	}
	s.OnFeedback(at(300*ms), ackSeqs(1))
	if len(cc.spurious) != 0 {
		t.Fatalf("spurious %v", cc.spurious)
	}
}

func TestLostStateCapped(t *testing.T) {
	s, _ := newTestSender()
	s.OnSent(at(0), 1, 0, 1)
	s.OnFeedback(at(10*ms), ackSeqs(0))
	n := maxLost + 100
	for i := 1; i <= n+3; i++ {
		s.OnSent(at(10*ms), 1, uint16(i), 1)
	}
	s.OnFeedback(at(11*ms), twcc(PacketResult{Seq: uint16(n + 3), Received: true}))
	if len(s.lost) != maxLost || len(s.lostAt) != maxLost {
		t.Fatalf("kept %d %d", len(s.lost), len(s.lostAt))
	}
	if _, ok := s.lost[uint64(n)]; !ok {
		t.Fatal("newest dropped")
	}
	if _, ok := s.lost[1]; ok {
		t.Fatal("oldest kept")
	}
}
