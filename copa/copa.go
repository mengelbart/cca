// Package copa implements Copa (Arun and Balakrishnan, NSDI 2018) with a
// competitive mode and drain probes.
//
// Copa targets QUIC. With batched RTP feedback it can build sender-side delay at
// some rates, so GCC is the controller for RTP over UDP.
package copa

import (
	"time"

	"github.com/mengelbart/cca"
	"github.com/mengelbart/cca/pacer"
)

const (
	copaDefaultInvDelta   = 2 // 1/delta in default mode
	copaInitialCwndPkts   = 5
	copaMinCwndPkts       = 2
	copaPacingFactor      = 2
	copaPacerBurstPackets = 2
	copaLargeReportPkts   = 32  // full-sized packets per report
	copaBatchPacingPct    = 115 // headroom to drain the sender queue
	copaMinRTTWindow      = 10 * time.Second
	copaVelocityRTTs      = 3 // same direction for this many RTTs before the velocity doubles
	copaMaxVelocity       = 8
	copaLossBeta          = 0.85
	copaAppRateFactor     = 0.9
	copaDrainInterval     = 3 * time.Second // competitive mode: initial interval between drain probes
	copaMaxDrainInterval  = 12 * time.Second
	copaMinProbeGap       = 1500 * time.Millisecond // between probes triggered by a high delivery rate
	copaAloneRate         = 0.8                     // of the capacity: delivery rate that triggers an early probe
	copaForeignQueue      = 3                       // a queue this many windows (plus copaEmptyPackets) large isn't ours
	copaForeignRTTs       = 1
	copaDeliveryAlpha     = 0.25
	copaCapacityWindow    = 5 * time.Second
	copaNoReentry         = 3 * time.Second // after leaving competitive mode, only a foreign queue re-enters it
	copaModeRTTs          = 5               // RTTs or large report intervals in the queue history
	copaMaxModeWindow     = time.Second
	copaEmptyPackets      = 4 // in default mode, a queue of this many packets counts as nearly empty
	copaRateAlpha         = 0.125
	copaBatchedRTTs       = 3 // use receive timestamps when a report spans several path round trips
	copaProbeEmptyPackets = 2
	copaProbeDrain        = 0.8 // probe window relative to the window without a standing queue
	copaMaxInvDeltaSS     = 32  // 1/delta grows additively above this
	copaInvDeltaBeta      = 0.7
	copaInvDeltaAI        = 2
	copaNearlyEmpty       = 0.1 // of the recent RTT range above the min RTT
)

// States reported in cca.StateUpdated.
const (
	StateSlowStart = "slow_start"
	StateDefault   = "default"
	StateCompete   = "competitive"
	// competitive mode with the window reduced to check whether the queue drains
	StateDrainProbe = "drain_probe"
)

type copaDirection int8

const (
	copaNone copaDirection = iota
	copaUp
	copaDown
)

type rttSample struct {
	t   cca.Time
	rtt time.Duration
}

// windowedMin keeps the minimum (or maximum) of samples within a time window.
type windowedMin struct {
	max     bool
	samples []rttSample // increasing in time, monotonic in rtt
}

func (w *windowedMin) Add(now cca.Time, rtt time.Duration) {
	for len(w.samples) > 0 && (w.samples[len(w.samples)-1].rtt >= rtt) != w.max && w.samples[len(w.samples)-1].rtt != rtt {
		w.samples = w.samples[:len(w.samples)-1]
	}
	w.samples = append(w.samples, rttSample{t: now, rtt: rtt})
}

// Get returns the minimum of the samples not older than window. The latest
// sample is always kept.
func (w *windowedMin) Get(now cca.Time, window time.Duration) time.Duration {
	i := 0
	for i < len(w.samples)-1 && now.Sub(w.samples[i].t) > window {
		i++
	}
	if i > 0 {
		w.samples = append(w.samples[:0], w.samples[i:]...)
	}
	if len(w.samples) == 0 {
		return 0
	}
	return w.samples[0].rtt
}

type transitDelay struct {
	min, standing, recentMin, recentMax windowedMin
	reportInterval                      time.Duration
	lastSample                          cca.Time
	hasSample                           bool
	currentSample                       bool
	spreadWindow                        bool
	competitiveMin                      time.Duration
	hasCompetitiveMin                   bool
}

