// Package gcc implements a sender-side variant of Google Congestion Control.
// The delay gradient uses receive timestamps when the transport provides them
// and RTT samples otherwise. It keeps its own rate token bucket on top of the
// pacer.
package gcc

import (
	"math"
	"time"

	"github.com/mengelbart/cca"
	"github.com/mengelbart/cca/pacer"
)

const (
	gccInitialRate          pacer.Bandwidth = 1_000_000 * pacer.BitsPerSecond
	gccMinRate              pacer.Bandwidth = 50_000 * pacer.BitsPerSecond
	gccMaxRate              pacer.Bandwidth = 1_000_000_000 * pacer.BitsPerSecond
	gccBeta                                 = 0.85
	gccMultiplicativeInc                    = 1.08 // per second
	gccMaxIncreaseFactor                    = 1.5  // of the acked rate
	gccPacingFactor                         = 2.5
	gccAckedRateWindow                      = 500 * time.Millisecond
	gccMinAckedRateSpan                     = 150 * time.Millisecond
	gccMinPause                             = 150 * time.Millisecond // send gap with nothing in flight that counts as a pause
	gccCapacityAlpha                        = 0.05
	gccLossWindowPackets                    = 20
	gccLossHigh                             = 0.10
	gccMinCwndPackets                       = 4
	gccInitialCwndPackets                   = 32 // before the first RTT sample
	gccCwndRTTs                             = 2
	gccMaxReportGap                         = 250 * time.Millisecond
	gccPacerBurstPackets                    = 2
	gccRateBucket                           = 40 * time.Millisecond // burst allowance above the target rate
	gccRateBucketFactor                     = 1.15                  // bucket fill rate relative to the target
	gccStandingQueueMin                     = 25 * time.Millisecond
	gccRampSkipOnReset                      = 1500 * time.Millisecond
	gccRampSkipOnProbe                      = 2 * time.Second
	gccBacklogMinDuration                   = 50 * time.Millisecond
	gccBacklogGrace                         = 10 * time.Millisecond  // a backlog ends this long after the bucket's deficit clears
	gccBandApproach                         = 500 * time.Millisecond // time constant for refilling up to a known capacity
	gccBandProbe                            = 500 * time.Millisecond // probe for more capacity after this long near the estimate without congestion
	gccEmptyQueue                           = 10 * time.Millisecond  // network queue considered empty below this
	gccBacklogDrainFactor                   = 0.95                   // of the capacity estimate
	gccRecentRTTWindow                      = 100 * time.Millisecond
	gccMinRTTWindow                         = 10 * time.Second     // window of the base RTT estimate
	gccMaxMultiplicativeInc                 = 0.5                  // per second
	gccStandingQueueShare                   = 0.5                  // of the capacity before a standing queue: floor for delay-based cuts
	gccFastProbeMargin                      = 1.05                 // acked rate above the capacity before a probe that confirms more capacity
	gccFastProbeInc                         = 2.0                  // per second, once a probe confirmed more capacity
	gccForeignQueueMin                      = time.Second          // standing queue duration before a refill to the capacity from before
	gccQueueDrainMin                        = 5 * time.Millisecond // queueing delay decrease per RTT that counts as draining
	gccDrainTestFactor                      = 0.8                  // send rate during a drain test, of the acked rate
	gccDrainTestMin                         = 300 * time.Millisecond
	gccDrainTestMinDelay                    = 50 * time.Millisecond // shorter queues are not tested
	gccDrainTestMinPackets                  = 3                     // expected drain in packets before it is rated
	gccDrainTestHold                        = time.Second           // time a quickly drained queue has to stay empty
	gccDrainTestInterval                    = 5 * time.Second       // minimum time between drain tests, doubled after each one that found a foreign queue
	gccDrainTestMaxBackoff                  = 3                     // doublings of gccDrainTestInterval
	gccDrainTestLow                         = 0.7                   // of the expected drain: below, other flows fill the queue
	gccDrainTestHigh                        = 2.0                   // of the expected drain: above, other flows reduced their rate
)

type rateControlState uint8

const (
	rcHold rateControlState = iota
	rcIncrease
	rcDecrease
)

// States reported in cca.StateUpdated.
const (
	StateIncrease = "increase"
	StateHold     = "hold"
	StateDecrease = "decrease"
)

