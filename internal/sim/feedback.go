package sim

import (
	"time"

	"github.com/mengelbart/cca"
	"github.com/mengelbart/cca/rtpcc"
)

// report is a feedback report on its way to the sender.
type report struct {
	at time.Duration
	fb rtpcc.Feedback
}

// batched is the state of a flow with FeedbackInterval set.
type batched struct {
	sender  *rtpcc.Sender
	pending []event  // sent packets not yet reported, in arrival order
	reports []report // in order of at
}

// deliver sends the reports that are due and runs the sender's loss timer.
func (f *Flow) deliver(now time.Duration, owd time.Duration) {
	b := f.batched
	if now%f.FeedbackInterval == 0 {
		var fb rtpcc.Feedback
		fb.Key = rtpcc.KeyTransportSeq
		i := 0
		for ; i < len(b.pending) && b.pending[i].arrival <= now; i++ {
			ev := b.pending[i]
			r := rtpcc.PacketResult{Seq: uint16(ev.seq), Received: true}
			if f.ReceiveTimestamps {
				r.Arrival = Start.Add(ev.arrival + receiverClockOffset)
			}
			fb.Packets = append(fb.Packets, r)
		}
		b.pending = b.pending[i:]
		if i > 0 {
			b.reports = append(b.reports, report{at: now + owd, fb: fb})
		}
	}
	for len(b.reports) > 0 && b.reports[0].at <= now {
		b.sender.OnFeedback(Start.Add(now), b.reports[0].fb)
		b.reports = b.reports[1:]
		if s, ok := f.CC.(slowStartExiter); ok {
			s.MaybeExitSlowStart()
		}
	}
	if t, ok := b.sender.LossTime(); ok && !t.After(Start.Add(now)) {
		b.sender.OnTimeout(Start.Add(now))
	}
}

// newBatched creates the sender driving the flow's controller.
func (f *Flow) newBatched() *batched {
	s := rtpcc.NewSender(func(cfg cca.Config) cca.Controller {
		f.CC = f.newCC(cfg)
		return f.CC
	}, PacketSize, nil)
	return &batched{sender: s}
}
