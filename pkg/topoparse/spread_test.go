package topoparse

import (
	"reflect"
	"testing"
)

// Four PCIe cards on one socket in two switch pairs (PIX), the pairs joined
// through the CPU's host bridges (NODE).
const sampleOneSocket = "\tGPU0\tGPU1\tGPU2\tGPU3\tCPU Affinity\tNUMA Affinity\tGPU NUMA ID\n" +
	"GPU0\t X \tPIX\tNODE\tNODE\t112-223\t1\t\tN/A\n" +
	"GPU1\tPIX\t X \tNODE\tNODE\t112-223\t1\t\tN/A\n" +
	"GPU2\tNODE\tNODE\t X \tPIX\t112-223\t1\t\tN/A\n" +
	"GPU3\tNODE\tNODE\tPIX\t X \t112-223\t1\t\tN/A\n" +
	"\nLegend:\n  X    = Self\n"

// Three cards on one socket, the fourth on the other (SYS to the rest).
const sampleThreePlusOne = "\tGPU0\tGPU1\tGPU2\tGPU3\tCPU Affinity\tNUMA Affinity\tGPU NUMA ID\n" +
	"GPU0\t X \tPIX\tNODE\tSYS\t0-111\t0\t\tN/A\n" +
	"GPU1\tPIX\t X \tNODE\tSYS\t0-111\t0\t\tN/A\n" +
	"GPU2\tNODE\tNODE\t X \tSYS\t0-111\t0\t\tN/A\n" +
	"GPU3\tSYS\tSYS\tSYS\t X \t112-223\t1\t\tN/A\n" +
	"\nLegend:\n  X    = Self\n"

func mustParse(t *testing.T, raw string) *Topology {
	t.Helper()
	topo, err := ParseMatrix(raw)
	if err != nil {
		t.Fatal(err)
	}
	return topo
}

func TestSpreadOfOneSocketDoesNotCrossCPUs(t *testing.T) {
	s := mustParse(t, sampleOneSocket).SpreadOf(nil)
	if s.CrossesCPU() || len(s.CrossCPUPairs) != 0 {
		t.Fatalf("one-socket box crosses CPUs: %+v", s)
	}
	if want := []NUMAGroup{{NUMA: 1, GPUs: []int{0, 1, 2, 3}}}; !reflect.DeepEqual(s.NUMA, want) {
		t.Fatalf("NUMA = %+v, want %+v", s.NUMA, want)
	}
}

func TestSpreadOfThreePlusOneNamesEveryCrossPair(t *testing.T) {
	topo := mustParse(t, sampleThreePlusOne)
	s := topo.SpreadOf(nil)
	if want := [][2]int{{0, 3}, {1, 3}, {2, 3}}; !reflect.DeepEqual(s.CrossCPUPairs, want) {
		t.Fatalf("pairs = %v, want %v", s.CrossCPUPairs, want)
	}
	if want := []NUMAGroup{{NUMA: 0, GPUs: []int{0, 1, 2}}, {NUMA: 1, GPUs: []int{3}}}; !reflect.DeepEqual(s.NUMA, want) {
		t.Fatalf("NUMA = %+v, want %+v", s.NUMA, want)
	}
	// The cards of one socket alone do not cross.
	if sub := topo.SpreadOf([]int{2, 0, 1}); sub.CrossesCPU() {
		t.Fatalf("cards 0-2 cross CPUs: %+v", sub)
	}
	// Unknown and repeated cards are ignored.
	if sub := topo.SpreadOf([]int{3, 3, 1, 9}); !reflect.DeepEqual(sub.CrossCPUPairs, [][2]int{{1, 3}}) {
		t.Fatalf("pairs = %v", sub.CrossCPUPairs)
	}
}

func TestSpreadOfNVLinkAcrossSocketsDoesNotCross(t *testing.T) {
	if s := mustParse(t, sample8GPU).SpreadOf(nil); s.CrossesCPU() {
		t.Fatalf("an NVLinked box crosses CPUs: %+v", s.CrossCPUPairs)
	}
	if s := mustParse(t, sample4GPU).SpreadOf([]int{0, 1, 2}); !reflect.DeepEqual(s.CrossCPUPairs, [][2]int{{0, 2}, {1, 2}}) {
		t.Fatalf("pairs = %v", s.CrossCPUPairs)
	}
}

func TestSpreadOfNilTopology(t *testing.T) {
	var topo *Topology
	if s := topo.SpreadOf([]int{0, 1}); s.CrossesCPU() || s.NUMA != nil {
		t.Fatalf("nil topology spread = %+v", s)
	}
	if l := topo.LinkBetween(0, 1); l.Raw != "" {
		t.Fatalf("nil topology link = %+v", l)
	}
}

func TestTierOf(t *testing.T) {
	cases := map[string]Tier{"NV12": TierFast, "HCCS": TierFast, "PIX": TierSwitch, "PXB": TierSwitch, "NODE": TierHost, "PHB": TierHost, "SYS": TierCrossCPU, "X": TierSelf, "": TierUnknown}
	for raw, want := range cases {
		class, _ := ClassOf(raw)
		if got := TierOf(class); got != want {
			t.Errorf("TierOf(%q) = %q, want %q", raw, got, want)
		}
	}
}
