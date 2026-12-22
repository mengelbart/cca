// Package rtpcc runs cca controllers for RTP senders independent of any RTP
// stack.
//
// The caller owns the send queue and the clock. It asks Ready whether the
// next packet may be sent, writes the transport-wide sequence number returned
// by OnSent into the packet and sends it. No method starts goroutines or
// timers and none is safe for concurrent use.
package rtpcc

import (
	"cmp"
	"slices"
	"time"

	"github.com/mengelbart/cca"
	"github.com/mengelbart/cca/rtt"
)

// NewControllerFunc creates a controller.
type NewControllerFunc func(cca.Config) cca.Controller

// SentPacket is a packet that counts towards bytes in flight.
type SentPacket struct {
	Seq    uint64 // transport-wide sequence number, the wire value is uint16(Seq)
	SSRC   uint32
	RTPSeq uint16
	Size   int
	SentAt cca.Time
}

type rtpKey struct {
	ssrc   uint32
	rtpSeq uint16
}

// Sender tracks the sent packets of one RTP session and gates sending on a
// controller.
type Sender struct {
	cc       cca.Controller
	rtt      *rtt.Estimator
	nextSeq  uint64
	inFlight int
	sent     map[uint64]SentPacket
	byRTP    map[rtpKey]uint64

	arrivalKey    KeyKind
	hasArrivalKey bool

	largestAcked    uint64
	hasLargestAcked bool

	lost     map[uint64]SentPacket // declared lost, kept to detect spurious loss
	lostAt   map[uint64]cca.Time   // declaration time of each entry in lost
	lostQ    []uint64              // lost sequence numbers in declaration order
	lossTime cca.Time
	hasLoss  bool
}

const (
	// packetThreshold is the reordering threshold in packets.
	packetThreshold = 3
	// lostRetention is how many RTTs declared-lost packets are kept.
	lostRetention = 3
	// maxLost bounds the number of declared-lost packets kept.
	maxLost = 4096
)

// NewSender returns a Sender running the controller created by
// newController. The controller's RTT statistics come from an estimator owned
// by the Sender.
func NewSender(newController NewControllerFunc, maxDatagramSize int, tracer cca.Tracer) *Sender {
	s := &Sender{
		rtt:    rtt.NewEstimator(),
		sent:   make(map[uint64]SentPacket),
		byRTP:  make(map[rtpKey]uint64),
		lost:   make(map[uint64]SentPacket),
		lostAt: make(map[uint64]cca.Time),
	}
	s.cc = newController(cca.Config{RTT: s.rtt, MaxDatagramSize: maxDatagramSize, Tracer: tracer})
	return s
}

// Ready reports whether the next packet may be sent at now. If not and the
// pacer is the reason, hasWake is true and wake is the time to ask again.
// Without a wake time, the caller asks again when bytes in flight decrease.
func (s *Sender) Ready(now cca.Time) (ok bool, wake cca.Time, hasWake bool) {
	if !s.cc.CanSend(s.inFlight) {
		return false, 0, false
	}
	if !s.cc.HasPacingBudget(now) {
		if t, ok := s.cc.TimeUntilSend(); ok && t.After(now) {
			return false, t, true
		}
	}
	return true, 0, false
}

// OnSent records a packet sent at now and returns its transport-wide
// sequence number. Sequence numbers increase in send order.
func (s *Sender) OnSent(now cca.Time, ssrc uint32, rtpSeq uint16, size int) uint64 {
	seq := s.nextSeq
	s.nextSeq++
	s.purgeLost(now)
	s.cc.OnPacketSent(now, seq, size, true)
	s.inFlight += size
	s.sent[seq] = SentPacket{Seq: seq, SSRC: ssrc, RTPSeq: rtpSeq, Size: size, SentAt: now}
	s.byRTP[rtpKey{ssrc, rtpSeq}] = seq
	return seq
}

// Packet returns the in-flight packet with the given transport-wide sequence number.
func (s *Sender) Packet(seq uint64) (SentPacket, bool) {
	p, ok := s.sent[seq]
	return p, ok
}

