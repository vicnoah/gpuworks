package store

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
)

// A wake order and the entry saying when it was given are written together:
// the named instances' wake with WAKE_ORDERED (or the deployment-wide wake
// with AUTO_WAKE), the entry naming the instances woken, in its catalogue
// kind, read back as the wake's time. When the entry cannot be written the
// order is not either: the error comes back and every intent stays as it
// was, so no wake is ever in flight without the time a sleep's guard counts
// from.
func TestOrderWakeWritesTheOrderAndItsEntryTogether(t *testing.T) {
	st := newTestStore(t)
	defer st.Close()
	node, err := st.RegisterNode("wake-order-node", HashToken("token"), "wake-order-node")
	if err != nil {
		t.Fatal(err)
	}
	dep, err := st.CreateDeployment(&Deployment{ModelID: 1, NodeID: node.ID, Name: "wake-order", ServedName: "wake-order", Engine: "vllm", Sleepable: true, Replicas: 2, State: DeployActive})
	if err != nil {
		t.Fatal(err)
	}
	for _, uuid := range []string{"replica-a", "replica-b"} {
		raw, _ := json.Marshal(proto.InstanceDesiredState{UUID: uuid, DesiredState: "running", Sleepable: true})
		if _, err := st.CreateInstance(&Instance{UUID: uuid, DeploymentID: dep.ID, NodeID: node.ID, State: proto.InstRunning, DesiredStateJSON: string(raw)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.OrderDeploymentSleep(dep.ID, 1, proto.SleepModeWait); err != nil {
		t.Fatal(err)
	}
	entry := func(code string) (InstanceEvent, map[string]any) {
		t.Helper()
		rows, err := st.DeploymentEventsByCode(dep.ID, []string{code}, 10)
		if err != nil || len(rows) != 1 {
			t.Fatalf("%s rows %v err %v, want one", code, rows, err)
		}
		var params map[string]any
		if err := json.Unmarshal([]byte(rows[0].Data), &params); err != nil {
			t.Fatal(err)
		}
		return rows[0], params
	}

	if err := st.OrderWake(dep, []string{"replica-a"}, false, WakeRecord{Code: EventWakeOrdered, Params: map[string]any{"actor": "ops"}}); err != nil {
		t.Fatal(err)
	}
	if a, _ := sleepIntentOf(t, st, "replica-a"); a != 0 {
		t.Fatalf("replica-a intent %d, want woken", a)
	}
	if b, _ := sleepIntentOf(t, st, "replica-b"); b != 1 {
		t.Fatalf("replica-b intent %d, want still asleep", b)
	}
	row, params := entry(EventWakeOrdered)
	if row.Kind != EventKindLifecycle || params["actor"] != "ops" || !slices.Equal(jsonStrings(params["instances"]), []string{"replica-a"}) {
		t.Fatalf("WAKE_ORDERED %+v params %v", row, params)
	}
	if at, ok, err := st.LatestWakeOrderAt(dep.ID, []string{"replica-a"}, time.Now().Add(-time.Minute)); err != nil || !ok || !at.Equal(row.CreatedAt.UTC()) {
		t.Fatalf("wake order of replica-a at %v %v err %v, want the entry's %v", at, ok, err, row.CreatedAt)
	}

	if err := st.OrderDeploymentSleep(dep.ID, 2, proto.SleepModeWait); err != nil {
		t.Fatal(err)
	}
	if err := st.OrderWake(dep, []string{"replica-a", "replica-b"}, true, WakeRecord{Code: "AUTO_WAKE", Params: map[string]any{"trigger": "schedule"}}); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.GetDeployment(dep.ID); got.DesiredSleep != 0 {
		t.Fatalf("a deployment-wide wake left the level at %d", got.DesiredSleep)
	}
	row, params = entry("AUTO_WAKE")
	if row.Kind != EventKindAutomation || params["trigger"] != "schedule" || !slices.Equal(jsonStrings(params["instances"]), []string{"replica-a", "replica-b"}) {
		t.Fatalf("AUTO_WAKE %+v params %v", row, params)
	}

	// The entry cannot be written: nothing is.
	if err := st.OrderDeploymentSleep(dep.ID, 2, proto.SleepModeWait); err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Migrator().DropTable(&InstanceEvent{}); err != nil {
		t.Fatal(err)
	}
	if err := st.OrderWake(dep, []string{"replica-a"}, false, WakeRecord{Code: EventWakeOrdered}); err == nil {
		t.Fatal("a wake whose entry could not be written succeeded")
	}
	if err := st.OrderWake(dep, []string{"replica-a", "replica-b"}, true, WakeRecord{Code: "AUTO_WAKE"}); err == nil {
		t.Fatal("a deployment-wide wake whose entry could not be written succeeded")
	}
	for _, uuid := range []string{"replica-a", "replica-b"} {
		if level, _ := sleepIntentOf(t, st, uuid); level != 2 {
			t.Fatalf("%s intent %d after a failed wake, want still asleep at 2", uuid, level)
		}
	}
	if got, _ := st.GetDeployment(dep.ID); got.DesiredSleep != 2 {
		t.Fatalf("a failed wake changed the deployment level to %d", got.DesiredSleep)
	}
}

func jsonStrings(v any) []string {
	raw, _ := v.([]any)
	out := make([]string, 0, len(raw))
	for _, s := range raw {
		str, _ := s.(string)
		out = append(out, str)
	}
	return out
}
