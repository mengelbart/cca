# Evaluation

The eval module runs the cca controllers over [netsim](https://github.com/mengelbart/netsim)
against the local cca tree. `internal/sim` in the cca module stays the fast tier for unit-level
scenario tests.

```sh
go test -run 'TestWebRTC/gcc-twcc/reno-20s' .     # one profile and scenario
go test -run 'TestRoQ/cc=copa/datagram/' .        # one QUIC controller and RoQ mode
scripts/run.sh webrtc 5                           # all WebRTC profiles, encoder seeds 1-5
scripts/run.sh quic 3 'TestRoQ/cc=copa/'          # Copa over QUIC
scripts/plot.py gcc=out/webrtc@gcc-twcc copa=out/quic@cc=copa
scripts/matrix.py out/suite-<commit>              # markdown matrix of all runs with this prefix
scripts/report.py out/suite-<commit>              # HTML matrix and time series per scenario
scripts/suite.sh                                  # everything at HEAD, then matrix and report
```

QUIC runs use the quic-go fork with the cca controllers (`cc=copa`, `cc=gcc`, `cc=reno`), pulled
in by a replace directive in `go.mod`. The fork's cca dependency also resolves to the local tree.

Runs are not deterministic. WebRTC runs with constant capacity repeat per seed, but capacity
changes, cross traffic and QUIC make results vary between runs of the same seed. Compare
results as ranges or medians over several runs.

RoQ runs write qlogs only if `QLOGDIR` is set. No script reads them, and a full `TestRoQ` run
writes several GB, so point it at a directory on disk.

`scripts/suite.sh` runs all profiles and scenarios at the current commit and builds the matrix
from that run, so each matrix records the state of the implementation at that commit. Its
outputs are named `suite-<commit>`, or `suite-dirty-<commit>` with uncommitted changes, and
`out/<label>.info` records the commit and feedback settings.

## Profiles

A profile is a controller together with the feedback it gets from its transport. Each
controller has to perform well under the profiles it is deployed with, not under all of them.

| Profile | Transport | Feedback | Status |
|---|---|---|---|
| `gcc-twcc`, `gcc-ccfb` | WebRTC (pion) | Batched reports with receive timestamps | Target for WebRTC |
| `copa-twcc`, `copa-ccfb` | WebRTC (pion) | Batched reports with receive timestamps | Comparison |
| `bwe-twcc`, `bwe-ccfb` | WebRTC (pion) | pion/bwe GCC | Baseline |
| `legacy-twcc`, `legacy-ccfb` | WebRTC (pion) | Legacy GCC of pion/interceptor with its own pacer | Baseline |
| `TestRoQ/cc=copa` | RoQ over QUIC (stands in for MoQ) | QUIC acks, RTT and ack delay only | Target for MoQ |
| `TestRoQ/cc=gcc`, `TestRoQ/cc=reno` | RoQ over QUIC | QUIC acks | Comparison |
| `oracle` | WebRTC (pion) | None, sends at 0.9 of the known link capacity | Delay floor |

RoQ runs in four modes: `datagram` and `stream-per-frame`, each with and without a 200 ms
frame deadline.

Without a frame deadline, the RoQ sender lowers the encoder target while more than 500 ms of data
waits to be sent, with the same rule as `cca/pion`. `stream-per-frame` also queues frames in the
sender, so that blocked stream writes do not delay the encoder.

The receiver's feedback interval is set with `NETSIM_FB_INTERVAL`. Some scenarios also have a
variant with a fixed feedback interval that overrides it, named `<scenario>,fb=<interval>`. The
variants run only for the WebRTC controllers. RoQ and `oracle` do not use this feedback, so
their result is that of the base scenario and the matrix shows `-`. A variant is skipped if
`NETSIM_FB_INTERVAL` is set to its interval, since it would repeat the base scenario.

## Results matrix

The matrix has scenario phases as rows and profiles as columns. Each cell shows the range over
seeds or runs of utilization and p95 delay, and a rating by the pass criteria below.

### Pass criteria

Each run is rated pass, marginal or fail per phase, and the cell gets the median rating of its
runs, so a single unlucky run does not flip it. `scripts/rating.py` implements the table, and
`matrix.py` and `report.py` show the ratings. The thresholds are tuned against the suite
results and still a draft.

Utilization is measured against the usable rate, the minimum of the capacity and the encoder's
maximum rate (1.5 Mbit/s, 15 Mbit/s in `rate=3Mbps`, `rate=10Mbps` and the staircases). The
delay limits are margins on the p95 frame delay over the floor, the median p95 of the `oracle`
profile in the same scenario phase. The oracle follows the link capacity without queuing, so its
delay is the path delay plus what the frames add by their size and pacing, about 30 to 55 ms
above the one-way delay at p95. Without oracle runs the floor falls back to the one-way delay
plus 50 ms, and the scripts print a warning. Feedback interval variants use the floor of their
base scenario, so run the oracle over the base scenario to rate them.
The limits do not depend on the buffer depth, so a controller that fills a deep drop-tail queue
fails even though the queue bounds its delay. During Reno the oracle does not back off and sees
the full queue, so the floor holds Reno's queuing delay and the margins count only the delay a
controller adds on top, such as frames waiting at the sender. After Reno leaves, the oracle
drains Reno's queue at a tenth of the capacity, which raises its p95 for seconds, so that phase
has no delay limit.

The oracle sends at 0.9 of the capacity, so steady state passes from 0.8. The steady delay
margins separate GCC on a drop-tail queue (60 to 110 ms over the floor, 30 ms with CoDel) from
a controller that fills a 10 BDP queue (about 400 ms).

Phases that start with more usable rate, after a step up or after Reno leaves, are rated by
the recovery time: the time from the phase start until the received rate, averaged over 1 s,
first reaches 0.8 of the usable rate (`recovery` in `analyze.py`, never if it does not within
the phase). The utilization over these phases only guards against a collapse after recovery,
since a ramp of 2 s lowers it by up to 0.2 in a 5 s phase.

| Scenario type | Phases | Pass | Marginal |
|---|---|---|---|
| Steady state (`bdp=10,codel`, `60s,*`) | whole run | util >= 0.8 and p95 <= floor + 100 ms | util >= 0.7 and p95 <= floor + 300 ms |
| Step (`step,*`) | before and after the drop | as steady state | as steady state |
| | reduced capacity | p95 <= floor + 250 ms | p95 <= floor + 550 ms |
| | restored capacity | recovery <= 2 s and util >= 0.7 | recovery <= 5 s and util >= 0.6 |
| Drop (`drop*`) | before the drop | as steady state | as steady state |
| | after the drop | util >= 0.8 and p95 <= floor + 250 ms | util >= 0.7 and p95 <= floor + 550 ms |
| Step up (`step-up,*`) | before the rise | as steady state | as steady state |
| | after the rise | as restored capacity | as restored capacity |
| Staircase | each step | util >= 0.8 and p95 <= floor + 250 ms | util >= 0.6 and p95 <= floor + 550 ms |
| | steps up, in addition | recovery <= 2 s | recovery <= 5 s |
| Cross traffic (`reno-*`) | before Reno | as steady state | as steady state |
| | during Reno | util >= 0.3 (no starvation) and p95 <= floor + 250 ms | util >= 0.15 and p95 <= floor + 550 ms |
| | after Reno | recovery <= 2 s and util >= 0.7 | recovery <= 5 s and util >= 0.6 |
| Loss (`loss=*`) | whole run | util >= 0.8 and p95 <= floor + 100 ms | util >= 0.6 and p95 <= floor + 300 ms |

The RoQ profiles use the same floor and margins as WebRTC.

The deadline variants drop frames older than 200 ms at the sender, and the p95 counts only
received frames, so it hides part of the delay. Compare a deadline variant only together with
its lost frames.

The `undecodable` and `freeze` metrics of `analyze.py` are informational and not part of the
ratings. The encoder only sends keyframes on rate changes above 10%, so a single loss can leave
the rest of a run undecodable.

## Scenarios

The base path is 1.25 Mbit/s with 20 ms one-way delay in both directions and a drop-tail
queue, unless stated otherwise. The BDP is that of the 40 ms RTT.

Each scenario has a one-line description in `scenario_test.go`, which the tests write to
`<test>_desc.txt` and the HTML report shows under the scenario name.

| Scenario | Duration | What it covers |
|---|---|---|
| `bdp=10,codel` | 10 s | CoDel AQM |
| `60s,bdp=2`, `60s,bdp=10` | 60 s | Constant capacity, different buffer depths |
| `120s,bdp=2`, also `fb=20ms` | 120 s | Long run with a queue that may never drain, min RTT refresh |
| `60s,rtt=1ms,rate=1.25Mbps`, `60s,rtt=1ms,rate=10Mbps` | 60 s | Very short RTT |
| `60s,rtt=1ms,rate=3Mbps` | 60 s | Very short RTT, large feedback batches at the default 100 ms (#36) |
| `60s,rate=3Mbps`, also `fb=50ms` | 60 s | 3 Mbit/s, 40 ms RTT, 100 ms queue, Copa underuse |
| `step,bdp=1` | 15 s | Capacity halves from 5 to 10 s, stale capacity estimate after the rise |
| `step-up,bdp=1` | 60 s | Capacity doubles from 0.625 to 1.25 Mbit/s at 40 s, stale capacity estimate |
| `drop,queue=200ms`, also `fb=50ms` | 80 s | Capacity drops from 1.25 Mbit/s to 320 kbit/s at 20 s, own standing queue (#43) |
| `drop=450kbps,queue=80ms`, also `fb=50ms` | 80 s | Capacity drops from 1.25 Mbit/s to 450 kbit/s at 20 s, short own standing queue (#43) |
| `staircase,forwardOWD=50ms` and `100ms` | 100 s | RFC 8867 staircase, 300 ms queue |
| `reno-20s,bdp=1`, `reno-20s,bdp=10` | 20 s | QUIC Reno from 5 to 15 s, recovery after it leaves (#37) |
| `reno-60s,bdp=2`, `reno-60s,bdp=10` | 60 s | QUIC Reno from 20 to 40 s, starvation (#32) |
| `loss=1%,bdp=2` | 60 s | 1% random loss after the bottleneck |