// PacketByRTP returns the most recent in-flight packet with the given SSRC
// and RTP sequence number.
func (s *Sender) PacketByRTP(ssrc uint32, rtpSeq uint16) (SentPacket, bool) {
	seq, ok := s.byRTP[rtpKey{ssrc, rtpSeq}]
	if !ok {
		return SentPacket{}, false
	}
	return s.Packet(seq)
}

// Remove drops the state of an in-flight packet and removes it from bytes in
// flight.
func (s *Sender) Remove(seq uint64) (SentPacket, bool) {
	p, ok := s.sent[seq]
	if !ok {
		return SentPacket{}, false
	}
	delete(s.sent, seq)
	s.dropRTPKey(p)
	s.inFlight -= p.Size
	return p, true
}

func (s *Sender) dropRTPKey(p SentPacket) {
	if k := (rtpKey{p.SSRC, p.RTPSeq}); s.byRTP[k] == p.Seq {
		delete(s.byRTP, k)
	}
}

// BytesInFlight returns the size of the sent packets that are neither
// acknowledged nor lost.
func (s *Sender) BytesInFlight() int { return s.inFlight }

// PacingRate returns the controller's target rate in bit/s, or 0 if unknown.
func (s *Sender) PacingRate() uint64 { return s.cc.PacingRate() }

// OnFeedback processes a congestion control feedback report received at now
// and drives the controller's callbacks.
//
// Packets already acknowledged or unknown are ignored. Packets reported as not
// received are left untouched. A packet reported as received after it was
// declared lost is reported with OnSpuriousLoss.
//
// The RTT sample uses the largest newly acknowledged packet and includes the
// delay until the receiver sent the report, with or without a report time.
//
// After the acknowledgements, packets are declared lost as in RFC 9002: a
// packet is lost if a packet at least 3 higher is acknowledged or if it was
// sent at least 9/8 * max(smoothed RTT, latest RTT) ago and a higher packet is
// acknowledged. The priorInFlight passed to OnPacketAcked is the bytes in
// flight before the report.
func (s *Sender) OnFeedback(now cca.Time, fb Feedback) {
	prior := s.inFlight
	var acked []cca.AckedPacket
	var spurious []uint64
	var largest SentPacket
	var largestArrival cca.Time
	ce := false
	for _, r := range fb.Packets {
		if !r.Received {
			continue
		}
		seq, ok := s.resolve(fb.Key, r)
		if !ok {
			continue
		}
		if p, ok := s.sent[seq]; ok {
			s.Remove(seq)
			acked = append(acked, cca.AckedPacket{Seq: p.Seq, Size: p.Size, SentAt: p.SentAt, Arrival: r.Arrival})
			if len(acked) == 1 || p.Seq > largest.Seq {
				largest = p
				largestArrival = r.Arrival
			}
			ce = ce || r.ECN == CE
		} else if p, ok := s.lost[seq]; ok {
			s.forgetLost(p)
			spurious = append(spurious, seq)
		}
	}
	slices.SortFunc(acked, func(a, b cca.AckedPacket) int { return cmp.Compare(a.Seq, b.Seq) })
	slices.Sort(spurious)

	if slices.ContainsFunc(acked, func(p cca.AckedPacket) bool { return !p.Arrival.IsZero() }) {
		// TWCC and CCFB timestamps have independent epochs.
		if s.hasArrivalKey && s.arrivalKey != fb.Key {
			if resetter, ok := s.cc.(interface{ ResetArrivalClock() }); ok {
				resetter.ResetArrivalClock()
			}
		}
		s.arrivalKey, s.hasArrivalKey = fb.Key, true
	}
	if len(acked) > 0 && (!s.hasLargestAcked || largest.Seq > s.largestAcked) {
		s.largestAcked, s.hasLargestAcked = largest.Seq, true
		if d := now.Sub(largest.SentAt); d > 0 {
			s.rtt.UpdateRTT(d, 0)
			sample := s.rtt.LatestRTT()
			if cc, ok := s.cc.(cca.ArrivalRTTSampler); ok && !largestArrival.IsZero() {
				cc.OnRTTSampleWithArrival(largest.SentAt, now, sample, largestArrival)
			} else {
				s.cc.OnRTTSample(largest.SentAt, now, sample)
			}
		}
	}
	if ce {
		s.cc.OnECNCE(largest.Seq)
	}
	s.detectLoss(now)
	for _, seq := range spurious {
		s.cc.OnSpuriousLoss(seq)
	}
	for _, p := range acked {
		s.cc.OnPacketAcked(p, prior)
	}
	s.purgeLost(now)
}

