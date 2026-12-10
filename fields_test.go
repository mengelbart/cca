package cca

import (
	"testing"
	"time"
)

var (
	_ FieldsEvent = CopaUpdated{}
	_ FieldsEvent = GCCDelayDetectorUpdated{}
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
	if got := keys(GCCDelayDetectorUpdated{CapacityKbps: -1}.Fields()); len(got) != 3 {
		t.Fatalf("keys without capacity = %v", got)
	}
	got := keys(GCCDelayDetectorUpdated{CapacityKbps: 0}.Fields())
	if len(got) != 5 || got[3] != "capacity_kbps" || got[4] != "capacity_std_kbps" {
		t.Fatalf("keys with capacity = %v", got)
	}
}
