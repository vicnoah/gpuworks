package gpu

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
)

func TestParseCPUList(t *testing.T) {
	cases := []struct {
		raw  string
		want []cpuRange
		ok   bool
	}{
		{"288-383", []cpuRange{{288, 383}}, true},
		{"0-23,48-71", []cpuRange{{0, 23}, {48, 71}}, true},
		{"4,2,3,0,1", []cpuRange{{0, 4}}, true},
		{"0-15,8-23", []cpuRange{{0, 23}}, true},
		{"96-191\n", []cpuRange{{96, 191}}, true},
		{"", nil, false},
		{"N/A", nil, false},
		{"0,,1", nil, false},
		{"31-0", nil, false},
		{"-1", nil, false},
		{"0-99999", nil, false},
	}
	for _, tc := range cases {
		got, ok := parseCPUList(tc.raw)
		if ok != tc.ok || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("parseCPUList(%q) = (%v, %v), want (%v, %v)", tc.raw, got, ok, tc.want, tc.ok)
		}
	}
}

func TestFillNUMAFromTopoDerivesReal950DTGroups(t *testing.T) {
	topoRaw, err := os.ReadFile(filepath.Join("..", "..", "..", "pkg", "topoparse", "testdata", "npu-smi-topo-950dt.txt"))
	if err != nil {
		t.Fatal(err)
	}
	gpus := make([]proto.GPUInfo, 8)
	for i := range gpus {
		gpus[i] = proto.GPUInfo{Index: i, Vendor: "ascend", ArchID: "950DT", NUMANode: -1}
	}
	nodes := []numaNodeCPUs{
		{id: 0, cpus: []cpuRange{{0, 95}}},
		{id: 1, cpus: []cpuRange{{96, 191}}},
		{id: 2, cpus: []cpuRange{{192, 287}}},
		{id: 3, cpus: []cpuRange{{288, 383}}},
	}

	fillNUMAFromTopo(gpus, string(topoRaw), func() []numaNodeCPUs { return nodes })

	// Real 950DT-2 fixture: NPU0-3 have CPU Affinity 288-383 (NUMA 3),
	// NPU4-7 have CPU Affinity 96-191 (NUMA 1).
	want := []int{3, 3, 3, 3, 1, 1, 1, 1}
	for i, g := range gpus {
		if g.NUMANode != want[i] {
			t.Fatalf("NPU%d NUMANode = %d, want %d (all=%+v)", i, g.NUMANode, want[i], gpus)
		}
	}
}

func TestFillNUMAFromTopoEdgeCasesAndNoOverwrites(t *testing.T) {
	const topo = "\tNPU0\tNPU1\tNPU2\tNPU3\tCPU Affinity\n" +
		"NPU0\t X \tUB\tUB\tUB\t0-23\n" +
		"NPU1\tUB\t X \tUB\tUB\t0-191\n" + // spans NUMA 0 and 1 -> stays -1
		"NPU2\tUB\tUB\t X \tUB\t96-119,144-167\n" + // disjoint ranges inside NUMA 1 -> 1
		"NPU3\tUB\tUB\tUB\t X \t96-191\n" // already has NUMANode=2 -> preserved

	gpus := []proto.GPUInfo{
		{Index: 0, NUMANode: -1},
		{Index: 1, NUMANode: -1},
		{Index: 2, NUMANode: -1},
		{Index: 3, NUMANode: 2},
		{Index: -1, NUMANode: -1}, // unlisted PCI card untouched
	}
	nodes := []numaNodeCPUs{
		{id: 0, cpus: []cpuRange{{0, 95}}},
		{id: 1, cpus: []cpuRange{{96, 191}}},
	}

	fillNUMAFromTopo(gpus, topo, func() []numaNodeCPUs { return nodes })

	want := []int{0, -1, 1, 2, -1}
	for i, g := range gpus {
		if g.NUMANode != want[i] {
			t.Fatalf("gpu[%d] (index=%d) NUMANode = %d, want %d", i, g.Index, g.NUMANode, want[i])
		}
	}
}

func TestFillNUMAFromTopoPrefersExplicitNUMAColumnWithoutReadingSysfs(t *testing.T) {
	const topo = "\tNPU2\tNPU4\tCPU Affinity\tNUMA Affinity\n" +
		"NPU2\t X \tHCCS\t0-31\t0\n" +
		"NPU4\tHCCS\t X \t32-63\t1\n"
	gpus := []proto.GPUInfo{
		{Index: 2, NUMANode: -1},
		{Index: 4, NUMANode: -1},
	}
	loaded := false
	fillNUMAFromTopo(gpus, topo, func() []numaNodeCPUs {
		loaded = true
		return nil
	})
	if loaded {
		t.Fatal("host sysfs cpulists must not be read when topo already supplies NUMA Affinity")
	}
	if gpus[0].NUMANode != 0 || gpus[1].NUMANode != 1 {
		t.Fatalf("gpus = %+v, want NUMA 0 and 1", gpus)
	}
}