// Results reported in cca.GCCDrainTestFinished.
const (
	DrainTestOwnQueue     = "own_queue"
	DrainTestForeignQueue = "foreign_queue"
	DrainTestInconclusive = "inconclusive"
)

type rttSample struct {
	t   cca.Time
	rtt time.Duration
}

type bytesSample struct {
	t     cca.Time
	bytes int
}

// rateWindow measures a byte rate over the last gccAckedRateWindow.
type rateWindow struct {
	samples []bytesSample
	total   int
}

func (w *rateWindow) Add(t cca.Time, bytes int) {
	w.total += bytes
	if n := len(w.samples); n > 0 && w.samples[n-1].t == t {
		w.samples[n-1].bytes += bytes
		return
	}
	w.samples = append(w.samples, bytesSample{t: t, bytes: bytes})
}

func (w *rateWindow) Prune(now cca.Time) {
	i := 0
	for i < len(w.samples) && now.Sub(w.samples[i].t) > gccAckedRateWindow {
		w.total -= w.samples[i].bytes
		i++
	}
	if i > 0 {
		w.samples = append(w.samples[:0], w.samples[i:]...)
	}
}

// Rate returns the rate over the window, or 0 if the window spans less than gccMinAckedRateSpan.
func (w *rateWindow) Rate(now cca.Time) pacer.Bandwidth {
	if len(w.samples) == 0 {
		return 0
	}
	span := now.Sub(w.samples[0].t)
	if span < gccMinAckedRateSpan {
		return 0
	}
	return pacer.BandwidthFromDelta(w.total, span)
}

// DeliveryRate returns the rate between the first and the last complete sample
// in the window. The sample at now may still grow, and the bytes of the first
// one were delivered before it. Unlike Rate, it is accurate for samples batched
// by periodic feedback. It returns 0 if the samples span less than
// gccMinAckedRateSpan.
func (w *rateWindow) DeliveryRate(now cca.Time) pacer.Bandwidth {
	last, total := len(w.samples)-1, w.total
	if last >= 0 && w.samples[last].t == now {
		total -= w.samples[last].bytes
		last--
	}
	if last < 1 {
		return 0
	}
	span := w.samples[last].t.Sub(w.samples[0].t)
	if span < gccMinAckedRateSpan {
		return 0
	}
	return pacer.BandwidthFromDelta(total-w.samples[0].bytes, span)
}

// Sender is a delay-based rate controller modeled after Google Congestion Control
// (draft-ietf-rmcat-gcc-02). The delay gradient uses the receive timestamps in
// cca.AckedPacket.Arrival once one is reported and RTT samples until then.
// Queueing delay and standing queue detection always use RTT samples.
type Sender struct {
	rttStats        cca.RTTStats
	pacer           *pacer.Pacer
	trendline       *trendlineEstimator
	useArrival      bool // the trendline is fed with receive timestamps
	maxDatagramSize int

	state          rateControlState
	delayRate      pacer.Bandwidth
	lastUpdate     cca.Time
	hasUpdate      bool
	lastDecrease   cca.Time
	hasDecrease    bool
	lastSampleSend cca.Time
	lastAckTime    cca.Time
	hasAck         bool
	reportGap      time.Duration // smoothed time between RTT samples
	acked          rateWindow
	capacityAvg    float64 // kbit/s, -1 if unknown
	capacityVar    float64
	lossCount      int
	ackCount       int
	lossWindowEnd  cca.Time
	hasLossWindow  bool

	// Token bucket filled at the target rate. It bounds the sustained send rate,
	// while the pacer at gccPacingFactor spreads short bursts.
	rateBudget         float64 // bytes, negative when in deficit
	rateBudgetTime     cca.Time
	hasRateBudget      bool
	bucketLimitedSince cca.Time
	bucketLimitedUntil cca.Time
	hasBucketLimit     bool

	recentRTTs   []rttSample
	minRTTs      []rttSample // increasing in time and rtt, minimum within gccMinRTTWindow first
	rampStart    cca.Time    // start of the multiplicative ramp: first increase, last decrease or capacity estimate reset
	hasRampStart bool
	bandSince    cca.Time // when the rate entered the capacity band
	inBandSince  bool
	// Capacity estimate (kbit/s) measured without a standing queue, -1 if unknown.
	refCapacity float64
	// The capacity estimate includes samples taken during a standing queue.
	capacityQueued bool
	// Reference capacity at the start of the current standing queue, -1 outside one.
	queueRefCapacity float64
	queueFloorHit    bool     // the share floor limited a cut during the current standing queue
	queueSince       cca.Time // start of the current standing queue
	// The queueing delay decreased over the last RTT, sampled once per RTT.
	queueDraining bool
	drainRefDelay time.Duration
	drainRefTime  cca.Time
	hasDrainRef   bool
	drainTest     drainTest
	// Capacity to refill to after a standing queue disappeared, -1 if none.
	recoverCapacity float64
	// Capacity estimate (kbit/s) before the current probe, -1 if not probing.
	probeBase float64

	largestSent     uint64
	hasLargestSent  bool
	lastSent        cca.Time // send time of largestSent
	largestResolved uint64   // largest packet acked or lost
	// The acked rate is too low while its window contains a pause in sending.
	resumed      bool // sending resumed after a pause, no RTT sample since
	pauseHoldEnd cca.Time
	hasPauseHold bool
	// Losses of packets sent before the last decrease don't trigger another one.
	largestSentAtDecrease    uint64
	hasLargestSentAtDecrease bool

	tracer    cca.Tracer
	lastState string
}

