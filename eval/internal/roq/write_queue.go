package roq

import "sync"

// writeQueue runs writes in order on its own goroutine, so that callers of
// push never block.
type writeQueue struct {
	mu     sync.Mutex
	writes []func()
	closed bool
	wake   chan struct{}
	done   chan struct{}
}

func newWriteQueue() *writeQueue {
	q := &writeQueue{wake: make(chan struct{}, 1), done: make(chan struct{})}
	go q.run()
	return q
}

// push queues write. It must not be called after close.
func (q *writeQueue) push(write func()) {
	q.mu.Lock()
	q.writes = append(q.writes, write)
	q.mu.Unlock()
	notify(q.wake)
}

// close waits until all queued writes have run and stops the queue.
func (q *writeQueue) close() {
	q.mu.Lock()
	q.closed = true
	q.mu.Unlock()
	notify(q.wake)
	<-q.done
}

func (q *writeQueue) run() {
	defer close(q.done)
	for {
		q.mu.Lock()
		writes, closed := q.writes, q.closed
		q.writes = nil
		q.mu.Unlock()
		for _, write := range writes {
			write()
		}
		if len(writes) > 0 {
			continue
		}
		if closed {
			return
		}
		<-q.wake
	}
}
