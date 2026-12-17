package eval

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mengelbart/cca"
)

// ccaTracer writes cca events as JSON lines, with the time in milliseconds
// since the tracer was created.
type ccaTracer struct {
	mu    sync.Mutex
	f     *os.File
	enc   *json.Encoder
	start time.Time
}

// newCCATracer returns a tracer writing to NETSIM_OUT/<test name>.cca.jsonl.
func newCCATracer(t *testing.T) *ccaTracer {
	t.Helper()
	dir := os.Getenv("NETSIM_OUT")
	if dir == "" {
		dir = t.TempDir()
	}
	f, err := os.Create(filepath.Join(dir, strings.ReplaceAll(t.Name(), "/", "_")+".cca.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return &ccaTracer{f: f, enc: json.NewEncoder(f), start: time.Now()}
}

func (c *ccaTracer) Event(e cca.Event) {
	data := map[string]any{}
	if fe, ok := e.(cca.FieldsEvent); ok {
		for _, f := range fe.Fields() {
			if d, ok := f.Value.(time.Duration); ok {
				data[f.Key] = float64(d) / float64(time.Millisecond)
			} else {
				data[f.Key] = f.Value
			}
		}
	} else {
		data["event"] = e
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	_ = c.enc.Encode(map[string]any{
		"time": float64(time.Since(c.start)) / float64(time.Millisecond),
		"name": e.Name(),
		"data": data,
	})
}

func (c *ccaTracer) Close() { _ = c.f.Close() }
