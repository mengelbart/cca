package sim

import (
	"time"

	"github.com/mengelbart/cca"
	"github.com/mengelbart/cca/pacer"
)

// Port of quic-go's NewReno sender with hybrid slow start, used as cross traffic.

const (
	renoMaxBurstPackets        = 3
	renoBeta                   = 0.7
	renoMinCwndPackets         = 2
	renoInitialCwndPackets     = 32
	renoMaxCwndPackets         = 10000
	renoMaxByteCount           = 1<<62 - 1
	invalidPacketNumber        = -1
	renoTimerGranularity       = time.Millisecond
	hybridStartLowWindow       = 16
	hybridStartMinSamples      = 8
	hybridStartDelayFactorExp  = 3
	hybridStartDelayMinThresUs = int64(4000)
	hybridStartDelayMaxThresUs = int64(16000)
)

type latestRTTStats interface {
	cca.RTTStats
	LatestRTT() time.Duration
}

type renoUndoState struct {
	congestionWindow         int
	slowStartThreshold       int
	bytesAcked               int
	largestSentAtLastCutback int64
	numCongestionEvents      uint64
}

func (s *renoUndoState) IsActive() bool { return s.numCongestionEvents > 0 }

// Reno is quic-go's NewReno sender.
type Reno struct {
	hybridSlowStart hybridSlowStart
	rttStats        latestRTTStats
	pacer           *pacer.Pacer

	largestSent              int64
	largestAcked             int64
	largestSentAtLastCutback int64

	congestionWindow   int
	slowStartThreshold int
	bytesAcked         int
	undoState          renoUndoState
	maxDatagramSize    int
}

var _ cca.Controller = &Reno{}

// NewReno returns a Reno sender. cfg.RTT must provide LatestRTT.
func NewReno(cfg cca.Config) cca.Controller {
	return &Reno{
		rttStats:                 cfg.RTT.(latestRTTStats),
		largestSent:              invalidPacketNumber,
		largestAcked:             invalidPacketNumber,
		largestSentAtLastCutback: invalidPacketNumber,
		congestionWindow:         renoInitialCwndPackets * cfg.MaxDatagramSize,
		slowStartThreshold:       renoMaxByteCount,
		pacer:                    pacer.New(cfg.MaxDatagramSize),
		maxDatagramSize:          cfg.MaxDatagramSize,
	}
}

func (c *Reno) TimeUntilSend() (cca.Time, bool) { return c.pacer.TimeUntilSend(c.pacingRate()) }

func (c *Reno) HasPacingBudget(now cca.Time) bool {
	return c.pacer.Budget(now, c.pacingRate()) >= c.maxDatagramSize
}

func (c *Reno) maxCongestionWindow() int { return c.maxDatagramSize * renoMaxCwndPackets }
func (c *Reno) minCongestionWindow() int { return c.maxDatagramSize * renoMinCwndPackets }

func (c *Reno) OnPacketSent(sentTime cca.Time, seq uint64, size int, inFlight bool) {
	c.pacer.SentPacket(sentTime, size, c.pacingRate())
	if !inFlight {
		return
	}
	c.largestSent = int64(seq)
	c.hybridSlowStart.OnPacketSent(int64(seq))
}

func (c *Reno) CanSend(bytesInFlight int) bool { return bytesInFlight < c.congestionWindow }

func (c *Reno) inRecovery() bool {
	return c.largestAcked != invalidPacketNumber && c.largestAcked <= c.largestSentAtLastCutback
}

func (c *Reno) inSlowStart() bool { return c.congestionWindow < c.slowStartThreshold }

func (c *Reno) CongestionWindow() int { return c.congestionWindow }

// MaybeExitSlowStart is called after OnRTTSample.
func (c *Reno) MaybeExitSlowStart() {
	if c.inSlowStart() &&
		c.hybridSlowStart.ShouldExitSlowStart(c.rttStats.LatestRTT(), c.rttStats.MinRTT(), c.congestionWindow/c.maxDatagramSize) {
		c.slowStartThreshold = c.congestionWindow
	}
}

func (c *Reno) OnPacketAcked(p cca.AckedPacket, priorInFlight int) {
	pn := int64(p.Seq)
	c.largestAcked = max(pn, c.largestAcked)
	if c.inRecovery() {
		return
	}
	c.maybeIncreaseCwnd(p.Size, priorInFlight)
	if c.inSlowStart() {
		c.hybridSlowStart.OnPacketAcked(pn)
	}
}

func (c *Reno) OnPacketLost(seq uint64, _ int) { c.onCongestionEvent(int64(seq)) }

func (c *Reno) OnECNCE(largestAcked uint64) { c.onCongestionEvent(int64(largestAcked)) }

