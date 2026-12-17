package roq

import (
	"context"
	"sync"
	"time"
)

// datagramQueueLimit is the most datagrams a datagramWriter keeps queued in
// quic-go.
const datagramQueueLimit = 4

type queuedPacket struct {
	pkt   []byte
	start time.Time
}

// datagramWriter sends RTP packets as QUIC datagrams from its own queue. It
// hands a packet to quic-go only while fewer than datagramQueueLimit datagrams
// wait there, and drops packets whose frame started more than deadline ago.
type datagramWriter struct {
	ctx      context.Context
	write    func(pkt []byte) error
	deadline time.Duration
	quicQ    *datagramCounter

	frameStart time.Time // set and read by the frame writer only

	mu      sync.Mutex
	packets []queuedPacket
	closed  bool
	err     error
	wake    chan struct{}
	done    chan struct{}
}

// newDatagramFrameWriter returns a frameWriter that queues the packets of
// each frame in a datagramWriter. write sends one datagram, quicQ counts the
// datagrams queued in quic-go. Sending stops when ctx is done.
func newDatagramFrameWriter(ctx context.Context, write func(pkt []byte) error, mtu int,
	deadline time.Duration, quicQ *datagramCounter) (*frameWriter, *datagramWriter) {
	d := &datagramWriter{
		ctx:      ctx,
		write:    write,
		deadline: deadline,
		quicQ:    quicQ,
		wake:     make(chan struct{}, 1),
		done:     make(chan struct{}),
	}
	go d.run()
	w := newFrameWriter(d.enqueue, mtu)
	w.beginFrame = func() error {
		d.frameStart = time.Now()
		return nil
	}
	return w, d
}

func (d *datagramWriter) enqueue(pkt []byte) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.err != nil {
		return d.err
	}
	d.packets = append(d.packets, queuedPacket{pkt: pkt, start: d.frameStart})
	notify(d.wake)
	return nil
}

// close makes the writer send or drop the queued packets and stop.
func (d *datagramWriter) close() {
	d.mu.Lock()
	d.closed = true
	d.mu.Unlock()
	notify(d.wake)
}

// wait waits until the writer stopped and returns its first write error.
func (d *datagramWriter) wait() error {
	<-d.done
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.err
}

func (d *datagramWriter) run() {
	defer close(d.done)
	for {
		if !d.quicQ.waitBelow(d.ctx, datagramQueueLimit) {
			return
		}
		p, ok := d.next()
		if !ok {
			return
		}
		if time.Since(p.start) > d.deadline {
			continue
		}
		d.quicQ.add()
		if err := d.write(p.pkt); err != nil {
			d.mu.Lock()
			d.err = err
			d.mu.Unlock()
			return
		}
	}
}

// next returns the oldest queued packet. It blocks until there is one and
// returns false once the writer is closed and empty or ctx is done.
func (d *datagramWriter) next() (queuedPacket, bool) {
	for {
		d.mu.Lock()
		if len(d.packets) > 0 {
			p := d.packets[0]
			d.packets[0] = queuedPacket{}
			d.packets = d.packets[1:]
			d.mu.Unlock()
			return p, true
		}
		closed := d.closed
		d.mu.Unlock()
		if closed {
			return queuedPacket{}, false
		}
		select {
		case <-d.wake:
		case <-d.ctx.Done():
			return queuedPacket{}, false
		}
	}
}

func notify(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}
