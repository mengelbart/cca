package eval

import (
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mengelbart/cca/eval/internal/quic"
	"github.com/mengelbart/netsim"
	"github.com/mengelbart/netsim/delay"
	"github.com/mengelbart/netsim/loss"
	"github.com/mengelbart/netsim/ratelimit"
	"github.com/mengelbart/syncodec"
	"github.com/stretchr/testify/assert"
)

// scenario is a media path setup shared by the WebRTC and RoQ tests.
type scenario struct {
	name string
	// desc is a one-line summary of the path and events for the report.
	desc     string
	forward  pathFactory
	backward pathFactory
	duration time.Duration
	// link is the forward capacity over time, starting with the initial rate at 0.
	link []ratelimit.Step
	// cross is a bulk QUIC Reno flow on the forward path, if set.
	cross *crossTraffic
	// encoderOptions override the default media generator settings.
	encoderOptions []syncodec.Option
	// feedbackIntervals adds a variant per WebRTC receiver feedback interval,
	// see withFeedbackVariants.
	feedbackIntervals []time.Duration
	// feedbackInterval overrides $NETSIM_FB_INTERVAL in a variant.
	feedbackInterval time.Duration
}

// crossTraffic is a bulk QUIC flow that sends from start for duration.
type crossTraffic struct {
	start    time.Duration
	duration time.Duration
}

