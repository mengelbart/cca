package eval

import (
	"math"
	"net/netip"
	"os"
	"strconv"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mengelbart/cca/eval/internal/media"
	"github.com/mengelbart/cca/eval/internal/webrtc"
	"github.com/mengelbart/netsim"
	"github.com/mengelbart/syncodec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// profile is a controller with the feedback format it runs with over WebRTC.
type profile struct {
	name   string
	cca    string // cca controller name, empty for pion/bwe GCC
	fb     webrtc.Feedback
	legacy bool // pion/interceptor GCC
	oracle bool // follow oracleShare of the link capacity without a controller
}

// oracleShare is the share of the link capacity the oracle profile sends at.
const oracleShare = 0.9

var webrtcProfiles = []profile{
	{name: "gcc-twcc", cca: "gcc", fb: webrtc.FeedbackTWCC},
	{name: "gcc-ccfb", cca: "gcc", fb: webrtc.FeedbackCCFB},
	{name: "copa-twcc", cca: "copa", fb: webrtc.FeedbackTWCC},
	{name: "copa-ccfb", cca: "copa", fb: webrtc.FeedbackCCFB},
	{name: "bwe-twcc", fb: webrtc.FeedbackTWCC},
	{name: "bwe-ccfb", fb: webrtc.FeedbackCCFB},
	{name: "legacy-twcc", fb: webrtc.FeedbackTWCC, legacy: true},
	{name: "legacy-ccfb", fb: webrtc.FeedbackCCFB, legacy: true},
	{name: "oracle", fb: webrtc.FeedbackTWCC, oracle: true},
}

// TestWebRTC runs every profile over every media scenario and its feedback
// interval variants, which the oracle skips. Select subsets with
// -run, such as TestWebRTC/gcc-twcc/reno. NETSIM_FB_INTERVAL sets the
// receiver's feedback interval, such as 20ms, NETSIM_SEED seeds the encoder.
// NETSIM_RATE_SMOOTHING overrides the cca/pion target rate EWMA weight, the
// value match-roq selects the weight with RoQ's nominal half-life.
func TestWebRTC(t *testing.T) {
	for _, p := range webrtcProfiles {
		t.Run(p.name, func(t *testing.T) { testWebRTC(t, p) })
	}
}

func testWebRTC(t *testing.T, p profile) {
	fb, ccaName := p.fb, p.cca
	var envInterval time.Duration
	seed := encoderSeed(t)
	if v := os.Getenv("NETSIM_FB_INTERVAL"); v != "" {
		d, err := time.ParseDuration(v)
		require.NoError(t, err)
		envInterval = d
	}
	scenarios := mediaScenarios()
	if !p.oracle {
		scenarios = withFeedbackVariants(scenarios)
	}
	for _, tc := range scenarios {
		interval := envInterval
		if tc.feedbackInterval > 0 {
			if tc.feedbackInterval == envInterval {
				continue // same as the base scenario
			}
			interval = tc.feedbackInterval
		}
		t.Run(tc.name, func(t *testing.T) {
			senderOpts := rateSmoothingOptions(t, ccaName, interval)
			synctest.Test(t, func(t *testing.T) {
				n := netsim.NewNet(tc.forward(), tc.backward())
				linkStart := time.Now()
				senderConn, err := n.NIC(netsim.LeftLocation, netip.MustParseAddr("10.0.0.1")).
					ListenPacket("udp4", "10.0.0.1:0")
				assert.NoError(t, err)
				receiverConn, err := n.NIC(netsim.RightLocation, netip.MustParseAddr("10.0.0.2")).
					ListenPacket("udp4", "10.0.0.2:0")
				assert.NoError(t, err)

				senderSig, receiverSig := webrtc.NewSignalingPair(50 * time.Millisecond)
				waitCross := startCrossTraffic(t, n, tc)
				ctx := t.Context()
				var wg sync.WaitGroup
				var stats webrtc.ReceiverStats
				rec := media.NewRecorder()
				wg.Go(func() {
					var err error
					stats, err = webrtc.RunReceiver(ctx, receiverConn, receiverSig,
						webrtc.WithReceiverFeedback(fb),
						webrtc.WithReceiverFeedbackInterval(interval),
						webrtc.WithReceiverRecorder(rec))
					assert.NoError(t, err)
				})
				gen, err := syncodec.NewStatisticalGenerator(append([]syncodec.Option{
					syncodec.WithInitialTargetBitrate(1_000_000),
					syncodec.WithSeed(seed),
				}, tc.encoderOptions...)...)
				assert.NoError(t, err)
				start := time.Now()
				var lastLog time.Time
				logTargetBitrate := func(bps int) {
					if now := time.Now(); now.Sub(lastLog) >= time.Second {
						lastLog = now
						t.Logf("t=%v target bitrate %d bit/s", now.Sub(start), bps)
					}
				}
				opts := []webrtc.SenderOption{
					webrtc.WithFeedback(fb),
					webrtc.WithTargetBitrateHandler(logTargetBitrate),
					webrtc.WithRecorder(rec),
				}
				opts = append(opts, senderOpts...)
				if p.oracle {
					steps := make([]webrtc.RateStep, len(tc.link))
					for i, s := range tc.link {
						steps[i] = webrtc.RateStep{At: s.At, Bitrate: int(oracleShare * s.Bitrate)}
					}
					opts = append(opts, webrtc.WithRateSchedule(linkStart, steps))
				} else if p.legacy {
					opts = append(opts, webrtc.WithLegacyGCC())
				} else if ccaName != "" {
					tr := newCCATracer(t)
					defer tr.Close()
					opts = append(opts, webrtc.WithCCA(ccaName, tr))
				}
				assert.NoError(t, webrtc.RunSender(ctx, senderConn, senderSig, gen, tc.duration, opts...))
				wg.Wait()
				waitCross()
				assert.Greater(t, stats.Packets, 0)
				t.Logf("received %d packets, %d bytes", stats.Packets, stats.Bytes)
				writeRecording(t, rec)
				writeScenario(t, tc)

				assert.NoError(t, n.Close())
				synctest.Wait()
			})
		})
	}
}

// rateSmoothingOptions returns the sender options for $NETSIM_RATE_SMOOTHING
// with the receiver's feedback interval, none without a cca controller.
func rateSmoothingOptions(t *testing.T, ccaName string, interval time.Duration) []webrtc.SenderOption {
	t.Helper()
	if ccaName == "" {
		return nil
	}
	switch v := os.Getenv("NETSIM_RATE_SMOOTHING"); v {
	case "":
		return nil
	case "match-roq":
		if interval <= 0 {
			// TWCC and CCFB use 100 ms by default.
			interval = 100 * time.Millisecond
		}
		alpha := roqRateSmoothingWeight(interval)
		t.Logf("feedback interval %v, matched target rate weight %g", interval, alpha)
		return []webrtc.SenderOption{webrtc.WithRateSmoothing(alpha)}
	default:
		alpha, err := strconv.ParseFloat(v, 64)
		require.NoError(t, err)
		require.True(t, alpha > 0 && alpha <= 1, "NETSIM_RATE_SMOOTHING must be in (0, 1]")
		return []webrtc.SenderOption{webrtc.WithRateSmoothing(alpha)}
	}
}

// roqRateSmoothingWeight returns the EWMA weight with the half-life of RoQ's
// target rate poller (weight 0.25 every 50 ms) for a positive sample interval.
func roqRateSmoothingWeight(interval time.Duration) float64 {
	return -math.Expm1(float64(interval) / float64(50*time.Millisecond) * math.Log1p(-0.25))
}
