package store

import (
	"encoding/json"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

func TestInstanceEventCodeMigrationAndHistoricalCompatibility(t *testing.T) {
	st, err := Open(memdb.DSN(t, "instance_event_i18n"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	version, err := st.CurrentMigration()
	if err != nil {
		t.Fatal(err)
	}
	if version < 56 || !st.DB().Migrator().HasColumn(&InstanceEvent{}, "Code") {
		t.Fatalf("instance event code migration missing: version=%d", version)
	}

	dep := fixtureDeploymentID(t, st)
	st.AddInstanceEventCode(&Instance{ID: 1, UUID: "uuid-1", DeploymentID: dep, TenantID: DefaultTenantID}, "state", instanceEventStateChanged, map[string]any{"state": "running"})
	// A row written before events carried codes: free text, no params.
	if err := st.DB().Create(&InstanceEvent{InstanceID: 1, DeploymentID: dep, Kind: "state", Message: "historical free text", Data: "legacy-data"}).Error; err != nil {
		t.Fatal(err)
	}
	events, err := st.InstanceEvents(1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 {
		t.Fatalf("events = %+v", events)
	}
	if events[0].Code != instanceEventStateChanged || events[0].Message != "" {
		t.Fatalf("structured event = %+v", events[0])
	}
	var params map[string]any
	if err := json.Unmarshal([]byte(events[0].Data), &params); err != nil || params["state"] != "running" {
		t.Fatalf("structured event params = %+v, err=%v", params, err)
	}
	if events[1].Code != "" || events[1].Message != "historical free text" || events[1].Data != "legacy-data" {
		t.Fatalf("historical event = %+v", events[1])
	}
}