// mediaScenarios returns the scenarios that every profile runs.
func mediaScenarios() []scenario {
	bw := float64(1_250_000) // bit/s
	owd := 20 * time.Millisecond
	bdp := int(2 * bw / 8 * owd.Seconds()) // bytes
	constant := []ratelimit.Step{{Bitrate: bw}}
	steps := []ratelimit.Step{
		{At: 5 * time.Second, Bitrate: bw / 2},
		{At: 10 * time.Second, Bitrate: bw},
	}
	stepUp := []ratelimit.Step{{At: 40 * time.Second, Bitrate: bw}}
	drop := []ratelimit.Step{{At: 20 * time.Second, Bitrate: 320_000}}
	smallDrop := []ratelimit.Step{{At: 20 * time.Second, Bitrate: 450_000}}
	// RFC 8867 Sections 4.2, 4.3, and 5.1 define the staircase profile.
	// The encoder maximum exceeds the RFC's 1.5 Mbit/s to fill the 2.5 Mbit/s step.
	staircaseBW := float64(1_000_000) // bit/s
	// Size the fixed byte queue for 300 ms of traffic at the reference rate.
	staircaseQueue := int(staircaseBW / 8 * (300 * time.Millisecond).Seconds())
	staircaseBackward := pathFactoryFunc(50*time.Millisecond, staircaseBW, 5000, staircaseQueue, false)
	staircaseEncoder := []syncodec.Option{
		syncodec.WithInitialTargetBitrate(150_000),
		syncodec.WithReactionLatency(100 * time.Millisecond),
		syncodec.WithRateRange(150_000, 15_000_000),
	}
	staircase := []ratelimit.Step{
		{At: 40 * time.Second, Bitrate: 2.5 * staircaseBW},
		{At: 60 * time.Second, Bitrate: 0.6 * staircaseBW},
		{At: 80 * time.Second, Bitrate: staircaseBW},
	}
	lossPath := func(chance float64) pathFactory {
		base := pathFactoryFunc(owd, bw, 5000, 2*bdp, false)
		return func() []netsim.Node {
			// Drop after the bottleneck so lost packets still consume link capacity.
			return append(base(), loss.NewNode(chance))
		}
	}
	shortPath := pathFactoryFunc(500*time.Microsecond, bw, 5000, 12_500, false)
	fastPath := pathFactoryFunc(500*time.Microsecond, 10_000_000, 5000, 64_000, false)
	return []scenario{
		{
			name:     "bdp=10,codel",
			desc:     "1.25 Mbit/s, 40 ms RTT, CoDel AQM with a 10 BDP (400 ms) queue",
			forward:  codelPathFactoryFunc(owd, bw, 5000, 10*bdp),
			backward: codelPathFactoryFunc(owd, bw, 5000, 10*bdp),
			duration: 10 * time.Second,
			link:     constant,
		},
		{
			name:     "60s,bdp=2",
			desc:     "1.25 Mbit/s, 40 ms RTT, drop-tail queue of 2 BDP (80 ms)",
			forward:  pathFactoryFunc(owd, bw, 5000, 2*bdp, false),
			backward: pathFactoryFunc(owd, bw, 5000, 2*bdp, false),
			duration: 60 * time.Second,
			link:     constant,
		},
		{
			name:     "60s,bdp=10",
			desc:     "1.25 Mbit/s, 40 ms RTT, drop-tail queue of 10 BDP (400 ms)",
			forward:  pathFactoryFunc(owd, bw, 5000, 10*bdp, false),
			backward: pathFactoryFunc(owd, bw, 5000, 10*bdp, false),
			duration: 60 * time.Second,
			link:     constant,
		},
		{
			name:     "60s,rtt=1ms,rate=1.25Mbps",
			desc:     "1.25 Mbit/s, 1 ms RTT, drop-tail queue of 12.5 kB (80 ms)",
			forward:  shortPath,
			backward: shortPath,
			duration: 60 * time.Second,
			link:     constant,
		},
		{
			name:           "60s,rtt=1ms,rate=10Mbps",
			desc:           "10 Mbit/s, 1 ms RTT, drop-tail queue of 64 kB (51 ms), encoder up to 15 Mbit/s",
			forward:        fastPath,
			backward:       fastPath,
			duration:       60 * time.Second,
			link:           []ratelimit.Step{{Bitrate: 10_000_000}},
			encoderOptions: []syncodec.Option{syncodec.WithRateRange(150_000, 15_000_000)},
		},
		{
			name:     "step,bdp=1",
			desc:     "1.25 Mbit/s halves from 5 to 10 s, 40 ms RTT, drop-tail queue of 1 BDP (40 ms)",
			forward:  steppedPathFactory(owd, bw, 5000, bdp, steps),
			backward: pathFactoryFunc(owd, bw, 5000, bdp, false),
			duration: 15 * time.Second,
			link:     append([]ratelimit.Step{{Bitrate: bw}}, steps...),
		},
		{
			name:           "staircase,forwardOWD=50ms,queue=300ms",
			desc:           "RFC 8867 staircase 1, 2.5, 0.6, 1 Mbit/s every 20 s from 40 s, 50 ms forward delay, 300 ms queue, encoder up to 15 Mbit/s (RFC 1.5)",
			forward:        steppedPathFactory(50*time.Millisecond, staircaseBW, 5000, staircaseQueue, staircase),
			backward:       staircaseBackward,
			duration:       100 * time.Second,
			link:           append([]ratelimit.Step{{Bitrate: staircaseBW}}, staircase...),
			encoderOptions: staircaseEncoder,
		},
		{
			name:           "staircase,forwardOWD=100ms,queue=300ms",
			desc:           "RFC 8867 staircase 1, 2.5, 0.6, 1 Mbit/s every 20 s from 40 s, 100 ms forward delay, 300 ms queue, encoder up to 15 Mbit/s (RFC 1.5)",
			forward:        steppedPathFactory(100*time.Millisecond, staircaseBW, 5000, staircaseQueue, staircase),
			backward:       staircaseBackward,
			duration:       100 * time.Second,
			link:           append([]ratelimit.Step{{Bitrate: staircaseBW}}, staircase...),
			encoderOptions: staircaseEncoder,
		},
		{
			name:     "reno-20s,bdp=1",
			desc:     "QUIC Reno bulk flow from 5 to 15 s, 1.25 Mbit/s, 40 ms RTT, drop-tail queue of 1 BDP (40 ms)",
			forward:  pathFactoryFunc(owd, bw, 5000, bdp, false),
			backward: pathFactoryFunc(owd, bw, 5000, bdp, false),
			duration: 20 * time.Second,
			link:     constant,
			cross:    &crossTraffic{start: 5 * time.Second, duration: 10 * time.Second},
		},
		{
			name:     "reno-20s,bdp=10",
			desc:     "QUIC Reno bulk flow from 5 to 15 s, 1.25 Mbit/s, 40 ms RTT, drop-tail queue of 10 BDP (400 ms)",
			forward:  pathFactoryFunc(owd, bw, 5000, 10*bdp, false),
			backward: pathFactoryFunc(owd, bw, 5000, 10*bdp, false),
			duration: 20 * time.Second,
			link:     constant,
			cross:    &crossTraffic{start: 5 * time.Second, duration: 10 * time.Second},
		},
		{
			name:     "reno-60s,bdp=2",
			desc:     "QUIC Reno bulk flow from 20 to 40 s, 1.25 Mbit/s, 40 ms RTT, drop-tail queue of 2 BDP (80 ms)",
			forward:  pathFactoryFunc(owd, bw, 5000, 2*bdp, false),
			backward: pathFactoryFunc(owd, bw, 5000, 2*bdp, false),
			duration: 60 * time.Second,
			link:     constant,
			cross:    &crossTraffic{start: 20 * time.Second, duration: 20 * time.Second},
		},
		{
			name:     "reno-60s,bdp=10",
			desc:     "QUIC Reno bulk flow from 20 to 40 s, 1.25 Mbit/s, 40 ms RTT, drop-tail queue of 10 BDP (400 ms)",
			forward:  pathFactoryFunc(owd, bw, 5000, 10*bdp, false),
			backward: pathFactoryFunc(owd, bw, 5000, 10*bdp, false),
			duration: 60 * time.Second,
			link:     constant,
			cross:    &crossTraffic{start: 20 * time.Second, duration: 20 * time.Second},
		},
		{
			name:              "120s,bdp=2",
			desc:              "1.25 Mbit/s, 40 ms RTT, drop-tail queue of 2 BDP (80 ms)",
			forward:           pathFactoryFunc(owd, bw, 5000, 2*bdp, false),
			backward:          pathFactoryFunc(owd, bw, 5000, 2*bdp, false),
			duration:          120 * time.Second,
			link:              constant,
			feedbackIntervals: []time.Duration{20 * time.Millisecond},
		},
		{
			name:     "step-up,bdp=1",
			desc:     "Capacity rises from 0.625 to 1.25 Mbit/s at 40 s, 40 ms RTT, drop-tail queue of 1 BDP (40 ms) at 1.25 Mbit/s",
			forward:  steppedPathFactory(owd, bw/2, 5000, bdp, stepUp),
			backward: pathFactoryFunc(owd, bw, 5000, bdp, false),
			duration: 60 * time.Second,
			link:     append([]ratelimit.Step{{Bitrate: bw / 2}}, stepUp...),
		},
		{
			name:              "drop,queue=200ms",
			desc:              "Capacity drops from 1.25 Mbit/s to 320 kbit/s at 20 s, 40 ms RTT, drop-tail queue of 8 kB (200 ms after the drop)",
			forward:           steppedPathFactory(owd, bw, 5000, 8_000, drop),
			backward:          pathFactoryFunc(owd, bw, 5000, bdp, false),
			duration:          80 * time.Second,
			link:              append([]ratelimit.Step{{Bitrate: bw}}, drop...),
			feedbackIntervals: []time.Duration{50 * time.Millisecond},
		},
		{
			name:              "drop=450kbps,queue=80ms",
			desc:              "Capacity drops from 1.25 Mbit/s to 450 kbit/s at 20 s, 40 ms RTT, drop-tail queue of 4.5 kB (80 ms after the drop)",
			forward:           steppedPathFactory(owd, bw, 5000, 4_500, smallDrop),
			backward:          pathFactoryFunc(owd, bw, 5000, bdp, false),
			duration:          80 * time.Second,
			link:              append([]ratelimit.Step{{Bitrate: bw}}, smallDrop...),
			feedbackIntervals: []time.Duration{50 * time.Millisecond},
		},
		{
			name:              "60s,rate=3Mbps",
			desc:              "3 Mbit/s, 40 ms RTT, drop-tail queue of 37.5 kB (100 ms), encoder up to 15 Mbit/s",
			forward:           pathFactoryFunc(owd, 3_000_000, 5000, 37_500, false),
			backward:          pathFactoryFunc(owd, 3_000_000, 5000, 37_500, false),
			duration:          60 * time.Second,
			link:              []ratelimit.Step{{Bitrate: 3_000_000}},
			encoderOptions:    []syncodec.Option{syncodec.WithRateRange(150_000, 15_000_000)},
			feedbackIntervals: []time.Duration{50 * time.Millisecond},
		},
		{
			name:           "60s,rtt=1ms,rate=3Mbps",
			desc:           "3 Mbit/s, 1 ms RTT, drop-tail queue of 64 kB (171 ms), encoder up to 15 Mbit/s",
			forward:        pathFactoryFunc(500*time.Microsecond, 3_000_000, 5000, 64_000, false),
			backward:       pathFactoryFunc(500*time.Microsecond, 3_000_000, 5000, 64_000, false),
			duration:       60 * time.Second,
			link:           []ratelimit.Step{{Bitrate: 3_000_000}},
			encoderOptions: []syncodec.Option{syncodec.WithRateRange(150_000, 15_000_000)},
		},
		{
			name:     "loss=1%,bdp=2",
			desc:     "1% random loss after the bottleneck, 1.25 Mbit/s, 40 ms RTT, drop-tail queue of 2 BDP (80 ms)",
			forward:  lossPath(0.01),
			backward: pathFactoryFunc(owd, bw, 5000, 2*bdp, false),
			duration: 60 * time.Second,
			link:     constant,
		},
	}
}

