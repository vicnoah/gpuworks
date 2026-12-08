package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// An L1 sleep of an instance whose container memory limit cannot hold the
// weights it would move into the engine is refused on both sleep routes
// with SLEEP_MEMORY_LIMIT_INSUFFICIENT, as literal wire JSON: the code, the
// English fallback and the params the console's copy interpolates. The order
// is not changed, and L2, which moves nothing into the container, is not
// refused. No host memory observation is wired, so only the limit refuses.
func TestSleepL1RefusedByTheContainerMemoryLimitAsWireJSON(t *testing.T) {
	const gib = 1 << 30
	f := newSleepFixture(t)
	if _, err := f.st.UpsertModel(&store.Model{Source: "huggingface", SourceID: "org/weights", Revision: "main", Name: "weights", WeightBytes: 14 * gib}); err != nil {
		t.Fatal(err)
	}
	dep := f.deployment(t, &store.Deployment{Name: "limited", ServedName: "limited", Engine: "vllm", Sleepable: true})
	inst := f.instance(t, dep, "limited-1", 0)
	// The launch the agent was sent: an 8 GiB memory limit from the deployment.
	var desired proto.InstanceDesiredState
	if err := json.Unmarshal([]byte(inst.DesiredStateJSON), &desired); err != nil {
		t.Fatal(err)
	}
	desired.Resources = &proto.ContainerResources{MemoryBytes: 8 * gib, MemorySource: proto.ContainerResourceSourceDeployment, CPUSource: proto.ContainerResourceSourceNone}
	raw, _ := json.Marshal(desired)
	if err := f.st.DB().Model(&store.Instance{}).Where("uuid = ?", inst.UUID).Update("spec", string(raw)).Error; err != nil {
		t.Fatal(err)
	}

	const want = `{"code":"SLEEP_MEMORY_LIMIT_INSUFFICIENT","error":"the container's memory limit cannot hold the weights an L1 sleep moves into the engine's host memory; sleep at L2 instead, or raise the limit","params":{"limit_gib":"8.0","need_gib":"14.0","node":"sleep-node"}}`
	deploymentSleep := func(query string) (int, string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/deployments/x/sleep"+query, nil)
		req = req.WithContext(chiRouteContext(req.Context(), map[string]string{"id": strconv.FormatUint(uint64(dep.ID), 10)}))
		rec := httptest.NewRecorder()
		f.h.sleepDeployment(rec, req)
		return rec.Code, rec.Body.String()
	}
	if status, body := deploymentSleep("?level=1"); status != http.StatusConflict || body != want+"\n" {
		t.Fatalf("deployment L1 = %d %s\nwant 409 %s", status, body, want)
	}
	if rec := instanceRequest(f.h.sleepInstance, inst.UUID, "?level=1"); rec.Code != http.StatusConflict || rec.Body.String() != want+"\n" {
		t.Fatalf("instance L1 = %d %s\nwant 409 %s", rec.Code, rec.Body, want)
	}
	if got, _ := f.st.GetDeployment(dep.ID); got.DesiredSleep != 0 || sleepIntent(t, f.st, inst.UUID) != 0 {
		t.Fatal("a refused L1 sleep changed the order")
	}
	if status, body := deploymentSleep("?level=2"); status != http.StatusOK {
		t.Fatalf("deployment L2 = %d %s", status, body)
	}
}
