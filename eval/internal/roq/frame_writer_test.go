package roq

import (
	"encoding/binary"
	"errors"
	"testing"
	"time"

	"github.com/mengelbart/syncodec"
	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFrameWriter(t *testing.T) {
	var pkts []*rtp.Packet
	w := newFrameWriter(func(b []byte) error {
		assert.LessOrEqual(t, len(b), rtpMTU)
		var p rtp.Packet
		require.NoError(t, p.Unmarshal(b))
		pkts = append(pkts, &p)
		return nil
	}, rtpMTU)

	const frameDuration = 33 * time.Millisecond
	wantSamples := uint32(frameDuration.Seconds() * clockRate)
	sizes := []int{1, 1200, 10000}

	var prevTS uint32
	var prevSeq uint16
	first := true
	for i, size := range sizes {
		pkts = nil
		w.WriteFrame(syncodec.Frame{Seq: uint64(i + 100), Size: size, Duration: frameDuration})
		require.NoError(t, w.Err())
		require.NotEmpty(t, pkts)

		var payload []byte
		for j, p := range pkts {
			assert.Equal(t, uint8(payloadType), p.PayloadType)
			assert.Equal(t, uint32(ssrc), p.SSRC)
			assert.Equal(t, pkts[0].Timestamp, p.Timestamp)
			assert.Equal(t, j == len(pkts)-1, p.Marker)
			if !first {
				assert.Equal(t, prevSeq+1, p.SequenceNumber)
			}
			first = false
			prevSeq = p.SequenceNumber

			var vp8 codecs.VP8Packet
			data, err := vp8.Unmarshal(p.Payload)
			require.NoError(t, err)
			payload = append(payload, data...)
		}
		assert.Len(t, payload, size)
		if size >= 8 {
			assert.Equal(t, uint64(i+100), binary.BigEndian.Uint64(payload))
		}
		if i > 0 {
			assert.Equal(t, wantSamples, pkts[0].Timestamp-prevTS)
		}
		prevTS = pkts[0].Timestamp
	}
}

func TestFrameWriterError(t *testing.T) {
	errWrite := errors.New("write failed")
	calls := 0
	w := newFrameWriter(func([]byte) error {
		calls++
		return errWrite
	}, rtpMTU)

	w.WriteFrame(syncodec.Frame{Size: 10000, Duration: 33 * time.Millisecond})
	assert.ErrorIs(t, w.Err(), errWrite)
	assert.Equal(t, 1, calls)

	w.WriteFrame(syncodec.Frame{Seq: 1, Size: 10000, Duration: 33 * time.Millisecond})
	assert.ErrorIs(t, w.Err(), errWrite)
	assert.Equal(t, 1, calls)
}

func TestFrameWriterFrameHooks(t *testing.T) {
	var events []string
	w := newFrameWriter(func([]byte) error {
		events = append(events, "write")
		return nil
	}, rtpMTU)
	w.beginFrame = func() error {
		events = append(events, "begin")
		return nil
	}
	w.endFrame = func() error {
		events = append(events, "end")
		return nil
	}

	w.WriteFrame(syncodec.Frame{Size: 2000, Duration: 33 * time.Millisecond})
	require.NoError(t, w.Err())
	assert.Equal(t, []string{"begin", "write", "write", "end"}, events)

	errBegin := errors.New("begin failed")
	w.beginFrame = func() error { return errBegin }
	events = nil
	w.WriteFrame(syncodec.Frame{Size: 2000, Duration: 33 * time.Millisecond})
	assert.ErrorIs(t, w.Err(), errBegin)
	assert.Empty(t, events)
}
