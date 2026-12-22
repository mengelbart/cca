package gcc

import (
	"fmt"
	"testing"
	"time"

	"github.com/mengelbart/cca"
	"github.com/mengelbart/cca/internal/sim"
)

// blockableSender can be blocked by something other than congestion control,
// such as flow control.
type blockableSender struct {
	*Sender
	blocked bool
}

func (b *blockableSender) CanSend(bytesInFlight int) bool {
	return !b.blocked && b.Sender.CanSend(bytesInFlight)
}

// TestSimPause checks that a pause in sending on a constant link doesn't
// collapse the target rate, with a stopped and with a blocked application.
func TestSimPause(t *testing.T) {
	const start = 20 * time.Second
	for _, interval := range []time.Duration{0, 50 * time.Millisecond} {
		for _, blocked := range []bool{false, true} {
			for _, rate := range []uint64{1_250_000, 6_000_000} {
				for _, ms := range []int{200, 300, 400, 480, 500, 520, 600, 1000, 2000} {
					t.Run(fmt.Sprintf("feedback %v, blocked %v, %d kbit/s, %d ms", interval, blocked, rate/1000, ms), func(t *testing.T) {
						t.Parallel()
						stop := start + time.Duration(ms)*time.Millisecond
						paused := func(now time.Duration) bool { return now >= start && now < stop }
						var cc *blockableSender
						f := sim.NewFlow(func(cfg cca.Config) cca.Controller {
							cc = &blockableSender{Sender: New(cfg)}
							return cc
						}, true)
						f.ReceiveTimestamps = true
						f.FeedbackInterval = interval
						if !blocked {
							f.Active = func(now time.Duration) bool { return !paused(now) }
						}
						var before, lowest uint64
						f.Debug = func(now time.Duration) {
							cc.blocked = blocked && paused(now)
							if now < start {
								before, lowest = cc.PacingRate(), cc.PacingRate()
							}
							lowest = min(lowest, cc.PacingRate())
						}
						link := &sim.Link{
							Rate:   func(time.Duration) uint64 { return rate },
							Buffer: int(rate / 8 / 5), // 200 ms
							OWD:    20 * time.Millisecond,
						}
						res := sim.Run(link, []*sim.Flow{f}, []time.Duration{stop, stop + 5*time.Second})
						t.Logf("target before %d, lowest %d kbit/s, rate 0-5 s after the pause %.2f Mbit/s", before/1000, lowest/1000, res.Rate[0][0])
						greater(t, float64(lowest)/float64(before), 0.5)
						greater(t, res.Rate[0][0]*1e6/float64(rate), 0.8)
					})
				}
			}
		}
	}
}

// TestTargetFollowsLowFrameRate checks that the acked rate bounds the target of
// an application that pauses after every frame.
func TestTargetFollowsLowFrameRate(t *testing.T) {
	const (
		packets = 3
		size    = 1200
		rtt     = 40 * time.Millisecond
	)
	for _, interval := range []time.Duration{100 * time.Millisecond, 200 * time.Millisecond, 400 * time.Millisecond} {
		c, est := newTestSender()
		seq := uint64(0)
		for d := time.Duration(0); d < time.Minute; d += interval {
			for i := range packets {
				c.OnPacketSent(testStart.Add(d+time.Duration(i)*time.Millisecond), seq+uint64(i), size, true)
			}
			for i := range packets {
				sent := testStart.Add(d + time.Duration(i)*time.Millisecond)
				est.UpdateRTT(rtt, 0)
				c.OnRTTSample(sent, sent.Add(rtt), rtt)
				c.OnPacketAcked(cca.AckedPacket{Seq: seq + uint64(i), Size: size, SentAt: sent}, packets*size)
			}
			seq += packets
		}
		sendRate := packets * size * 8 / interval.Seconds()
		less(t, float64(c.PacingRate())/sendRate, 2)
	}
}

// TestPauseDetection checks that only a send gap with nothing in flight starts a hold.
func TestPauseDetection(t *testing.T) {
	const rtt = 40 * time.Millisecond
	for _, tc := range []struct {
		name    string
		gap     time.Duration
		resolve func(c *Sender)
		want    bool
	}{
		{"acked", 300 * time.Millisecond, func(c *Sender) { c.OnPacketAcked(cca.AckedPacket{Seq: 2, Size: 1200, SentAt: testStart}, 1200) }, true},
		{"lost", 300 * time.Millisecond, func(c *Sender) { c.OnPacketLost(2, 1200) }, true},
		{"in flight", 300 * time.Millisecond, func(*Sender) {}, false},
		{"short gap", 100 * time.Millisecond, func(c *Sender) { c.OnPacketAcked(cca.AckedPacket{Seq: 2, Size: 1200, SentAt: testStart}, 1200) }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, est := newTestSender()
			c.OnPacketSent(testStart, 1, 1200, true)
			c.OnPacketSent(testStart, 2, 1200, true)
			est.UpdateRTT(rtt, 0)
			c.OnRTTSample(testStart, testStart.Add(rtt), rtt)
			c.OnPacketAcked(cca.AckedPacket{Seq: 1, Size: 1200, SentAt: testStart}, 2400)
			tc.resolve(c)
			sent := testStart.Add(tc.gap)
			c.OnPacketSent(sent, 3, 1200, true)
			c.OnRTTSample(sent, sent.Add(rtt), rtt)
			eq(t, tc.want, c.inPauseHold(sent.Add(rtt)))
			eq(t, false, c.inPauseHold(sent.Add(rtt+gccAckedRateWindow+time.Millisecond)))
		})
	}
}
