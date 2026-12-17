package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// Run with the tag the server's tests take, as make test does:
//
//	CGO_ENABLED=0 go test -tags tenantguard -run 'TestTenantDirectory|TestTenantBy' ./internal/server/store/

// The directory pages every tenant in creation order, the default tenant
// first, with what names each one; a page's cursor neither repeats nor
// skips a tenant, even one created between pages, and a bad limit fails.
func TestTenantDirectoryPagesEveryTenantInCreationOrder(t *testing.T) {
	st := newTestStore(t)
	created := time.Date(2026, 12, 10, 1, 2, 3, 0, time.UTC)
	for _, tn := range []Tenant{{ID: 2, Slug: "beta", Name: "Beta", CreatedAt: created}, {ID: 3, Slug: "gamma", Name: "Gamma", CreatedAt: created}} {
		if err := st.DB().Create(&tn).Error; err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	first, err := st.TenantDirectory(ctx, 0, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Tenants) != 2 || first.Tenants[0].ID != DefaultTenantID || first.Tenants[1].Slug != "beta" || first.Next != 2 {
		t.Fatalf("first page = %+v, want the default tenant and beta, then cursor 2", first)
	}
	if got := first.Tenants[1]; got.Name != "Beta" || !got.CreatedAt.Equal(created) {
		t.Fatalf("beta = %+v", got)
	}
	// Tenants created between pages come after the cursor: none shifts or
	// repeats, and a full page with more behind it names the next cursor.
	for _, tn := range []Tenant{{ID: 4, Slug: "delta", Name: "Delta", CreatedAt: created}, {ID: 5, Slug: "epsilon", Name: "Epsilon", CreatedAt: created}} {
		if err := st.DB().Create(&tn).Error; err != nil {
			t.Fatal(err)
		}
	}
	rest, err := st.TenantDirectory(ctx, first.Next, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(rest.Tenants) != 2 || rest.Tenants[0].Slug != "gamma" || rest.Tenants[1].Slug != "delta" || rest.Next != 4 {
		t.Fatalf("second page = %+v, want gamma and delta, then cursor 4", rest)
	}
	last, err := st.TenantDirectory(ctx, rest.Next, 2)
	if err != nil || len(last.Tenants) != 1 || last.Tenants[0].Slug != "epsilon" || last.Next != 0 {
		t.Fatalf("last page = %+v, %v; want epsilon and no cursor", last, err)
	}
	past, err := st.TenantDirectory(ctx, last.Tenants[0].ID, 2)
	if err != nil || len(past.Tenants) != 0 || past.Tenants == nil || past.Next != 0 {
		t.Fatalf("past the end = %#v, %v; want an empty page and no cursor", past, err)
	}
	for _, limit := range []int{0, MaxTenantReadBatch + 1} {
		if _, err := st.TenantDirectory(ctx, 0, limit); !errors.Is(err, ErrTenantReadBatch) {
			t.Fatalf("limit %d = %v, want ErrTenantReadBatch", limit, err)
		}
	}
}

// A tenant is found by its slug; an unknown slug is ErrTenantNotFound, and
// a read that fails is that failure, not a missing tenant.
func TestTenantBySlugFindsOneTenant(t *testing.T) {
	st := newTestStore(t)
	if err := st.DB().Create(&Tenant{ID: 2, Slug: "beta", Name: "Beta"}).Error; err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	got, err := st.TenantBySlug(ctx, "beta")
	if err != nil || got.ID != 2 || got.Name != "Beta" {
		t.Fatalf("beta = %+v, %v", got, err)
	}
	if _, err := st.TenantBySlug(ctx, "nobody"); !errors.Is(err, ErrTenantNotFound) {
		t.Fatalf("an unknown slug = %v, want ErrTenantNotFound", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := st.TenantBySlug(cancelled, "beta"); err == nil || errors.Is(err, ErrTenantNotFound) {
		t.Fatalf("a failed read = %v, want the failure", err)
	}
}

// A tenant is found by its id; an unknown id is ErrTenantNotFound, and a
// read that fails is that failure, not a missing tenant.
func TestTenantByIDFindsOneTenant(t *testing.T) {
	st := newTestStore(t)
	if err := st.DB().Create(&Tenant{ID: 2, Slug: "beta", Name: "Beta"}).Error; err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for id, want := range map[TenantID]string{DefaultTenantID: "default", 2: "beta"} {
		got, err := st.TenantByID(ctx, id)
		if err != nil || got.ID != id || got.Slug != want {
			t.Fatalf("tenant %d = %+v, %v; want %s", id, got, err, want)
		}
	}
	if _, err := st.TenantByID(ctx, 3); !errors.Is(err, ErrTenantNotFound) {
		t.Fatalf("an unknown id = %v, want ErrTenantNotFound", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := st.TenantByID(cancelled, 2); err == nil || errors.Is(err, ErrTenantNotFound) {
		t.Fatalf("a failed read = %v, want the failure", err)
	}
}

// The reads use the primary key or the slug's unique index: no scan of the
// tenants table and no sort.
func TestTenantDirectoryReadsUseTheirIndexes(t *testing.T) {
	st := newTestStore(t)
	for _, c := range []struct {
		query string
		args  []any
	}{
		{tenantDirectorySQL, []any{0, 3}},
		{tenantBySlugSQL, []any{"beta"}},
		{tenantByIDSQL, []any{2}},
	} {
		plan := queryPlan(t, st.DB(), c.query, c.args)
		if strings.Contains(plan, "SCAN tenants") || strings.Contains(plan, "TEMP B-TREE") {
			t.Fatalf("plan of %s = %s", c.query, plan)
		}
	}
}
