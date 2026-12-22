package gcc

import (
	"time"

	"github.com/mengelbart/cca"
	"github.com/mengelbart/cca/pacer"
)

// drainTest is a short reduction of the send rate below the acked rate during a
// standing queue. If the flow is alone on the link, the acked rate is the link
// capacity and the queue drains at a known rate. Other flows slow the drain
// down, or speed it up when they reduce their own rate.
type drainTest struct {
	running  bool
	start    cca.Time
	capacity float64         // delivery rate (kbit/s) at the start
	rate     pacer.Bandwidth // target rate during the test
	prevRate pacer.Bandwidth // target rate before the test
	minTime  time.Duration   // time from the first sample until the drain is rated

	// Queueing delay and send time of the first sample sent during the test.
	hasRef   bool
	refDelay time.Duration
	refTime  cca.Time
	// Send time of the first sample that found the queue drained before the
	// drain could be rated.
	emptySince cca.Time
	hasEmpty   bool

	end    cca.Time // end of the last test
	hasEnd bool
	// Tests that found a foreign queue since the last one that found an own queue.
	foreign int
}

// drainedDelay returns the queueing delay below which the queue counts as
// drained. The base RTT may predate a capacity drop and lack the longer
// serialization time of a packet at kbps.
func (c *Sender) drainedDelay(kbps float64) time.Duration {
	return gccEmptyQueue + c.packetTime(kbps)
}

// packetTime returns the serialization time of a full packet at kbps.
func (c *Sender) packetTime(kbps float64) time.Duration {
	return time.Duration(float64(c.maxDatagramSize*8) / kbps * float64(time.Millisecond))
}

// drainTestMin returns the time after which the drain of a test starting now can
// be rated. The expected drain has to exceed the jitter of a few packets, and
// the packets in flight hold back or clock the send rate for about one RTT.
func (c *Sender) drainTestMin(kbps float64) time.Duration {
	return max(gccDrainTestMin, c.rttStats.SmoothedRTT(), time.Duration(gccDrainTestMinPackets*float64(c.packetTime(kbps))/(1-gccDrainTestFactor)))
}

func (c *Sender) canStartDrainTest(now cca.Time, delivered pacer.Bandwidth) bool {
	if now.Sub(c.queueSince) < gccForeignQueueMin {
		return false
	}
	// A shorter queue can't be told from a drained one.
	kbps := float64(delivered) / 1000
	minDelay := max(gccDrainTestMinDelay, c.drainedDelay(kbps)+c.packetTime(kbps))
	if delay, ok := c.queueDelay(); !ok || delay <= minDelay {
		return false
	}
	interval := gccDrainTestInterval << min(c.drainTest.foreign, gccDrainTestMaxBackoff)
	return !c.drainTest.hasEnd || now.Sub(c.drainTest.end) >= interval
}

func (c *Sender) startDrainTest(now cca.Time, delivered pacer.Bandwidth) {
	// a backlog is sent at up to gccRateBucketFactor times the target
	rate := min(c.delayRate, pacer.Bandwidth(gccDrainTestFactor*float64(delivered)/gccRateBucketFactor))
	c.drainTest = drainTest{
		running:  true,
		start:    now,
		capacity: float64(delivered) / 1000,
		rate:     rate,
		prevRate: c.delayRate,
		minTime:  c.drainTestMin(float64(delivered) / 1000),
		foreign:  c.drainTest.foreign,
	}
	c.delayRate = max(rate, gccMinRate)
	c.maybeTraceState(StateDecrease, "drain_test")
}

// updateDrainTest ends the running test once the queue drained or its drain
// falls behind the one expected without other flows.
func (c *Sender) updateDrainTest(now cca.Time) {
	t := &c.drainTest
	delay, ok := c.queueDelay()
	if !ok || !c.lastSampleSend.After(t.start) {
		return
	}
	if !t.hasRef {
		t.hasRef, t.refDelay, t.refTime = true, delay, c.lastSampleSend
		return
	}
	elapsed := c.lastSampleSend.Sub(t.refTime)
	expected := (1 - gccDrainTestFactor) * float64(elapsed)
	drained := float64(t.refDelay - delay)
	drainedDelay := c.drainedDelay(t.capacity)
	// The queueing delay changes in steps of a packet.
	packetTime := c.packetTime(t.capacity)
	minDrained := gccDrainTestLow*expected - float64(packetTime)

	switch {
	case t.hasEmpty:
		// Other flows refill the queue, the own rate is too low to.
		if delay > drainedDelay+packetTime {
			c.endDrainTest(now, DrainTestForeignQueue, delay, elapsed)
		} else if c.lastSampleSend.Sub(t.emptySince) >= gccDrainTestHold {
			c.endDrainTest(now, DrainTestOwnQueue, delay, elapsed)
		}
	case delay <= drainedDelay && elapsed < t.minTime:
		t.hasEmpty, t.emptySince = true, c.lastSampleSend
	case delay <= drainedDelay && drained > gccDrainTestHigh*expected:
		c.endDrainTest(now, DrainTestInconclusive, delay, elapsed)
	case delay <= drainedDelay:
		c.endDrainTest(now, DrainTestOwnQueue, delay, elapsed)
	case elapsed >= t.minTime && drained < minDrained:
		c.endDrainTest(now, DrainTestForeignQueue, delay, elapsed)
	}
}

func (c *Sender) endDrainTest(now cca.Time, result string, delay, elapsed time.Duration) {
	t := &c.drainTest
	t.running = false
	t.end, t.hasEnd = now, true
	switch result {
	case DrainTestOwnQueue:
		t.foreign = 0
	case DrainTestForeignQueue:
		t.foreign++
	}
	if result == DrainTestOwnQueue {
		c.adoptDroppedCapacity(now, t.capacity, delay)
	} else {
		if !c.hasDecrease || !c.lastDecrease.After(t.start) {
			// no loss-based cut during the test
			c.delayRate = max(c.delayRate, t.prevRate)
		}
		c.state = rcHold
	}
	if c.tracer != nil {
		c.tracer.Event(cca.GCCDrainTestFinished{
			Result:          result,
			CapacityKbps:    t.capacity,
			StartQueueDelay: t.refDelay,
			EndQueueDelay:   delay,
			Duration:        elapsed,
		})
	}
}

// adoptDroppedCapacity replaces the capacity estimates and the base RTT from
// before a capacity drop. delay is the queueing delay left after the drain.
func (c *Sender) adoptDroppedCapacity(now cca.Time, kbps float64, delay time.Duration) {
	c.capacityAvg, c.capacityVar, c.capacityQueued = kbps, 0.4, false
	c.refCapacity = kbps
	c.queueRefCapacity, c.recoverCapacity, c.probeBase = -1, -1, -1
	c.queueFloorHit = false
	c.hasDrainRef = false
	c.minRTTs = append(c.minRTTs[:0], rttSample{t: now, rtt: c.baseRTT() + delay})
	c.delayRate = max(pacer.Bandwidth(gccBeta*kbps*1000), gccMinRate)
	c.state = rcIncrease
	c.onDecrease(now)
}
