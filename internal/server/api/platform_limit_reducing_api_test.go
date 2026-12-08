package api

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/featuregate"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// countingBody records whether anything read it.
type countingBody struct {
	io.Reader
	reads int
}

func (b *countingBody) Read(p []byte) (int, error) {
	b.reads++
	return b.Reader.Read(p)
}

func (*countingBody) Close() error { return nil }

// reducingRig is a locked server with an administrator, a member, one node
// with one card, and a single-node deployment of four running replicas.
type reducingRig struct {
	*tokenRig
	member            string
	dep, pd, deleting uint
}

func newReducingRig(t *testing.T) *reducingRig {
	t.Helper()
	return newLimitedRig(t, newSwitchLimiter(featuregate.Locked))
}

// newLimitedRig is the reducing rig's server, its limit answered by limiter.
func newLimitedRig(t *testing.T, limiter PlatformLimiter) *reducingRig {
	t.Helper()
	var signer *auth.TokenSigner
	rig := newTokenRig(t, func(d *Deps) { d.Extensions, signer = ExtensionDeps{Platform: limiter}, d.AuthSigner })
	t.Cleanup(func() { _ = rig.st.Close() })
	member, err := managementSessionTestToken(t, rig.st, signer, auth.Claims{Username: "member", Role: "user"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rig.st.RegisterNode("n1", store.HashToken("token"), "n1"); err != nil {
		t.Fatal(err)
	}
	ok := true
	if err := rig.st.UpdateNodeStatus("n1", proto.NodeStatus{GPUProbeOK: &ok, Sys: proto.SysInfo{RuntimeDriver: "docker"},
		GPUs: []proto.GPUInfo{{Index: 0, UUID: "GPU-n1-a", Vendor: "nvidia", PCIeBDF: "0000:3f:00.0", MemoryTotalBytes: 24 << 30, Healthy: true}}}); err != nil {
		t.Fatal(err)
	}
	node, err := rig.st.NodeByUUID("n1")
	if err != nil {
		t.Fatal(err)
	}
	dep, err := createDeployment(rig.st, &store.Deployment{Name: "plain", ServedName: "plain", State: store.DeployActive, NodeID: node.ID, Replicas: 4})
	if err != nil {
		t.Fatal(err)
	}
	for i := range 4 {
		if _, err := rig.st.CreateInstance(&store.Instance{UUID: fmt.Sprintf("r-%d", i), DeploymentID: dep.ID, NodeID: node.ID, State: proto.InstRunning}); err != nil {
			t.Fatal(err)
		}
	}
	pd, err := createDeployment(rig.st, &store.Deployment{Name: "pd", ServedName: "pd", State: store.DeployActive, NodeID: node.ID, Replicas: 2,
		Placement: `{"pd":{"mode":"vllm-nixl","roles":{"prefill":{"tp":1,"units":[{"node_uuid":"n1","gpus":[0]}]},"decode":{"tp":1,"units":[{"node_uuid":"n1","gpus":[0]}]}}}}`})
	if err != nil {
		t.Fatal(err)
	}
	deleting, err := createDeployment(rig.st, &store.Deployment{Name: "deleting", ServedName: "deleting", State: store.DeployDeleting, NodeID: node.ID, Replicas: 2})
	if err != nil {
		t.Fatal(err)
	}
	return &reducingRig{tokenRig: rig, member: member, dep: dep.ID, pd: pd.ID, deleting: deleting.ID}
}

func (r *reducingRig) replicas() int {
	r.t.Helper()
	return mustDeployment(r.t, r.st, r.dep).Replicas
}

func (r *reducingRig) scheduling() store.NodeScheduling {
	r.t.Helper()
	node, err := r.st.NodeByUUID("n1")
	if err != nil {
		r.t.Fatal(err)
	}
	return node.Scheduling
}

const (
	lockedWire      = `{"code":"PLATFORM_LOCKED","error":"this server is locked; it can be viewed, and changes and inference are refused until it is unlocked"}`
	signInWire      = `{"code":"AUTHENTICATION_REQUIRED","error":"authentication required"}`
	notFoundWire    = `{"code":"NOT_FOUND","error":"Not Found"}`
	noRowWire       = `{"code":"NOT_FOUND","error":"not found"}`
	notAllowedWire  = `{"code":"METHOD_NOT_ALLOWED","error":"Method Not Allowed"}`
	deploymentsPath = "/api/v1/deployments/"
)

// Under a limit a judged reducing write is answered as on an unlimited
// server when its body reduces, and with the limit's refusal when it does
// not; on the wire, for an administrator, a member and an anonymous caller,
// with success, validation, 404 and 405 (ADR 0091). A member may scale
// and cordon on an unlimited server, so a member's reduction is served too.
func TestReducingWritesOnTheWireUnderALimit(t *testing.T) {
	r := newReducingRig(t)
	replicas := deploymentsPath + fmt.Sprint(r.dep) + "/replicas"
	for _, tc := range []struct {
		name, bearer, method, path, body string
		status                           int
		wire                             string // the whole body, when not a resource
		replicas                         int
		scheduling                       store.NodeScheduling
	}{
		// Anonymous: the 401 an unlimited server gives, on every judged
		// route, reducing or not.
		{"an anonymous shrink", "", http.MethodPut, replicas, `{"replicas":1}`, 401, signInWire, 4, ""},
		{"an anonymous growth", "", http.MethodPut, replicas, `{"replicas":9}`, 401, signInWire, 4, ""},
		{"an anonymous cordon", "", http.MethodPut, "/api/v1/nodes/n1/scheduling", `{"scheduling":"cordoned"}`, 401, signInWire, 4, ""},
		{"an anonymous card stop", "", http.MethodPut, "/api/v1/nodes/n1/gpus/scheduling", `{"pcie_bdf":"0000:3f:00.0","scheduling":"stopped"}`, 401, signInWire, 4, ""},
		{"an anonymous unknown method", "", http.MethodPatch, replicas, `{"replicas":1}`, 401, signInWire, 4, ""},
		// A member may scale and take nodes out of service on an
		// unlimited server, so under a limit a member's growth is the
		// limit's refusal (its reductions are served below).
		{"a member's growth", r.member, http.MethodPut, replicas, `{"replicas":9}`, 403, lockedWire, 4, ""},
		{"a member's uncordon", r.member, http.MethodPut, "/api/v1/nodes/n1/scheduling", `{"scheduling":"schedulable"}`, 403, lockedWire, 4, ""},
		{"a member's unknown method", r.member, http.MethodPatch, replicas, `{"replicas":1}`, 405, notAllowedWire, 4, ""},
		{"a member's unknown route", r.member, http.MethodPut, replicas + "/more", `{"replicas":1}`, 404, notFoundWire, 4, ""},
		// An administrator: growth is refused with the limit's code.
		{"a growth", r.session, http.MethodPut, replicas, `{"replicas":9}`, 403, lockedWire, 4, ""},
		{"the same count", r.session, http.MethodPut, replicas, `{"replicas":4}`, 403, lockedWire, 4, ""},
		{"no replicas", r.session, http.MethodPut, replicas, `{"replicas":0}`, 403, lockedWire, 4, ""},
		{"a count that is not a number", r.session, http.MethodPut, replicas, `{"replicas":"1"}`, 403, lockedWire, 4, ""},
		// A key stated twice or a second JSON value is refused by the
		// guard, as the handler refuses it without a limit.
		{"a shrink then a growth in one body", r.session, http.MethodPut, replicas, `{"replicas":1,"replicas":9}`, 403, lockedWire, 4, ""},
		{"a growth followed by a shrink", r.session, http.MethodPut, replicas, `{"replicas":9}{"replicas":1}`, 403, lockedWire, 4, ""},
		// Validation of a reduction is the handler's, as without a limit.
		{"more replicas named than removed", r.session, http.MethodPut, replicas, `{"replicas":3,"remove":["r-0","r-1"]}`, 400,
			`{"code":"REPLICAS_REMOVE_TOO_MANY","error":"more instances named than replicas removed","params":{"count":2,"maximum":1}}`, 4, ""},
		{"a replica that is not this deployment's", r.session, http.MethodPut, replicas, `{"replicas":3,"remove":["r-9"]}`, 400,
			`{"code":"REPLICAS_REMOVE_INVALID","error":"a named instance does not fill a replica of this deployment","params":{"instance":"r-9"}}`, 4, ""},
		{"a card stop that names no card", r.session, http.MethodPut, "/api/v1/nodes/n1/gpus/scheduling", `{"scheduling":"stopped"}`, 400,
			`{"code":"FIELD_INVALID","error":"pcie_bdf or uuid names the card","params":{"field":"pcie_bdf"}}`, 4, ""},
		// A count for a PD deployment, or for one being deleted, is
		// answered as without a limit; a PD deployment's units are not a
		// count and are refused.
		{"a count for a PD deployment", r.session, http.MethodPut, deploymentsPath + fmt.Sprint(r.pd) + "/replicas", `{"replicas":1}`, 400,
			`{"code":"REPLICAS_BODY_SHAPE","error":"a PD deployment scales its roles with PUT /deployments/{id}/pd","params":{"want":"pd"}}`, 4, ""},
		{"units for a PD deployment", r.session, http.MethodPut, deploymentsPath + fmt.Sprint(r.pd) + "/replicas", `{"units":[{"node_uuid":"n1"}]}`, 403, lockedWire, 4, ""},
		{"a PD deployment's roles", r.session, http.MethodPut, deploymentsPath + fmt.Sprint(r.pd) + "/pd", `{"roles":{}}`, 403, lockedWire, 4, ""},
		{"a count for a deployment being deleted", r.session, http.MethodPut, deploymentsPath + fmt.Sprint(r.deleting) + "/replicas", `{"replicas":1}`, 409,
			`{"code":"DEPLOYMENT_DELETING","error":"the deployment is being deleted"}`, 4, ""},
		// 404 and 405 are the router's and the handler's, as without a
		// limit.
		{"a shrink of no deployment", r.session, http.MethodPut, deploymentsPath + "9999/replicas", `{"replicas":1}`, 404, noRowWire, 4, ""},
		{"a cordon of no node", r.session, http.MethodPut, "/api/v1/nodes/none/scheduling", `{"scheduling":"cordoned"}`, 404, noRowWire, 4, ""},
		{"an unknown method", r.session, http.MethodPatch, replicas, `{"replicas":1}`, 405, notAllowedWire, 4, ""},
		{"an unknown route", r.session, http.MethodPut, replicas + "/more", `{"replicas":1}`, 404, notFoundWire, 4, ""},
		// Success. Naming which replicas go while lowering the count is a
		// reduction: the named one drains.
		{"a shrink naming the replica that goes", r.session, http.MethodPut, replicas, `{"replicas":3,"remove":["r-1"]}`, 200, "", 3, ""},
		{"a shrink followed by a growth", r.session, http.MethodPut, replicas, `{"replicas":2}{"replicas":9}`, 403, lockedWire, 3, ""},
		{"a member's growth then shrink in one body", r.member, http.MethodPut, replicas, `{"replicas":9,"replicas":1}`, 403, lockedWire, 3, ""},
		{"a shrink", r.session, http.MethodPut, replicas, `{"replicas":2}`, 200, "", 2, ""},
		{"a member's shrink", r.member, http.MethodPut, replicas, `{"replicas":1}`, 200, "", 1, ""},
		// A key matches its field in any case, for the guard and the
		// handler alike.
		{"an uncordon spelled otherwise", r.session, http.MethodPut, "/api/v1/nodes/n1/scheduling", `{"SCHEDULING":"schedulable"}`, 403, lockedWire, 1, ""},
		{"a member's cordon spelled otherwise", r.member, http.MethodPut, "/api/v1/nodes/n1/scheduling", `{"Scheduling":"cordoned"}`, 200, "", 1, store.NodeCordoned},
		{"a drain", r.session, http.MethodPut, "/api/v1/nodes/n1/scheduling", `{"scheduling":"draining"}`, 200, "", 1, store.NodeDraining},
		{"an uncordon", r.session, http.MethodPut, "/api/v1/nodes/n1/scheduling", `{"scheduling":"schedulable"}`, 403, lockedWire, 1, store.NodeDraining},
		{"a card stop", r.session, http.MethodPut, "/api/v1/nodes/n1/gpus/scheduling", `{"pcie_bdf":"0000:3f:00.0","scheduling":"stopped"}`, 200, "", 1, store.NodeDraining},
		{"a card made schedulable", r.session, http.MethodPut, "/api/v1/nodes/n1/gpus/scheduling", `{"pcie_bdf":"0000:3f:00.0","scheduling":"schedulable"}`, 403, lockedWire, 1, store.NodeDraining},
	} {
		rec := r.do(tc.bearer, tc.method, tc.path, tc.body)
		if rec.Code != tc.status {
			t.Fatalf("%s: %s %s %s = %d %s, want %d", tc.name, tc.method, tc.path, tc.body, rec.Code, rec.Body.String(), tc.status)
		}
		if got := strings.TrimSpace(rec.Body.String()); tc.wire != "" && got != tc.wire {
			t.Errorf("%s: body = %s, want %s", tc.name, got, tc.wire)
		}
		if got := r.replicas(); got != tc.replicas {
			t.Fatalf("%s: replicas = %d, want %d", tc.name, got, tc.replicas)
		}
		if got := r.scheduling(); got != tc.scheduling {
			t.Fatalf("%s: node scheduling = %q, want %q", tc.name, got, tc.scheduling)
		}
	}
	if got := instanceStates(t, r.st, "r-0", "r-1", "r-2", "r-3"); got["r-1"] != proto.InstDraining || got["r-0"] != proto.InstRunning {
		t.Fatalf("instances = %v, want r-1 draining as named and r-0 running", got)
	}
	card, err := r.st.NodeWithGPUs("n1")
	if err != nil || len(card.GPUs) != 1 || !card.GPUs[0].SchedulingStopped {
		t.Fatalf("card after stopping = %+v, %v", card, err)
	}
}

// A limited server authenticates a judged write's caller before it reads
// the body: an anonymous request, or one with a session nobody issued, is
// answered 401 and its body is never read. An authenticated one is read.
func TestReducingWritesAuthenticateBeforeReadingTheBody(t *testing.T) {
	r := newReducingRig(t)
	for _, tc := range []struct {
		name, bearer, path, body string
		status                   int
		read                     bool
	}{
		{"anonymous", "", deploymentsPath + fmt.Sprint(r.dep) + "/replicas", `{"replicas":1}`, 401, false},
		{"anonymous on a node", "", "/api/v1/nodes/n1/scheduling", `{"scheduling":"cordoned"}`, 401, false},
		{"anonymous on a card", "", "/api/v1/nodes/n1/gpus/scheduling", `{"pcie_bdf":"0000:3f:00.0","scheduling":"stopped"}`, 401, false},
		{"a token nobody issued", "gwp_unknown", deploymentsPath + fmt.Sprint(r.dep) + "/replicas", `{"replicas":1}`, 401, false},
		{"an administrator", r.session, deploymentsPath + fmt.Sprint(r.dep) + "/replicas", `{"replicas":9}`, 403, true},
	} {
		body := &countingBody{Reader: strings.NewReader(tc.body)}
		req := httptest.NewRequest(http.MethodPut, tc.path, nil)
		req.Body = body
		if tc.bearer != "" {
			req.Header.Set("Authorization", "Bearer "+tc.bearer)
		}
		rec := httptest.NewRecorder()
		r.h.ServeHTTP(rec, req)
		if rec.Code != tc.status {
			t.Fatalf("%s: %d %s, want %d", tc.name, rec.Code, rec.Body.String(), tc.status)
		}
		if read := body.reads > 0; read != tc.read {
			t.Errorf("%s: body read %d times, want read %t", tc.name, body.reads, tc.read)
		}
	}
}
