package store

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/bus"
)

// unchangedReports are the report shapes tried against each row: the
// running result an adopting agent sends with what the row already holds,
// the same report naming the row's own state, phase and sleep level, and
// reports that differ from the row in one written column, in the state, in
// the sleep level, or that carry a sleep target or cards to rebind.
func unchangedReports(row Instance) map[string]proto.InstanceStatus {
	paths := []string{"/v1/models"}
	same := func() proto.InstanceStatus {
		return proto.InstanceStatus{UUID: row.UUID, State: row.State, Phase: row.Phase, SleepLevel: row.SleepLevel,
			ContainerID: "ctr", Ports: []int{8000}, DirectAddr: "127.0.0.1:8000", OpenAPIPaths: &paths}
	}
	adopt := same()
	adopt.State, adopt.Phase, adopt.SleepLevel = proto.InstRunning, "", 0
	ports := adopt
	ports.Ports = []int{8001}
	transcribing := adopt
	transcribing.OpenAPIPaths = &[]string{"/v1/audio/transcriptions"}
	held := adopt
	held.L1HostBufferHeld = true
	measured := adopt
	measured.Measured = json.RawMessage(`{"weights_gib":1}`)
	message := adopt
	message.Message = "slow to answer"
	asleep := adopt
	asleep.SleepLevel = 1
	stopped := same()
	stopped.State = proto.InstStopped
	level := 1
	target := same()
	target.SleepTarget = &level
	rebind := same()
	rebind.GPUIdents = []string{"0000:01:00.0"}
	return map[string]proto.InstanceStatus{
		"same": same(), "adopt": adopt, "ports": ports, "transcribing": transcribing, "held": held, "measured": measured,
		"message": message, "asleep": asleep, "stopped": stopped, "target": target, "rebind": rebind,
	}
}

// unchangedRow is a row as an earlier running report of unchangedReports
// left it, in the given state, phase and sleep level.
func unchangedRow(uuid, state, phase string, sleep int, node uint) Instance {
	served := false
	return Instance{UUID: uuid, NodeID: node, State: state, Phase: phase, SleepLevel: sleep, ContainerID: "ctr",
		Ports: jsonStr([]int{8000}), DirectAddr: "127.0.0.1:8000", TranscriptionServed: &served,
		Measured: `{"weights_gib":1}`}
}

// A report that changes nothing in its row is not written; the row, its
// timeline and the change notifications end exactly as when the full path
// writes it, for every row state, phase and sleep level against every report
// shape (unchangedReports). Rows in a state the full path leaves alone are
// left alone either way. At least some reports are skipped and some written,
// so the matrix exercises both.
func TestAReportThatChangesNothingIsNotWritten(t *testing.T) {
	type combo struct {
		uuid   string
		row    Instance
		report proto.InstanceStatus
	}
	var combos []combo
	for _, state := range proto.InstanceStates() {
		for _, phase := range []string{"", proto.PhaseHealthCheck, proto.PhaseSleep} {
			for _, sleep := range []int{0, 1} {
				shape := unchangedRow("", state, phase, sleep, 0)
				for name, report := range unchangedReports(shape) {
					uuid := fmt.Sprintf("%s.%s.%d.%s", state, phase, sleep, name)
					row := unchangedRow(uuid, state, phase, sleep, 0)
					report.UUID = uuid
					combos = append(combos, combo{uuid: uuid, row: row, report: report})
				}
			}
		}
	}
	open := func(name string) (*Store, uint, *bus.Subscription) {
		s, err := Open(t.TempDir()+"/"+name+".db", bus.New())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		node := Node{UUID: "node", Name: "node"}
		if err := s.DB().Create(&node).Error; err != nil {
			t.Fatal(err)
		}
		for _, c := range combos {
			row := c.row
			row.NodeID = node.ID
			row.DeploymentID = fixtureDeploymentID(t, s)
			if _, err := s.CreateInstance(&row); err != nil {
				t.Fatal(err)
			}
		}
		sub := s.Bus.Subscribe(1<<14, "instance", "deployment")
		t.Cleanup(sub.Close)
		return s, node.ID, sub
	}
	full, fullNode, fullSub := open("full")
	skip, skipNode, skipSub := open("skip")
	before := map[string]Instance{}
	for _, c := range combos {
		before[c.uuid] = progressRow(t, skip, c.uuid)
	}

	// The full store writes every report, as the status path did before it
	// skipped the unchanged ones; it is the same node check
	// UpdateInstanceStatusFromNode makes first.
	for _, c := range combos {
		inst, err := full.InstanceByUUID(c.report.UUID)
		if err != nil {
			t.Fatal(err)
		}
		if inst.NodeID != fullNode {
			t.Fatalf("instance %s is not on the reporting node", c.report.UUID)
		}
		_ = full.applyInstanceStatus(inst, c.report, false)
	}
	var updatedBefore = map[string]string{}
	for _, c := range combos {
		row, err := skip.InstanceByUUID(c.uuid)
		if err != nil {
			t.Fatal(err)
		}
		updatedBefore[c.uuid] = row.UpdatedAt.String()
	}
	for _, c := range combos {
		_ = skip.UpdateInstanceStatusFromNode(skipNode, c.report)
	}

	skipped, written := 0, 0
	for _, c := range combos {
		got, want := progressRow(t, skip, c.uuid), progressRow(t, full, c.uuid)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: skipping disagrees with the full path:\nskip %+v\nfull %+v", c.uuid, got, want)
		}
		row, err := skip.InstanceByUUID(c.uuid)
		if err != nil {
			t.Fatal(err)
		}
		if row.UpdatedAt.String() == updatedBefore[c.uuid] && reflect.DeepEqual(got, before[c.uuid]) {
			skipped++
		} else {
			written++
		}
	}
	if skipped == 0 || written == 0 {
		t.Fatalf("skipped %d, written %d of %d: the matrix must exercise both", skipped, written, len(combos))
	}
	if got, want := drainEvents(skipSub), drainEvents(fullSub); !reflect.DeepEqual(got, want) {
		t.Errorf("notifications differ: skip %d, full path %d", len(got), len(want))
	}
	var gotEvents, wantEvents []InstanceEvent
	skip.DB().Order("instance_uuid, id").Find(&gotEvents)
	full.DB().Order("instance_uuid, id").Find(&wantEvents)
	if len(gotEvents) != len(wantEvents) {
		t.Fatalf("timeline rows: skip %d, full path %d", len(gotEvents), len(wantEvents))
	}
	// prev_duration_ms is how long each store took since the row's previous
	// event, its own clock.
	data := func(raw string) string {
		var params map[string]any
		if json.Unmarshal([]byte(raw), &params) != nil {
			return raw
		}
		delete(params, "prev_duration_ms")
		out, _ := json.Marshal(params)
		return string(out)
	}
	for i := range gotEvents {
		if gotEvents[i].InstanceUUID != wantEvents[i].InstanceUUID || gotEvents[i].Kind != wantEvents[i].Kind ||
			gotEvents[i].Code != wantEvents[i].Code || data(gotEvents[i].Data) != data(wantEvents[i].Data) {
			t.Fatalf("timeline row %d: skip %s/%s/%s, full path %s/%s/%s", i,
				gotEvents[i].InstanceUUID, gotEvents[i].Kind, gotEvents[i].Data, wantEvents[i].InstanceUUID, wantEvents[i].Kind, wantEvents[i].Data)
		}
	}
	t.Logf("%d combinations: %d skipped, %d written", len(combos), skipped, written)
}

