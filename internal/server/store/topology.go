package store

import (
	"encoding/json"
	"sort"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/pkg/topoparse"
)

// parseTopoJSON parses accelerator topology output and returns the serialized
// topoparse.Topology (empty on failure — best-effort).
func parseTopoJSON(raw string, reported ...[]proto.GPUInfo) string {
	topo, err := topoparse.ParseAuto(raw)
	if err != nil || topo == nil {
		return ""
	}
	if len(reported) > 0 {
		numaByIndex := make(map[int]int, len(reported[0]))
		for _, g := range reported[0] {
			numaByIndex[g.Index] = g.NUMANode
		}
		topo.NUMAGroups = map[int][]int{}
		for i := range topo.GPUs {
			if numa, ok := numaByIndex[topo.GPUs[i].Index]; ok && numa >= 0 {
				topo.GPUs[i].NUMANode = numa
			}
			if topo.GPUs[i].NUMANode >= 0 {
				topo.NUMAGroups[topo.GPUs[i].NUMANode] = append(topo.NUMAGroups[topo.GPUs[i].NUMANode], topo.GPUs[i].Index)
			}
		}
	}
	b, err := json.Marshal(topo)
	if err != nil {
		return ""
	}
	return string(b)
}

// numaOnlyTopoJSON is the topology the reported cards' NUMA nodes alone give,
// for a node whose topology output does not parse (AMD reports only a PCI
// and NUMA table, older hy-smi has no --showtopo): the cards and their NUMA
// groups, with no matrix. Empty when no card's NUMA node is known.
func numaOnlyTopoJSON(reported []proto.GPUInfo) string {
	topo := topoparse.Topology{NUMAGroups: map[int][]int{}}
	known := false
	for _, g := range reported {
		if g.Index < 0 { // not a card the vendor tool lists
			continue
		}
		topo.GPUs = append(topo.GPUs, topoparse.GPU{Index: g.Index, NUMANode: g.NUMANode})
		if g.NUMANode >= 0 {
			known = true
			topo.NUMAGroups[g.NUMANode] = append(topo.NUMAGroups[g.NUMANode], g.Index)
		}
	}
	if !known {
		return ""
	}
	sort.Slice(topo.GPUs, func(i, j int) bool { return topo.GPUs[i].Index < topo.GPUs[j].Index })
	for k := range topo.NUMAGroups {
		sort.Ints(topo.NUMAGroups[k])
	}
	b, err := json.Marshal(topo)
	if err != nil {
		return ""
	}
	return string(b)
}

// topoJSONHasMatrix reports whether a stored topology carries a link matrix,
// which a NUMA-only fallback must not replace.
func topoJSONHasMatrix(stored string) bool {
	if stored == "" {
		return false
	}
	var t topoparse.Topology
	return json.Unmarshal([]byte(stored), &t) == nil && len(t.Matrix) > 0
}

// NodeTopology returns the parsed topology for a node, or nil if none stored.
func (s *Store) NodeTopology(nodeID uint) *topoparse.Topology {
	var n Node
	if err := s.db.Select("topo_json").First(&n, nodeID).Error; err != nil {
		return nil
	}
	if n.TopoJSON == "" {
		return nil
	}
	var t topoparse.Topology
	if err := json.Unmarshal([]byte(n.TopoJSON), &t); err != nil {
		return nil
	}
	return &t
}
