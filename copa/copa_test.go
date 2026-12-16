package copa

import (
	"testing"
	"time"

	"github.com/mengelbart/cca"
	"github.com/mengelbart/cca/pacer"
	"github.com/mengelbart/cca/rtpcc"
	"github.com/mengelbart/cca/rtt"
)

func TestWindowedMin(t *testing.T) {
	var w windowedMin
	now := cca.Time(-time.Hour)
	w.Add(now, 50*time.Millisecond)
	w.Add(now.Add(10*time.Millisecond), 40*time.Millisecond)
	w.Add(now.Add(20*time.Millisecond), 60*time.Millisecond)
	for _, c := range []struct {
		at, window, want time.Duration
	}{
		{20 * time.Millisecond, time.Second, 40 * time.Millisecond},
		{40 * time.Millisecond, 25 * time.Millisecond, 60 * time.Millisecond},
		// the latest sample is kept
		{time.Second, 25 * time.Millisecond, 60 * time.Millisecond},
	} {
		if got := w.Get(now.Add(c.at), c.window); got != c.want {
			t.Fatalf("Get(+%v, %v): want %v, got %v", c.at, c.window, c.want, got)
		}
	}
}

func TestBatchedFeedbackQueueDelay(t *testing.T) {
	const ms = time.Millisecond
	for _, tc := range []struct {
		name        string
		baseRTT     time.Duration
		wantTransit bool
	}{
		{name: "short RTT", baseRTT: 5 * ms, wantTransit: true},
		{name: "longer RTT", baseRTT: 40 * ms},
	} {
		t.Run(tc.name, func(t *testing.T) {
			estimator := rtt.NewEstimator()
			c := New(cca.Config{RTT: estimator, MaxDatagramSize: 1200})
			c.cwnd = 12 * 1200
			sample := func(ackTime cca.Time, rtt, transit time.Duration) {
				sentAt := ackTime.Add(-rtt)
				estimator.UpdateRTT(rtt, 0)
				c.OnRTTSampleWithArrival(sentAt, ackTime, rtt, sentAt.Add(-time.Hour+transit))
			}
			sample(cca.Time(100*ms), tc.baseRTT, tc.baseRTT)
			sample(cca.Time(200*ms), tc.baseRTT+70*ms, tc.baseRTT)
			if got := c.useTransitDelay(); got != tc.wantTransit {
				t.Fatalf("use transit delay = %t, want %t", got, tc.wantTransit)
			}
			if got := c.targetExceeded(); got == tc.wantTransit {
				t.Fatalf("target exceeded with feedback hold alone = %t, want %t", got, !tc.wantTransit)
			}
			if tc.wantTransit {
				sample(cca.Time(300*ms), tc.baseRTT+70*ms, tc.baseRTT+40*ms)
				if got := c.queueDelay(); got != 40*ms {
					t.Fatalf("queue delay = %v, want 40ms", got)
				}
				if !c.targetExceeded() {
					t.Fatal("target should be exceeded when forward queue grows")
				}
				c.OnRTTSample(cca.Time(325*ms), cca.Time(400*ms), 75*ms)
				if c.useTransitDelay() {
					t.Fatal("used a stale transit signal after a sample without an arrival timestamp")
				}
			}
		})
	}
}

func TestFeedbackClockChange(t *testing.T) {
	const ms = time.Millisecond
	var c *Sender
	s := rtpcc.NewSender(func(cfg cca.Config) cca.Controller {
		c = New(cfg)
		return c
	}, 1200, nil)
	report := func(i uint16, key rtpcc.KeyKind, offset time.Duration) {
		sent := cca.Time(time.Duration(i) * 100 * ms)
		s.OnSent(sent, 1, i, 1200)
		s.OnFeedback(sent.Add(5*ms), rtpcc.Feedback{
			Key:     key,
			Packets: []rtpcc.PacketResult{{SSRC: 1, Seq: i, Received: true, Arrival: sent.Add(offset)}},
		})
	}
	report(0, rtpcc.KeyTransportSeq, -time.Hour)
	report(1, rtpcc.KeyTransportSeq, -time.Hour)
	c.exitSlowStart()
	c.enterCompetitiveMode(c.lastAckTime, "test")
	c.startDrainProbe(c.lastAckTime, false)
	report(2, rtpcc.KeyRTPSeq, time.Hour)
	if c.probing || c.competitive {
		t.Fatal("empty queue should end the probe using RTT after a clock change")
	}
	report(3, rtpcc.KeyRTPSeq, time.Hour)
	if !c.useTransitDelay() || c.queueDelay() != 0 {
		t.Fatalf("after clock change: transit = %t, queue = %v", c.useTransitDelay(), c.queueDelay())
	}
}

