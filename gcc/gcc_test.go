package gcc

import (
	"math"
	"testing"
	"time"

	"github.com/mengelbart/cca"
	"github.com/mengelbart/cca/rtt"
)

// negative, as with synctest
const testStart = cca.Time(-time.Hour)

func newTestSender() (*Sender, *rtt.Estimator) {
	est := rtt.NewEstimator()
	return New(cca.Config{RTT: est, MaxDatagramSize: 1200}), est
}

// drive sends one 1200 byte packet every interval for the given duration.
// rttOf maps the send offset to the RTT sample of that packet.
func drive(c *Sender, est *rtt.Estimator, start cca.Time, seq *uint64, d, interval time.Duration, rttOf func(time.Duration) time.Duration, offset time.Duration) {
	for t := time.Duration(0); t < d; t += interval {
		sendTime := start.Add(offset + t)
		r := rttOf(offset + t)
		c.OnPacketSent(sendTime, *seq, 1200, true)
		est.UpdateRTT(r, 0)
		c.OnRTTSample(sendTime, sendTime.Add(r), r)
		c.OnPacketAcked(cca.AckedPacket{Seq: *seq, Size: 1200, SentAt: sendTime}, 0)
		*seq++
	}
}

func stable(time.Duration) time.Duration { return 40 * time.Millisecond }

func TestIncreasesWithStableDelay(t *testing.T) {
	c, est := newTestSender()
	var seq uint64
	initial := c.PacingRate()
	// 2 Mbit/s of acked traffic
	drive(c, est, testStart, &seq, 3*time.Second, 4800*time.Microsecond, stable, 0)
	eq(t, usageNormal, c.trendline.Usage())
	greater(t, float64(c.PacingRate()), float64(initial))
}

func TestDecreasesOnGrowingDelay(t *testing.T) {
	c, est := newTestSender()
	var seq uint64
	interval := 9600 * time.Microsecond // 1 Mbit/s
	drive(c, est, testStart, &seq, 2*time.Second, interval, stable, 0)
	before := c.PacingRate()
	// queue builds up by 100 ms per second
	drive(c, est, testStart, &seq, time.Second, interval, func(t time.Duration) time.Duration {
		return 40*time.Millisecond + (t-2*time.Second)/10
	}, 2*time.Second)
	less(t, float64(c.PacingRate()), float64(before))
	less(t, float64(c.PacingRate()), 1_000_000)
}

// driveTS sends one 1200 byte packet every interval for the given duration and
// acks each with RTT sample rtt and a receive timestamp send time + owdOf(t) in
// a receiver clock offset by an hour.
func driveTS(c *Sender, est *rtt.Estimator, start cca.Time, seq *uint64, d, interval, rtt time.Duration, owdOf func(time.Duration) time.Duration, offset time.Duration) {
	for t := time.Duration(0); t < d; t += interval {
		sendTime := start.Add(offset + t)
		c.OnPacketSent(sendTime, *seq, 1200, true)
		est.UpdateRTT(rtt, 0)
		c.OnRTTSample(sendTime, sendTime.Add(rtt), rtt)
		arrival := sendTime.Add(time.Hour + owdOf(offset+t))
		c.OnPacketAcked(cca.AckedPacket{Seq: *seq, Size: 1200, SentAt: sendTime, Arrival: arrival}, 0)
		*seq++
	}
}

func TestReceiveTimestampsDriveTrendline(t *testing.T) {
	c, est := newTestSender()
	var seq uint64
	interval := 9600 * time.Microsecond // 1 Mbit/s
	stableOWD := func(time.Duration) time.Duration { return 20 * time.Millisecond }
	driveTS(c, est, testStart, &seq, 2*time.Second, interval, 40*time.Millisecond, stableOWD, 0)
	eq(t, true, c.useArrival)
	eq(t, usageNormal, c.trendline.Usage())
	before := c.PacingRate()
	// the one-way delay grows by 100 ms per second while RTT samples stay flat
	driveTS(c, est, testStart, &seq, time.Second, interval, 40*time.Millisecond, func(t time.Duration) time.Duration {
		return 20*time.Millisecond + (t-2*time.Second)/10
	}, 2*time.Second)
	less(t, float64(c.PacingRate()), float64(before))
}

