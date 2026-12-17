package diagnostics

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/messages"
)

func lowerBound[T any](t *testing.T, bound *T, value T) {
	t.Helper()
	previous := *bound
	*bound = value
	t.Cleanup(func() { *bound = previous })
}

// busyLog is a member's log whose window does not fit a small bound: an
// early role record, filler, and the leader change that came last.
func busyLog(t *testing.T, member fakeMember, now time.Time) (first, last string) {
	t.Helper()
	at := func(minutes int) string {
		return "time=" + now.Add(-time.Duration(minutes)*time.Minute).Format(time.RFC3339Nano)
	}
	first = at(50) + " " + roleStepDown
	last = at(1) + " " + leaderChanged
	lines := []string{first}
	for i := 0; i < 200; i++ {
		lines = append(lines, fmt.Sprintf("%s level=INFO msg=\"request served\" n=%03d", at(40), i))
	}
	lines = append(lines, last)
	if err := os.WriteFile(member.logFile, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return first, last
}

// A log that does not fit its bound keeps its newest lines, and the role
// records are read from the whole window, also from the lines left out.
func TestAPartCutAtItsBoundKeepsTheNewestLinesAndEveryRoleRecord(t *testing.T) {
	now := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	lowerBound(t, &memberBounds.log, int64(2000))
	member := memberFixture(t, 2, "10.0.0.2:9001", now)
	first, last := busyLog(t, member, now)
	var buf bytes.Buffer
	if err := WriteMemberPart(context.Background(), &buf, member, now.Add(-time.Hour), now); err != nil {
		t.Fatal(err)
	}
	_, files := partFiles(t, buf.Bytes())
	log := files[MemberLogFile]
	if len(log) > 2000 || len(log) < 1900 || !strings.HasSuffix(log, last+"\n") || strings.Contains(log, "n=000") || !strings.Contains(log, "n=199") {
		t.Fatalf("the cut log (%d bytes) is not the window's newest lines:\n%s", len(log), log)
	}
	if !strings.HasPrefix(log, "time=") {
		t.Fatalf("the cut log starts inside a line:\n%.80s", log)
	}
	if got := files[MemberRoleEventsFile]; got != first+"\n" {
		t.Fatalf("the role record in the lines left out is missing:\n%s", got)
	}
	if got := files[MemberLeaderChangesFile]; got != last+"\n" {
		t.Fatalf("leader changes:\n%s", got)
	}
	var facts MemberFacts
	if err := json.Unmarshal([]byte(files[MemberFactsFile]), &facts); err != nil || strings.Join(facts.Truncated, ",") != MemberLogFile {
		t.Fatalf("member.json truncated = %v (%v), want the log alone", facts.Truncated, err)
	}
}

// The server's own log is cut the same way, across its generations.
func TestTheServerLogCutAtItsBoundKeepsTheNewestLines(t *testing.T) {
	now := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	line := func(generation string, i int) string {
		return fmt.Sprintf("time=%s level=INFO msg=%s-%02d", now.Add(-10*time.Minute).Format(time.RFC3339Nano), generation, i)
	}
	var older, newer []string
	for i := 0; i < 20; i++ {
		older, newer = append(older, line("older", i)), append(newer, line("newer", i))
	}
	current, rotated := filepath.Join(dir, "server.log"), filepath.Join(dir, "server.log.1")
	_ = os.WriteFile(rotated, []byte(strings.Join(older, "\n")+"\n"), 0o600)
	_ = os.WriteFile(current, []byte(strings.Join(newer, "\n")+"\n"), 0o600)
	whole := strings.Join(append(older, newer...), "\n") + "\n"
	lineLen := len(older[0]) + 1

	var out bytes.Buffer
	n, truncated, err := logWindow(context.Background(), []string{current, rotated}, &out, now.Add(-time.Hour), now, int64(25*lineLen+7))
	if err != nil || !truncated || n != int64(out.Len()) {
		t.Fatalf("n=%d truncated=%v err=%v", n, truncated, err)
	}
	if want := whole[15*lineLen:]; out.String() != want {
		t.Fatalf("kept:\n%s\nwant the newest 25 lines, oldest first:\n%s", out.String(), want)
	}
	out.Reset()
	if n, truncated, err := logWindow(context.Background(), []string{current, rotated}, &out, now.Add(-time.Hour), now, int64(len(whole))); err != nil || truncated || out.String() != whole || n != int64(len(whole)) {
		t.Fatalf("a log that fits: n=%d truncated=%v err=%v", n, truncated, err)
	}
}

// Role records beyond their own bound keep the newest and say so.
func TestRoleRecordsBeyondTheirBoundKeepTheNewestAndAreFlagged(t *testing.T) {
	var c capped
	line := func(i int) []byte {
		return []byte(fmt.Sprintf("%s n=%07d %s\n", roleLoopLate, i, strings.Repeat("x", 100)))
	}
	count := int(memberBounds.small)/len(line(0)) + 500
	for i := 0; i < count; i++ {
		c.add(line(i))
	}
	if !c.truncated || int64(len(c.data)) > memberBounds.small || !bytes.HasSuffix(c.data, line(count-1)) || bytes.Contains(c.data, line(0)) || !bytes.HasPrefix(c.data, []byte("level=")) {
		t.Fatalf("truncated=%v, %d bytes", c.truncated, len(c.data))
	}
	sink := &recordSink{roles: c}
	p := &memberPart{}
	p.setRecords(sink, false)
	if strings.Join(p.facts.Truncated, ",") != MemberRoleEventsFile {
		t.Fatalf("member.json truncated = %v", p.facts.Truncated)
	}
}

// What a member cut itself is in the index and the manifest, not only in
// its member.json: a cut log is not a pass.
func TestWhatAMemberCutItselfShowsInTheIndexAndTheManifest(t *testing.T) {
	now := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	lowerBound(t, &memberBounds.log, int64(2000))
	m, c := clusterFixture(t, now)
	third := c.parts["10.0.0.3:9001"]
	busyLog(t, third, now)
	for i := 0; i < memberBounds.stalls+5; i++ {
		name := "stall-" + now.Add(-time.Duration(i+1)*time.Second).Format("20060102T150405.000Z") + ".txt"
		_ = os.WriteFile(filepath.Join(third.stallDir, name), []byte("gpuworks stall report\n"), 0o600)
	}
	b, files := collect(t, m)
	var index MemberIndex
	if err := json.Unmarshal([]byte(files["members/index.json"]), &index); err != nil {
		t.Fatal(err)
	}
	got := index.Members[2]
	if got.Missing != "" || strings.Join(got.Truncated, ",") != "server.log,stalls" {
		t.Fatalf("member = %+v, want collected with its log and stall reports cut", got)
	}
	if other := index.Members[1]; len(other.Truncated) != 0 {
		t.Fatalf("a member that cut nothing = %+v", other)
	}
	items := itemsByPath(b)
	for _, path := range []string{"members/10.0.0.3_9001/server.log", "members/10.0.0.3_9001/stalls"} {
		if it := items[path]; it.Status != proto.CheckWarn || it.Code != messages.CheckDiagnosticsItemTruncated {
			t.Fatalf("%s = %+v, want a warning that it was cut", path, it)
		}
	}
	if it := items["members/10.0.0.2_9001/server.log"]; it.Status != proto.CheckPass {
		t.Fatalf("a whole log = %+v", it)
	}
	var manifest Bundle
	if err := json.Unmarshal([]byte(files["manifest.json"]), &manifest); err != nil || itemsByPath(manifest)["members/10.0.0.3_9001/server.log"].Status != proto.CheckWarn {
		t.Fatalf("the manifest does not show the cut log (%v)", err)
	}
	stalls := 0
	for path := range files {
		if strings.HasPrefix(path, "members/10.0.0.3_9001/stalls/") {
			stalls++
		}
	}
	if stalls != memberBounds.stalls {
		t.Fatalf("%d stall reports, want the newest %d", stalls, memberBounds.stalls)
	}
}

// Running out of the collection's budget in the middle of a part: what
// arrived is kept, the member is not recorded as collected, and the
// collection does not call itself complete.
func TestAPartCutByTheCollectionsBudgetIsRecordedAsMissing(t *testing.T) {
	now := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	lowerBound(t, &memberBounds.all, int64(2500))
	m, _ := clusterFixture(t, now)
	b, files := collect(t, m)
	var index MemberIndex
	if err := json.Unmarshal([]byte(files["members/index.json"]), &index); err != nil {
		t.Fatal(err)
	}
	cut := 0
	for _, member := range index.Members {
		if member.Self {
			continue
		}
		if member.Missing != "" {
			cut++
			if member.Missing != "failed" || !strings.Contains(member.Evidence, "size bound of the members' parts") {
				t.Fatalf("member = %+v", member)
			}
			if it := itemsByPath(b)["members/"+member.Name]; it.Status != proto.CheckFail || it.Code != messages.CheckDiagnosticsMemberUnavailable {
				t.Fatalf("item = %+v", it)
			}
		}
	}
	if cut == 0 || index.Complete || missingMembers(b) != cut {
		t.Fatalf("%d members cut, index complete %v, %d missing in the manifest", cut, index.Complete, missingMembers(b))
	}
}

// Two addresses that read alike as a directory name get a directory each.
func TestMembersWhoseAddressesReadAlikeGetADirectoryEach(t *testing.T) {
	now := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	m, c := clusterFixture(t, now)
	c.members[2].Address = "10.0.0.2_9001"
	twin := memberFixture(t, 3, "10.0.0.2_9001", now)
	c.parts["10.0.0.2_9001"] = twin
	_, files := collect(t, m)
	var index MemberIndex
	_ = json.Unmarshal([]byte(files["members/index.json"]), &index)
	names := map[string]bool{}
	for _, member := range index.Members {
		if names[member.Name] || member.Missing != "" {
			t.Fatalf("members = %+v", index.Members)
		}
		names[member.Name] = true
		if _, ok := files["members/"+member.Name+"/member.json"]; !ok {
			t.Fatalf("%s has no member.json", member.Name)
		}
	}
}

// A member that never answers is given up on at the bound of one member's
// answer, with the collection's own context still alive.
func TestASilentMemberIsGivenUpOnAtTheMembersOwnBound(t *testing.T) {
	now := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	lowerBound(t, &memberBounds.wait, 150*time.Millisecond)
	m, c := clusterFixture(t, now)
	c.hang["10.0.0.3:9001"] = true
	began := time.Now()
	b, files := collect(t, m) // context.Background: only the member's bound ends the wait
	if took := time.Since(began); took > 5*time.Second {
		t.Fatalf("the collection waited %v for a silent member", took)
	}
	var index MemberIndex
	_ = json.Unmarshal([]byte(files["members/index.json"]), &index)
	if index.Members[2].Missing != "timeout" || index.Members[1].Missing != "" || missingMembers(b) != 1 {
		t.Fatalf("index = %+v", index)
	}
}

// An index that cannot be written is reported, and the collection stands.
func TestAMembersIndexThatCannotBeWrittenIsReported(t *testing.T) {
	now := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	m, c := clusterFixture(t, now)
	// A member whose directory takes the index's own name.
	c.members[2].Address = "index.json"
	c.parts["index.json"] = memberFixture(t, 3, "index.json", now)
	b, files := collect(t, m)
	it := itemsByPath(b)["members/index.json"]
	if it.Status != proto.CheckFail || it.Code != messages.CheckDiagnosticsItemStageFailed || it.Evidence == "" {
		t.Fatalf("index item = %+v, want the failed write reported", it)
	}
	if _, ok := files["members/10.0.0.2_9001/server.log"]; !ok {
		t.Fatal("the collection lost its members with the index")
	}
}

// A member's member.json is another machine's bytes: the names it lists as
// cut become items only when they are a part's own.
func TestAMemberCannotNameItemsThroughItsCutList(t *testing.T) {
	now := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	m, c := clusterFixture(t, now)
	c.rewriteFacts = func(f *MemberFacts) {
		f.Truncated = []string{"../../manifest.json", "db/settings.json", MemberRoleEventsFile, strings.Repeat("x", 4096)}
	}
	b, files := collect(t, m)
	var index MemberIndex
	if err := json.Unmarshal([]byte(files["members/index.json"]), &index); err != nil {
		t.Fatal(err)
	}
	for _, member := range index.Members {
		if member.Self {
			continue
		}
		if strings.Join(member.Truncated, ",") != MemberRoleEventsFile {
			t.Fatalf("%s truncated = %v, want the role records alone", member.Name, member.Truncated)
		}
	}
	for _, it := range b.Items {
		if strings.Contains(it.Path, "..") || strings.Contains(it.Path, "xxxx") || strings.HasSuffix(it.Path, "/db/settings.json") {
			t.Fatalf("a member named the item %q", it.Path)
		}
	}
	if it := itemsByPath(b)["members/10.0.0.2_9001/role-events.log"]; it.Status != proto.CheckWarn {
		t.Fatalf("role records item = %+v", it)
	}
}

// A cluster member whose membership cannot be read: the collection is made
// all the same, of this member's files, and says with a failed item that the
// members are not in it. Without the item it would read as a single
// server's. This is the collection a running member's console starts
// (StartBundle), and what the list it serves then shows.
func TestAMembershipThatCannotBeReadIsReportedAndTheCollectionStands(t *testing.T) {
	now := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	// The text is the one the server produces for a missing identity file.
	const unreadable = "this member's cluster membership could not be read: database identity is not in the data directory (/opt/gpuworks/data/gpuworks.db.dqlite/info.yaml)"
	for _, tc := range []struct {
		name     string
		arrange  func(*fakeCluster)
		evidence string
	}{
		{"an error", func(c *fakeCluster) { c.members, c.membersErr = nil, errors.New(unreadable) }, unreadable},
		{"no member and no error", func(c *fakeCluster) { c.members = nil }, "the cluster lists no member"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, c := clusterFixture(t, now)
			termForCollections(t, m, time.Second)
			tc.arrange(c)
			started, err := m.StartBundle(context.Background(), BundleRequest{RequestedBy: "admin"})
			if err != nil {
				t.Fatal(err)
			}
			done := waitBundle(t, m, started.ID)
			if done.State != "ready" {
				t.Fatalf("state = %q (%s): an unreadable membership must not fail the collection", done.State, done.Error)
			}
			it := itemsByPath(done)["members"]
			if it.Status != proto.CheckFail || it.Code != messages.CheckDiagnosticsItemReadFailed || it.ID() != BundleItemMembers ||
				it.Evidence != tc.evidence || it.Message() != "members could not be read" {
				t.Fatalf("item = %+v (%s, %q)", it, it.ID(), it.Message())
			}
			listed := m.Bundles()
			if len(listed) != 1 || itemsByPath(listed[0])["members"].Status != proto.CheckFail {
				t.Fatalf("the list does not show the failed item: %+v", listed)
			}
			files := readArchive(t, m.bundleArchive(started.ID))
			for path := range files {
				if strings.HasPrefix(path, "members/") {
					t.Fatalf("the collection holds %s without a membership", path)
				}
			}
			// This member's own records need its log alone: they are there,
			// beside the log.
			if !strings.Contains(files["server/gpuworks-server.log"], "event=step_down") || !strings.Contains(files["server/role-events.log"], "event=step_down") ||
				!strings.Contains(files["server/leader-changes.log"], "leader changed") || !strings.Contains(files["server/member.json"], `"server_version": "v-test"`) {
				t.Fatalf("this member's log, role records or member.json are missing: %v", itemsByPath(done))
			}
			if !strings.Contains(files["server/cluster-status.txt"], "Overall: ok") || !strings.Contains(files["manifest.json"], `"path": "members"`) {
				t.Fatalf("the status report or the manifest's item is missing:\n%s", files["manifest.json"])
			}
			for path, id := range map[string]string{
				"server/member.json": "server_member", "server/role-events.log": "server_role_events",
				"server/leader-changes.log": "server_leader_changes", "server/cluster-status.txt": "server_cluster_status",
			} {
				if it := itemsByPath(done)[path]; it.Status != proto.CheckPass || it.ID() != id {
					t.Fatalf("%s = %+v (%s), want a collected item with id %s", path, it, it.ID(), id)
				}
			}
			if c.asked["10.0.0.2:9001"] != 0 {
				t.Fatal("a member was asked without a membership")
			}
		})
	}
}

