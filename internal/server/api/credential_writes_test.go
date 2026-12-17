package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// The writes a recoverable token may make that answer with the entry -
// editing a Kubernetes entry, changing its node pools, editing a Slurm entry
// - project the entry as the reads do: a recoverable token gets no
// enrollment token and none of the commands that carry it; a write token
// gets them. An edit that needs the manifest applied again still says so to
// a recoverable token, with no command (GWKS-1020).
//
//	go test ./internal/server/api -run '^TestEditsAnswerARecoverableTokenWithoutTheEnrollmentToken$' -count=1
func TestEditsAnswerARecoverableTokenWithoutTheEnrollmentToken(t *testing.T) {
	rig := newKubeSourceRig(t)
	t.Cleanup(func() { _ = rig.st.Close() })
	hand := rig.do(rig.session, http.MethodPost, "/api/v1/kube/clusters", `{"name":"hand","server_url":"https://gw.example","node_selector":"gpu=a"}`)
	if hand.Code != http.StatusCreated {
		t.Fatalf("create by hand = %d %s", hand.Code, hand.Body)
	}
	handUUID := decodeKube[map[string]any](t, hand)["uuid"].(string)
	handRow, err := rig.st.KubeClusterByUUID(handUUID)
	if err != nil {
		t.Fatal(err)
	}
	cloudUUID, cloudToken := rig.createFromPools("ack", "np-1")
	slurmUUID, slurmToken, _ := createSlurm(t, rig.tokenRig, slurmCreateBody)
	slurmFields := []string{"setup_command", "check_command", "remove_command", "uninstall_agents_command"}

	for _, c := range []struct {
		name, bearer string
		offered      bool
	}{
		{"recoverable_token", rig.mint("recoverable"), false},
		{"write_token", rig.mint("write"), true},
	} {
		put := func(path, body string) map[string]any {
			t.Helper()
			rec := rig.do(c.bearer, http.MethodPut, path, body)
			if rec.Code != http.StatusOK {
				t.Fatalf("%s PUT %s = %d %s", c.name, path, rec.Code, rec.Body)
			}
			var out map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
			return out
		}
		fields := func(path string, entry map[string]any, token string, names ...string) {
			t.Helper()
			for _, f := range names {
				v, present := entry[f]
				if present != c.offered {
					t.Errorf("%s PUT %s: %s present = %v, want %v", c.name, path, f, present, c.offered)
				}
				if present && !strings.Contains(fmt.Sprint(v), token) {
					t.Errorf("%s PUT %s: %s = %v does not carry the enrollment token", c.name, path, f, v)
				}
			}
			body, _ := json.Marshal(entry)
			if handed := strings.Contains(string(body), token); handed != c.offered {
				t.Errorf("%s PUT %s: the enrollment token is in the answer = %v, want %v", c.name, path, handed, c.offered)
			}
		}

		// An edit of the selector changes the manifest: it is due again.
		path := "/api/v1/kube/clusters/" + handUUID
		edit := put(path, fmt.Sprintf(`{"node_selector":"gpu=%s"}`, c.name))
		cluster, _ := edit["cluster"].(map[string]any)
		fields(path, edit, handRow.Token)
		fields(path, cluster, handRow.Token, "apply_command")
		if _, present := cluster["verify_command"]; present != c.offered {
			t.Errorf("%s PUT %s: verify_command present = %v, want %v", c.name, path, present, c.offered)
		}
		if edit["reapply"] != true {
			t.Errorf("%s PUT %s: reapply = %v, want true", c.name, path, edit["reapply"])
		}
		commands, _ := edit["commands"].([]any)
		switch {
		case commands == nil:
			t.Errorf("%s PUT %s: commands = %v, want a list", c.name, path, edit["commands"])
		case !c.offered && len(commands) != 0:
			t.Errorf("%s PUT %s: commands = %q, want none without the apply command", c.name, path, commands)
		case c.offered && (len(commands) != 1 || !strings.HasPrefix(fmt.Sprint(commands[0]), "kubectl delete priorityclass ") ||
			!strings.HasSuffix(fmt.Sprint(commands[0]), " && "+fmt.Sprint(cluster["apply_command"]))):
			t.Errorf("%s PUT %s: commands = %q, want the PriorityClass delete and the apply command", c.name, path, commands)
		}

		path = "/api/v1/kube/clusters/" + cloudUUID + "/pools"
		fields(path, put(path, `{"provider_pool_ids":["np-1","np-2"]}`), cloudToken, "apply_command")

		path = "/api/v1/slurm/clusters/" + slurmUUID
		edited := put(path, fmt.Sprintf(`{"name":"slurm-%s"}`, c.name))
		entry, _ := edited["cluster"].(map[string]any)
		fields(path, entry, slurmToken, slurmFields...)
		body, _ := json.Marshal(edited)
		if handed := strings.Contains(string(body), slurmToken); handed != c.offered {
			t.Errorf("%s PUT %s: the enrollment token is in the answer = %v, want %v", c.name, path, handed, c.offered)
		}
	}
}
