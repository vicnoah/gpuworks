package deployment

import (
	"path/filepath"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// The edit preview reads the deployment it edits for the replica rule as the
// launch base does (evaluationLaunchBase): a deployment that is gone is
// previewed as a new one, but a failed read fails the evaluation rather than
// judging the draft as new and answering DISTRIBUTED_REPLICA_COUNT on a
// replica count the edit does not change.
func TestEditPreviewDistinguishesMissingFromStoreFailure(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "evaluate.db"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	s := New(Deps{Store: st})
	multi := &dto.DeployRequest{NNodes: 2, Replicas: 2}
	for _, c := range []struct {
		id  uint
		req *dto.DeployRequest
	}{{0, multi}, {98765, multi}, {98765, &dto.DeployRequest{Replicas: 2}}} {
		dep, err := s.editedDeployment(c.id, c.req)
		if err != nil || dep != nil {
			t.Fatalf("edited %d (nnodes %d) = %+v, %v; want none", c.id, c.req.NNodes, dep, err)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.editedDeployment(98765, multi); err == nil {
		t.Fatal("closed store was silently treated as a missing deployment")
	}
}
