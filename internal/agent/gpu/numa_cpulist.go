package gpu

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/pkg/topoparse"
)

type cpuRange struct {
	lo int
	hi int
}

type numaNodeCPUs struct {
	id   int
	cpus []cpuRange
}

type hostNUMACacheKey struct {
	onHost bool
	root   string
}

var (
	hostNUMACPUListsMu     sync.Mutex
	hostNUMACPUListsCached bool
	hostNUMACPUListsKey    hostNUMACacheKey
	hostNUMACPUListsVal    []numaNodeCPUs
)

// readHostNUMACPULists is the test seam for reading /sys/devices/system/node/node*/cpulist.
var readHostNUMACPULists = hostNUMACPULists

func resetHostNUMACPUListsCache() {
	hostNUMACPUListsMu.Lock()
	hostNUMACPUListsCached = false
	hostNUMACPUListsVal = nil
	hostNUMACPUListsMu.Unlock()
}

func cachedHostNUMACPULists() []numaNodeCPUs {
	key := hostNUMACacheKey{onHost: cliOnHost.Load(), root: hostRoot}
	hostNUMACPUListsMu.Lock()
	if hostNUMACPUListsCached && hostNUMACPUListsKey == key {
		nodes := hostNUMACPUListsVal
		hostNUMACPUListsMu.Unlock()
		return nodes
	}
	hostNUMACPUListsMu.Unlock()

	nodes := readHostNUMACPULists()

	hostNUMACPUListsMu.Lock()
	hostNUMACPUListsCached = true
	hostNUMACPUListsKey = key
	hostNUMACPUListsVal = nodes
	hostNUMACPUListsMu.Unlock()
	return nodes
}

// ProbeWithTopology probes the node's accelerators and, when the vendor CLI
// answered, reads the topology output and fills any unknown NUMANode (< 0)
// fields before callers observe the inventory. It is the shared entry point
// for inventory paths that consume NUMA — conn status reporting (including the
// health findings and partition probes evaluated during that report) and
// doctor. Callers that do not read NUMA (such as engine card binding and
// leases) call Probe directly.
func ProbeWithTopology(ctx context.Context, p Prober) ([]proto.GPUInfo, string, error) {
	gpus, err := p.Probe(ctx)
	if err != nil {
		return gpus, "", err
	}
	topoRaw := p.Topology(ctx)
	FillNUMAFromTopo(gpus, topoRaw, "")
	return gpus, topoRaw, nil
}

// NeedsNUMAFromTopo reports whether any driver-listed card still lacks a known
// NUMA node (NUMANode < 0) and can be enriched from topology output.
func NeedsNUMAFromTopo(gpus []proto.GPUInfo) bool {
	for _, g := range gpus {
		if g.Index >= 0 && g.NUMANode < 0 {
			return true
		}
	}
	return false
}

// FillNUMAFromTopo fills unknown NUMANode (< 0) fields on gpus from parsed
// topology output. It never overwrites an existing NUMANode >= 0 (for example
// from PCIe sysfs). Explicit NUMA Affinity from the topology table is used
// first; when absent (as on Ascend 950DT, whose UB-attached cards have no
// PCIe BDF and whose `npu-smi info -t topo` omits NUMA Affinity), CPU Affinity
// is matched against the host's /sys/devices/system/node/node*/cpulist only
// when the affinity falls unambiguously inside a single NUMA node.
//
// sysfsRoot is where /sys is read from; empty uses the current host (or the
// host mount namespace when RunCLIsOnHost is active) and caches the result
// for the lifetime of the process.
func FillNUMAFromTopo(gpus []proto.GPUInfo, topoRaw, sysfsRoot string) {
	if sysfsRoot != "" {
		fillNUMAFromTopo(gpus, topoRaw, func() []numaNodeCPUs {
			return readNUMACPUListsUnder(sysfsRoot)
		})
		return
	}
	fillNUMAFromTopo(gpus, topoRaw, cachedHostNUMACPULists)
}

func fillNUMAFromTopo(gpus []proto.GPUInfo, topoRaw string, loadNodes func() []numaNodeCPUs) {
	if !NeedsNUMAFromTopo(gpus) || strings.TrimSpace(topoRaw) == "" {
		return
	}
	topo, err := topoparse.ParseAuto(topoRaw)
	if err != nil || topo == nil || len(topo.GPUs) == 0 {
		return
	}
	byIndex := make(map[int]topoparse.GPU, len(topo.GPUs))
	for _, tg := range topo.GPUs {
		byIndex[tg.Index] = tg
	}
	var hostNodes []numaNodeCPUs
	hostLoaded := false
	for i := range gpus {
		if gpus[i].Index < 0 || gpus[i].NUMANode >= 0 {
			continue
		}
		tg, ok := byIndex[gpus[i].Index]
		if !ok {
			continue
		}
		if tg.NUMANode >= 0 {
			gpus[i].NUMANode = tg.NUMANode
			continue
		}
		if strings.TrimSpace(tg.CPUAffinity) == "" {
			continue
		}
		aff, ok := parseCPUList(tg.CPUAffinity)
		if !ok {
			continue
		}
		if !hostLoaded {
			if loadNodes != nil {
				hostNodes = loadNodes()
			}
			hostLoaded = true
		}
		if numa := matchUniqueNUMANode(aff, hostNodes); numa >= 0 {
			gpus[i].NUMANode = numa
		}
	}
}

