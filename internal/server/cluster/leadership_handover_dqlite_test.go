//go:build linux && dqlite

package cluster

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/cluster/identity"
	"gpuworks.ai/gpuworks/internal/server/cluster/storagetier"
)

// handoverTier elects late enough (a follower waits 3 to 6 s) that a stop
// without a handover leaves the cluster with no leader for seconds, while a
// stop with one has a new leader at once.
const handoverTier storagetier.Tier = "slow-storage@200ms"

// handoverCluster starts count voters at handoverTier with the real database
// process and returns them once they agree on a leader, the leader first.
func handoverCluster(t *testing.T, ctx context.Context, count int) []*Database {
	t.Helper()
	trust, policy, fixtures := authorizedDatabaseFixtures(t, count)
	dbs := make([]*Database, count)
	for i := range fixtures {
		fixtures[i].config.StorageTier = handoverTier
		if i > 0 {
			fixtures[i].config.Seeds = []string{fixtures[0].config.Address}
		}
		if err := identity.PublishTransportPolicy(fixtures[i].policyPath, 0, policy); err != nil {
			t.Fatal(err)
		}
		dbs[i] = openAuthorizedFixture(t, ctx, trust, fixtures[i])
	}
	conversionWait(t, ctx, "every member a voter", func() bool {
		members, err := dbs[0].Members(ctx)
		if err != nil || len(members) != count {
			return false
		}
		for _, m := range members {
			if m.Role != "voter" {
				return false
			}
		}
		return true
	})
	leader := agreedLeader(t, ctx, dbs)
	out := []*Database{}
	for _, db := range dbs {
		if db.ID == leader {
			out = append([]*Database{db}, out...)
		} else {
			out = append(out, db)
		}
	}
	if out[0].ID != leader {
		t.Fatalf("leader %d is not one of the members", leader)
	}
	return out
}

// agreedLeader waits until every member of dbs names the same leader.
func agreedLeader(t *testing.T, ctx context.Context, dbs []*Database) uint64 {
	t.Helper()
	var leader uint64
	conversionWait(t, ctx, "a leader every member agrees on", func() bool {
		seen := map[uint64]bool{}
		for _, db := range dbs {
			m, err := leaderWithin(ctx, db, time.Second)
			if err != nil {
				return false
			}
			seen[m.ID] = true
			leader = m.ID
		}
		return len(seen) == 1
	})
	return leader
}

func leaderWithin(ctx context.Context, db *Database, wait time.Duration) (Member, error) {
	short, done := context.WithTimeout(ctx, wait)
	defer done()
	return db.Leader(short)
}

