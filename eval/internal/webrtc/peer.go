package webrtc

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/mengelbart/cca"
	netsimmedia "github.com/mengelbart/cca/eval/internal/media"
	ccapion "github.com/mengelbart/cca/pion"
	"github.com/mengelbart/syncodec"
	"github.com/pion/bwe/gcc"
	"github.com/pion/ice/v4"
	"github.com/pion/interceptor"
	"github.com/pion/interceptor/pkg/cc"
	"github.com/pion/interceptor/pkg/ccfb"
	legacygcc "github.com/pion/interceptor/pkg/gcc"
	"github.com/pion/interceptor/pkg/pacing"
	"github.com/pion/interceptor/pkg/rtpfb"
	"github.com/pion/interceptor/pkg/twcc"
	"github.com/pion/transport/v5/vnet"
	pionwebrtc "github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
)

// pacingFactor is the ratio of pacing rate to target bitrate.
const pacingFactor = 1.5

// vnetMu serializes vnet.NewNet, which updates a global MAC counter unsynchronized.
var vnetMu sync.Mutex

// ReceiverStats summarizes the RTP traffic received by RunReceiver.
type ReceiverStats = netsimmedia.ReceiverStats

// SenderOption configures RunSender.
type SenderOption func(*senderConfig)

type senderConfig struct {
	feedback        Feedback
	cca             string
	tracer          cca.Tracer
	legacyGCC       bool
	rateSmoothing   ccapion.Option
	onTargetBitrate func(bps int)
	recorder        *netsimmedia.Recorder
	schedule        *rateSchedule
}

// RateStep sets the target bitrate to Bitrate bit/s at At after the schedule
// start.
type RateStep struct {
	At      time.Duration
	Bitrate int
}

type rateSchedule struct {
	start time.Time
	steps []RateStep
}

// WithFeedback sets the congestion control feedback format. The default is
// FeedbackTWCC.
func WithFeedback(f Feedback) SenderOption {
	return func(c *senderConfig) { c.feedback = f }
}

// ReceiverOption configures RunReceiver.
type ReceiverOption func(*receiverConfig)

type receiverConfig struct {
	feedback Feedback
	interval time.Duration
	recorder *netsimmedia.Recorder
}

// WithReceiverFeedback sets the congestion control feedback format. The
// default is FeedbackTWCC.
func WithReceiverFeedback(f Feedback) ReceiverOption {
	return func(c *receiverConfig) { c.feedback = f }
}

// WithReceiverFeedbackInterval sets the interval at which the receiver sends
// congestion control feedback. Zero keeps pion's default.
func WithReceiverFeedbackInterval(d time.Duration) ReceiverOption {
	return func(c *receiverConfig) { c.interval = d }
}

// WithCCA makes the sender use the congestion controller name from the cca
// registry instead of pion/bwe GCC. Controller events go to tracer, which may
// be nil.
func WithCCA(name string, tracer cca.Tracer) SenderOption {
	return func(c *senderConfig) { c.cca, c.tracer = name, tracer }
}

// WithLegacyGCC makes the sender use the GCC implementation of
// pion/interceptor with its own pacer instead of pion/bwe GCC.
func WithLegacyGCC() SenderOption {
	return func(c *senderConfig) { c.legacyGCC = true }
}

// WithRateSchedule makes the sender follow steps from start instead of
// running a congestion controller. The pacer runs as for pion/bwe GCC.
func WithRateSchedule(start time.Time, steps []RateStep) SenderOption {
	return func(c *senderConfig) { c.schedule = &rateSchedule{start: start, steps: steps} }
}

// WithRateSmoothing sets the cca/pion weight of a new target rate sample.
func WithRateSmoothing(alpha float64) SenderOption {
	return func(c *senderConfig) { c.rateSmoothing = ccapion.WithRateSmoothing(alpha) }
}

// WithTargetBitrateHandler sets f to be called with every new GCC target
// bitrate in bit/s. f is called from a separate goroutine.
func WithTargetBitrateHandler(f func(bps int)) SenderOption {
	return func(c *senderConfig) { c.onTargetBitrate = f }
}

// WithRecorder sets r to record target bitrates and sent frames.
func WithRecorder(r *netsimmedia.Recorder) SenderOption {
	return func(c *senderConfig) { c.recorder = r }
}

