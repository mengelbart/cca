package roq

import (
	"errors"
	"testing"
	"time"

	"github.com/mengelbart/syncodec"
)

func TestFrameWriterQueue(t *testing.T) {
	release := make(chan struct{})
	written := 0
	w := newFrameWriter(func([]byte) error {
		<-release
		written++
		return nil
	}, rtpMTU)
	w.queue = newWriteQueue()
	for i := range 3 {
		w.WriteFrame(syncodec.Frame{Seq: uint64(i), Size: 100, Duration: time.Millisecond})
	}
	close(release)
	w.queue.close()
	if written != 3 {
		t.Fatalf("wrote %d packets, want 3", written)
	}
}

func TestFrameWriterQueueError(t *testing.T) {
	want := errors.New("write failed")
	calls := 0
	w := newFrameWriter(func([]byte) error { calls++; return want }, rtpMTU)
	w.queue = newWriteQueue()
	for i := range 3 {
		w.WriteFrame(syncodec.Frame{Seq: uint64(i), Size: 100, Duration: time.Millisecond})
	}
	w.queue.close()
	if calls != 1 || w.Err() != want {
		t.Fatalf("%d calls, error %v", calls, w.Err())
	}
}