// A leader that is stopped normally hands its leadership over before its
// database process stops: its process records transfer_start, the new leader
// campaigns on transfer_requested rather than an election timeout, and the
// other members have a leader well before one election timeout after Close
// returns. A follower that stops afterwards asks nothing and logs the skip
// (GWKS-765). On a build without the handover the leader's process only
// steps down on the interrupt and nobody leads for an election timeout.
//
//	GPUWORKS_DQLITE_BIN=<gpuworks-dqlite> GPUWORKS_TEST_STRICT=1 CGO_ENABLED=0 \
//	  go test -tags=dqlite,nosqlite3 -count=1 -run '^TestStoppingLeader' ./internal/server/cluster/
func TestStoppingLeaderHandsOverLeadership(t *testing.T) {
	requireDatabaseHelper(t)
	ctx, cancel := context.WithTimeout(t.Context(), 180*time.Second)
	defer cancel()
	logs := captureDefaultLog(t)
	dbs := handoverCluster(t, ctx, 3)
	old, survivor, follower := dbs[0], dbs[1], dbs[2]

	before := len(logs.String())
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	closed := time.Now()
	// Without a handover nobody leads for an election timeout (3 s here)
	// after the leader's process has stopped. Wait for the next leader
	// either way, so that a failure shows how the cluster got one.
	var next Member
	conversionWait(t, ctx, "a new leader after the stop", func() bool {
		m, err := leaderWithin(ctx, survivor, time.Second)
		if err == nil && m.ID != 0 && m.ID != old.ID {
			next = m
			return true
		}
		return false
	})
	gap, timeout := time.Since(closed), handoverTier.ElectionTimeout()
	if gap >= timeout/2 {
		t.Fatalf("the new leader was found %s after the stop, not well before one election timeout (%s)\n%s", gap, timeout, roleSummary(t, logs.String()[before:]))
	}
	// Each database process hands its role records over in batches, so the
	// target's campaign may be filed a moment after it leads.
	settle, done := context.WithTimeout(ctx, 2*time.Second)
	defer done()
	for !hasRecord(logRecords(t, logs.String()[before:]), "cluster database role event", "event", "election_start", "reason", "transfer_requested") && settle.Err() == nil {
		time.Sleep(50 * time.Millisecond)
	}
	stopLogs := logs.String()[before:]
	records := logRecords(t, stopLogs)
	if !hasRecord(records, "cluster database role event", "event", "transfer_start") {
		t.Fatalf("the stopping leader's process recorded no transfer_start\n%s", roleSummary(t, stopLogs))
	}
	if !hasRecord(records, "cluster database role event", "event", "election_start", "reason", "transfer_requested") {
		t.Fatalf("no member campaigned on transfer_requested\n%s", roleSummary(t, stopLogs))
	}
	if hasRecord(records, "cluster database role event", "event", "election_start", "reason", "election_timeout") {
		t.Fatalf("a member campaigned on its election timeout although the leader handed over\n%s", roleSummary(t, stopLogs))
	}
	handed := handoverRecordsIn(records)
	if len(handed) != 1 || handed[0]["msg"] != "database leadership handed over" || handed[0]["code"] != "CLUSTER_LEADERSHIP_HANDED_OVER" || handed[0]["level"] != "INFO" {
		t.Fatalf("handover records = %v\n%s", handed, stopLogs)
	}
	// JSON numbers decode as float64; member ids round the same way on
	// both sides of the comparison.
	if leader, ok := handed[0]["leader"].(float64); !ok || leader != float64(next.ID) {
		t.Fatalf("the handover record names leader %v, the members follow %d", handed[0]["leader"], next.ID)
	}
	if strings.Index(stopLogs, `"database leadership handed over"`) > strings.Index(stopLogs, `"database node stopped"`) {
		t.Fatalf("the node stopped before the handover was recorded\n%s", stopLogs)
	}

	before = len(logs.String())
	began := time.Now()
	if err := follower.Close(); err != nil {
		t.Fatal(err)
	}
	requireSkippedStop(t, logs.String()[before:], began)
}

// The upgrade's lead step hands the leadership to a replaced member before
// the old leader is swapped (store.TakeDatabaseLeadership asks the leader
// to transfer to the member that calls it). The old leader's stop then
// finds that it no longer leads: one coded skip line, no second transfer,
// and no time spent on one.
func TestStoppingLeaderAfterTheLeadStepSkipsTheHandover(t *testing.T) {
	requireDatabaseHelper(t)
	ctx, cancel := context.WithTimeout(t.Context(), 180*time.Second)
	defer cancel()
	logs := captureDefaultLog(t)
	dbs := handoverCluster(t, ctx, 3)
	old, target := dbs[0], dbs[1]
	conversionWait(t, ctx, "the lead step's target leads", func() bool {
		m, err := leaderWithin(ctx, target, time.Second)
		if err == nil && m.ID == target.ID {
			return true
		}
		_ = target.Transfer(ctx, target.ID)
		return false
	})
	agreedLeader(t, ctx, dbs)

	before := len(logs.String())
	began := time.Now()
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	took := time.Since(began)
	stopLogs := logs.String()[before:]
	skip := requireSkippedStop(t, stopLogs, began)
	if skip["leader"] != float64(target.ID) {
		t.Fatalf("the skip names leader %v, want %d", skip["leader"], target.ID)
	}
	if ms, _ := skip["duration_ms"].(float64); ms > 500 {
		t.Fatalf("the skipped handover took %v ms", ms)
	}
	if took > 3*time.Second {
		t.Fatalf("the old leader's stop took %s", took)
	}
	if m, err := leaderWithin(ctx, target, time.Second); err != nil || m.ID != target.ID {
		t.Fatalf("the lead step's target lost the leadership at the old leader's stop: %+v %v", m, err)
	}
}