var _ cca.Controller = &Sender{}

// New makes a new delay-based GCC-style sender.
func New(cfg cca.Config) *Sender {
	p := pacer.New(cfg.MaxDatagramSize)
	p.SetMaxBurstPackets(gccPacerBurstPackets)
	c := &Sender{
		rttStats:         cfg.RTT,
		pacer:            p,
		trendline:        newTrendlineEstimator(),
		maxDatagramSize:  cfg.MaxDatagramSize,
		state:            rcIncrease,
		delayRate:        gccInitialRate,
		capacityAvg:      -1,
		refCapacity:      -1,
		queueRefCapacity: -1,
		recoverCapacity:  -1,
		probeBase:        -1,
		tracer:           cfg.Tracer,
	}
	if c.tracer != nil {
		c.lastState = StateIncrease
		c.tracer.Event(cca.StateUpdated{New: StateIncrease})
	}
	return c
}

func (c *Sender) targetRate() pacer.Bandwidth {
	return max(gccMinRate, c.delayRate)
}

func (c *Sender) pacerRate() pacer.Bandwidth {
	return pacer.Bandwidth(float64(c.targetRate()) * gccPacingFactor)
}

func (c *Sender) TimeUntilSend() (cca.Time, bool) {
	t, ok := c.pacer.TimeUntilSend(c.pacerRate())
	if c.rateBudget < 0 && c.hasRateBudget {
		refill := c.rateBudgetReadyAt()
		if !ok || refill.After(t) {
			t, ok = refill, true
		}
	}
	return t, ok
}

func (c *Sender) HasPacingBudget(now cca.Time) bool {
	c.refillRateBudget(now)
	if c.rateBudget < 0 {
		if !c.hasBucketLimit || !now.Before(c.bucketLimitedUntil) {
			c.bucketLimitedSince = now
			c.hasBucketLimit = true
		}
		c.bucketLimitedUntil = c.rateBudgetReadyAt().Add(gccBacklogGrace)
		return false
	}
	return c.pacer.Budget(now, c.pacerRate()) >= c.maxDatagramSize
}

// rateBudgetReadyAt returns when a negative rate budget reaches zero.
func (c *Sender) rateBudgetReadyAt() cca.Time {
	refill := time.Duration(-c.rateBudget / c.bucketFillRate() * float64(time.Second))
	return c.rateBudgetTime.Add(refill + time.Microsecond)
}

// bucketFillRate returns the bucket's fill rate in bytes per second.
// While the network queue is empty, a backlog may drain at up to
// gccBacklogDrainFactor times the capacity estimate.
func (c *Sender) bucketFillRate() float64 {
	rate := float64(c.targetRate()/pacer.BytesPerSecond) * gccRateBucketFactor
	if c.capacityAvg >= 0 {
		if d, ok := c.queueDelay(); ok && d < gccEmptyQueue {
			rate = max(rate, gccBacklogDrainFactor*c.capacityAvg*1000/8)
		}
	}
	return rate
}

