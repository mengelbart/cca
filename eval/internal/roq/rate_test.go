package roq

import (
	"math"
	"testing"
	"time"

	"github.com/quic-go/quic-go"
)

type fakeStats struct {
	cwnd uint64
	srtt time.Duration
}

func (f *fakeStats) ConnectionStats() quic.ConnectionStats {
	return quic.ConnectionStats{CongestionWindow: f.cwnd, SmoothedRTT: f.srtt}
}

func expectedRate(cwnd uint64, srtt time.Duration, headroom float64) float64 {
	return float64(cwnd) * 8 / srtt.Seconds() * payloadRatio * headroom
}

func within(got int, want, tol float64) bool {
	return math.Abs(float64(got)-want) <= want*tol
}

func TestQUICRateEstimatorInitial(t *testing.T) {
	src := &fakeStats{cwnd: 100_000}
	e := newQUICRateEstimator(src, 1_000_000, 100_000, 100_000_000, 1)
	for range 3 {
		if got := e.TargetBitrate(); got != 1_000_000 {
			t.Fatalf("got %d, want initial 1000000", got)
		}
	}
}

func TestQUICRateEstimatorSteady(t *testing.T) {
	src := &fakeStats{cwnd: 50_000, srtt: 40 * time.Millisecond}
	e := newQUICRateEstimator(src, 1_000_000, 100_000, 100_000_000, 0.9)
	want := expectedRate(src.cwnd, src.srtt, 0.9)
	for i := range 20 {
		if got := e.TargetBitrate(); !within(got, want, 0.01) {
			t.Fatalf("call %d: got %d, want %.0f", i, got, want)
		}
	}
}

func TestQUICRateEstimatorClamp(t *testing.T) {
	src := &fakeStats{cwnd: 10_000_000, srtt: 10 * time.Millisecond}
	e := newQUICRateEstimator(src, 1_000_000, 500_000, 5_000_000, 1)
	if got := e.TargetBitrate(); got != 5_000_000 {
		t.Fatalf("got %d, want max 5000000", got)
	}

	src = &fakeStats{cwnd: 1_000, srtt: 500 * time.Millisecond}
	e = newQUICRateEstimator(src, 1_000_000, 500_000, 5_000_000, 1)
	if got := e.TargetBitrate(); got != 500_000 {
		t.Fatalf("got %d, want min 500000", got)
	}
}

func TestQUICRateEstimatorStepChange(t *testing.T) {
	for _, tc := range []struct {
		name     string
		from, to uint64
	}{
		{"up", 20_000, 80_000},
		{"down", 80_000, 20_000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := &fakeStats{cwnd: tc.from, srtt: 50 * time.Millisecond}
			e := newQUICRateEstimator(src, 1_000_000, 10_000, 100_000_000, 1)
			prev := e.TargetBitrate()
			src.cwnd = tc.to
			want := expectedRate(tc.to, src.srtt, 1)
			for i := range 50 {
				got := e.TargetBitrate()
				if tc.to > tc.from && got < prev || tc.to < tc.from && got > prev {
					t.Fatalf("call %d: not monotonic, %d after %d", i, got, prev)
				}
				prev = got
			}
			if !within(prev, want, 0.01) {
				t.Fatalf("got %d after step, want %.0f", prev, want)
			}
		})
	}
}

func TestQUICRateEstimatorHeadroom(t *testing.T) {
	src := &fakeStats{cwnd: 60_000, srtt: 30 * time.Millisecond}
	base := newQUICRateEstimator(src, 1_000_000, 1, math.MaxInt32, 1).TargetBitrate()
	for _, h := range []float64{0.25, 0.5, 0.8} {
		got := newQUICRateEstimator(src, 1_000_000, 1, math.MaxInt32, h).TargetBitrate()
		if !within(got, float64(base)*h, 0.01) {
			t.Fatalf("headroom %.2f: got %d, want %.0f", h, got, float64(base)*h)
		}
	}
}
