package webrtc

import (
	"context"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mengelbart/netsim"
	"github.com/mengelbart/netsim/delay"
	"github.com/mengelbart/syncodec"
	pionwebrtc "github.com/pion/webrtc/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testSignaler delivers session descriptions over in-memory channels.
type testSignaler struct {
	send chan<- pionwebrtc.SessionDescription
	recv <-chan pionwebrtc.SessionDescription
}

func newTestSignalerPair() (*testSignaler, *testSignaler) {
	ab := make(chan pionwebrtc.SessionDescription, 1)
	ba := make(chan pionwebrtc.SessionDescription, 1)
	return &testSignaler{send: ab, recv: ba}, &testSignaler{send: ba, recv: ab}
}

func (s *testSignaler) Send(ctx context.Context, desc pionwebrtc.SessionDescription) error {
	select {
	case s.send <- desc:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *testSignaler) Receive(ctx context.Context) (pionwebrtc.SessionDescription, error) {
	select {
	case desc := <-s.recv:
		return desc, nil
	case <-ctx.Done():
		return pionwebrtc.SessionDescription{}, ctx.Err()
	}
}

func TestPeers(t *testing.T) {
	for _, tc := range []struct {
		name string
		fb   Feedback
		opts []SenderOption
	}{
		{name: "bwe-twcc", fb: FeedbackTWCC},
		{name: "bwe-ccfb", fb: FeedbackCCFB},
		{name: "legacy-twcc", fb: FeedbackTWCC, opts: []SenderOption{WithLegacyGCC()}},
		{name: "legacy-ccfb", fb: FeedbackCCFB, opts: []SenderOption{WithLegacyGCC()}},
	} {
		t.Run(tc.name, func(t *testing.T) { testPeers(t, tc.fb, tc.opts...) })
	}
}

func testPeers(t *testing.T, fb Feedback, opts ...SenderOption) {
	synctest.Test(t, func(t *testing.T) {
		owd := 20 * time.Millisecond
		bitrate := 1_000_000
		n := netsim.NewNet(
			[]netsim.Node{netsim.NewQueueNode(delay.NewQueue(owd))},
			[]netsim.Node{netsim.NewQueueNode(delay.NewQueue(owd))},
		)
		senderConn, err := n.NIC(netsim.LeftLocation, netip.MustParseAddr("10.0.0.1")).ListenPacket("udp4", "10.0.0.1:0")
		require.NoError(t, err)
		receiverConn, err := n.NIC(netsim.RightLocation, netip.MustParseAddr("10.0.0.2")).ListenPacket("udp4", "10.0.0.2:0")
		require.NoError(t, err)

		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		senderSig, receiverSig := newTestSignalerPair()

		var wg sync.WaitGroup
		var stats ReceiverStats
		var receiverErr error
		wg.Go(func() {
			stats, receiverErr = RunReceiver(ctx, receiverConn, receiverSig, WithReceiverFeedback(fb))
		})
		gen, err := syncodec.NewPerfectGenerator(syncodec.WithInitialTargetBitrate(bitrate))
		require.NoError(t, err)
		var targets atomic.Int64
		opts := append([]SenderOption{
			WithFeedback(fb),
			WithTargetBitrateHandler(func(int) { targets.Add(1) }),
		}, opts...)
		assert.NoError(t, RunSender(ctx, senderConn, senderSig, gen, 5*time.Second, opts...))
		wg.Wait()

		assert.NoError(t, receiverErr)
		assert.Greater(t, targets.Load(), int64(10), "target bitrate updates")
		assert.Greater(t, stats.Packets, 100)
		assert.Greater(t, stats.Bytes, 5*bitrate/8/2)
		t.Logf("received %d packets, %d bytes", stats.Packets, stats.Bytes)

		assert.NoError(t, n.Close())
		synctest.Wait()
	})
}
