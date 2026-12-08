package planning

import (
	"context"
	"slices"
	"strings"

	"gpuworks.ai/gpuworks/internal/server/placement"
	"gpuworks.ai/gpuworks/internal/server/scheduler"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// CardCountRefusal says that a template's placement rule refused a launch
// for the number of cards it asks for on each node: Requested is the count
// the request states, which the rule does not take on cards like the node's,
// and Accepted is every count up to cardCountProbeLimit it does take,
// ascending. NodeGPUs is how many cards the node has like the one the rule
// was asked about (the template's cards of the same memory): a count above
// it is one the rule takes on a larger node of the kind, not on this one.
type CardCountRefusal struct {
	// Field is the request field that states the count: placement.tp when
	// the degrees are stated, otherwise placement.gpus, the pinned cards.
	Field     string
	Requested int
	Accepted  []int
	NodeGPUs  int
}

// OnNode is the accepted counts the node has the cards for, ascending; empty
// when the rule takes only more cards than the node has.
func (r *CardCountRefusal) OnNode() []int {
	out := []int{}
	for _, count := range r.Accepted {
		if count <= r.NodeGPUs {
			out = append(out, count)
		}
	}
	return out
}

// cardCountProbeLimit is the largest card count per node a rule is asked
// about, unless the node has more cards: the largest fixed count a catalog
// rule states is sixteen.
const cardCountProbeLimit = 16

// CardCountOf reads a plan's refusal as a refusal of the card count the
// request states, nil when it is something else. A rule states the counts it
// takes only in its own code and its reason is prose, so the rule is asked:
// each count from one to cardCountProbeLimit (or the node's own count when
// larger) is offered as that many cards like the node's first, nothing else
// changed; the cards are like the first one the request pins, or the node's
// first when it pins none, and only the node's cards like that one (the
// template's cards of its memory) count as its own. The refusal is about the count when the rule takes some of those
// counts but not the requested one. It is nil when the refusal is not the
// rule's (placement_rejected), the request states no count (the scheduler
// chose among several), the node has no cards, the rule fails, or the rule
// takes no count at all or the requested one: then what it refuses is the
// cards themselves, not how many there are.
//
// The probe runs the rule once per count, so it belongs on the request paths
// that answer a refusal (a create, an evaluation) once they know the launch
// cannot run, not on every plan.
func CardCountOf(in Input, refusal *scheduler.Reason) *CardCountRefusal {
	resolver := strings.TrimSpace(in.PlacementResolver)
	if refusal == nil || refusal.Code != scheduler.ReasonPlacementRejected || resolver == "" {
		return nil
	}
	field, requested := "placement.gpus", len(in.GPUIndexes)
	if in.Parallel.Stated() {
		perNode, err := in.Parallel.GPUsPerNode()
		if err != nil {
			return nil
		}
		field, requested = "placement.tp", perNode
	}
	if requested < 1 {
		return nil
	}
	cards := in.Node.OwnedGPUs()
	if len(cards) == 0 {
		return nil
	}
	like := cards[0]
	if len(in.GPUIndexes) > 0 {
		pinned := slices.IndexFunc(cards, func(card store.GPU) bool { return card.Index == in.GPUIndexes[0] })
		if pinned >= 0 {
			like = cards[pinned]
		}
	}
	// The node's own cards for the count are the ones the request could
	// take together with like: the template's cards (ValidateGPU) of the
	// same memory, for the rule reads the memory of the smallest.
	same := slices.DeleteFunc(slices.Clone(cards), func(card store.GPU) bool {
		return card.MemoryTotal != like.MemoryTotal || (in.ValidateGPU != nil && in.ValidateGPU(card) != nil)
	})
	if len(same) == 0 {
		return nil
	}
	accepted := []int{}
	for count := 1; count <= max(cardCountProbeLimit, len(same)); count++ {
		resolved, err := placement.Resolve(context.Background(), resolver, cardsLike(same, like, count, len(in.GPUIndexes) == 0, in.Parallel.NNodes))
		if err != nil {
			return nil
		}
		if resolved.Reason == "" {
			accepted = append(accepted, count)
		}
	}
	if len(accepted) == 0 || slices.Contains(accepted, requested) {
		return nil
	}
	return &CardCountRefusal{Field: field, Requested: requested, Accepted: accepted, NodeGPUs: len(same)}
}

// cardsLike is what a rule is shown for count cards like card, one of
// cards (the node's cards like it): the same name and memory on each, the
// indexes of cards as far as they go and the next ones after.
func cardsLike(cards []store.GPU, card store.GPU, count int, automatic bool, nnodes int) placement.GPU {
	memory := float64(card.MemoryTotal) / (1 << 30)
	input := placement.GPU{Count: count, Vendor: strings.ToLower(strings.TrimSpace(card.Vendor)), MinMemoryGiB: memory, Automatic: automatic, NNodes: max(nnodes, 1)}
	next := 0
	for i := range count {
		index := next
		if i < len(cards) {
			index = cards[i].Index
		}
		next = max(next, index) + 1
		input.Names = append(input.Names, card.Name)
		input.MemoriesGiB = append(input.MemoriesGiB, memory)
		input.Indexes = append(input.Indexes, index)
	}
	return input
}
