package gcc

import (
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/mengelbart/cca"
	"github.com/mengelbart/cca/internal/sim"
)

func newGCC(cfg cca.Config) cca.Controller { return New(cfg) }

// runModes runs f with RTT samples only and with receive timestamps, for 1 and 10 BDP buffers.
func runModes(t *testing.T, f func(t *testing.T, bdps int, receiveTS bool)) {
	for _, receiveTS := range []bool{false, true} {
		name := "rtt"
		if receiveTS {
			name = "receive-ts"
		}
		t.Run(name, func(t *testing.T) {
			for _, bdps := range []int{1, 10} {
				t.Run(fmt.Sprintf("%d BDP", bdps), func(t *testing.T) { f(t, bdps, receiveTS) })
			}
		})
	}
}

func newGCCFlow(t *testing.T, receiveTS bool) *sim.Flow {
	f := sim.NewFlow(newGCC, true)
	f.ReceiveTimestamps = receiveTS
	traceGCC(t, f)
	return f
}

func TestSimCrossTraffic(t *testing.T) { runModes(t, testSimCrossTraffic) }

// testSimCrossTraffic runs a Reno flow from about 5 to 15 s with different
// offsets and reports per phase averages.
func testSimCrossTraffic(t *testing.T, bdps int, receiveTS bool) {
	const runs = 8
	var gccRate, renoRate, p95 [5]float64
	for i := range runs {
		start := 5*time.Second + time.Duration(i)*110*time.Millisecond
		stop := 15*time.Second + time.Duration(i)*170*time.Millisecond
		link := &sim.Link{
			Rate:   func(time.Duration) uint64 { return 1_250_000 },
			Buffer: bdps * 6250,
			OWD:    20 * time.Millisecond,
		}
		gcc := newGCCFlow(t, receiveTS)
		reno := sim.NewFlow(sim.NewReno, false)
		reno.Active = func(t time.Duration) bool { return t >= start && t < stop }
		res := sim.Run(link, []*sim.Flow{gcc, reno}, []time.Duration{2 * time.Second, start, start + 5*time.Second, stop, stop + 2*time.Second, stop + 5*time.Second})
		for j := range 5 {
			gccRate[j] += res.Rate[0][j] / runs
			renoRate[j] += res.Rate[1][j] / runs
			p95[j] += res.P95[0][j] / runs
		}
	}
	t.Logf("%2d BDP, Reno from start to stop: phases 2-start | +0-5 | +5-stop | stop+0-2 | stop+2-5 s", bdps)
	t.Logf("  gcc  rate %.2f | %.2f | %.2f | %.2f | %.2f Mbit/s", gccRate[0], gccRate[1], gccRate[2], gccRate[3], gccRate[4])
	t.Logf("  reno rate %.2f | %.2f | %.2f | %.2f | %.2f Mbit/s", renoRate[0], renoRate[1], renoRate[2], renoRate[3], renoRate[4])
	t.Logf("  gcc  p95  %.0f | %.0f | %.0f | %.0f | %.0f ms", p95[0], p95[1], p95[2], p95[3], p95[4])
	less(t, p95[0], 100.0)
	greater(t, gccRate[1], 0.4)
	greater(t, gccRate[2], 0.35)
	greater(t, gccRate[3], 0.7)
	greater(t, gccRate[4], 1.1)
}

func TestSimStep(t *testing.T) { runModes(t, testSimStep) }

