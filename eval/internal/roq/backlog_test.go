package roq

import (
	"math"
	"testing"

	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/qlog"
)

func TestDatagramBacklog(t *testing.T) {
	var b datagramBacklog
	b.addFrame([]int{100, 200})
	b.addFrame([]int{300})
	for i, step := range []struct{ remove, want int }{{0, 600}, {1, 500}, {2, 0}, {1, 0}} {
		b.remove(step.remove)
		if got := b.size(); got != step.want {
			t.Fatalf("step %d: size %d, want %d", i, got, step.want)
		}
	}
}

func TestStreamBacklog(t *testing.T) {
	b := newSendBacklog(ModeStreamPerFrame)
	b.addFrame([]int{1000, 500}) // 1 byte flow ID, 2 bytes length per packet
	b.addFrame([]int{10})        // 1 byte flow ID, 1 byte length
	send := func(id qlog.StreamID, offset, length int64) {
		b.observe(qlog.PacketSent{Frames: []qlog.Frame{{Frame: &qlog.StreamFrame{
			StreamID: id, Offset: offset, Length: length}}}})
	}
	for i, step := range []struct {
		id             qlog.StreamID
		offset, length int64
		want           int
	}{
		{2, 0, 1000, 517},
		{2, 0, 1000, 517}, // retransmission
		{6, 0, 12, 505},
		{2, 1000, 505, 0},
		{2, 1000, 505, 0},
		{3, 0, 100, 0}, // not a frame
	} {
		send(step.id, step.offset, step.length)
		if got := b.size(); got != step.want {
			t.Fatalf("step %d: size %d, want %d", i, got, step.want)
		}
	}
}

func TestBacklogDrain(t *testing.T) {
	const rate = 800_000 // 100 bytes per ms
	var d backlogDrain
	for i, step := range []struct {
		backlog int
		rate    float64
		want    float64
	}{
		{0, rate, 1},
		{50_000, rate, 1},   // at the threshold
		{60_000, rate, 0.4}, // drain starts
		{30_000, rate, 0.4}, // not raised while draining
		{200_000, rate, minBacklogShare},
		{0, 0, minBacklogShare}, // unknown rate
		{4_900, rate, 1},        // drained
		{30_000, rate, 1},       // below the threshold
	} {
		if got := d.update(step.backlog, step.rate); math.Abs(got-step.want) > 1e-9 {
			t.Fatalf("step %d: share %v, want %v", i, got, step.want)
		}
	}
}

type pacingStats uint64

func (p pacingStats) ConnectionStats() quic.ConnectionStats {
	return quic.ConnectionStats{PacingRate: uint64(p)}
}

func TestQUICRateEstimatorBacklog(t *testing.T) {
	e := newQUICRateEstimator(pacingStats(800_000), 1_000_000, 1, math.MaxInt32, 1)
	e.fromPacingRate = true
	full := e.TargetBitrate()
	queued := 60_000 // 600 ms
	e.backlog = func() int { return queued }
	if got := e.TargetBitrate(); !within(got, 0.4*float64(full), 0.01) {
		t.Fatalf("got %d with backlog, want %.0f", got, 0.4*float64(full))
	}
	queued = 0
	if got := e.TargetBitrate(); got != full {
		t.Fatalf("got %d after the drain, want %d", got, full)
	}
}
