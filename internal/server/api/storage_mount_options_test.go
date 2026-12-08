package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/storagerules"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

// Each node row of a storage carries the mount_options check, derived from
// what the node reported it mounted with and the storage's options now, with
// the defaults both ends take from storagerules (ADR 0116 decisions 2 and 3).
// A storage with no options and one with vers=4.1 both pass on a node that
// mounted them as the agent would now.
func TestStorageNodeRowsCarryTheMountOptionsCheck(t *testing.T) {
	st, err := store.Open(memdb.DSN(t, ""), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	node := func(name string, online bool) *store.Node {
		t.Helper()
		n, err := st.RegisterNode(name, store.HashToken(name), name)
		if err != nil {
			t.Fatal(err)
		}
		if online {
			if err := st.SetNodeState(n.UUID, store.NodeStateOnline); err != nil {
				t.Fatal(err)
			}
		}
		return n
	}
	current, outdated, unknown, failed, offline, existing := node("current", true), node("outdated", true), node("unknown", true),
		node("failed", true), node("offline", false), node("existing", true)
	archive, err := st.CreateStorage(&store.Storage{Name: "archive", Type: proto.StorageNFS, Enabled: true, AllNodes: true,
		Path: "/mnt/archive", Export: "nas.example:/archive", MountOptions: "vers=4.1"},
		[]store.StorageNode{{NodeID: existing.ID, OverrideOnly: true, Existing: true}})
	if err != nil {
		t.Fatal(err)
	}
	plain, err := st.CreateStorage(&store.Storage{Name: "plain", Type: proto.StorageNFS, Enabled: true, AllNodes: true,
		Path: "/mnt/plain", Export: "nas.example:/plain"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Saved before the options were limited to 255 characters.
	legacy, err := st.CreateStorage(&store.Storage{Name: "legacy", Type: proto.StorageNFS, Enabled: true, AllNodes: true,
		Path: "/mnt/legacy", Export: "nas.example:/legacy", MountOptions: longOptions(storagerules.MaxMountOptionsLen + 1)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := st.CreateStorage(&store.Storage{Name: "dir", Type: proto.StorageSharedDir, Enabled: true, AllNodes: true, Path: "/opt/shared"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	report := func(n *store.Node, archiveState, archiveOptions string) {
		t.Helper()
		if err := st.ApplyStorageStatus(n.ID, proto.StorageStatusReport{Storages: []proto.StorageStatus{
			{ID: archive.ID, State: archiveState, Path: "/mnt/archive", Writable: true, MountOptions: archiveOptions},
			{ID: plain.ID, State: proto.StorageStateReady, Path: "/mnt/plain", Writable: true, MountOptions: "rw,noatime"},
			{ID: dir.ID, State: proto.StorageStateReady, Path: "/opt/shared", Writable: true},
			{ID: legacy.ID, State: proto.StorageStateReady, Path: "/mnt/legacy", Writable: true, MountOptions: "rw,noatime"},
		}}); err != nil {
			t.Fatal(err)
		}
	}
	report(current, proto.StorageStateReady, "rw,vers=4.1,noatime")
	report(outdated, proto.StorageStateReady, "rw,noatime")
	report(unknown, proto.StorageStateReady, "")
	report(failed, proto.StorageStateFailed, "")
	report(offline, proto.StorageStateReady, "rw,noatime")
	report(existing, proto.StorageStateReady, "")

	signer, token := roleTestToken(t, st, "member")
	router := Router(Deps{Store: st, AuthSigner: signer})
	checks := func(id uint) map[string]string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/v1/storages/%d?all_nodes=1", id), nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET storage %d = %d %s", id, rec.Code, rec.Body)
		}
		var body struct {
			Nodes struct {
				All []struct {
					NodeName string          `json:"node_name"`
					Checks   json.RawMessage `json:"checks"`
				} `json:"all"`
			} `json:"nodes"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, row := range body.Nodes.All {
			out[row.NodeName] = string(row.Checks)
		}
		return out
	}
	na := `[{"id":"mount_options","status":"na"}]`
	pass := `[{"id":"mount_options","status":"pass"}]`
	skip := func(code, message string) string {
		return `[{"id":"mount_options","status":"skip","message":{"code":"` + code + `","message":"` + message + `"}}]`
	}
	want := map[string]string{
		"current": pass,
		"outdated": `[{"id":"mount_options","status":"warn","message":{"code":"` + messages.CheckStorageMountOptionsOutdated +
			`","params":{"mounted":"rw,noatime","wanted":"rw,vers=4.1,noatime"},"message":"the node mounted the storage with rw,noatime; its options are now rw,vers=4.1,noatime"}}]`,
		"unknown":  skip(messages.CheckStorageMountOptionsUnknown, "the node did not report the options it mounted the storage with"),
		"failed":   skip(messages.CheckStorageMountOptionsNotMounted, "the storage is not mounted on the node"),
		"offline":  skip(messages.CheckStorageMountOptionsNodeOffline, "the node is offline; only its last report is known"),
		"existing": na,
	}
	got := checks(archive.ID)
	for name, w := range want {
		if got[name] != w {
			t.Errorf("archive on %s: checks = %s\n want %s", name, got[name], w)
		}
	}
	for name, c := range checks(plain.ID) {
		w := pass
		switch name {
		case "offline":
			w = skip(messages.CheckStorageMountOptionsNodeOffline, "the node is offline; only its last report is known")
		case "existing":
			w = pass // the override names the archive storage only
		}
		if c != w {
			t.Errorf("plain on %s: checks = %s, want %s", name, c, w)
		}
	}
	// Its effective options are longer than a report holds: never compared,
	// whatever a node (an older mount with short options here) reported.
	tooLong := skip(messages.CheckStorageMountOptionsUnknown, store.ErrMountOptionsTooLong.Error())
	if c := checks(legacy.ID)["current"]; c != tooLong {
		t.Errorf("legacy storage with long options: checks = %s, want %s", c, tooLong)
	}
	for name, c := range checks(dir.ID) {
		if c != na {
			t.Errorf("shared directory on %s: checks = %s, want na", name, c)
		}
	}
	if c := checks(st.DefaultLocalStorageID())["current"]; c != na {
		t.Errorf("local storage: checks = %s, want na", c)
	}
}