// testSimStep runs 1.25 -> 0.625 -> 1.25 Mbit/s steps with the step up at
// different offsets and reports per phase averages.
func testSimStep(t *testing.T, bdps int, receiveTS bool) {
	const runs = 10
	var util, p95 [5]float64
	for i := range runs {
		down := 5*time.Second + time.Duration(i)*170*time.Millisecond
		up := 10*time.Second + time.Duration(i)*130*time.Millisecond
		link := &sim.Link{
			Rate: func(t time.Duration) uint64 {
				if t >= down && t < up {
					return 625_000
				}
				return 1_250_000
			},
			Buffer: bdps * 6250,
			OWD:    20 * time.Millisecond,
		}
		gcc := newGCCFlow(t, receiveTS)
		res := sim.Run(link, []*sim.Flow{gcc}, []time.Duration{0, 2 * time.Second, down, up, up + 2*time.Second, up + 5*time.Second})
		if os.Getenv("GCC_TRACE") != "" {
			t.Logf("run %d: down-up util %.2f, up+0-2 util %.2f", i, res.Rate[0][2]/0.625, res.Rate[0][3]/1.25)
		}
		for j, c := range []float64{1.25, 1.25, 0.625, 1.25, 1.25} {
			util[j] += res.Rate[0][j] / c / runs
			p95[j] += res.P95[0][j] / runs
		}
	}
	t.Logf("%2d BDP step, phases 0-2 | 2-down | down-up | up+0-2 | up+2-5 s", bdps)
	t.Logf("  util %.2f | %.2f | %.2f | %.2f | %.2f", util[0], util[1], util[2], util[3], util[4])
	t.Logf("  p95  %.0f | %.0f | %.0f | %.0f | %.0f ms", p95[0], p95[1], p95[2], p95[3], p95[4])
	greater(t, util[1], 0.85)
	greater(t, util[2], 0.8)
	greater(t, util[3], 0.6)
	greater(t, util[4], 0.9)
	less(t, p95[0], 100.0)
	less(t, p95[1], 100.0)
}

func TestSimBaseRTTStep(t *testing.T) { runModes(t, testSimBaseRTTStep) }

// testSimBaseRTTStep raises the one way delay from 20 to 70 ms at about 5 s
// and reports per phase averages.
func testSimBaseRTTStep(t *testing.T, bdps int, receiveTS bool) {
	const runs = 8
	var util, p95 [4]float64
	for i := range runs {
		step := 5*time.Second + time.Duration(i)*170*time.Millisecond
		link := &sim.Link{
			Rate:   func(time.Duration) uint64 { return 1_250_000 },
			Buffer: bdps * 6250,
			OWDAt: func(t time.Duration) time.Duration {
				if t >= step {
					return 70 * time.Millisecond
				}
				return 20 * time.Millisecond
			},
		}
		gcc := newGCCFlow(t, receiveTS)
		res := sim.Run(link, []*sim.Flow{gcc}, []time.Duration{2 * time.Second, step, step + 5*time.Second, step + 10*time.Second, step + 15*time.Second})
		for j := range 4 {
			util[j] += res.Rate[0][j] / 1.25 / runs
			p95[j] += res.P95[0][j] / runs
		}
	}
	t.Logf("%2d BDP base RTT step, phases 2-step | +0-5 | +5-10 | +10-15 s", bdps)
	t.Logf("  util %.2f | %.2f | %.2f | %.2f", util[0], util[1], util[2], util[3])
	t.Logf("  p95  %.0f | %.0f | %.0f | %.0f ms", p95[0], p95[1], p95[2], p95[3])
	greater(t, util[0], 0.85)
	greater(t, util[3], 0.85)
}

// traceGCC logs the sender state every 100 ms if GCC_TRACE is set.
func traceGCC(t *testing.T, f *sim.Flow) {
	if os.Getenv("GCC_TRACE") == "" {
		return
	}
	next := time.Duration(0)
	f.Debug = func(now time.Duration) {
		if now < next {
			return
		}
		next = now + 100*time.Millisecond
		c := f.CC.(*Sender) // sim.Run replaces CC if FeedbackInterval is set
		d, _ := c.queueDelay()
		t.Logf("%5.2fs rate %4.0f cap %4.0f±%3.0f q %3dms %s ref %4.0f qref %4.0f drain %v", now.Seconds(), float64(c.delayRate)/1000, c.capacityAvg, c.capacityStdOrZero(), d.Milliseconds(), c.lastState, c.refCapacity, c.queueRefCapacity, c.queueDraining)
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
