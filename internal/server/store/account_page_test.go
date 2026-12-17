package store

import (
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/bus"
)

// Run with the tag the server's tests take, as make test does:
//
//	CGO_ENABLED=0 go test -tags tenantguard -run 'TestUserPage' ./internal/server/store/

// pagedStore is a store on a database file, so its reads go through the
// read pool of their own (Store.reader) and not the writer's handle, as an
// in-memory store's do.
func pagedStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "accounts.db"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if st.readDB == nil || st.reader() == st.DB() {
		t.Fatal("the store reads through the writer's handle")
	}
	return st
}

// A page holds the tenant's accounts in id order and no other tenant's,
// with the tenant's total; a page past the end is empty with the same
// total, and a read that fails is that failure.
func TestUserPageReadsOnePageOfTheTenant(t *testing.T) {
	st := pagedStore(t)
	if _, _, _, err := st.EnsureAdmin("admin", "gpuworks-test-password-2026"); err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Create(&Tenant{ID: 2, Slug: "second", Name: "Second"}).Error; err != nil {
		t.Fatal(err)
	}
	// Interleave the tenants' ids so a page that ignored the tenant shows.
	var second []uint
	for i, name := range []string{"a", "b", "c", "d", "e"} {
		for _, tenant := range []TenantID{DefaultTenantID, 2} {
			u := User{TenantID: tenant, Username: name + strconv.Itoa(i), Role: memberRole}
			if err := st.DB().Create(&u).Error; err != nil {
				t.Fatal(err)
			}
			if tenant == 2 {
				second = append(second, u.ID)
			}
		}
	}
	tenant := st.InTenant(2)
	for _, c := range []struct {
		offset, limit int
		want          []uint
	}{
		{0, 2, second[:2]},
		{2, 2, second[2:4]},
		{4, 2, second[4:]},
		{5, 2, nil},
		{99, 2, nil},
		{0, 50, second},
	} {
		rows, total, err := tenant.UserPage(c.offset, c.limit)
		if err != nil || total != int64(len(second)) || rows == nil {
			t.Fatalf("page at %d of %d = %v, %d, %v", c.offset, c.limit, rows, total, err)
		}
		var got []uint
		for _, u := range rows {
			if u.TenantID != 2 {
				t.Fatalf("page at %d holds %s of tenant %d", c.offset, u.Username, u.TenantID)
			}
			got = append(got, u.ID)
		}
		if !slices.Equal(got, c.want) {
			t.Fatalf("page at %d of %d = %v, want %v", c.offset, c.limit, got, c.want)
		}
	}
	if rows, total, err := st.InTenant(DefaultTenantID).UserPage(0, 50); err != nil || total != 6 || len(rows) != 6 || rows[0].ID != 1 {
		t.Fatalf("the default tenant's page = %d rows of %d, %v", len(rows), total, err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := tenant.UserPage(0, 2); err == nil {
		t.Fatal("a page from a closed store answered no error")
	}
}

// Both reads of a page go over the tenant's index of users: neither scans
// the table nor sorts it in a temporary B-tree.
func TestUserPageReadsOverTheTenantsIndex(t *testing.T) {
	st := pagedStore(t)
	if err := st.DB().Create(&Tenant{ID: 2, Slug: "second", Name: "Second"}).Error; err != nil {
		t.Fatal(err)
	}
	plans := executedPlans(t, st.reader(), func() {
		if _, _, err := st.InTenant(2).UserPage(0, 10); err != nil {
			t.Fatal(err)
		}
	})
	// The count runs; the page read is skipped on an empty tenant, so ask a
	// tenant with an account too.
	if err := st.DB().Create(&User{TenantID: 2, Username: "worker", Role: memberRole}).Error; err != nil {
		t.Fatal(err)
	}
	plans = append(plans, executedPlans(t, st.reader(), func() {
		if _, _, err := st.InTenant(2).UserPage(0, 10); err != nil {
			t.Fatal(err)
		}
	})...)
	if len(plans) != 3 {
		t.Fatalf("ran %d reads, want the count, the count and the page: %+v", len(plans), plans)
	}
	for _, p := range plans {
		if p.scans("users") || !p.uses("idx_users_tenant") {
			t.Errorf("%s: plan %v, want a search over idx_users_tenant", p.SQL, p.Plan)
		}
		for _, row := range p.Plan {
			if strings.Contains(row, "TEMP B-TREE") {
				t.Errorf("%s: plan %v sorts in a temporary B-tree", p.SQL, p.Plan)
			}
		}
	}
}
