package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/store"
)

// Run with the tag the tests take, as make test does:
//
//	CGO_ENABLED=0 go test -tags tenantguard -run 'TestWakeYieldNamesOnlyTheWakingTenants|TestWakeRefusalNamesOnlyTheWakingTenants|TestWakeRefusalCountsAnotherTenantsSleeper|TestWakeYieldCountsOtherTenantsByDeployment|TestPreemptingSleepTimelineUnnamesAnotherTenant' ./internal/server/api/

// newTenantWakeWaitFixture is newWakeWaitFixture with the co-tenant holding
// the card in tenant 2: cards are shared by every tenant.
func newTenantWakeWaitFixture(t *testing.T, coTenantSleepable bool) wakeWaitFixture {
	t.Helper()
	f := newSleepFixture(t)
	// The default tenant's deployment first: the fixture owns it by account
	// 1, which must not be the second tenant's account.
	sleeper := f.deployment(t, &store.Deployment{Name: "sleeper", ServedName: "sleeper", Engine: "vllm", Sleepable: true, DesiredSleep: 1})
	f.instance(t, sleeper, "sleeper-1", 1)
	if err := f.st.DB().Create(&store.Tenant{ID: 2, Slug: "second", Name: "Second"}).Error; err != nil {
		t.Fatal(err)
	}
	carol, _, err := f.st.InTenant(2).CreateExternalUser("carol", "acme", "corp:9")
	if err != nil {
		t.Fatal(err)
	}
	newcomer := f.deployment(t, &store.Deployment{TenantID: 2, OwnerAccountID: carol.ID, Name: "their-secret", ServedName: "their-secret", Engine: "vllm", Sleepable: coTenantSleepable})
	f.instance(t, newcomer, "newcomer-1", 0)
	return wakeWaitFixture{sleepFixture: f, sleeper: sleeper, newcomer: newcomer}
}

// A yielding wake names only the occupants of the waking deployment's
// tenant (ADR 0099 decision 7): an occupant of another tenant that cannot
// sleep is counted in WAKE_YIELD_BLOCKED's other_tenants, and one put to
// sleep in yielded_other_tenants; its name appears in neither answer nor in
// the waking deployment's event.
func TestWakeYieldNamesOnlyTheWakingTenantsOccupants(t *testing.T) {
	t.Run("blocked", func(t *testing.T) {
		f := newTenantWakeWaitFixture(t, false)
		status, body := f.deploymentCall(t, f.sleeper.ID, "?yield=true")
		code, params := errorBody(t, body)
		if status != http.StatusConflict || code != "WAKE_YIELD_BLOCKED" || strings.Contains(body, "their-secret") {
			t.Fatalf("yield = %d %s, want 409 WAKE_YIELD_BLOCKED without the other tenant's name", status, body)
		}
		if got, _ := json.Marshal(params["occupants"]); string(got) != `[]` {
			t.Fatalf("occupants = %s, want []", got)
		}
		if got, _ := json.Marshal(params["other_tenants"]); string(got) != `1` {
			t.Fatalf("other_tenants = %s, want 1", got)
		}
	})
	t.Run("yielded", func(t *testing.T) {
		f := newTenantWakeWaitFixture(t, true)
		status, body := f.deploymentCall(t, f.sleeper.ID, "?yield=true")
		const want = `{"status":"waiting","woken":[],"waiting":["sleeper-1"],"yielded":[],"yielded_held":[],"yielded_other_tenants":1}`
		if status != http.StatusAccepted || body != want {
			t.Fatalf("wake?yield=true = %d %s, want 202 %s", status, body, want)
		}
		if got := sleepIntent(t, f.st, "newcomer-1"); got != 1 {
			t.Fatalf("the other tenant's occupant was not put to sleep (desired_sleep %d)", got)
		}
		events, err := f.st.DeploymentEvents(f.sleeper.ID, 10)
		if err != nil {
			t.Fatal(err)
		}
		for _, ev := range events {
			if strings.Contains(ev.Data, "their-secret") {
				t.Fatalf("the waking deployment's event names the other tenant's occupant: %s %s", ev.Code, ev.Data)
			}
		}
		// The occupant's own timeline records that it gave way, but in its
		// tenant it does not name the deployment it gave way to.
		theirs, err := f.st.DeploymentEvents(f.newcomer.ID, 10)
		if err != nil {
			t.Fatal(err)
		}
		items, err := f.h.instanceEventDTOs(f.st.InTenant(2), theirs)
		if err != nil {
			t.Fatal(err)
		}
		yielded := 0
		for _, item := range items {
			raw, _ := json.Marshal(item)
			if strings.Contains(string(raw), `"sleeper"`) || item.Params["for_deployment"] != nil {
				t.Fatalf("tenant 2's timeline names the waking tenant's deployment: %s", raw)
			}
			if item.Code == "YIELDED_FOR_WAKE" {
				yielded++
				if item.Params["for_other_tenant"] != true {
					t.Fatalf("YIELDED_FOR_WAKE in tenant 2's timeline = %s, want for_other_tenant", raw)
				}
			}
		}
		if yielded != 1 {
			t.Fatalf("tenant 2's timeline has %d YIELDED_FOR_WAKE entries, want 1: %+v", yielded, items)
		}
	})
}

