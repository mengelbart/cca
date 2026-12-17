package roq

import (
	"encoding/binary"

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
	err        error
	// beginFrame and endFrame, if set, run before the first and after the
	// last packet of each frame.
	beginFrame func() error
	endFrame   func() error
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
	if w.err != nil {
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
	if w.beginFrame != nil {
		if err := w.beginFrame(); err != nil {
			w.err = err
			return
		}
	}
	for _, pkt := range pkts {
		b, err := pkt.Marshal()
		if err == nil {
			err = w.write(b)
		}
		if err != nil {
			w.err = err
			return
		}
	}
	if w.endFrame != nil {
		if err := w.endFrame(); err != nil {
			w.err = err
		}
	}
}

// Err returns the first write error. After an error, WriteFrame is a no-op.
func (w *frameWriter) Err() error {
	return w.err
}
