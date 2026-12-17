package topoparse

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// hy-smi --showtopo prints several tables between "====" rules, each headed
// by a title line: "Link accessible between HCUs", "Weight between HCUs",
// "Hops between HCUs", "Link Type between HCUs", followed by one line per
// card for its NUMA node. Only the link type table says what kind of link
// joins two cards; the per-card lines say where each card sits.
const hygonLinkTypeTitle = "Link Type between"

var hygonNUMALine = regexp.MustCompile(`(?i)^HCU\[(\d+)\]\s*:\s*\(Topology\)\s*Numa Node\s*(-?\d+)`)

func isHygonShowTopo(showtopo string) bool {
	return strings.Contains(showtopo, hygonLinkTypeTitle)
}

// parseHygonShowTopo reads `hy-smi --showtopo`: the link type table as the
// matrix, and the cards' NUMA nodes.
//
// hy-smi names a PCIe link "PCIE" without saying how far it travels. The
// NUMA nodes do say whether it crosses CPUs, so a PCIe link between cards of
// one NUMA node is classed NODE and one between NUMA nodes SYS, the classes
// nvidia-smi uses for the same paths; without both nodes it stays unknown.
// The raw "PCIE" is kept for display.
func parseHygonShowTopo(output string) (*Topology, error) {
	output = ansiEscape.ReplaceAllString(output, "")
	lines := strings.Split(output, "\n")
	start := -1
	for i, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), hygonLinkTypeTitle) {
			start = i + 1
			break
		}
	}
	if start < 0 {
		return nil, fmt.Errorf("topoparse: no hy-smi link type table")
	}
	var table []string
	for _, line := range lines[start:] {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "=") {
			break
		}
		if trimmed != "" {
			table = append(table, line)
		}
	}
	topo, err := ParseMatrix(strings.Join(table, "\n"))
	if err != nil {
		return nil, err
	}

	numa := map[int]int{}
	for _, line := range lines {
		if m := hygonNUMALine.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
			idx, _ := strconv.Atoi(m[1])
			node, _ := strconv.Atoi(m[2])
			numa[idx] = node
		}
	}
	topo.NUMAGroups = map[int][]int{}
	for i := range topo.GPUs {
		node, ok := numa[topo.GPUs[i].Index]
		if !ok || node < 0 {
			continue
		}
		topo.GPUs[i].NUMANode = node
		topo.NUMAGroups[node] = append(topo.NUMAGroups[node], topo.GPUs[i].Index)
	}
	for k := range topo.NUMAGroups {
		sort.Ints(topo.NUMAGroups[k])
	}

	for i := range topo.Matrix {
		for j := range topo.Matrix[i] {
			link := &topo.Matrix[i][j]
			switch {
			case i == j:
				if link.Raw != "" {
					*link = Link{Raw: "X", Class: LinkSelf}
				}
			case strings.EqualFold(link.Raw, "PCIE"):
				a, aok := numa[i]
				b, bok := numa[j]
				switch {
				case !aok || !bok || a < 0 || b < 0:
					link.Class = LinkUnknown
				case a == b:
					link.Class = LinkNODE
				default:
					link.Class = LinkSYS
				}
			}
		}
	}
	topo.FastCliques = computeFastCliques(topo.Matrix)
	topo.NVLinkCliques = cloneCliques(topo.FastCliques)
	return topo, nil
}
