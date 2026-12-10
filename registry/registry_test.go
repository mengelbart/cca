package registry

import (
	"slices"
	"testing"

	"github.com/mengelbart/cca"
	"github.com/mengelbart/cca/rtt"
)

func TestNames(t *testing.T) {
	if got, want := Names(), []string{"copa", "gcc"}; !slices.Equal(got, want) {
		t.Fatalf("Names() = %v, want %v", got, want)
	}
}

func TestNew(t *testing.T) {
	for _, name := range Names() {
		c, ok := New(name, cca.Config{RTT: rtt.NewEstimator(), MaxDatagramSize: 1200})
		if !ok || c == nil {
			t.Fatalf("New(%q) failed", name)
		}
	}
	if _, ok := New("reno", cca.Config{}); ok {
		t.Fatal("New(\"reno\") succeeded")
	}
}
