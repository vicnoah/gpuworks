//go:build linux && dqlite && hamatrix

package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/proxy"
)

// standingRow is a deployment of a row's own kind that runs through every
// event: created once before the first, it must keep its instances (no
// replacement, no duplicate, no orphan container: it is one of c.extra, so
// every settled fleet counts it), answer through the gateway after each
// event, take the row's own change (change), and the new leader must place,
// serve and remove a fresh one of the same kind.
type standingRow struct {
	row string
	// body is the create request of a deployment of the row's kind.
	body func(served string) map[string]any
	// replicas is the instances a deployment of this kind runs.
	replicas int
	// ready reports whether deployment id has come up the way its kind
	// needs, beyond its instances running; nil when running is enough.
	ready func(id uint) error
	// change is the row's own operation on the kept deployment after the
	// event, which it undoes before returning; nil for none.
	change func(t *testing.T, id uint) error
}

// standing starts row's deployment and returns its probe.
func (c *handoverCluster) standing(t *testing.T, row standingRow, key string) probe {
	t.Helper()
	served := "handover-" + row.row
	var dep struct {
		ID uint `json:"id"`
	}
	c.api(t, http.MethodPost, "/api/v1/deployments", row.body(served), http.StatusCreated, &dep)
	id := dep.ID
	c.extra[id] = row.replicas
	if err := c.standingUp(t, row, id, 3*time.Minute); err != nil {
		t.Fatalf("%s: %v", row.row, err)
	}
	f, err := c.settled(t, c.steady(), time.Minute)
	if err != nil {
		t.Fatalf("%s: %v", row.row, err)
	}
	kept := f.uuids(id)
	if err := c.chatOnceRouted(t.Logf, key, served, time.Minute); err != nil {
		t.Fatalf("%s: %v", row.row, err)
	}
	return probe{row: row.row, check: func(t *testing.T, since time.Time) error {
		now, err := c.settled(t, c.steady(), 2*time.Minute)
		if err != nil {
			return err
		}
		if !slices.Equal(now.uuids(id), kept) {
			return fmt.Errorf("the %s deployment that ran before the event (%v) runs %v now", row.row, kept, now.uuids(id))
		}
		if err := c.standingUp(t, row, id, time.Minute); err != nil {
			return err
		}
		if err := c.retryChat(key, served, time.Minute); err != nil {
			return fmt.Errorf("the deployment kept through the event: %w", err)
		}
		if row.change != nil {
			if err := row.change(t, id); err != nil {
				return err
			}
			after, err := c.settled(t, c.steady(), 2*time.Minute)
			if err != nil {
				return fmt.Errorf("after the %s change: %w", row.row, err)
			}
			if !slices.Equal(after.uuids(id), kept) {
				return fmt.Errorf("the %s change and its undo left %v, not the kept %v", row.row, after.uuids(id), kept)
			}
		}
		fresh := fmt.Sprintf("%s-%d", served, time.Now().UnixNano())
		var dep struct {
			ID uint `json:"id"`
		}
		if err := c.try(http.MethodPost, "/api/v1/deployments", row.body(fresh), http.StatusCreated, &dep); err != nil {
			return fmt.Errorf("create a %s deployment: %w", row.row, err)
		}
		c.extra[dep.ID] = row.replicas
		deleted := false
		defer func() {
			// A check that failed before deleting it still deletes it, so
			// the next event's fleet is the kept one.
			if !deleted {
				if err := c.deleteDeployment(t, dep.ID); err != nil {
					t.Logf("%s: clean up deployment %d: %v", row.row, dep.ID, err)
				}
			}
			delete(c.extra, dep.ID)
		}()
		if err := c.standingUp(t, row, dep.ID, 3*time.Minute); err != nil {
			return fmt.Errorf("the %s deployment created after the event: %w", row.row, err)
		}
		// Judged: every live member must serve it (freshChat).
		if err := c.freshChat(t.Logf, key, fresh, time.Minute); err != nil {
			return fmt.Errorf("the deployment created after the event: %w", err)
		}
		// Part of the check: only a refusal with a reason is sent again.
		if err := c.retryUnavailable(http.MethodDelete, fmt.Sprintf("/api/v1/deployments/%d", dep.ID), nil, 0, nil, time.Minute); err != nil {
			return fmt.Errorf("delete the %s deployment created after the event: %w", row.row, err)
		}
		deleted = true
		delete(c.extra, dep.ID)
		after, err := c.settled(t, c.steady(), 2*time.Minute)
		if err != nil {
			return fmt.Errorf("after deleting the %s deployment created after the event: %w", row.row, err)
		}
		if !slices.Equal(after.uuids(id), kept) {
			return fmt.Errorf("deleting another deployment changed the kept %s deployment from %v to %v", row.row, kept, after.uuids(id))
		}
		return nil
	}}
}

