package roq

import (
	"time"

	"github.com/mengelbart/cca/eval/internal/media"
	"github.com/mengelbart/syncodec"
	"github.com/pion/rtp"
)

// frameRecorder records each frame with a Recorder before writing it.
type frameRecorder struct {
	syncodec.FrameWriter
	rec *media.Recorder
}

func (w frameRecorder) WriteFrame(f syncodec.Frame) {
	w.rec.FrameSent(time.Now(), f.Seq, f.Size, f.KeyFrame)
	w.FrameWriter.WriteFrame(f)
}

// recordFrames returns w, wrapped to record frames with rec if rec is not nil.
func recordFrames(w syncodec.FrameWriter, rec *media.Recorder) syncodec.FrameWriter {
	if rec == nil {
		return w
	}
	return frameRecorder{FrameWriter: w, rec: rec}
}

// recordPacket records the RTP packet pkt with rec if rec is not nil.
func recordPacket(rec *media.Recorder, pkt []byte) {
	if rec == nil {
		return
	}
	var p rtp.Packet
	if err := p.Unmarshal(pkt); err != nil {
		return
	}
	rec.PacketReceived(time.Now(), p.Timestamp, p.Marker, p.Payload)
}
