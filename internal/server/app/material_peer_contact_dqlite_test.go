//go:build linux && dqlite

package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
)

// The contact check the carry-over of an unanswered renewal depends on, on
// three real voters: it asks the peers of the confirmed member list on their
// enrollment listeners with this member's mTLS identity. A peer whose
// listener drops the connection does not answer; a check without a majority
// says in the log why, for each peer, and a check that could not ask says
// what it lacked.
func TestNativePeersAnswerOverMemberTLS(t *testing.T) {
	f := newCandidateGrantFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	// The proof confirms the member list the check reads.
	if ready, _, err := f.prove(ctx); !ready || err != nil {
		t.Fatalf("first proof: ready=%t err=%v", ready, err)
	}
	var mu sync.Mutex
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&lockedWriter{mu: &mu, w: &logs}, nil))
	identity := func() (*enrollmentBundle, error) { return f.bundles[0], nil }
	check := func(t *testing.T, load func() (*enrollmentBundle, error), want bool) string {
		t.Helper()
		mu.Lock()
		logs.Reset()
		mu.Unlock()
		checkCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		if got := peersAnswerFor(checkCtx, f.stores[0], load, log.Warn); got != want {
			mu.Lock()
			defer mu.Unlock()
			t.Fatalf("peersAnswerFor = %t, want %t; log:\n%s", got, want, logs.String())
		}
		mu.Lock()
		defer mu.Unlock()
		return logs.String()
	}
	member := func(i int) string { return fmt.Sprintf("member %d at ", f.databases[i].ID) }

	t.Run("every peer answers", func(t *testing.T) {
		before := [2]int64{f.asked[1].Load(), f.asked[2].Load()}
		if out := check(t, identity, true); out != "" {
			t.Fatalf("a check that found a majority logged:\n%s", out)
		}
		if f.asked[1].Load() == before[0] || f.asked[2].Load() == before[1] {
			t.Fatal("the check did not ask both peers on their listeners")
		}
	})
	t.Run("one peer drops the connection", func(t *testing.T) {
		f.down[1].Store(true)
		defer f.down[1].Store(false)
		before := f.asked[1].Load()
		if out := check(t, identity, true); out != "" {
			t.Fatalf("a check that found a majority logged:\n%s", out)
		}
		if f.asked[1].Load() == before {
			t.Fatal("the dropped peer was not asked")
		}
	})
	t.Run("both peers drop the connection", func(t *testing.T) {
		f.down[1].Store(true)
		f.down[2].Store(true)
		defer f.down[1].Store(false)
		defer f.down[2].Store(false)
		out := check(t, identity, false)
		for _, want := range []string{"reason=peers_silent", "members=3", member(1), member(2)} {
			if !strings.Contains(out, want) {
				t.Fatalf("log lacks %q:\n%s", want, out)
			}
		}
		if strings.Contains(out, member(0)) {
			t.Fatalf("the check asked this member itself:\n%s", out)
		}
	})
	t.Run("no member certificate", func(t *testing.T) {
		bare := func() (*enrollmentBundle, error) { return &enrollmentBundle{info: f.bundles[0].info}, nil }
		out := check(t, bare, false)
		for _, want := range []string{"reason=peers_silent", member(1), member(2), "client: material peer requires local member identity"} {
			if !strings.Contains(out, want) {
				t.Fatalf("log lacks %q:\n%s", want, out)
			}
		}
	})
	t.Run("identity unreadable", func(t *testing.T) {
		broken := func() (*enrollmentBundle, error) { return nil, errors.New("enrollment bundle missing") }
		out := check(t, broken, false)
		for _, want := range []string{"reason=enrollment_identity_unavailable", "enrollment bundle missing"} {
			if !strings.Contains(out, want) {
				t.Fatalf("log lacks %q:\n%s", want, out)
			}
		}
	})
	t.Run("member list unconfirmed", func(t *testing.T) {
		f.stores[0].ForgetConfirmedClusterMembership()
		before := [2]int64{f.asked[1].Load(), f.asked[2].Load()}
		out := check(t, identity, false)
		if !strings.Contains(out, "reason=membership_unconfirmed") {
			t.Fatalf("log lacks the reason:\n%s", out)
		}
		if f.asked[1].Load() != before[0] || f.asked[2].Load() != before[1] {
			t.Fatal("the check asked peers without a confirmed member list")
		}
	})
}

// lockedWriter serializes the log writes of the check's parallel asks.
type lockedWriter struct {
	mu *sync.Mutex
	w  *bytes.Buffer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}
