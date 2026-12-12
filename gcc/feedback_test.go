package gcc

import (
	"fmt"
	"testing"
	"time"

	"github.com/mengelbart/cca/internal/sim"
)

// TestSimBatchedFeedback checks that the rate follows the link when the
// feedback interval exceeds the path RTT.
func TestSimBatchedFeedback(t *testing.T) {
	for _, rate := range []uint64{600_000, 3_000_000, 20_000_000} {
		for _, owd := range []time.Duration{100 * time.Microsecond, 20 * time.Millisecond} {
			t.Run(fmt.Sprintf("%d kbit/s, owd %v", rate/1000, owd), func(t *testing.T) {
				f := sim.NewFlow(newGCC, true)
				f.ReceiveTimestamps = true
				f.FeedbackInterval = 100 * time.Millisecond
				link := &sim.Link{Rate: func(time.Duration) uint64 { return rate }, Buffer: int(rate / 8 / 10), OWD: owd}
				res := sim.Run(link, []*sim.Flow{f}, []time.Duration{30 * time.Second, time.Minute})
				util := res.Rate[0][0] * 1e6 / float64(rate)
				t.Logf("util %.2f, p95 %.0f ms", util, res.P95[0][0])
				greater(t, util, 0.85)
				less(t, res.P95[0][0], 100.0)
			})
		}
	}
}
