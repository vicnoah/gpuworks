package planning

import (
	"testing"

	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/placement"
)

// A card a request pins twice is refused by its path, never counted twice
// (verify on 122 after #281: {"gpus":[0,0],"tp":4} on two nodes passed the
// fit rule and waited for ever as no_free_gpu).
func TestRequestPlacementRefusesACardPinnedTwice(t *testing.T) {
	four := 4
	for _, tc := range []struct {
		name  string
		doc   *placement.Document
		field string
		gpu   int
	}{
		{"gpus", &placement.Document{GPUs: []int{0, 0}, TP: &four}, "placement.gpus[1]", 0},
		{"gpus later", &placement.Document{GPUs: []int{1, 2, 1}}, "placement.gpus[2]", 1},
		{"echoed gpu_indexes", &placement.Document{GPUIndexes: []int{3, 3}}, "placement.gpu_indexes[1]", 3},
		{"a multi-node unit", &placement.Document{Units: []placement.Unit{{NodeUUID: "a", GPUIndexes: []int{0, 0}}}}, "placement.units[0].gpus[1]", 0},
		{"a follower rank", &placement.Document{Units: []placement.Unit{{NodeUUID: "a", Followers: []placement.Rank{{NodeUUID: "b", GPUIndexes: []int{2, 2}}}}}}, "placement.units[0].followers[0].gpus[1]", 2},
		{"a PD unit", &placement.Document{PD: &placement.PD{Roles: map[string]placement.Role{"decode": {Units: []placement.Unit{{NodeUUID: "a", GPUIndexes: []int{5, 5}}}}}}}, "placement.pd.roles.decode.units[0].gpus[1]", 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, params := placementProductError(t, RequestPlacementNumbers(tc.doc))
			if code != messages.ErrorPlacementGPUDuplicate || params["field"] != tc.field || params["gpu"] != tc.gpu {
				t.Fatalf("code %s params %v, want %s on %s for card %d", code, params, messages.ErrorPlacementGPUDuplicate, tc.field, tc.gpu)
			}
		})
	}
	// The same card on two ranks of a unit is two cards: each rank is its own
	// node.
	if err := RequestPlacementNumbers(&placement.Document{Units: []placement.Unit{{NodeUUID: "a", GPUIndexes: []int{0}, Followers: []placement.Rank{{NodeUUID: "b", GPUIndexes: []int{0}}}}}}); err != nil {
		t.Fatalf("one card on each of two ranks: %v", err)
	}
	// A stored row that pins a card twice still reads; it counts its cards
	// once.
	stored, err := ParsePlacement(`{"gpus":[0,0],"tp":1}`)
	if err != nil {
		t.Fatal(err)
	}
	if len(stored.GPUIndexes) != 1 {
		t.Fatalf("a stored row pinning card 0 twice reads %v, want it once", stored.GPUIndexes)
	}
	if err := CheckPinnedParallelism(stored, 1, 1); err != nil {
		t.Fatalf("tp 1 over one distinct card: %v", err)
	}
}