// standingUp waits until the fleet, deployment id included, has settled and
// id is ready.
func (c *handoverCluster) standingUp(t *testing.T, row standingRow, id uint, bound time.Duration) error {
	t.Helper()
	if _, err := c.settled(t, c.steady(), bound); err != nil {
		return err
	}
	if row.ready == nil {
		return nil
	}
	var err error
	for deadline := time.Now().Add(bound); ; time.Sleep(time.Second) {
		if err = row.ready(id); err == nil || time.Now().After(deadline) {
			return err
		}
	}
}

// retryChat sends one chat for served, a deployment that served before the
// event, through the live members in order, for up to bound. Only a refusal
// that names why and when to ask again, or no answer at all, is sent again
// (resendable); any other answer from any member is the one the cell gets,
// with the round's earlier answers. A member that came back from the event
// and answers 404 or 503 for a model it served before (its routes not yet
// rebuilt) fails the cell: the gateway names no time to ask again.
func (c *handoverCluster) retryChat(key, served string, bound time.Duration) error {
	var errs []error
	for deadline := time.Now().Add(bound); ; time.Sleep(time.Second) {
		errs = errs[:0]
		for _, m := range c.live() {
			err := chatOn(m, key, served, newTraceID())
			if err == nil {
				return nil
			}
			errs = append(errs, err)
			if !resendable(err) {
				return fmt.Errorf("a chat for %s was answered, not refused with a reason: %w", served, errors.Join(errs...))
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("no member served a chat for %s within %s: %w", served, bound, errors.Join(errs...))
		}
	}
}

// chatOnceRouted sends one chat for served, a deployment that a row's setup
// has just brought up, through the live members in order, for up to bound,
// and logs every answer that is not a success with logf. Until each member
// has rebuilt its route table for the new deployment (asynchronously, per
// process) it may answer 404 or 503; those are sent again, like no answer
// at all. Any other answer ends the chat with every answer of the round.
// It is setup only: the chat a cell is judged on is freshChat.
func (c *handoverCluster) chatOnceRouted(logf func(format string, args ...any), key, served string, bound time.Duration) error {
	var errs []error
	for deadline := time.Now().Add(bound); ; time.Sleep(time.Second) {
		errs = errs[:0]
		for _, m := range c.live() {
			err := chatOn(m, key, served, newTraceID())
			if err == nil {
				return nil
			}
			errs = append(errs, err)
			logf("chat for %s, a deployment that has just come up: %v", served, err)
			var status *handoverStatusError
			if errors.As(err, &status) && status.code != http.StatusNotFound && status.code != http.StatusServiceUnavailable {
				return fmt.Errorf("a chat for %s, a deployment that has just come up, was answered %d: %w", served, status.code, errors.Join(errs...))
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("no member served a chat for %s, a deployment that has just come up, within %s: %w", served, bound, errors.Join(errs...))
		}
	}
}

// freshChat is the judged chat for served, a deployment the new leader
// placed after the event: every live member must serve it within bound.
// Until a member has rebuilt its route table for the deployment the gateway
// answers it with a route code (routeLag); that, a refusal that names why
// and when to ask again, and no answer at all are sent to that member again.
// Any other answer from any member, a bare 503 among them, ends the chat
// with that answer. Every answer that is not a success is logged with logf.
func (c *handoverCluster) freshChat(logf func(format string, args ...any), key, served string, bound time.Duration) error {
	ok := map[string]bool{}
	last := map[string]error{}
	for deadline := time.Now().Add(bound); ; time.Sleep(time.Second) {
		live := c.live()
		waiting := 0
		if len(live) == 0 {
			waiting = 1
		}
		for _, m := range live {
			if ok[m.name] {
				continue
			}
			err := chatOn(m, key, served, newTraceID())
			if err == nil {
				ok[m.name] = true
				continue
			}
			logf("judged chat for %s, a deployment placed after the event, through %s: %v", served, m.name, err)
			if !resendable(err) && !routeLag(err) {
				return fmt.Errorf("a chat for %s, a deployment placed after the event, was answered, not refused with a reason nor lagging its route: %w", served, err)
			}
			last[m.name] = err
			waiting++
		}
		if waiting == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			var errs []error
			for name, err := range last {
				if !ok[name] {
					errs = append(errs, err)
				}
			}
			return fmt.Errorf("not every member served a chat for %s, a deployment placed after the event, within %s (served by %v): %w", served, bound, ok, errors.Join(errs...))
		}
	}
}

// routeLag reports whether err is the gateway's answer for a model its route
// table does not have yet: 404 MODEL_NOT_FOUND, or 503 MODEL_NOT_READY (no
// running instance it can reach yet), named by the body's code.
func routeLag(err error) bool {
	var status *handoverStatusError
	if !errors.As(err, &status) {
		return false
	}
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal(status.body, &body) != nil {
		return false
	}
	switch {
	case status.code == http.StatusNotFound && body.Error.Code == proxy.ErrorModelNotFound:
		return true
	case status.code == http.StatusServiceUnavailable && body.Error.Code == proxy.ErrorModelNotReady:
		return true
	}
	return false
}

// handoverPD is the PD view of a deployment.
type handoverPD struct {
	State string `json:"state"`
	Short bool   `json:"short"`
	Roles []struct {
		Role  string           `json:"role"`
		Ready int              `json:"ready"`
		Units []map[string]any `json:"units"`
	} `json:"roles"`
}

func (c *handoverCluster) pdView(id uint) (handoverPD, error) {
	var dep struct {
		PD *handoverPD `json:"pd"`
	}
	if err := c.try(http.MethodGet, fmt.Sprintf("/api/v1/deployments/%d", id), nil, http.StatusOK, &dep); err != nil {
		return handoverPD{}, err
	}
	if dep.PD == nil {
		return handoverPD{}, fmt.Errorf("deployment %d has no PD view", id)
	}
	return *dep.PD, nil
}

// pdRow is C4: a vLLM NixlConnector PD deployment, its prefill on the first
// node and its decode on the second. The recording runtime gives each fake
// engine the launch's --kv-transfer-config and the container's
// VLLM_NIXL_SIDE_CHANNEL_* environment, so a chat through the gateway goes
// to the prefill and the decode pulls its KV from the prefill's side channel.
// Ready is the PD view running and not short. Its change is the row's own
// API, PUT /deployments/{id}/pd: a second decode unit on the first node,
// running and ready, then removed again.
func (c *handoverCluster) pdRow(model uint) standingRow {
	units := func(node string) []any { return []any{map[string]any{"node_uuid": node}} }
	row := standingRow{row: "C4", replicas: 2,
		body: func(served string) map[string]any {
			return map[string]any{"model_id": model, "served_name": served, "engine": "vllm", "image": "gpuworks/fake-engine:test",
				"quick_params": map[string]any{"max_model_len": 128},
				"placement": map[string]any{"pd": map[string]any{"mode": "vllm-nixl", "roles": map[string]any{
					"prefill": map[string]any{"tp": 1, "units": units(c.agents[0].uuid)},
					"decode":  map[string]any{"tp": 1, "units": units(c.agents[1].uuid)},
				}}}}
		},
	}
	ready := func(id uint, decodes int) error {
		pd, err := c.pdView(id)
		if err != nil {
			return err
		}
		for _, role := range pd.Roles {
			if role.Role == "decode" && role.Ready != decodes {
				return fmt.Errorf("PD deployment %d has %d decode units ready, want %d: %+v", id, role.Ready, decodes, pd)
			}
		}
		if pd.State != "running" || pd.Short {
			return fmt.Errorf("PD deployment %d is not running with every role: %+v", id, pd)
		}
		return nil
	}
	row.ready = func(id uint) error { return ready(id, 1) }
	row.change = func(t *testing.T, id uint) error {
		pd, err := c.pdView(id)
		if err != nil {
			return err
		}
		// A unit in the request has only placement.Unit's keys; the
		// view's units carry more (node_name, failed_attempts), which
		// the request decoder refuses.
		var decode []map[string]any
		for _, role := range pd.Roles {
			if role.Role != "decode" {
				continue
			}
			for _, u := range role.Units {
				unit := map[string]any{"node_uuid": u["node_uuid"]}
				for _, key := range []string{"gpus", "followers"} {
					if v, ok := u[key]; ok {
						unit[key] = v
					}
				}
				decode = append(decode, unit)
			}
		}
		if len(decode) != 1 {
			return fmt.Errorf("PD deployment %d has decode units %v, want one", id, decode)
		}
		path := fmt.Sprintf("/api/v1/deployments/%d/pd", id)
		grow := map[string]any{"roles": map[string]any{"decode": map[string]any{"units": append(slices.Clone(decode), map[string]any{"node_uuid": c.agents[0].uuid})}}}
		if err := c.retryUnavailable(http.MethodPut, path, grow, 0, nil, time.Minute); err != nil {
			return fmt.Errorf("add a decode unit: %w", err)
		}
		c.extra[id] = 3
		shrink := map[string]any{"roles": map[string]any{"decode": map[string]any{"units": decode}}}
		shrunk := false
		defer func() {
			// A check that failed with the second unit up still removes
			// it, so the next event starts from the kept deployment.
			if !shrunk {
				if err := c.retrySetup(t.Logf, http.MethodPut, path, shrink, 0, nil, time.Minute); err != nil {
					t.Logf("C4: remove the second decode unit after a failed check: %v", err)
				}
			}
			c.extra[id] = 2
		}()
		if _, err := c.settled(t, c.steady(), 3*time.Minute); err != nil {
			return fmt.Errorf("with a second decode unit: %w", err)
		}
		for deadline := time.Now().Add(time.Minute); ; time.Sleep(time.Second) {
			if err = ready(id, 2); err == nil {
				break
			}
			if time.Now().After(deadline) {
				return err
			}
		}
		if err := c.retryUnavailable(http.MethodPut, path, shrink, 0, nil, time.Minute); err != nil {
			return fmt.Errorf("remove the second decode unit: %w", err)
		}
		shrunk = true
		return nil
	}
	return row
}

// multiNodeRow is C5: a vLLM deployment over both nodes, pipeline parallel
// 2, one rank on each. Its ranks are the fake engine joining rank 0 at the
// head node's management address (127.0.0.1 for both nodes here) on the
// master port, a port of a range reserved for the row that no node hands
// out; each deployment of the row gets the next one.
func (c *handoverCluster) multiNodeRow(t *testing.T, model uint) standingRow {
	ports := engineRange(t)
	next := ports.Start
	return standingRow{row: "C5", replicas: 2,
		body: func(served string) map[string]any {
			port := next
			if next++; next > ports.End {
				next = ports.Start
			}
			return map[string]any{"model_id": model, "served_name": served, "engine": "vllm", "image": "gpuworks/fake-engine:test",
				"quick_params": map[string]any{"max_model_len": 128}, "nnodes": 2, "master_port": port,
				"node_uuid": c.agents[0].uuid, "node_uuids": []string{c.agents[0].uuid, c.agents[1].uuid},
				"placement": map[string]any{"tp": 1, "pp": 2}}
		},
	}
}

// deleteDeployment cleans up deployment id after a check that failed
// before deleting it (retrySetup).
func (c *handoverCluster) deleteDeployment(t *testing.T, id uint) error {
	t.Helper()
	return c.retrySetup(t.Logf, http.MethodDelete, fmt.Sprintf("/api/v1/deployments/%d", id), nil, 0, nil, time.Minute)
}
