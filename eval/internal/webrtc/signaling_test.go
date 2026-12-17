package webrtc

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	pionwebrtc "github.com/pion/webrtc/v4"
)

func desc(t pionwebrtc.SDPType, sdp string) pionwebrtc.SessionDescription {
	return pionwebrtc.SessionDescription{Type: t, SDP: sdp}
}

func TestSignalingPairBothDirections(t *testing.T) {
	for _, delay := range []time.Duration{0, 50 * time.Millisecond} {
		t.Run(delay.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				a, b := NewSignalingPair(delay)
				ctx := t.Context()

				start := time.Now()
				offer := desc(pionwebrtc.SDPTypeOffer, "offer")
				if err := a.Send(ctx, offer); err != nil {
					t.Fatal(err)
				}
				got, err := b.Receive(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if got != offer {
					t.Fatalf("got %v, want %v", got, offer)
				}
				if elapsed := time.Since(start); elapsed != delay {
					t.Fatalf("offer took %v, want %v", elapsed, delay)
				}

				start = time.Now()
				answer := desc(pionwebrtc.SDPTypeAnswer, "answer")
				if err := b.Send(ctx, answer); err != nil {
					t.Fatal(err)
				}
				got, err = a.Receive(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if got != answer {
					t.Fatalf("got %v, want %v", got, answer)
				}
				if elapsed := time.Since(start); elapsed != delay {
					t.Fatalf("answer took %v, want %v", elapsed, delay)
				}
			})
		})
	}
}

func TestSignalingPairOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, b := NewSignalingPair(10 * time.Millisecond)
		ctx := t.Context()

		const n = 10
		for i := range n {
			if err := a.Send(ctx, desc(pionwebrtc.SDPTypeOffer, fmt.Sprint(i))); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Millisecond)
		}
		for i := range n {
			got, err := b.Receive(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if want := fmt.Sprint(i); got.SDP != want {
				t.Fatalf("got SDP %q, want %q", got.SDP, want)
			}
		}
	})
}

func TestSignalingPairSendDoesNotBlock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, _ := NewSignalingPair(time.Second)
		start := time.Now()
		for range 100 {
			if err := a.Send(t.Context(), desc(pionwebrtc.SDPTypeOffer, "x")); err != nil {
				t.Fatal(err)
			}
		}
		if elapsed := time.Since(start); elapsed != 0 {
			t.Fatalf("sends took %v, want 0", elapsed)
		}
	})
}

func TestSignalingPairCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, b := NewSignalingPair(time.Second)

		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		if _, err := b.Receive(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Receive: got %v, want %v", err, context.DeadlineExceeded)
		}

		ctx, cancel = context.WithCancel(t.Context())
		cancel()
		if err := a.Send(ctx, desc(pionwebrtc.SDPTypeOffer, "x")); !errors.Is(err, context.Canceled) {
			t.Fatalf("Send: got %v, want %v", err, context.Canceled)
		}
		if _, err := a.Receive(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("Receive: got %v, want %v", err, context.Canceled)
		}
	})
}
