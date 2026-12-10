// Package pacer implements a token bucket pacer.
package pacer

import (
	"math"
	"time"

	"github.com/mengelbart/cca"
)

// Bandwidth is a rate in bit/s.
type Bandwidth uint64

const (
	BitsPerSecond  Bandwidth = 1
	BytesPerSecond           = 8 * BitsPerSecond
)

// BandwidthFromDelta returns the rate of sending bytes within delta.
func BandwidthFromDelta(bytes int, delta time.Duration) Bandwidth {
	return Bandwidth(bytes) * Bandwidth(time.Second) / Bandwidth(delta) * BytesPerSecond
}

// MaxBurstPackets is the default burst size.
const MaxBurstPackets = 10

// MinPacingDelay is the minimum pacing delay. At higher packet rates, packets are sent in bursts.
const MinPacingDelay = time.Millisecond

const (
	timerGranularity = time.Millisecond
	maxByteCount     = 1<<62 - 1
)

// Pacer is a token bucket pacer. The rate is passed to each call.
type Pacer struct {
	budgetAtLastSent int
	maxDatagramSize  int
	maxBurstPackets  int
	lastSentTime     cca.Time
	hasSent          bool
}

// New returns a pacer with a burst size of MaxBurstPackets.
func New(maxDatagramSize int) *Pacer {
	return &Pacer{
		maxDatagramSize: maxDatagramSize,
		maxBurstPackets: MaxBurstPackets,
	}
}

// SetMaxBurstPackets sets the burst size in packets.
func (p *Pacer) SetMaxBurstPackets(n int) { p.maxBurstPackets = n }

// SentPacket consumes budget for a sent packet.
func (p *Pacer) SentPacket(sendTime cca.Time, size int, rate Bandwidth) {
	budget := p.Budget(sendTime, rate)
	if size >= budget {
		p.budgetAtLastSent = 0
	} else {
		p.budgetAtLastSent = budget - size
	}
	p.lastSentTime = sendTime
	p.hasSent = true
}

// Budget returns the number of bytes that may be sent at now.
func (p *Pacer) Budget(now cca.Time, rate Bandwidth) int {
	if !p.hasSent {
		return p.maxBurstSize(rate)
	}
	delta := now.Sub(p.lastSentTime)
	var added int
	if delta > 0 {
		added = p.timeScaledBandwidth(delta, rate)
	}
	budget := p.budgetAtLastSent + added
	if added > 0 && budget < p.budgetAtLastSent {
		budget = maxByteCount
	}
	return min(p.maxBurstSize(rate), budget)
}

func (p *Pacer) maxBurstSize(rate Bandwidth) int {
	return max(
		p.timeScaledBandwidth(MinPacingDelay+timerGranularity, rate),
		p.maxBurstPackets*p.maxDatagramSize,
	)
}

// timeScaledBandwidth returns the bytes that may be sent within d at rate, handling overflows.
func (p *Pacer) timeScaledBandwidth(d time.Duration, rate Bandwidth) int {
	bw := uint64(rate / BytesPerSecond)
	if bw == 0 {
		return 0
	}
	const nsPerSecond = 1e9
	ns := uint64(d)
	maxBurst := p.maxBurstPackets * p.maxDatagramSize
	var scaled int
	if ns > math.MaxUint64/bw {
		scaled = maxBurst
	} else {
		scaled = int(bw * ns / nsPerSecond)
	}
	return scaled
}

// TimeUntilSend returns when the next packet may be sent. ok is false if it may be sent immediately.
func (p *Pacer) TimeUntilSend(rate Bandwidth) (cca.Time, bool) {
	if !p.hasSent || p.budgetAtLastSent >= p.maxDatagramSize {
		return 0, false
	}
	diff := 1e9 * uint64(p.maxDatagramSize-p.budgetAtLastSent)
	bw := uint64(rate / BytesPerSecond)
	// round up, so the budget suffices when the timer fires
	d := diff / bw
	if diff%bw > 0 {
		d++
	}
	return p.lastSentTime.Add(max(MinPacingDelay, time.Duration(d)*time.Nanosecond)), true
}

// SetMaxDatagramSize sets the size of a full packet.
func (p *Pacer) SetMaxDatagramSize(s int) { p.maxDatagramSize = s }
