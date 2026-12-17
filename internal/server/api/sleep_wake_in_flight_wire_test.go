package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/store"
)

// wakeOrderedAgo backdates the deployment's operator wake events, so the
// refusal's waited_sec reads a known age.
func wakeOrderedAgo(t *testing.T, st *store.Store, depID uint, ago time.Duration) {
	t.Helper()
	res := st.DB().Model(&store.InstanceEvent{}).Where("deployment_id = ? AND code = ?", depID, store.EventWakeOrdered).Update("created_at", time.Now().UTC().Add(-ago))
	if res.Error != nil || res.RowsAffected == 0 {
		t.Fatalf("backdate the wake: %v (%d rows)", res.Error, res.RowsAffected)
	}
}

// waitedOf reads waited_sec off a refusal body and checks it is the wake's
// age, so the literal comparison can use it.
func waitedOf(t *testing.T, body string, from, to int) int {
	t.Helper()
	var got struct {
		Params struct {
			WaitedSec *int `json:"waited_sec"`
		} `json:"params"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil || got.Params.WaitedSec == nil {
		t.Fatalf("body %s has no waited_sec (%v)", body, err)
	}
	if w := *got.Params.WaitedSec; w < from || w > to {
		t.Fatalf("waited_sec %d, want %d..%d", w, from, to)
	}
	return *got.Params.WaitedSec
}

// An operator's sleep of instances whose wake has not landed (ordered awake,
// the engines still reporting the sleep), as literal wire JSON. A sleep of
// that replica alone is refused with 409 SLEEP_WAKE_IN_FLIGHT: the instances
// still waking, how long ago their wake was ordered and how long a wake has
// to land. A sleep of the deployment is a deployment-scoped order that holds
// back in-flight replicas (ADR 0059 decision 8): the others sleep, and the waking one is held back with the
// same code and params; the deployment as a whole is not under the order.
// Once the wake lands, or the limit passes, the replica's sleep goes through.
func TestASleepOfInstancesStillWakingHoldsThemBackAsWireJSON(t *testing.T) {
	f, dep := replicaSleepFixture(t)
	if status, body := f.call(t, f.h.sleepDeployment, "/api/v1/deployments/x/sleep", dep.ID); status != http.StatusOK {
		t.Fatalf("sleep = %d %v", status, body)
	}
	reportAsleep(t, f.st, "plain-0", 1)
	reportAsleep(t, f.st, "plain-1", 1)
	if status, body := f.call(t, f.h.wakeDeployment, "/api/v1/deployments/x/wake", dep.ID); status != http.StatusOK {
		t.Fatalf("wake = %d %v", status, body)
	}
	wakeOrderedAgo(t, f.st, dep.ID, 90*time.Second)
	// plain-1's wake lands; plain-0's has not.
	reportAsleep(t, f.st, "plain-1", 0)

	const fallback = "the instances are still waking: their wake has not landed yet; try again once they are awake"
	rec := instanceRequest(f.h.sleepInstance, "plain-0", "")
	waited := waitedOf(t, rec.Body.String(), 90, 120)
	want := fmt.Sprintf(`{"code":"SLEEP_WAKE_IN_FLIGHT","error":%q,"params":{"instances":["plain-0"],"limit_sec":600,"waited_sec":%d}}`+"\n", fallback, waited)
	if rec.Code != http.StatusConflict || rec.Body.String() != want {
		t.Fatalf("instance sleep = %d %s\nwant 409 %s", rec.Code, rec.Body, want)
	}
	if a, b := sleepIntent(t, f.st, "plain-0"), sleepIntent(t, f.st, "plain-1"); a != 0 || b != 0 {
		t.Fatalf("a refused sleep changed intents to %d/%d", a, b)
	}

	status, body := deploymentSleepRaw(t, f, dep.ID, "?level=2")
	var got struct {
		HeldBack []struct {
			Params struct {
				WaitedSec int `json:"waited_sec"`
			} `json:"params"`
		} `json:"held_back"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil || len(got.HeldBack) != 1 {
		t.Fatalf("deployment sleep = %d %s", status, body)
	}
	waited = got.HeldBack[0].Params.WaitedSec
	if waited < 90 || waited > 120 {
		t.Fatalf("held back waited_sec %d", waited)
	}
	want = fmt.Sprintf(`{"status":"sleeping","level":2,"mode":"wait","instances":["plain-1"],"wake_on_request":false,`+
		`"held_back":[{"instance":"plain-0","code":"SLEEP_WAKE_IN_FLIGHT","params":{"instances":["plain-0"],"limit_sec":600,"waited_sec":%d},"message":%q}]}`+"\n", waited, fallback)
	if status != http.StatusOK || body != want {
		t.Fatalf("deployment sleep = %d %s\nwant 200 %s", status, body, want)
	}
	if a, b := sleepIntent(t, f.st, "plain-0"), sleepIntent(t, f.st, "plain-1"); a != 0 || b != 2 {
		t.Fatalf("intents after the deployment sleep = %d/%d, want plain-0 awake and plain-1 at L2", a, b)
	}
	if got, _ := f.st.GetDeployment(dep.ID); got.DesiredSleep != 0 {
		t.Fatalf("a sleep that held a replica back set the deployment level to %d", got.DesiredSleep)
	}

	// The limit passes from its order with the wake still not landed: the
	// replica's sleep goes ahead.
	wakeOrderedAgo(t, f.st, dep.ID, 11*time.Minute)
	if rec := instanceRequest(f.h.sleepInstance, "plain-0", ""); rec.Code != http.StatusOK || sleepIntent(t, f.st, "plain-0") == 0 {
		t.Fatalf("past the limit: %d %s", rec.Code, rec.Body)
	}
}

func deploymentSleepRaw(t *testing.T, f sleepFixture, id uint, query string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/deployments/x/sleep"+query, nil)
	req = req.WithContext(chiRouteContext(req.Context(), map[string]string{"id": strconv.FormatUint(uint64(id), 10)}))
	rec := httptest.NewRecorder()
	f.h.sleepDeployment(rec, req)
	return rec.Code, rec.Body.String()
}

// A yielding wake whose occupant is itself still waking puts nothing to
// sleep: 409 SLEEP_WAKE_IN_FLIGHT naming the occupant, with how long its
// wake has waited and how long a wake has to land, and the woken list as WAKE_YIELD_BLOCKED carries it. The
// sleeper is not marked waiting. Once the occupant's wake lands, the same
// call yields.
func TestAYieldingWakeWaitsForAnOccupantStillWaking(t *testing.T) {
	f := newWakeWaitFixture(t, true)
	// The co-tenant was woken and its engine still reports L1.
	reportAsleep(t, f.st, "newcomer-1", 1)
	f.st.AddDeploymentEventCode(f.newcomer.TenantID, f.newcomer.ID, store.EventKindLifecycle, store.EventWakeOrdered, map[string]any{"instances": []string{"newcomer-1"}})
	wakeOrderedAgo(t, f.st, f.newcomer.ID, 40*time.Second)

	status, body := f.deploymentCall(t, f.sleeper.ID, "?yield=true")
	waited := waitedOf(t, body, 40, 70)
	want := fmt.Sprintf(`{"code":"SLEEP_WAKE_IN_FLIGHT","error":"the instances are still waking: their wake has not landed yet; try again once they are awake","params":{"limit_sec":600,"occupants":["newcomer"],"waited_sec":%d,"woken":[]}}`, waited)
	if status != http.StatusConflict || body != want {
		t.Fatalf("yield = %d %s\nwant 409 %s", status, body, want)
	}
	if sleepIntent(t, f.st, "newcomer-1") != 0 || f.waitingSince(t, "sleeper-1") != nil || sleepIntent(t, f.st, "sleeper-1") != 1 {
		t.Fatal("a refused yield changed something")
	}

	reportAsleep(t, f.st, "newcomer-1", 0)
	status, body = f.deploymentCall(t, f.sleeper.ID, "?yield=true")
	if status != http.StatusAccepted || body != `{"status":"waiting","woken":[],"waiting":["sleeper-1"],"yielded":["newcomer"],"yielded_held":["newcomer"]}` {
		t.Fatalf("yield after the wake landed = %d %s", status, body)
	}
}
