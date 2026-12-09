package credentialrotation

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// residencyCard is the rotated node's card the C13 pair shares; no other row
// places anything on it.
const residencyCard = 5

// rowResidency is C13: residency arbitration on the rotated node. An online
// deployment (yield policy idle) and an offline one (anytime) share one card.
// The online one sleeps for the taking, the offline one is placed on the
// card, and the online one's wake then waits for room. A request for the
// online one is held by the gateway: the arbiter puts the offline one to
// sleep for it (AUTO_SLEEP, trigger preempt, for the online deployment), the
// online one wakes and the request is answered. Before the rotation the
// round runs once and the pair is set back up; after it the same round runs
// again on the rotated node, through the session its new token made, with
// the same two instances and none of their containers run again.
func (w *world) rowResidency() row {
	var online, offline uint
	var onlineInst, offlineInst store.Instance
	var onlineStarts, offlineStarts int
	place := func(t *testing.T, served string, policy string) uint {
		return w.deploy(t, map[string]any{"node_uuid": w.node(rotatedNode).UUID, "served_name": served, "sleepable": true,
			"placement": map[string]any{"gpus": []int{residencyCard}}, "yield_policy": map[string]any{"policy": policy}})
	}
	// refusals are the pair's launches refused for a taken host port. Such a
	// launch started nothing and is retried on other ports; its row stays by
	// design (docs/adr/0029), so it is not the deployment's instance. Who
	// held the port decides the subtest (rows_residency_refusals_test.go).
	var refusals portRefusals
	// level waits until the deployment's one instance is at want, running.
	// A refused launch's row is left out and noted; any other row counts.
	level := func(t *testing.T, id uint, want int) store.Instance {
		t.Helper()
		var inst store.Instance
		var rows []store.Instance
		if !w.env.EventuallyNoFail(60*time.Second, func() bool {
			all, err := w.env.Store().InstancesForDeployment(id)
			if err != nil {
				return false
			}
			rows = rows[:0]
			for _, row := range all {
				if _, refused := refusedPort(row); refused {
					refusals.note(t, w.env.Store(), row)
					continue
				}
				rows = append(rows, row)
			}
			if len(rows) != 1 {
				return false
			}
			inst = rows[0]
			return inst.State == proto.InstRunning && inst.SleepLevel == want
		}) {
			t.Fatalf("deployment %d: instances %+v, want one running at sleep level %d", id, rows, want)
		}
		return inst
	}
	// heldSleep is an operator's sleep the order holds: it keeps nothing on
	// the card, so the other deployment may use it.
	heldSleep := func(t *testing.T, id uint) {
		t.Helper()
		w.call(t, w.admin, http.MethodPost, fmt.Sprintf("/api/v1/deployments/%d/sleep?level=2&wake_on_request=false", id), nil, http.StatusOK)
		level(t, id, 2)
	}
	// waitForRoom orders the online deployment's wake, which waits for the
	// room the offline one holds: its sleep is no longer held, so a request
	// for it makes the arbiter look.
	waitForRoom := func(t *testing.T) {
		t.Helper()
		var result struct {
			Status  string   `json:"status"`
			Woken   []string `json:"woken"`
			Waiting []string `json:"waiting"`
		}
		decode(t, w.call(t, w.admin, http.MethodPost, fmt.Sprintf("/api/v1/deployments/%d/wake?wait=true", online), nil, http.StatusAccepted), &result)
		if result.Status != "waiting" || len(result.Woken) != 0 || len(result.Waiting) != 1 {
			t.Fatalf("the online deployment's wake = %+v, want one waiting for room", result)
		}
	}
	// preempted is the offline deployment's AUTO_SLEEP for the online one
	// recorded after since.
	preempted := func(t *testing.T, since time.Time) map[string]any {
		t.Helper()
		var found map[string]any
		var seen []string
		if !w.env.EventuallyNoFail(30*time.Second, func() bool {
			var events struct {
				Items []struct {
					Code      string         `json:"code"`
					CreatedAt time.Time      `json:"created_at"`
					Params    map[string]any `json:"params"`
				} `json:"items"`
			}
			decode(t, w.call(t, w.admin, http.MethodGet, fmt.Sprintf("/api/v1/deployments/%d/events?limit=50", offline), nil, http.StatusOK), &events)
			seen = seen[:0]
			for _, ev := range events.Items {
				if ev.CreatedAt.Before(since) {
					continue
				}
				seen = append(seen, ev.Code)
				if ev.Code == "AUTO_SLEEP" {
					found = ev.Params
					return true
				}
			}
			return false
		}) {
			t.Fatalf("the offline deployment recorded no AUTO_SLEEP since %s: %v", since.Format(time.RFC3339Nano), seen)
		}
		if found["trigger"] != "preempt" || found["for_deployment"] != float64(online) {
			t.Fatalf("the offline deployment's AUTO_SLEEP = %v, want trigger preempt for deployment %d", found, online)
		}
		return found
	}
	// round is one arbitration: a request for the online deployment is
	// answered once the arbiter has put the offline one to sleep for it.
	round := func(t *testing.T) {
		t.Helper()
		since := time.Now()
		w.chat(t, w.keptKey, "c13-online")
		if inst := level(t, offline, 1); inst.UUID != offlineInst.UUID {
			t.Fatalf("the offline deployment's instance is %s, was %s", inst.UUID, offlineInst.UUID)
		}
		if inst := level(t, online, 0); inst.UUID != onlineInst.UUID {
			t.Fatalf("the online deployment's instance is %s, was %s", inst.UUID, onlineInst.UUID)
		}
		params := preempted(t, since)
		t.Logf("C13: the request for the online deployment was answered %s after it was sent; the offline one slept for it (%v)", time.Since(since).Round(time.Millisecond), params)
	}
	return row{cell: "C13",
		before: func(t *testing.T) {
			defer func() { refusals.judge(t, w.env.Store(), online, offline) }()
			online = place(t, "c13-online", "idle")
			onlineInst = level(t, online, 0)
			heldSleep(t, online)
			offline = place(t, "c13-offline", "anytime")
			offlineInst = level(t, offline, 0)
			waitForRoom(t)
			round(t)
			// Set the pair back up for the round after the rotation.
			heldSleep(t, online)
			w.call(t, w.admin, http.MethodPost, fmt.Sprintf("/api/v1/deployments/%d/wake", offline), nil, http.StatusOK)
			level(t, offline, 0)
			waitForRoom(t)
			onlineStarts, offlineStarts = w.started(onlineInst.UUID), w.started(offlineInst.UUID)
		},
		after: func(t *testing.T, _ rotation) {
			// A refusal seen before the rotation still counts here: these
			// reads leave its row out too.
			defer func() { refusals.judge(t, w.env.Store(), online, offline) }()
			round(t)
			if n, m := w.started(onlineInst.UUID), w.started(offlineInst.UUID); n != onlineStarts || m != offlineStarts {
				t.Fatalf("the pair's containers were run again: online %d times (%d before), offline %d (%d before)", n, onlineStarts, m, offlineStarts)
			}
		},
	}
}
