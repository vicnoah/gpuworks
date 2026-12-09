package credentialrotation

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/provision"
)

// rowNodeAccess is B6: adding a node over SSH and the node's stored SSH
// access, on bare hosts (recordingSSHD.bare) the server reaches over SSH:
// one the precheck logs in to, another the stored access points at.
// The install itself is not in this row: it runs the install script on the
// host. Before the rotation the precheck logs in with the platform key and
// with an operator's own key, and the peer node is given the operator's key
// as its SSH access. After it:
//   - the precheck with the operator's key answers what it answered before,
//     logged in with that key only;
//   - with the platform key, a host that authorized only the old key refuses
//     the server, which offers the new key only (ADR 0035); once the
//     operator authorizes the new key the precheck answers what it answered
//     before, logged in with the new key only;
//   - the peer node's stored access is the one saved before, and deleting
//     it removes it.
func (w *world) rowNodeAccess() row {
	host := newRecordingSSHD(w.t)
	host.bareHost()
	// accessHost is where the peer node's stored access points: another
	// bare host, so the precheck's existing-node check on host stays as it
	// was before any node pointed at it.
	accessHost := newRecordingSSHD(w.t)
	accessHost.bareHost()
	operator, err := provision.GeneratePlatformKey("credential-rotation-operator")
	if err != nil {
		w.t.Fatal(err)
	}
	target := fmt.Sprintf("%s@127.0.0.1:%d", host.user, host.port)
	peer := w.node(peerNode).UUID
	type report struct {
		Checks []provision.CheckResult `json:"checks"`
	}
	// precheck runs one precheck with auth and returns each check's status,
	// and the SSH login check: ssh_auth once logged in, ssh when the login
	// itself failed.
	precheck := func(t *testing.T, auth map[string]any) (map[string]string, provision.CheckResult) {
		t.Helper()
		body := map[string]any{"target": target}
		maps.Copy(body, auth)
		var out report
		decode(t, w.call(t, w.admin, http.MethodPost, "/api/v1/nodes/precheck", body, http.StatusOK), &out)
		statuses := map[string]string{}
		var login provision.CheckResult
		for _, c := range out.Checks {
			statuses[c.ID] = c.Status
			if c.ID == provision.CheckIDSSHAuth || c.ID == provision.CheckIDSSH && login.ID == "" {
				login = c
			}
		}
		if login.ID == "" {
			t.Fatalf("the precheck has no %s or %s check: %+v", provision.CheckIDSSHAuth, provision.CheckIDSSH, out.Checks)
		}
		return statuses, login
	}
	platformAuth := map[string]any{"auth_mode": provision.AuthPlatformKey}
	operatorAuth := map[string]any{"auth_mode": provision.AuthPrivateKey, "private_key_pem": operator.PrivatePEM}
	// loggedInWith runs a precheck with auth and holds that it logged in
	// offering and using only fingerprint, and answered want when given.
	loggedInWith := func(t *testing.T, auth map[string]any, fingerprint string, want map[string]string) map[string]string {
		t.Helper()
		mark := host.mark()
		statuses, login := precheck(t, auth)
		offered, accepted, _ := host.since(mark)
		if login.Status != "pass" || len(accepted) == 0 || slices.ContainsFunc(offered, func(f string) bool { return f != fingerprint }) || slices.ContainsFunc(accepted, func(f string) bool { return f != fingerprint }) {
			t.Fatalf("the precheck's login = %+v; it offered %v and logged in with %v, want only %s", login, offered, accepted, fingerprint)
		}
		if want != nil && !maps.Equal(statuses, want) {
			t.Fatalf("the precheck answers %v, before the rotation %v", statuses, want)
		}
		return statuses
	}
	type access struct {
		Host          string `json:"host"`
		Port          int    `json:"port"`
		User          string `json:"user"`
		HasPassword   bool   `json:"has_password"`
		HasPrivateKey bool   `json:"has_private_key"`
		AuthMode      string `json:"auth_mode"`
	}
	stored := func(t *testing.T) access {
		t.Helper()
		var out access
		decode(t, w.call(t, w.admin, http.MethodGet, "/api/v1/nodes/"+peer+"/ssh", nil, http.StatusOK), &out)
		return out
	}
	var oldFingerprint string
	var byPlatform, byOperator map[string]string
	var saved access
	return row{cell: "B6",
		before: func(t *testing.T) {
			var key struct {
				Fingerprint string `json:"fingerprint"`
				PublicKey   string `json:"public_key"`
			}
			decode(t, w.call(t, w.admin, http.MethodGet, "/api/v1/ssh-key", nil, http.StatusOK), &key)
			oldFingerprint = key.Fingerprint
			host.authorize(t, key.PublicKey)
			host.authorize(t, operator.PublicKey)
			accessHost.authorize(t, operator.PublicKey)
			byPlatform = loggedInWith(t, platformAuth, oldFingerprint, nil)
			byOperator = loggedInWith(t, operatorAuth, operator.Fingerprint, nil)
			// With the operator's key the precheck also looks for the
			// platform key on the host (platform_key); the platform-key
			// precheck has no need to. Every other check answers the same.
			withoutPresence := maps.Clone(byOperator)
			delete(withoutPresence, provision.CheckIDPlatformKey)
			if !maps.Equal(byPlatform, withoutPresence) {
				t.Fatalf("the precheck answers %v with the platform key and %v with the operator's", byPlatform, byOperator)
			}

			var put struct {
				AuthMode string                 `json:"auth_mode"`
				Probe    *provision.ProbeResult `json:"probe"`
			}
			mark := accessHost.mark()
			decode(t, w.call(t, w.admin, http.MethodPut, "/api/v1/nodes/"+peer+"/ssh", map[string]any{"host": "127.0.0.1", "port": accessHost.port, "user": accessHost.user,
				"auth_mode": provision.AuthPrivateKey, "private_key_pem": operator.PrivatePEM, "probe": true}, http.StatusOK), &put)
			if put.AuthMode != provision.AuthPrivateKey || put.Probe == nil || !put.Probe.Reachable || put.Probe.AgentInstalled {
				t.Fatalf("the peer node's SSH access = %+v (probe %+v), want the operator's key, the bare host reached", put, put.Probe)
			}
			if _, accepted, _ := accessHost.since(mark); len(accepted) == 0 || slices.ContainsFunc(accepted, func(f string) bool { return f != operator.Fingerprint }) {
				t.Fatalf("saving the peer node's access logged in with %v, want only %s", accepted, operator.Fingerprint)
			}
			saved = stored(t)
			if saved.Host != "127.0.0.1" || saved.Port != accessHost.port || saved.User != accessHost.user || saved.AuthMode != provision.AuthPrivateKey || !saved.HasPrivateKey || saved.HasPassword {
				t.Fatalf("the peer node's stored access = %+v", saved)
			}
		},
		after: func(t *testing.T, r rotation) {
			if r.oldFingerprint != oldFingerprint {
				t.Fatalf("the rotation replaced %s, the host trusts %s", r.oldFingerprint, oldFingerprint)
			}
			loggedInWith(t, operatorAuth, operator.Fingerprint, byOperator)

			// The host trusts only the old platform key: the server offers
			// the new one only, and is refused.
			mark := host.mark()
			if _, login := precheck(t, platformAuth); login.Status != "fail" || login.Code != messages.CheckSSHAuthRejected {
				t.Fatalf("the platform-key precheck through a host that trusts only the old key = %+v, want %s", login, messages.CheckSSHAuthRejected)
			}
			if offered, accepted, _ := host.since(mark); len(offered) == 0 || slices.Contains(offered, oldFingerprint) || slices.Contains(accepted, r.newFingerprint) || slices.Contains(accepted, oldFingerprint) {
				t.Fatalf("after the rotation the platform-key precheck offered %v and logged in with %v", offered, accepted)
			}
			host.authorize(t, strings.TrimSpace(r.newPublicKey))
			loggedInWith(t, platformAuth, r.newFingerprint, byPlatform)

			if now := stored(t); now != saved {
				t.Fatalf("the peer node's stored access is %+v, %+v before the rotation", now, saved)
			}
			var deleted struct {
				Status string `json:"status"`
			}
			decode(t, w.call(t, w.admin, http.MethodDelete, "/api/v1/nodes/"+peer+"/ssh", nil, http.StatusOK), &deleted)
			if deleted.Status != "deleted" {
				t.Fatalf("deleting the peer node's access = %+v", deleted)
			}
			w.call(t, w.admin, http.MethodGet, "/api/v1/nodes/"+peer+"/ssh", nil, http.StatusNotFound)
		},
	}
}
