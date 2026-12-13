package agentproto

import (
	"slices"
	"testing"
)

func TestProtocol(t *testing.T) {
	if Protocol != 2 {
		t.Fatalf("Protocol = %d, want 2", Protocol)
	}
}

func TestCapabilitiesStableOrder(t *testing.T) {
	want := []string{
		CapAnalytic,
		CapNginx,
		CapConfig,
		CapSelfCheck,
		CapSites,
		CapFiles,
		CapRestore,
		CapProbe,
		CapCertSync,
		CapLogs,
		CapUpgrade,
	}

	got := Capabilities()
	if !slices.Equal(got, want) {
		t.Fatalf("Capabilities() = %v, want %v", got, want)
	}

	// A second call must return the same ordered content.
	if again := Capabilities(); !slices.Equal(again, want) {
		t.Fatalf("Capabilities() second call = %v, want %v", again, want)
	}
}

func TestCapabilitiesReturnsCopy(t *testing.T) {
	first := Capabilities()
	if len(first) == 0 {
		t.Fatal("Capabilities() returned no capabilities")
	}

	first[0] = "mutated"
	if first[0] != "mutated" {
		t.Fatal("returned slice is not writable")
	}

	second := Capabilities()
	if second[0] != CapAnalytic {
		t.Fatalf("Capabilities() leaked mutation: first element = %q, want %q", second[0], CapAnalytic)
	}
}

func TestSupports(t *testing.T) {
	caps := []string{CapSites, CapLogs}

	if !Supports(caps, CapSites) {
		t.Errorf("Supports(%v, %q) = false, want true", caps, CapSites)
	}
	if !Supports(caps, CapLogs) {
		t.Errorf("Supports(%v, %q) = false, want true", caps, CapLogs)
	}
	if Supports(caps, CapUpgrade) {
		t.Errorf("Supports(%v, %q) = true, want false", caps, CapUpgrade)
	}
	if Supports(nil, CapSites) {
		t.Errorf("Supports(nil, %q) = true, want false", CapSites)
	}
}