func TestCompetitiveTransitAfterMinRTTExpires(t *testing.T) {
	const ms = time.Millisecond
	estimator := rtt.NewEstimator()
	c := New(cca.Config{RTT: estimator, MaxDatagramSize: 1200})
	sample := func(now cca.Time, rtt, transit time.Duration) {
		sent := now.Add(-rtt)
		estimator.UpdateRTT(rtt, 0)
		c.OnRTTSampleWithArrival(sent, now, rtt, sent.Add(transit))
	}
	sample(0, 5*ms, 2*ms)
	c.exitSlowStart()
	c.cwnd = 100 * 1200
	c.enterCompetitiveMode(0, "test")
	for elapsed := 100 * ms; elapsed <= copaMinRTTWindow+100*ms; elapsed += 100 * ms {
		sample(cca.Time(elapsed), 45*ms, 32*ms)
	}
	if !c.competitive || !c.useTransitDelay() || c.queueDelay() != 30*ms {
		t.Fatalf("competitive = %t, transit = %t, queue = %v", c.competitive, c.useTransitDelay(), c.queueDelay())
	}
}

func TestLargeReportPacing(t *testing.T) {
	const ms = time.Millisecond
	const packet = 1200
	estimator := rtt.NewEstimator()
	c := New(cca.Config{RTT: estimator, MaxDatagramSize: packet})
	c.cwnd = 100 * packet
	c.reportSpan = 60 * ms
	var now cca.Time
	report := func(delay time.Duration, packets int) {
		now = now.Add(100 * ms)
		sent := now.Add(-delay)
		c.ackedSinceCheck = packets * packet
		estimator.UpdateRTT(delay, 0)
		c.OnRTTSampleWithArrival(sent, now, delay, sent.Add(ms))
	}
	report(18*ms, 0)
	report(18*ms, 10)
	if !c.useTransitDelay() || c.pacerRate() != copaPacingFactor*c.rate() {
		t.Fatal("small report changed packet pacing")
	}
	report(18*ms, 120)
	if got, want := c.pacerRate(), pacer.BandwidthFromDelta(115*packet, 100*ms); got != want {
		t.Fatalf("pacer rate = %d, want %d", got, want)
	}
	for elapsed := time.Duration(0); elapsed <= copaMinRTTWindow; elapsed += 100 * ms {
		report(45*ms, 24)
	}
	if c.rttMin() != 45*ms || !c.useTransitDelay() || c.queueDelay() != 0 {
		t.Fatalf("after minimum expired, min RTT = %v, transit = %t, queue = %v", c.rttMin(), c.useTransitDelay(), c.queueDelay())
	}
	if got, want := c.pacerRate(), pacer.BandwidthFromDelta(115*packet, 105*ms); got != want {
		t.Fatalf("pacer rate = %d, want %d", got, want)
	}
	for range 5 {
		report(18*ms, 5)
	}
	if c.pacerRate() != copaPacingFactor*c.rate() {
		t.Fatal("pacer stayed limited after reports shrank")
	}
}

func TestBatchPacingAfterIdle(t *testing.T) {
	estimator := rtt.NewEstimator()
	c := New(cca.Config{RTT: estimator, MaxDatagramSize: 1200})
	estimator.UpdateRTT(10*time.Millisecond, 0)
	c.transit.spreadWindow = true
	c.transit.reportInterval = time.Minute
	if got, want := c.pacerRate(), pacer.BandwidthFromDelta(c.cwnd*115/100, 20*time.Millisecond); got != want {
		t.Fatalf("pacer rate after idle = %d, want %d", got, want)
	}
	c.OnRTTSample(0, cca.Time(time.Millisecond), time.Millisecond)
	if c.pacerRate() != copaPacingFactor*c.rate() {
		t.Fatal("missing timestamp left pacing limited")
	}
}

func TestLargeReportCompetitiveMode(t *testing.T) {
	const interval = 100 * time.Millisecond
	const delay = 5 * time.Millisecond
	estimator := rtt.NewEstimator()
	c := New(cca.Config{RTT: estimator, MaxDatagramSize: 1200})
	c.slowStart = false
	c.cwnd = 100 * 1200
	var now cca.Time
	report := func(queue time.Duration) {
		now = now.Add(interval)
		sent := now.Add(-delay)
		estimator.UpdateRTT(delay, 0)
		c.ackedSinceCheck = c.cwnd
		c.OnRTTSampleWithArrival(sent, now, delay, sent.Add(time.Millisecond+queue))
	}
	report(0)
	report(0)
	for i := 1; i <= copaModeRTTs; i++ {
		report(3 * time.Millisecond)
		if c.competitive {
			t.Fatalf("entered competitive mode with an empty queue %d reports ago", i)
		}
	}
	report(3 * time.Millisecond)
	if !c.competitive {
		t.Fatal("persistent queue did not trigger competitive mode")
	}
}