func (d *transitDelay) add(now cca.Time, sample, standingWindow time.Duration) {
	if d.currentSample {
		interval := now.Sub(d.lastSample)
		if interval > 0 {
			if d.reportInterval == 0 {
				d.reportInterval = interval
			} else {
				d.reportInterval += (interval - d.reportInterval) / 8
			}
		}
	}
	d.lastSample, d.hasSample, d.currentSample = now, true, true
	d.min.Add(now, sample)
	d.standing.Add(now, sample)
	d.recentMin.Add(now, sample)
	d.recentMax.Add(now, sample)
	// Expire samples even while Copa uses RTT for its queue estimate.
	d.min.Get(now, copaMinRTTWindow)
	d.standing.Get(now, standingWindow)
	d.recentMin.Get(now, copaMaxModeWindow)
	d.recentMax.Get(now, copaMaxModeWindow)
}

// Sender implements Copa (Arun and Balakrishnan, NSDI 2018): the window moves
// towards a target rate of 1/(delta * queueing delay), with the queueing delay
// estimated as RTTstanding - RTTmin. Competitive mode, where 1/delta follows AIMD,
// is entered when the queue doesn't nearly empty within copaModeRTTs RTTs, or when
// it is much larger than our window. Drain probes, which reduce the window for
// about an RTT, detect when the competitor left. PacingRate reports a rate slightly
// below cwnd/srtt, for applications that follow it.
type Sender struct {
	rttStats        cca.RTTStats
	pacer           *pacer.Pacer
	maxDatagramSize int

	cwnd      int
	slowStart bool

	minRTT      windowedMin
	standingRTT windowedMin
	recentMin   windowedMin
	recentMax   windowedMin
	avgRate     float64 // EWMA of cwnd/srtt in bytes/s, updated once per RTT
	lastAckTime cca.Time
	hasAck      bool
	transit     transitDelay
	// With receive timestamps, acks arrive in periodic reports: the send times
	// of the packets acked at lastAckTime and the smoothed time they span.
	firstSent, lastSent cca.Time
	hasSent             bool
	reportSpan          time.Duration

	invDelta       float64
	competitive    bool
	modeSince      cca.Time
	hasModeSince   bool
	lossSinceCheck bool
	invDeltaSS     bool // 1/delta doubles per RTT until the first loss in competitive mode
	// min RTT when competitive mode was entered: the windowed min RTT would expire under a competitor's queue
	competitiveMinRTT time.Duration
	// Drain probe in competitive mode: the window is reduced for about an RTT.
	// Without a competitor, packets sent after the queueing delay at the probe start see an empty queue.
	probeStart, lastProbe cca.Time
	probing, hasLastProbe bool
	probeInterval         time.Duration
	probeSavedCwnd        int
	probeStartStanding    time.Duration
	probeMinRTT           time.Duration // of packets sent during the probe
	probeUsesTransit      bool
	probeStartTransit     time.Duration
	probeMinTransit       time.Duration
	hasProbeMinTransit    bool

	ackedSinceCheck int
	deliveryRate    float64     // EWMA of the acked rate per RTT, bytes/s
	capacityMax     windowedMin // max of deliveryRate in default mode, bytes/s as a Duration
	foreignCount    int         // consecutive RTTs with a queue larger than our window can explain
	exitTime        cca.Time    // when competitive mode was left last
	hasExited       bool

	velocity     float64
	direction    copaDirection
	sameDirCount int
	cwndAtCheck  int
	lastCheck    cca.Time
	hasLastCheck bool

	largestSent              uint64
	hasLargestSent           bool
	largestSentAtDecrease    uint64
	hasLargestSentAtDecrease bool

	tracer    cca.Tracer
	lastState string
}

var _ cca.Controller = &Sender{}

// New makes a new Copa sender.
func New(cfg cca.Config) *Sender {
	p := pacer.New(cfg.MaxDatagramSize)
	p.SetMaxBurstPackets(copaPacerBurstPackets)
	c := &Sender{
		rttStats:        cfg.RTT,
		pacer:           p,
		maxDatagramSize: cfg.MaxDatagramSize,
		cwnd:            copaInitialCwndPkts * cfg.MaxDatagramSize,
		slowStart:       true,
		velocity:        1,
		invDelta:        copaDefaultInvDelta,
		recentMax:       windowedMin{max: true},
		transit:         transitDelay{recentMax: windowedMin{max: true}},
		capacityMax:     windowedMin{max: true},
		tracer:          cfg.Tracer,
	}
	c.maybeTraceState(StateSlowStart, "")
	return c
}

