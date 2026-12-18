package pion

import (
	"testing"
	"time"

	"github.com/mengelbart/cca"
	"github.com/mengelbart/cca/rtpcc"
	"github.com/pion/rtp"
)

type sentCall struct {
	now  cca.Time
	seq  uint64
	size int
}

// fakeController gates sending by cwnd and a fixed pacing state.
type fakeController struct {
	cca.Controller // panics on methods the sender must not call

	cwnd         int
	pacingBudget bool
	nextSend     cca.Time
	hasNextSend  bool
	sent         []sentCall
}

func (c *fakeController) CanSend(inFlight int) bool       { return inFlight < c.cwnd }
func (c *fakeController) HasPacingBudget(cca.Time) bool   { return c.pacingBudget }
func (c *fakeController) TimeUntilSend() (cca.Time, bool) { return c.nextSend, c.hasNextSend }
func (c *fakeController) OnPacketSent(now cca.Time, seq uint64, size int, inFlight bool) {
	if !inFlight {
		panic("packet not in flight")
	}
	c.sent = append(c.sent, sentCall{now, seq, size})
}

func newFakeController() *fakeController {
	return &fakeController{cwnd: 1 << 30, pacingBudget: true}
}

func newTestSender(cc *fakeController, maxQueue int) (*sender, *rtpcc.Sender) {
	r := rtpcc.NewSender(func(cca.Config) cca.Controller { return cc }, 1200, nil)
	return newSender(r, maxQueue), r
}

func packet(ssrc uint32, rtpSeq uint16, extID uint8, payloadLen int) *queuedPacket {
	return &queuedPacket{
		ssrc:      ssrc,
		twccExtID: extID,
		header:    &rtp.Header{Version: 2, SSRC: ssrc, SequenceNumber: rtpSeq},
		payload:   make([]byte, payloadLen),
	}
}

func transportSeq(t *testing.T, h *rtp.Header, id uint8) uint16 {
	t.Helper()
	b := h.GetExtension(id)
	if b == nil {
		t.Fatal("no transport-wide sequence number")
	}
	var ext rtp.TransportCCExtension
	if err := ext.Unmarshal(b); err != nil {
		t.Fatal(err)
	}
	return ext.TransportSequence
}

func mustPoll(t *testing.T, s *sender, now cca.Time) *queuedPacket {
	t.Helper()
	p, _, _, err := s.poll(now)
	if err != nil {
		t.Fatal(err)
	}
	if p == nil {
		t.Fatal("no packet")
	}
	return p
}

func TestSenderAssignsSequenceNumbers(t *testing.T) {
	cc := newFakeController()
	s, r := newTestSender(cc, 100)
	s.enqueue(packet(1, 100, 5, 1000))
	s.enqueue(packet(2, 7, 0, 500)) // TWCC not negotiated on this stream
	s.enqueue(packet(1, 101, 5, 1000))

	var total int
	for i, want := range []struct {
		ssrc   uint32
		rtpSeq uint16
		hasExt bool
	}{{1, 100, true}, {2, 7, false}, {1, 101, true}} {
		now := cca.Time(-1000 + i) // times may be negative
		p := mustPoll(t, s, now)
		if p.ssrc != want.ssrc || p.header.SequenceNumber != want.rtpSeq {
			t.Fatalf("packet %d: got ssrc %d seq %d", i, p.ssrc, p.header.SequenceNumber)
		}
		if want.hasExt {
			if got := transportSeq(t, p.header, 5); got != uint16(i) {
				t.Fatalf("packet %d: transport seq %d", i, got)
			}
		} else if p.header.Extension {
			t.Fatalf("packet %d: unexpected header extension", i)
		}
		c := cc.sent[i]
		if c.now != now || c.seq != uint64(i) || c.size != p.size() {
			t.Fatalf("packet %d: OnPacketSent(%d, %d, %d), size %d", i, c.now, c.seq, c.size, p.size())
		}
		sp, ok := r.Packet(uint64(i))
		if !ok || sp.SSRC != want.ssrc || sp.RTPSeq != want.rtpSeq || sp.Size != c.size || sp.SentAt != now {
			t.Fatalf("packet %d: recorded %+v", i, sp)
		}
		total += c.size
	}
	if r.BytesInFlight() != total {
		t.Fatalf("BytesInFlight = %d, want %d", r.BytesInFlight(), total)
	}
	if p, _, hasWake, _ := s.poll(0); p != nil || hasWake {
		t.Fatal("empty queue returned a packet or wake time")
	}
}

