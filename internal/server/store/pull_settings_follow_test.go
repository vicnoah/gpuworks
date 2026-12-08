package store

import (
	"slices"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/nodelabel"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

// Two stores over one database stand for two members of a control plane
// cluster: a pull source rule, a sync group or a proxy entry written through
// one reaches the other's cache within its max age (pullSettingsMaxAge,
// shortened here), although nothing
// tells the other it changed. Before, the other kept what it had read until
// it restarted.
func TestPullSettingsWrittenThroughAnotherMemberAreSeenWithinTheirMaxAge(t *testing.T) {
	dsn := memdb.DSN(t, "pull-follow")
	writer, err := Open(dsn, bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Close() })
	follower, err := Open(dsn, bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = follower.Close() })
	follower.pullCache.maxAge = 200 * time.Millisecond

	// The follower has read (and cached) the empty lists.
	if rules, err := follower.PullSourceRules(); err != nil || len(rules) != 0 {
		t.Fatalf("rules before = %v, %v", rules, err)
	}
	if proxies, err := follower.PullProxies(); err != nil || len(proxies) != 0 {
		t.Fatalf("proxies before = %v, %v", proxies, err)
	}
	// A new installation has its default sync group; the new one comes after.
	groupsBefore, err := follower.SyncGroups()
	if err != nil {
		t.Fatal(err)
	}
	written := elapsedClock()
	if _, err := writer.CreatePullSourceRule(PullSourceRuleSpec{Match: "docker.io", Endpoints: []string{"harbor.example/dockerhub"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.CreateSyncGroup(SyncGroupSpec{Name: "site-a", Requirements: nodelabel.Requirements{"site": {"a"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.CreatePullProxy(PullProxySpec{HTTPSProxy: "http://proxy.example:3128"}, ""); err != nil {
		t.Fatal(err)
	}
	// The writer's own cache was dropped by its writes.
	if rules, _ := writer.PullSourceRules(); len(rules) != 1 {
		t.Fatalf("the writer does not see its own rule: %v", rules)
	}

	bound := follower.pullCache.maxAge + 2*time.Second
	for {
		rules, rerr := follower.PullSourceRules()
		groups, gerr := follower.SyncGroups()
		proxies, perr := follower.PullProxies()
		if rerr != nil || gerr != nil || perr != nil {
			t.Fatalf("follower reads: %v, %v, %v", rerr, gerr, perr)
		}
		if len(rules) == 1 && len(groups) == len(groupsBefore)+1 && len(proxies) == 1 {
			if rules[0].Match != "docker.io" || !slices.ContainsFunc(groups, func(g SyncGroupSpec) bool { return g.Name == "site-a" }) || proxies[0].HTTPSProxy != "http://proxy.example:3128" {
				t.Fatalf("follower reads %+v %+v %+v", rules, groups, proxies)
			}
			break
		}
		if elapsedClock().Sub(written) > bound {
			t.Fatalf("the follower still reads %d rules, %d groups, %d proxies %s after the write", len(rules), len(groups), len(proxies), bound)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