func TestReceiveTimestampsIgnoreRTT(t *testing.T) {
	c, est := newTestSender()
	var seq uint64
	interval := 9600 * time.Microsecond
	stableOWD := func(time.Duration) time.Duration { return 20 * time.Millisecond }
	driveTS(c, est, testStart, &seq, 2*time.Second, interval, 40*time.Millisecond, stableOWD, 0)
	// RTT samples grow by 100 ms per second, receive timestamps don't
	for d := 2 * time.Second; d < 3*time.Second; d += interval {
		driveTS(c, est, testStart, &seq, interval, interval, 40*time.Millisecond+(d-2*time.Second)/10, stableOWD, d)
		if c.trendline.Usage() == usageOverusing {
			t.Fatalf("overuse at %v", d)
		}
	}
}

func TestZeroArrivalKeepsRTTMode(t *testing.T) {
	c, est := newTestSender()
	var seq uint64
	drive(c, est, testStart, &seq, time.Second, 4800*time.Microsecond, stable, 0)
	eq(t, false, c.useArrival)
}

func TestLossReducesRate(t *testing.T) {
	c, est := newTestSender()
	var seq uint64
	interval := 9600 * time.Microsecond
	drive(c, est, testStart, &seq, time.Second, interval, stable, 0)
	before := c.PacingRate()
	for range 30 {
		c.OnPacketLost(seq, 1200)
	}
	drive(c, est, testStart, &seq, 200*time.Millisecond, interval, stable, time.Second)
	less(t, float64(c.PacingRate()), float64(before))
}

func TestMultiplicativeIncreaseRamp(t *testing.T) {
	c, _ := newTestSender()
	inDelta(t, 0.08, c.multiplicativeIncrease(0), 1e-9)
	inDelta(t, 0.16, c.multiplicativeIncrease(time.Second), 1e-9)
	inDelta(t, gccMaxMultiplicativeInc, c.multiplicativeIncrease(10*time.Second), 1e-9)
}

func TestRecoversAfterCapacityIncrease(t *testing.T) {
	c, est := newTestSender()
	var seq uint64
	interval := 9600 * time.Microsecond
	drive(c, est, testStart, &seq, 2*time.Second, interval, stable, 0)
	drive(c, est, testStart, &seq, time.Second, interval, func(t time.Duration) time.Duration {
		return 40*time.Millisecond + (t-2*time.Second)/10
	}, 2*time.Second)
	if c.capacityAvg < 0 {
		t.Fatal("expected a capacity estimate")
	}
	low := c.PacingRate()
	// app sends at the target rate, delay is stable again
	offset := 3 * time.Second
	for range 50 {
		iv := time.Duration(float64(time.Second) * 1200 * 8 / float64(c.PacingRate()))
		drive(c, est, testStart, &seq, 100*time.Millisecond, iv, stable, offset)
		offset += 100 * time.Millisecond
	}
	less(t, c.capacityAvg, 0)
	greater(t, float64(c.PacingRate()), float64(2*low))
}

func TestIgnoresLossesBeforeDecrease(t *testing.T) {
	c, est := newTestSender()
	var seq uint64
	interval := 9600 * time.Microsecond
	drive(c, est, testStart, &seq, time.Second, interval, stable, 0)
	for i := range 30 {
		c.OnPacketLost(seq-1-uint64(i), 1200)
	}
	drive(c, est, testStart, &seq, 200*time.Millisecond, interval, stable, time.Second)
	afterFirst := c.PacingRate()
	// more losses of packets sent before the decrease
	for i := range 30 {
		c.OnPacketLost(uint64(80+i), 1200)
	}
	drive(c, est, testStart, &seq, 300*time.Millisecond, interval, stable, 1200*time.Millisecond)
	if c.PacingRate() < afterFirst {
		t.Fatalf("rate dropped from %d to %d", afterFirst, c.PacingRate())
	}
}

func TestDetectsModerateOveruseQuickly(t *testing.T) {
	c, est := newTestSender()
	var seq uint64
	interval := 7680 * time.Microsecond // 1.25 Mbit/s
	drive(c, est, testStart, &seq, 2*time.Second, interval, stable, 0)
	eq(t, false, c.hasDecrease)
	// 5% overload: queue grows by 50 ms per second
	drive(c, est, testStart, &seq, 250*time.Millisecond, interval, func(t time.Duration) time.Duration {
		return 40*time.Millisecond + (t-2*time.Second)/20
	}, 2*time.Second)
	eq(t, true, c.hasDecrease)
}