func TestFillNUMAFromTopoLeavesUnknownWhenSysfsMissingOrPartial(t *testing.T) {
	const topo = "\tNPU0\tCPU Affinity\nNPU0\t X \t0-31\n"
	gpus := []proto.GPUInfo{{Index: 0, NUMANode: -1}}

	fillNUMAFromTopo(gpus, topo, func() []numaNodeCPUs { return nil })
	if gpus[0].NUMANode != -1 {
		t.Fatalf("missing sysfs gave NUMANode = %d, want -1", gpus[0].NUMANode)
	}

	// Affinity 0-31 only partially covered by node0 (0-15): must stay -1.
	fillNUMAFromTopo(gpus, topo, func() []numaNodeCPUs {
		return []numaNodeCPUs{{id: 0, cpus: []cpuRange{{0, 15}}}}
	})
	if gpus[0].NUMANode != -1 {
		t.Fatalf("partial sysfs coverage gave NUMANode = %d, want -1", gpus[0].NUMANode)
	}
}

func TestHostNUMACPUListsReadsSysfsUnderHostRoot(t *testing.T) {
	root := t.TempDir()
	for node, cpulist := range map[string]string{
		"node0": "0-95\n",
		"node1": "96-191\n",
		"node3": "288-383\n",
		"nodeX": "0-1\n", // non-numeric ignored
	} {
		dir := filepath.Join(root, "sys", "devices", "system", "node", node)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "cpulist"), []byte(cpulist), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	prevRoot := hostRoot
	prevOnHost := cliOnHost.Swap(true)
	hostRoot = root
	t.Cleanup(func() {
		hostRoot = prevRoot
		cliOnHost.Store(prevOnHost)
	})

	got := hostNUMACPULists()
	want := []numaNodeCPUs{
		{id: 0, cpus: []cpuRange{{0, 95}}},
		{id: 1, cpus: []cpuRange{{96, 191}}},
		{id: 3, cpus: []cpuRange{{288, 383}}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("hostNUMACPULists() = %+v, want %+v", got, want)
	}
}

type topoOnlyProber struct {
	FixedProber
	topo string
}

func (p *topoOnlyProber) Topology(context.Context) string { return p.topo }

func TestProbeWithTopologyEnrichesNonAscendKunlunP800(t *testing.T) {
	topoRaw, err := os.ReadFile(filepath.Join("..", "..", "..", "pkg", "topoparse", "testdata", "xpu-smi-topo-p800.txt"))
	if err != nil {
		t.Fatal(err)
	}
	p := &topoOnlyProber{
		FixedProber: FixedProber{
			VendorName: "kunlun",
			GPUs: []proto.GPUInfo{
				{Index: 0, Vendor: "kunlun", ArchID: "p800", NUMANode: -1, Healthy: true},
				{Index: 1, Vendor: "kunlun", ArchID: "p800", NUMANode: -1, Healthy: true},
			},
		},
		topo: string(topoRaw),
	}
	gpus, raw, err := ProbeWithTopology(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	if raw != string(topoRaw) {
		t.Fatalf("topoRaw mismatch")
	}
	if len(gpus) != 2 || gpus[0].NUMANode != 0 || gpus[1].NUMANode != 0 {
		t.Fatalf("Kunlun P800 GPUs = %+v, want NUMANode=0 on both cards from xpu-smi topo", gpus)
	}
}

func TestFillNUMAFromTopoCachesHostSysfsCPULists(t *testing.T) {
	const topo = "\tNPU0\tCPU Affinity\nNPU0\t X \t96-191\n"
	prevRead := readHostNUMACPULists
	resetHostNUMACPUListsCache()
	calls := 0
	readHostNUMACPULists = func() []numaNodeCPUs {
		calls++
		return []numaNodeCPUs{
			{id: 0, cpus: []cpuRange{{0, 95}}},
			{id: 1, cpus: []cpuRange{{96, 191}}},
		}
	}
	t.Cleanup(func() {
		readHostNUMACPULists = prevRead
		resetHostNUMACPUListsCache()
	})

	for round := 0; round < 3; round++ {
		gpus := []proto.GPUInfo{{Index: 0, NUMANode: -1}}
		FillNUMAFromTopo(gpus, topo, "")
		if gpus[0].NUMANode != 1 {
			t.Fatalf("round %d: NUMANode = %d, want 1", round, gpus[0].NUMANode)
		}
	}
	if calls != 1 {
		t.Fatalf("readHostNUMACPULists called %d times across 3 reports, want 1", calls)
	}
}
