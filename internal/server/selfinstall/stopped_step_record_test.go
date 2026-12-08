package selfinstall

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A power loss can leave the pending-install record under its name but with
// none (or only part) of its content (GWKS-730). Such a record is not "no
// record": an earlier run may already have replaced the binary and changed
// the database, so a rerun refuses, names the snapshots in backups/ the way
// back is among, and takes no snapshot in their place.
func TestInstallRerunWithAnUnreadableRecordNamesTheSnapshotCandidates(t *testing.T) {
	for _, tc := range []struct{ name, content string }{
		{"empty", ""},
		{"torn", `{"snapshot":"/opt/gpuworks/backups/v1.0.0-2026`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, req, _, first := failedFirstRun(t, false)
			older := filepath.Join(h.layout.BackupsDir, "v0.9.0-20250101T000000Z.tar.gz")
			writeFile(t, older, "an older upgrade's snapshot", 0o600)
			record := filepath.Join(h.layout.DataDir, pendingInstallName)
			writeFile(t, record, tc.content, 0o600)
			stopsBefore := countExecuted(h, "systemctl stop")

			_, err := h.installer.Install(context.Background(), req)

			var unreadable *UnreadableRecordError
			if !errors.As(err, &unreadable) {
				t.Fatalf("err = %v, want an *UnreadableRecordError", err)
			}
			if unreadable.Path != record || !slices.Equal(unreadable.Snapshots, []string{first, older}) {
				t.Fatalf("record %s, candidates %v; want %s, [%s %s]", unreadable.Path, unreadable.Snapshots, record, first, older)
			}
			msg := err.Error()
			for _, want := range []string{record, "cannot be read", first + ", " + older + ", most likely the first", "this run changed nothing"} {
				if !strings.Contains(msg, want) {
					t.Fatalf("err = %v, want it to say %q", msg, want)
				}
			}
			if strings.Contains(msg, "cold backup") {
				t.Fatalf("err = %v names the cold backup while backups/ holds snapshots", msg)
			}
			backups, _ := filepath.Glob(filepath.Join(h.layout.BackupsDir, "*.tar.gz"))
			if len(backups) != 2 {
				t.Fatalf("snapshots = %v, want no new one", backups)
			}
			if got := countExecuted(h, "systemctl stop"); got != stopsBefore {
				t.Fatalf("the rerun stopped the service %d more times", got-stopsBefore)
			}
			if readFile(t, record) != tc.content {
				t.Fatal("the unreadable record was rewritten or removed")
			}
		})
	}
}

// The refusal QA saw: the rerun's step refuses (a conversion cut off half
// way) before anything is stopped, and its "this run changed nothing" names
// the candidates too.
func TestInstallRefusalOnARerunWithAnEmptyRecordNamesTheSnapshotCandidates(t *testing.T) {
	h, req, step, first := failedFirstRun(t, false)
	step.failApp = nil
	step.failChk = errors.New("a conversion was cut off; see recovery.txt")
	writeFile(t, filepath.Join(h.layout.DataDir, pendingInstallName), "", 0o600)

	_, err := h.installer.Install(context.Background(), req)
	if err == nil || !strings.Contains(err.Error(), "recovery.txt") || !strings.Contains(err.Error(), "cannot be read") ||
		!strings.Contains(err.Error(), first) || !strings.Contains(err.Error(), "this run changed nothing") {
		t.Fatalf("err = %v", err)
	}
}

// With no snapshot in backups/ the unreadable record still refuses, and the
// way back it names is the cold backup.
func TestPendingWayBackOfAnUnreadableRecordWithoutSnapshots(t *testing.T) {
	h := newHarness(t, t.TempDir())
	writeFile(t, filepath.Join(h.layout.DataDir, pendingInstallName), "", 0o600)

	_, way, unreadable := h.installer.pendingWayBack()
	if way != wayUnreadable || unreadable == nil || len(unreadable.Snapshots) != 0 ||
		!strings.Contains(unreadable.Error(), "cold backup") {
		t.Fatalf("way = %v, err = %v", way, unreadable)
	}
	if err := os.Remove(filepath.Join(h.layout.DataDir, pendingInstallName)); err != nil {
		t.Fatal(err)
	}
	if _, way, unreadable := h.installer.pendingWayBack(); way != wayNone || unreadable != nil {
		t.Fatalf("no record: way = %v, err = %v", way, unreadable)
	}
}

func countExecuted(h *harness, contains string) int {
	n := 0
	for _, cmd := range h.run.executed() {
		if strings.Contains(cmd, contains) {
			n++
		}
	}
	return n
}
