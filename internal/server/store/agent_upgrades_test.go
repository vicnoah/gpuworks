package store

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

func TestAgentUpgradeMigrationRollsBackSchemaAndMarker(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(memdb.DSN(t, "")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&SchemaMigration{}); err != nil {
		t.Fatal(err)
	}
	failure := errors.New("injected after tables")
	m := migration{Version: 181, Name: "agent_upgrade_runs", Apply: func(tx *gorm.DB) error {
		if err := createAgentUpgradeTables(tx); err != nil {
			return err
		}
		return failure
	}}
	if err := applyMigration(db, m); !errors.Is(err, failure) {
		t.Fatalf("err=%v", err)
	}
	if db.Migrator().HasTable(&AgentUpgradeRun{}) || db.Migrator().HasTable(&AgentUpgradeItem{}) {
		t.Fatal("schema escaped failed transaction")
	}
	var count int64
	db.Model(&SchemaMigration{}).Where("version = ?", 181).Count(&count)
	if count != 0 {
		t.Fatal("marker escaped failed transaction")
	}
	m.Apply = createAgentUpgradeTables
	for i := 0; i < 2; i++ {
		if err := migrateDB(db, []migration{m}); err != nil {
			t.Fatal(err)
		}
	}
	if !db.Migrator().HasColumn(&AgentUpgradeItem{}, "verified_at") || !db.Migrator().HasIndex(&AgentUpgradeItem{}, "idx_agent_upgrade_member") {
		t.Fatal("upgrade schema/index missing")
	}
	db.Model(&SchemaMigration{}).Where("version = ?", 181).Count(&count)
	if count != 1 {
		t.Fatalf("markers=%d", count)
	}
}

// One queue at a time, idempotent creation, and a claim that is a
// compare-and-set: an unconfirmed attempt within its hold keeps its slot, so
// the next batch's node waits for it until the outcome is verified.
func TestAgentUpgradeQueueIdempotencyAndCAS(t *testing.T) {
	st := newTestStore(t)
	now := time.Now().UTC()
	create := func(key string) (*AgentUpgradeRun, error) {
		return st.CreateAgentUpgrade(&AgentUpgradeRun{IdempotencyKey: key, RequestFingerprint: key, TargetVersion: "target"}, []AgentUpgradeItem{{NodeUUID: "n1", Phase: "queued"}}, now)
	}
	r, err := create("first")
	if err != nil {
		t.Fatal(err)
	}
	again, err := create("first")
	if err != nil || again.ID != r.ID {
		t.Fatalf("idempotency=%+v %v", again, err)
	}
	if _, err := create("second"); !errors.Is(err, ErrAgentUpgradeConflict) {
		t.Fatalf("a second queue beside the first=%v", err)
	}
	items, _ := st.AgentUpgradeItems(r.ID)
	ok, err := st.ClaimAgentUpgrade(items[0].ID, "session", now, now.Add(time.Minute), AgentUpgradeSlots{Limit: 1, RunLimit: 1})
	if err != nil || !ok {
		t.Fatalf("claim=%v %v", ok, err)
	}
	ok, err = st.ClaimAgentUpgrade(items[0].ID, "another", now, now.Add(time.Minute), AgentUpgradeSlots{Limit: 1, RunLimit: 1})
	if err != nil || ok {
		t.Fatalf("double claim=%v %v", ok, err)
	}
	if _, err := st.UpdateAgentUpgradeItem(items[0].ID, []string{"transferring"}, map[string]any{"phase": "unconfirmed", "finished_at": now}); err != nil {
		t.Fatal(err)
	}
	// The first batch has no queue left: the second is created, and its
	// node waits for the slot the unconfirmed attempt still holds.
	second, err := create("second")
	if err != nil {
		t.Fatal(err)
	}
	next, _ := st.AgentUpgradeItems(second.ID)
	if ok, err := st.ClaimAgentUpgrade(next[0].ID, "s", now, now.Add(time.Minute), AgentUpgradeSlots{Limit: 1, RunLimit: 1}); err != nil || ok {
		t.Fatalf("terminal unconfirmed released its slot: %v %v", ok, err)
	}
	ok, err = st.VerifyAgentUpgrade(items[0].ID, now, "admin", "operator_verified", "checked old process ended")
	if err != nil || !ok {
		t.Fatalf("verify=%v %v", ok, err)
	}
	if ok, err := st.ClaimAgentUpgrade(next[0].ID, "s", now, now.Add(time.Minute), AgentUpgradeSlots{Limit: 1, RunLimit: 1}); err != nil || !ok {
		t.Fatalf("claim after the audit=%v %v", ok, err)
	}
	old, _ := st.AgentUpgradeItem(r.ID, "n1")
	if old.Phase != "unconfirmed" || old.VerifiedBy != "admin" {
		t.Fatalf("history rewritten=%+v", old)
	}
}

