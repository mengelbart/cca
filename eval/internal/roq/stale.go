package roq

import (
	"time"

	libroq "github.com/mengelbart/roq"
)

// cancelableStream is implemented by *libroq.RTPSendStream.
type cancelableStream interface {
	CancelStream(errorCode uint64)
}

type trackedStream struct {
	stream cancelableStream
	start  time.Time
}

// staleStreams resets frame streams that are older than a deadline, so that
// late frames do not keep a backlog of stream data and retransmissions.
type staleStreams struct {
	deadline time.Duration
	streams  []trackedStream
}

// add tracks s, whose frame started at start.
func (s *staleStreams) add(stream cancelableStream, start time.Time) {
	s.streams = append(s.streams, trackedStream{stream: stream, start: start})
}

// cancelExpired resets and forgets all streams whose frame started more than
// the deadline before now. Resetting a stream the peer already received
// completely has no effect.
func (s *staleStreams) cancelExpired(now time.Time) {
	n := 0
	for n < len(s.streams) && now.Sub(s.streams[n].start) > s.deadline {
		s.streams[n].stream.CancelStream(libroq.ErrRoQFrameCancelled)
		s.streams[n] = trackedStream{}
		n++
	}
	s.streams = s.streams[n:]
}
