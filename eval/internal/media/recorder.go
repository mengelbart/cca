package media

import (
	"encoding/binary"
	"encoding/csv"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/pion/rtp/codecs"
)

// binInterval is the width of a bin in the bitrate CSV.
const binInterval = 100 * time.Millisecond

// Recorder collects target bitrates, sent frames and received VP8 RTP packets
// of one media flow and writes them as CSV. It is safe for concurrent use.
// All methods of a nil *Recorder are no-ops.
type Recorder struct {
	mu       sync.Mutex
	targets  []bitrateSample
	sent     []sentFrame
	received []receivedPacket
	frames   map[uint32]*receivedFrame
}

type bitrateSample struct {
	t   time.Time
	bps int
}

type sentFrame struct {
	t        time.Time
	seq      uint64
	size     int
	keyFrame bool
}

type receivedPacket struct {
	t     time.Time
	bytes int
}

// receivedFrame aggregates the packets of one RTP timestamp.
type receivedFrame struct {
	seq     uint64
	hasSeq  bool
	bytes   int
	arrival time.Time
	marker  bool
}

// NewRecorder returns an empty Recorder.
func NewRecorder() *Recorder {
	return &Recorder{frames: make(map[uint32]*receivedFrame)}
}

// TargetBitrate records the target bitrate bps in bit/s at t.
func (r *Recorder) TargetBitrate(t time.Time, bps int) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.targets = append(r.targets, bitrateSample{t: t, bps: bps})
}

// FrameSent records that the frame seq of size bytes was sent at t.
func (r *Recorder) FrameSent(t time.Time, seq uint64, size int, keyFrame bool) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sent = append(r.sent, sentFrame{t: t, seq: seq, size: size, keyFrame: keyFrame})
}

// PacketReceived records a VP8 RTP packet received at t. payload is the RTP
// payload including the VP8 payload descriptor. The first packet of a frame
// carries the frame sequence number in the first 8 bytes of its VP8 data.
// The packet with the marker bit set marks the arrival of the frame.
// Packets with an invalid VP8 payload descriptor are ignored.
func (r *Recorder) PacketReceived(t time.Time, rtpTS uint32, marker bool, payload []byte) {
	if r == nil {
		return
	}
	var vp8 codecs.VP8Packet
	data, err := vp8.Unmarshal(payload)
	if err != nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.received = append(r.received, receivedPacket{t: t, bytes: len(data)})
	f, ok := r.frames[rtpTS]
	if !ok {
		f = &receivedFrame{}
		r.frames[rtpTS] = f
	}
	f.bytes += len(data)
	if vp8.S == 1 && vp8.PID == 0 && len(data) >= 8 {
		f.seq = binary.BigEndian.Uint64(data)
		f.hasSeq = true
	}
	if marker {
		f.arrival = t
		f.marker = true
	}
}

// WriteCSV writes <prefix>_bitrate.csv and <prefix>_frames.csv to dir,
// creating dir if needed. Times are in seconds relative to the earliest
// recorded event.
//
// The bitrate file has one row per 100 ms bin with columns time_s (bin
// start), target_bps (last target bitrate set before the bin end, empty if
// none) and received_bps (received VP8 data in the bin).
//
// The frames file has one row per sent frame with columns seq, size, sent_s,
// received_s and delay_ms (empty if the packet with the marker bit or the
// sequence number was not received), complete (whether all bytes of the
// frame were received) and keyframe.
func (r *Recorder) WriteCSV(dir, prefix string) error {
	if r == nil {
		return nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	start, end := r.timeRange()
	if err := writeCSVFile(filepath.Join(dir, prefix+"_bitrate.csv"), r.bitrateRows(start, end)); err != nil {
		return err
	}
	return writeCSVFile(filepath.Join(dir, prefix+"_frames.csv"), r.frameRows(start))
}

func (r *Recorder) timeRange() (start, end time.Time) {
	ok := false
	update := func(t time.Time) {
		if !ok || t.Before(start) {
			start = t
		}
		if !ok || t.After(end) {
			end = t
		}
		ok = true
	}
	for _, s := range r.targets {
		update(s.t)
	}
	for _, s := range r.sent {
		update(s.t)
	}
	for _, p := range r.received {
		update(p.t)
	}
	return start, end
}

func (r *Recorder) bitrateRows(start, end time.Time) [][]string {
	rows := [][]string{{"time_s", "target_bps", "received_bps"}}
	if len(r.targets) == 0 && len(r.received) == 0 {
		return rows
	}
	bins := int(end.Sub(start)/binInterval) + 1
	recvBytes := make([]int, bins)
	for _, p := range r.received {
		recvBytes[int(p.t.Sub(start)/binInterval)] += p.bytes
	}
	targets := slices.Clone(r.targets)
	slices.SortStableFunc(targets, func(a, b bitrateSample) int { return a.t.Compare(b.t) })
	next := 0
	target := ""
	for i := range bins {
		binEnd := start.Add(time.Duration(i+1) * binInterval)
		for next < len(targets) && targets[next].t.Before(binEnd) {
			target = strconv.Itoa(targets[next].bps)
			next++
		}
		received := float64(recvBytes[i]*8) / binInterval.Seconds()
		rows = append(rows, []string{
			formatSeconds(time.Duration(i) * binInterval),
			target,
			strconv.FormatFloat(received, 'f', 0, 64),
		})
	}
	return rows
}

func (r *Recorder) frameRows(start time.Time) [][]string {
	bySeq := make(map[uint64]*receivedFrame, len(r.frames))
	for _, f := range r.frames {
		if f.hasSeq {
			bySeq[f.seq] = f
		}
	}
	rows := [][]string{{"seq", "size", "sent_s", "received_s", "delay_ms", "complete", "keyframe"}}
	for _, s := range r.sent {
		received, delay, complete := "", "", false
		if f, ok := bySeq[s.seq]; ok {
			if f.marker {
				received = formatSeconds(f.arrival.Sub(start))
				delay = strconv.FormatFloat(float64(f.arrival.Sub(s.t))/float64(time.Millisecond), 'f', 3, 64)
			}
			complete = f.marker && f.bytes == s.size
		}
		rows = append(rows, []string{
			strconv.FormatUint(s.seq, 10),
			strconv.Itoa(s.size),
			formatSeconds(s.t.Sub(start)),
			received,
			delay,
			strconv.FormatBool(complete),
			strconv.FormatBool(s.keyFrame),
		})
	}
	return rows
}

func formatSeconds(d time.Duration) string {
	return strconv.FormatFloat(d.Seconds(), 'f', 6, 64)
}

func writeCSVFile(path string, rows [][]string) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	w := csv.NewWriter(f)
	if err := w.WriteAll(rows); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}