// drainingAttempt leaves an attempt in the stage between claiming a node and
// dispatching its upgrade: the gateway prefers the node's siblings while its
// requests finish.
func drainingAttempt(t *testing.T) (*Store, uint) {
	t.Helper()
	st := newTestStore(t)
	now := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	run, err := st.CreateAgentUpgrade(&AgentUpgradeRun{IdempotencyKey: "drain", RequestFingerprint: "drain", TargetVersion: "target"}, []AgentUpgradeItem{{NodeUUID: "n1", Phase: "queued"}}, now)
	if err != nil {
		t.Fatal(err)
	}
	items, err := st.AgentUpgradeItems(run.ID)
	if err != nil || len(items) != 1 {
		t.Fatalf("items=%+v err=%v", items, err)
	}
	if ok, err := st.ClaimAgentUpgradeDrain(items[0].ID, now, AgentUpgradeSlots{Limit: 1, RunLimit: 1}); err != nil || !ok {
		t.Fatalf("claim the drain=%v %v", ok, err)
	}
	if ok, err := st.ClaimAgentUpgradeDrain(items[0].ID, now, AgentUpgradeSlots{Limit: 1, RunLimit: 1}); err != nil || ok {
		t.Fatalf("second drain claim=%v %v; want refused", ok, err)
	}
	return st, run.ID
}

// An attempt draining its node holds the platform's slot like one in flight:
// another batch cannot claim the platform meanwhile, the runner still sees the
// attempt as pending, and retention never removes it. The stage lives only in
// memory at the gateway, so nothing was dispatched: a restarted server returns
// the attempt to the queue and dispatches it again, interrupting the batch
// only when the target changed under it.
func TestDrainingAttemptHoldsTheSlotAndReturnsToTheQueueOnRestart(t *testing.T) {
	st, runID := drainingAttempt(t)
	now := time.Date(2026, 11, 27, 9, 5, 0, 0, time.UTC)
	if holders, err := st.AgentUpgradeSlotHolders(time.Time{}); err != nil || len(holders) != 1 || holders[0].NodeUUID != "n1" || holders[0].Phase != "draining" {
		t.Fatalf("draining attempt = %+v, %v; want it holding a slot", holders, err)
	}
	pending, err := st.AgentUpgradePendingItems()
	if err != nil || len(pending) != 1 || pending[0].Phase != "draining" {
		t.Fatalf("pending=%+v err=%v; want the draining attempt", pending, err)
	}
	meanwhile, err := st.CreateAgentUpgrade(&AgentUpgradeRun{IdempotencyKey: "meanwhile", RequestFingerprint: "meanwhile", TargetVersion: "target"}, []AgentUpgradeItem{{NodeUUID: "n2", Phase: "queued"}}, now)
	if err != nil {
		t.Fatal(err)
	}
	other, _ := st.AgentUpgradeItems(meanwhile.ID)
	if ok, err := st.ClaimAgentUpgrade(other[0].ID, "s", now, now.Add(time.Minute), AgentUpgradeSlots{Limit: 1, RunLimit: 1}); err != nil || ok {
		t.Fatalf("a second node took the only slot while a node drained: %v %v", ok, err)
	}
	if err := st.StopAgentUpgrade(meanwhile.ID, now, "admin"); err != nil {
		t.Fatal(err)
	}
	// A finished batch newer than the draining one does not let retention
	// remove the attempt still going on.
	newer := &AgentUpgradeRun{IdempotencyKey: "later", RequestFingerprint: "later"}
	if err := st.DB().Create(newer).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Create(&AgentUpgradeItem{RunID: newer.ID, NodeUUID: "n9", Phase: "succeeded", FinishedAt: &now}).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.PruneAgentUpgrades(1); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AgentUpgradeRun(runID); err != nil {
		t.Fatalf("retention removed the draining attempt: %v", err)
	}
	if err := st.RecoverAgentUpgrades("target"); err != nil {
		t.Fatal(err)
	}
	item, err := st.AgentUpgradeItem(runID, "n1")
	if err != nil || item.Phase != "queued" || item.StartedAt != nil || item.DeadlineAt != nil || item.BaselineSessionID != "" {
		t.Fatalf("after a restart = %+v, %v; want it queued again, unclaimed", item, err)
	}
	if run, err := st.AgentUpgradeRun(runID); err != nil || run.InterruptedReason != "" {
		t.Fatalf("run = %+v, %v; the same target must go on", run, err)
	}
}