func (c *Reno) onCongestionEvent(pn int64) {
	if pn <= c.largestSentAtLastCutback {
		if c.undoState.IsActive() && pn > c.undoState.largestSentAtLastCutback {
			c.undoState.numCongestionEvents++
		}
		return
	}
	c.undoState = renoUndoState{
		congestionWindow:         c.congestionWindow,
		slowStartThreshold:       c.slowStartThreshold,
		bytesAcked:               c.bytesAcked,
		largestSentAtLastCutback: c.largestSentAtLastCutback,
		numCongestionEvents:      1,
	}
	c.congestionWindow = max(int(float64(c.congestionWindow)*renoBeta), c.minCongestionWindow())
	c.slowStartThreshold = c.congestionWindow
	c.largestSentAtLastCutback = c.largestSent
	c.bytesAcked = 0
}

func (c *Reno) OnSpuriousLoss(seq uint64) {
	pn := int64(seq)
	if !c.undoState.IsActive() {
		return
	}
	if pn <= c.undoState.largestSentAtLastCutback || pn > c.largestSentAtLastCutback {
		return
	}
	c.undoState.numCongestionEvents--
	if c.undoState.numCongestionEvents > 0 {
		return
	}
	state := c.undoState
	c.undoState = renoUndoState{}
	if c.congestionWindow > state.congestionWindow {
		return
	}
	c.congestionWindow = state.congestionWindow
	c.slowStartThreshold = state.slowStartThreshold
	c.bytesAcked = state.bytesAcked
	c.largestSentAtLastCutback = state.largestSentAtLastCutback
}

func (c *Reno) maybeIncreaseCwnd(ackedBytes, priorInFlight int) {
	if !c.isCwndLimited(priorInFlight) {
		return
	}
	if c.congestionWindow >= c.maxCongestionWindow() {
		return
	}
	if c.inSlowStart() {
		c.congestionWindow += ackedBytes
		return
	}
	c.bytesAcked += ackedBytes
	if c.bytesAcked >= c.congestionWindow {
		c.bytesAcked -= c.congestionWindow
		c.congestionWindow += c.maxDatagramSize
	}
}

func (c *Reno) isCwndLimited(bytesInFlight int) bool {
	if bytesInFlight >= c.congestionWindow {
		return true
	}
	availableBytes := c.congestionWindow - bytesInFlight
	slowStartLimited := c.inSlowStart() && bytesInFlight > c.congestionWindow/2
	return slowStartLimited || availableBytes <= renoMaxBurstPackets*c.maxDatagramSize
}

func (c *Reno) bandwidthEstimate() pacer.Bandwidth {
	srtt := c.rttStats.SmoothedRTT()
	if srtt == 0 {
		srtt = renoTimerGranularity
	}
	return pacer.BandwidthFromDelta(c.congestionWindow, srtt)
}

func (c *Reno) pacingRate() pacer.Bandwidth {
	if c.inSlowStart() {
		return 2 * c.bandwidthEstimate()
	}
	return c.bandwidthEstimate() * 5 / 4
}

func (c *Reno) OnRTTSample(cca.Time, cca.Time, time.Duration) {}

func (c *Reno) PacingRate() uint64 {
	if c.rttStats.SmoothedRTT() == 0 {
		return 0
	}
	return uint64(c.pacingRate() / pacer.BitsPerSecond)
}

func (c *Reno) SetMaxDatagramSize(s int) {
	cwndIsMinCwnd := c.congestionWindow == c.minCongestionWindow()
	c.maxDatagramSize = s
	if cwndIsMinCwnd {
		c.congestionWindow = c.minCongestionWindow()
	}
	c.pacer.SetMaxDatagramSize(s)
}

type hybridSlowStart struct {
	endPacketNumber      int64
	lastSentPacketNumber int64
	started              bool
	currentMinRTT        time.Duration
	rttSampleCount       uint32
	hystartFound         bool
}

func (s *hybridSlowStart) startReceiveRound(lastSent int64) {
	s.endPacketNumber = lastSent
	s.currentMinRTT = 0
	s.rttSampleCount = 0
	s.started = true
}

func (s *hybridSlowStart) isEndOfRound(ack int64) bool { return s.endPacketNumber < ack }

func (s *hybridSlowStart) ShouldExitSlowStart(latestRTT, minRTT time.Duration, congestionWindow int) bool {
	if !s.started {
		s.startReceiveRound(s.lastSentPacketNumber)
	}
	if s.hystartFound {
		return true
	}
	s.rttSampleCount++
	if s.rttSampleCount <= hybridStartMinSamples {
		if s.currentMinRTT == 0 || s.currentMinRTT > latestRTT {
			s.currentMinRTT = latestRTT
		}
	}
	if s.rttSampleCount == hybridStartMinSamples {
		thresUs := int64(minRTT / time.Microsecond >> hybridStartDelayFactorExp)
		thresUs = min(thresUs, hybridStartDelayMaxThresUs)
		thres := time.Duration(max(thresUs, hybridStartDelayMinThresUs)) * time.Microsecond
		if s.currentMinRTT > minRTT+thres {
			s.hystartFound = true
		}
	}
	return congestionWindow >= hybridStartLowWindow && s.hystartFound
}

func (s *hybridSlowStart) OnPacketSent(pn int64) { s.lastSentPacketNumber = pn }

func (s *hybridSlowStart) OnPacketAcked(pn int64) {
	if s.isEndOfRound(pn) {
		s.started = false
	}
}
