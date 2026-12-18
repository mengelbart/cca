package gcc

import (
	"fmt"
	"testing"
	"time"

	"github.com/mengelbart/cca"
	"github.com/mengelbart/cca/internal/sim"
)

// drainTestTracer counts the results of drain tests.
type drainTestTracer map[string]int

func (d drainTestTracer) Event(e cca.Event) {
	if e, ok := e.(cca.GCCDrainTestFinished); ok {
		d[e.Result]++
	}
}

func newTracedGCCFlow(t *testing.T, feedbackInterval time.Duration) (*sim.Flow, drainTestTracer) {
	tracer := drainTestTracer{}
	f := sim.NewFlow(func(cfg cca.Config) cca.Controller {
		cfg.Tracer = tracer
		return New(cfg)
	}, true)
	f.ReceiveTimestamps = true
	f.FeedbackInterval = feedbackInterval
	traceGCC(t, f)
	return f, tracer
}

// TestSimLargeStepDown checks that a single flow drains its queue after the
// capacity drops and keeps using the link.
func TestSimLargeStepDown(t *testing.T) {
	const step = 20 * time.Second
	for _, tc := range []struct {
		after  uint64
		maxP95 float64
	}{
		{750_000, 60}, {600_000, 80}, {450_000, 100}, {320_000, 140},
	} {
		t.Run(fmt.Sprintf("%d kbit/s", tc.after/1000), func(t *testing.T) {
			link := &sim.Link{
				Rate: func(now time.Duration) uint64 {
					if now < step {
						return 1_250_000
					}
					return tc.after
				},
				Buffer: int(tc.after / 8 / 5), // 200 ms
				OWD:    20 * time.Millisecond,
			}
			f, tests := newTracedGCCFlow(t, 50*time.Millisecond)
			res := sim.Run(link, []*sim.Flow{f}, []time.Duration{step, step + 5*time.Second, step + 10*time.Second, step + 20*time.Second, step + 40*time.Second})
			t.Logf("phases 0-5 | 5-10 | 10-20 | 20-40 s after the drop: rate %.2f Mbit/s, p95 %.0f ms, drain tests %v", res.Rate[0], res.P95[0], tests)
			for i := 1; i < 4; i++ {
				greater(t, res.Rate[0][i]*1e6/float64(tc.after), 0.9)
				less(t, res.P95[0][i], tc.maxP95)
			}
		})
	}
}

// TestSimDrainTestReno checks that GCC doesn't take the queue of a Reno flow
// for its own and keeps its share of the link.
func TestSimDrainTestReno(t *testing.T) {
	const runs = 5
	for _, interval := range []time.Duration{0, 50 * time.Millisecond} {
		for _, bdps := range []int{1, 2, 10} {
			t.Run(fmt.Sprintf("feedback %v, %d BDP", interval, bdps), func(t *testing.T) {
				var gccRate, renoRate, p95 [3]float64
				results := drainTestTracer{}
				for i := range runs {
					start := 20*time.Second + time.Duration(i)*110*time.Millisecond
					stop := 40*time.Second + time.Duration(i)*170*time.Millisecond
					link := &sim.Link{
						Rate:   func(time.Duration) uint64 { return 1_250_000 },
						Buffer: bdps * 6250,
						OWD:    20 * time.Millisecond,
					}
					f, tests := newTracedGCCFlow(t, interval)
					reno := sim.NewFlow(sim.NewReno, false)
					reno.Active = func(t time.Duration) bool { return t >= start && t < stop }
					res := sim.Run(link, []*sim.Flow{f, reno}, []time.Duration{start, start + 10*time.Second, stop, stop + 10*time.Second})
					for j := range 3 {
						gccRate[j] += res.Rate[0][j] / runs
						renoRate[j] += res.Rate[1][j] / runs
						p95[j] += res.P95[0][j] / runs
					}
					for k, v := range tests {
						results[k] += v
					}
				}
				t.Logf("phases +0-10 | +10-stop | stop+0-10 s: gcc %.2f, reno %.2f Mbit/s, gcc p95 %.0f ms, drain tests %v", gccRate, renoRate, p95, results)
				eq(t, 0, results[DrainTestOwnQueue])
				if bdps > 2 { // shorter queues are not tested
					greater(t, float64(results[DrainTestForeignQueue]), 0)
				}
				greater(t, gccRate[0], 0.35)
				greater(t, gccRate[1], 0.45)
				greater(t, gccRate[2], 1.1)
			})
		}
	}
}

// TestDeliveryRateBatched checks the rate of samples batched by periodic
// feedback, also while a batch is being processed.
func TestDeliveryRateBatched(t *testing.T) {
	const batch = 7500 // 600 kbit/s at one batch every 100 ms
	var w rateWindow
	now := testStart
	for range 10 {
		now = now.Add(100 * time.Millisecond)
		w.Prune(now)
		w.Add(now, batch/5)
	}
	eq(t, batch*8/5*10, int(w.DeliveryRate(now)))
	w.Add(now, batch*4/5)
	eq(t, batch*8/5*10, int(w.DeliveryRate(now)))
}