// A target that changed while the node drained interrupts the batch, as it
// does for any attempt the restart finds unfinished: the queue returns, but
// nothing is dispatched for the old target.
func TestRestartMidDrainInterruptsABatchWhoseTargetChanged(t *testing.T) {
	st, runID := drainingAttempt(t)
	if err := st.RecoverAgentUpgrades("another"); err != nil {
		t.Fatal(err)
	}
	if item, err := st.AgentUpgradeItem(runID, "n1"); err != nil || item.Phase != "queued" {
		t.Fatalf("item = %+v, %v; want it queued again", item, err)
	}
	if run, err := st.AgentUpgradeRun(runID); err != nil || run.InterruptedReason != "target_changed" {
		t.Fatalf("run = %+v, %v; want the batch interrupted", run, err)
	}
}

// A drained attempt that cannot be dispatched goes back to the queue as it
// was before its claim; one that already left the stage is not touched.
func TestRequeueAgentUpgradeDrainClearsTheClaim(t *testing.T) {
	st, runID := drainingAttempt(t)
	item, err := st.AgentUpgradeItem(runID, "n1")
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := st.RequeueAgentUpgradeDrain(item.ID); err != nil || !ok {
		t.Fatalf("requeue=%v %v", ok, err)
	}
	if item, err = st.AgentUpgradeItem(runID, "n1"); err != nil || item.Phase != "queued" || item.StartedAt != nil {
		t.Fatalf("item = %+v, %v; want it queued, unclaimed", item, err)
	}
	if ok, err := st.RequeueAgentUpgradeDrain(item.ID); err != nil || ok {
		t.Fatalf("requeue of a queued attempt = %v %v; want nothing changed", ok, err)
	}
}

// Stopping a batch cancels its draining attempt with its queue: it dispatched
// nothing, and nothing may return it to the queue of a stopped batch.
func TestStopAgentUpgradeCancelsADrainingAttempt(t *testing.T) {
	st, runID := drainingAttempt(t)
	if err := st.StopAgentUpgrade(runID, time.Now().UTC(), "admin"); err != nil {
		t.Fatal(err)
	}
	item, err := st.AgentUpgradeItem(runID, "n1")
	if err != nil || item.Phase != "cancelled" || item.Reason != "stopped" || item.StartedAt != nil {
		t.Fatalf("item = %+v, %v; want it cancelled, unstarted", item, err)
	}
	if ok, err := st.RequeueAgentUpgradeDrain(item.ID); err != nil || ok {
		t.Fatalf("requeue after the stop = %v %v; want nothing changed", ok, err)
	}
	if err := st.RecoverAgentUpgrades("target"); err != nil {
		t.Fatal(err)
	}
	if item, err = st.AgentUpgradeItem(runID, "n1"); err != nil || item.Phase != "cancelled" {
		t.Fatalf("item after recovery = %+v, %v; want it still cancelled", item, err)
	}
}

func TestAgentUpgradeContinueHandoffIsAtomic(t *testing.T) {
	st := newTestStore(t)
	now := time.Now().UTC()
	old, err := st.CreateAgentUpgrade(&AgentUpgradeRun{IdempotencyKey: "old", RequestFingerprint: "old", TargetVersion: "target"}, []AgentUpgradeItem{{NodeUUID: "n1", Phase: "queued"}}, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PauseAgentUpgrade(old.ID, "confirmation_required"); err != nil {
		t.Fatal(err)
	}
	failure := errors.New("item insertion failed")
	callback := "test:agent-upgrade-handoff"
	if err := st.DB().Callback().Create().Before("gorm:create").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == "agent_upgrade_items" {
			tx.AddError(failure)
		}
	}); err != nil {
		t.Fatal(err)
	}
	req := func(key string) (*AgentUpgradeRun, error) {
		return st.CreateAgentUpgrade(&AgentUpgradeRun{IdempotencyKey: key, RequestFingerprint: key, TargetVersion: "target", SourceRunID: old.ID}, []AgentUpgradeItem{{NodeUUID: "n1", Phase: "queued"}}, now)
	}
	if _, err := req("new"); !errors.Is(err, failure) {
		t.Fatalf("injection=%v", err)
	}
	st.DB().Callback().Create().Remove(callback)
	items, _ := st.AgentUpgradeItems(old.ID)
	if items[0].Phase != "queued" {
		t.Fatal("failed handoff cancelled old queue")
	}
	next, err := req("new")
	if err != nil {
		t.Fatal(err)
	}
	items, _ = st.AgentUpgradeItems(old.ID)
	if items[0].Phase != "cancelled" || items[0].Reason != "superseded" {
		t.Fatalf("old=%+v", items)
	}
	if ok, err := st.ClaimAgentUpgrade(items[0].ID, "late", now, now.Add(time.Minute), AgentUpgradeSlots{Limit: 1, RunLimit: 1}); err != nil || ok {
		t.Fatalf("old runner claimed after handoff: %v %v", ok, err)
	}
	nextItems, _ := st.AgentUpgradeItems(next.ID)
	if len(nextItems) != 1 || nextItems[0].Phase != "queued" {
		t.Fatalf("new=%+v", nextItems)
	}
}

