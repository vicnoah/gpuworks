package analytics

import (
	"context"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/rollup"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/server/uxrecord"
)

// Run with the tag the tests take, as make test does:
//
//	CGO_ENABLED=0 go test -tags tenantguard -run 'TestKeyUsageIsTheCallersTenant' ./internal/server/analytics/

// The API keys' usage answers for one tenant (ADR 0099 decision 6): a
// tenant sees its own keys with only its own usage, never another tenant's
// keys, and never another tenant's rows under a key id they share (as after
// a snapshot restore gave an id out again, ADR 0099 decision 3).
func TestKeyUsageIsTheCallersTenant(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	if err := f.st.DB().Create(&store.Tenant{ID: 2, Slug: "second", Name: "Second"}).Error; err != nil {
		t.Fatal(err)
	}
	second := f.st.InTenant(2)
	carol, _, err := second.CreateExternalUser("carol", "acme", "corp:9")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := second.CreateAPIKey("theirs", carol.ID); err != nil {
		t.Fatal(err)
	}
	theirKeys, err := second.ListAPIKeys()
	if err != nil || len(theirKeys) != 1 {
		t.Fatalf("tenant 2's keys = %+v %v", theirKeys, err)
	}
	theirs := theirKeys[0]
	row := func(tenant, key uint) rollup.UsageKey {
		return rollup.UsageKey{HourMS: f.at(22, 9), TenantID: tenant, APIKeyID: key, UserID: 1, DeploymentID: f.dep, Source: uxrecord.SourceAPI}
	}
	if err := f.st.AddUsage(ctx, map[rollup.UsageKey]rollup.Usage{
		row(1, f.key):     {Requests: 1, PromptTokens: 10},
		row(2, theirs.ID): {Requests: 20, PromptTokens: 200},
		row(2, f.key):     {Requests: 300, PromptTokens: 3000},
	}); err != nil {
		t.Fatal(err)
	}
	mine, err := f.svc.KeyUsage(ctx, store.DefaultTenantID)
	if err != nil || len(mine.Items) != 1 || mine.Items[0].Prefix == theirs.Prefix || mine.Items[0].Today.Requests != 1 || mine.Items[0].Last7Days.Requests != 1 {
		t.Fatalf("the default tenant's key usage = %+v %v, want its one key with its one request", mine, err)
	}
	other, err := f.svc.KeyUsage(ctx, 2)
	if err != nil || len(other.Items) != 1 || other.Items[0].Prefix != theirs.Prefix || other.Items[0].Today.Requests != 20 || other.Items[0].Last7Days.Requests != 20 {
		t.Fatalf("tenant 2's key usage = %+v %v, want its one key with its 20 requests", other, err)
	}
}
