package rtpcc

import (
	"testing"
	"time"

	"github.com/mengelbart/cca"
)

type sentCall struct {
	now  cca.Time
	seq  uint64
	size int
}

// fakeController gates sending by cwnd and a fixed pacing state.
type fakeController struct {
	cca.Controller // panics on methods the sender must not call

	cfg          cca.Config
	cwnd         int
	pacingBudget bool
	nextSend     cca.Time
	hasNextSend  bool
	rate         uint64
	sent         []sentCall
	calls        []string // feedback callbacks in call order
	acked        []cca.AckedPacket
	priors       []int
	rttSamples   []rttSample
	ceLargest    []uint64
	lost         []uint64
	lostSizes    []int
	spurious     []uint64
}

type rttSample struct {
	sentAt, now cca.Time
	rtt         time.Duration
}

func (c *fakeController) OnRTTSample(sentAt, now cca.Time, rtt time.Duration) {
	c.calls = append(c.calls, "rtt")
	c.rttSamples = append(c.rttSamples, rttSample{sentAt, now, rtt})
}

func (c *fakeController) OnECNCE(largest uint64) {
	c.calls = append(c.calls, "ce")
	c.ceLargest = append(c.ceLargest, largest)
}

func (c *fakeController) OnPacketLost(seq uint64, size int) {
	c.calls = append(c.calls, "lost")
	c.lost = append(c.lost, seq)
	c.lostSizes = append(c.lostSizes, size)
}

func (c *fakeController) OnSpuriousLoss(seq uint64) {
	c.calls = append(c.calls, "spurious")
	c.spurious = append(c.spurious, seq)
}

func (c *fakeController) OnPacketAcked(p cca.AckedPacket, prior int) {
	c.calls = append(c.calls, "acked")
	c.acked = append(c.acked, p)
	c.priors = append(c.priors, prior)
}

func (c *fakeController) CanSend(inFlight int) bool       { return inFlight < c.cwnd }
func (c *fakeController) HasPacingBudget(cca.Time) bool   { return c.pacingBudget }
func (c *fakeController) TimeUntilSend() (cca.Time, bool) { return c.nextSend, c.hasNextSend }
func (c *fakeController) PacingRate() uint64              { return c.rate }
func (c *fakeController) OnPacketSent(now cca.Time, seq uint64, size int, inFlight bool) {
	if !inFlight {
		panic("packet not in flight")
	}
	c.sent = append(c.sent, sentCall{now, seq, size})
}

func newTestSender() (*Sender, *fakeController) {
	cc := &fakeController{cwnd: 1 << 30, pacingBudget: true}
	s := NewSender(func(cfg cca.Config) cca.Controller {
		cc.cfg = cfg
		return cc
	}, 1200, nil)
	return s, cc
}

func mustReady(t *testing.T, s *Sender, now cca.Time) {
	t.Helper()
	if ok, _, _ := s.Ready(now); !ok {
		t.Fatal("not ready")
	}
}

func TestNewSenderConfig(t *testing.T) {
	_, cc := newTestSender()
	if cc.cfg.RTT == nil || cc.cfg.MaxDatagramSize != 1200 {
		t.Fatalf("config %+v", cc.cfg)
	}
}

func TestOnSent(t *testing.T) {
	s, cc := newTestSender()
	var total int
	for i, want := range []struct {
		ssrc   uint32
		rtpSeq uint16
		size   int
	}{{1, 100, 1000}, {2, 7, 500}, {1, 101, 1000}} {
		now := cca.Time(-1000 + i) // times may be negative
		seq := s.OnSent(now, want.ssrc, want.rtpSeq, want.size)
		if seq != uint64(i) {
			t.Fatalf("packet %d: seq %d", i, seq)
		}
		if c := cc.sent[i]; c != (sentCall{now, seq, want.size}) {
			t.Fatalf("packet %d: OnPacketSent %+v", i, c)
		}
		want := SentPacket{seq, want.ssrc, want.rtpSeq, want.size, now}
		if p, ok := s.Packet(seq); !ok || p != want {
			t.Fatalf("packet %d: Packet = %+v, %v", i, p, ok)
		}
		if p, ok := s.PacketByRTP(want.SSRC, want.RTPSeq); !ok || p != want {
			t.Fatalf("packet %d: PacketByRTP = %+v, %v", i, p, ok)
		}
		total += want.Size
	}
	if s.BytesInFlight() != total {
		t.Fatalf("BytesInFlight = %d, want %d", s.BytesInFlight(), total)
	}
	if _, ok := s.PacketByRTP(3, 100); ok {
		t.Fatal("found packet of unknown SSRC")
	}
}

