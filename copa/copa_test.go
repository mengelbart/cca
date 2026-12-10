package copa

import (
	"testing"
	"time"

	"github.com/mengelbart/cca"
)

func TestWindowedMin(t *testing.T) {
	var w windowedMin
	now := cca.Time(-time.Hour)
	w.Add(now, 50*time.Millisecond)
	w.Add(now.Add(10*time.Millisecond), 40*time.Millisecond)
	w.Add(now.Add(20*time.Millisecond), 60*time.Millisecond)
	for _, c := range []struct {
		at, window, want time.Duration
	}{
		{20 * time.Millisecond, time.Second, 40 * time.Millisecond},
		{40 * time.Millisecond, 25 * time.Millisecond, 60 * time.Millisecond},
		// the latest sample is kept
		{time.Second, 25 * time.Millisecond, 60 * time.Millisecond},
	} {
		if got := w.Get(now.Add(c.at), c.window); got != c.want {
			t.Fatalf("Get(+%v, %v): want %v, got %v", c.at, c.window, c.want, got)
		}
	}
}
