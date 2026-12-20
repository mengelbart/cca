# cca

Delay-based congestion controllers (Copa, GCC) for Go, independent of the transport.
The same code runs in quic-go (RTP over QUIC, MoQ) and in pion WebRTC applications.

Copa targets QUIC. With RTP feedback (transport-cc, RFC 8888), which reports in batches, it
builds sender-side delay at some rates, so use GCC for RTP over UDP.

The core module depends on the standard library only.

## Layout

```
cca.go          Controller interface, Time, RTTStats, Tracer, events
rtt/            RFC 9002 RTT estimator
pacer/          token bucket pacer and bandwidth type
rtpcc/          RTP sender bookkeeping and send gating, independent of the RTP stack
copa/           Copa, for QUIC
gcc/            GCC (sender-side RTT variant), including the trendline
registry/       creates controllers by name
internal/backlog/  lowers the encoder target rate while a send queue drains
internal/sim/   transport-free simulator for the copa and gcc tests, with Reno as cross traffic
pion/           pion interceptor, separate go.mod (in progress: send path only)
```

The quic-go adapter lives in the quic-go fork (`github.com/mengelbart/quic-go`, `internal/congestion`), since quic-go's internal packages can't be imported from outside. cca never imports quic-go.

## AI-written code

The controllers were written by AI (Claude Code), not in one shot but iteratively against a network simulator. Each version was run through RTP over QUIC scenarios (FIFO bottlenecks with different queue sizes, capacity steps, competing Reno flows) and compared with quic-go's Reno, pion's GCC and earlier versions on rate, link utilization, frame delay and fairness to Reno. A human set the goals and scenarios and steered between iterations.

Review the code with that in mind.

## Adding a controller

Add a constructor to `registry/registry.go`. Implement `cca.FieldsEvent` on its trace events so transports can log them (the quic-go fork maps them to qlog) without knowing the event types.
