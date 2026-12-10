package pion

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/mengelbart/cca"
	"github.com/pion/interceptor"
	"github.com/pion/rtp"
)

type recordingWriter struct {
	mu      sync.Mutex
	headers []rtp.Header
	got     chan struct{}
}

func (w *recordingWriter) Write(h *rtp.Header, payload []byte, _ interceptor.Attributes) (int, error) {
	w.mu.Lock()
	w.headers = append(w.headers, h.Clone())
	w.mu.Unlock()
	w.got <- struct{}{}
	return h.MarshalSize() + len(payload), nil
}

func TestFromRegistry(t *testing.T) {
	if _, err := FromRegistry("copa"); err != nil {
		t.Fatal(err)
	}
	if _, err := FromRegistry("reno"); err == nil {
		t.Fatal("unknown controller accepted")
	}
}

func TestInterceptorSendsInOrder(t *testing.T) {
	for _, name := range []string{"copa", "gcc"} {
		t.Run(name, func(t *testing.T) {
			newCC, err := FromRegistry(name)
			if err != nil {
				t.Fatal(err)
			}
			c, err := New(newCC, cca.Config{})
			if err != nil {
				t.Fatal(err)
			}
			i, err := c.NewInterceptor("")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := c.NewInterceptor(""); !errors.Is(err, errBound) {
				t.Fatalf("second NewInterceptor: %v", err)
			}
			const n = 5
			w := &recordingWriter{got: make(chan struct{}, n)}
			info := &interceptor.StreamInfo{
				SSRC:                1,
				RTPHeaderExtensions: []interceptor.RTPHeaderExtension{{URI: TransportCCURI, ID: 4}},
			}
			writer := i.BindLocalStream(info, w)
			for seq := range uint16(n) {
				if _, err := writer.Write(&rtp.Header{Version: 2, SSRC: 1, SequenceNumber: seq}, make([]byte, 1000), nil); err != nil {
					t.Fatal(err)
				}
			}
			for range n {
				select {
				case <-w.got:
				case <-time.After(5 * time.Second):
					t.Fatal("timeout")
				}
			}
			if err := i.Close(); err != nil {
				t.Fatal(err)
			}
			for k, h := range w.headers {
				if h.SequenceNumber != uint16(k) || transportSeq(t, &h, 4) != uint16(k) {
					t.Fatalf("packet %d: RTP seq %d", k, h.SequenceNumber)
				}
			}
			if _, err := writer.Write(&rtp.Header{Version: 2}, nil, nil); !errors.Is(err, errClosed) {
				t.Fatalf("write after close: %v", err)
			}
		})
	}
}
