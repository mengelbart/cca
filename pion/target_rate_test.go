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
	if c.TargetRate() != 0 {
		t.Fatalf("initial rate %d", c.TargetRate())
	}
	raw := c.sender.cc.PacingRate()
	if raw == 0 {
		t.Fatal("controller has no initial rate")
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
	if len(calls) != 1 || calls[0] != raw {
		t.Fatalf("callback calls %v, want one call with %d", calls, raw)
	}
}
