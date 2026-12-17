package diagnostics

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"sort"
	"sync"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
)

// fakeRecords keeps the session records as store.DebugSessionRecord's
// methods do: an end is written only on an open record, the last record is
// the latest started, and a failure injected for a call leaves the records
// as they were.
type fakeRecords struct {
	mu       sync.Mutex
	rows     map[string]SessionRecord
	failOpen error
	failEnd  error
	failLast error
	// beforeEndOpen runs as EndOpenDebugSessions is called, before it
	// reads the records.
	beforeEndOpen func()
	// sweeps counts the EndOpenDebugSessions calls that read the records.
	sweeps int
}

func newFakeRecords() *fakeRecords { return &fakeRecords{rows: map[string]SessionRecord{}} }

func (f *fakeRecords) OpenDebugSession(ctx context.Context, rec SessionRecord) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failOpen != nil {
		return f.failOpen
	}
	if _, dup := f.rows[rec.ID]; dup {
		return errors.New("UNIQUE constraint failed: debug_session_records.id")
	}
	rec.Ended, rec.EndedAt = "", nil
	f.rows[rec.ID] = rec
	return nil
}

func (f *fakeRecords) EndDebugSession(ctx context.Context, id string, reason EndReason, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failEnd != nil {
		return f.failEnd
	}
	if rec, ok := f.rows[id]; ok && rec.Ended == "" {
		rec.Ended, rec.EndedAt = reason, &at
		f.rows[id] = rec
	}
	return nil
}

func (f *fakeRecords) EndOpenDebugSessions(ctx context.Context, keep string, reason EndReason, at time.Time) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if f.beforeEndOpen != nil {
		f.beforeEndOpen()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sweeps++
	if f.failEnd != nil {
		return nil, f.failEnd
	}
	var ended []string
	for id, rec := range f.rows {
		if rec.Ended == "" && id != keep {
			rec.Ended, rec.EndedAt = reason, &at
			f.rows[id] = rec
			ended = append(ended, id)
		}
	}
	sort.Strings(ended)
	return ended, nil
}

func (f *fakeRecords) LastDebugSession(ctx context.Context) (SessionRecord, bool, error) {
	if err := ctx.Err(); err != nil {
		return SessionRecord{}, false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failLast != nil {
		return SessionRecord{}, false, f.failLast
	}
	var last SessionRecord
	found := false
	for _, rec := range f.rows {
		if !found || rec.StartedAt.After(last.StartedAt) || (rec.StartedAt.Equal(last.StartedAt) && rec.ID > last.ID) {
			last, found = rec, true
		}
	}
	return last, found, nil
}

func (f *fakeRecords) get(id string) (SessionRecord, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rec, ok := f.rows[id]
	return rec, ok
}

// runTerm runs m's debug session term on a context the caller ends with the
// returned function, which waits for RunTerm to return and says how long
// that took.
func runTerm(m *Manager, finalWrite time.Duration) (end func() time.Duration) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		m.RunTerm(ctx, finalWrite)
	}()
	return func() time.Duration {
		at := time.Now()
		cancel()
		<-done
		return time.Since(at)
	}
}

func stopCalls(nodes *fakeNodes) []string {
	nodes.mu.Lock()
	defer nodes.mu.Unlock()
	var out []string
	for _, c := range nodes.calls {
		if len(c) > len(proto.RPCDebugStop) && c[len(c)-len(proto.RPCDebugStop):] == proto.RPCDebugStop {
			out = append(out, c)
		}
	}
	return out
}