// rttStanding returns the minimum RTT over the last half smoothed RTT.
func (c *Sender) rttStanding() time.Duration {
	if !c.hasAck {
		return c.rttStats.SmoothedRTT()
	}
	return c.standingRTT.Get(c.lastAckTime, c.rttStats.SmoothedRTT()/2)
}

func (c *Sender) rttMin() time.Duration {
	if !c.hasAck {
		return c.rttStats.MinRTT()
	}
	m := c.minRTT.Get(c.lastAckTime, copaMinRTTWindow)
	if c.competitive && c.competitiveMinRTT > 0 {
		m = min(m, c.competitiveMinRTT)
	}
	return m
}

func (c *Sender) useTransitDelay() bool {
	if !c.transit.currentSample {
		return false
	}
	// Keep using transit while spreading a window, even if a low RTT sample expires.
	if c.transit.spreadWindow {
		return c.transit.reportInterval > c.rttMin()
	}
	return c.transit.reportInterval > copaBatchedRTTs*c.rttMin()
}

func (c *Sender) minTransit() time.Duration {
	minimum := c.transit.min.Get(c.lastAckTime, copaMinRTTWindow)
	if c.competitive && c.transit.hasCompetitiveMin {
		minimum = min(minimum, c.transit.competitiveMin)
	}
	return minimum
}

func (c *Sender) standingTransit() time.Duration {
	return c.transit.standing.Get(c.lastAckTime, c.rttStats.SmoothedRTT()/2)
}

func (c *Sender) queueDelay() time.Duration {
	if c.useTransitDelay() {
		return c.standingTransit() - c.minTransit()
	}
	return c.rttStanding() - c.rttMin()
}

// loopTime returns how long a packet stays in flight at an RTT of rtt. An RTT
// sample is taken for the newest packet of a report, the oldest one was in
// flight for the report's send time span longer.
func (c *Sender) loopTime(rtt time.Duration) time.Duration {
	return rtt + c.reportSpan
}

// rate returns cwnd / rttStanding.
func (c *Sender) rate() pacer.Bandwidth {
	rtt := c.rttStanding()
	if rtt == 0 {
		rtt = c.rttStats.SmoothedRTT()
	}
	if rtt == 0 {
		rtt = cca.DefaultInitialRTT
	}
	return pacer.BandwidthFromDelta(c.cwnd, rtt)
}

func (c *Sender) pacerRate() pacer.Bandwidth {
	rate := copaPacingFactor * c.rate()
	if !c.transit.spreadWindow {
		return rate
	}
	loop := c.loopTime(c.rttStanding())
	if loop <= 0 {
		return rate
	}
	// Bound the effect of idle gaps on the estimated report interval.
	period := max(loop, min(c.transit.reportInterval, 2*loop))
	return min(rate, pacer.BandwidthFromDelta(c.cwnd*copaBatchPacingPct/100, period))
}

func (c *Sender) TimeUntilSend() (cca.Time, bool) { return c.pacer.TimeUntilSend(c.pacerRate()) }

func (c *Sender) HasPacingBudget(now cca.Time) bool {
	return c.pacer.Budget(now, c.pacerRate()) >= c.maxDatagramSize
}

func (c *Sender) OnPacketSent(sentTime cca.Time, seq uint64, size int, inFlight bool) {
	c.pacer.SentPacket(sentTime, size, c.pacerRate())
	if inFlight {
		c.largestSent = seq
		c.hasLargestSent = true
	}
}

func (c *Sender) CanSend(bytesInFlight int) bool { return bytesInFlight < c.cwnd }

func (c *Sender) CongestionWindow() int { return c.cwnd }

func (c *Sender) OnRTTSample(sendTime, ackTime cca.Time, rtt time.Duration) {
	c.onRTTSample(sendTime, ackTime, rtt, 0)
}

// ResetArrivalClock discards transit samples and uses RTT for any active probe.
func (c *Sender) ResetArrivalClock() {
	c.transit = transitDelay{recentMax: windowedMin{max: true}}
	c.probeUsesTransit = false
	c.hasProbeMinTransit = false
}

// OnRTTSampleWithArrival lets Copa estimate forward queueing from the
// variation in packet transit time. The clocks can have different origins.
func (c *Sender) OnRTTSampleWithArrival(sendTime, ackTime cca.Time, rtt time.Duration, arrival cca.Time) {
	c.onRTTSample(sendTime, ackTime, rtt, arrival)
}

