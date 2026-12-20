package roq

import (
	"sync"

	"github.com/quic-go/quic-go/qlog"
	"github.com/quic-go/quic-go/qlogwriter"
	"github.com/quic-go/quic-go/quicvarint"
)

// sendBacklog counts the bytes that wait at the sender, including the packets
// of a frame whose write blocks in quic-go. It is safe for concurrent use.
type sendBacklog interface {
	// addFrame counts a frame with RTP packets of the given sizes.
	addFrame(packets []int)
	// observe removes the data that e reports as sent.
	observe(e qlogwriter.Event)
	// size returns the number of waiting bytes.
	size() int
}

func newSendBacklog(m Mode) sendBacklog {
	if m == ModeStreamPerFrame {
		return &streamBacklog{unsent: make(map[qlog.StreamID]*unsentStream)}
	}
	return &datagramBacklog{}
}

// datagramBacklog is the sendBacklog of ModeDatagram.
type datagramBacklog struct {
	mu    sync.Mutex
	sizes []int // per packet, oldest first
	bytes int
}

func (b *datagramBacklog) addFrame(packets []int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sizes = append(b.sizes, packets...)
	for _, size := range packets {
		b.bytes += size
	}
}

func (b *datagramBacklog) observe(e qlogwriter.Event) {
	b.remove(dequeuedDatagrams(e))
}

// remove forgets the n oldest packets.
func (b *datagramBacklog) remove(n int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n = min(n, len(b.sizes))
	for _, size := range b.sizes[:n] {
		b.bytes -= size
	}
	b.sizes = b.sizes[n:]
}

func (b *datagramBacklog) size() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.bytes
}

const (
	// firstStreamID and streamIDStep number the unidirectional streams of a
	// QUIC client.
	firstStreamID qlog.StreamID = 2
	streamIDStep  qlog.StreamID = 4
)

// streamBacklog is the sendBacklog of ModeStreamPerFrame. Frames must be the
// only users of the client's unidirectional streams. Retransmissions do not
// count.
type streamBacklog struct {
	mu     sync.Mutex
	frames int // added so far
	unsent map[qlog.StreamID]*unsentStream
	bytes  int
}

type unsentStream struct {
	length int64 // of the whole stream
	sent   int64 // end of the sent data
}

func (b *streamBacklog) addFrame(packets []int) {
	length := quicvarint.Len(flowID)
	for _, size := range packets {
		length += quicvarint.Len(uint64(size)) + size
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	id := firstStreamID + qlog.StreamID(b.frames)*streamIDStep
	b.frames++
	b.unsent[id] = &unsentStream{length: int64(length)}
	b.bytes += length
}

func (b *streamBacklog) observe(e qlogwriter.Event) {
	sent, ok := e.(qlog.PacketSent)
	if !ok {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, f := range sent.Frames {
		sf, ok := f.Frame.(*qlog.StreamFrame)
		if !ok {
			continue
		}
		s := b.unsent[sf.StreamID]
		if s == nil {
			continue
		}
		if end := min(sf.Offset+sf.Length, s.length); end > s.sent {
			b.bytes -= int(end - s.sent)
			s.sent = end
		}
		if s.sent == s.length {
			delete(b.unsent, sf.StreamID)
		}
	}
}

func (b *streamBacklog) size() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.bytes
}
