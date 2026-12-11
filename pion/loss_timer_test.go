package pion

import (
	"testing"
	"time"

	"github.com/mengelbart/cca"
	"github.com/mengelbart/cca/rtpcc"
)

func TestLossTimer(t *testing.T) {
	newCC, err := FromRegistry("copa")
	if err != nil {
		t.Fatal(err)
	}
	rates := make(chan uint64, 16)
	c, err := New(newCC, cca.Config{}, WithTargetRateCallback(func(r uint64) { rates <- r }))
	if err != nil {
		t.Fatal(err)
	}

	// Packet 0 is below the acknowledged packet 1 but within the packet
	// threshold, so only the loss timer about 40 ms from now declares it lost.
	c.mu.Lock()
	now := c.now()
	c.sender.cc.OnSent(now.Add(-300*time.Millisecond), 1, 0, 1000)
	c.sender.cc.OnSent(now.Add(-299*time.Millisecond), 1, 1, 1000)
	c.sender.cc.OnFeedback(now, rtpcc.Feedback{
		Key:     rtpcc.KeyTransportSeq,
		Packets: []rtpcc.PacketResult{{Seq: 1, Received: true}},
	})
	_, pending := c.sender.cc.LossTime()
	inFlight := c.sender.cc.BytesInFlight()
	c.mu.Unlock()
	if !pending || inFlight != 1000 {
		t.Fatalf("loss time pending %v, bytes in flight %d", pending, inFlight)
	}

	i, err := c.NewInterceptor("")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := i.Close(); err != nil {
			t.Error(err)
		}
	}()

	deadline := time.Now().Add(5 * time.Second)
	for {
		c.mu.Lock()
		inFlight = c.sender.cc.BytesInFlight()
		c.mu.Unlock()
		if inFlight == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("packet not declared lost, bytes in flight %d", inFlight)
		}
		time.Sleep(5 * time.Millisecond)
	}
	select {
	case r := <-rates:
		if r != c.TargetRate() {
			t.Fatalf("callback rate %d, TargetRate %d", r, c.TargetRate())
		}
	case <-time.After(time.Second):
		t.Fatal("no target rate callback after the loss")
	}
}
