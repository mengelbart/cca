// Package pion runs cca congestion controllers in pion WebRTC applications.
//
// The application creates a Controller per peer connection and adds it to
// that peer connection's interceptor registry. The interceptor replaces
// pion's TWCC header extension interceptor and pacer: it queues outgoing RTP
// packets, assigns transport-wide sequence numbers in send order and sends
// packets as the controller's congestion window and pacer allow.
//
//	c, err := pion.New(newController, cca.Config{})
//	registry := &interceptor.Registry{}
//	registry.Add(c)
//	api := webrtc.NewAPI(webrtc.WithInterceptorRegistry(registry), ...)
//	pc, err := api.NewPeerConnection(...)
package pion

import (
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/mengelbart/cca"
	"github.com/mengelbart/cca/internal/backlog"
	"github.com/mengelbart/cca/pion/rtcpfb"
	"github.com/mengelbart/cca/registry"
	"github.com/mengelbart/cca/rtpcc"
	"github.com/mengelbart/cca/rtt"
	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
)

// TransportCCURI is the URI of the transport-wide sequence number header extension.
const TransportCCURI = rtcpfb.TransportCCURI

const (
	defaultMaxDatagramSize = 1200
	defaultMaxQueuePackets = 10_000
)

var (
	errClosed        = errors.New("cca interceptor closed")
	errQueueOverflow = errors.New("cca interceptor send queue full")
	errBound         = errors.New("cca controller already bound to a peer connection")
)

// NewControllerFunc creates a controller.
type NewControllerFunc = rtpcc.NewControllerFunc

// FromRegistry returns a NewControllerFunc for a controller in the registry.
func FromRegistry(name string) (NewControllerFunc, error) {
	if _, ok := registry.New(name, cca.Config{RTT: rtt.NewEstimator(), MaxDatagramSize: defaultMaxDatagramSize}); !ok {
		return nil, fmt.Errorf("unknown controller %q, have %v", name, registry.Names())
	}
	return func(cfg cca.Config) cca.Controller {
		c, _ := registry.New(name, cfg)
		return c
	}, nil
}

// Option configures a Controller.
type Option func(*Controller) error

// WithMaxQueuePackets sets the send queue size. Writes to a full queue fail.
func WithMaxQueuePackets(n int) Option {
	return func(c *Controller) error {
		if n <= 0 {
			return fmt.Errorf("invalid queue size %d", n)
		}
		c.maxQueue = n
		return nil
	}
}

// WithLogger sets the logger. The default is slog.Default().
func WithLogger(l *slog.Logger) Option {
	return func(c *Controller) error {
		c.log = l
		return nil
	}
}

// Controller runs a congestion controller for one peer connection. It
// implements interceptor.Factory and creates a single interceptor.
type Controller struct {
	epoch    time.Time
	maxQueue int
	log      *slog.Logger

	mu     sync.Mutex
	sender *sender
	bound  bool
	fbconv rtcpfb.Converter
	rate   rateSmoother
	drain  backlog.Drain
	onRate func(rate uint64)

	rateMu   sync.Mutex
	lastRate uint64

	wake      chan struct{}
	closeOnce sync.Once
	closed    chan struct{}
	done      chan struct{}
}

// New returns a Controller running the controller created by newController.
// cfg.RTT is replaced by an RTT estimator owned by the Controller. A zero
// cfg.MaxDatagramSize defaults to 1200.
func New(newController NewControllerFunc, cfg cca.Config, opts ...Option) (*Controller, error) {
	if newController == nil {
		return nil, errors.New("newController is nil")
	}
	c := &Controller{
		epoch:    time.Now(),
		maxQueue: defaultMaxQueuePackets,
		log:      slog.Default(),
		rate:     rateSmoother{alpha: defaultRateSmoothing},
		wake:     make(chan struct{}, 1),
		closed:   make(chan struct{}),
		done:     make(chan struct{}),
	}
	for _, opt := range opts {
		if err := opt(c); err != nil {
			return nil, err
		}
	}
	if cfg.MaxDatagramSize == 0 {
		cfg.MaxDatagramSize = defaultMaxDatagramSize
	}
	c.sender = newSender(rtpcc.NewSender(newController, cfg.MaxDatagramSize, cfg.Tracer), c.maxQueue)
	// The controller's initial rate is the encoder's start rate, without a callback.
	c.updateTargetRate()
	return c, nil
}

// NewInterceptor implements interceptor.Factory. It fails if called more
// than once, since a Controller belongs to a single peer connection.
func (c *Controller) NewInterceptor(_ string) (interceptor.Interceptor, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.bound {
		return nil, errBound
	}
	c.bound = true
	go c.loop()
	return &ccInterceptor{c: c}, nil
}

// now returns the current time on the monotonic clock.
func (c *Controller) now() cca.Time { return cca.Time(time.Since(c.epoch)) }

// notify wakes the send loop.
func (c *Controller) notify() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// onRTCP passes the congestion control feedback in pkts to the sender.
func (c *Controller) onRTCP(pkts []rtcp.Packet) {
	c.mu.Lock()
	now := c.now()
	fed := false
	for _, p := range pkts {
		fb, ok, err := c.fbconv.Packet(p)
		if err != nil {
			c.log.Warn("cca: converting RTCP feedback", "err", err)
			continue
		}
		if ok {
			c.sender.cc.OnFeedback(now, fb)
			fed = true
		}
	}
	if !fed {
		c.mu.Unlock()
		return
	}
	rate, changed := c.updateTargetRate()
	c.notify()
	c.mu.Unlock()
	if changed {
		c.notifyRate(rate)
	}
}

// onLossTimeout declares packets lost whose loss time passed and updates the
// target rate if it did. The caller must hold c.mu.
func (c *Controller) onLossTimeout(now cca.Time) (rate uint64, changed bool) {
	t, ok := c.sender.cc.LossTime()
	if !ok || t.After(now) {
		return 0, false
	}
	c.sender.cc.OnTimeout(now)
	return c.updateTargetRate()
}

func (c *Controller) close() {
	c.closeOnce.Do(func() { close(c.closed) })
	<-c.done
}

func (c *Controller) loop() {
	defer close(c.done)
	timer := time.NewTimer(0)
	timer.Stop()
	defer timer.Stop()
	for {
		c.mu.Lock()
		now := c.now()
		rate, rateChanged := c.onLossTimeout(now)
		p, wake, hasWake, err := c.sender.poll(now)
		if t, ok := c.sender.cc.LossTime(); ok && (!hasWake || t.Before(wake)) {
			wake, hasWake = t, true
		}
		c.mu.Unlock()
		if rateChanged {
			c.notifyRate(rate)
		}
		if err != nil {
			c.log.Warn("cca: dropping RTP packet", "err", err)
			continue
		}
		if p != nil {
			if _, err := p.writer.Write(p.header, p.payload, p.attributes); err != nil {
				c.log.Warn("cca: writing RTP packet", "err", err)
			}
			select {
			case <-c.closed:
				return
			default:
			}
			continue
		}
		if hasWake {
			timer.Reset(wake.Sub(now))
		} else {
			timer.Stop()
		}
		select {
		case <-c.closed:
			return
		case <-c.wake:
		case <-timer.C:
		}
	}
}