// The fleet's recoverable-work count versions a deployment by the latest
// write to its instances (RecoveryCounts, MAX(updated_at)). A running result
// that changes nothing is not a write, so the version stays and the
// deployment is not counted again; a report that changes the row still moves
// it.
func TestAReportThatChangesNothingLeavesTheRecoveryVersion(t *testing.T) {
	s := newTestStore(t)
	node := Node{UUID: "version-node", Name: "version-node"}
	if err := s.DB().Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	dep := Deployment{Name: "version-dep", State: DeployActive}
	if _, err := s.CreateDeployment(&dep); err != nil {
		t.Fatal(err)
	}
	failed := Instance{UUID: "version-failed", DeploymentID: dep.ID, NodeID: node.ID, State: proto.InstFailed}
	if _, err := s.CreateInstance(&failed); err != nil {
		t.Fatal(err)
	}
	running := unchangedRow("version-running", proto.InstRunning, "", 0, node.ID)
	running.DeploymentID = dep.ID
	if _, err := s.CreateInstance(&running); err != nil {
		t.Fatal(err)
	}
	version := func() recoveryVersionRow {
		t.Helper()
		var rows []recoveryVersionRow
		query, args := recoveryVersionsQuery()
		if err := s.DB().Raw(query, args...).Scan(&rows).Error; err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			if r.ID == dep.ID {
				return r
			}
		}
		t.Fatalf("deployment %d has no recovery version: %+v", dep.ID, rows)
		return recoveryVersionRow{}
	}
	start := version()
	if start.LastUpdate == "" {
		t.Fatalf("version %+v has no last update", start)
	}
	adopt := unchangedReports(running)["adopt"]
	adopt.UUID = running.UUID
	for range 3 {
		if err := s.UpdateInstanceStatusFromNode(node.ID, adopt); err != nil {
			t.Fatal(err)
		}
	}
	if got := version(); got != start {
		t.Fatalf("a report that changes nothing moved the version: %+v, was %+v", got, start)
	}
	moved := unchangedReports(running)["ports"]
	moved.UUID = running.UUID
	if err := s.UpdateInstanceStatusFromNode(node.ID, moved); err != nil {
		t.Fatal(err)
	}
	if got := version(); got.LastUpdate == start.LastUpdate {
		t.Fatalf("a report that changes the row left the version: %+v", got)
	}
}