func TestSequenceNumberDoesNotWrap(t *testing.T) {
	s, _ := newTestSender()
	s.nextSeq = 1<<16 - 1
	s.OnSent(0, 1, 0, 100)
	if got := s.OnSent(0, 1, 1, 100); got != 1<<16 {
		t.Fatalf("seq %d", got)
	}
	if _, ok := s.Packet(1 << 16); !ok {
		t.Fatal("unwrapped sequence number not recorded")
	}
}

func TestRemove(t *testing.T) {
	s, _ := newTestSender()
	s.OnSent(0, 1, 5, 1000)
	s.OnSent(0, 1, 6, 500)
	if _, ok := s.Remove(0); !ok {
		t.Fatal("remove failed")
	}
	if s.BytesInFlight() != 500 {
		t.Fatalf("BytesInFlight = %d", s.BytesInFlight())
	}
	if _, ok := s.Remove(0); ok {
		t.Fatal("removed twice")
	}
	if _, ok := s.Packet(0); ok {
		t.Fatal("removed packet found")
	}
	if _, ok := s.PacketByRTP(1, 5); ok {
		t.Fatal("removed packet found by RTP sequence number")
	}
	if _, ok := s.PacketByRTP(1, 6); !ok {
		t.Fatal("other packet lost")
	}
}

func TestRTPSequenceReuse(t *testing.T) {
	s, _ := newTestSender()
	old := s.OnSent(0, 1, 5, 100)
	cur := s.OnSent(0, 1, 5, 100) // RTP sequence number wrapped around
	if p, ok := s.PacketByRTP(1, 5); !ok || p.Seq != cur {
		t.Fatalf("PacketByRTP = %+v, %v, want seq %d", p, ok, cur)
	}
	s.Remove(old)
	if p, ok := s.PacketByRTP(1, 5); !ok || p.Seq != cur {
		t.Fatal("removing the old packet dropped the index of the new one")
	}
}

func TestReadyCongestionWindow(t *testing.T) {
	s, cc := newTestSender()
	mustReady(t, s, 0)
	s.OnSent(0, 1, 0, 1000)
	cc.cwnd = s.BytesInFlight()
	if ok, _, hasWake := s.Ready(0); ok || hasWake {
		t.Fatal("ready beyond the congestion window")
	}
	s.Remove(0)
	mustReady(t, s, 0)
}

func TestReadyPacing(t *testing.T) {
	s, cc := newTestSender()
	now := cca.Time(0)
	cc.pacingBudget = false
	cc.nextSend, cc.hasNextSend = now.Add(time.Millisecond), true
	ok, wake, hasWake := s.Ready(now)
	if ok || !hasWake || wake != cc.nextSend {
		t.Fatalf("Ready = %v, %d, %v, want wake at %d", ok, wake, hasWake, cc.nextSend)
	}
	mustReady(t, s, cc.nextSend) // send time reached
	cc.hasNextSend = false       // no pacing delay
	mustReady(t, s, now)
}

func TestPacingRate(t *testing.T) {
	s, cc := newTestSender()
	cc.rate = 1_000_000
	if s.PacingRate() != 1_000_000 {
		t.Fatalf("PacingRate = %d", s.PacingRate())
	}
}
