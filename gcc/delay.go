package gcc

import (
	"time"

	"github.com/mengelbart/cca"
)

type delaySample struct {
	t     cca.Time
	delay time.Duration
}

// minWindow tracks the minimum of the samples within a time window.
type minWindow struct {
	samples []delaySample // increasing in time and delay
}

func (w *minWindow) Add(now cca.Time, delay time.Duration) {
	n := len(w.samples)
	for n > 0 && w.samples[n-1].delay >= delay {
		n--
	}
	w.samples = append(w.samples[:n], delaySample{t: now, delay: delay})
}

// Prune drops samples older than window, except for the last one.
func (w *minWindow) Prune(now cca.Time, window time.Duration) {
	i := 0
	for i < len(w.samples)-1 && now.Sub(w.samples[i].t) > window {
		i++
	}
	if i > 0 {
		w.samples = append(w.samples[:0], w.samples[i:]...)
	}
}

// Min returns the minimum, and false without samples.
func (w *minWindow) Min() (time.Duration, bool) {
	if len(w.samples) == 0 {
		return 0, false
	}
	return w.samples[0].delay, true
}

// delayWindows estimates the queueing delay as the difference between the
// minimum delay of the last gccRecentDelayWindow and of the last
// gccBaseDelayWindow. A constant offset of the samples cancels out.
type delayWindows struct {
	recent, base minWindow
}

// Add adds a sample. With keepBase, the base delay doesn't expire: a higher one
// would pass for a drained queue.
func (w *delayWindows) Add(now cca.Time, delay time.Duration, keepBase bool) {
	w.recent.Add(now, delay)
	w.recent.Prune(now, gccRecentDelayWindow)
	w.base.Add(now, delay)
	if !keepBase {
		w.base.Prune(now, gccBaseDelayWindow)
	}
}

func (w *delayWindows) QueueDelay() (time.Duration, bool) {
	recent, ok := w.recent.Min()
	base, _ := w.base.Min()
	return recent - base, ok
}

// RaiseBase replaces the base delay by one that is higher by d.
func (w *delayWindows) RaiseBase(now cca.Time, d time.Duration) {
	if base, ok := w.base.Min(); ok {
		w.base.samples = append(w.base.samples[:0], delaySample{t: now, delay: base + d})
	}
}