func TestBacklogSendRateBounded(t *testing.T) {
	c, _ := newTestSender()
	target := c.PacingRate()
	now := testStart
	var sent int
	var seq uint64
	for now.Sub(testStart) < time.Second {
		if c.HasPacingBudget(now) {
			c.OnPacketSent(now, seq, 1200, true)
			seq++
			sent += 1200
			continue
		}
		next, ok := c.TimeUntilSend()
		if !ok || !next.After(now) {
			t.Fatalf("no pacing delay: %v, %v", next, ok)
		}
		if now.Sub(testStart) >= 2*gccBacklogMinDuration {
			eq(t, gccRateBucketFactor, c.sendScale(now))
		}
		now = next
	}
	bucket := int(float64(target) / 8 * gccRateBucket.Seconds())
	inDelta(t, gccRateBucketFactor*float64(target)/8, float64(sent-bucket), 2*1200)
	eq(t, 1.0, c.sendScale(now.Add(2*gccBacklogGrace)))
}

// ACK-only packets are sent without pacing, so their rate can exceed the target.
func TestAckOnlyPacketsDoNotBlockSending(t *testing.T) {
	c, _ := newTestSender()
	c.delayRate = gccMinRate
	now := testStart
	// 116 kbit/s of ACKs at a target rate of 50 kbit/s
	for seq := range uint64(5000) {
		c.OnPacketSent(now, seq, 29, false)
		now = now.Add(2 * time.Millisecond)
	}
	ready := now
	if at, ok := c.TimeUntilSend(); ok && at.After(now) {
		ready = at
	}
	// the pacer may still wait for a packet's worth of budget
	less(t, ready.Sub(now).Seconds(), 0.1)
	eq(t, true, c.HasPacingBudget(ready))
}

func TestBacklogDetectedWithLateWakeups(t *testing.T) {
	c, _ := newTestSender()
	now := testStart
	var seq uint64
	for now.Sub(testStart) < time.Second {
		if c.HasPacingBudget(now) {
			c.OnPacketSent(now, seq, 1200, true)
			seq++
			continue
		}
		if now.Sub(testStart) >= 2*gccBacklogMinDuration {
			eq(t, gccRateBucketFactor, c.sendScale(now))
		}
		next, _ := c.TimeUntilSend()
		now = next.Add(5 * time.Millisecond)
	}
}

func TestBacklogDetectedDuringOneLongWait(t *testing.T) {
	c, _ := newTestSender()
	c.delayRate = gccMinRate
	for seq := range uint64(3) {
		c.OnPacketSent(testStart, seq, 1200, true)
	}
	if c.HasPacingBudget(testStart) {
		t.Fatal("rate bucket not exhausted")
	}
	eq(t, gccRateBucketFactor, c.sendScale(testStart.Add(gccBacklogMinDuration)))
}

func TestFrameBurstsDoNotCountAsBacklog(t *testing.T) {
	c, _ := newTestSender()
	var seq uint64
	for frame := range 6 {
		now := testStart.Add(time.Duration(frame) * 75 * time.Millisecond)
		for range 8 {
			for !c.HasPacingBudget(now) {
				eq(t, 1.0, c.sendScale(now))
				next, ok := c.TimeUntilSend()
				if !ok || !next.After(now) {
					t.Fatalf("no pacing delay: %v, %v", next, ok)
				}
				now = next
			}
			c.OnPacketSent(now, seq, 1200, true)
			seq++
		}
	}
	if !c.hasBucketLimit {
		t.Fatal("frame bursts never exhausted the rate bucket")
	}
}

