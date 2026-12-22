// Package sim runs congestion controllers over a simulated drop-tail FIFO link.
package sim

import (
	"slices"
	"time"

	"github.com/mengelbart/cca"
	"github.com/mengelbart/cca/rtt"
)

const (
	PacketSize  = 1200
	PayloadSize = 1150 // application bytes per packet
	WireSize    = 1228 // with UDP and IP headers
)

// Start is the time of the simulation start. It is negative, as with synctest.
const Start = cca.Time(-time.Hour)

// receiverClockOffset is the offset of the receiver's clock in reported arrival times.
const receiverClockOffset = 3 * time.Hour

type event struct {
	at      time.Duration
	seq     uint64
	sent    time.Duration
	arrival time.Duration
	lost    bool
}

// Flow is a sender on the link.
type Flow struct {
	CC       cca.Controller
	RTT      *rtt.Estimator
	AppLimit bool // send at the pacing rate, otherwise bulk
	// ReceiveTimestamps reports the arrival time of acked packets.
	ReceiveTimestamps bool
	// FeedbackInterval batches acknowledgements into periodic reports processed
	// by an rtpcc.Sender. Zero acknowledges every packet on its own.
	FeedbackInterval time.Duration
	Active           func(time.Duration) bool
	// Packets returns the number of packets an AppLimit flow creates in a tick.
	// If unset, it creates them at the pacing rate.
	Packets func(now time.Duration) int
	// Debug is called once per tick, if set.
	Debug func(now time.Duration)

	newCC    func(cca.Config) cca.Controller
	batched  *batched
	inFlight int
	seq      uint64
	events   []event
	appBytes float64
	lastApp  time.Duration
	backlog  []time.Duration // creation times of queued application packets

	delivered []float64 // bytes per phase
	delays    [][]time.Duration
}

// NewFlow creates a flow with a controller made by newCC.
func NewFlow(newCC func(cca.Config) cca.Controller, appLimit bool) *Flow {
	est := rtt.NewEstimator()
	return &Flow{
		CC:       newCC(cca.Config{RTT: est, MaxDatagramSize: PacketSize}),
		RTT:      est,
		AppLimit: appLimit,
		newCC:    newCC,
	}
}

// Link is a drop-tail FIFO bottleneck.
type Link struct {
	Rate     func(time.Duration) uint64 // bit/s
	Buffer   int                        // bytes
	OWD      time.Duration
	OWDAt    func(time.Duration) time.Duration // overrides OWD if set
	lastDept time.Duration
}

func (l *Link) owd(now time.Duration) time.Duration {
	if l.OWDAt != nil {
		return l.OWDAt(now)
	}
	return l.OWD
}

// Result holds per-phase results.
type Result struct {
	Rate   [][]float64 // Mbit/s per flow and phase
	P95    [][]float64 // ms, 95th percentile of the delay from packet creation to departure, per flow and phase
	Phases []time.Duration
}

func (f *Flow) bytesInFlight() int {
	if f.batched != nil {
		return f.batched.sender.BytesInFlight()
	}
	return f.inFlight
}

type slowStartExiter interface{ MaybeExitSlowStart() }

