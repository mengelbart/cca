# cca: design and plan

Status: step 1 done. Received from the quic-go session ("Standalone congestion control library") on 2026-12-10.

## Context

Two delay-based congestion controllers (Copa, GCC) were built in the quic-go fork
(`github.com/mengelbart/quic-go`, branch `netsim-cc-experiments`, dir `internal/congestion/`).
They move into this repo so the same code runs in quic-go (RTP over QUIC, MoQ) and in a pion WebRTC application.

- pion/bwe is not used. Its API (OnAck with departure/arrival, OnLoss, OnFeedback(ts, rtt) -> target rate) is a reference only. These controllers also need send events, a window and pacing.
- Sources (read via `git show netsim-cc-experiments:<path>` in `~/src/github.com/mengelbart/quic-go`):
  - `internal/congestion/`: `copa_sender.go`, `gcc_sender.go`, `gcc_trendline.go`, `pacer.go`, `bandwidth.go`, `copa_sim_test.go`, `gcc_sim_test.go`, `gcc_step_test.go`
  - `internal/utils/rtt_stats.go` (RTT estimator)
- Frozen versions:
  - Copa v6 = `db33c1c1` (algorithm fully described in the commit message of `27b77afd`)
  - GCC v11 = `66ee7f61`

## Goals

1. The same algorithm code runs in quic-go and pion.
2. Step 1 is a pure extraction. The quic-go fork using cca must reproduce the current netsim results (Copa v6, GCC v11). No algorithm changes during the move.
3. The core module depends on the standard library only.

## Layout

```
github.com/mengelbart/cca          core module, stdlib only
  cca.go                           Controller interface, Time, RTTStats, Tracer, events
  rtt/                             RFC 9002 RTT estimator (port of internal/utils/rtt_stats.go)
  pacer/                           token-bucket pacer and bandwidth type (port of pacer.go, bandwidth.go)
  copa/                            Copa v6
  gcc/                             GCC v11 (sender-side RTT variant), including the trendline
  internal/sim/                    transport-free simulator from *_sim_test.go, shared by copa and gcc tests,
                                   plus a port of quic-go's Reno as cross traffic
github.com/mengelbart/cca/pion     separate go.mod, pion interceptor (step 3)
```

The quic-go adapter lives in the quic-go fork, since its internal packages can't be imported from outside. cca never imports quic-go.

## Core types

```go
package cca

// Time is a monotonic timestamp in ns with an arbitrary epoch. It may be negative (synctest). Zero means unset.
type Time int64 // methods: Add, Sub, Before, After, IsZero

// RTTStats is maintained by the transport. quic-go passes *utils.RTTStats, pion uses rtt.Estimator.
type RTTStats interface {
	SmoothedRTT() time.Duration
	MinRTT() time.Duration
}

type AckedPacket struct {
	Seq     uint64
	Size    int
	SentAt  Time
	Arrival Time // receiver clock, zero if unknown (QUIC)
}

type Controller interface {
	// sending
	OnPacketSent(now Time, seq uint64, size int, inFlight bool)
	CanSend(bytesInFlight int) bool
	CongestionWindow() int
	HasPacingBudget(now Time) bool
	TimeUntilSend() (Time, bool) // ok=false: no pacing wait, send now
	PacingRate() uint64  // bit/s, target rate for the application, 0 if unknown
	SetMaxDatagramSize(size int)

	// feedback, called in THIS order for each feedback report (ACK frame or RTCP report)
	OnRTTSample(sentAt, now Time, rtt time.Duration) // RTTStats already updated
	OnECNCE(largestAcked uint64)
	OnPacketLost(seq uint64, size int)
	OnSpuriousLoss(seq uint64)
	OnPacketAcked(p AckedPacket, priorInFlight int)
}

type Config struct {
	RTT             RTTStats
	MaxDatagramSize int
	Tracer          Tracer // may be nil
}

type Tracer interface{ Event(e Event) } // the tracer timestamps events itself
type Event interface{ Name() string }
```

Constructors: `copa.New(cca.Config) *copa.Sender`, `gcc.New(cca.Config) *gcc.Sender`.

## Mapping from quic-go's SendAlgorithm