func (c *Sender) rateBucketSize() float64 {
	return max(float64(c.targetRate()/pacer.BytesPerSecond)*gccRateBucket.Seconds(), float64(2*c.maxDatagramSize))
}

func (c *Sender) refillRateBudget(now cca.Time) {
	if !c.hasRateBudget {
		c.rateBudget = c.rateBucketSize()
		c.rateBudgetTime = now
		c.hasRateBudget = true
		return
	}
	if dt := now.Sub(c.rateBudgetTime); dt > 0 {
		c.rateBudget = min(c.rateBudget+c.bucketFillRate()*dt.Seconds(), c.rateBucketSize())
		c.rateBudgetTime = now
	}
}

func (c *Sender) OnPacketSent(sentTime cca.Time, seq uint64, bytes int, inFlight bool) {
	c.refillRateBudget(sentTime)
	c.pacer.SentPacket(sentTime, bytes, c.pacerRate())
	if inFlight {
		// ACK-only packets bypass pacing and could build up an unbounded deficit.
		c.rateBudget -= float64(bytes)
		if c.hasLargestSent && c.largestResolved >= c.largestSent && sentTime.Sub(c.lastSent) >= gccMinPause {
			c.resumed = true
		}
		c.lastSent = sentTime
		c.largestSent = seq
		c.hasLargestSent = true
	}
}

func (c *Sender) CanSend(bytesInFlight int) bool {
	return bytesInFlight < c.CongestionWindow()
}

// CongestionWindow bounds the bytes in flight to a few RTTs worth of the target rate.
func (c *Sender) CongestionWindow() int {
	rtt := c.rttStats.SmoothedRTT()
	if rtt == 0 {
		return gccInitialCwndPackets * c.maxDatagramSize
	}
	span := gccCwndRTTs * rtt
	if c.useArrival {
		// packets stay in flight until the next report
		span += c.reportGap
	}
	cwnd := int(uint64(c.targetRate()/pacer.BytesPerSecond) * uint64(span) / uint64(time.Second))
	return max(cwnd, gccMinCwndPackets*c.maxDatagramSize)
}

func (c *Sender) OnPacketAcked(p cca.AckedPacket, _ int) {
	c.ackCount++
	c.largestResolved = max(c.largestResolved, p.Seq)
	if !c.hasAck {
		return
	}
	c.acked.Add(c.lastAckTime, p.Size)
	if p.Arrival.IsZero() {
		return
	}
	if !c.useArrival {
		c.useArrival = true
		c.trendline = newTrendlineEstimator()
	}
	if c.trendline.OnSample(p.SentAt, p.Arrival, c.lastAckTime) {
		c.lastSampleSend = p.SentAt
		c.onDelayDetectorUpdated(c.lastAckTime)
	}
}

func (c *Sender) OnRTTSample(sendTime, ackTime cca.Time, rtt time.Duration) {
	if c.hasAck {
		c.reportGap += (min(ackTime.Sub(c.lastAckTime), gccMaxReportGap) - c.reportGap) / 8
	}
	c.lastAckTime = ackTime
	c.hasAck = true
	c.lastSampleSend = sendTime
	c.addRecentRTT(ackTime, rtt)
	c.addMinRTT(ackTime, rtt)
	c.acked.Prune(ackTime)
	c.maybeStartPauseHold(ackTime)
	c.maybeUpdateLossRate(ackTime)
	if !c.useArrival && c.trendline.OnSample(sendTime, sendTime.Add(rtt), ackTime) {
		c.onDelayDetectorUpdated(ackTime)
	}
}

// maybeStartPauseHold starts a hold of one acked rate window at the first RTT
// sample after a pause. Holds are at least one window apart, so that the acked
// rate still bounds the target of an application that pauses regularly.
func (c *Sender) maybeStartPauseHold(now cca.Time) {
	if !c.resumed {
		return
	}
	c.resumed = false
	if !c.hasPauseHold || now.Sub(c.pauseHoldEnd) > gccAckedRateWindow {
		c.pauseHoldEnd, c.hasPauseHold = now.Add(gccAckedRateWindow), true
	}
}

