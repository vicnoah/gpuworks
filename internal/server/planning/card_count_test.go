package planning

import (
	"fmt"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/parallelism"
	"gpuworks.ai/gpuworks/internal/server/scheduler"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// CardCountOf asks the rule itself which counts it takes, on cards like the
// node's, and calls a refusal a count refusal only when the rule takes some
// count but not the one the request states.
func TestCardCountOfAsksTheRuleWhichCountsItTakes(t *testing.T) {
	node := &store.Node{GPUs: []store.GPU{
		{Index: 0, Name: "NVIDIA L40S", Vendor: "NVIDIA", MemoryTotal: 48 << 30},
		{Index: 1, Name: "NVIDIA L40S", Vendor: "NVIDIA", MemoryTotal: 48 << 30},
		{Index: 2, Name: "NVIDIA L40S", Vendor: "NVIDIA", MemoryTotal: 48 << 30},
		{Index: 3, Name: "NVIDIA L40S", Vendor: "NVIDIA", MemoryTotal: 48 << 30},
	}}
	rule := func(body string) string {
		return "def resolve(gpu):\n" + body + "    return accept(gpu_memory_mib_per_device=1024)\n"
	}
	exactlyEight := rule("    if gpu.count != 8: return reject(\"this recipe requires exactly 8 GPUs per node\")\n")
	rejected := &scheduler.Reason{Code: scheduler.ReasonPlacementRejected, Params: map[string]any{"detail": "refused"}}
	for _, test := range []struct {
		name     string
		in       Input
		refusal  *scheduler.Reason
		want     string
		wantNone bool
	}{
		{name: "stated tp the rule does not take, on a node with fewer cards than it does",
			in: Input{Node: node, PlacementResolver: exactlyEight, Parallel: parallelism.Spec{TP: 4}}, refusal: rejected, want: "placement.tp 4 [8] on node 4 []"},
		{name: "tp and pp give the count per node",
			in: Input{Node: node, PlacementResolver: rule("    if gpu.count != 4: return reject(\"four\")\n"), Parallel: parallelism.Spec{TP: 1, PP: 2}}, refusal: rejected, want: "placement.tp 2 [4] on node 4 [4]"},
		{name: "pinned cards state the count when no degree is stated",
			in: Input{Node: node, PlacementResolver: rule("    if gpu.count < 2: return reject(\"two or more\")\n"), GPUIndexes: []int{3}}, refusal: rejected, want: "placement.gpus 1 [2 3 4 5 6 7 8 9 10 11 12 13 14 15 16] on node 4 [2 3 4]"},
		// The rule is asked about cards like the one the request pins, not
		// the node's first: on the 80 GiB card it takes two.
		{name: "a mixed node is asked about the pinned card",
			in: Input{Node: &store.Node{GPUs: []store.GPU{
				{Index: 0, Name: "small", Vendor: "NVIDIA", MemoryTotal: 24 << 30},
				{Index: 1, Name: "large", Vendor: "NVIDIA", MemoryTotal: 80 << 30},
				{Index: 2, Name: "large", Vendor: "NVIDIA", MemoryTotal: 80 << 30},
			}}, PlacementResolver: rule("    if gpu.min_memory_gib < 80 or gpu.count != 2: return reject(\"two large\")\n"), GPUIndexes: []int{1}}, refusal: rejected, want: "placement.gpus 1 [2] on node 2 [2]"},
		// Only the node's cards like the one asked about are its own: two
		// 80 GiB cards cannot be set to the three the rule wants, whatever
		// the 24 GiB card adds to the node's total.
		{name: "a mixed node counts only the cards like the one asked about",
			in: Input{Node: &store.Node{GPUs: []store.GPU{
				{Index: 0, Name: "large", Vendor: "NVIDIA", MemoryTotal: 80 << 30},
				{Index: 1, Name: "large", Vendor: "NVIDIA", MemoryTotal: 80 << 30},
				{Index: 2, Name: "small", Vendor: "NVIDIA", MemoryTotal: 24 << 30},
			}}, PlacementResolver: rule("    if gpu.min_memory_gib < 80 or gpu.count != 3: return reject(\"three large\")\n"), GPUIndexes: []int{0}}, refusal: rejected, want: "placement.gpus 1 [3] on node 2 []"},
		// Two models the template takes, of one memory, can be pinned
		// together: both are the node's own for the count.
		{name: "cards of two models the template takes count together",
			in: Input{Node: &store.Node{GPUs: []store.GPU{
				{Index: 0, Name: "K100", Vendor: "hygon", MemoryTotal: 64 << 30},
				{Index: 1, Name: "BW1000", Vendor: "hygon", MemoryTotal: 64 << 30},
			}}, PlacementResolver: rule("    if gpu.count < 2: return reject(\"two or more\")\n"), GPUIndexes: []int{0}, ValidateGPU: func(store.GPU) error { return nil }}, refusal: rejected, want: "placement.gpus 1 [2 3 4 5 6 7 8 9 10 11 12 13 14 15 16] on node 2 [2]"},
		// A card the template does not take is not the node's own for the
		// count, whatever its memory.
		{name: "a card the template does not take does not count",
			in: Input{Node: &store.Node{GPUs: []store.GPU{
				{Index: 0, Name: "K100", Vendor: "hygon", MemoryTotal: 64 << 30},
				{Index: 1, Name: "K500", Vendor: "hygon", MemoryTotal: 64 << 30},
			}}, PlacementResolver: rule("    if gpu.count < 2: return reject(\"two or more\")\n"), GPUIndexes: []int{0}, ValidateGPU: func(card store.GPU) error {
				if card.Name == "K500" {
					return fmt.Errorf("not the template's")
				}
				return nil
			}}, refusal: rejected, want: "placement.gpus 1 [2 3 4 5 6 7 8 9 10 11 12 13 14 15 16] on node 1 []"},
		{name: "eight cards of two models do not make eight of the pinned one",
			in: Input{Node: &store.Node{GPUs: []store.GPU{
				{Index: 0, Name: "A", Vendor: "NVIDIA", MemoryTotal: 80 << 30}, {Index: 1, Name: "A", Vendor: "NVIDIA", MemoryTotal: 80 << 30},
				{Index: 2, Name: "A", Vendor: "NVIDIA", MemoryTotal: 80 << 30}, {Index: 3, Name: "A", Vendor: "NVIDIA", MemoryTotal: 80 << 30},
				{Index: 4, Name: "B", Vendor: "NVIDIA", MemoryTotal: 48 << 30}, {Index: 5, Name: "B", Vendor: "NVIDIA", MemoryTotal: 48 << 30},
				{Index: 6, Name: "B", Vendor: "NVIDIA", MemoryTotal: 48 << 30}, {Index: 7, Name: "B", Vendor: "NVIDIA", MemoryTotal: 48 << 30},
			}}, PlacementResolver: exactlyEight, GPUIndexes: []int{4}, Parallel: parallelism.Spec{TP: 4}}, refusal: rejected, want: "placement.tp 4 [8] on node 4 []"},
		{name: "the rule reads nnodes",
			in: Input{Node: node, PlacementResolver: rule("    if gpu.nnodes != 2 or gpu.count != 2: return reject(\"two by two\")\n"), Parallel: parallelism.Spec{TP: 2, NNodes: 2}}, refusal: rejected, want: "placement.tp 1 [2] on node 4 [2]"},
		{name: "a memory rule takes no count at all", wantNone: true,
			in: Input{Node: node, PlacementResolver: rule("    if gpu.min_memory_gib < 80: return reject(\"80 GiB\")\n"), Parallel: parallelism.Spec{TP: 2}}, refusal: rejected},
		{name: "the requested count is taken: the refusal is about something else", wantNone: true,
			in: Input{Node: node, PlacementResolver: rule("    if gpu.count != 2: return reject(\"two\")\n"), Parallel: parallelism.Spec{TP: 2}}, refusal: rejected},
		{name: "automatic: the scheduler chose the counts", wantNone: true,
			in: Input{Node: node, PlacementResolver: exactlyEight}, refusal: rejected},
		{name: "a refusal that is not the rule's", wantNone: true,
			in: Input{Node: node, PlacementResolver: exactlyEight, Parallel: parallelism.Spec{TP: 4}}, refusal: &scheduler.Reason{Code: scheduler.ReasonNoFit}},
		{name: "no rule", wantNone: true,
			in: Input{Node: node, Parallel: parallelism.Spec{TP: 4}}, refusal: rejected},
		{name: "a rule that fails", wantNone: true,
			in: Input{Node: node, PlacementResolver: rule("    if gpu.count != 8: return reject(\"\")\n"), Parallel: parallelism.Spec{TP: 4}}, refusal: rejected},
		{name: "a node without cards", wantNone: true,
			in: Input{Node: &store.Node{}, PlacementResolver: exactlyEight, Parallel: parallelism.Spec{TP: 4}}, refusal: rejected},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := CardCountOf(test.in, test.refusal)
			if test.wantNone {
				if got != nil {
					t.Fatalf("CardCountOf = %+v, want none", got)
				}
				return
			}
			if got == nil || fmt.Sprintf("%s %d %v on node %d %v", got.Field, got.Requested, got.Accepted, got.NodeGPUs, got.OnNode()) != test.want {
				t.Fatalf("CardCountOf = %+v, want %s", got, test.want)
			}
		})
	}
}

