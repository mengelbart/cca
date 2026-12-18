package pion

import (
	"encoding/binary"
	"slices"

	"github.com/mengelbart/cca"
	"github.com/mengelbart/cca/pion/rtcpfb"
	"github.com/mengelbart/cca/rtpcc"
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
	queuedSize int // size() when enqueued
}

func (p *queuedPacket) size() int {
	return p.header.MarshalSize() + len(p.payload) + int(p.header.PaddingSize)
}

// sender owns the send queue and delegates the congestion control state to
// an rtpcc.Sender. It is not safe for concurrent use.
type sender struct {
	cc       *rtpcc.Sender
	maxQueue int
	queue    []*queuedPacket
	backlog  int // bytes in queue
}

func newSender(cc *rtpcc.Sender, maxQueue int) *sender {
	return &sender{cc: cc, maxQueue: maxQueue}
}

// enqueue appends p to the send queue. It returns false if the queue is full.
func (s *sender) enqueue(p *queuedPacket) bool {
	if len(s.queue) >= s.maxQueue {
		return false
	}
	p.queuedSize = p.size()
	s.backlog += p.queuedSize
	s.queue = append(s.queue, p)
	return true
}

// poll returns the next packet to write at now, with its transport-wide
// sequence number assigned and recorded as sent. If no packet may be sent,
// it returns nil and, if pacing is the reason, the time to poll again.
// Without a wake time, the caller polls again on enqueue or when bytes in
// flight decrease.
func (s *sender) poll(now cca.Time) (p *queuedPacket, wake cca.Time, hasWake bool, err error) {
	if len(s.queue) == 0 {
		return nil, 0, false, nil
	}
	if ok, wake, hasWake := s.cc.Ready(now); !ok {
		return nil, wake, hasWake, nil
	}

	p = s.queue[0]
	s.queue[0] = nil
	s.queue = s.queue[1:]
	s.backlog -= p.queuedSize

	// The extension is set before OnSent so that size() includes it.
	if p.twccExtID != 0 {
		if err := rtcpfb.SetTransportSeq(p.header, p.twccExtID, 0); err != nil {
			return nil, 0, false, err
		}
	}
	seq := s.cc.OnSent(now, p.ssrc, p.header.SequenceNumber, p.size())
	if p.twccExtID != 0 {
		// GetExtension returns the header's own bytes.
		binary.BigEndian.PutUint16(p.header.GetExtension(p.twccExtID), uint16(seq)) //nolint:gosec // the wire format is 16 bit
	}
	return p, 0, false, nil
}

// dropStream removes the queued packets of the stream with the given SSRC.
func (s *sender) dropStream(ssrc uint32) {
	s.queue = slices.DeleteFunc(s.queue, func(p *queuedPacket) bool {
		if p.ssrc != ssrc {
			return false
		}
		s.backlog -= p.queuedSize
		return true
	})
}
