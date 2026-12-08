package resourceclaim

import (
	"errors"
	"fmt"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/provider"
	"gpuworks.ai/gpuworks/internal/server/provider/zstack/cloud/apiclient"
	"gpuworks.ai/gpuworks/internal/server/provider/zstack/cloud/inventory"
)

func TestIsAllocatableGPURequiresEnabledAndUnallocated(t *testing.T) {
	for name, gpu := range map[string]inventory.CloudGPU{
		"free":         {State: "Enabled", Allocation: "Unallocated"},
		"allocated":    {State: "Enabled", Allocation: "Allocated"},
		"disabled":     {State: "Disabled", Allocation: "Unallocated"},
		"both invalid": {State: "Disabled", Allocation: "Allocated"},
	} {
		want := name == "free"
		if got := isAllocatableGPU(gpu); got != want {
			t.Errorf("%s: allocatable = %v, want %v", name, got, want)
		}
	}
}

// Only what Cloud answered is the platform refusing a reservation: a
// request this side could not build never reached Cloud, so it is a failure
// here and the pass fails instead (GWKS-587).
func TestOnlyWhatCloudAnsweredIsAPlatformRefusal(t *testing.T) {
	refused := func(err error) bool {
		var r *provider.ReservationRefusedError
		return errors.As(err, &r)
	}
	for name, tc := range map[string]struct {
		err  error
		want bool
	}{
		"rejected by Cloud":  {&apiclient.APIError{Kind: apiclient.ErrorRequest, StatusCode: 400}, true},
		"Cloud unreachable":  {&apiclient.APIError{Kind: apiclient.ErrorNetwork, Phase: apiclient.PhaseConnect}, true},
		"never sent":         {fmt.Errorf("query host: %w", &apiclient.APIError{Kind: apiclient.ErrorRequest, Unsent: true}), false},
		"not a Cloud answer": {errors.New("database is locked"), false},
	} {
		if got := refused(platformRefusal(tc.err)); got != tc.want {
			t.Errorf("%s: refusal = %v, want %v", name, got, tc.want)
		}
	}
	if platformRefusal(nil) != nil {
		t.Error("no error became one")
	}
}