// inPauseHold reports whether the acked rate may be diluted by a pause.
func (c *Sender) inPauseHold(now cca.Time) bool {
	return c.hasPauseHold && !now.After(c.pauseHoldEnd)
}

func (c *Sender) onDelayDetectorUpdated(now cca.Time) {
	c.updateDelayRate(now)
	if c.tracer == nil {
		return
	}
	queueDelay, ok := c.queueDelay()
	if !ok {
		queueDelay = -1
	}
	floor := -1.0
	if c.queueRefCapacity >= 0 {
		floor = gccStandingQueueShare * c.queueRefCapacity
	}
	c.tracer.Event(cca.GCCDelayDetectorUpdated{
		ModifiedTrend:  c.trendline.modifiedTrend,
		Threshold:      c.trendline.threshold,
		Usage:          c.trendline.Usage().String(),
		CapacityKbps:   c.capacityAvg,
		CapacityStd:    c.capacityStdOrZero(),
		BaseRTT:        c.baseRTT(),
		QueueDelay:     queueDelay,
		StandingQueue:  c.standingQueue(),
		QueueDraining:  c.queueDraining,
		QueueFloorKbps: floor,
		QueueFloorHit:  c.queueFloorHit,
	})
}

func (c *Sender) addRecentRTT(now cca.Time, rtt time.Duration) {
	i := 0
	for i < len(c.recentRTTs) && now.Sub(c.recentRTTs[i].t) > gccRecentRTTWindow {
		i++
	}
	if i > 0 {
		c.recentRTTs = append(c.recentRTTs[:0], c.recentRTTs[i:]...)
	}
	c.recentRTTs = append(c.recentRTTs, rttSample{t: now, rtt: rtt})
}

func (c *Sender) addMinRTT(now cca.Time, rtt time.Duration) {
	for len(c.minRTTs) > 0 && c.minRTTs[len(c.minRTTs)-1].rtt >= rtt {
		c.minRTTs = c.minRTTs[:len(c.minRTTs)-1]
	}
	c.minRTTs = append(c.minRTTs, rttSample{t: now, rtt: rtt})
	if c.drainTest.running {
		// A higher base RTT would pass for a drained queue.
		return
	}
	i := 0
	for i < len(c.minRTTs)-1 && now.Sub(c.minRTTs[i].t) > gccMinRTTWindow {
		i++
	}
	if i > 0 {
		c.minRTTs = append(c.minRTTs[:0], c.minRTTs[i:]...)
	}
}

// baseRTT returns the minimum RTT within gccMinRTTWindow, or 0 without samples.
func (c *Sender) baseRTT() time.Duration {
	if len(c.minRTTs) == 0 {
		return 0
	}
	return c.minRTTs[0].rtt
}

// standingQueue reports whether the minimum RTT of the last gccRecentRTTWindow
// exceeds the base RTT by more than max(gccStandingQueueMin, minRTT/2).
// The windowed minimum filters out ack delay jitter.
func (c *Sender) standingQueue() bool {
	d, ok := c.queueDelay()
	return ok && d > max(gccStandingQueueMin, c.baseRTT()/2)
}

// queueNotEmpty reports whether the queueing delay estimate is at least gccEmptyQueue.
func (c *Sender) queueNotEmpty() bool {
	d, ok := c.queueDelay()
	return ok && d >= gccEmptyQueue
}

// queueDelay estimates the network queueing delay as the minimum RTT of the last
// gccRecentRTTWindow minus the base RTT.
func (c *Sender) queueDelay() (time.Duration, bool) {
	minRTT := c.baseRTT()
	if minRTT == 0 || len(c.recentRTTs) == 0 {
		return 0, false
	}
	recent := c.recentRTTs[0].rtt
	for _, s := range c.recentRTTs[1:] {
		recent = min(recent, s.rtt)
	}
	return recent - minRTT, true
}

