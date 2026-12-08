package app

import (
	"io"
	"log/slog"
	"testing"
	"time"
)

// experienceApp starts the experience environment's server on dir with its
// statistics start, and answers when its live statistics began.
func experienceApp(t *testing.T, dir string, since time.Time) time.Time {
	t.Helper()
	t.Setenv("GPUWORKS_MASTER_SECRET", "")
	a, err := New(Config{DataDir: dir, Addr: "127.0.0.1:0", AdminUser: "admin", AdminPassword: "gpuworks-test-password-2026",
		Experience: &ExperienceConsole{StatisticsSince: since}}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() {
		if err := a.Close(); err != nil {
			t.Error(err)
		}
	}()
	state, err := a.store.UsageRollupState(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return time.UnixMilli(state.LiveSinceMS)
}

// The experience environment's live statistics start a month back, so the
// history it seeds reads as the platform's own record. The start is handed
// to New, which creates the database on the backend the build serves: the
// environment used to create gpuworks.db as SQLite first, which a build
// with the cluster runtime refuses to start on (GWKS-654). A database that
// already exists keeps its start.
func TestTheExperienceStatisticsStartIsHandedToTheServer(t *testing.T) {
	dir := t.TempDir()
	since := time.Now().Add(-31 * 24 * time.Hour).Truncate(time.Millisecond)
	if got := experienceApp(t, dir, since); !got.Equal(since) {
		t.Fatalf("live statistics since %v, want %v", got, since)
	}
	if got := experienceApp(t, dir, since.Add(24*time.Hour)); !got.Equal(since) {
		t.Fatalf("a second start moved the live statistics to %v, want %v", got, since)
	}
}

// Every other server starts its live statistics when it first starts.
func TestAServerStartsItsStatisticsWhenItFirstStarts(t *testing.T) {
	before := time.Now().Truncate(time.Millisecond)
	got := experienceApp(t, t.TempDir(), time.Time{})
	if got.Before(before) || got.After(time.Now()) {
		t.Fatalf("live statistics since %v, want the start (after %v)", got, before)
	}
}