// The cards the rule is shown are the node's own as far as they go, then
// further indexes, all like the card asked about.
func TestCardsLikeExtendsTheNodesOwnCards(t *testing.T) {
	cards := []store.GPU{{Index: 2, Name: "A", Vendor: " NVIDIA ", MemoryTotal: 24 << 30}, {Index: 5, Name: "B", MemoryTotal: 80 << 30}}
	got := cardsLike(cards, cards[0], 4, true, 0)
	if fmt.Sprintf("%v %v %v %v %v %v %v %v", got.Count, got.Indexes, got.Names, got.MemoriesGiB, got.MinMemoryGiB, got.Vendor, got.Automatic, got.NNodes) != "4 [2 5 6 7] [A A A A] [24 24 24 24] 24 nvidia true 1" {
		t.Fatalf("cardsLike = %+v", got)
	}
}

func TestCardsLikeCopiesTheCardAskedAbout(t *testing.T) {
	cards := []store.GPU{{Index: 0, Name: "A", MemoryTotal: 24 << 30}, {Index: 1, Name: "B", MemoryTotal: 80 << 30}}
	got := cardsLike(cards, cards[1], 3, false, 2)
	if fmt.Sprintf("%v %v %v %v %v %v", got.Count, got.Indexes, got.Names, got.MemoriesGiB, got.Automatic, got.NNodes) != "3 [0 1 2] [B B B] [80 80 80] false 2" {
		t.Fatalf("cardsLike = %+v", got)
	}
}

