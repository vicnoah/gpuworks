package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

// The node page says whether the node can enforce container limits, from
// its live session, as literal wire JSON: supported when its agent
// advertised the capability, unsupported with the reason the agent gave and
// the node's runtime the reason's copy names, unsupported with
// AGENT_UPGRADE_REQUIRED for an agent too old to say, and
// unknown while the node is offline. The list does not carry it.
func TestNodeAPICarriesContainerLimitEnforcementAsWireJSON(t *testing.T) {
	st, err := store.Open(memdb.DSN(t, "node_container_limits"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	signer, err := auth.NewTokenSigner("node-container-limits", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := managementSessionTestToken(t, st, signer, auth.Claims{Username: "admin", Role: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	for _, uuid := range []string{"docker", "runveil", "old", "offline"} {
		if _, err := st.RegisterNode(uuid, store.HashToken(uuid), uuid); err != nil {
			t.Fatal(err)
		}
	}
	// The runtime the node reported in its status, as the agent sends it.
	if err := st.UpdateNodeStatus("runveil", proto.NodeStatus{Sys: proto.SysInfo{RuntimeDriver: "runveil"}}); err != nil {
		t.Fatal(err)
	}
	caps := map[string][]string{
		"docker":  {proto.CapLaunchResourceLimits, proto.CapCardChecks},
		"runveil": {proto.CapCardChecks},
		"old":     {proto.CapCardChecks},
		// An offline node's session is gone; whatever it last had is not
		// asked.
		"offline": {proto.CapLaunchResourceLimits},
	}
	runtime := &fakeNodeRuntime{limitsUnavailable: map[string]string{"runveil": proto.ErrorResourceLimitsRuntimeUnsupported}}
	router := Router(Deps{Store: st, AuthSigner: signer, NodeRuntime: runtime,
		Online:   func(uuid string) bool { return uuid != "offline" },
		NodeCaps: func(uuid string) []string { return caps[uuid] }})
	get := func(path string) []byte {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+admin)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d %s", path, rec.Code, rec.Body)
		}
		return rec.Body.Bytes()
	}
	for uuid, want := range map[string]string{
		"docker":  `{"status":"supported"}`,
		"runveil": `{"status":"unsupported","code":"RESOURCE_LIMITS_RUNTIME_UNSUPPORTED","params":{"runtime":"runveil"}}`,
		"old":     `{"status":"unsupported","code":"AGENT_UPGRADE_REQUIRED"}`,
		"offline": `{"status":"unknown"}`,
	} {
		var node map[string]json.RawMessage
		if err := json.Unmarshal(get("/api/v1/nodes/"+uuid), &node); err != nil {
			t.Fatal(err)
		}
		if got := string(node["container_resource_limits"]); got != want {
			t.Errorf("%s container_resource_limits = %s, want %s", uuid, got, want)
		}
	}
	var list struct {
		Items []map[string]json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(get("/api/v1/nodes"), &list); err != nil {
		t.Fatal(err)
	}
	for _, item := range list.Items {
		if raw, present := item["container_resource_limits"]; present {
			t.Fatalf("the node list carries container_resource_limits %s", raw)
		}
	}
}
