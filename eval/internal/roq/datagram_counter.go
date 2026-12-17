package roq

import (
	"context"
	"sync"

	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/qlog"
	"github.com/quic-go/quic-go/qlogwriter"
)

// datagramCounter counts the datagrams queued in quic-go: those handed to
// SendDatagram that quic-go has neither sent nor dropped. It learns about
// sent and dropped datagrams from the connection's qlog events.
type datagramCounter struct {
	mu       sync.Mutex
	queued   int
	dequeued chan struct{}
}

func newDatagramCounter() *datagramCounter {
	return &datagramCounter{dequeued: make(chan struct{}, 1)}
}

// add counts a datagram handed to quic-go.
func (c *datagramCounter) add() {
	c.mu.Lock()
	c.queued++
	c.mu.Unlock()
}

func (c *datagramCounter) remove(n int) {
	if n == 0 {
		return
	}
	c.mu.Lock()
	c.queued = max(c.queued-n, 0)
	c.mu.Unlock()
	notify(c.dequeued)
}

// waitBelow blocks until fewer than limit datagrams are queued. It returns
// false if ctx is done first.
func (c *datagramCounter) waitBelow(ctx context.Context, limit int) bool {
	for {
		c.mu.Lock()
		n := c.queued
		c.mu.Unlock()
		if n < limit {
			return true
		}
		select {
		case <-c.dequeued:
		case <-ctx.Done():
			return false
		}
	}
}

// tracer wraps inner, which may be nil, so that c sees the connection's
// qlog events.
func (c *datagramCounter) tracer(
	inner func(context.Context, bool, quic.ConnectionID) qlogwriter.Trace,
) func(context.Context, bool, quic.ConnectionID) qlogwriter.Trace {
	return func(ctx context.Context, isClient bool, connID quic.ConnectionID) qlogwriter.Trace {
		var t qlogwriter.Trace
		if inner != nil {
			t = inner(ctx, isClient, connID)
		}
		return countingTrace{inner: t, c: c}
	}
}

type countingTrace struct {
	inner qlogwriter.Trace
	c     *datagramCounter
}

func (t countingTrace) AddProducer() qlogwriter.Recorder {
	r := countingRecorder{c: t.c}
	if t.inner != nil {
		r.inner = t.inner.AddProducer()
	}
	return r
}

type countingRecorder struct {
	inner qlogwriter.Recorder
	c     *datagramCounter
}

func (r countingRecorder) RecordEvent(e qlogwriter.Event) {
	switch e := e.(type) {
	case qlog.PacketSent:
		n := 0
		for _, f := range e.Frames {
			if _, ok := f.Frame.(*qlog.DatagramFrame); ok {
				n++
			}
		}
		r.c.remove(n)
	case qlog.DatagramDropped:
		if e.Direction == qlog.DirectionSending {
			r.c.remove(1)
		}
	}
	if r.inner != nil {
		r.inner.RecordEvent(e)
	}
}

func (r countingRecorder) Close() error {
	if r.inner != nil {
		return r.inner.Close()
	}
	return nil
}