// WithReceiverRecorder sets r to record received packets.
func WithReceiverRecorder(r *netsimmedia.Recorder) ReceiverOption {
	return func(c *receiverConfig) { c.recorder = r }
}

// RunSender offers a VP8 video track over conn, sends the frames of gen for
// duration d once the connection is established and then closes the
// connection. GCC starts at the initial target bitrate of gen, is bounded by
// its rate range and sets its target bitrate.
func RunSender(ctx context.Context, conn net.PacketConn, sig Signaler, gen syncodec.Generator, d time.Duration, opts ...SenderOption) error {
	var cfg senderConfig
	for _, opt := range opts {
		opt(&cfg)
	}
	initialBitrate := gen.RequestedTargetBitrate()
	minBitrate, maxBitrate := gen.RateRange()
	var (
		controller *gcc.SendSideController
		pacer      *pacing.InterceptorFactory
		ccaCtrl    *ccapion.Controller
		driver     *syncodec.Driver
		pc         *pionwebrtc.PeerConnection
		onTarget   func(bps int)
		legacy     *legacyGCC
	)
	var configure func(*pionwebrtc.MediaEngine, *interceptor.Registry) error
	if s := cfg.schedule; s != nil {
		if len(s.steps) > 0 {
			initialBitrate = clampRate(s.steps[0].Bitrate, minBitrate, maxBitrate)
		}
		pacer = pacing.NewInterceptor(pacing.InitialRate(int(pacingFactor * float64(initialBitrate))))
		configure = func(m *pionwebrtc.MediaEngine, ir *interceptor.Registry) error {
			return configureCongestionControl(m, ir, pacer, cfg.feedback)
		}
	} else if cfg.cca != "" {
		newCC, err := ccapion.FromRegistry(cfg.cca)
		if err != nil {
			return err
		}
		ccaOpts := []ccapion.Option{
			ccapion.WithTargetRateCallback(func(rate uint64) {
				onTarget(clampRate(int(rate), minBitrate, maxBitrate))
			}),
		}
		if cfg.rateSmoothing != nil {
			ccaOpts = append(ccaOpts, cfg.rateSmoothing)
		}
		ccaCtrl, err = ccapion.New(newCC, cca.Config{Tracer: cfg.tracer}, ccaOpts...)
		if err != nil {
			return err
		}
		if r := ccaCtrl.TargetRate(); r > 0 {
			initialBitrate = clampRate(int(r), minBitrate, maxBitrate)
		}
		configure = func(m *pionwebrtc.MediaEngine, ir *interceptor.Registry) error {
			if err := m.RegisterHeaderExtension(
				pionwebrtc.RTPHeaderExtensionCapability{URI: ccapion.TransportCCURI}, pionwebrtc.RTPCodecTypeVideo,
			); err != nil {
				return err
			}
			ir.Add(ccaCtrl)
			return nil
		}
	} else if cfg.legacyGCC {
		legacy = &legacyGCC{onTarget: func(bps int) { onTarget(bps) }, last: initialBitrate}
		configure = func(m *pionwebrtc.MediaEngine, ir *interceptor.Registry) error {
			return legacy.configure(m, ir, cfg.feedback, initialBitrate, minBitrate, maxBitrate)
		}
	} else {
		var err error
		controller, err = gcc.NewSendSideController(initialBitrate, minBitrate, maxBitrate)
		if err != nil {
			return err
		}
		pacer = pacing.NewInterceptor(pacing.InitialRate(int(pacingFactor * float64(initialBitrate))))
		configure = func(m *pionwebrtc.MediaEngine, ir *interceptor.Registry) error {
			return configureCongestionControl(m, ir, pacer, cfg.feedback)
		}
	}
	pc, mux, err := newPeerConnection(conn, cfg.feedback, 0, cfg.cca != "", configure)
	if err != nil {
		return err
	}
	var feedback sync.WaitGroup
	defer func() {
		_ = pc.Close()
		if legacy != nil {
			legacy.stop()
		}
		feedback.Wait()
		_ = mux.Close()
	}()

	runCtx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	var w *trackWriter
	onTargetBitrate := func(bps int) {
		driver.SetTargetBitrate(bps)
		if pacer != nil {
			pacer.SetRate(pc.ID(), int(pacingFactor*float64(bps)))
		}
		cfg.recorder.TargetBitrate(time.Now(), bps)
		if cfg.onTargetBitrate != nil {
			cfg.onTargetBitrate(bps)
		}
	}

	connected, failed := watchState(pc)

	track, err := pionwebrtc.NewTrackLocalStaticSample(
		pionwebrtc.RTPCodecCapability{MimeType: pionwebrtc.MimeTypeVP8},
		"video",
		"netsim",
	)
	if err != nil {
		return err
	}
	sender, err := pc.AddTrack(track)
	if err != nil {
		return err
	}
	w = &trackWriter{track: track, cancel: cancel, recorder: cfg.recorder}
	driver = syncodec.NewDriver(gen, w)
	driver.SetTargetBitrate(initialBitrate)
	onTarget = onTargetBitrate
	feedback.Go(func() { readFeedback(sender, controller, onTargetBitrate) })
	if s := cfg.schedule; s != nil {
		feedback.Go(func() {
			for _, step := range s.steps[min(1, len(s.steps)):] {
				select {
				case <-time.After(time.Until(s.start.Add(step.At))):
					onTargetBitrate(clampRate(step.Bitrate, minBitrate, maxBitrate))
				case <-runCtx.Done():
					return
				}
			}
		})
	}

	offer, err := pc.CreateOffer(nil)
	if err != nil {
		return err
	}
	if err := setLocalDescription(ctx, pc, offer); err != nil {
		return err
	}
	if err := sig.Send(ctx, *pc.LocalDescription()); err != nil {
		return err
	}
	answer, err := sig.Receive(ctx)
	if err != nil {
		return err
	}
	if err := pc.SetRemoteDescription(answer); err != nil {
		return err
	}

	select {
	case <-connected:
	case <-failed:
		return errors.New("webrtc: connection failed")
	case <-ctx.Done():
		return ctx.Err()
	}

	go func() {
		select {
		case <-failed:
			cancel()
		case <-runCtx.Done():
		}
	}()
	cfg.recorder.TargetBitrate(time.Now(), initialBitrate)
	if err := driver.Run(runCtx); err != nil {
		return err
	}
	if w.err != nil {
		return w.err
	}
	select {
	case <-failed:
		return errors.New("webrtc: connection failed")
	default:
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return pc.Close()
}

// trackWriter writes syncodec frames as zero-filled samples whose first 8
// bytes carry f.Seq big-endian, if f.Size is at least 8, to a track. It
// records each frame with recorder and calls cancel on the first write error.
type trackWriter struct {
	track    *pionwebrtc.TrackLocalStaticSample
	cancel   context.CancelFunc
	recorder *netsimmedia.Recorder
	buf      []byte
	err      error
}

func (w *trackWriter) WriteFrame(f syncodec.Frame) {
	if w.err != nil {
		return
	}
	if cap(w.buf) < f.Size {
		w.buf = make([]byte, f.Size)
	}
	data := w.buf[:f.Size]
	if len(data) >= 8 {
		binary.BigEndian.PutUint64(data, f.Seq)
	} else {
		clear(data)
	}
	w.recorder.FrameSent(time.Now(), f.Seq, f.Size, f.KeyFrame)
	if err := w.track.WriteSample(media.Sample{Data: data, Duration: f.Duration}); err != nil {
		w.err = err
		w.cancel()
	}
}

// RunReceiver answers an offer over conn and reads RTP from incoming tracks
// until the connection closes, fails or ctx is done.
func RunReceiver(ctx context.Context, conn net.PacketConn, sig Signaler, opts ...ReceiverOption) (ReceiverStats, error) {
	var cfg receiverConfig
	for _, opt := range opts {
		opt(&cfg)
	}
	var stats ReceiverStats
	pc, mux, err := newPeerConnection(conn, cfg.feedback, cfg.interval, true, nil)
	if err != nil {
		return stats, err
	}
	defer func() { _ = mux.Close() }()
	defer func() { _ = pc.Close() }()

	_, done := watchState(pc)

	var (
		mu      sync.Mutex
		closed  bool
		readers sync.WaitGroup
	)
	pc.OnTrack(func(track *pionwebrtc.TrackRemote, _ *pionwebrtc.RTPReceiver) {
		mu.Lock()
		if closed {
			mu.Unlock()
			return
		}
		readers.Add(1)
		mu.Unlock()
		defer readers.Done()
		for {
			pkt, _, err := track.ReadRTP()
			if err != nil {
				return
			}
			mu.Lock()
			stats.Packets++
			stats.Bytes += pkt.MarshalSize()
			mu.Unlock()
			cfg.recorder.PacketReceived(time.Now(), pkt.Timestamp, pkt.Marker, pkt.Payload)
		}
	})

	offer, err := sig.Receive(ctx)
	if err != nil {
		return stats, err
	}
	if err := pc.SetRemoteDescription(offer); err != nil {
		return stats, err
	}
	answer, err := pc.CreateAnswer(nil)
	if err != nil {
		return stats, err
	}
	if err := setLocalDescription(ctx, pc, answer); err != nil {
		return stats, err
	}
	if err := sig.Send(ctx, *pc.LocalDescription()); err != nil {
		return stats, err
	}

	select {
	case <-done:
	case <-ctx.Done():
	}
	closeErr := pc.Close()
	mu.Lock()
	closed = true
	mu.Unlock()
	readers.Wait()

	mu.Lock()
	defer mu.Unlock()
	return stats, closeErr
}

// newPeerConnection creates a PeerConnection whose only ICE candidate is the
// host candidate of conn. It registers RTCP report and fb feedback
// interceptors but no NACK interceptors. With FeedbackCCFB, ccfbTWCCExt
// registers the TWCC header extension. If configure is not nil, it registers
// interceptors before these.
func newPeerConnection(
	conn net.PacketConn,
	fb Feedback,
	interval time.Duration,
	ccfbTWCCExt bool,
	configure func(*pionwebrtc.MediaEngine, *interceptor.Registry) error,
) (*pionwebrtc.PeerConnection, *ice.UDPMuxDefault, error) {
	m := &pionwebrtc.MediaEngine{}
	if err := m.RegisterDefaultCodecs(); err != nil {
		return nil, nil, err
	}
	ir := &interceptor.Registry{}
	if configure != nil {
		if err := configure(m, ir); err != nil {
			return nil, nil, err
		}
	}
	if err := pionwebrtc.ConfigureRTCPReports(ir); err != nil {
		return nil, nil, err
	}
	switch fb {
	case FeedbackTWCC:
		var opts []twcc.Option
		if interval > 0 {
			opts = append(opts, twcc.SendInterval(interval))
		}
		if err := pionwebrtc.ConfigureTWCCSenderWithOptions(m, ir, opts...); err != nil {
			return nil, nil, err
		}
	case FeedbackCCFB:
		var opts []ccfb.Option
		if interval > 0 {
			opts = append(opts, ccfb.SendInterval(interval))
		}
		if err := pionwebrtc.ConfigureCongestionControlFeedbackWithOptions(m, ir, opts...); err != nil {
			return nil, nil, err
		}
		if ccfbTWCCExt {
			if err := m.RegisterHeaderExtension(
				pionwebrtc.RTPHeaderExtensionCapability{URI: ccapion.TransportCCURI}, pionwebrtc.RTPCodecTypeVideo,
			); err != nil {
				return nil, nil, err
			}
		}
	default:
		return nil, nil, fmt.Errorf("webrtc: unknown feedback %d", fb)
	}

	// A virtual net without router avoids interface enumeration and real sockets.
	vnetMu.Lock()
	vn, err := vnet.NewNet(&vnet.NetConfig{})
	vnetMu.Unlock()
	if err != nil {
		return nil, nil, err
	}
	mux := ice.NewUDPMuxDefault(ice.UDPMuxParams{UDPConn: conn, Net: vn})

	var s pionwebrtc.SettingEngine
	s.SetNet(vn)
	s.SetICEUDPMux(mux)
	s.SetNetworkTypes([]pionwebrtc.NetworkType{pionwebrtc.NetworkTypeUDP4})
	s.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)

	api := pionwebrtc.NewAPI(
		pionwebrtc.WithMediaEngine(m),
		pionwebrtc.WithInterceptorRegistry(ir),
		pionwebrtc.WithSettingEngine(s),
	)
	pc, err := api.NewPeerConnection(pionwebrtc.Configuration{})
	if err != nil {
		_ = mux.Close()
		return nil, nil, err
	}
	return pc, mux, nil
}

