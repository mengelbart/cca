package pacer

import (
	"math"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/mengelbart/cca"
)

const packetSize = 1280

// negative, as with synctest
const start = cca.Time(-time.Hour)

func eq[T comparable](t *testing.T, want, got T) {
	t.Helper()
	if want != got {
		t.Fatalf("want %v, got %v", want, got)
	}
}

func next(t *testing.T, p *Pacer, rate Bandwidth) cca.Time {
	t.Helper()
	at, ok := p.TimeUntilSend(rate)
	if !ok {
		t.Fatal("expected a pacing delay")
	}
	return at
}

func TestPacing(t *testing.T) {
	rate := 50 * Bandwidth(packetSize) * BytesPerSecond // 50 full-size packets per second
	p := New(packetSize)
	now := start
	_, ok := p.TimeUntilSend(rate)
	eq(t, false, ok)
	budget := p.Budget(now, rate)
	eq(t, MaxBurstPackets*packetSize, budget)

	// consume the initial budget
	for budget > 0 {
		_, ok := p.TimeUntilSend(rate)
		eq(t, false, ok)
		eq(t, budget, p.Budget(now, rate))
		p.SentPacket(now, packetSize, rate)
		budget -= packetSize
	}

	// now packets are paced
	for range 5 {
		eq(t, 0, p.Budget(now, rate))
		nextPacket := next(t, p, rate)
		eq(t, time.Second/50, nextPacket.Sub(now))
		now = nextPacket
		p.SentPacket(now, packetSize, rate)
	}

	nextPacket := next(t, p, rate)
	eq(t, time.Second/50, nextPacket.Sub(now))
	// a delayed packet doesn't delay the next one
	p.SentPacket(nextPacket.Add(time.Millisecond), packetSize, rate)
	eq(t, time.Second/50, next(t, p, rate).Sub(nextPacket))

	// a half-size packet
	now = next(t, p, rate)
	p.SentPacket(now, packetSize/2, rate)
	eq(t, packetSize/2, p.Budget(now, rate))
	eq(t, time.Second/100, next(t, p, rate).Sub(now))
	p.SentPacket(next(t, p, rate), packetSize/2, rate)

	now = next(t, p, rate)
	// budget accumulates while idle, up to the max burst size
	eq(t, 5*packetSize, p.Budget(now.Add(4*time.Second/50), rate))
	eq(t, MaxBurstPackets*packetSize, p.Budget(now.Add(time.Hour), rate))
	p.SentPacket(now, packetSize, rate)
	eq(t, 0, p.Budget(now, rate))

	// reduce the rate
	rate = 10 * Bandwidth(packetSize) * BytesPerSecond
	eq(t, time.Second/10, next(t, p, rate).Sub(now))
}

func TestUpdatePacketSize(t *testing.T) {
	const rate = 50 * Bandwidth(packetSize) * BytesPerSecond
	p := New(packetSize)
	now := start
	for p.Budget(now, rate) > 0 {
		p.SentPacket(now, packetSize, rate)
	}
	eq(t, time.Second/50, next(t, p, rate).Sub(now))
	// twice the packet size takes twice as long
	const newSize = 2 * packetSize
	p.SetMaxDatagramSize(newSize)
	eq(t, 2*time.Second/50, next(t, p, rate).Sub(now))
	eq(t, MaxBurstPackets*newSize, p.Budget(now.Add(time.Hour), rate))
}

func TestFastPacing(t *testing.T) {
	const rate = 10000 * Bandwidth(packetSize) * BytesPerSecond
	p := New(packetSize)
	now := start
	for p.Budget(now, rate) > 0 {
		p.SentPacket(now, packetSize, rate)
	}
	// the timer isn't armed for less than MinPacingDelay: send bursts instead
	eq(t, time.Millisecond, next(t, p, rate).Sub(now))
	eq(t, 10*packetSize, p.Budget(now.Add(time.Millisecond), rate))

	now = now.Add(time.Millisecond)
	for range 10 {
		if p.Budget(now, rate) == 0 {
			t.Fatal("no budget")
		}
		p.SentPacket(now, packetSize, rate)
	}
	eq(t, 0, p.Budget(now, rate))
	eq(t, time.Millisecond, next(t, p, rate).Sub(now))
}

func TestNoOverflows(t *testing.T) {
	const rate Bandwidth = math.MaxUint64
	p := New(packetSize)
	now := start
	p.SentPacket(now, packetSize, rate)
	for range 100000 {
		if p.Budget(now.Add(time.Duration(rand.Int64N(math.MaxInt64))), rate) == 0 {
			t.Fatal("no budget")
		}
	}

	burstCount := 1
	for p.Budget(now, rate) > 0 {
		burstCount++
		p.SentPacket(now, packetSize, rate)
	}
	eq(t, MaxBurstPackets, burstCount)
	eq(t, 0, p.Budget(now, rate))

	n := next(t, p, rate)
	eq(t, MinPacingDelay, n.Sub(now))
	if p.Budget(n, rate) <= packetSize {
		t.Fatal("expected more than one packet of budget")
	}
}

func TestBandwidthFromDelta(t *testing.T) {
	eq(t, 1000*BytesPerSecond, BandwidthFromDelta(1, time.Millisecond))
}