func hostNUMACPULists() []numaNodeCPUs {
	return parseNUMACPULists(globTool("/sys/devices/system/node/node*/cpulist"), readTool)
}

func readNUMACPUListsUnder(root string) []numaNodeCPUs {
	paths, _ := filepath.Glob(filepath.Join(root, "sys", "devices", "system", "node", "node*", "cpulist"))
	return parseNUMACPULists(paths, os.ReadFile)
}

func parseNUMACPULists(paths []string, read func(string) ([]byte, error)) []numaNodeCPUs {
	if len(paths) == 0 {
		return nil
	}
	nodes := make([]numaNodeCPUs, 0, len(paths))
	for _, p := range paths {
		name := filepath.Base(filepath.Dir(p))
		numStr, ok := strings.CutPrefix(name, "node")
		if !ok || numStr == "" {
			continue
		}
		id, err := strconv.Atoi(numStr)
		if err != nil || id < 0 {
			continue
		}
		raw, err := read(p)
		if err != nil {
			continue
		}
		cpus, ok := parseCPUList(string(raw))
		if !ok {
			continue
		}
		nodes = append(nodes, numaNodeCPUs{id: id, cpus: cpus})
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].id < nodes[j].id })
	return nodes
}

// parseCPUList parses a Linux cpulist string such as "0-31", "288-383", or
// "0-23,48-71" into sorted, merged inclusive CPU intervals.
func parseCPUList(raw string) ([]cpuRange, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, false
	}
	const maxCPUID = 65535
	parts := strings.Split(s, ",")
	ranges := make([]cpuRange, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			return nil, false
		}
		if loStr, hiStr, hasDash := strings.Cut(part, "-"); hasDash {
			lo, err1 := strconv.Atoi(strings.TrimSpace(loStr))
			hi, err2 := strconv.Atoi(strings.TrimSpace(hiStr))
			if err1 != nil || err2 != nil || lo < 0 || hi < lo || hi > maxCPUID {
				return nil, false
			}
			ranges = append(ranges, cpuRange{lo: lo, hi: hi})
			continue
		}
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 || n > maxCPUID {
			return nil, false
		}
		ranges = append(ranges, cpuRange{lo: n, hi: n})
	}
	if len(ranges) == 0 {
		return nil, false
	}
	sort.Slice(ranges, func(i, j int) bool {
		if ranges[i].lo != ranges[j].lo {
			return ranges[i].lo < ranges[j].lo
		}
		return ranges[i].hi < ranges[j].hi
	})
	merged := ranges[:1]
	for _, r := range ranges[1:] {
		last := &merged[len(merged)-1]
		if r.lo <= last.hi+1 {
			if r.hi > last.hi {
				last.hi = r.hi
			}
			continue
		}
		merged = append(merged, r)
	}
	return merged, true
}

// matchUniqueNUMANode returns the NUMA node id when affinity is a non-empty
// subset of exactly one node's CPU list and does not overlap any other node.
// Otherwise it returns -1.
func matchUniqueNUMANode(affinity []cpuRange, nodes []numaNodeCPUs) int {
	if len(affinity) == 0 || len(nodes) == 0 {
		return -1
	}
	matched := -1
	for _, node := range nodes {
		if node.id < 0 || len(node.cpus) == 0 {
			continue
		}
		if !rangesOverlap(affinity, node.cpus) {
			continue
		}
		if matched >= 0 || !rangesSubset(affinity, node.cpus) {
			return -1
		}
		matched = node.id
	}
	return matched
}

func rangesOverlap(a, b []cpuRange) bool {
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		if a[i].hi < b[j].lo {
			i++
		} else if b[j].hi < a[i].lo {
			j++
		} else {
			return true
		}
	}
	return false
}

// rangesSubset reports whether every CPU in sorted, merged a is contained in
// sorted, merged b.
func rangesSubset(a, b []cpuRange) bool {
	j := 0
	for _, ar := range a {
		for j < len(b) && b[j].hi < ar.lo {
			j++
		}
		if j >= len(b) || b[j].lo > ar.lo || b[j].hi < ar.hi {
			return false
		}
	}
	return true
}