func (c *Sender) updateDelayRate(now cca.Time) {
	usage := c.trendline.Usage()
	acked := c.acked.Rate(now)
	rateLimit := gccMaxRate
	if acked > 0 {
		rateLimit = pacer.Bandwidth(gccMaxIncreaseFactor*float64(acked)) + 10_000*pacer.BitsPerSecond
	}
	if c.inPauseHold(now) {
		// Limit increases only and treat the acked rate as unknown.
		rateLimit = max(rateLimit, c.delayRate)
		acked = 0
	}
	trigger := usage.String()
	// Overuse seen by packets sent before the last decrease reflects the old rate.
	canDecrease := !c.hasDecrease || c.lastSampleSend.After(c.lastDecrease)
	standing := c.standingQueue()
	switch {
	case standing && c.queueRefCapacity < 0:
		c.queueRefCapacity = c.refCapacity
		if c.queueRefCapacity < 0 {
			c.queueRefCapacity = float64(acked) / 1000
		}
		c.queueFloorHit = false
		c.queueSince = now
	case !standing && c.queueRefCapacity >= 0 && !c.queueNotEmpty():
		// A queue that persisted through the cuts was caused by other flows:
		// the capacity estimate is stale, refill to the capacity from before.
		if c.queueFloorHit && now.Sub(c.queueSince) >= gccForeignQueueMin && (c.capacityAvg < 0 || c.capacityAvg < gccBeta*c.queueRefCapacity) {
			c.recoverCapacity = c.queueRefCapacity
			c.probeBase = float64(acked) / 1000
			c.capacityAvg = -1
		}
		c.queueRefCapacity = -1
	}
	if c.drainTest.running {
		c.updateDrainTest(now)
		c.lastUpdate, c.hasUpdate = now, true
		return
	}
	queueDelay, _ := c.queueDelay()
	if srtt := c.rttStats.SmoothedRTT(); !c.hasDrainRef || now.Sub(c.drainRefTime) >= srtt {
		c.queueDraining = c.hasDrainRef && queueDelay < c.drainRefDelay-gccQueueDrainMin
		c.drainRefDelay, c.drainRefTime, c.hasDrainRef = queueDelay, now, true
	}
	switch {
	case usage == usageOverusing:
		if canDecrease {
			c.state = rcDecrease
		}
	case standing:
		trigger = "standing_queue"
		if canDecrease && (!c.hasDecrease || now.Sub(c.lastDecrease) >= c.rttStats.SmoothedRTT()) {
			c.state = rcDecrease
		} else {
			c.state = rcHold
		}
	case usage == usageUnderusing && queueDelay >= gccEmptyQueue:
		// wait for the queue to drain
		c.state = rcHold
	default:
		if c.state == rcHold {
			c.state = rcIncrease
		}
	}

	dt := time.Duration(0)
	if c.hasUpdate {
		dt = min(now.Sub(c.lastUpdate), time.Second)
	}
	c.lastUpdate, c.hasUpdate = now, true

	switch c.state {
	case rcIncrease:
		// The capacity estimate is dropped once the acked rate clearly exceeds it.
		if c.capacityAvg >= 0 && acked > 0 && float64(acked)/1000 > c.capacityAvg+3*c.capacityStd() {
			c.probeBase = c.capacityAvg
			c.capacityAvg = -1
			// the link has more capacity than estimated: skip the ramp's slow start
			c.rampStart, c.hasRampStart = now.Add(-gccRampSkipOnReset), true
		}
		if !c.hasRampStart {
			c.rampStart, c.hasRampStart = now, true
		}
		streak := now.Sub(c.rampStart)
		scale := c.sendScale(now)
		inBand := c.capacityAvg >= 0 && float64(c.delayRate)*scale/1000 > c.capacityAvg-3*c.capacityStd()
		if inBand {
			if !c.inBandSince {
				c.bandSince, c.inBandSince = now, true
			}
			if now.Sub(c.bandSince) > gccBandProbe && !c.standingQueue() {
				// no congestion near the estimate for a while: probe for more capacity
				c.probeBase = c.capacityAvg
				c.capacityAvg = -1
				c.rampStart, c.hasRampStart = now.Add(-gccRampSkipOnProbe), true
				c.inBandSince = false
				inBand = false
				streak = gccRampSkipOnProbe
			}
		} else {
			c.inBandSince = false
		}
		switch {
		case inBand:
			c.delayRate += c.additiveIncrease(dt)
		default:
			inc := c.multiplicativeIncrease(streak)
			if c.probeBase >= 0 && float64(acked)/1000 > gccFastProbeMargin*c.probeBase {
				// the link has clearly more capacity than before the probe
				inc = gccFastProbeInc
			}
			newRate := pacer.Bandwidth(float64(c.delayRate) * math.Pow(1+inc, dt.Seconds()))
			if target := c.refillTarget(); target >= 0 {
				// refill quickly up to the known capacity
				bandLow := target * 1000 / scale
				approach := float64(c.delayRate) + (bandLow-float64(c.delayRate))*min(dt.Seconds()/gccBandApproach.Seconds(), 1)
				newRate = max(newRate, pacer.Bandwidth(approach))
				if c.capacityAvg < 0 && float64(newRate) >= 0.95*bandLow {
					c.recoverCapacity = -1
				}
			}
			c.delayRate = newRate
		}
		c.delayRate = min(c.delayRate, rateLimit)
		c.maybeTraceState(StateIncrease, trigger)
	case rcDecrease:
		base := c.delayRate
		scale := c.sendScale(now)
		if acked > 0 {
			// Scale so that the send rate, not the target, ends up at gccBeta * acked.
			base = pacer.Bandwidth(float64(acked) / scale)
		}
		c.state = rcHold
		c.recoverCapacity = -1
		oldAvg, oldVar, oldQueued := c.capacityAvg, c.capacityVar, c.capacityQueued
		if acked > 0 {
			c.updateCapacity(float64(acked) / 1000)
		}
		newRate := pacer.Bandwidth(gccBeta * float64(base))
		if c.capacityAvg >= 0 && trigger != "standing_queue" {
			// Don't cut below gccBeta * capacity: overuse while a queue drains would cascade otherwise.
			// The estimate itself resets when the capacity drops.
			newRate = max(newRate, pacer.Bandwidth(gccBeta*c.capacityAvg*1000/scale))
		}
		if standing && c.queueRefCapacity >= 0 && (!c.queueDraining || now.Sub(c.queueSince) >= gccForeignQueueMin) {
			// A queue that doesn't drain despite the cuts is caused by other flows: keep a share of the capacity.
			if floor := pacer.Bandwidth(gccStandingQueueShare * c.queueRefCapacity * 1000 / scale); newRate < floor {
				newRate = floor
				c.queueFloorHit = true
				if delivered := c.acked.DeliveryRate(now); delivered > 0 && c.canStartDrainTest(now, delivered) {
					c.capacityAvg, c.capacityVar, c.capacityQueued = oldAvg, oldVar, oldQueued
					c.startDrainTest(now, delivered)
					return
				}
			}
		}
		if newRate < c.delayRate {
			c.delayRate = newRate
			c.inBandSince = false
			c.probeBase = -1
			if !standing && c.capacityAvg >= 0 && !c.capacityQueued {
				c.refCapacity = c.capacityAvg
			}
			c.onDecrease(now)
			c.maybeTraceState(StateDecrease, trigger)
		} else {
			c.capacityAvg, c.capacityVar, c.capacityQueued = oldAvg, oldVar, oldQueued
			c.maybeTraceState(StateHold, trigger)
		}
	case rcHold:
		c.maybeTraceState(StateHold, trigger)
	}
	c.delayRate = min(max(c.delayRate, gccMinRate), gccMaxRate)
}