// withFeedbackVariants returns scenarios with each one followed by its feedback
// interval variants, named <scenario>,fb=<interval>.
func withFeedbackVariants(scenarios []scenario) []scenario {
	var out []scenario
	for _, s := range scenarios {
		out = append(out, s)
		for _, d := range s.feedbackIntervals {
			v := s
			v.name = fmt.Sprintf("%s,fb=%v", s.name, d)
			v.desc = fmt.Sprintf("%s, WebRTC feedback every %d ms", s.desc, d.Milliseconds())
			v.feedbackInterval = d
			out = append(out, v)
		}
	}
	return out
}

// startCrossTraffic starts the cross traffic of s on n, if any. The returned
// function waits for it to finish and writes <test>_cross.csv to $NETSIM_OUT
// with columns start_s, end_s and rx_bps.
func startCrossTraffic(t *testing.T, n *netsim.Net, s scenario) (wait func()) {
	t.Helper()
	if s.cross == nil {
		return func() {}
	}
	client, err := n.NIC(netsim.LeftLocation, netip.MustParseAddr("10.0.0.3")).
		ListenPacket("udp4", "10.0.0.3:0")
	assert.NoError(t, err)
	server, err := n.NIC(netsim.RightLocation, netip.MustParseAddr("10.0.0.4")).
		ListenPacket("udp4", "10.0.0.4:8080")
	assert.NoError(t, err)
	ctx := t.Context()
	var received int64
	var wg sync.WaitGroup
	wg.Go(func() {
		var err error
		received, err = quic.RunServer(ctx, server)
		assert.NoError(t, err)
	})
	wg.Go(func() {
		time.Sleep(s.cross.start)
		assert.NoError(t, quic.RunClient(ctx, client, server.LocalAddr(), s.cross.duration))
	})
	return func() {
		wg.Wait()
		rate := float64(received) * 8 / s.cross.duration.Seconds()
		t.Logf("cross traffic received %d bytes, %.0f bit/s", received, rate)
		dir := os.Getenv("NETSIM_OUT")
		if dir == "" {
			return
		}
		end := s.cross.start + s.cross.duration
		csv := fmt.Sprintf("start_s,end_s,rx_bps\n%f,%f,%.0f\n", s.cross.start.Seconds(), end.Seconds(), rate)
		name := strings.ReplaceAll(t.Name(), "/", "_") + "_cross.csv"
		assert.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(csv), 0o644))
	}
}