// LossTime returns the earliest time at which a packet becomes lost by the
// time threshold if nothing else is acknowledged. The caller calls OnTimeout
// at that time. ok is false if no packet is pending.
func (s *Sender) LossTime() (t cca.Time, ok bool) { return s.lossTime, s.hasLoss }

// OnTimeout declares packets lost whose time threshold expired at now. The
// caller calls it when the time returned by LossTime is reached.
func (s *Sender) OnTimeout(now cca.Time) {
	s.detectLoss(now)
	s.purgeLost(now)
}

// lossDelay is the time threshold, and false if there is no RTT measurement.
func (s *Sender) lossDelay() (time.Duration, bool) {
	if !s.rtt.HasMeasurement() {
		return 0, false
	}
	d := max(s.rtt.SmoothedRTT(), s.rtt.LatestRTT())
	return max(d+d/8, rtt.TimerGranularity), true
}

// detectLoss declares lost the in-flight packets below the largest
// acknowledged one that exceed the packet or time threshold and recomputes
// the pending loss time.
func (s *Sender) detectLoss(now cca.Time) {
	s.hasLoss = false
	if !s.hasLargestAcked {
		return
	}
	delay, hasDelay := s.lossDelay()
	var lost []SentPacket
	for _, p := range s.sent {
		if p.Seq >= s.largestAcked {
			continue
		}
		if s.largestAcked-p.Seq >= packetThreshold || (hasDelay && !p.SentAt.Add(delay).After(now)) {
			lost = append(lost, p)
			continue
		}
		if hasDelay {
			if t := p.SentAt.Add(delay); !s.hasLoss || t.Before(s.lossTime) {
				s.lossTime, s.hasLoss = t, true
			}
		}
	}
	slices.SortFunc(lost, func(a, b SentPacket) int { return cmp.Compare(a.Seq, b.Seq) })
	for _, p := range lost {
		s.Remove(p.Seq)
		// The RTP key stays so that a later report can find the packet.
		if _, ok := s.byRTP[rtpKey{p.SSRC, p.RTPSeq}]; !ok {
			s.byRTP[rtpKey{p.SSRC, p.RTPSeq}] = p.Seq
		}
		s.lost[p.Seq] = p
		s.lostAt[p.Seq] = now
		s.lostQ = append(s.lostQ, p.Seq)
		s.cc.OnPacketLost(p.Seq, p.Size)
	}
}

// forgetLost drops a declared-lost packet.
func (s *Sender) forgetLost(p SentPacket) {
	delete(s.lost, p.Seq)
	delete(s.lostAt, p.Seq)
	s.dropRTPKey(p)
}

// purgeLost drops declared-lost packets older than a few RTTs and the oldest
// ones beyond the size bound.
func (s *Sender) purgeLost(now cca.Time) {
	retention := lostRetention * cca.DefaultInitialRTT
	if d, ok := s.lossDelay(); ok {
		retention = lostRetention * d
	}
	for len(s.lostQ) > 0 {
		seq := s.lostQ[0]
		p, ok := s.lost[seq]
		if ok && len(s.lost) <= maxLost && now.Sub(s.lostAt[seq]) <= retention {
			break
		}
		if ok {
			s.forgetLost(p)
		}
		s.lostQ = s.lostQ[1:]
	}
	if len(s.lostQ) == 0 {
		s.lostQ = nil
	}
}

// resolve finds the transport-wide sequence number a result refers to.
func (s *Sender) resolve(key KeyKind, r PacketResult) (uint64, bool) {
	if key == KeyRTPSeq {
		seq, ok := s.byRTP[rtpKey{r.SSRC, r.Seq}]
		return seq, ok
	}
	if s.nextSeq == 0 {
		return 0, false
	}
	// The wire seq refers to the largest sent seq at or below the highest.
	highest := s.nextSeq - 1
	seq := highest&^0xffff | uint64(r.Seq)
	if seq > highest {
		if highest < 1<<16 {
			return 0, false
		}
		seq -= 1 << 16
	}
	return seq, true
}