func TestPacingInvariant(t *testing.T) {
	// synctest bubbles use negative monotonic times
	for _, start := range []cca.Time{cca.Time(time.Hour), cca.Time(-849992393932216677)} {
		c, _ := newTestSender()
		now := start
		var seq uint64
		for range 1000 {
			if c.HasPacingBudget(now) {
				c.OnPacketSent(now, seq, 1200, true)
				seq++
				continue
			}
			next, ok := c.TimeUntilSend()
			if !ok || !next.After(now) {
				t.Fatalf("no pacing delay: %v, %v", next, ok)
			}
			now = next
			if !c.HasPacingBudget(now) {
				t.Fatal("no budget at the pacing deadline")
			}
		}
	}
}

func TestStandingQueue(t *testing.T) {
	c, est := newTestSender()
	var seq uint64
	interval := 9600 * time.Microsecond
	drive(c, est, testStart, &seq, time.Second, interval, stable, 0)
	eq(t, false, c.hasDecrease)
	before := c.PacingRate()
	// full buffer: RTT is high but flat, so the trendline sees no gradient
	drive(c, est, testStart, &seq, 500*time.Millisecond, interval, func(time.Duration) time.Duration { return 100 * time.Millisecond }, time.Second)
	eq(t, usageNormal, c.trendline.Usage())
	eq(t, true, c.hasDecrease)
	less(t, float64(c.PacingRate()), float64(before))
	// a queue below the threshold isn't a standing queue
	c2, est2 := newTestSender()
	seq = 0
	drive(c2, est2, testStart, &seq, time.Second, interval, stable, 0)
	drive(c2, est2, testStart, &seq, 500*time.Millisecond, interval, func(time.Duration) time.Duration { return 60 * time.Millisecond }, time.Second)
	eq(t, false, c2.standingQueue())
}

// driveLink sends 1200 byte packets at the sender's target rate through a FIFO
// bottleneck with the given rate and base RTT, and feeds the RTT samples back.
func driveLink(c *Sender, est *rtt.Estimator, start cca.Time, d time.Duration, link func(time.Duration) uint64, baseRTT time.Duration) {
	var seq uint64
	var lastDeparture time.Duration
	for t := time.Duration(0); t < d; {
		serialization := time.Duration(1200 * 8 * uint64(time.Second) / link(t))
		departure := max(t, lastDeparture) + serialization
		lastDeparture = departure
		r := departure - t + baseRTT
		sendTime := start.Add(t)
		c.OnPacketSent(sendTime, seq, 1200, true)
		est.UpdateRTT(r, 0)
		c.OnRTTSample(sendTime, sendTime.Add(r), r)
		c.OnPacketAcked(cca.AckedPacket{Seq: seq, Size: 1200, SentAt: sendTime}, 0)
		seq++
		t += time.Duration(1200 * 8 * uint64(time.Second) / c.PacingRate())
	}
}

func TestKeepsCapacityEstimateWhileLinkLimited(t *testing.T) {
	c, est := newTestSender()
	driveLink(c, est, testStart, 8*time.Second, func(time.Duration) uint64 { return 1_000_000 }, 40*time.Millisecond)
	eq(t, true, c.hasDecrease)
	if c.capacityAvg < 0 {
		t.Fatal("expected a capacity estimate")
	}
	inDelta(t, 1000, c.capacityAvg, 150)
}

func TestLinkStepUp(t *testing.T) {
	c, est := newTestSender()
	link := func(t time.Duration) uint64 {
		if t < 5*time.Second {
			return 625_000
		}
		return 1_250_000
	}
	driveLink(c, est, testStart, 9*time.Second, link, 40*time.Millisecond)
	// within 4 s of the step up, the rate recovers to at least 75% of the new capacity
	greater(t, float64(c.PacingRate()), 937_500)
}

func TestCapacityEstimateFollowsStepDown(t *testing.T) {
	c, est := newTestSender()
	link := func(t time.Duration) uint64 {
		if t < 5*time.Second {
			return 1_250_000
		}
		return 625_000
	}
	driveLink(c, est, testStart, 8*time.Second, link, 40*time.Millisecond)
	inDelta(t, 625, c.capacityAvg, 60)
}

func eq[T comparable](t *testing.T, want, got T) {
	t.Helper()
	if want != got {
		t.Fatalf("want %v, got %v", want, got)
	}
}

func inDelta(t *testing.T, want, got, delta float64) {
	t.Helper()
	if math.Abs(want-got) > delta {
		t.Fatalf("want %v ± %v, got %v", want, delta, got)
	}
}
