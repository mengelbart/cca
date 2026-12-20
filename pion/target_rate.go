package pion

import "fmt"

// defaultRateSmoothing is the default weight of a new rate sample.
const defaultRateSmoothing = 0.2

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
	rate = uint64(c.drain.Update(c.sender.backlog, pacing) * float64(c.rate.update(pacing)))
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