// setLocalDescription sets desc and waits until ICE gathering is complete.
func setLocalDescription(ctx context.Context, pc *pionwebrtc.PeerConnection, desc pionwebrtc.SessionDescription) error {
	gathered := pionwebrtc.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(desc); err != nil {
		return err
	}
	select {
	case <-gathered:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// watchState returns channels that are closed when pc is connected and when
// pc has failed or closed.
func watchState(pc *pionwebrtc.PeerConnection) (connected, done <-chan struct{}) {
	c := make(chan struct{})
	d := make(chan struct{})
	var connOnce, doneOnce sync.Once
	pc.OnConnectionStateChange(func(s pionwebrtc.PeerConnectionState) {
		switch s {
		case pionwebrtc.PeerConnectionStateConnected:
			connOnce.Do(func() { close(c) })
		case pionwebrtc.PeerConnectionStateFailed, pionwebrtc.PeerConnectionStateClosed:
			doneOnce.Do(func() { close(d) })
		}
	})
	return c, d
}

// configureCongestionControl registers the sender side interceptors for GCC:
// feedback aggregation, pacing and, for FeedbackTWCC, TWCC sequence numbers,
// in wire-to-track order.
func configureCongestionControl(m *pionwebrtc.MediaEngine, ir *interceptor.Registry, pacer *pacing.InterceptorFactory, fb Feedback) error {
	rtpFB, err := rtpfb.NewInterceptor()
	if err != nil {
		return err
	}
	ir.Add(rtpFB)
	ir.Add(pacer)
	if fb != FeedbackTWCC {
		return nil
	}
	return pionwebrtc.ConfigureTWCCHeaderExtensionSender(m, ir)
}

// legacyGCC forwards the target bitrate of pion/interceptor's GCC to onTarget.
type legacyGCC struct {
	onTarget func(bps int)

	mu        sync.Mutex
	estimator cc.BandwidthEstimator
	last      int
	stopped   bool
}

// configure registers the GCC interceptor and, for FeedbackTWCC, TWCC sequence
// numbers, in wire-to-track order.
func (l *legacyGCC) configure(m *pionwebrtc.MediaEngine, ir *interceptor.Registry, fb Feedback, initial, lo, hi int) error {
	f, err := cc.NewInterceptor(func() (cc.BandwidthEstimator, error) {
		return legacygcc.NewSendSideBWE(
			legacygcc.SendSideBWEInitialBitrate(initial),
			legacygcc.SendSideBWEMinBitrate(lo),
			legacygcc.SendSideBWEMaxBitrate(hi),
		)
	})
	if err != nil {
		return err
	}
	f.OnNewPeerConnection(func(_ string, e cc.BandwidthEstimator) {
		l.mu.Lock()
		l.estimator = e
		l.mu.Unlock()
		e.OnTargetBitrateChange(func(int) { l.update() })
	})
	ir.Add(f)
	if fb != FeedbackTWCC {
		return nil
	}
	return pionwebrtc.ConfigureTWCCHeaderExtensionSender(m, ir)
}

// update forwards the current target bitrate if it changed. The estimator
// calls it from a new goroutine per change, in no particular order.
func (l *legacyGCC) update() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.stopped {
		return
	}
	if bps := l.estimator.GetTargetBitrate(); bps != l.last {
		l.last = bps
		l.onTarget(bps)
	}
}

// stop ends forwarding. onTarget is not called after it returns.
func (l *legacyGCC) stop() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.stopped = true
}

// readFeedback reads RTCP from sender, feeds feedback reports into
// controller and calls onTargetBitrate with each new target bitrate.
func readFeedback(sender *pionwebrtc.RTPSender, controller *gcc.SendSideController, onTargetBitrate func(bps int)) {
	buf := make([]byte, 1500)
	for {
		_, attr, err := sender.Read(buf)
		if err != nil {
			return
		}
		if controller == nil {
			continue
		}
		report, ok := attr.Get(rtpfb.CCFBAttributesKey).(rtpfb.Report)
		if !ok {
			continue
		}
		for _, pr := range report.PacketReports {
			if pr.Arrived {
				controller.OnAck(pr.SequenceNumber, pr.Size, pr.Departure, pr.Arrival)
			} else {
				controller.OnLoss()
			}
		}
		onTargetBitrate(controller.OnFeedback(report.Arrival, report.RTT))
	}
}

func clampRate(bps, lo, hi int) int { return min(max(bps, lo), hi) }
