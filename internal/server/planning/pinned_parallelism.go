package planning

import (
	"fmt"

	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/parallelism"
)

// CheckPinnedParallelism refuses stated degrees that need more cards than
// the placement pins, or, across nodes, do not use exactly the pinned cards
// (PLACEMENT_PARALLEL_CARDS_MISMATCH on placement.tp). Before, a degree
// larger than the pins came back from the engine as a topology error, and
// across nodes a smaller one ran on a subset of each node's pins and left
// the rest idle without a word (GWKS-582/589).
//
// Across nodes every rank runs on its node's pins: TP×PP×DP over the whole
// deployment must equal the cards pinned on each node times nnodes.
//
// On one node the pins are a pool, not a reservation: each replica takes
// TP×PP×DP cards from it, so one replica must fit (required ≤ pinned), and
// a spare pinned card is allowed. How many replicas the pool holds is
// GWKS-572's rule (PinnedReplicaShortfallOf).
//
// Nothing is judged without pinned cards, without a stated TP (the degree
// is then derived from the pins), or for a PD placement, whose roles carry
// their own degrees and pins (ValidatePD). dp is the launch's data-parallel
// degree, one when it states none.
func CheckPinnedParallelism(p Placement, nnodes, dp int) error {
	pinned := len(p.GPUIndexes)
	if pinned == 0 || p.TP < 1 || p.PD != nil {
		return nil
	}
	spec := parallelism.Spec{TP: p.TP, PP: p.PP, DP: dp, NNodes: nnodes}.Normalized()
	required := spec.TP * spec.PP * spec.DP
	fits := required == pinned*spec.NNodes
	if spec.NNodes == 1 {
		fits = required <= pinned
	}
	if fits {
		return nil
	}
	return messages.NewProductError(messages.ErrorPlacementParallelCardsMismatch,
		fmt.Sprintf("tensor parallel %d × pipeline parallel %d × data parallel %d needs %d GPUs, which does not fit the %d pinned on each of %d node(s)",
			spec.TP, spec.PP, spec.DP, required, pinned, spec.NNodes),
		map[string]any{"field": "placement.tp", "tp": spec.TP, "pp": spec.PP, "dp": spec.DP,
			"gpus": pinned, "nnodes": spec.NNodes, "required": required, "pinned": pinned * spec.NNodes})
}