func (c *Sender) onRTTSample(sendTime, ackTime cca.Time, rtt time.Duration, arrival cca.Time) {
	if c.hasSent {
		c.reportSpan += (c.lastSent.Sub(c.firstSent) - c.reportSpan) / 8
		c.hasSent = false
	}
	c.lastAckTime = ackTime
	c.hasAck = true
	c.minRTT.Add(ackTime, rtt)
	c.standingRTT.Add(ackTime, rtt)
	c.recentMin.Add(ackTime, rtt)
	c.recentMax.Add(ackTime, rtt)
	var transit time.Duration
	if !arrival.IsZero() {
		// The unknown clock offset cancels when comparing transit samples.
		transit = arrival.Sub(sendTime)
		c.transit.add(ackTime, transit, c.rttStats.SmoothedRTT()/2)
	} else {
		c.transit.currentSample = false
		c.transit.reportInterval = 0
	}
	if c.probing {
		c.updateDrainProbe(sendTime, ackTime, rtt, transit, !arrival.IsZero())
	}
	c.maybeUpdateVelocity(ackTime)

	// Spread large batches until the estimated bytes per report fall below half the threshold.
	threshold := copaLargeReportPkts * c.maxDatagramSize
	if c.transit.spreadWindow {
		threshold /= 2
	}
	c.transit.spreadWindow = c.useTransitDelay() && c.deliveryRate*c.transit.reportInterval.Seconds() > float64(threshold)
}

// targetExceeded reports whether cwnd / loopTime(rttStanding) exceeds
// 1 / (delta * queueing delay).
func (c *Sender) targetExceeded() bool {
	dq := c.queueDelay()
	if dq <= 0 {
		return false
	}
	pkts := float64(c.cwnd) / float64(c.maxDatagramSize)
	return pkts*dq.Seconds() > c.invDelta*c.loopTime(c.rttStanding()).Seconds()
}

func (c *Sender) OnPacketAcked(p cca.AckedPacket, priorInFlight int) {
	ackedBytes := p.Size
	if !p.Arrival.IsZero() {
		if !c.hasSent {
			c.firstSent, c.lastSent, c.hasSent = p.SentAt, p.SentAt, true
		}
		c.firstSent, c.lastSent = min(c.firstSent, p.SentAt), max(c.lastSent, p.SentAt)
	}
	c.ackedSinceCheck += ackedBytes
	if !c.hasAck || c.probing {
		return
	}
	exceeded := c.targetExceeded()
	// app-limited: don't grow the window beyond twice the bytes in flight
	cwndLimited := 2*priorInFlight >= c.cwnd
	if c.slowStart {
		if !exceeded {
			if cwndLimited {
				c.cwnd += ackedBytes
			}
			return
		}
		c.exitSlowStart()
		c.maybeTraceState(StateDefault, "target_exceeded")
	}
	step := c.velocity * c.invDelta * float64(ackedBytes) * float64(c.maxDatagramSize) / float64(c.cwnd)
	if exceeded {
		c.cwnd = max(c.cwnd-int(step), copaMinCwndPkts*c.maxDatagramSize)
	} else if cwndLimited {
		c.cwnd += int(step)
	}
}

// exitSlowStart halves the window: the rate exceeded the target already an RTT ago.
func (c *Sender) exitSlowStart() {
	c.slowStart = false
	c.cwnd = max(c.cwnd/2, copaMinCwndPkts*c.maxDatagramSize)
	c.modeSince, c.hasModeSince = c.lastAckTime, c.hasAck
}