// A debug session records this member's gateway and raised the nodes this
// member reaches, so it ends with the leadership term it ran in (ADR 0109
// decision 2, the term handover amendment): the term's end stops it, tells
// the nodes, and records why, leader_change on a cluster member and
// server_stopped on a single server; the gateway records nothing for it
// afterwards. Its files stay where they are.
func TestADebugSessionEndsWithItsTerm(t *testing.T) {
	for _, tc := range []struct {
		name    string
		cluster bool
		want    EndReason
	}{
		{"cluster member", true, EndedLeaderChange},
		{"single server", false, EndedServerStopped},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, nodes, _ := newManager(t)
			if tc.cluster {
				m.SetCluster(&fakeCluster{})
			}
			recs := newFakeRecords()
			m.SetRecords(recs)
			end := runTerm(m, 3*time.Second)
			s, err := m.StartDebug(context.Background(), DebugRequest{DeploymentIDs: []uint{7}, StartedBy: "admin"})
			if err != nil {
				end()
				t.Fatal(err)
			}
			if rec, ok := recs.get(s.ID); !ok || rec.Ended != "" || rec.StartedBy != "admin" || !rec.Until.Equal(s.Until) {
				end()
				t.Fatalf("record while open = %+v, %v", rec, ok)
			}
			end()

			got, ok := m.DebugStatus()
			if !ok || got.ID != s.ID || got.Open || got.Ended != tc.want || got.EndedAt == nil {
				t.Fatalf("status after the term = %+v", got)
			}
			if rec, _ := recs.get(s.ID); rec.Ended != tc.want || rec.EndedAt == nil {
				t.Fatalf("record after the term = %+v", rec)
			}
			if calls := stopCalls(nodes); !slices.Contains(calls, "n-run "+proto.RPCDebugStop) {
				t.Fatalf("the nodes were not told: %v", calls)
			}
			if m.Begin(7, "after") != nil {
				t.Fatal("the gateway records for a session whose term ended")
			}
			raw, err := os.ReadFile(m.DebugDir() + "/" + s.ID + "/session.json")
			if err != nil {
				t.Fatal(err)
			}
			var manifest DebugSession
			if err := json.Unmarshal(raw, &manifest); err != nil || manifest.Ended != tc.want || manifest.Open {
				t.Fatalf("manifest = %+v (%v)", manifest, err)
			}
			// A new session opens once the old one ended.
			end = runTerm(m, 3*time.Second)
			defer end()
			if _, err := m.StartDebug(context.Background(), DebugRequest{}); err != nil {
				t.Fatalf("a session after the term: %v", err)
			}
		})
	}
}

