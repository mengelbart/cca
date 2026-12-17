package media

import (
	"encoding/binary"
	"encoding/csv"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// vp8Payload returns a VP8 RTP payload with a 1-byte descriptor followed by
// data. If start is set, the descriptor has the start bit set.
func vp8Payload(start bool, data []byte) []byte {
	desc := byte(0)
	if start {
		desc = 0x10
	}
	return append([]byte{desc}, data...)
}

func seqData(seq uint64, size int) []byte {
	b := make([]byte, size)
	binary.BigEndian.PutUint64(b, seq)
	return b
}

func readCSV(t *testing.T, path string) [][]string {
	t.Helper()
	f, err := os.Open(path)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()
	rows, err := csv.NewReader(f).ReadAll()
	require.NoError(t, err)
	return rows
}

func TestRecorder(t *testing.T) {
	t0 := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	at := func(ms int) time.Time { return t0.Add(time.Duration(ms) * time.Millisecond) }

	r := NewRecorder()
	r.TargetBitrate(at(0), 1_000_000)
	r.TargetBitrate(at(150), 2_000_000)

	// Frame 7: two packets, both received out of order.
	r.FrameSent(at(10), 7, 1500, true)
	// Frame 8: second packet lost.
	r.FrameSent(at(40), 8, 1500, false)
	// Frame 9: single packet, first packet lost, so it cannot be matched.
	r.FrameSent(at(70), 9, 100, false)

	r.PacketReceived(at(60), 1000, true, vp8Payload(false, make([]byte, 500)))
	r.PacketReceived(at(55), 1000, false, vp8Payload(true, seqData(7, 1000)))
	r.PacketReceived(at(90), 4000, false, vp8Payload(true, seqData(8, 1000)))
	r.PacketReceived(at(120), 7000, true, vp8Payload(false, make([]byte, 50)))
	// Invalid payload is ignored.
	r.PacketReceived(at(130), 7000, true, nil)

	dir := filepath.Join(t.TempDir(), "out")
	require.NoError(t, r.WriteCSV(dir, "test"))

	frames := readCSV(t, filepath.Join(dir, "test_frames.csv"))
	assert.Equal(t, [][]string{
		{"seq", "size", "sent_s", "received_s", "delay_ms", "complete", "keyframe"},
		{"7", "1500", "0.010000", "0.060000", "50.000", "true", "true"},
		{"8", "1500", "0.040000", "", "", "false", "false"},
		{"9", "100", "0.070000", "", "", "false", "false"},
	}, frames)

	bitrate := readCSV(t, filepath.Join(dir, "test_bitrate.csv"))
	assert.Equal(t, [][]string{
		{"time_s", "target_bps", "received_bps"},
		{"0.000000", "1000000", "200000"},
		{"0.100000", "2000000", "4000"},
	}, bitrate)
}

func TestRecorderIncompleteWithMarker(t *testing.T) {
	t0 := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	r := NewRecorder()
	r.FrameSent(t0, 1, 3000, false)
	r.PacketReceived(t0.Add(20*time.Millisecond), 5, false, vp8Payload(true, seqData(1, 1000)))
	r.PacketReceived(t0.Add(30*time.Millisecond), 5, true, vp8Payload(false, make([]byte, 1000)))

	dir := t.TempDir()
	require.NoError(t, r.WriteCSV(dir, "p"))
	frames := readCSV(t, filepath.Join(dir, "p_frames.csv"))
	assert.Equal(t, []string{"1", "3000", "0.000000", "0.030000", "30.000", "false", "false"}, frames[1])
}

func TestRecorderNil(t *testing.T) {
	var r *Recorder
	r.TargetBitrate(time.Now(), 1)
	r.FrameSent(time.Now(), 1, 1, false)
	r.PacketReceived(time.Now(), 1, true, []byte{0x10})
	assert.NoError(t, r.WriteCSV(t.TempDir(), "nil"))
}
