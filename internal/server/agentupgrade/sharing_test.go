package agentupgrade

import (
	"bytes"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// countSharingReads counts the store's reads of where deployments sit.
func (f *fixture) countSharingReads(t *testing.T) *atomic.Int32 {
	t.Helper()
	var reads atomic.Int32
	count := func(tx *gorm.DB) {
		if strings.Contains(tx.Statement.SQL.String(), "UNION SELECT id, node_id FROM deployments") {
			reads.Add(1)
		}
	}
	name := fmt.Sprintf("test:count-sharing-%p", &reads)
	if err := f.st.DB().Callback().Query().After("gorm:query").Register(name, count); err != nil {
		t.Fatal(err)
	}
	if err := f.st.DB().Callback().Row().After("gorm:row").Register(name+"-rows", count); err != nil {
		t.Fatal(err)
	}
	return &reads
}

// Where deployments sit is read once for the queued and holding nodes, not
// at all while every slot is held, reused for less than sharingMaxAge and
// read again at that age (ADR 0090 decision 5). The views never read it.
func TestWhereDeploymentsSitIsReadOnlyWhenItCanChangeTheChoice(t *testing.T) {
	f := newSlotsFixture(t, 5, true, 2)
	reads := f.countSharingReads(t)
	r := f.create(t, "five", nil, 0)
	f.tick(t)
	if got := reads.Load(); got != 1 {
		t.Fatalf("first pass read where deployments sit %d time(s); want once", got)
	}
	f.confirm("n1")
	f.tick(t)
	f.tick(t)
	if got := reads.Load(); got != 1 || f.inFlight(t, r.Record.ID) != "n2,n3" {
		t.Fatalf("reads = %d in flight = %q; want the batch opened from the last read, and full slots read nothing", got, f.inFlight(t, r.Record.ID))
	}
	if _, err := f.s.Items(t.Context(), r.Record.ID, 1, 20, ""); err != nil {
		t.Fatal(err)
	}
	if got := reads.Load(); got != 1 {
		t.Fatalf("reads = %d after a view; a view never reads where deployments sit", got)
	}
	f.confirm("n2")
	f.tick(t)
	if got := reads.Load(); got != 1 {
		t.Fatalf("reads = %d; want n4 scheduled from the last read while it is young", got)
	}
	f.now = f.now.Add(sharingMaxAge)
	f.confirm("n3")
	f.tick(t)
	if got := reads.Load(); got != 2 {
		t.Fatalf("reads = %d; want one more once the read is %v old", got, sharingMaxAge)
	}
}

// A deployment written straight to the tables — no bus event, as a node
// deletion's cleanup or an external connection writes — is seen by the next
// read once the last is sharingMaxAge old: nothing trusts a quiet bus.
func TestAConflictWrittenWithoutABusEventIsSeenAtTheReadAge(t *testing.T) {
	f := newSlotsFixture(t, 4, true, 3)
	r := f.create(t, "four", []string{"n1", "n2", "n3"}, 0)
	f.tick(t)
	instanceGen, deploymentGen := f.st.Bus.Generation("instance"), f.st.Bus.Generation("deployment")
	n2, _ := f.st.NodeByUUID("n2")
	n3, _ := f.st.NodeByUUID("n3")
	model := store.Model{Source: "huggingface", SourceID: "org/quiet", Revision: "main", Name: "quiet"}
	if err := f.st.DB().Create(&model).Error; err != nil {
		t.Fatal(err)
	}
	dep := store.Deployment{TenantID: store.DefaultTenantID, OwnerAccountID: 1, ModelID: model.ID, NodeID: n2.ID, ServedName: "quiet", Engine: "vllm", State: "active"}
	if err := f.st.DB().Create(&dep).Error; err != nil {
		t.Fatal(err)
	}
	if err := f.st.DB().Create(&store.Instance{TenantID: store.DefaultTenantID, UUID: "quiet-3", DeploymentID: dep.ID, NodeID: n3.ID, State: proto.InstRunning}).Error; err != nil {
		t.Fatal(err)
	}
	if f.st.Bus.Generation("instance") != instanceGen || f.st.Bus.Generation("deployment") != deploymentGen {
		t.Fatal("the fixture's write moved a bus generation; it must reach the tables only")
	}
	f.now = f.now.Add(sharingMaxAge)
	f.confirm("n1")
	f.tick(t)
	if got := f.inFlight(t, r.Record.ID); got != "n2" {
		t.Fatalf("in flight = %q; want n3 held back by n2, which it now serves a deployment with", got)
	}
	if w := f.waitOf(t, r.Record.ID, "n3"); w == nil || w.Code != WaitConflictsWith || w.NodeUUID != "n2" {
		t.Fatalf("n3 waits for %+v; want n2", w)
	}
}

// A stored list of several nodes that does not decode keeps no node apart;
// the server says so once per deployment, not on every read.
func TestAnUnreadableNodeListIsLoggedOncePerDeployment(t *testing.T) {
	f := newSlotsFixture(t, 3, true, 2)
	var logged bytes.Buffer
	f.s.cfg.Logger = slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelWarn}))
	n2, _ := f.st.NodeByUUID("n2")
	model, err := f.st.UpsertModel(&store.Model{Source: "huggingface", SourceID: "org/torn", Revision: "main", Name: "torn"})
	if err != nil {
		t.Fatal(err)
	}
	dep, err := createDeployment(f.st, &store.Deployment{ModelID: model.ID, NodeID: n2.ID, NodeIDs: "[1,2", NNodes: 2, ServedName: "torn", Engine: "vllm", State: "stopped"})
	if err != nil {
		t.Fatal(err)
	}
	f.create(t, "three", nil, 0)
	for range 3 {
		f.tick(t)
		f.now = f.now.Add(sharingMaxAge)
	}
	if got := strings.Count(logged.String(), "stored node list does not decode"); got != 1 {
		t.Fatalf("logged %d time(s); want once:\n%s", got, logged.String())
	}
	if !strings.Contains(logged.String(), fmt.Sprintf("deployment=%d", dep.ID)) {
		t.Fatalf("the warning does not name the deployment:\n%s", logged.String())
	}
}

