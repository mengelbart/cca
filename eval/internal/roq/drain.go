package roq

import (
	"context"
	"time"
)

const (
	// drainPollInterval is how often drain checks the connection stats.
	drainPollInterval = 10 * time.Millisecond

	// maxDrain bounds how long RunSender waits for queued data before closing.
	maxDrain = 2 * time.Second

	// maxAckDelay is quic-go's default max_ack_delay.
	maxAckDelay = 25 * time.Millisecond
)

// drain waits until src has sent no bytes for two probe timeouts, so that
// queued datagrams and unacknowledged stream data leave before the connection
// closes. It returns after at most maxWait or when ctx is done.
func drain(ctx context.Context, src statsSource, maxWait time.Duration) {
	deadline := time.NewTimer(maxWait)
	defer deadline.Stop()
	ticker := time.NewTicker(drainPollInterval)
	defer ticker.Stop()

	last := src.ConnectionStats().BytesSent
	lastChange := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-deadline.C:
			return
		case now := <-ticker.C:
			stats := src.ConnectionStats()
			if stats.BytesSent != last {
				last = stats.BytesSent
				lastChange = now
				continue
			}
			pto := stats.SmoothedRTT + 4*stats.MeanDeviation + maxAckDelay
			if now.Sub(lastChange) >= 2*pto {
				return
			}
		}
	}
}
