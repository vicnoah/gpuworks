//go:build linux && dqlite && hamatrix

package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// debugSessionState is the part of GET /api/v1/diagnostics/debug-session the
// row reads.
type debugSessionState struct {
	Session *struct {
		ID    string `json:"id"`
		Open  bool   `json:"open"`
		Ended string `json:"ended"`
	} `json:"session"`
}

// debugSessionAcrossTheEvent is T1: a debug session is held by the leader's
// debug_session term (ADR 0109, the handover table: Forgets). Just before
// the event a session the leader opened is open; it records the leader's
// server log only (no deployment or node in its scope, so nothing on the
// agents). What the row requires depends on whether the term the session
// was opened in ended (termEnded, as K1):
//   - ended: within two minutes the debug session status, read through any
//     live member, is that session, closed, ended leader_change (written by
//     the old term within its final-write limit, or by the next term's sweep
//     of the sessions left recorded open when the old one could not); and
//     nothing goes on collecting on the old leader: its copy of the session's
//     manifest says so when its process outlived the term, and the session's
//     server log there does not grow while requests reach that member;
//   - not ended (E15): the session is still open.
//
// The check, or the event's cleanup, stops a session left open.
func (c *handoverCluster) debugSessionAcrossTheEvent(t *testing.T) func(t *testing.T) error {
	t.Helper()
	leader := c.leadership(t, nil, time.Minute)
	status := func() (debugSessionState, error) {
		var got debugSessionState
		err := c.try(http.MethodGet, "/api/v1/diagnostics/debug-session", nil, http.StatusOK, &got)
		return got, err
	}
	stop := func(t *testing.T) {
		if got, err := status(); err == nil && got.Session != nil && got.Session.Open {
			if err := c.retrySetup(t.Logf, http.MethodDelete, "/api/v1/diagnostics/debug-session", nil, http.StatusOK, nil, time.Minute); err != nil {
				t.Logf("T1: stop the debug session %s: %v", got.Session.ID, err)
			}
		}
	}
	// A session an earlier event left open would refuse this one.
	stop(t)
	var opened debugSessionState
	sent := time.Now()
	body := map[string]any{"duration_seconds": 3600, "max_bytes": 256 << 20}
	if err := c.tryOn(leader, http.MethodPost, "/api/v1/diagnostics/debug-session", body, http.StatusCreated, &opened); err != nil || opened.Session == nil || !opened.Session.Open {
		t.Fatalf("T1: open a debug session on %s: %v (%+v)", leader.name, err, opened.Session)
	}
	id := opened.Session.ID
	t.Cleanup(func() { stop(t) })
	dir := filepath.Join(leader.data, "diagnostics", "debug", id)
	c.arm("T1", func() (string, error) {
		got, err := status()
		switch {
		case err != nil:
			return "", fmt.Errorf("read the debug session %s: %w", id, err)
		case got.Session == nil || got.Session.ID != id || !got.Session.Open:
			return "", fmt.Errorf("the debug session %s is not the open one: %+v", id, got.Session)
		}
		return fmt.Sprintf("the debug session %s opened on %s is open", id, leader.name), nil
	})
	termEnded := func() bool {
		return leader.recordedSince(termStop, sent) > 0 || leader.began.After(sent) || !leader.running()
	}
	return func(t *testing.T) error {
		defer stop(t)
		if !termEnded() {
			got, err := status()
			switch {
			case err != nil:
				return fmt.Errorf("the term %s led when the session opened has not ended; read the session: %w", leader.name, err)
			case got.Session == nil || got.Session.ID != id || !got.Session.Open:
				return fmt.Errorf("the term %s led when the session %s opened has not ended, and the session is not open: %+v", leader.name, id, got.Session)
			}
			t.Logf("T1: the term %s led has not ended; the debug session %s is open", leader.name, id)
			return nil
		}
		var last debugSessionState
		var lastErr error
		for deadline := time.Now().Add(2 * time.Minute); ; time.Sleep(2 * time.Second) {
			last, lastErr = status()
			if lastErr == nil && last.Session != nil && last.Session.ID == id && !last.Session.Open && last.Session.Ended == "leader_change" {
				break
			}
			if time.Now().After(deadline) {
				return fmt.Errorf("the term %s led when the debug session %s opened ended, and the session is not shown ended by the leader change within 2m: %+v (%v)", leader.name, id, last.Session, lastErr)
			}
		}
		if leader.running() && !leader.began.After(sent) {
			// The old leader's process outlived its term: it ended the
			// session itself.
			raw, err := os.ReadFile(filepath.Join(dir, "session.json"))
			if err != nil {
				return fmt.Errorf("read the debug session %s's manifest on %s: %w", id, leader.name, err)
			}
			var manifest struct {
				Open  bool   `json:"open"`
				Ended string `json:"ended"`
			}
			if err := json.Unmarshal(raw, &manifest); err != nil || manifest.Open || manifest.Ended != "leader_change" {
				return fmt.Errorf("the debug session %s's manifest on %s, whose process outlived its term, is %s (%v)", id, leader.name, raw, err)
			}
		}
		size := func() (int64, error) {
			st, err := os.Stat(filepath.Join(dir, "server.log"))
			if errors.Is(err, fs.ErrNotExist) {
				return 0, nil
			}
			if err != nil {
				return 0, err
			}
			return st.Size(), nil
		}
		before, err := size()
		if err != nil {
			return err
		}
		// Requests reaching the old leader log there; a collection still
		// running would take them in.
		for range 5 {
			if leader.running() {
				_ = c.tryOn(leader, http.MethodGet, "/api/v1/diagnostics/debug-session", nil, http.StatusOK, nil)
			}
			time.Sleep(time.Second)
		}
		after, err := size()
		if err != nil {
			return err
		}
		if after != before {
			return fmt.Errorf("the debug session %s's server log on %s grew from %d to %d bytes after the session ended", id, leader.name, before, after)
		}
		t.Logf("T1: the term %s led ended; the debug session %s is shown ended by the leader change and collects nothing on %s (%d bytes)", leader.name, id, leader.name, after)
		return nil
	}
}
