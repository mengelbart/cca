package rtt

import (
	"testing"
	"time"

	"github.com/mengelbart/cca"
)

func eq[T comparable](t *testing.T, want, got T) {
	t.Helper()
	if want != got {
		t.Fatalf("want %v, got %v", want, got)
	}
}

func TestDefaults(t *testing.T) {
	e := NewEstimator()
	eq(t, false, e.HasMeasurement())
	eq(t, cca.DefaultInitialRTT, e.MinRTT())
	eq(t, cca.DefaultInitialRTT, e.SmoothedRTT())
}

func TestSmoothedRTT(t *testing.T) {
	e := NewEstimator()
	// ack delay is ignored in the first measurement
	e.UpdateRTT(300*time.Millisecond, 100*time.Millisecond)
	eq(t, true, e.HasMeasurement())
	eq(t, 300*time.Millisecond, e.LatestRTT())
	eq(t, 300*time.Millisecond, e.SmoothedRTT())
	// a reasonable ack delay is subtracted
	e.UpdateRTT(350*time.Millisecond, 50*time.Millisecond)
	eq(t, 300*time.Millisecond, e.LatestRTT())
	eq(t, 300*time.Millisecond, e.SmoothedRTT())
	// a large erroneous ack delay is ignored
	e.UpdateRTT(200*time.Millisecond, 300*time.Millisecond)
	eq(t, 200*time.Millisecond, e.LatestRTT())
	eq(t, 287500*time.Microsecond, e.SmoothedRTT())
}

func TestMinRTT(t *testing.T) {
	e := NewEstimator()
	e.UpdateRTT(200*time.Millisecond, 0)
	eq(t, 200*time.Millisecond, e.MinRTT())
	e.UpdateRTT(10*time.Millisecond, 0)
	eq(t, 10*time.Millisecond, e.MinRTT())
	for range 3 {
		e.UpdateRTT(50*time.Millisecond, 0)
		eq(t, 10*time.Millisecond, e.MinRTT())
	}
	// the ack delay doesn't affect the min RTT
	e.UpdateRTT(7*time.Millisecond, 2*time.Millisecond)
	eq(t, 7*time.Millisecond, e.MinRTT())
}

func TestMaxAckDelay(t *testing.T) {
	e := NewEstimator()
	e.SetMaxAckDelay(42 * time.Minute)
	eq(t, 42*time.Minute, e.MaxAckDelay())
}

func TestComputePTO(t *testing.T) {
	const (
		maxAckDelay = 42 * time.Minute
		rtt         = time.Second
	)
	e := NewEstimator()
	e.SetMaxAckDelay(maxAckDelay)
	e.UpdateRTT(rtt, 0)
	eq(t, rtt, e.SmoothedRTT())
	eq(t, rtt/2, e.MeanDeviation())
	eq(t, rtt+4*(rtt/2), e.PTO(false))
	eq(t, rtt+4*(rtt/2)+maxAckDelay, e.PTO(true))
}

func TestPTOWithShortRTT(t *testing.T) {
	const rtt = time.Microsecond
	e := NewEstimator()
	e.UpdateRTT(rtt, 0)
	eq(t, rtt+TimerGranularity, e.PTO(true))
}

func TestUpdateWithBadSendDeltas(t *testing.T) {
	e := NewEstimator()
	const initialRTT = 10 * time.Millisecond
	e.UpdateRTT(initialRTT, 0)
	for _, d := range []time.Duration{0, -1000 * time.Microsecond} {
		e.UpdateRTT(d, 0)
		eq(t, initialRTT, e.MinRTT())
		eq(t, initialRTT, e.SmoothedRTT())
	}
}

func TestRestore(t *testing.T) {
	e := NewEstimator()
	e.SetInitialRTT(10 * time.Second)
	eq(t, 10*time.Second, e.LatestRTT())
	eq(t, 10*time.Second, e.SmoothedRTT())
	eq(t, 0, e.MeanDeviation())
	// the initial value is forgotten with the first sample
	e.UpdateRTT(200*time.Millisecond, 0)
	eq(t, 200*time.Millisecond, e.LatestRTT())
	eq(t, 200*time.Millisecond, e.SmoothedRTT())
	eq(t, 100*time.Millisecond, e.MeanDeviation())
}

func TestMeasurementAfterRestore(t *testing.T) {
	e := NewEstimator()
	const rtt = 10 * time.Millisecond
	e.UpdateRTT(rtt, 0)
	e.SetInitialRTT(time.Minute)
	eq(t, rtt, e.LatestRTT())
	eq(t, rtt, e.SmoothedRTT())
}

func TestResetForPathMigration(t *testing.T) {
	e := NewEstimator()
	e.SetMaxAckDelay(42 * time.Millisecond)
	e.UpdateRTT(time.Second, 0)
	e.UpdateRTT(10*time.Second, 0)
	eq(t, time.Second, e.MinRTT())
	eq(t, 10*time.Second, e.LatestRTT())

	e.ResetForPathMigration()
	eq(t, false, e.HasMeasurement())
	eq(t, cca.DefaultInitialRTT, e.MinRTT())
	eq(t, cca.DefaultInitialRTT, e.LatestRTT())
	eq(t, cca.DefaultInitialRTT, e.SmoothedRTT())
	eq(t, 2*cca.DefaultInitialRTT, e.PTO(false))
	eq(t, 42*time.Millisecond, e.MaxAckDelay())

	e.UpdateRTT(10*time.Millisecond, 0)
	eq(t, true, e.HasMeasurement())
	eq(t, 10*time.Millisecond, e.SmoothedRTT())
	eq(t, 10*time.Millisecond, e.LatestRTT())
}