// maybeUpdateVelocity compares the window to the one an RTT ago: the velocity
// doubles once the window moved in the same direction for copaVelocityRTTs RTTs,
// and resets otherwise.
func (c *Sender) maybeUpdateVelocity(now cca.Time) {
	if !c.hasLastCheck {
		c.lastCheck = now
		c.hasLastCheck = true
		c.cwndAtCheck = c.cwnd
		return
	}
	if now.Sub(c.lastCheck) < c.rttStats.SmoothedRTT() {
		return
	}
	dir := copaNone
	switch {
	case c.cwnd > c.cwndAtCheck:
		dir = copaUp
	case c.cwnd < c.cwndAtCheck:
		dir = copaDown
	}
	if dir != copaNone && dir == c.direction {
		c.sameDirCount++
		if c.sameDirCount >= copaVelocityRTTs {
			c.velocity = min(2*c.velocity, copaMaxVelocity)
		}
	} else {
		c.sameDirCount = 0
		c.velocity = 1
	}
	c.direction = dir
	dt := now.Sub(c.lastCheck)
	c.lastCheck = now
	c.cwndAtCheck = c.cwnd
	c.updateMode(now, dt)
	if c.tracer != nil {
		c.tracer.Event(cca.CopaUpdated{
			RTTStanding: c.rttStanding(),
			RTTMin:      c.rttMin(),
			Velocity:    c.velocity,
			Direction:   c.direction.String(),
			InvDelta:    c.invDelta,
		})
	}
}

// updateMode enters competitive mode when the queue stays above the nearly
// empty threshold or grows much larger than our window.
// In competitive mode, 1/delta doubles per RTT until the first
// loss, then grows additively and shrinks on loss. Drain probes check whether the
// competitor left.
func (c *Sender) updateMode(now cca.Time, dt time.Duration) {
	if dt > 0 {
		sample := float64(c.ackedSinceCheck) / dt.Seconds()
		c.ackedSinceCheck = 0
		if c.deliveryRate == 0 {
			c.deliveryRate = sample
		}
		c.deliveryRate += copaDeliveryAlpha * (sample - c.deliveryRate)
		if !c.competitive && !c.slowStart {
			c.capacityMax.Add(now, time.Duration(c.deliveryRate))
		}
	}
	if c.competitive {
		switch {
		case c.lossSinceCheck:
			c.invDelta = max(c.invDelta*copaInvDeltaBeta, copaDefaultInvDelta)
			c.invDeltaSS = false
		case c.invDeltaSS && c.invDelta < copaMaxInvDeltaSS:
			c.invDelta = min(2*c.invDelta, copaMaxInvDeltaSS)
		default:
			c.invDelta += copaInvDeltaAI
		}
	}
	c.lossSinceCheck = false
	srtt := c.rttStats.SmoothedRTT()
	if srtt > 0 {
		r := float64(c.cwnd) / srtt.Seconds()
		if c.avgRate == 0 {
			c.avgRate = r
		}
		c.avgRate += copaRateAlpha * (r - c.avgRate)
	}
	if !c.hasModeSince {
		c.modeSince = now
		c.hasModeSince = true
	}
	if c.slowStart || c.probing {
		return
	}
	if !c.competitive {
		if c.foreignQueue() {
			c.foreignCount++
		} else {
			c.foreignCount = 0
		}
		if c.foreignCount >= copaForeignRTTs {
			c.enterCompetitiveMode(now, "foreign_queue")
			return
		}
	}
	// With large batches the queue is sampled only once per report.
	period := srtt
	if c.transit.spreadWindow {
		period = max(period, c.transit.reportInterval)
	}
	window := min(copaModeRTTs*period, copaMaxModeWindow)
	if now.Sub(c.modeSince) < window {
		return
	}
	if c.competitive {
		lastProbe := c.modeSince
		if c.hasLastProbe && c.lastProbe.After(lastProbe) {
			lastProbe = c.lastProbe
		}
		since := now.Sub(lastProbe)
		early := since >= max(copaMinProbeGap, c.probeInterval/2) && c.capacityEstimate() > 0 && c.deliveryRate >= copaAloneRate*c.capacityEstimate()
		if since >= c.probeInterval || early {
			c.startDrainProbe(now, early)
			return
		}
	}
	var floor time.Duration
	if !c.competitive {
		floor = time.Duration(copaEmptyPackets * float64(c.maxDatagramSize) / c.avgRate * float64(time.Second))
	}
	nearlyEmpty := c.nearlyEmpty(now, window, floor)
	switch {
	case !nearlyEmpty && !c.competitive && (!c.hasExited || now.Sub(c.exitTime) >= copaNoReentry):
		c.enterCompetitiveMode(now, "queue_not_empty")
	case nearlyEmpty && c.competitive:
		c.enterDefaultMode(now, "queue_empty")
	}
}

