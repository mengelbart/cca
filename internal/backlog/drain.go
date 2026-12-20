// Package backlog lowers the target rate of an encoder while a large send
// queue drains.
package backlog

import "time"

const (
	// highDelay is the send queue delay that starts a drain. It exceeds the
	// delay of a single keyframe at low rates.
	highDelay = 500 * time.Millisecond
	// lowDelay is the send queue delay that ends a drain.
	lowDelay = 50 * time.Millisecond
	// drainTime is the time in which a drain aims to empty the send queue.
	drainTime = time.Second
	// minShare is the lowest share of the target rate during a drain.
	minShare = 0.3
)

// Drain lowers the target rate while the send queue drains. The share only
// decreases during a drain, since encoders can answer rate changes with
// keyframes that refill the queue. The zero value is ready to use. It is not
// safe for concurrent use.
type Drain struct {
	active bool
	share  float64 // valid if active
}

// Update returns the share of the target rate, in (0, 1], left for the encoder
// with queued bytes waiting at the sender and leaving at rate in bit/s. A zero
// rate means the rate is unknown and leaves the share unchanged.
func (d *Drain) Update(queued int, rate uint64) float64 {
	if rate > 0 {
		delay := float64(queued) * 8 / float64(rate) // s
		switch {
		case !d.active && delay > highDelay.Seconds():
			d.active, d.share = true, 1
		case d.active && delay < lowDelay.Seconds():
			d.active = false
		}
		if d.active {
			d.share = min(d.share, max(1-delay/drainTime.Seconds(), minShare))
		}
	}
	if !d.active {
		return 1
	}
	return d.share
}
