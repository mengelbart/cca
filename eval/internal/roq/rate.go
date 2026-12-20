package roq

import (
	"math"
	"time"

	"github.com/mengelbart/cca/internal/backlog"
	"github.com/quic-go/quic-go"
)

const (
	// payloadRatio is the RTP share of a QUIC packet carrying a 1200-byte RTP
	// packet (about 28 bytes of short header, DATAGRAM frame, flow ID and AEAD tag).
	payloadRatio = 0.97

	// rateEWMAAlpha is the weight of the newest sample in the rate EWMA.
	rateEWMAAlpha = 0.25

	// defaultHeadroom keeps the media rate near the delivered rate while the
	// sender stays cwnd-limited most of the time.
	defaultHeadroom = 0.9
)

// RateSmoothingWeight returns the EWMA weight with the RoQ poller's half-life
// for a positive sample interval.
func RateSmoothingWeight(interval time.Duration) float64 {
	return -math.Expm1(float64(interval) / float64(ratePollInterval) * math.Log1p(-rateEWMAAlpha))
}

// RateEstimator reports the target media bitrate in bit/s.
type RateEstimator interface {
	TargetBitrate() int
}

// statsSource is implemented by *quic.Conn.
type statsSource interface {
	ConnectionStats() quic.ConnectionStats
}

// quicRateEstimator derives the target bitrate from the QUIC congestion
// window and smoothed RTT. It is polled by the caller and not safe for
// concurrent use.
type quicRateEstimator struct {
	src      statsSource
	initial  int
	minRate  int
	maxRate  int
	headroom float64
	// fromPacingRate uses the congestion controller's pacing rate instead
	// of cwnd/srtt.
	fromPacingRate bool
	// backlog, if set, returns the bytes waiting at the sender. drain lowers
	// the target rate while they are many.
	backlog func() int
	drain   backlog.Drain

	smoothed float64
	hasRate  bool
}

func newQUICRateEstimator(src statsSource, initial, minRate, maxRate int, headroom float64) *quicRateEstimator {
	return &quicRateEstimator{
		src:      src,
		initial:  initial,
		minRate:  minRate,
		maxRate:  maxRate,
		headroom: headroom,
	}
}

// TargetBitrate returns cwnd*8/srtt scaled by payloadRatio and headroom,
// smoothed over successive calls and clamped to [min, max]. Before the first
// RTT sample it returns the initial rate.
func (e *quicRateEstimator) TargetBitrate() int {
	stats := e.src.ConnectionStats()
	if e.fromPacingRate {
		return e.pacingTarget(stats)
	}
	if stats.SmoothedRTT <= 0 {
		if !e.hasRate {
			return e.initial
		}
		return e.clamp(e.smoothed)
	}
	raw := float64(stats.CongestionWindow) * 8 / stats.SmoothedRTT.Seconds()
	return e.clamp(e.smooth(raw*payloadRatio*e.headroom) * e.backlogShare(raw))
}

func (e *quicRateEstimator) clamp(rate float64) int {
	return int(min(max(rate, float64(e.minRate)), float64(e.maxRate)))
}

// pacingTarget returns the pacing rate scaled by payloadRatio, smoothed over
// successive calls and clamped to [min, max], or the initial rate while the
// pacing rate is unknown.
func (e *quicRateEstimator) pacingTarget(stats quic.ConnectionStats) int {
	rate := pacingRate(stats)
	if rate == 0 {
		return e.initial
	}
	return e.clamp(e.smooth(float64(rate)*payloadRatio) * e.backlogShare(float64(rate)))
}

// backlogShare returns the share of the target rate left for the encoder
// while the backlog leaves at rate in bit/s.
func (e *quicRateEstimator) backlogShare(rate float64) float64 {
	if e.backlog == nil {
		return 1
	}
	return e.drain.Update(e.backlog(), uint64(rate))
}

// smooth adds target to the rate EWMA and returns the new average.
func (e *quicRateEstimator) smooth(target float64) float64 {
	if e.hasRate {
		e.smoothed += rateEWMAAlpha * (target - e.smoothed)
	} else {
		e.smoothed = target
		e.hasRate = true
	}
	return e.smoothed
}