// A term that begins ends the sessions an earlier term left recorded open:
// one on a member that was killed or cut off before it could write the end.
// The member now leading shows that session's record, ended by the leader
// change, though its files are on the other member; the session this member
// itself runs is kept.
func TestATermEndsTheSessionsAnEarlierTermLeftOpen(t *testing.T) {
	m, _, log := newManager(t)
	m.SetCluster(&fakeCluster{})
	recs := newFakeRecords()
	started := time.Now().Add(-time.Minute)
	if err := recs.OpenDebugSession(context.Background(), SessionRecord{ID: "elsewhere", StartedBy: "admin", StartedAt: started, Until: started.Add(10 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	m.SetRecords(recs)
	if got, ok := m.DebugStatus(); !ok || got.ID != "elsewhere" || !got.Open {
		t.Fatalf("status before the term = %+v, %v", got, ok)
	}
	end := runTerm(m, 3*time.Second)
	defer end()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if rec, _ := recs.get("elsewhere"); rec.Ended == EndedLeaderChange {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the term did not end the session an earlier term left open; log:\n%s", log.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	got, ok := m.DebugStatus()
	if !ok || got.ID != "elsewhere" || got.Open || got.Ended != EndedLeaderChange || got.EndedAt == nil || got.StartedBy != "admin" {
		t.Fatalf("status on the new leader = %+v", got)
	}
	// This member's own session is newer than the record and shown, and a
	// term that begins while it is open keeps it.
	s, err := m.StartDebug(context.Background(), DebugRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if ended, err := recs.EndOpenDebugSessions(context.Background(), s.ID, EndedLeaderChange, time.Now()); err != nil || len(ended) != 0 {
		t.Fatalf("keep = %v, %v", ended, err)
	}
	if got, _ := m.DebugStatus(); got.ID != s.ID || !got.Open {
		t.Fatalf("status with this member's session open = %+v", got)
	}
}

// A session that opens while a term begins is not ended by that term's
// sweep: the sweep that found no session here was made before the session's
// record, or the session is the one it keeps.
func TestATermsSweepDoesNotEndASessionOpeningMeanwhile(t *testing.T) {
	m, _, _ := newManager(t)
	m.SetCluster(&fakeCluster{})
	recs := newFakeRecords()
	m.SetRecords(recs)
	started := make(chan string, 1)
	recs.beforeEndOpen = func() {
		recs.beforeEndOpen = nil
		go func() {
			s, err := m.StartDebug(context.Background(), DebugRequest{})
			if err != nil {
				t.Errorf("start: %v", err)
			}
			started <- s.ID
		}()
		// The session is this member's before its record is written; give
		// the record the time it would take to land before the sweep reads.
		deadline := time.Now().Add(5 * time.Second)
		for {
			m.mu.Lock()
			current := m.current != nil
			m.mu.Unlock()
			if current || time.Now().After(deadline) {
				break
			}
			time.Sleep(time.Millisecond)
		}
		time.Sleep(100 * time.Millisecond)
	}
	end := runTerm(m, 3*time.Second)
	defer end()
	id := <-started
	for {
		recs.mu.Lock()
		swept := recs.sweeps
		recs.mu.Unlock()
		if swept > 0 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if rec, ok := recs.get(id); !ok || rec.Ended != "" {
		t.Fatalf("the term's sweep ended a session that opened while it began: %+v, %v", rec, ok)
	}
	if got, _ := m.DebugStatus(); got.ID != id || !got.Open {
		t.Fatalf("status = %+v", got)
	}
}

// A session that cannot be recorded does not start: nothing is collected
// that a later term could not find. One whose end cannot be recorded still
// ends here, and the next term ends its record.
func TestADebugSessionIsRecordedBeforeItCollects(t *testing.T) {
	m, nodes, _ := newManager(t)
	m.SetCluster(&fakeCluster{})
	recs := newFakeRecords()
	recs.failOpen = errors.New("database is locked")
	m.SetRecords(recs)
	if _, err := m.StartDebug(context.Background(), DebugRequest{DeploymentIDs: []uint{7}}); err == nil {
		t.Fatal("a session started without its record")
	}
	if _, ok := m.DebugStatus(); ok {
		t.Fatal("a session that did not start is shown")
	}
	nodes.mu.Lock()
	calls := len(nodes.calls)
	nodes.mu.Unlock()
	if calls != 0 {
		t.Fatalf("the nodes were asked to collect for an unrecorded session: %v", nodes.calls)
	}
	if entries, _ := os.ReadDir(m.DebugDir()); len(entries) != 0 {
		t.Fatalf("an unrecorded session left files: %v", entries)
	}
	if m.Begin(7, "r") != nil {
		t.Fatal("the gateway records for a session that did not start")
	}

	recs.failOpen = nil
	recs.failEnd = errors.New("database is locked")
	end := runTerm(m, 3*time.Second)
	s, err := m.StartDebug(context.Background(), DebugRequest{})
	if err != nil {
		end()
		t.Fatal(err)
	}
	end()
	if got, _ := m.DebugStatus(); got.Open || got.Ended != EndedLeaderChange {
		t.Fatalf("a session whose end was not recorded is still open here: %+v", got)
	}
	if rec, _ := recs.get(s.ID); rec.Ended != "" {
		t.Fatalf("record = %+v", rec)
	}
	recs.failEnd = nil
	end = runTerm(m, 3*time.Second)
	defer end()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if rec, _ := recs.get(s.ID); rec.Ended == EndedLeaderChange {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the next term did not end the record")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// hangingStops is a hub whose nodes take the debug stop and never answer.
type hangingStops struct{ *fakeNodes }

func (h hangingStops) CallNode(ctx context.Context, uuid, method string, params any) (json.RawMessage, error) {
	if method == proto.RPCDebugStop {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return h.fakeNodes.CallNode(ctx, uuid, method, params)
}

// The term's end waits for the session's end no longer than the final-write
// limit it is given, whatever the nodes do: a term must return within the
// drain limit. The record is written first, so it is not what the limit
// cuts.
func TestADebugSessionEndsWithinTheTermsFinalWriteLimit(t *testing.T) {
	m, nodes, _ := newManager(t)
	m.nodes = hangingStops{nodes}
	m.SetCluster(&fakeCluster{})
	recs := newFakeRecords()
	m.SetRecords(recs)
	end := runTerm(m, 200*time.Millisecond)
	s, err := m.StartDebug(context.Background(), DebugRequest{DeploymentIDs: []uint{7}})
	if err != nil {
		end()
		t.Fatal(err)
	}
	if took := end(); took > 2*time.Second {
		t.Fatalf("the term's end took %s with nodes that do not answer", took)
	}
	if rec, _ := recs.get(s.ID); rec.Ended != EndedLeaderChange {
		t.Fatalf("record = %+v", rec)
	}
}
