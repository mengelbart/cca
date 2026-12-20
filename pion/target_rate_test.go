package pion

import (
	"testing"

	"github.com/mengelbart/cca"
)

func TestRateSmoother(t *testing.T) {
	s := rateSmoother{alpha: 0.5}
	if got := s.update(0); got != 0 {
		t.Fatalf("unknown rate: %d", got)
	}
	if got := s.update(1000); got != 1000 {
		t.Fatalf("first sample: %d", got)
	}
	if got := s.update(2000); got != 1500 {
		t.Fatalf("second sample: %d", got)
	}
	if got := s.update(0); got != 1500 {
		t.Fatalf("zero sample changed average: %d", got)
	}
}

func TestWithRateSmoothingInvalid(t *testing.T) {
	newCC, err := FromRegistry("gcc")
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range []float64{0, -1, 1.5} {
		if _, err := New(newCC, cca.Config{}, WithRateSmoothing(a)); err == nil {
			t.Fatalf("alpha %v accepted", a)
		}
	}
}

func TestTargetRate(t *testing.T) {
	newCC, err := FromRegistry("gcc")
	if err != nil {
		t.Fatal(err)
	}
	var calls []uint64
	c, err := New(newCC, cca.Config{}, WithRateSmoothing(0.5), WithTargetRateCallback(func(r uint64) { calls = append(calls, r) }))
	if err != nil {
		t.Fatal(err)
	}
	raw := c.sender.cc.PacingRate()
	if raw == 0 {
		t.Fatal("controller has no initial rate")
	}
	if c.TargetRate() != raw {
		t.Fatalf("initial TargetRate %d, want %d", c.TargetRate(), raw)
	}
	for range 2 {
		c.mu.Lock()
		rate, changed := c.updateTargetRate()
		c.mu.Unlock()
		if changed {
			c.notifyRate(rate)
		}
	}
	if c.TargetRate() != raw {
		t.Fatalf("TargetRate %d, want %d", c.TargetRate(), raw)
	}
	if len(calls) != 0 {
		t.Fatalf("callback calls %v for an unchanged rate", calls)
	}
}

func TestTargetRateBacklog(t *testing.T) {
	newCC, err := FromRegistry("gcc")
	if err != nil {
		t.Fatal(err)
	}
	c, err := New(newCC, cca.Config{})
	if err != nil {
		t.Fatal(err)
	}
	raw := c.TargetRate()
	for c.sender.backlog < int(raw/8) { // 1 s
		c.sender.enqueue(packet(1, 0, 0, 1000))
	}
	if got, changed := c.updateTargetRate(); !changed || got != c.TargetRate() || got >= raw/2 {
		t.Fatalf("target rate %d with backlog, controller rate %d", got, raw)
	}
	c.sender.dropStream(1)
	if got, changed := c.updateTargetRate(); !changed || got != raw {
		t.Fatalf("target rate %d without backlog, want %d", got, raw)
	}
}
