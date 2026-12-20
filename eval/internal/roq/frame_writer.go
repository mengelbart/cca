package roq

import (
	"encoding/binary"
	"sync"

	"github.com/mengelbart/syncodec"
	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
)

// frameWriter packetizes syncodec frames as VP8 RTP packets and passes each
// packet to write. It implements syncodec.FrameWriter.
type frameWriter struct {
	write      func(pkt []byte) error
	packetizer rtp.Packetizer
	buf        []byte
	errMu      sync.Mutex
	err        error
	// queue, if set, runs the writes, so that WriteFrame does not block.
	queue *writeQueue
	// beginFrame and endFrame, if set, run before the first and after the
	// last packet of each frame.
	beginFrame func() error
	endFrame   func() error
	// queued, if set, is called with the packet sizes of each frame before
	// beginFrame.
	queued func(packets []int)
}

func newFrameWriter(write func(pkt []byte) error, mtu int) *frameWriter {
	return &frameWriter{
		write: write,
		packetizer: rtp.NewPacketizer(
			uint16(mtu), payloadType, ssrc, &codecs.VP8Payloader{},
			rtp.NewRandomSequencer(), clockRate,
		),
	}
}

// WriteFrame packetizes f as a zero-filled payload whose first 8 bytes carry
// f.Seq big-endian, if f.Size is at least 8.
func (w *frameWriter) WriteFrame(f syncodec.Frame) {
	if w.Err() != nil {
		return
	}
	if cap(w.buf) < f.Size {
		w.buf = make([]byte, f.Size)
	}
	payload := w.buf[:f.Size]
	if len(payload) >= 8 {
		binary.BigEndian.PutUint64(payload, f.Seq)
	}
	samples := uint32(f.Duration.Seconds() * clockRate)
	pkts := w.packetizer.Packetize(payload, samples)
	if w.queued != nil {
		sizes := make([]int, len(pkts))
		for i, pkt := range pkts {
			sizes[i] = pkt.MarshalSize()
		}
		w.queued(sizes)
	}
	if w.queue != nil {
		w.queue.push(func() { w.writePackets(pkts) })
		return
	}
	w.writePackets(pkts)
}

// writePackets writes the packets of one frame, unless an earlier write failed.
func (w *frameWriter) writePackets(pkts []*rtp.Packet) {
	if w.Err() != nil {
		return
	}
	if err := w.tryWritePackets(pkts); err != nil {
		w.errMu.Lock()
		w.err = err
		w.errMu.Unlock()
	}
}

func (w *frameWriter) tryWritePackets(pkts []*rtp.Packet) error {
	if w.beginFrame != nil {
		if err := w.beginFrame(); err != nil {
			return err
		}
	}
	for _, pkt := range pkts {
		b, err := pkt.Marshal()
		if err != nil {
			return err
		}
		if err := w.write(b); err != nil {
			return err
		}
	}
	if w.endFrame != nil {
		return w.endFrame()
	}
	return nil
}

// Err returns the first write error. After an error, WriteFrame is a no-op.
func (w *frameWriter) Err() error {
	w.errMu.Lock()
	defer w.errMu.Unlock()
	return w.err
}
