package gcc

import (
	"fmt"
	"testing"
	"time"

	"github.com/mengelbart/cca/internal/sim"
)

// TestSimAppLimited checks that an application that sends less than the target
// allows keeps its target rate on a path without a bottleneck.
func TestSimAppLimited(t *testing.T) {
	const (
		tick   = 100 * time.Microsecond
		start  = 10 * time.Second
		fps10  = 100 * time.Millisecond
		fps30  = 33300 * time.Microsecond
		noDrop = 0.9
	)
	apps := []struct {
		name     string
		interval time.Duration
		packets  func(frame int) int
	}{
		{"10 fps", fps10, func(int) int { return 3 }},
		{"30 fps", fps30, func(int) int { return 3 }},
		{"30 fps, varying size", fps30, func(frame int) int {
			if frame%60 == 0 {
				return 12
			}
			return 1 + frame%3
		}},
		{"30 fps, lower rate after 10 s", fps30, func(frame int) int {
			if time.Duration(frame)*fps30 < start {
				return 5
			}
			return 1
		}},
	}
	for _, interval := range []time.Duration{20 * time.Millisecond, 50 * time.Millisecond, 100 * time.Millisecond} {
		for _, owd := range []time.Duration{500 * time.Microsecond, 20 * time.Millisecond} {
			for _, app := range apps {
				t.Run(fmt.Sprintf("feedback %v, owd %v, %s", interval, owd, app.name), func(t *testing.T) {
					t.Parallel()
					f := sim.NewFlow(newGCC, true)
					f.ReceiveTimestamps = true
					f.FeedbackInterval = interval
					f.Packets = func(now time.Duration) int {
						if now%app.interval >= tick {
							return 0
						}
						return app.packets(int(now / app.interval))
					}
					var highest uint64
					lowest := 1.0
					f.Debug = func(now time.Duration) {
						if now >= start {
							highest = max(highest, f.CC.PacingRate())
							lowest = min(lowest, float64(f.CC.PacingRate())/float64(highest))
						}
					}
					link := &sim.Link{
						Rate:   func(time.Duration) uint64 { return 1_000_000_000 },
						Buffer: 10_000_000,
						OWD:    owd,
					}
					sim.Run(link, []*sim.Flow{f}, []time.Duration{start, 40 * time.Second})
					t.Logf("highest target %d kbit/s, lowest %.2f of the highest before", highest/1000, lowest)
					greater(t, lowest, noDrop)
				})
			}
		}
	}
}