// Deployment names are unique only in a tenant: two other tenants'
// occupants of the same name are two in the count, put to sleep or not.
func TestWakeYieldCountsOtherTenantsByDeployment(t *testing.T) {
	for _, sleepable := range []bool{false, true} {
		t.Run(map[bool]string{false: "blocked", true: "yielded"}[sleepable], func(t *testing.T) {
			wakeYieldCountsOtherTenantsByDeployment(t, sleepable)
		})
	}
}

func wakeYieldCountsOtherTenantsByDeployment(t *testing.T, sleepable bool) {
	t.Helper()
	f := newTenantWakeWaitFixture(t, sleepable)
	if err := f.st.DB().Create(&store.Tenant{ID: 3, Slug: "third", Name: "Third"}).Error; err != nil {
		t.Fatal(err)
	}
	dora, _, err := f.st.InTenant(3).CreateExternalUser("dora", "acme", "corp:3")
	if err != nil {
		t.Fatal(err)
	}
	twin := f.deployment(t, &store.Deployment{TenantID: 3, OwnerAccountID: dora.ID, Name: "their-secret", ServedName: "their-secret", Engine: "vllm", Sleepable: sleepable})
	f.instance(t, twin, "twin-1", 0)
	status, body := f.deploymentCall(t, f.sleeper.ID, "?yield=true")
	if strings.Contains(body, "their-secret") {
		t.Fatalf("yield = %d %s names another tenant's deployment", status, body)
	}
	key := "other_tenants"
	if sleepable {
		key = "yielded_other_tenants"
	}
	var answer map[string]any
	if err := json.Unmarshal([]byte(body), &answer); err != nil {
		t.Fatal(err)
	}
	if !sleepable {
		_, answer = errorBody(t, body)
	}
	if got, _ := json.Marshal(answer[key]); string(got) != `2` {
		t.Fatalf("sleepable %v: %s = %s in %d %s, want 2", sleepable, key, got, status, body)
	}
}

// A wake the cards cannot take is refused naming only the waking
// deployment's tenant's occupants (ADR 0099 decision 7): another tenant's
// awake deployment on the card is counted in other_tenants, on the answer,
// its shortfall and its refused entry, and still decides held_by and
// can_yield, since it keeps the memory all the same.
func TestWakeRefusalNamesOnlyTheWakingTenantsOccupants(t *testing.T) {
	f := newTenantWakeWaitFixture(t, false)
	status, body := f.deploymentCall(t, f.sleeper.ID, "")
	code, params := errorBody(t, body)
	if status != http.StatusConflict || code != "WAKE_INSUFFICIENT_GPU_MEMORY" || strings.Contains(body, "their-secret") {
		t.Fatalf("wake = %d %s, want 409 WAKE_INSUFFICIENT_GPU_MEMORY without the other tenant's name", status, body)
	}
	for key, want := range map[string]string{"occupants": `[]`, "sleepers": `[]`, "other_tenants": `1`, "held_by": `"occupants"`, "can_yield": `true`} {
		if got, _ := json.Marshal(params[key]); string(got) != want {
			t.Errorf("%s = %s, want %s", key, got, want)
		}
	}
	shortfalls, _ := params["shortfalls"].([]any)
	refused, _ := params["refused"].([]any)
	if len(shortfalls) != 1 || len(refused) != 1 {
		t.Fatalf("shortfalls %v, refused %v, want one each", shortfalls, refused)
	}
	for name, entry := range map[string]any{"shortfall": shortfalls[0], "refused": refused[0]} {
		if got, _ := json.Marshal(entry.(map[string]any)["other_tenants"]); string(got) != `1` {
			t.Errorf("%s other_tenants = %s, want 1", name, got)
		}
	}
}

