package copa

import (
	"testing"
	"time"

	"github.com/mengelbart/cca"
	"github.com/mengelbart/cca/internal/sim"
)

func newCopa(cfg cca.Config) cca.Controller { return New(cfg) }

func TestSimCrossTraffic(t *testing.T) {
	for _, bdps := range []int{1, 10} {
		link := &sim.Link{
			Rate:   func(time.Duration) uint64 { return 1_250_000 },
			Buffer: bdps * 6250,
			OWD:    20 * time.Millisecond,
		}
		copa := sim.NewFlow(newCopa, true)
		reno := sim.NewFlow(sim.NewReno, false)
		reno.Active = func(t time.Duration) bool { return t >= 5*time.Second && t < 15*time.Second }
		res := sim.Run(link, []*sim.Flow{copa, reno}, []time.Duration{2 * time.Second, 5 * time.Second, 10 * time.Second, 15 * time.Second, 17 * time.Second, 20 * time.Second})
		t.Logf("%2d BDP  phases 2-5 | 5-10 | 10-15 | 15-17 | 17-20 s", bdps)
		t.Logf("  copa rate %.2f | %.2f | %.2f | %.2f | %.2f Mbit/s", res.Rate[0][0], res.Rate[0][1], res.Rate[0][2], res.Rate[0][3], res.Rate[0][4])
		t.Logf("  reno rate %.2f | %.2f | %.2f | %.2f | %.2f Mbit/s", res.Rate[1][0], res.Rate[1][1], res.Rate[1][2], res.Rate[1][3], res.Rate[1][4])
		t.Logf("  copa p95  %.0f | %.0f | %.0f | %.0f | %.0f ms", res.P95[0][0], res.P95[0][1], res.P95[0][2], res.P95[0][3], res.P95[0][4])
		less(t, res.P95[0][0], 80.0)
		greater(t, res.Rate[0][2], 0.3)
		greater(t, res.Rate[0][4], 1.0)
	}
}

func TestSimStep(t *testing.T) {
	for _, bdps := range []int{1, 10} {
		link := &sim.Link{
			Rate: func(t time.Duration) uint64 {
				if t >= 5*time.Second && t < 10*time.Second {
					return 625_000
				}
				return 1_250_000
			},
			Buffer: bdps * 6250,
			OWD:    20 * time.Millisecond,
		}
		copa := sim.NewFlow(newCopa, true)
		res := sim.Run(link, []*sim.Flow{copa}, []time.Duration{2 * time.Second, 5 * time.Second, 10 * time.Second, 15 * time.Second})
		t.Logf("%2d BDP step: util %.2f | %.2f | %.2f, p95 %.0f | %.0f | %.0f ms", bdps,
			res.Rate[0][0]/1.25, res.Rate[0][1]/0.625, res.Rate[0][2]/1.25, res.P95[0][0], res.P95[0][1], res.P95[0][2])
		greater(t, res.Rate[0][0]/1.25, 0.9)
		greater(t, res.Rate[0][1]/0.625, 0.9)
		greater(t, res.Rate[0][2]/1.25, 0.9)
		less(t, res.P95[0][0], 80.0)
		less(t, res.P95[0][1], 200.0)
	}
}

func less(t *testing.T, got, limit float64) {
	t.Helper()
	if !(got < limit) {
		t.Errorf("%.3f is not less than %.3f", got, limit)
	}
}

func greater(t *testing.T, got, limit float64) {
	t.Helper()
	if !(got > limit) {
		t.Errorf("%.3f is not greater than %.3f", got, limit)
	}
}
