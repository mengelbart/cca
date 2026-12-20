package roq

import (
	"context"
	"crypto/tls"
	"net"
	"sync"
	"time"

	"github.com/mengelbart/cca/eval/internal/media"
	netsimquic "github.com/mengelbart/cca/eval/internal/quic"
	libroq "github.com/mengelbart/roq"
	"github.com/mengelbart/syncodec"
	"github.com/quic-go/quic-go"
)

// ratePollInterval is how often the sender updates the target bitrate.
const ratePollInterval = 50 * time.Millisecond

// RunSender dials remote over conn, sends the frames of gen as RTP over QUIC
// for duration d, waits for queued data to leave and then closes the
// connection. The target bitrate
// starts at the initial target bitrate of gen, follows the QUIC congestion
// window and is bounded by the rate range of gen. WithMode selects datagrams
// or one stream per frame. Without a frame deadline, the target bitrate is
// lowered while much data waits at the sender.
func RunSender(ctx context.Context, conn net.PacketConn, remote net.Addr,
	gen syncodec.Generator, d time.Duration, opts ...SenderOption) error {
	cfg := newSenderConfig(opts)

	tr := &quic.Transport{Conn: conn}
	defer func() { _ = tr.Close() }()
	quicConf := newQUICConfig(cfg.quicConfig)
	var quicQ *datagramCounter
	if cfg.mode == ModeDatagram && cfg.frameDeadline > 0 {
		quicQ = newDatagramCounter()
		quicConf.Tracer = observeEvents(quicQ.observe, quicConf.Tracer)
	}
	var backlog sendBacklog
	if cfg.frameDeadline == 0 {
		backlog = newSendBacklog(cfg.mode)
		quicConf.Tracer = observeEvents(backlog.observe, quicConf.Tracer)
	}
	c, err := tr.Dial(
		ctx,
		remote,
		&tls.Config{InsecureSkipVerify: true, NextProtos: []string{alpn}},
		quicConf,
	)
	if err != nil {
		return err
	}
	sess, err := libroq.NewSession(libroq.NewQUICGoConnection(c), false)
	if err != nil {
		_ = c.CloseWithError(0, "")
		return err
	}
	defer func() { _ = sess.Close() }()
	// Closing the session unblocks a WriteFrame waiting on a full datagram queue.
	stop := context.AfterFunc(ctx, func() { _ = sess.Close() })
	defer stop()
	flow, err := sess.NewSendFlow(flowID)
	if err != nil {
		return err
	}

	runCtx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	writeDatagram := func(pkt []byte) error {
		err := flow.WriteRTPBytes(pkt)
		if err != nil {
			cancel()
		}
		return err
	}
	// sendCtx outlives runCtx, so that queued data still leaves at the end.
	sendCtx, cancelSend := context.WithCancel(ctx)
	defer cancelSend()
	stopSend := context.AfterFunc(c.Context(), cancelSend)
	defer stopSend()
	queued := cfg.mode == ModeStreamPerFrame && cfg.frameDeadline == 0
	var w *frameWriter
	var dw *datagramWriter
	switch {
	case cfg.mode == ModeStreamPerFrame:
		streamCtx := runCtx
		if queued {
			streamCtx = sendCtx
		}
		w = newStreamFrameWriter(streamCtx, flow, rtpMTU, cfg.frameDeadline, cancel)
	case quicQ != nil:
		w, dw = newDatagramFrameWriter(sendCtx, writeDatagram, rtpMTU, cfg.frameDeadline, quicQ)
	default:
		w = newFrameWriter(writeDatagram, rtpMTU)
	}
	if backlog != nil {
		w.queued = backlog.addFrame
	}
	if queued {
		w.queue = newWriteQueue()
	}
	driver := syncodec.NewDriver(gen, recordFrames(w, cfg.recorder))

	minRate, maxRate := gen.RateRange()
	estimator := newQUICRateEstimator(c, gen.RequestedTargetBitrate(), minRate, maxRate, cfg.headroom)
	estimator.fromPacingRate = usesPacingRate(quicConf)
	if backlog != nil {
		estimator.backlog = backlog.size
	}
	var poller sync.WaitGroup
	poller.Go(func() {
		ticker := time.NewTicker(ratePollInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				bps := estimator.TargetBitrate()
				driver.SetTargetBitrate(bps)
				cfg.recorder.TargetBitrate(time.Now(), bps)
				if cfg.onTargetBitrate != nil {
					cfg.onTargetBitrate(bps)
				}
			case <-runCtx.Done():
				return
			}
		}
	})

	cfg.recorder.TargetBitrate(time.Now(), gen.RequestedTargetBitrate())
	err = driver.Run(runCtx)
	cancel()
	poller.Wait()
	if w.queue != nil {
		w.queue.close()
	}
	if dw != nil {
		dw.close()
		if werr := dw.wait(); werr != nil && err == nil {
			err = werr
		}
	}
	if err != nil {
		return err
	}
	if err := w.Err(); err != nil {
		return err
	}
	drain(ctx, c, maxDrain)
	if err := ctx.Err(); err != nil {
		return err
	}
	return sess.Close()
}

// RunReceiver accepts one RTP over QUIC connection on conn and reads RTP
// packets from the media flow until the connection closes or ctx is done.
func RunReceiver(ctx context.Context, conn net.PacketConn,
	opts ...ReceiverOption) (media.ReceiverStats, error) {
	cfg := newReceiverConfig(opts)
	var stats media.ReceiverStats

	tlsConf, err := netsimquic.GenerateTLSConfig(alpn)
	if err != nil {
		return stats, err
	}
	tr := &quic.Transport{Conn: conn}
	defer func() { _ = tr.Close() }()
	listener, err := tr.Listen(tlsConf, newQUICConfig(cfg.quicConfig))
	if err != nil {
		return stats, err
	}
	defer func() { _ = listener.Close() }()
	c, err := listener.Accept(ctx)
	if err != nil {
		return stats, err
	}
	sess, err := libroq.NewSession(libroq.NewQUICGoConnection(c), true)
	if err != nil {
		_ = c.CloseWithError(0, "")
		return stats, err
	}
	defer func() { _ = sess.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = sess.Close() })
	defer stop()
	flow, err := sess.NewReceiveFlow(flowID)
	if err != nil {
		return stats, err
	}

	buf := make([]byte, rtpMTU)
	for {
		n, err := flow.Read(buf)
		if err != nil {
			break
		}
		stats.Packets++
		stats.Bytes += n
		recordPacket(cfg.recorder, buf[:n])
	}
	return stats, ctx.Err()
}
