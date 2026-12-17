package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"gorm.io/gorm"
)

// Run with the tag the server's tests take, as make test does:
//
//	CGO_ENABLED=0 go test -tags tenantguard -run 'TestTenantPage|TestRenameTenant' ./internal/server/store/

// The page is the tenants in creation order, the default tenant first, with
// their count; a page past the end is empty with the count still there,
// and a size outside 1..MaxTenantReadBatch is refused. It reads in
// primary-key order: no sort in a temporary B-tree.
func TestTenantPageReadsTenantsInCreationOrder(t *testing.T) {
	s := newTestStore(t)
	t.Cleanup(func() { _ = s.Close() })
	ctx := context.Background()
	for _, slug := range []string{"acme", "beta", "gamma"} {
		if _, err := s.CreateTenant(ctx, NewTenant{Slug: slug, Name: strings.ToUpper(slug)}, noLimit); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := s.CountTenants(ctx); err != nil || n != 4 {
		t.Fatalf("CountTenants = %d, %v, want 4", n, err)
	}
	page := func(offset, limit int) string {
		t.Helper()
		rows, total, err := s.TenantPage(ctx, offset, limit)
		if err != nil {
			t.Fatal(err)
		}
		var slugs []string
		for _, r := range rows {
			slugs = append(slugs, fmt.Sprintf("%d:%s", r.ID, r.Slug))
		}
		return fmt.Sprintf("%v of %d", slugs, total)
	}
	if got := page(0, 2); got != "[1:default 2:acme] of 4" {
		t.Fatalf("first page = %s", got)
	}
	if got := page(2, 2); got != "[3:beta 4:gamma] of 4" {
		t.Fatalf("second page = %s", got)
	}
	if got := page(4, 2); got != "[] of 4" {
		t.Fatalf("a page past the end = %s", got)
	}
	for _, limit := range []int{0, MaxTenantReadBatch + 1} {
		if _, _, err := s.TenantPage(ctx, 0, limit); !errors.Is(err, ErrTenantReadBatch) {
			t.Errorf("a page of %d = %v, want ErrTenantReadBatch", limit, err)
		}
	}
	if plan := queryPlan(t, s.DB(), tenantPageSQL, []any{50, 0}); strings.Contains(plan, "TEMP B-TREE") {
		t.Fatalf("the page sorts: %s", plan)
	}
}

// A rename changes the name alone, trimmed; the slug stays. The same name
// writes nothing; an invalid name and a missing tenant are refused, and a
// failed write leaves the name as it was.
func TestRenameTenantChangesOnlyTheName(t *testing.T) {
	s := newTestStore(t)
	t.Cleanup(func() { _ = s.Close() })
	ctx := context.Background()
	created, err := s.CreateTenant(ctx, NewTenant{Slug: "acme", Name: "Acme"}, noLimit)
	if err != nil {
		t.Fatal(err)
	}
	id := created.Tenant.ID
	got, err := s.RenameTenant(ctx, id, "  Acme Labs ")
	if err != nil || got.Name != "Acme Labs" || got.Slug != "acme" || got.ID != id {
		t.Fatalf("rename = %+v, %v", got, err)
	}
	if read, err := s.TenantByID(ctx, id); err != nil || read.Name != "Acme Labs" || read.Slug != "acme" {
		t.Fatalf("after the rename the tenant reads %+v, %v", read, err)
	}

	updates := 0
	if err := s.db.Callback().Update().Before("gorm:update").Register("count_tenant_updates", func(db *gorm.DB) { updates++ }); err != nil {
		t.Fatal(err)
	}
	if got, err := s.RenameTenant(ctx, id, "Acme Labs"); err != nil || got.Name != "Acme Labs" || updates != 0 {
		t.Fatalf("the same name = %+v, %v, %d updates", got, err, updates)
	}
	if err := s.db.Callback().Update().Remove("count_tenant_updates"); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"", "   ", "bad\x00name", strings.Repeat("x", MaxTenantName+1)} {
		if _, err := s.RenameTenant(ctx, id, name); !errors.Is(err, ErrTenantNameInvalid) {
			t.Errorf("rename to %q = %v, want ErrTenantNameInvalid", name, err)
		}
	}
	if _, err := s.RenameTenant(ctx, id+100, "Nobody"); !errors.Is(err, ErrTenantNotFound) {
		t.Fatalf("a missing tenant = %v, want ErrTenantNotFound", err)
	}

	injected := errors.New("injected update failure")
	if err := s.db.Callback().Update().Before("gorm:update").Register("fail_tenant_update", func(db *gorm.DB) { _ = db.AddError(injected) }); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RenameTenant(ctx, id, "Never"); !errors.Is(err, injected) {
		t.Fatalf("a failed write = %v", err)
	}
	if err := s.db.Callback().Update().Remove("fail_tenant_update"); err != nil {
		t.Fatal(err)
	}
	if read, err := s.TenantByID(ctx, id); err != nil || read.Name != "Acme Labs" {
		t.Fatalf("after a failed rename the tenant reads %+v, %v", read, err)
	}
}
