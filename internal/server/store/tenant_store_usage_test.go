package store

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/rollup"
	"gpuworks.ai/gpuworks/internal/server/uxrecord"
)

// Run with the tag that compiles the dynamic check in, as make test does:
//
//	CGO_ENABLED=0 go test -tags tenantguard -run 'TestTenantUsage|TestUsageBackfill' ./internal/server/store/

// usageRowsByTenant reads every hour (daily false) or day row as
// "tenant|key|deployment|source|requests|prompt", in key order (tests).
func usageRowsByTenant(t *testing.T, st *Store, daily bool) []string {
	t.Helper()
	table, first := "usage_hourly", "hour_ms"
	if daily {
		table, first = "usage_daily", "day"
	}
	var rows []string
	if err := st.DB().Raw(`SELECT tenant_id || '|' || api_key_id || '|' || deployment_id || '|' || source || '|' || requests || '|' || prompt_tokens FROM ` +
		table + ` ORDER BY tenant_id, ` + first + `, api_key_id, deployment_id, source`).Scan(&rows).Error; err != nil {
		t.Fatal(err)
	}
	return rows
}

// Two tenants' requests with the same hour, key id, account id, deployment
// id and source are two rows, never one sum (ADR 0099 decision 3): a key id
// a snapshot restore gave out again stays apart. Each tenant's day is rolled
// up from its own hours, each tenant reads only its own keys' usage, and
// retention and the row counts cover every tenant.
func TestTenantUsageNeverSumsTwoTenants(t *testing.T) {
	st := newTestStore(t)
	first, second := st.InTenant(DefaultTenantID), secondTenant(t, st)
	ctx := context.Background()
	h := func(day, hour int) int64 { return time.Date(2026, 10, day, hour, 0, 0, 0, time.UTC).UnixMilli() }
	same := func(tenant uint, hour int64) rollup.UsageKey {
		return rollup.UsageKey{HourMS: hour, TenantID: tenant, APIKeyID: 3, UserID: 1, DeploymentID: 17, Source: uxrecord.SourceAPI}
	}
	keyless := rollup.UsageKey{HourMS: h(22, 3), APIKeyID: 0, UserID: 0, DeploymentID: 17, Source: uxrecord.SourceAPI}
	delta := map[rollup.UsageKey]rollup.Usage{
		same(1, h(22, 3)): {Requests: 1, PromptTokens: 10},
		same(2, h(22, 3)): {Requests: 5, PromptTokens: 50},
		keyless:           {Requests: 1, PromptTokens: 1},
		same(2, h(23, 1)): {Requests: 7, PromptTokens: 70},
	}
	for range 2 {
		if err := st.AddUsage(ctx, delta); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"1|0|17|0|2|2", "1|3|17|0|2|20", "2|3|17|0|10|100", "2|3|17|0|14|140"}
	if got := usageRowsByTenant(t, st, false); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("hour rows = %v, want %v (a request without a key is the default tenant's)", got, want)
	}
	if err := st.RollupUsageDay(ctx, 20261022, time.UTC); err != nil {
		t.Fatal(err)
	}
	// Rolling a day up again replaces each tenant's rows, adding nothing.
	if err := st.RollupUsageDay(ctx, 20261022, time.UTC); err != nil {
		t.Fatal(err)
	}
	want = []string{"1|0|17|0|2|2", "1|3|17|0|2|20", "2|3|17|0|10|100"}
	if got := usageRowsByTenant(t, st, true); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("day rows = %v, want %v", got, want)
	}
	for _, c := range []struct {
		h     *TenantStore
		day   int64
		today int64
	}{{first, 2, 0}, {second, 10, 14}} {
		byKey, err := c.h.UsageByKey(ctx, 20261022, 20261023, h(23, 0), h(24, 0))
		if err != nil || len(byKey) != 1 || byKey[3].Requests != c.day+c.today {
			t.Fatalf("tenant %d's key usage = %+v (%v), want key 3 with %d requests", c.h.Tenant(), byKey, err, c.day+c.today)
		}
	}
	hourly, daily, err := st.UsageRowCounts(ctx)
	if err != nil || hourly != 4 || daily != 3 {
		t.Fatalf("row counts = %d %d (%v), want every tenant's 4 and 3", hourly, daily, err)
	}
	if n, err := st.RetainUsage(ctx, h(23, 0), 20261023); err != nil || n != 7 {
		t.Fatalf("retention deleted %d (%v), want every tenant's 3 hours and 3 days, and the rolled day", n, err)
	}
	if got := usageRowsByTenant(t, st, false); fmt.Sprint(got) != "[2|3|17|0|14|140]" {
		t.Fatalf("hour rows after retention = %v", got)
	}
}

