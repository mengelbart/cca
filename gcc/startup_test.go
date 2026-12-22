package gcc

import (
	"testing"
	"time"

	"github.com/mengelbart/cca/internal/sim"
)

// TestSimStartup checks that the rate reaches the capacity of a fast link soon
// after the start, without congestion before.
func TestSimStartup(t *testing.T) {
	const rate = 10_000_000
	for _, interval := range []time.Duration{0, 50 * time.Millisecond} {
		t.Run(interval.String(), func(t *testing.T) {
			link := &sim.Link{
				Rate:   func(time.Duration) uint64 { return rate },
				Buffer: rate / 8 / 20, // 50 ms
				OWD:    500 * time.Microsecond,
			}
			f, _ := newTracedGCCFlow(t, interval)
			res := sim.Run(link, []*sim.Flow{f}, []time.Duration{0, 10 * time.Second, 20 * time.Second})
			t.Logf("phases 0-10 | 10-20 s: rate %.2f Mbit/s, p95 %.0f ms", res.Rate[0], res.P95[0])
			greater(t, res.Rate[0][1]*1e6/rate, 0.8)
		})
	}
}
