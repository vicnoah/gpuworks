package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/pdmode"
	"gpuworks.ai/gpuworks/internal/server/planning"
	"gpuworks.ai/gpuworks/internal/server/store"
)

func TestDeploymentPDPinnedWaitOnlyNamesTheUnscheduledUnit(t *testing.T) {
	f := newPDStateFixture(t)
	dep := mustDeployment(t, f.store, f.id)
	pd, err := planning.PDOf(dep.Placement)
	if err != nil {
		t.Fatal(err)
	}
	var prefillKey string
	mode, _ := pdmode.Lookup(pd.Mode)
	for _, unit := range pd.UnitsOf(mode) {
		if unit.Role == pdmode.RolePrefill && unit.Index == 0 {
			prefillKey = unit.Key()
		}
	}
	if prefillKey == "" {
		t.Fatal("fixture has no first prefill unit")
	}
	if err := f.store.UpdateInstanceStatus(proto.InstanceStatus{UUID: "prefill-0", State: proto.InstStopped}); err != nil {
		t.Fatal(err)
	}
	params := map[string]any{
		"node": "pd-a", "gpus": []any{float64(0)},
		"holders": []any{map[string]any{"deployment": "chat-bot", "state": "running"}},
	}
	f.store.AddDeploymentEventCode(store.DefaultTenantID, f.id, store.EventKindSchedule, store.EventDeploymentUnschedulable, map[string]any{
		"role": "prefill", "unit": 0, "unit_key": prefillKey,
		"scheduler": map[string]any{"code": "pinned_gpus_unavailable", "params": params},
	})
	checkWait := func(want bool) {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/v1/deployments/%d", f.id), nil)
		f.handlers.getDeployment(rec, withID(req, f.id))
		if rec.Code != http.StatusOK {
			t.Fatalf("get deployment: %d %s", rec.Code, rec.Body.String())
		}
		var got struct {
			PD struct {
				Roles []struct {
					Role  string                       `json:"role"`
					Units []map[string]json.RawMessage `json:"units"`
				} `json:"roles"`
			} `json:"pd"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		var checked bool
		for _, role := range got.PD.Roles {
			for index, unit := range role.Units {
				wait, present := unit["placement_wait"]
				firstPrefill := role.Role == "prefill" && index == 0
				checked = checked || firstPrefill
				expected := want && firstPrefill
				if present != expected {
					t.Errorf("%s unit %d: placement_wait = %s, want present: %t", role.Role, index, wait, expected)
				}
				if present {
					var fields map[string]any
					if err := json.Unmarshal(wait, &fields); err != nil {
						t.Fatal(err)
					}
					expectedFields := map[string]any{"code": "pinned_gpus_unavailable", "params": params}
					if !reflect.DeepEqual(fields, expectedFields) {
						t.Errorf("placement_wait = %s, want %#v", wait, expectedFields)
					}
				}
			}
		}
		if !checked {
			t.Fatal("response did not include the first prefill unit")
		}
	}
	checkWait(true)
	node, err := f.store.NodeByUUID("pd-a")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.CreateInstance(&store.Instance{UUID: "prefill-start-failed", DeploymentID: f.id, NodeID: node.ID,
		State: proto.InstFailed, Role: "prefill", GPUIndexes: "[0]", CreatedAt: time.Now().Add(time.Second)}); err != nil {
		t.Fatal(err)
	}
	checkWait(false)
}