// A wake refused because another tenant's sleeping deployment keeps its
// residue on the card names no sleeper (ADR 0099 decision 7): it is
// counted in other_tenants on the answer and the shortfall, still decides
// held_by, and is not in the refused entry's count, which holds the awake.
func TestWakeRefusalCountsAnotherTenantsSleeper(t *testing.T) {
	f := newSleepFixture(t)
	// The default tenant's deployment first: the fixture owns it by account
	// 1, which must not be the second tenant's account.
	sleeper := f.deployment(t, &store.Deployment{Name: "sleeper", ServedName: "sleeper", Engine: "vllm", Sleepable: true, DesiredSleep: 1})
	f.instance(t, sleeper, "sleeper-1", 1)
	if err := f.st.DB().Create(&store.Tenant{ID: 2, Slug: "second", Name: "Second"}).Error; err != nil {
		t.Fatal(err)
	}
	carol, _, err := f.st.InTenant(2).CreateExternalUser("carol", "acme", "corp:9")
	if err != nil {
		t.Fatal(err)
	}
	big := f.deployment(t, &store.Deployment{TenantID: 2, OwnerAccountID: carol.ID, Name: "their-secret", ServedName: "their-secret", Engine: "vllm", Sleepable: true, DesiredSleep: 1})
	f.instance(t, big, "their-secret-1", 1)
	// The other tenant's sleeper measured a large residue: 6 GiB of the
	// 24 GiB card, as in TestAWakeShortOfMemoryOtherSleepersKeepNamesThem.
	if err := f.st.DB().Model(&store.Instance{}).Where("uuid = ?", "their-secret-1").Update("sleep_residue_bytes", int64(6)<<30).Error; err != nil {
		t.Fatal(err)
	}
	wf := wakeWaitFixture{sleepFixture: f, sleeper: sleeper}
	status, body := wf.deploymentCall(t, sleeper.ID, "")
	code, params := errorBody(t, body)
	if status != http.StatusConflict || code != ErrorWakeInsufficientGPUMemory || strings.Contains(body, "their-secret") {
		t.Fatalf("wake = %d %s, want 409 %s without the other tenant's name", status, body, ErrorWakeInsufficientGPUMemory)
	}
	for key, want := range map[string]string{"occupants": `[]`, "sleepers": `[]`, "other_tenants": `1`, "held_by": `"sleepers"`, "can_yield": `false`} {
		if got := jsonOf(t, params[key]); got != want {
			t.Errorf("%s = %s, want %s", key, got, want)
		}
	}
	shortfalls, _ := params["shortfalls"].([]any)
	refused, _ := params["refused"].([]any)
	if len(shortfalls) != 1 || len(refused) != 1 {
		t.Fatalf("shortfalls %v, refused %v, want one each", shortfalls, refused)
	}
	shortfall := shortfalls[0].(map[string]any)
	if got := jsonOf(t, shortfall["other_tenants"]); got != `1` {
		t.Errorf("shortfall other_tenants = %s, want 1", got)
	}
	if got := jsonOf(t, shortfall["sleepers"]); got != `null` && got != `[]` {
		t.Errorf("shortfall sleepers = %s, want none", got)
	}
	if got, ok := refused[0].(map[string]any)["other_tenants"]; ok {
		t.Errorf("refused other_tenants = %v, want none: it counts only the awake", got)
	}
}

// The residency arbiter's preempting sleep (AUTO_SLEEP) and a preempting
// sleep that failed (SCHEDULE_ACTION_FAILED) name the deployment the cards
// went to in for_deployment, as YIELDED_FOR_WAKE does; in the timeline of a
// tenant that deployment is not part of, it is dropped and for_other_tenant
// set (ADR 0099 decision 7). The waking deployment's own tenant reads the
// same events with the name, which shows the drop follows the tenant.
func TestPreemptingSleepTimelineUnnamesAnotherTenant(t *testing.T) {
	f := newTenantWakeWaitFixture(t, true)
	// The params automation/residency.go records with each.
	f.st.AddDeploymentEventCode(2, f.newcomer.ID, store.EventKindAutomation, "AUTO_SLEEP",
		map[string]any{"trigger": "preempt", "reason": "idle", "for_deployment": f.sleeper.ID, "instances": []string{"newcomer-1"}, "abort": false, "level": 1})
	f.st.AddDeploymentEventCode(2, f.newcomer.ID, store.EventKindAutomation, "SCHEDULE_ACTION_FAILED",
		map[string]any{"trigger": "preempt", "for_deployment": f.sleeper.ID, "instances": []string{"newcomer-1"}, "abort": true, "action": "sleep", "reason": "engine refused to sleep"})
	events, err := f.st.DeploymentEvents(f.newcomer.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		tenant store.TenantID
		named  bool
	}{{2, false}, {store.DefaultTenantID, true}} {
		items, err := f.h.instanceEventDTOs(f.st.InTenant(c.tenant), events)
		if err != nil {
			t.Fatal(err)
		}
		seen := map[string]bool{}
		for _, item := range items {
			if item.Code != "AUTO_SLEEP" && item.Code != "SCHEDULE_ACTION_FAILED" {
				continue
			}
			seen[item.Code] = true
			raw := jsonOf(t, item.Params)
			named := item.Params["for_deployment"] != nil
			if named != c.named || (item.Params["for_other_tenant"] == true) == c.named {
				t.Errorf("tenant %d: %s params = %s, want the deployment named %v", c.tenant, item.Code, raw, c.named)
			}
		}
		if !seen["AUTO_SLEEP"] || !seen["SCHEDULE_ACTION_FAILED"] {
			t.Fatalf("tenant %d: timeline lacks the preempting events: %+v", c.tenant, items)
		}
	}
}