func TestAgentUpgradeCreationConcurrencyReservesOnlyOneRun(t *testing.T) {
	st := newTestStore(t)
	now := time.Now().UTC()
	results := make(chan error, 8)
	for i := 0; i < 8; i++ {
		go func(i int) {
			_, err := st.CreateAgentUpgrade(&AgentUpgradeRun{IdempotencyKey: fmt.Sprint(i), RequestFingerprint: fmt.Sprint(i)}, []AgentUpgradeItem{{NodeUUID: fmt.Sprint(i), Phase: "queued"}}, now)
			results <- err
		}(i)
	}
	successes := 0
	for i := 0; i < 8; i++ {
		err := <-results
		if err == nil {
			successes++
		} else if !errors.Is(err, ErrAgentUpgradeConflict) {
			t.Fatal(err)
		}
	}
	if successes != 1 {
		t.Fatalf("successful global reservations=%d", successes)
	}
}

func TestAgentUpgradeRetentionPreservesUnresolvedReservations(t *testing.T) {
	st := newTestStore(t)
	now := time.Now().UTC()
	for i := 0; i < 25; i++ {
		phase := "succeeded"
		if i == 0 {
			phase = "unconfirmed"
		}
		_, err := st.CreateAgentUpgrade(&AgentUpgradeRun{IdempotencyKey: fmt.Sprint(i), RequestFingerprint: fmt.Sprint(i)}, []AgentUpgradeItem{{NodeUUID: fmt.Sprint(i), Phase: phase, FinishedAt: &now}}, now)
		if err != nil {
			if i > 0 && errors.Is(err, ErrAgentUpgradeConflict) { // insert completed historical fixtures without bypassing a live operation
				r := &AgentUpgradeRun{IdempotencyKey: fmt.Sprint(i), RequestFingerprint: fmt.Sprint(i)}
				if err := st.DB().Create(r).Error; err != nil {
					t.Fatal(err)
				}
				if err := st.DB().Create(&AgentUpgradeItem{RunID: r.ID, NodeUUID: fmt.Sprint(i), Phase: phase, FinishedAt: &now}).Error; err != nil {
					t.Fatal(err)
				}
			} else {
				t.Fatal(err)
			}
		}
	}
	if err := st.PruneAgentUpgrades(20); err != nil {
		t.Fatal(err)
	}
	runs, err := st.AgentUpgradeRuns()
	if err != nil || len(runs) != 21 {
		t.Fatalf("runs=%d err=%v", len(runs), err)
	}
	holders, err := st.AgentUpgradeSlotHolders(time.Time{})
	if err != nil || len(holders) != 1 || holders[0].NodeUUID != "0" {
		t.Fatalf("unresolved history removed=%+v %v", holders, err)
	}
}

// An unconfirmed attempt holds the slot from the time it became unconfirmed
// to heldSince, and not after; a verified one never does.
func TestUnconfirmedAttemptHoldsTheSlotFromHeldSince(t *testing.T) {
	st := newTestStore(t)
	now := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	if _, err := st.CreateAgentUpgrade(&AgentUpgradeRun{IdempotencyKey: "u", RequestFingerprint: "u", TargetVersion: "t"}, []AgentUpgradeItem{{NodeUUID: "n1", Phase: "unconfirmed", FinishedAt: &now}}, now); err != nil {
		t.Fatal(err)
	}
	if h, err := st.AgentUpgradeSlotHolders(now); err != nil || len(h) != 1 || !h[0].HoldsSlot(now) {
		t.Fatalf("at the moment it became unconfirmed: %v, %v; want held", h, err)
	}
	if h, err := st.AgentUpgradeSlotHolders(now.Add(time.Second)); err != nil || len(h) != 0 {
		t.Fatalf("after its hold: %+v, %v; want free", h, err)
	}
	run, err := st.CreateAgentUpgrade(&AgentUpgradeRun{IdempotencyKey: "v", RequestFingerprint: "v", TargetVersion: "t"}, []AgentUpgradeItem{{NodeUUID: "n2", Phase: "queued"}}, now)
	if err != nil {
		t.Fatalf("create within the hold = %v; want it queued", err)
	}
	items, _ := st.AgentUpgradeItems(run.ID)
	if ok, err := st.ClaimAgentUpgrade(items[0].ID, "s", now, now, AgentUpgradeSlots{Limit: 1, RunLimit: 1, HeldSince: now}); err != nil || ok {
		t.Fatalf("claim within the hold = %v %v; want refused", ok, err)
	}
}