// A queued node carries one reason, by precedence (ADR 0090 decision 8):
// with no first node in flight — the batch's candidate held back by a
// conflict — the candidate shows its own reason and the batch's other
// queued nodes wait for a first node, naming none; of several conflicting
// holders, the one that started earliest is named; a first node the pass
// would start comes before a conflict.
func TestWaitsGiveOneReasonByPrecedence(t *testing.T) {
	f := newSlotsFixture(t, 5, true, 3)
	other := f.create(t, "other", []string{"n1", "n2"}, 0)
	f.servesOn(t, "n1", "a1", 1)
	f.servesOn(t, "n2", "a2", 2)
	f.servesOn(t, "n3", "a3", 1)
	f.servesOn(t, "n3", "b3", 2)
	f.pastFirstNode(t, other.Record.ID, "n1")
	f.confirm("n1")
	// n1 succeeded; n2 is in flight for the other batch. Hold n1 in flight
	// again, earlier than n2, as a second holder that conflicts with n3.
	if _, err := f.st.UpdateAgentUpgradeItem(f.item(t, other.Record.ID, "n2").ID, []string{"waiting_registration"}, map[string]any{"started_at": f.now.Add(1)}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.UpdateAgentUpgradeItem(f.item(t, other.Record.ID, "n1").ID, []string{"succeeded"}, map[string]any{"phase": "waiting_registration", "started_at": f.now}); err != nil {
		t.Fatal(err)
	}
	if err := f.st.StopAgentUpgrade(other.Record.ID, f.now, "admin"); err != nil {
		t.Fatal(err)
	}
	r := f.create(t, "mine", []string{"n3", "n4", "n5"}, 0)
	f.tr.set("n3", Connection{SessionID: "old-n3", Version: "old", Ready: true, Caps: []string{proto.CapUpgradePush}})
	if _, err := f.s.sharingOf([]string{"n1", "n2", "n3", "n4", "n5"}); err != nil {
		t.Fatal(err)
	}
	// The pass would start n4 as the first node: n3, held back by its
	// conflicts, waits for the first node, which comes before a conflict.
	if w := f.waitOf(t, r.Record.ID, "n3"); w == nil || *w != (Wait{Code: WaitFirstNode, RunID: r.Record.ID, NodeUUID: "n4", Name: "n4"}) {
		t.Fatalf("n3 waits for %+v; want the first node the pass would start", w)
	}
	if w := f.waitOf(t, r.Record.ID, "n4"); w != nil {
		t.Fatalf("n4 waits for %+v; want none: the next pass starts it as the batch's first node", w)
	}
	if w := f.waitOf(t, r.Record.ID, "n5"); w == nil || *w != (Wait{Code: WaitFirstNode, RunID: r.Record.ID, NodeUUID: "n4", Name: "n4"}) {
		t.Fatalf("n5 waits for %+v; want the first node the pass would start", w)
	}
	// With every slot taken no first node is in flight: the candidate, the
	// batch's first queued node, shows its own reason, and the other queued
	// nodes wait for a first node, naming none.
	if _, err := f.st.UpdateAgentUpgradeItem(f.item(t, other.Record.ID, "n1").ID, []string{"waiting_registration"}, map[string]any{"phase": "waiting_registration"}); err != nil {
		t.Fatal(err)
	}
	f.s.cfg.Slots = 2
	if w := f.waitOf(t, r.Record.ID, "n3"); w == nil || *w != (Wait{Code: WaitConflictsWith, RunID: other.Record.ID, NodeUUID: "n1", Name: "n1"}) {
		t.Fatalf("n3 waits for %+v; want n1, the earliest of its two conflicting holders", w)
	}
	for _, n := range []string{"n4", "n5"} {
		if w := f.waitOf(t, r.Record.ID, n); w == nil || *w != (Wait{Code: WaitFirstNode}) {
			t.Fatalf("%s waits for %+v; want a first node, naming none, behind the candidate n3", n, w)
		}
	}
}

// A view asking for the last read is not held up by a read in progress: the
// dispatch reads where deployments sit without the cache's lock.
func TestAViewIsNotHeldUpByARead(t *testing.T) {
	f := newSlotsFixture(t, 2, true, 2)
	f.create(t, "two", nil, 0)
	if _, err := f.s.sharingOf([]string{"n1", "n2"}); err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	name := "test:hold-sharing-read"
	var once sync.Once
	if err := f.st.DB().Callback().Row().Before("gorm:row").Register(name, func(tx *gorm.DB) {
		if strings.Contains(tx.Statement.SQL.String(), "UNION SELECT id, node_id FROM deployments") {
			once.Do(func() { close(entered); <-release })
		}
	}); err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(sharingMaxAge)
	done := make(chan error, 1)
	go func() {
		_, err := f.s.sharingOf([]string{"n1", "n2"})
		done <- err
	}()
	<-entered
	viewed := make(chan struct{})
	go func() { f.s.recentSharing(); close(viewed) }()
	select {
	case <-viewed:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("a view waited for the read in progress")
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