- `monotime.Time` -> `cca.Time` (same semantics, plain cast). `protocol.ByteCount` / `PacketNumber` -> `int` / `uint64`.
- `protocol.InvalidPacketNumber` (used as the recovery epoch) -> explicit "unset" bool.
- `*utils.RTTStats` -> `cca.RTTStats`. `utils.DefaultInitialRTT` -> `cca.DefaultInitialRTT = 100ms`.
- `OnPacketSent(t, pn, bytes, isRetransmittable)` -> `OnPacketSent(t, seq, size, inFlight)`.
- `OnPacketAcked(pn, ackedBytes, priorInFlight)` -> `OnPacketAcked(AckedPacket, prior)`.
- `OnCongestionEvent(pn)` -> `OnPacketLost`. `OnECNCongestionEvent` -> `OnECNCE`. `GetCongestionWindow` -> `CongestionWindow`.
- `MaybeExitSlowStart` is dropped (no-op in both controllers).
- qlog events become cca events via the Tracer.
- Event order matters. quic-go's `receivedAck` calls OnRTTSample, then ECN, then losses, then spurious losses, then OnPacketAcked per packet. Copa's OnPacketAcked reads `lastAckTime`, which OnRTTSample sets. OnRTTSample is called once per ACK, for the largest newly acked packet when it advanced, and only in 1-RTT.
- Seq must increase in send order. Both controllers use it as a recovery epoch: losses of packets sent before the last decrease are ignored.

## Events

Replace the qlog types. The quic-go adapter maps them back to qlog.

- `StateUpdated{Old, New, Trigger string}`
  - Copa states: `slow_start`, `default`, `competitive`, `drain_probe`
  - GCC states: `increase`, `hold`, `decrease`
  - Triggers as in the `27b77afd` commit message
- `CopaUpdated{RTTStanding, RTTMin time.Duration; Velocity float64; Direction string; InvDelta float64}`
- `GCCDelayDetectorUpdated{ModifiedTrend, Threshold float64 (ms); Usage string; CapacityKbps float64 (negative if unknown); CapacityStd float64}`
- Keep `Name()` values `copa:updated` and `gcc:delay_detector_updated` so the existing netsim qlog tooling keeps working.

## Steps

1. [x] **Core extraction** (this repo): `cca.go`, `rtt`, `pacer`, `copa`, `gcc` and the sims. Ported sim tests must pass with the same thresholds. Keep the algorithm code as close to a mechanical port as possible.
2. [ ] **quic-go adapter** (quic-go session): thin adapter in `internal/congestion` that wraps `cca.Controller` as `SendAlgorithm` and maps Tracer to qlog. Validate with netsim against the Copa v6 and GCC v11 numbers.
3. [ ] **pion interceptor** in `cca/pion`, see below.

### Pion adapter (step 3)

- `BindLocalStream` assigns the transport-wide seq (unwrapped to uint64), records departure and size, and calls OnPacketSent. Packets go through a send queue paced by HasPacingBudget/TimeUntilSend and gated by CanSend (Copa needs the window).
- `BindRTCPReader` parses feedback. Prefer RFC 8888 (CCFB): RTT = report arrival - departure - arrival-time offset, which is accurate, and it carries ECN. TWCC has no report timestamp, so its RTT includes the feedback batching delay.
- Loss detection lives in the adapter and mirrors QUIC: packet threshold 3, time threshold 9/8 RTT. A "lost" packet later reported received is reported as a spurious loss.
- `rtt.Estimator` is fed the raw RTT, with the arrival-time offset as the ack delay.
- `PacingRate()` is the encoder target, as for RoQ in netsim, which EWMA-smooths it.
- Expect re-tuning. Feedback every 50-100ms is much burstier than QUIC ACKs, so try a ~20ms feedback interval first.

## Caveats carried over

- GCC's standing-queue check uses the all-time MinRTT, so a real path RTT increase looks like a queue. Fix later with a windowed min inside gcc, not during the extraction.
- With negative times, never compare against a zero Time for "send now" or unset timestamps. Sims should use negative start times too.
- GCC keeps its own token bucket (rate budget) on top of the pacer. Copa paces at 2x cwnd/RTTstanding with 2-packet bursts (pacer `maxBurstPackets`).

## Interface decisions

- `TimeUntilSend()` returns `(Time, bool)`, ok=false means no pacing wait. The pacer and GCC's rate bucket use the bool internally, never a zero comparison. Only the quic-go adapter maps `(_, false)` to monotime 0, since quic-go's connection uses `pacingDeadline == 0` as "send immediately".
- `PacingRate()` stays a raw `uint64` in bit/s (matches quic-go's `ConnectionStats.PacingRate`, the qlog `pacing_rate` field and netsim). The pacer's bandwidth type is internal to `pacer/` and the controllers.
- `OnSpuriousLoss(seq)` carries no size. Copa's is a no-op, GCC only decrements its loss counter for the loss-rate window. Neither undoes a reduction.

## Workflow

- netsim tests run on committed snapshots: one commit per version to be tested, never amend tested commits.
- Mathis pushes from outside the sandbox.
- After step 1 is committed, send the module path and commit hash to the quic-go session so it can wire up the adapter.