// refillTarget returns the capacity (kbit/s) to refill to quickly, -1 if none.
func (c *Sender) refillTarget() float64 {
	if c.capacityAvg >= 0 {
		return c.capacityAvg - 3*c.capacityStd()
	}
	if c.recoverCapacity >= 0 {
		return gccBeta * c.recoverCapacity
	}
	return -1
}

// sendScale returns the ratio of the send rate to the target: gccRateBucketFactor
// while a backlog drains through the rate bucket, 1 otherwise.
func (c *Sender) sendScale(now cca.Time) float64 {
	if c.hasBucketLimit && now.Before(c.bucketLimitedUntil) && now.Sub(c.bucketLimitedSince) >= gccBacklogMinDuration {
		return gccRateBucketFactor
	}
	return 1
}

// multiplicativeIncrease returns the relative increase per second: 8%, doubling
// every second without overuse, up to gccMaxMultiplicativeInc.
func (c *Sender) multiplicativeIncrease(streak time.Duration) float64 {
	return min((gccMultiplicativeInc-1)*math.Pow(2, streak.Seconds()), gccMaxMultiplicativeInc)
}

// additiveIncrease adds about one packet per response time (RTT + 100ms).
func (c *Sender) additiveIncrease(dt time.Duration) pacer.Bandwidth {
	responseTime := c.rttStats.SmoothedRTT() + 100*time.Millisecond
	perSecond := float64(c.maxDatagramSize*8) / responseTime.Seconds()
	return pacer.Bandwidth(max(perSecond, 4000) * dt.Seconds())
}

