package roq

import (
	"context"
	"sync"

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

// observe removes the datagrams that e reports as sent or dropped.
func (c *datagramCounter) observe(e qlogwriter.Event) {
	c.remove(dequeuedDatagrams(e))
}

// dequeuedDatagrams returns the number of queued datagrams that e reports as
// sent or dropped.
func dequeuedDatagrams(e qlogwriter.Event) int {
	n := 0
	switch e := e.(type) {
	case qlog.PacketSent:
		for _, f := range e.Frames {
			if _, ok := f.Frame.(*qlog.DatagramFrame); ok {
				n++
			}
		}
	case qlog.DatagramDropped:
		if e.Direction == qlog.DirectionSending {
			n = 1
		}
	}
	return n
}
