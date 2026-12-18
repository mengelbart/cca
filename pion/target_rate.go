package pion

import (
	"fmt"
	"time"
)

// defaultRateSmoothing is the default weight of a new rate sample.
const defaultRateSmoothing = 0.2

const (
	// backlogHigh is the send queue delay that starts a drain. It exceeds the
	// delay of a single keyframe at low rates.
	backlogHigh = 500 * time.Millisecond
	// backlogLow is the send queue delay that ends a drain.
	backlogLow = 50 * time.Millisecond
	// backlogDrainTime is the time in which a drain aims to empty the send queue.
	backlogDrainTime = time.Second
	// minBacklogShare is the lowest share of the target rate during a drain.
	minBacklogShare = 0.3
)

// backlogDrain lowers the target rate while the send queue drains. The share
// only decreases during a drain, since encoders can answer rate changes with
// keyframes that refill the queue.
type backlogDrain struct {
	active bool
	share  float64 // valid if active
}

// update returns the share of the target rate left for the encoder with
// backlog bytes queued at the pacing rate in bit/s. A zero rate means the
// rate is unknown and leaves the share unchanged.
func (d *backlogDrain) update(backlog int, rate uint64) float64 {
	if rate > 0 {
		delay := float64(backlog) * 8 / float64(rate) // s
		switch {
		case !d.active && delay > backlogHigh.Seconds():
			d.active, d.share = true, 1
		case d.active && delay < backlogLow.Seconds():
			d.active = false
		}
		if d.active {
			d.share = min(d.share, max(1-delay/backlogDrainTime.Seconds(), minBacklogShare))
		}
	}
	if !d.active {
		return 1
	}
	return d.share
}

// rateSmoother is an exponentially weighted moving average of a rate.
type rateSmoother struct {
	alpha float64
	value float64
	init  bool
}

// update adds a sample and returns the smoothed rate. A zero sample means the
// rate is unknown and leaves the average unchanged.
func (s *rateSmoother) update(sample uint64) uint64 {
	if sample == 0 {
		return uint64(s.value)
	}
	if !s.init {
		s.value, s.init = float64(sample), true
	} else {
		s.value = s.alpha*float64(sample) + (1-s.alpha)*s.value
	}
	return uint64(s.value)
}

// WithRateSmoothing sets the EWMA weight alpha in (0, 1] of a new target rate
// sample. The default is 0.2.
func WithRateSmoothing(alpha float64) Option {
	return func(c *Controller) error {
		if !(alpha > 0 && alpha <= 1) {
			return fmt.Errorf("invalid rate smoothing factor %v", alpha)
		}
		c.rate.alpha = alpha
		return nil
	}
}

// WithTargetRateCallback sets a function called with the new target rate in
// bit/s whenever it changes after New. It runs on the goroutine that reads
// RTCP, without the Controller's locks held, and must not block.
func WithTargetRateCallback(f func(rate uint64)) Option {
	return func(c *Controller) error {
		c.onRate = f
		return nil
	}
}

// TargetRate returns the smoothed target rate for the encoder in bit/s, or 0
// if unknown. Before the first feedback, it is the controller's initial rate.
// It is lower than the controller's rate while a large send queue drains.
func (c *Controller) TargetRate() uint64 {
	c.rateMu.Lock()
	defer c.rateMu.Unlock()
	return c.lastRate
}

// updateTargetRate samples the controller's pacing rate, smooths it, lowers it
// during a backlog drain and reports whether the result changed. The caller
// must hold c.mu and passes a changed rate to notifyRate after releasing it.
func (c *Controller) updateTargetRate() (rate uint64, changed bool) {
	pacing := c.sender.cc.PacingRate()
	rate = uint64(c.drain.update(c.sender.backlog, pacing) * float64(c.rate.update(pacing)))
	c.rateMu.Lock()
	defer c.rateMu.Unlock()
	changed = rate != c.lastRate
	c.lastRate = rate
	return rate, changed
}

// notifyRate calls the target rate callback, if any.
func (c *Controller) notifyRate(rate uint64) {
	if c.onRate != nil {
		c.onRate(rate)
	}
}
