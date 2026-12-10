// Package rtt implements the RTT estimator of RFC 9002.
package rtt

import (
	"sync/atomic"
	"time"

	"github.com/mengelbart/cca"
)

const (
	rttAlpha      = 0.125
	oneMinusAlpha = 1 - rttAlpha
	rttBeta       = 0.25
	oneMinusBeta  = 1 - rttBeta
)

// TimerGranularity is the minimum PTO increment.
const TimerGranularity = time.Millisecond

// Estimator provides round-trip statistics. Getters are safe for concurrent use.
type Estimator struct {
	hasMeasurement bool

	minRTT        atomic.Int64 // nanoseconds
	latestRTT     atomic.Int64 // nanoseconds
	smoothedRTT   atomic.Int64 // nanoseconds
	meanDeviation atomic.Int64 // nanoseconds

	maxAckDelay atomic.Int64 // nanoseconds
}

var _ cca.RTTStats = &Estimator{}

// NewEstimator returns an estimator initialized to cca.DefaultInitialRTT.
func NewEstimator() *Estimator {
	var e Estimator
	e.minRTT.Store(cca.DefaultInitialRTT.Nanoseconds())
	e.latestRTT.Store(cca.DefaultInitialRTT.Nanoseconds())
	e.smoothedRTT.Store(cca.DefaultInitialRTT.Nanoseconds())
	return &e
}

// MinRTT returns the minimum RTT of the connection.
func (e *Estimator) MinRTT() time.Duration { return time.Duration(e.minRTT.Load()) }

// LatestRTT returns the most recent RTT sample.
func (e *Estimator) LatestRTT() time.Duration { return time.Duration(e.latestRTT.Load()) }

// SmoothedRTT returns the smoothed RTT.
func (e *Estimator) SmoothedRTT() time.Duration { return time.Duration(e.smoothedRTT.Load()) }

// MeanDeviation returns the mean deviation of the RTT.
func (e *Estimator) MeanDeviation() time.Duration { return time.Duration(e.meanDeviation.Load()) }

// MaxAckDelay returns the peer's max_ack_delay.
func (e *Estimator) MaxAckDelay() time.Duration { return time.Duration(e.maxAckDelay.Load()) }

// PTO returns the probe timeout.
func (e *Estimator) PTO(includeMaxAckDelay bool) time.Duration {
	if !e.hasMeasurement {
		return 2 * cca.DefaultInitialRTT
	}
	pto := e.SmoothedRTT() + max(4*e.MeanDeviation(), TimerGranularity)
	if includeMaxAckDelay {
		pto += e.MaxAckDelay()
	}
	return pto
}

// UpdateRTT updates the estimate with a raw RTT sample and the receiver's ack delay.
func (e *Estimator) UpdateRTT(sendDelta, ackDelay time.Duration) {
	if sendDelta <= 0 {
		return
	}

	// The min RTT uses the raw sample: a coarse receiver clock may inflate the ack delay.
	minRTT := time.Duration(e.minRTT.Load())
	if !e.hasMeasurement || minRTT > sendDelta {
		minRTT = sendDelta
		e.minRTT.Store(sendDelta.Nanoseconds())
	}

	// Subtract the ack delay only if the result is still at least the min RTT.
	sample := sendDelta
	if sample-minRTT >= ackDelay {
		sample -= ackDelay
	}
	e.latestRTT.Store(sample.Nanoseconds())
	if !e.hasMeasurement {
		e.hasMeasurement = true
		e.smoothedRTT.Store(sample.Nanoseconds())
		e.meanDeviation.Store(sample.Nanoseconds() / 2)
	} else {
		smoothedRTT := e.SmoothedRTT()
		meanDev := time.Duration(oneMinusBeta*float32(e.MeanDeviation()/time.Microsecond)+rttBeta*float32((smoothedRTT-sample).Abs()/time.Microsecond)) * time.Microsecond
		newSmoothedRTT := time.Duration((float32(smoothedRTT/time.Microsecond)*oneMinusAlpha)+(float32(sample/time.Microsecond)*rttAlpha)) * time.Microsecond
		e.meanDeviation.Store(meanDev.Nanoseconds())
		e.smoothedRTT.Store(newSmoothedRTT.Nanoseconds())
	}
}

// HasMeasurement reports whether a sample was taken.
func (e *Estimator) HasMeasurement() bool { return e.hasMeasurement }

// SetMaxAckDelay sets the peer's max_ack_delay.
func (e *Estimator) SetMaxAckDelay(mad time.Duration) { e.maxAckDelay.Store(int64(mad)) }

// SetInitialRTT sets the RTT used before the first sample. It is ignored after a sample.
func (e *Estimator) SetInitialRTT(t time.Duration) {
	if e.hasMeasurement {
		return
	}
	e.smoothedRTT.Store(int64(t))
	e.latestRTT.Store(int64(t))
}

// ResetForPathMigration resets all values except max_ack_delay.
func (e *Estimator) ResetForPathMigration() {
	e.hasMeasurement = false
	e.minRTT.Store(cca.DefaultInitialRTT.Nanoseconds())
	e.latestRTT.Store(cca.DefaultInitialRTT.Nanoseconds())
	e.smoothedRTT.Store(cca.DefaultInitialRTT.Nanoseconds())
	e.meanDeviation.Store(0)
}

// Clone returns a copy of e.
func (e *Estimator) Clone() *Estimator {
	out := &Estimator{}
	out.hasMeasurement = e.hasMeasurement
	out.minRTT.Store(e.minRTT.Load())
	out.latestRTT.Store(e.latestRTT.Load())
	out.smoothedRTT.Store(e.smoothedRTT.Load())
	out.meanDeviation.Store(e.meanDeviation.Load())
	out.maxAckDelay.Store(e.maxAckDelay.Load())
	return out
}