// A tenant whose hours of a day are gone has its rows of that day replaced
// by none when the day is rolled up again, as before tenants; the other
// tenant's day is untouched.
func TestTenantUsageRollupReplacesOnlyEachTenantsDay(t *testing.T) {
	st := newTestStore(t)
	second := secondTenant(t, st)
	ctx := context.Background()
	hour := time.Date(2026, 10, 22, 3, 0, 0, 0, time.UTC).UnixMilli()
	if err := st.AddUsage(ctx, map[rollup.UsageKey]rollup.Usage{
		{HourMS: hour, TenantID: 1, APIKeyID: 3, DeploymentID: 17}: {Requests: 1},
		{HourMS: hour, TenantID: 2, APIKeyID: 4, DeploymentID: 18}: {Requests: 2},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.RollupUsageDay(ctx, 20261022, time.UTC); err != nil {
		t.Fatal(err)
	}
	if err := second.db().Where("tenant_id = ?", second.Tenant()).Where("hour_ms = ?", hour).Delete(&UsageHourly{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.RollupUsageDay(ctx, 20261022, time.UTC); err != nil {
		t.Fatal(err)
	}
	if got := usageRowsByTenant(t, st, true); fmt.Sprint(got) != "[1|3|17|0|1|0]" {
		t.Fatalf("day rows = %v, want only the default tenant's", got)
	}
}

// The history filled in from the request log, which keeps no tenant (ADR
// 0099 decision 5), takes each request's tenant from its deployment, a
// deleted one's from deleted_deployments, then from its key, and else is
// the default tenant's. A key that names its tenant keeps it, and one that
// ends up naming the same row as another is summed into it.
func TestUsageBackfillTakesTheDeploymentsTenant(t *testing.T) {
	st := newTestStore(t)
	second := secondTenant(t, st)
	ctx := context.Background()
	// Account 1, the owner the fixture gives a deployment, is the default
	// tenant's.
	if _, _, err := st.InTenant(DefaultTenantID).CreateExternalUser("dora", "acme", "corp:1"); err != nil {
		t.Fatal(err)
	}
	carol, _, err := second.CreateExternalUser("carol", "acme", "corp:9")
	if err != nil {
		t.Fatal(err)
	}
	mine, err := st.CreateDeployment(&Deployment{Name: "mine", ServedName: "mine", State: DeployStopped})
	if err != nil {
		t.Fatal(err)
	}
	theirs, err := second.CreateDeploymentWithRequirements(&Deployment{Name: "theirs", ServedName: "theirs", OwnerAccountID: carol.ID, State: DeployStopped}, nil)
	if err != nil {
		t.Fatal(err)
	}
	gone, err := second.CreateDeploymentWithRequirements(&Deployment{Name: "gone", ServedName: "gone", OwnerAccountID: carol.ID, State: DeployStopped}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteDeployment(gone.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := second.CreateAPIKey("theirs", carol.ID); err != nil {
		t.Fatal(err)
	}
	keys, err := second.ListAPIKeys()
	if err != nil || len(keys) != 1 {
		t.Fatalf("keys = %+v %v", keys, err)
	}
	theirKey := keys[0].ID
	hour := time.Date(2026, 10, 22, 3, 0, 0, 0, time.UTC).UnixMilli()
	row := func(tenant, key, dep uint) rollup.UsageKey {
		return rollup.UsageKey{HourMS: hour, TenantID: tenant, APIKeyID: key, DeploymentID: dep}
	}
	delta := map[rollup.UsageKey]rollup.Usage{
		row(0, 0, mine.ID):          {Requests: 1},
		row(0, theirKey, theirs.ID): {Requests: 2},
		row(2, theirKey, theirs.ID): {Requests: 3}, // the same row once resolved
		row(0, 0, gone.ID):          {Requests: 4},
		row(0, theirKey, 999):       {Requests: 5},
		row(0, 0, 998):              {Requests: 6},
	}
	if _, err := st.UsageRollupState(time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := st.AddUsageBackfill(ctx, delta, hour, false); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"1|0|998|0|6|0", fmt.Sprintf("1|0|%d|0|1|0", mine.ID),
		fmt.Sprintf("2|0|%d|0|4|0", gone.ID), fmt.Sprintf("2|%d|%d|0|5|0", theirKey, 999), fmt.Sprintf("2|%d|%d|0|5|0", theirKey, theirs.ID),
	}
	got := usageRowsByTenant(t, st, false)
	slices.Sort(got)
	slices.Sort(want)
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("filled rows = %v, want %v", got, want)
	}
	state, err := st.UsageRollupState(time.Now())
	if err != nil || state.BackfillThroughMS != hour || state.BackfillDone {
		t.Fatalf("state = %+v %v", state, err)
	}
}
