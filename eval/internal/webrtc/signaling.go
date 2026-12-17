package webrtc

import (
	"context"
	"sync"
	"time"

	pionwebrtc "github.com/pion/webrtc/v4"
)

// NewSignalingPair returns two connected in-memory signalers. Descriptions sent
// on one are received on the other after delay.
func NewSignalingPair(delay time.Duration) (Signaler, Signaler) {
	ab := newQueue(delay)
	ba := newQueue(delay)
	return &signaler{out: ab, in: ba}, &signaler{out: ba, in: ab}
}

type signaler struct {
	out *queue
	in  *queue
}

// Send enqueues desc for delivery to the remote peer without blocking.
func (s *signaler) Send(ctx context.Context, desc pionwebrtc.SessionDescription) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.out.push(desc)
	return nil
}

// Receive blocks until a description from the remote peer arrives or ctx is done.
func (s *signaler) Receive(ctx context.Context) (pionwebrtc.SessionDescription, error) {
	return s.in.pop(ctx)
}

// queue delivers descriptions in order after a fixed delay.
type queue struct {
	delay time.Duration

	mu       sync.Mutex
	inflight []pionwebrtc.SessionDescription
	ready    []pionwebrtc.SessionDescription
	arrived  chan struct{}
}

func newQueue(delay time.Duration) *queue {
	return &queue{delay: delay, arrived: make(chan struct{})}
}

func (q *queue) push(desc pionwebrtc.SessionDescription) {
	if q.delay <= 0 {
		q.mu.Lock()
		q.deliver(desc)
		q.mu.Unlock()
		return
	}
	q.mu.Lock()
	q.inflight = append(q.inflight, desc)
	q.mu.Unlock()
	// Each timer delivers the oldest in-flight description to preserve order.
	time.AfterFunc(q.delay, func() {
		q.mu.Lock()
		defer q.mu.Unlock()
		head := q.inflight[0]
		q.inflight = q.inflight[1:]
		q.deliver(head)
	})
}

// deliver makes desc available to receivers. q.mu must be held.
func (q *queue) deliver(desc pionwebrtc.SessionDescription) {
	q.ready = append(q.ready, desc)
	close(q.arrived)
	q.arrived = make(chan struct{})
}

func (q *queue) pop(ctx context.Context) (pionwebrtc.SessionDescription, error) {
	for {
		q.mu.Lock()
		if len(q.ready) > 0 {
			desc := q.ready[0]
			q.ready = q.ready[1:]
			q.mu.Unlock()
			return desc, nil
		}
		arrived := q.arrived
		q.mu.Unlock()
		select {
		case <-arrived:
		case <-ctx.Done():
			return pionwebrtc.SessionDescription{}, ctx.Err()
		}
	}
}
