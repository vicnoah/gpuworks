package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// unappliedFixture is an editable deployment with one running instance that
// started an hour ago, before any edit of the test.
func unappliedFixture(t *testing.T) (*apiHandlers, *store.Store, dto.Deployment) {
	t.Helper()
	h, st := automaticPlacementFixture(t)
	dep := editableDeployment(t, h, automaticPlacementModel(t, st))
	if _, err := st.CreateInstance(&store.Instance{UUID: "unapplied-0", DeploymentID: dep.ID, NodeID: nodeIDOf(t, st, "auto-big"), State: proto.InstRunning, CreatedAt: time.Now().UTC().Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	return h, st, dep
}

// saveWithoutRestart changes a launch parameter with apply=none.
func saveWithoutRestart(t *testing.T, h *apiHandlers, id uint) {
	t.Helper()
	draft, _ := getDraft(t, h, id)
	edit := draft.Deployment
	edit.QuickParams = cloneAnyMap(edit.QuickParams)
	edit.QuickParams["max_model_len"] = 4096
	status, body := putEdit(t, h, id, dto.DeploymentEditRequest{Deployment: edit, BaseRevision: draft.Revision, Apply: string(store.EditApplyNone)}, false)
	if status != http.StatusOK || !decodeEditResult(t, body).Plan.Restart {
		t.Fatalf("save without restart = %d %s", status, body)
	}
}

func deploymentWire(t *testing.T, h *apiHandlers, id uint) map[string]json.RawMessage {
	t.Helper()
	rec := httptest.NewRecorder()
	h.getDeployment(rec, withID(httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/v1/deployments/%d", id), nil), id))
	if rec.Code != http.StatusOK {
		t.Fatalf("detail = %d %s", rec.Code, rec.Body)
	}
	var wire map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &wire); err != nil {
		t.Fatal(err)
	}
	return wire
}

// GWKS-740: a launch change saved with apply=none left the running instance
// on the old configuration, and the same draft sent back with apply=all was
// refused because nothing changed, so the save could never be applied by an
// edit. The save is now recorded: the deployment and its instance say the
// instance lags, and an unchanged edit with apply=all replaces it.
func TestUnchangedEditReplacesInstancesASaveLeftBehind(t *testing.T) {
	h, st, dep := unappliedFixture(t)
	if wire := deploymentWire(t, h, dep.ID); wire["outdated_instances"] != nil || wire["launch_config_changed_at"] != nil {
		t.Fatalf("a deployment with no save reports a lag: %s %s", wire["outdated_instances"], wire["launch_config_changed_at"])
	}
	saveWithoutRestart(t, h, dep.ID)
	row, _ := st.GetDeployment(dep.ID)
	if row.LaunchConfigChangedAt == nil {
		t.Fatal("the save did not record when the configuration changed")
	}
	if inst, _ := st.InstanceByUUID("unapplied-0"); inst.State != proto.InstRunning {
		t.Fatalf("apply=none touched the instance: %s", inst.State)
	}
	// The second replica started after the save and runs the new
	// configuration.
	if _, err := st.CreateInstance(&store.Instance{UUID: "unapplied-1", DeploymentID: dep.ID, NodeID: nodeIDOf(t, st, "auto-big"), State: proto.InstRunning, CreatedAt: row.LaunchConfigChangedAt.Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}

	wire := deploymentWire(t, h, dep.ID)
	if string(wire["outdated_instances"]) != "1" || wire["launch_config_changed_at"] == nil {
		t.Fatalf("detail after the save: outdated_instances=%s launch_config_changed_at=%s", wire["outdated_instances"], wire["launch_config_changed_at"])
	}
	var instances []map[string]json.RawMessage
	if err := json.Unmarshal(wire["instances"], &instances); err != nil || len(instances) != 2 {
		t.Fatalf("instances after the save = %s (%v)", wire["instances"], err)
	}
	for _, inst := range instances {
		var uuid string
		_ = json.Unmarshal(inst["uuid"], &uuid)
		if outdated := string(inst["launch_config_outdated"]); (uuid == "unapplied-0") != (outdated == "true") || (uuid == "unapplied-1" && outdated != "") {
			t.Fatalf("instance %s launch_config_outdated=%q, want true only for the one started before the save", uuid, outdated)
		}
	}

	draft, _ := getDraft(t, h, dep.ID)
	unchanged := dto.DeploymentEditRequest{Deployment: draft.Deployment, BaseRevision: draft.Revision}
	status, body := putEdit(t, h, dep.ID, unchanged, true)
	plan := decodePlan(t, body)
	if status != http.StatusOK || plan.Restart || len(plan.Changes) != 0 || plan.OutdatedInstances != 1 ||
		plan.DefaultApply != string(store.EditApplyNone) || !slices.Equal(plan.ApplyOptions, []string{"rolling", "all", "none"}) {
		t.Fatalf("plan of an unchanged edit with a lagging instance = %d %s", status, body)
	}
	// Naming no apply takes the default, none: the instance is not replaced
	// because a client resent the draft.
	if status, body := putEdit(t, h, dep.ID, unchanged, false); status != http.StatusOK {
		t.Fatalf("unchanged edit without apply = %d %s", status, body)
	}
	if inst, _ := st.InstanceByUUID("unapplied-0"); inst.State != proto.InstRunning {
		t.Fatalf("an edit that named no apply replaced the instance: %s", inst.State)
	}
	if event, found, err := st.LatestScheduleEvent(dep.ID); err != nil || !found || event.Code != store.EventDeploymentEdited {
		t.Fatalf("an edit that changed and replaced nothing recorded %+v (found=%v err=%v)", event, found, err)
	}

	unchanged.Apply = string(store.EditApplyAll)
	status, body = putEdit(t, h, dep.ID, unchanged, false)
	if status != http.StatusOK {
		t.Fatalf("unchanged edit with apply=all = %d %s, want it to replace the lagging instance", status, body)
	}
	// apply=all is the existing replacement of every replica (ADR 0128
	// decision 4): the one already up to date is replaced too.
	for _, uuid := range []string{"unapplied-0", "unapplied-1"} {
		if inst, _ := st.InstanceByUUID(uuid); inst.State != proto.InstRemoving {
			t.Fatalf("apply=all left instance %s %s", uuid, inst.State)
		}
	}
	// The replacement is a restart and is recorded as the restart endpoint
	// records one, not as an edit of no fields.
	if event, found, err := st.LatestScheduleEvent(dep.ID); err != nil || !found || event.Code != store.EventDeploymentRestarted || !strings.Contains(event.Data, `"instances":2`) {
		t.Fatalf("unchanged edit with apply=all recorded %+v (found=%v err=%v)", event, found, err)
	}
	if after, _ := st.GetDeployment(dep.ID); !after.LaunchConfigChangedAt.Equal(*row.LaunchConfigChangedAt) {
		t.Fatalf("an edit that changed nothing moved launch_config_changed_at: %v -> %v", row.LaunchConfigChangedAt, after.LaunchConfigChangedAt)
	}
	if wire := deploymentWire(t, h, dep.ID); wire["outdated_instances"] != nil {
		t.Fatalf("a retired instance still counts as lagging: %s", wire["outdated_instances"])
	}
}

// An unchanged edit with apply=rolling asks for the rolling restart and
// records it as the restart endpoint does, with the replicas it replaces.
func TestUnchangedRollingEditRecordsARollingRestart(t *testing.T) {
	h, st, dep := unappliedFixture(t)
	saveWithoutRestart(t, h, dep.ID)
	draft, _ := getDraft(t, h, dep.ID)
	status, body := putEdit(t, h, dep.ID, dto.DeploymentEditRequest{Deployment: draft.Deployment, BaseRevision: draft.Revision, Apply: string(store.EditApplyRolling)}, false)
	if status != http.StatusOK {
		t.Fatalf("unchanged edit with apply=rolling = %d %s", status, body)
	}
	if row, _ := st.GetDeployment(dep.ID); row.RestartRequestedAt == nil {
		t.Fatal("apply=rolling did not ask for a rolling restart")
	}
	if event, found, err := st.LatestScheduleEvent(dep.ID); err != nil || !found || event.Code != store.EventDeploymentRollingRestarted || !strings.Contains(event.Data, `"replicas":2`) {
		t.Fatalf("unchanged edit with apply=rolling recorded %+v (found=%v err=%v)", event, found, err)
	}
}

// Under a sleep order, replacing lagging instances wakes them, which is asked
// for (can_wake with apply=all), not defaulted to; a live-only edit offers the
// replacement too without making it its default.
func TestLaggingInstancesPlanUnderASleepOrderAndForALiveEdit(t *testing.T) {
	h, st, dep := unappliedFixture(t)
	saveWithoutRestart(t, h, dep.ID)

	draft, _ := getDraft(t, h, dep.ID)
	live := draft.Deployment
	live.RoutingPolicy = "least_request"
	status, body := putEdit(t, h, dep.ID, dto.DeploymentEditRequest{Deployment: live, BaseRevision: draft.Revision}, true)
	plan := decodePlan(t, body)
	if status != http.StatusOK || plan.Restart || plan.DefaultApply != string(store.EditApplyNone) || !slices.Contains(plan.ApplyOptions, string(store.EditApplyRolling)) {
		t.Fatalf("live-only plan with a lagging instance = %d %s", status, body)
	}

	if err := st.DB().Model(&store.Deployment{}).Where("id = ?", dep.ID).Update("desired_sleep", 1).Error; err != nil {
		t.Fatal(err)
	}
	draft, _ = getDraft(t, h, dep.ID)
	status, body = putEdit(t, h, dep.ID, dto.DeploymentEditRequest{Deployment: draft.Deployment, BaseRevision: draft.Revision}, true)
	plan = decodePlan(t, body)
	if status != http.StatusOK || !plan.CanWake || plan.DefaultApply != string(store.EditApplyNone) || !slices.Equal(plan.ApplyOptions, []string{"none", "all"}) {
		t.Fatalf("plan under a sleep order with a lagging instance = %d %s", status, body)
	}
}