// capacityEstimate returns the maximum delivery rate in default mode over the last
// copaCapacityWindow, in bytes/s, or 0 if unknown. It doesn't expire in competitive mode.
func (c *Sender) capacityEstimate() float64 {
	if len(c.capacityMax.samples) == 0 {
		return 0
	}
	if c.competitive {
		return float64(c.capacityMax.samples[0].rtt)
	}
	return float64(c.capacityMax.Get(c.lastAckTime, copaCapacityWindow))
}

// foreignQueue reports whether the queue, estimated from the queueing delay and
// the capacity, is much larger than our window.
func (c *Sender) foreignQueue() bool {
	if c.capacityEstimate() == 0 {
		return false
	}
	dq := c.queueDelay()
	queue := dq.Seconds() * c.capacityEstimate()
	return queue > float64(copaForeignQueue*c.cwnd+copaEmptyPackets*c.maxDatagramSize)
}

func (c *Sender) enterCompetitiveMode(now cca.Time, trigger string) {
	c.competitiveMinRTT = c.rttMin()
	c.transit.competitiveMin = c.minTransit()
	c.transit.hasCompetitiveMin = c.transit.hasSample
	c.competitive = true
	c.invDeltaSS = true
	// a fair share of the queue is half of it
	if capacity := c.capacityEstimate(); capacity > 0 {
		queuePkts := c.queueDelay().Seconds() * capacity / float64(c.maxDatagramSize)
		c.invDelta = min(max(queuePkts/2, copaDefaultInvDelta), copaMaxInvDeltaSS)
		// start at half of the path's BDP including the queue
		c.cwnd = max(c.cwnd, int(capacity*c.loopTime(c.rttStanding()).Seconds()/2))
	}
	c.modeSince = now
	c.hasModeSince = true
	c.probeInterval = copaDrainInterval
	c.foreignCount = 0
	c.maybeTraceState(StateCompete, trigger)
}

func (c *Sender) startDrainProbe(now cca.Time, early bool) {
	c.probeStart = now
	c.probing = true
	c.probeSavedCwnd = c.cwnd
	c.probeStartStanding = c.rttStanding()
	c.probeMinRTT = 0
	c.probeUsesTransit = c.useTransitDelay()
	c.probeStartTransit = c.standingTransit()
	c.hasProbeMinTransit = false
	// without a competitor, this window drains the queue
	drain := copaProbeDrain * c.loopTime(c.rttMin()).Seconds() / c.loopTime(c.probeStartStanding).Seconds()
	c.cwnd = max(int(drain*float64(c.cwnd)), copaMinCwndPkts*c.maxDatagramSize)
	if early {
		c.maybeTraceState(StateDrainProbe, "probe_start_delivery_rate")
	} else {
		c.maybeTraceState(StateDrainProbe, "probe_start")
	}
}

// updateDrainProbe runs for every RTT sample during a drain probe. The first packet
// sent at least the probe start's queueing delay after the probe start decides:
// if the queue was nearly empty, the competitor left.
func (c *Sender) updateDrainProbe(sendTime, now cca.Time, rtt, transit time.Duration, hasTransit bool) {
	if sendTime.Before(c.probeStart) {
		return
	}
	if c.probeMinRTT == 0 || rtt < c.probeMinRTT {
		c.probeMinRTT = rtt
	}
	minRTT := c.rttMin()
	dq := c.probeStartStanding - minRTT
	probeDelay := c.probeMinRTT - minRTT
	if c.probeUsesTransit && hasTransit {
		if !c.hasProbeMinTransit || transit < c.probeMinTransit {
			c.probeMinTransit = transit
			c.hasProbeMinTransit = true
		}
		minTransit := c.minTransit()
		dq = c.probeStartTransit - minTransit
		probeDelay = c.probeMinTransit - minTransit
	}
	if sendTime.Sub(c.probeStart) < dq {
		return
	}
	rate := c.capacityEstimate()
	if rate == 0 {
		rate = c.avgRate
	}
	threshold := max(time.Duration(copaNearlyEmpty*float64(dq)), time.Duration(copaProbeEmptyPackets*float64(c.maxDatagramSize)/rate*float64(time.Second)))
	c.probing = false
	c.lastProbe = now
	c.hasLastProbe = true
	if probeDelay <= threshold {
		c.enterDefaultMode(now, "drain_probe")
		// the probe window already has no standing queue
		c.cwnd = max(c.cwnd, int(rate*c.loopTime(minRTT).Seconds()))
		return
	}
	c.cwnd = max(c.cwnd, c.probeSavedCwnd)
	c.probeInterval = min(2*c.probeInterval, copaMaxDrainInterval)
	c.maybeTraceState(StateCompete, "probe_failed")
}

