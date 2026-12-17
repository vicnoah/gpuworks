package store

import (
	"context"
	"errors"
	"slices"
	"testing"

	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/sqliteutil"
)

// Run with the tag the server's tests take, as make test does:
//
//	CGO_ENABLED=0 go test -tags tenantguard -run TestRaiseIDSequences ./internal/server/store/

// The three tables the data files name are AUTOINCREMENT, so their sequence
// can be raised: the next id of each is above the floor, a table that never
// had a row gets its sequence row, a second raise to the same or a lower
// floor writes nothing, and a sequence already higher stays.
func TestRaiseIDSequencesGivesOutIDsAboveTheFloor(t *testing.T) {
	s := openFileBackedTestStore(t)
	ctx := context.Background()
	if raised, err := s.RaiseIDSequences(ctx, sqliteutil.NamedIDs{}); err != nil || len(raised) != 0 {
		t.Fatalf("no floor raised %v, %v", raised, err)
	}
	floor := sqliteutil.NamedIDs{Deployment: 25, APIKey: 12, User: 40}
	raised, err := s.RaiseIDSequences(ctx, floor)
	if err != nil || !slices.Equal(raised, []string{"deployments", "api_keys", "users"}) {
		t.Fatalf("raised %v, %v, want all three", raised, err)
	}
	if raised, err := s.RaiseIDSequences(ctx, floor); err != nil || len(raised) != 0 {
		t.Fatalf("the same floor again raised %v, %v", raised, err)
	}
	if raised, err := s.RaiseIDSequences(ctx, sqliteutil.NamedIDs{Deployment: 3, APIKey: 1, User: 1}); err != nil || len(raised) != 0 {
		t.Fatalf("a lower floor raised %v, %v", raised, err)
	}

	user, err := s.InTenant(DefaultTenantID).CreateLocalUser("ids-floor", "", "a-long-enough-password-2026")
	if err != nil {
		t.Fatal(err)
	}
	dep, err := s.CreateDeployment(&Deployment{Name: "after-floor", ServedName: "after-floor"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.InTenant(DefaultTenantID).CreateAPIKey("after-floor", user.ID); err != nil {
		t.Fatal(err)
	}
	keys, err := s.InTenant(DefaultTenantID).ListAPIKeys()
	if err != nil || len(keys) == 0 {
		t.Fatalf("keys %v, %v", keys, err)
	}
	if dep.ID != 26 || keys[len(keys)-1].ID != 13 || user.ID != 41 {
		t.Fatalf("next ids deployment %d, key %d, account %d; want 26, 13, 41", dep.ID, keys[len(keys)-1].ID, user.ID)
	}
	if raised, err := s.RaiseIDSequences(ctx, floor); err != nil || len(raised) != 0 {
		t.Fatalf("a floor below the sequences raised %v, %v", raised, err)
	}
}

// The raise is one transaction: a failure on one table leaves every
// sequence where it was, and the error is the caller's.
func TestRaiseIDSequencesIsOneTransaction(t *testing.T) {
	s := openFileBackedTestStore(t)
	ctx := context.Background()
	injected := errors.New("injected sequence write failure")
	if err := s.db.Callback().Raw().Before("gorm:raw").Register("fail_api_keys_sequence", func(db *gorm.DB) {
		if slices.Contains(db.Statement.Vars, any("api_keys")) {
			_ = db.AddError(injected)
		}
	}); err != nil {
		t.Fatal(err)
	}
	_, err := s.RaiseIDSequences(ctx, sqliteutil.NamedIDs{Deployment: 25, APIKey: 12})
	if !errors.Is(err, injected) {
		t.Fatalf("a failed raise = %v, want the injected failure", err)
	}
	if err := s.db.Callback().Raw().Remove("fail_api_keys_sequence"); err != nil {
		t.Fatal(err)
	}
	var seq []int64
	if err := s.db.Raw(`SELECT seq FROM sqlite_sequence WHERE name = 'deployments'`).Scan(&seq).Error; err != nil {
		t.Fatal(err)
	}
	if len(seq) != 0 && seq[0] >= 25 {
		t.Fatalf("the deployments sequence is %v after a failed raise, want it unchanged", seq)
	}
}

// A table whose ids no AUTOINCREMENT sequence gives out cannot be raised,
// so the raise refuses it instead of passing over it.
func TestRaiseIDSequencesRefusesATableWithoutASequence(t *testing.T) {
	s := newTestStore(t)
	t.Cleanup(func() { _ = s.Close() })
	if err := s.db.Exec(`CREATE TABLE plain_ids (id INTEGER PRIMARY KEY, name TEXT)`).Error; err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"plain_ids", "no_such_table"} {
		if err := checkSequenced(s.db, table); !errors.Is(err, ErrIDNotSequenced) {
			t.Errorf("%s = %v, want ErrIDNotSequenced", table, err)
		}
	}
	for _, q := range idSequences {
		if err := checkSequenced(s.db, q.table); err != nil {
			t.Errorf("%s: %v", q.table, err)
		}
	}
	if len(idSequences) != 3 {
		t.Fatalf("%d sequenced tables, want deployments, api_keys and users", len(idSequences))
	}
}