// What is extracted beside the log when the membership cannot be read is
// reported like any other part: cut records show as cut, and records that
// could not be extracted leave a failed item, not only a log line.
func TestRoleRecordsBesideTheLogAreReportedWhenCutOrUnreadable(t *testing.T) {
	now := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	unreadable := errors.New("this member's cluster membership could not be read: database identity is not in the data directory (/opt/gpuworks/data/gpuworks.db.dqlite/info.yaml)")
	t.Run("cut at their bound", func(t *testing.T) {
		lowerBound(t, &memberBounds.small, int64(400))
		m, c := clusterFixture(t, now)
		c.members, c.membersErr = nil, unreadable
		at := "time=" + now.Add(-time.Minute).Format(time.RFC3339Nano) + " "
		if err := os.WriteFile(c.self.logFile, []byte(strings.Repeat(at+roleLoopLate+"\n", 20)), 0o600); err != nil {
			t.Fatal(err)
		}
		b, files := collect(t, m)
		it := itemsByPath(b)["server/role-events.log"]
		if it.Status != proto.CheckWarn || it.Code != messages.CheckDiagnosticsItemTruncated || len(files["server/role-events.log"]) > 400 || len(files["server/role-events.log"]) == 0 {
			t.Fatalf("item = %+v, %d bytes; want the cut records shown as cut", it, len(files["server/role-events.log"]))
		}
	})
	t.Run("not extracted", func(t *testing.T) {
		m, c := clusterFixture(t, now)
		c.members, c.membersErr = nil, unreadable
		// A directory where this member's log file is expected: it opens and
		// cannot be read.
		c.self.logFile = t.TempDir()
		b, files := collect(t, m)
		it := itemsByPath(b)["server/role-events.log"]
		if it.Status != proto.CheckFail || it.Code != messages.CheckDiagnosticsItemReadFailed || !strings.Contains(it.Evidence, "is a directory") {
			t.Fatalf("item = %+v, want a failed item with the read error", it)
		}
		if _, ok := files["server/role-events.log"]; ok || itemsByPath(b)["members"].Status != proto.CheckFail {
			t.Fatalf("the archive holds records that were not extracted, or lost the members item")
		}
	})
}