// The leader stops after every other voter has gone down: there is nobody
// to hand over to. The database process keeps an odd number of voters, so a
// two-member cluster has one voter and the closest case is three voters
// with both peers stopped just before the leader. Its stop must not spend
// more than the handover's bound on a transfer that cannot happen, and ends
// in a plain stop with one coded line: not handed over while the node still
// counts itself leader, or skipped once it has stepped down for want of a
// majority.
func TestStoppingLeaderWithItsPeersDownFallsBackWithinTheBound(t *testing.T) {
	requireDatabaseHelper(t)
	ctx, cancel := context.WithTimeout(t.Context(), 180*time.Second)
	defer cancel()
	logs := captureDefaultLog(t)
	dbs := handoverCluster(t, ctx, 3)
	old := dbs[0]
	for _, peer := range dbs[1:] {
		if err := peer.Close(); err != nil {
			t.Fatal(err)
		}
	}

	before := len(logs.String())
	began := time.Now()
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	took := time.Since(began)
	stopLogs := logs.String()[before:]
	records := handoverRecordsIn(logRecords(t, stopLogs))
	if len(records) != 1 {
		t.Fatalf("handover records = %v\n%s", records, stopLogs)
	}
	r := records[0]
	switch {
	case r["msg"] == "database leadership not handed over" && r["code"] == "CLUSTER_LEADERSHIP_NOT_HANDED_OVER" && r["level"] == "WARN":
	case r["msg"] == "database leadership handover skipped" && r["reason"] == "not_leader":
	default:
		t.Fatalf("handover record = %v\n%s", r, roleSummary(t, stopLogs))
	}
	bound := handoverBound(handoverTier)
	if ms, _ := r["duration_ms"].(float64); time.Duration(ms)*time.Millisecond > bound+500*time.Millisecond {
		t.Fatalf("the handover took %v ms, over its bound %s", ms, bound)
	}
	// The process stop itself takes well under a second here.
	if took > bound+3*time.Second {
		t.Fatalf("the stop took %s with a handover bound of %s", took, bound)
	}
	t.Logf("leader stop with its peers down: %s, %v", took, r)
}

// requireSkippedStop checks a stop that began at began and had nothing to
// hand over: one coded skip line and no transfer started from then on. A
// database process files its role records in batches, so a transfer it
// started earlier (the lead step's) may be filed after began; the record's
// own observed_at says when it happened. It returns the line.
func requireSkippedStop(t *testing.T, logs string, began time.Time) map[string]any {
	t.Helper()
	all := logRecords(t, logs)
	records := handoverRecordsIn(all)
	if len(records) != 1 || records[0]["msg"] != "database leadership handover skipped" || records[0]["code"] != "CLUSTER_LEADERSHIP_HANDOVER_SKIPPED" || records[0]["reason"] != "not_leader" || records[0]["level"] != "INFO" {
		t.Fatalf("handover records = %v\n%s", records, logs)
	}
	for _, r := range all {
		if r["msg"] != "cluster database role event" || r["event"] != "transfer_start" {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, r["observed_at"].(string))
		if err != nil || !at.Before(began) {
			t.Fatalf("a stop with nothing to hand over transferred the leadership: %v\n%s", r, roleSummary(t, logs))
		}
	}
	return records[0]
}

// handoverRecordsIn are the coded handover lines among records.
func handoverRecordsIn(records []map[string]any) []map[string]any {
	var out []map[string]any
	for _, r := range records {
		switch r["msg"] {
		case "database leadership handed over", "database leadership not handed over", "database leadership handover skipped":
			out = append(out, r)
		}
	}
	return out
}

func logRecords(t *testing.T, logs string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(logs), "\n") {
		if line == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		out = append(out, record)
	}
	return out
}

// hasRecord reports a record with msg whose fields match the key/value pairs.
func hasRecord(records []map[string]any, msg string, pairs ...string) bool {
	for _, r := range records {
		if r["msg"] != msg {
			continue
		}
		match := true
		for i := 0; i+1 < len(pairs); i += 2 {
			if r[pairs[i]] != pairs[i+1] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

// roleSummary is the role events and leader changes in logs, one per line.
func roleSummary(t *testing.T, logs string) string {
	t.Helper()
	var b strings.Builder
	for _, r := range logRecords(t, logs) {
		switch r["msg"] {
		case "cluster database role event", "cluster database leader changed", "cluster database leader kept after a campaign", "database node stopped", "database leadership handed over", "database leadership not handed over", "database leadership handover skipped":
			line, _ := json.Marshal(r)
			b.Write(line)
			b.WriteByte('\n')
		}
	}
	return b.String()
}