// Of two refused shapes the same size, both of whose nodes can take a count,
// the answer is the same whichever the pool reads first.
func TestCardCountAcrossDoesNotDependOnTheOrderOfEqualNodes(t *testing.T) {
	cards := func(name string, memory int64) *store.Node {
		gpus := make([]store.GPU, 4)
		for i := range gpus {
			gpus[i] = store.GPU{Index: i, Name: name, Vendor: "NVIDIA", MemoryTotal: memory}
		}
		return &store.Node{GPUs: gpus}
	}
	rule := "def resolve(gpu):\n    if gpu.count != 2: return reject(\"two\")\n    return accept(gpu_memory_mib_per_device=1024)\n"
	rejected := scheduler.Reason{Code: scheduler.ReasonPlacementRejected, Params: map[string]any{"detail": "two"}}
	a := refusedShape{node: "node-a", reason: rejected, input: Input{Node: cards("A", 80<<30), PlacementResolver: rule, Parallel: parallelism.Spec{TP: 4}}}
	b := refusedShape{node: "node-b", reason: rejected, input: Input{Node: cards("B", 48<<30), PlacementResolver: rule, Parallel: parallelism.Spec{TP: 4}}}
	for _, order := range [][]refusedShape{{a, b}, {b, a}} {
		got, count := cardCountAcross(order)
		if count == nil || got.node != "node-a" {
			t.Fatalf("order %s, %s: answered on %q (%+v), want node-a", order[0].node, order[1].node, got.node, count)
		}
	}
}