// Run runs the flows over a shared link. phases are the phase boundaries.
func Run(link *Link, flows []*Flow, phases []time.Duration) Result {
	end := phases[len(phases)-1]
	phaseOf := func(t time.Duration) int {
		for i := 1; i < len(phases); i++ {
			if t < phases[i] {
				if t < phases[0] {
					return -1
				}
				return i - 1
			}
		}
		return -1
	}
	n := len(phases) - 1
	for _, f := range flows {
		f.delivered = make([]float64, n)
		f.delays = make([][]time.Duration, n)
		if f.FeedbackInterval > 0 {
			f.batched = f.newBatched()
		}
	}
	const tick = 100 * time.Microsecond
	for now := time.Duration(0); now < end; now += tick {
		for _, f := range flows {
			if f.Debug != nil {
				f.Debug(now)
			}
		}
		for _, f := range flows {
			if f.batched != nil {
				f.deliver(now, link.owd(now))
			}
			for len(f.events) > 0 && f.events[0].at <= now {
				ev := f.events[0]
				f.events = f.events[1:]
				prior := f.inFlight
				f.inFlight -= PacketSize
				if ev.lost {
					f.CC.OnPacketLost(ev.seq, PacketSize)
					continue
				}
				f.RTT.UpdateRTT(ev.at-ev.sent, 0)
				f.CC.OnRTTSample(Start.Add(ev.sent), Start.Add(ev.at), f.RTT.LatestRTT())
				if s, ok := f.CC.(slowStartExiter); ok {
					s.MaybeExitSlowStart()
				}
				p := cca.AckedPacket{Seq: ev.seq, Size: PacketSize, SentAt: Start.Add(ev.sent)}
				if f.ReceiveTimestamps {
					p.Arrival = Start.Add(ev.arrival + receiverClockOffset)
				}
				f.CC.OnPacketAcked(p, prior)
			}
			if f.Active != nil && !f.Active(now) {
				f.lastApp = now
				continue
			}
			if f.AppLimit {
				// the application produces packets and queues them
				if f.Packets != nil {
					f.appBytes += float64(f.Packets(now) * PayloadSize)
				} else {
					f.appBytes += float64(f.CC.PacingRate()) / 8 * (now - f.lastApp).Seconds()
				}
				f.lastApp = now
				for f.appBytes >= PayloadSize {
					f.appBytes -= PayloadSize
					f.backlog = append(f.backlog, now)
				}
			}
			for (!f.AppLimit || len(f.backlog) > 0) && f.CC.CanSend(f.bytesInFlight()) && f.CC.HasPacingBudget(Start.Add(now)) {
				created := now
				if f.AppLimit {
					created = f.backlog[0]
					f.backlog = f.backlog[1:]
				}
				if f.batched != nil {
					f.batched.sender.OnSent(Start.Add(now), 1, uint16(f.seq), PacketSize)
				} else {
					f.CC.OnPacketSent(Start.Add(now), f.seq, PacketSize, true)
					f.inFlight += PacketSize
				}
				rate := link.Rate(now)
				queued := int(uint64(max(link.lastDept-now, 0)) * rate / 8 / uint64(time.Second))
				ev := event{seq: f.seq, sent: now}
				if queued+WireSize > link.Buffer {
					ev.lost = true
					ev.at = max(link.lastDept, now) + 2*link.owd(now) + 5*time.Millisecond
				} else {
					dept := max(link.lastDept, now) + time.Duration(WireSize*8*uint64(time.Second)/rate)
					link.lastDept = dept
					ev.at = dept + 2*link.owd(now)
					ev.arrival = dept + link.owd(now)
					if ph := phaseOf(now); ph >= 0 {
						f.delivered[ph] += WireSize
						f.delays[ph] = append(f.delays[ph], dept-created)
					}
				}
				if f.batched != nil {
					// lost packets are never reported
					if !ev.lost {
						f.batched.pending = append(f.batched.pending, ev)
					}
					f.seq++
					continue
				}
				i, _ := slices.BinarySearchFunc(f.events, ev.at, func(e event, t time.Duration) int { return int(e.at - t) })
				f.events = slices.Insert(f.events, i, ev)
				f.seq++
			}
		}
	}
	res := Result{Phases: phases}
	for _, f := range flows {
		rates := make([]float64, n)
		p95s := make([]float64, n)
		for i := range n {
			d := (phases[i+1] - phases[i]).Seconds()
			rates[i] = f.delivered[i] * 8 / d / 1e6
			if ds := f.delays[i]; len(ds) > 0 {
				slices.Sort(ds)
				p95s[i] = float64(ds[len(ds)*95/100]) / float64(time.Millisecond)
			}
		}
		res.Rate = append(res.Rate, rates)
		res.P95 = append(res.P95, p95s)
	}
	return res
}
