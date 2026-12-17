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
	name     string
	forward  pathFactory
	backward pathFactory
	duration time.Duration
	// link is the forward capacity over time, starting with the initial rate at 0.
	link []ratelimit.Step
	// cross is a bulk QUIC Reno flow on the forward path, if set.
	cross *crossTraffic
	// encoderOptions override the default media generator settings.
	encoderOptions []syncodec.Option
}

// crossTraffic is a bulk QUIC flow that sends from start for duration.
type crossTraffic struct {
	start    time.Duration
	duration time.Duration
}

func mediaScenarios() []scenario {
	bw := float64(1_250_000) // bit/s
	owd := 20 * time.Millisecond
	bdp := int(2 * bw / 8 * owd.Seconds()) // bytes
	constant := []ratelimit.Step{{Bitrate: bw}}
	steps := []ratelimit.Step{
		{At: 5 * time.Second, Bitrate: bw / 2},
		{At: 10 * time.Second, Bitrate: bw},
	}
	// RFC 8867 Sections 4.2, 4.3, and 5.1 define the staircase profile.
	staircaseBW := float64(1_000_000) // bit/s
	// Size the fixed byte queue for 300 ms of traffic at the reference rate.
	staircaseQueue := int(staircaseBW / 8 * (300 * time.Millisecond).Seconds())
	staircaseBackward := pathFactoryFunc(50*time.Millisecond, staircaseBW, 5000, staircaseQueue, false)
	staircaseEncoder := []syncodec.Option{
		syncodec.WithInitialTargetBitrate(150_000),
		syncodec.WithReactionLatency(100 * time.Millisecond),
	}
	staircase := []ratelimit.Step{
		{At: 40 * time.Second, Bitrate: 2.5 * staircaseBW},
		{At: 60 * time.Second, Bitrate: 0.6 * staircaseBW},
		{At: 80 * time.Second, Bitrate: staircaseBW},
	}
	const (
		lossBW  = 50_000_000 // bit/s
		lossOWD = 10 * time.Millisecond
	)
	lossQueue := int(2 * (lossBW / 8) * (2 * lossOWD).Seconds()) // two BDPs in bytes
	lossBasePath := pathFactoryFunc(lossOWD, lossBW, 5000, lossQueue, false)
	lossPath := func(chance float64) pathFactory {
		return func() []netsim.Node {
			// Drop after the bottleneck so lost packets still consume link capacity.
			return append(lossBasePath(), loss.NewNode(chance))
		}
	}
	lossLink := []ratelimit.Step{{Bitrate: lossBW}}
	lossCross := &crossTraffic{start: 20 * time.Second, duration: 20 * time.Second}
	shortPath := pathFactoryFunc(500*time.Microsecond, bw, 5000, 12_500, false)
	fastPath := pathFactoryFunc(500*time.Microsecond, 10_000_000, 5000, 64_000, false)
	return []scenario{
		{
			name:     "bdp=1,headDrop=false",
			forward:  pathFactoryFunc(owd, bw, 5000, bdp, false),
			backward: pathFactoryFunc(owd, bw, 5000, bdp, false),
			duration: 10 * time.Second,
			link:     constant,
		},
		{
			name:     "bdp=2,headDrop=false",
			forward:  pathFactoryFunc(owd, bw, 5000, 2*bdp, false),
			backward: pathFactoryFunc(owd, bw, 5000, 2*bdp, false),
			duration: 10 * time.Second,
			link:     constant,
		},
		{
			name:     "bdp=2,codel",
			forward:  codelPathFactoryFunc(owd, bw, 5000, 2*bdp),
			backward: codelPathFactoryFunc(owd, bw, 5000, 2*bdp),
			duration: 10 * time.Second,
			link:     constant,
		},
		{
			name:     "bdp=10,headDrop=false",
			forward:  pathFactoryFunc(owd, bw, 5000, 10*bdp, false),
			backward: pathFactoryFunc(owd, bw, 5000, 10*bdp, false),
			duration: 10 * time.Second,
			link:     constant,
		},
		{
			name:     "bdp=10,codel",
			forward:  codelPathFactoryFunc(owd, bw, 5000, 10*bdp),
			backward: codelPathFactoryFunc(owd, bw, 5000, 10*bdp),
			duration: 10 * time.Second,
			link:     constant,
		},
		{
			name:     "60s,bdp=2,headDrop=false",
			forward:  pathFactoryFunc(owd, bw, 5000, 2*bdp, false),
			backward: pathFactoryFunc(owd, bw, 5000, 2*bdp, false),
			duration: 60 * time.Second,
			link:     constant,
		},
		{
			name:     "60s,rtt=1ms,rate=1.25Mbps",
			forward:  shortPath,
			backward: shortPath,
			duration: 60 * time.Second,
			link:     constant,
		},
		{
			name:           "60s,rtt=1ms,rate=10Mbps",
			forward:        fastPath,
			backward:       fastPath,
			duration:       60 * time.Second,
			link:           []ratelimit.Step{{Bitrate: 10_000_000}},
			encoderOptions: []syncodec.Option{syncodec.WithRateRange(150_000, 15_000_000)},
		},
		{
			name:     "60s,bdp=10,headDrop=false",
			forward:  pathFactoryFunc(owd, bw, 5000, 10*bdp, false),
			backward: pathFactoryFunc(owd, bw, 5000, 10*bdp, false),
			duration: 60 * time.Second,
			link:     constant,
		},
		{
			name:     "step,bdp=1,headDrop=false",
			forward:  steppedPathFactory(owd, bw, 5000, bdp, steps),
			backward: pathFactoryFunc(owd, bw, 5000, bdp, false),
			duration: 15 * time.Second,
			link:     append([]ratelimit.Step{{Bitrate: bw}}, steps...),
		},
		{
			name:           "staircase,forwardOWD=50ms,queue=300ms",
			forward:        steppedPathFactory(50*time.Millisecond, staircaseBW, 5000, staircaseQueue, staircase),
			backward:       staircaseBackward,
			duration:       100 * time.Second,
			link:           append([]ratelimit.Step{{Bitrate: staircaseBW}}, staircase...),
			encoderOptions: staircaseEncoder,
		},
		{
			name:           "staircase,forwardOWD=100ms,queue=300ms",
			forward:        steppedPathFactory(100*time.Millisecond, staircaseBW, 5000, staircaseQueue, staircase),
			backward:       staircaseBackward,
			duration:       100 * time.Second,
			link:           append([]ratelimit.Step{{Bitrate: staircaseBW}}, staircase...),
			encoderOptions: staircaseEncoder,
		},
		{
			name:     "reno-20s,bdp=1,headDrop=false",
			forward:  pathFactoryFunc(owd, bw, 5000, bdp, false),
			backward: pathFactoryFunc(owd, bw, 5000, bdp, false),
			duration: 20 * time.Second,
			link:     constant,
			cross:    &crossTraffic{start: 5 * time.Second, duration: 10 * time.Second},
		},
		{
			name:     "reno-20s,bdp=10,headDrop=false",
			forward:  pathFactoryFunc(owd, bw, 5000, 10*bdp, false),
			backward: pathFactoryFunc(owd, bw, 5000, 10*bdp, false),
			duration: 20 * time.Second,
			link:     constant,
			cross:    &crossTraffic{start: 5 * time.Second, duration: 10 * time.Second},
		},
		{
			name:     "reno-60s,bdp=2,headDrop=false",
			forward:  pathFactoryFunc(owd, bw, 5000, 2*bdp, false),
			backward: pathFactoryFunc(owd, bw, 5000, 2*bdp, false),
			duration: 60 * time.Second,
			link:     constant,
			cross:    &crossTraffic{start: 20 * time.Second, duration: 20 * time.Second},
		},
		{
			name:     "reno-60s,bdp=10,headDrop=false",
			forward:  pathFactoryFunc(owd, bw, 5000, 10*bdp, false),
			backward: pathFactoryFunc(owd, bw, 5000, 10*bdp, false),
			duration: 60 * time.Second,
			link:     constant,
			cross:    &crossTraffic{start: 20 * time.Second, duration: 20 * time.Second},
		},
		{
			name:     "loss=0.5%,bdp=2",
			forward:  lossPath(0.005),
			backward: lossBasePath,
			duration: 60 * time.Second,
			link:     lossLink,
			cross:    lossCross,
		},
		{
			name:     "loss=2%,bdp=2",
			forward:  lossPath(0.02),
			backward: lossBasePath,
			duration: 60 * time.Second,
			link:     lossLink,
			cross:    lossCross,
		},
	}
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

// writeLink writes the forward capacity of s to $NETSIM_OUT as
// <test>_link.csv with columns time_s and capacity_bps.
func writeLink(t *testing.T, s scenario) {
	t.Helper()
	dir := os.Getenv("NETSIM_OUT")
	if dir == "" {
		return
	}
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
	name := strings.ReplaceAll(t.Name(), "/", "_") + "_link.csv"
	assert.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(b.String()), 0o644))
}