func steppedPathFactory(owd time.Duration, bandwidth float64, burst, queueSize int, steps []ratelimit.Step) pathFactory {
	return func() []netsim.Node {
		return []netsim.Node{
			netsim.NewQueueNode(ratelimit.NewQueue(bandwidth, burst, queueSize, false, ratelimit.WithSteps(steps...))),
			netsim.NewQueueNode(delay.NewQueue(owd)),
		}
	}
}

// writeScenario writes the forward capacity of s to $NETSIM_OUT as
// <test>_link.csv with columns time_s and capacity_bps, and its description
// as <test>_desc.txt.
func writeScenario(t *testing.T, s scenario) {
	t.Helper()
	dir := os.Getenv("NETSIM_OUT")
	if dir == "" {
		return
	}
	base := filepath.Join(dir, strings.ReplaceAll(t.Name(), "/", "_"))
	assert.NoError(t, os.WriteFile(base+"_desc.txt", []byte(s.desc+"\n"), 0o644))
	var b strings.Builder
	b.WriteString("time_s,capacity_bps\n")
	for _, st := range s.link {
		fmt.Fprintf(&b, "%f,%.0f\n", st.At.Seconds(), st.Bitrate)
	}
	last := s.link[len(s.link)-1].Bitrate
	if s.cross != nil {
		fmt.Fprintf(&b, "%f,%.0f\n", s.cross.start.Seconds(), last)
		fmt.Fprintf(&b, "%f,%.0f\n", (s.cross.start + s.cross.duration).Seconds(), last)
	}
	fmt.Fprintf(&b, "%f,%.0f\n", s.duration.Seconds(), last)
	assert.NoError(t, os.WriteFile(base+"_link.csv", []byte(b.String()), 0o644))
}
