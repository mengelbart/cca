package roq

import (
	"context"
	"time"

	libroq "github.com/mengelbart/roq"
)

// streamWriter sends each frame on its own QUIC stream of a RoQ send flow.
type streamWriter struct {
	ctx     context.Context
	flow    *libroq.SendFlow
	onError func()
	stream  *libroq.RTPSendStream
	stale   *staleStreams
}

// newStreamFrameWriter returns a frameWriter that opens a new stream on flow
// for every frame, writes all packets of the frame to it and closes it. Frames
// that start after ctx is done are dropped. onError is called on every error.
// If deadline is positive, the stream of a frame is reset once deadline has
// passed since the frame started.
func newStreamFrameWriter(ctx context.Context, flow *libroq.SendFlow, mtu int, deadline time.Duration, onError func()) *frameWriter {
	s := &streamWriter{ctx: ctx, flow: flow, onError: onError}
	if deadline > 0 {
		s.stale = &staleStreams{deadline: deadline}
	}
	w := newFrameWriter(s.write, mtu)
	w.beginFrame = s.begin
	w.endFrame = s.end
	return w
}

func (s *streamWriter) begin() error {
	if s.ctx.Err() != nil {
		return nil
	}
	now := time.Now()
	if s.stale != nil {
		s.stale.cancelExpired(now)
	}
	stream, err := s.flow.NewSendStream(s.ctx, 0, false)
	if err != nil {
		if s.ctx.Err() != nil {
			return nil
		}
		s.onError()
		return err
	}
	s.stream = stream
	if s.stale != nil {
		s.stale.add(stream, now)
	}
	return nil
}

func (s *streamWriter) write(pkt []byte) error {
	if s.stream == nil {
		return nil
	}
	if _, err := s.stream.WriteRTPBytes(pkt); err != nil {
		s.onError()
		return err
	}
	return nil
}

func (s *streamWriter) end() error {
	if s.stream == nil {
		return nil
	}
	stream := s.stream
	s.stream = nil
	if err := stream.Close(); err != nil {
		s.onError()
		return err
	}
	return nil
}
