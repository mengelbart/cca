// Package cca defines the interface between congestion controllers and the
// transports driving them (QUIC, RTP over UDP).
package cca

import "time"

// DefaultInitialRTT is the RTT assumed before the first sample.
const DefaultInitialRTT = 100 * time.Millisecond

// Time is a monotonic timestamp in nanoseconds with an arbitrary epoch.
// It may be negative. Controllers track unset timestamps explicitly.
type Time int64

// Add returns t+d.
func (t Time) Add(d time.Duration) Time { return t + Time(d) }

// Sub returns t-u.
func (t Time) Sub(u Time) time.Duration { return time.Duration(t - u) }

// Before reports whether t is before u.
func (t Time) Before(u Time) bool { return t < u }

// After reports whether t is after u.
func (t Time) After(u Time) bool { return t > u }

// IsZero reports whether t is the zero value.
func (t Time) IsZero() bool { return t == 0 }

// RTTStats is maintained by the transport and updated before OnRTTSample.
type RTTStats interface {
	SmoothedRTT() time.Duration
	MinRTT() time.Duration
}

// AckedPacket describes a packet newly acknowledged by the receiver.
type AckedPacket struct {
	Seq     uint64
	Size    int
	SentAt  Time
	Arrival Time // receiver clock, zero if unknown
}

// Controller is a congestion controller.
//
// For each feedback report (ACK frame or RTCP report), the transport calls
// OnRTTSample, OnECNCE, OnPacketLost, OnSpuriousLoss and OnPacketAcked, in this order.
// Sequence numbers must increase in send order.
type Controller interface {
	// OnPacketSent is called for every sent packet. inFlight is false for packets
	// that don't count towards bytes in flight.
	OnPacketSent(now Time, seq uint64, size int, inFlight bool)
	// CanSend reports whether the congestion window allows sending.
	CanSend(bytesInFlight int) bool
	CongestionWindow() int
	// HasPacingBudget reports whether the pacer allows sending a full-size packet now.
	HasPacingBudget(now Time) bool
	// TimeUntilSend returns when the next packet may be sent. ok is false if
	// there is no pacing delay.
	TimeUntilSend() (t Time, ok bool)
	// PacingRate returns the target rate for the application in bit/s, or 0 if unknown.
	PacingRate() uint64
	SetMaxDatagramSize(size int)

	// OnRTTSample is called at most once per feedback report, for the largest
	// newly acknowledged packet. RTTStats is already updated.
	OnRTTSample(sentAt, now Time, rtt time.Duration)
	// OnECNCE is called when a feedback report increases the ECN-CE count.
	OnECNCE(largestAcked uint64)
	OnPacketLost(seq uint64, size int)
	// OnSpuriousLoss is called when a packet declared lost is acknowledged.
	OnSpuriousLoss(seq uint64)
	OnPacketAcked(p AckedPacket, priorInFlight int)
}

// ArrivalRTTSampler optionally accepts the receiver's arrival timestamp for
// the same packet used to sample RTT. Transports use it in place of
// Controller.OnRTTSample when they have that timestamp. RTT, including any
// feedback delay, uses the sender's clock. Arrival uses the receiver's clock.
type ArrivalRTTSampler interface {
	OnRTTSampleWithArrival(sentAt, now Time, rtt time.Duration, arrival Time)
}

// Config configures a controller.
type Config struct {
	RTT             RTTStats
	MaxDatagramSize int
	Tracer          Tracer // may be nil
}

// Tracer receives controller events. It timestamps them itself.
type Tracer interface {
	Event(e Event)
}

// Event is a controller event.
type Event interface {
	Name() string
}

// Field is a key/value pair of an event. Value is one of float64, int64,
// string, bool or time.Duration.
type Field struct {
	Key   string
	Value any
}

// FieldsEvent is an event that exposes its payload as generic fields.
type FieldsEvent interface {
	Event
	Fields() []Field
}

// StateUpdated is emitted when the controller changes its state.
type StateUpdated struct {
	Old, New string
	Trigger  string
}

func (StateUpdated) Name() string { return "congestion_state_updated" }

// CopaUpdated is emitted by Copa once per RTT.
type CopaUpdated struct {
	RTTStanding time.Duration
	RTTMin      time.Duration
	Velocity    float64
	Direction   string
	InvDelta    float64
}

func (CopaUpdated) Name() string { return "copa:updated" }

func (e CopaUpdated) Fields() []Field {
	return []Field{
		{"rtt_standing", e.RTTStanding},
		{"rtt_min", e.RTTMin},
		{"velocity", e.Velocity},
		{"direction", e.Direction},
		{"inv_delta", e.InvDelta},
	}
}

// GCCDelayDetectorUpdated is emitted by GCC when the delay detector ran.
type GCCDelayDetectorUpdated struct {
	ModifiedTrend  float64 // ms
	Threshold      float64 // ms
	Usage          string
	CapacityKbps   float64       // link capacity estimate, negative if unknown
	CapacityStd    float64       // kbit/s
	BaseRTT        time.Duration // windowed minimum RTT
	QueueDelay     time.Duration // queueing delay estimate, negative if unknown
	StandingQueue  bool
	QueueDraining  bool    // the queueing delay decreased over the last RTT
	QueueFloorKbps float64 // share floor for delay-based cuts during a standing queue, negative outside one
	QueueFloorHit  bool    // the share floor limited a cut during the current standing queue
}

func (GCCDelayDetectorUpdated) Name() string { return "gcc:delay_detector_updated" }

// Fields omits the capacity fields if CapacityKbps is negative, the queue
// delay if QueueDelay is negative and the floor fields if QueueFloorKbps is negative.
func (e GCCDelayDetectorUpdated) Fields() []Field {
	f := []Field{
		{"modified_trend", e.ModifiedTrend},
		{"threshold", e.Threshold},
		{"usage", e.Usage},
		{"base_rtt", e.BaseRTT},
		{"standing_queue", e.StandingQueue},
		{"queue_draining", e.QueueDraining},
	}
	if e.QueueFloorKbps >= 0 {
		f = append(f, Field{"queue_floor_kbps", e.QueueFloorKbps}, Field{"queue_floor_hit", e.QueueFloorHit})
	}
	if e.QueueDelay >= 0 {
		f = append(f, Field{"queue_delay", e.QueueDelay})
	}
	if e.CapacityKbps >= 0 {
		f = append(f, Field{"capacity_kbps", e.CapacityKbps}, Field{"capacity_std_kbps", e.CapacityStd})
	}
	return f
}

// GCCDrainTestFinished is emitted by GCC after it lowered its rate during a
// standing queue to find out whether other flows fill the queue.
type GCCDrainTestFinished struct {
	Result          string  // "own_queue", "foreign_queue" or "inconclusive"
	CapacityKbps    float64 // acked rate at the start, the link capacity if Result is "own_queue"
	StartQueueDelay time.Duration
	EndQueueDelay   time.Duration
	Duration        time.Duration
}

func (GCCDrainTestFinished) Name() string { return "gcc:drain_test_finished" }

func (e GCCDrainTestFinished) Fields() []Field {
	return []Field{
		{"result", e.Result},
		{"capacity_kbps", e.CapacityKbps},
		{"start_queue_delay", e.StartQueueDelay},
		{"end_queue_delay", e.EndQueueDelay},
		{"duration", e.Duration},
	}
}
