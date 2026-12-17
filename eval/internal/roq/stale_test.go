package roq

import (
	"testing"
	"time"

	libroq "github.com/mengelbart/roq"
	"github.com/stretchr/testify/assert"
)

type recordingStream struct{ codes []uint64 }

func (r *recordingStream) CancelStream(c uint64) { r.codes = append(r.codes, c) }

func TestStaleStreamsCancelExpired(t *testing.T) {
	start := time.Now()
	s := staleStreams{deadline: 100 * time.Millisecond}
	a, b := &recordingStream{}, &recordingStream{}
	s.add(a, start)
	s.add(b, start.Add(50*time.Millisecond))

	s.cancelExpired(start.Add(100 * time.Millisecond))
	assert.Empty(t, a.codes)

	s.cancelExpired(start.Add(101 * time.Millisecond))
	assert.Equal(t, []uint64{libroq.ErrRoQFrameCancelled}, a.codes)
	assert.Empty(t, b.codes)
	assert.Len(t, s.streams, 1)

	s.cancelExpired(start.Add(time.Second))
	assert.Len(t, b.codes, 1)
	assert.Empty(t, s.streams)

	s.cancelExpired(start.Add(2 * time.Second))
	assert.Len(t, a.codes, 1)
}
