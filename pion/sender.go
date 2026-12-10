package pion

import (
	"slices"

	"github.com/mengelbart/cca"
	"github.com/pion/interceptor"
	"github.com/pion/rtp"
)

// queuedPacket is an RTP packet waiting in the send queue.
type queuedPacket struct {
	writer     interceptor.RTPWriter
	ssrc       uint32
	twccExtID  uint8 // 0 if TWCC is not negotiated
	header     *rtp.Header
	payload    []byte
	attributes interceptor.Attributes
}

func (p *queuedPacket) size() int {
	return p.header.MarshalSize() + len(p.payload) + int(p.header.PaddingSize)
}

// sentPacket is a packet that counts towards bytes in flight.
type sentPacket struct {
	seq    uint64
	ssrc   uint32
	rtpSeq uint16
	size   int
	sentAt cca.Time
}

// sender owns the send queue and the per-packet state. It is not safe for
// concurrent use.
type sender struct {
	cc       cca.Controller
	maxQueue int
	queue    []*queuedPacket
	nextSeq  uint64
	inFlight int
	sent     map[uint64]sentPacket
}

func newSender(cc cca.Controller, maxQueue int) *sender {
	return &sender{
		cc:       cc,
		maxQueue: maxQueue,
		sent:     make(map[uint64]sentPacket),
	}
}

// enqueue appends p to the send queue. It returns false if the queue is full.
func (s *sender) enqueue(p *queuedPacket) bool {
	if len(s.queue) >= s.maxQueue {
		return false
	}
	s.queue = append(s.queue, p)
	return true
}

// poll returns the next packet to write at now, with its transport-wide
// sequence number assigned and recorded as sent. If no packet may be sent,
// it returns nil and, if pacing is the reason, the time to poll again.
// Without a wake time, the caller polls again on enqueue or when bytes in
// flight decrease.
func (s *sender) poll(now cca.Time) (p *queuedPacket, wake cca.Time, hasWake bool, err error) {
	if len(s.queue) == 0 || !s.cc.CanSend(s.inFlight) {
		return nil, 0, false, nil
	}
	if !s.cc.HasPacingBudget(now) {
		if t, ok := s.cc.TimeUntilSend(); ok && t.After(now) {
			return nil, t, true, nil
		}
	}

	p = s.queue[0]
	s.queue[0] = nil
	s.queue = s.queue[1:]

	seq := s.nextSeq
	s.nextSeq++
	if p.twccExtID != 0 {
		ext, err := (&rtp.TransportCCExtension{TransportSequence: uint16(seq)}).Marshal() //nolint:gosec // the wire format is 16 bit
		if err != nil {
			return nil, 0, false, err
		}
		if err := p.header.SetExtension(p.twccExtID, ext); err != nil {
			return nil, 0, false, err
		}
	}

	size := p.size()
	s.cc.OnPacketSent(now, seq, size, true)
	s.inFlight += size
	s.sent[seq] = sentPacket{seq: seq, ssrc: p.ssrc, rtpSeq: p.header.SequenceNumber, size: size, sentAt: now}
	return p, 0, false, nil
}

// remove drops the state of an acknowledged or lost packet and removes it
// from bytes in flight.
func (s *sender) remove(seq uint64) (sentPacket, bool) {
	sp, ok := s.sent[seq]
	if !ok {
		return sentPacket{}, false
	}
	delete(s.sent, seq)
	s.inFlight -= sp.size
	return sp, true
}

// dropStream removes the queued packets of the stream with the given SSRC.
func (s *sender) dropStream(ssrc uint32) {
	s.queue = slices.DeleteFunc(s.queue, func(p *queuedPacket) bool { return p.ssrc == ssrc })
}