func TestSenderTransportSequenceWraps(t *testing.T) {
	s, r := newTestSender(newFakeController(), 10)
	for range 1<<16 - 1 {
		r.OnSent(0, 9, 0, 1)
	}
	for _, want := range []uint16{1<<16 - 1, 0} {
		s.enqueue(packet(1, 0, 3, 100))
		if got := transportSeq(t, mustPoll(t, s, 0).header, 3); got != want {
			t.Fatalf("transport seq %d, want %d", got, want)
		}
	}
	if _, ok := r.Packet(1 << 16); !ok {
		t.Fatal("unwrapped sequence number not recorded")
	}
}

func TestSenderCongestionWindow(t *testing.T) {
	cc := newFakeController()
	s, r := newTestSender(cc, 10)
	s.enqueue(packet(1, 0, 0, 1000))
	s.enqueue(packet(1, 1, 0, 1000))
	p := mustPoll(t, s, 0)
	cc.cwnd = r.BytesInFlight()
	if p, _, hasWake, _ := s.poll(0); p != nil || hasWake {
		t.Fatal("sent beyond the congestion window")
	}
	if _, ok := r.Remove(0); !ok {
		t.Fatal("remove failed")
	}
	if r.BytesInFlight() != 0 {
		t.Fatalf("BytesInFlight = %d after remove", r.BytesInFlight())
	}
	if _, ok := r.Remove(0); ok {
		t.Fatal("removed twice")
	}
	if got := mustPoll(t, s, 0); got == p {
		t.Fatal("same packet twice")
	}
}

func TestSenderPacing(t *testing.T) {
	cc := newFakeController()
	s, _ := newTestSender(cc, 10)
	s.enqueue(packet(1, 0, 0, 1000))

	now := cca.Time(0)
	cc.pacingBudget = false
	cc.nextSend, cc.hasNextSend = now.Add(time.Millisecond), true
	p, wake, hasWake, _ := s.poll(now)
	if p != nil || !hasWake || wake != cc.nextSend {
		t.Fatalf("poll = %v, %d, %v, want wake at %d", p, wake, hasWake, cc.nextSend)
	}

	// No pacing delay, or a send time in the past: send now.
	cc.hasNextSend = false
	mustPoll(t, s, now)
	s.enqueue(packet(1, 1, 0, 1000))
	cc.hasNextSend = true
	mustPoll(t, s, cc.nextSend)
}

func TestSenderQueueLimit(t *testing.T) {
	s, _ := newTestSender(newFakeController(), 2)
	if !s.enqueue(packet(1, 0, 0, 10)) || !s.enqueue(packet(1, 1, 0, 10)) {
		t.Fatal("enqueue failed")
	}
	if s.enqueue(packet(1, 2, 0, 10)) {
		t.Fatal("enqueued beyond the limit")
	}
	mustPoll(t, s, 0)
	if !s.enqueue(packet(1, 2, 0, 10)) {
		t.Fatal("enqueue failed after poll")
	}
}

func TestSenderDropStream(t *testing.T) {
	s, _ := newTestSender(newFakeController(), 10)
	s.enqueue(packet(1, 0, 0, 10))
	s.enqueue(packet(2, 0, 0, 10))
	s.enqueue(packet(1, 1, 0, 10))
	s.dropStream(1)
	if p := mustPoll(t, s, 0); p.ssrc != 2 {
		t.Fatalf("got ssrc %d", p.ssrc)
	}
	if p, _, _, _ := s.poll(0); p != nil {
		t.Fatal("dropped packet sent")
	}
}

func TestSenderBacklog(t *testing.T) {
	s, _ := newTestSender(newFakeController(), 3)
	a, b, c := packet(1, 0, 5, 100), packet(2, 0, 0, 200), packet(1, 1, 5, 300)
	sizes := []int{a.size(), b.size(), c.size()}
	for _, p := range []*queuedPacket{a, b, c, packet(1, 2, 5, 400)} { // the last exceeds the limit
		s.enqueue(p)
	}
	if want := sizes[0] + sizes[1] + sizes[2]; s.backlog != want {
		t.Fatalf("backlog %d, want %d", s.backlog, want)
	}
	mustPoll(t, s, 0)
	if want := sizes[1] + sizes[2]; s.backlog != want {
		t.Fatalf("backlog %d after poll, want %d", s.backlog, want)
	}
	s.dropStream(1)
	if s.backlog != sizes[1] {
		t.Fatalf("backlog %d after dropStream, want %d", s.backlog, sizes[1])
	}
	mustPoll(t, s, 0)
	if s.backlog != 0 {
		t.Fatalf("backlog %d with an empty queue", s.backlog)
	}
}
