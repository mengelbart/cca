package cca

import (
	"testing"
	"time"
)

var (
	_ FieldsEvent = CopaUpdated{}
	_ FieldsEvent = GCCDelayDetectorUpdated{}
	_ FieldsEvent = GCCDrainTestFinished{}
)

func keys(fs []Field) []string {
	k := make([]string, len(fs))
	for i, f := range fs {
		k[i] = f.Key
	}
	return k
}

func TestCopaFields(t *testing.T) {
	fs := CopaUpdated{RTTStanding: time.Millisecond, Direction: "up"}.Fields()
	want := []string{"rtt_standing", "rtt_min", "velocity", "direction", "inv_delta"}
	if got := keys(fs); len(got) != len(want) {
		t.Fatalf("keys = %v, want %v", got, want)
	}
	for i := range want {
		if fs[i].Key != want[i] {
			t.Fatalf("keys = %v, want %v", keys(fs), want)
		}
	}
	if d, ok := fs[0].Value.(time.Duration); !ok || d != time.Millisecond {
		t.Fatalf("rtt_standing = %#v", fs[0].Value)
	}
}

func TestGCCFields(t *testing.T) {
	if got := keys(GCCDelayDetectorUpdated{CapacityKbps: -1, QueueDelay: -1, QueueFloorKbps: -1}.Fields()); len(got) != 6 || got[3] != "base_rtt" {
		t.Fatalf("keys without capacity and queue delay = %v", got)
	}
	fs := GCCDelayDetectorUpdated{BaseRTT: 20 * time.Millisecond, QueueDelay: 5 * time.Millisecond}.Fields()
	want := []string{"modified_trend", "threshold", "usage", "base_rtt", "standing_queue", "queue_draining", "queue_floor_kbps", "queue_floor_hit", "queue_delay", "capacity_kbps", "capacity_std_kbps"}
	got := keys(fs)
	if len(got) != len(want) {
		t.Fatalf("keys = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("keys = %v, want %v", got, want)
		}
	}
	if d, ok := fs[3].Value.(time.Duration); !ok || d != 20*time.Millisecond {
		t.Fatalf("base_rtt = %#v", fs[3].Value)
	}
	if d, ok := fs[8].Value.(time.Duration); !ok || d != 5*time.Millisecond {
		t.Fatalf("queue_delay = %#v", fs[4].Value)
	}
}