// A part that fails to be staged says which of its files the failure is
// about.
func TestAStagingFailureNamesItsFile(t *testing.T) {
	now := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	member := memberFixture(t, 2, "10.0.0.2:9001", now)
	dir := t.TempDir()
	// A directory where the second extract is to be written.
	if err := os.Mkdir(filepath.Join(dir, MemberLeaderChangesFile), 0o700); err != nil {
		t.Fatal(err)
	}
	files, failed, err := stageMemberPart(context.Background(), dir, member, now.Add(-time.Hour), now, now)
	if err == nil || failed != MemberLeaderChangesFile {
		t.Fatalf("failed = %q, err = %v; want the file that could not be written", failed, err)
	}
	// What was written before it is still reported.
	var names []string
	for _, f := range files {
		names = append(names, f.name)
	}
	if strings.Join(names, ",") != MemberFactsFile+","+MemberRoleEventsFile {
		t.Fatalf("staged before the failure = %v", names)
	}
	member.logFile = t.TempDir() // a log that opens and cannot be read
	if _, failed, err := stageMemberPart(context.Background(), t.TempDir(), member, now.Add(-time.Hour), now, now); err == nil || failed != MemberRoleEventsFile {
		t.Fatalf("an unreadable log: failed = %q, err = %v", failed, err)
	}
}