// enterDefaultMode resets delta and shrinks the window by the standing queue.
func (c *Sender) enterDefaultMode(now cca.Time, trigger string) {
	capacity := c.capacityEstimate()
	c.competitive = false
	c.invDelta = copaDefaultInvDelta
	c.modeSince = now
	c.hasModeSince = true
	c.foreignCount = 0
	c.exitTime = now
	c.hasExited = true
	if capacity > 0 {
		// keep the estimate from before competitive mode for another window
		c.capacityMax.Add(now, time.Duration(capacity))
	}
	if standing := c.rttStanding(); standing > 0 {
		cwnd := float64(c.cwnd) * c.loopTime(c.rttMin()).Seconds() / c.loopTime(standing).Seconds()
		if capacity > 0 {
			// alone, the window doesn't need to exceed the current BDP
			cwnd = min(cwnd, capacity*c.loopTime(standing).Seconds())
		}
		c.cwnd = max(int(cwnd), copaMinCwndPkts*c.maxDatagramSize)
	}
	c.velocity = 1
	c.sameDirCount = 0
	c.maybeTraceState(StateDefault, trigger)
}

// nearlyEmpty reports whether the minimum RTT within window was within
// copaNearlyEmpty of the RTT range of that window, or floor, above the min RTT.
func (c *Sender) nearlyEmpty(now cca.Time, window, floor time.Duration) bool {
	minRTT := c.rttMin()
	recentMin := c.recentMin.Get(now, window)
	recentMax := c.recentMax.Get(now, window)
	if c.useTransitDelay() {
		minRTT = c.minTransit()
		recentMin = c.transit.recentMin.Get(now, window)
		recentMax = c.transit.recentMax.Get(now, window)
	}
	threshold := max(time.Duration(copaNearlyEmpty*float64(recentMax-minRTT)), floor)
	return recentMin-minRTT <= threshold
}

func (d copaDirection) String() string {
	switch d {
	case copaUp:
		return "up"
	case copaDown:
		return "down"
	}
	return "none"
}

// OnPacketLost reduces the window once per window of losses. In competitive
// mode, 1/delta is reduced at the next per-RTT update.
func (c *Sender) OnPacketLost(seq uint64, _ int) { c.onCongestionEvent(seq) }

func (c *Sender) OnECNCE(largestAcked uint64) { c.onCongestionEvent(largestAcked) }

func (c *Sender) onCongestionEvent(seq uint64) {
	if c.hasLargestSentAtDecrease && seq <= c.largestSentAtDecrease {
		return
	}
	c.largestSentAtDecrease, c.hasLargestSentAtDecrease = c.largestSent, c.hasLargestSent
	c.lossSinceCheck = true
	beta := copaLossBeta
	if c.competitive {
		beta = copaInvDeltaBeta
	}
	c.cwnd = max(int(beta*float64(c.cwnd)), copaMinCwndPkts*c.maxDatagramSize)
	c.velocity = 1
	c.sameDirCount = 0
	if c.slowStart {
		c.exitSlowStart()
		c.maybeTraceState(StateDefault, "loss")
	}
}

func (c *Sender) OnSpuriousLoss(uint64) {}

func (c *Sender) SetMaxDatagramSize(s int) {
	c.maxDatagramSize = s
	c.cwnd = max(c.cwnd, copaMinCwndPkts*s)
	c.pacer.SetMaxDatagramSize(s)
}

// PacingRate returns copaAppRateFactor * cwnd / loopTime(min(srtt,
// 2 * RTTstanding)), the rate an application should send at.
func (c *Sender) PacingRate() uint64 {
	rtt := c.rttStats.SmoothedRTT()
	if standing := c.rttStanding(); standing > 0 {
		rtt = min(rtt, 2*standing)
	}
	if rtt == 0 {
		rtt = cca.DefaultInitialRTT
	}
	return uint64(copaAppRateFactor * float64(pacer.BandwidthFromDelta(c.cwnd, c.loopTime(rtt))/pacer.BitsPerSecond))
}

func (c *Sender) maybeTraceState(s, trigger string) {
	if c.tracer == nil || s == c.lastState {
		return
	}
	c.tracer.Event(cca.StateUpdated{Old: c.lastState, New: s, Trigger: trigger})
	c.lastState = s
}
