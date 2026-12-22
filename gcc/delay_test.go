package gcc

import (
	"testing"
	"time"

	"github.com/mengelbart/cca"
	"github.com/mengelbart/cca/rtpcc"
)

// TestArrivalClockReset checks that a change of the feedback format, and with it
// of the receiver's clock, doesn't pass for a queue.
func TestArrivalClockReset(t *testing.T) {
	for _, jump := range []time.Duration{-time.Hour, time.Hour} {
		var c *Sender
		s := rtpcc.NewSender(func(cfg cca.Config) cca.Controller {
			c = New(cfg)
			return c
		}, 1200, nil)
		before := uint64(0)
		for i := range 2000 {
			sent := testStart.Add(time.Duration(i) * 5 * time.Millisecond)
			seq := s.OnSent(sent, 1, uint16(i), 1200)
			r := rtpcc.PacketResult{SSRC: 1, Seq: uint16(seq), Received: true, Arrival: sent.Add(3 * time.Hour)}
			fb := rtpcc.Feedback{Key: rtpcc.KeyTransportSeq}
			if i >= 1000 {
				fb.Key = rtpcc.KeyRTPSeq
				r.Arrival = r.Arrival.Add(jump)
			}
			fb.Packets = []rtpcc.PacketResult{r}
			s.OnFeedback(sent.Add(4*time.Millisecond), fb)
			if i == 999 {
				before = c.PacingRate()
			}
			if i >= 1000 {
				d, _ := c.queueDelay()
				eq(t, 0, d)
			}
		}
		greater(t, float64(c.PacingRate())/float64(before), 0.99)
	}
}
