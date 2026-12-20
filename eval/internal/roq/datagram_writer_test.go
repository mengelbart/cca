package roq

import (
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mengelbart/syncodec"
	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/qlog"
	"github.com/stretchr/testify/assert"
)

func TestDatagramWriterDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		var sent int
		write := func([]byte) error {
			mu.Lock()
			sent++
			mu.Unlock()
			return nil
		}
		numSent := func() int {
			synctest.Wait()
			mu.Lock()
			defer mu.Unlock()
			return sent
		}
		quicQ := newDatagramCounter()
		w, d := newDatagramFrameWriter(t.Context(), write, 1200, 100*time.Millisecond, quicQ)

		// 10 packets, only datagramQueueLimit of them go to quic-go
		w.WriteFrame(syncodec.Frame{Size: 10 * 1150, Duration: 33 * time.Millisecond})
		assert.Equal(t, datagramQueueLimit, numSent())

		// quic-go sends them after the deadline: the rest of the frame is dropped
		time.Sleep(150 * time.Millisecond)
		quicQ.remove(datagramQueueLimit)
		assert.Equal(t, datagramQueueLimit, numSent())

		w.WriteFrame(syncodec.Frame{Size: 2000, Duration: 33 * time.Millisecond})
		assert.Equal(t, datagramQueueLimit+2, numSent())

		d.close()
		assert.NoError(t, d.wait())
	})
}

func TestDatagramCounterRecorder(t *testing.T) {
	c := newDatagramCounter()
	for range 5 {
		c.add()
	}
	r := observeEvents(c.observe, nil)(t.Context(), true, quic.ConnectionID{}).AddProducer()
	r.RecordEvent(qlog.PacketSent{Frames: []qlog.Frame{
		{Frame: &qlog.DatagramFrame{Length: 100}},
		{Frame: &qlog.AckFrame{}},
		{Frame: &qlog.DatagramFrame{Length: 100}},
	}})
	r.RecordEvent(qlog.DatagramDropped{Direction: qlog.DirectionSending})
	r.RecordEvent(qlog.DatagramDropped{Direction: qlog.DirectionReceiving})
	assert.Equal(t, 2, c.queued)
	assert.NoError(t, r.Close())
}
