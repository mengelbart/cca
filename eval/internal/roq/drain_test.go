package roq

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/quic-go/quic-go"
	"github.com/stretchr/testify/assert"
)

type fakeSent struct {
	srtt  time.Duration
	bytes atomic.Uint64
}

func (f *fakeSent) ConnectionStats() quic.ConnectionStats {
	return quic.ConnectionStats{SmoothedRTT: f.srtt, BytesSent: f.bytes.Load()}
}

func TestDrainWaitsForIdle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		src := &fakeSent{srtt: 50 * time.Millisecond}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go func() {
			for range 30 {
				time.Sleep(10 * time.Millisecond)
				src.bytes.Add(1200)
			}
		}()
		start := time.Now()
		drain(ctx, src, time.Second)
		pto := 50*time.Millisecond + maxAckDelay
		assert.GreaterOrEqual(t, time.Since(start), 300*time.Millisecond+2*pto)
		assert.Less(t, time.Since(start), 300*time.Millisecond+2*pto+2*drainPollInterval)
	})
}

func TestDrainMaxWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		src := &fakeSent{srtt: 50 * time.Millisecond}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var wg sync.WaitGroup
		wg.Go(func() {
			for ctx.Err() == nil {
				time.Sleep(5 * time.Millisecond)
				src.bytes.Add(1200)
			}
		})
		start := time.Now()
		drain(ctx, src, 500*time.Millisecond)
		assert.Equal(t, 500*time.Millisecond, time.Since(start))
		cancel()
		wg.Wait()
	})
}