func (c *Sender) updateCapacity(kbps float64) {
	// a sample far below the estimate means the capacity dropped
	if c.capacityAvg < 0 || kbps < c.capacityAvg-3*c.capacityStd() {
		c.capacityAvg = kbps
		c.capacityVar = 0.4
		c.capacityQueued = c.queueRefCapacity >= 0
		return
	}
	c.capacityQueued = c.capacityQueued || c.queueRefCapacity >= 0
	c.capacityAvg = (1-gccCapacityAlpha)*c.capacityAvg + gccCapacityAlpha*kbps
	norm := max(c.capacityAvg, 1)
	c.capacityVar = (1-gccCapacityAlpha)*c.capacityVar + gccCapacityAlpha*(c.capacityAvg-kbps)*(c.capacityAvg-kbps)/norm
	c.capacityVar = min(max(c.capacityVar, 0.4), 2.5)
}

func (c *Sender) capacityStdOrZero() float64 {
	if c.capacityAvg < 0 {
		return 0
	}
	return c.capacityStd()
}

func (c *Sender) capacityStd() float64 {
	return math.Sqrt(c.capacityVar * c.capacityAvg)
}

func (c *Sender) maybeUpdateLossRate(now cca.Time) {
	if !c.hasLossWindow {
		c.lossWindowEnd = now.Add(max(c.rttStats.SmoothedRTT(), 100*time.Millisecond))
		c.hasLossWindow = true
		return
	}
	if now.Before(c.lossWindowEnd) || c.lossCount+c.ackCount < gccLossWindowPackets {
		return
	}
	if loss := float64(c.lossCount) / float64(c.lossCount+c.ackCount); loss > gccLossHigh {
		c.delayRate = max(gccMinRate, pacer.Bandwidth(float64(c.targetRate())*(1-0.5*loss)))
		c.onDecrease(now)
		c.state = rcHold
		c.maybeTraceState(StateDecrease, "loss")
	}
	c.lossCount, c.ackCount = 0, 0
	c.lossWindowEnd = now.Add(max(c.rttStats.SmoothedRTT(), 100*time.Millisecond))
}

func (c *Sender) onDecrease(now cca.Time) {
	c.lastDecrease, c.hasDecrease = now, true
	c.rampStart, c.hasRampStart = now, true
	c.largestSentAtDecrease, c.hasLargestSentAtDecrease = c.largestSent, c.hasLargestSent
	c.lossCount, c.ackCount = 0, 0
	c.lossWindowEnd = now.Add(max(c.rttStats.SmoothedRTT(), 100*time.Millisecond))
	c.hasLossWindow = true
}

func (c *Sender) OnPacketLost(seq uint64, _ int) {
	c.largestResolved = max(c.largestResolved, seq)
	c.onCongestionEvent(seq)
}

func (c *Sender) OnECNCE(largestAcked uint64) { c.onCongestionEvent(largestAcked) }

func (c *Sender) onCongestionEvent(seq uint64) {
	if !c.hasLargestSentAtDecrease || seq > c.largestSentAtDecrease {
		c.lossCount++
	}
}

func (c *Sender) OnSpuriousLoss(uint64) {
	if c.lossCount > 0 {
		c.lossCount--
	}
}

func (c *Sender) SetMaxDatagramSize(s int) {
	c.maxDatagramSize = s
	c.pacer.SetMaxDatagramSize(s)
}

func (c *Sender) PacingRate() uint64 { return uint64(c.targetRate() / pacer.BitsPerSecond) }

func (c *Sender) maybeTraceState(s, trigger string) {
	if s == c.lastState {
		return
	}
	if c.tracer != nil {
		c.tracer.Event(cca.StateUpdated{Old: c.lastState, New: s, Trigger: trigger})
	}
	c.lastState = s
}
