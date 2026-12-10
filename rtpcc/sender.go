// Package rtpcc runs cca controllers for RTP senders independent of any RTP
// stack.
//
// The caller owns the send queue and the clock. It asks Ready whether the
// next packet may be sent, writes the transport-wide sequence number returned
// by OnSent into the packet and sends it. No method starts goroutines or
// timers and none is safe for concurrent use.
package rtpcc

import (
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
}

// NewSender returns a Sender running the controller created by
// newController. The controller's RTT statistics come from an estimator owned
// by the Sender.
func NewSender(newController NewControllerFunc, maxDatagramSize int, tracer cca.Tracer) *Sender {
	s := &Sender{
		rtt:   rtt.NewEstimator(),
		sent:  make(map[uint64]SentPacket),
		byRTP: make(map[rtpKey]uint64),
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

// Remove drops the state of an acknowledged or lost packet and removes it
// from bytes in flight.
func (s *Sender) Remove(seq uint64) (SentPacket, bool) {
	p, ok := s.sent[seq]
	if !ok {
		return SentPacket{}, false
	}
	delete(s.sent, seq)
	if k := (rtpKey{p.SSRC, p.RTPSeq}); s.byRTP[k] == seq {
		delete(s.byRTP, k)
	}
	s.inFlight -= p.Size
	return p, true
}

// BytesInFlight returns the size of the sent packets that are neither
// acknowledged nor lost.
func (s *Sender) BytesInFlight() int { return s.inFlight }

// PacingRate returns the controller's target rate in bit/s, or 0 if unknown.
func (s *Sender) PacingRate() uint64 { return s.cc.PacingRate() }
