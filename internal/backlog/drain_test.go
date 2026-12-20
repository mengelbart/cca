package backlog

import (
	"math"
	"testing"
)

func TestDrain(t *testing.T) {
	const rate = 800_000 // 100 bytes per ms
	var d Drain
	for i, step := range []struct {
		queued int
		rate   uint64
		want   float64
	}{
		{0, rate, 1},
		{50_000, rate, 1},   // at the threshold
		{60_000, rate, 0.4}, // drain starts
		{30_000, rate, 0.4}, // not raised while draining
		{65_000, rate, 0.35},
		{200_000, rate, minShare},
		{0, 0, minShare}, // unknown rate
		{5_000, rate, minShare},
		{4_900, rate, 1},  // drained
		{30_000, rate, 1}, // below the threshold
		{60_000, rate, 0.4},
	} {
		if got := d.Update(step.queued, step.rate); math.Abs(got-step.want) > 1e-9 {
			t.Fatalf("step %d: share %v, want %v", i, got, step.want)
		}
	}
}
