package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// agentRefusal is an agent's coded refusal as the hub hands it on: a product
// error wrapping the proto.RPCError (hub.remoteRPCError).
func agentRefusal(code, detail string) error {
	coded := proto.RPCErrorFromWire(code, detail, nil)
	return messages.WrapProductError(code, detail, nil, coded)
}

func TestDirectoryRemovalRechecksOperatorFilesBeforeDeleting(t *testing.T) {
	for _, target := range []string{"node", "storage"} {
		for _, tc := range []struct {
			name, acquisition, state string
			inspect, remove          bool
			inspectErr               error
			// gone: the directory is no longer there, so only the record goes.
			gone bool
			// code is the refusal's code when the record stays.
			code string
		}{
			{name: "incomplete registered directory keeps files", acquisition: proto.ModelAcquireRegistered, state: proto.MFRegistered, inspect: true},
			{name: "incomplete imported directory keeps files", acquisition: proto.ModelAcquireImported, state: proto.MFPresent, inspect: true},
			{name: "complete directory is removed", acquisition: proto.ModelAcquireRegistered, state: proto.MFRegistered, inspect: true, remove: true},
			{name: "download skips inspection", acquisition: proto.ModelAcquireDownload, state: proto.MFPresent, remove: true},
			{name: "copy skips inspection", acquisition: proto.ModelAcquireCopy, state: proto.MFPresent, remove: true},
			{name: "absent operator row skips inspection", acquisition: proto.ModelAcquireImported, state: proto.MFAbsent, remove: true},
			{name: "older agent removes nothing and asks for an upgrade", acquisition: proto.ModelAcquireImported, state: proto.MFPresent, inspect: true,
				inspectErr: proto.UnknownRPCMethod(proto.RPCModelInspectDir), code: messages.ErrorAgentUpgradeRequired},
			{name: "inspection error keeps record", acquisition: proto.ModelAcquireRegistered, state: proto.MFRegistered, inspect: true, inspectErr: errors.New("inspection unavailable")},
			{name: "vanished registered directory drops the record", acquisition: proto.ModelAcquireRegistered, state: proto.MFRegistered, inspect: true,
				inspectErr: agentRefusal(proto.ErrorPathNotFound, "stat /models/custom: no such file or directory"), gone: true},
			{name: "missing imported directory drops the record", acquisition: proto.ModelAcquireImported, state: proto.MFMissing, inspect: true,
				inspectErr: agentRefusal(proto.ErrorPathNotFound, "stat /mnt/gpuworks/team-nfs/custom: no such file or directory"), gone: true},
		} {
			t.Run(target+"/"+tc.name, func(t *testing.T) {
				r := newSaveToRig(t)
				file := &store.ModelFile{ModelID: r.model.ID, NodeID: r.node.ID, StorageID: r.st.DefaultLocalStorageID(), Path: "/models/custom", State: tc.state, Acquisition: tc.acquisition}
				host := file.Path
				inspectParams := map[string]any{"path": host}
				removal := proto.RPCModelEvict
				var removeParams any = map[string]string{"path": host}
				url := fmt.Sprintf("/api/v1/models/%d/nodes/%s", r.model.ID, r.node.UUID)
				var wantCalls []string
				if target == "storage" {
					r.nfsState(t, proto.StorageStateReady, true)
					file.NodeID, file.StorageID, file.Path = 0, r.nfs.ID, "custom"
					host = r.nfs.Path + "/custom"
					inspectParams = map[string]any{"storage_id": r.nfs.ID, "path": host}
					removal = proto.RPCStorageRemove
					removeParams = proto.StorageRemoveParams{StorageID: r.nfs.ID, RelPath: file.Path}
					url = fmt.Sprintf("/api/v1/models/%d/storages/%d", r.model.ID, r.nfs.ID)
					wantCalls = append(wantCalls, proto.RPCStoragePeers)
				}
				if tc.inspect {
					wantCalls = append(wantCalls, proto.RPCModelInspectDir)
				}
				if tc.remove {
					wantCalls = append(wantCalls, removal)
				}
				row, err := r.st.UpsertModelFile(file)
				if err != nil {
					t.Fatal(err)
				}
				var calls []string
				router, token := modelEvictionRouter(t, r.st, func(_ context.Context, uuid, method string, params any) (json.RawMessage, error) {
					calls = append(calls, method)
					if uuid != r.node.UUID {
						t.Fatalf("RPC %s sent to %s", method, uuid)
					}
					switch method {
					case proto.RPCStoragePeers:
						if target != "storage" || params.(proto.StoragePeersParams).StorageID != r.nfs.ID {
							t.Fatalf("unexpected storage peers request: %+v", params)
						}
						return json.RawMessage(`{"peers":[]}`), nil
					case proto.RPCModelInspectDir:
						if !tc.inspect || !reflect.DeepEqual(params, inspectParams) {
							t.Fatalf("unexpected inspect request: %+v", params)
						}
						if tc.inspectErr != nil {
							return nil, tc.inspectErr
						}
						report := unverifiedReport
						if tc.remove {
							report = recognizedReport
						}
						return inspectionAnswer(t, host, 4096, report), nil
					case removal:
						if !tc.remove || !reflect.DeepEqual(params, removeParams) {
							t.Fatalf("unexpected %s request: %+v", method, params)
						}
						return json.RawMessage(`{}`), nil
					default:
						t.Fatalf("unexpected RPC %s", method)
						return nil, proto.UnknownRPCMethod(method)
					}
				})
				w := modelEvictionRequest(t, router, token, url)
				if !reflect.DeepEqual(calls, wantCalls) {
					t.Fatalf("RPCs = %v, want %v (response %d %s)", calls, wantCalls, w.Code, w.Body)
				}
				got, err := r.st.ModelFileAt(store.FileRef{ModelID: row.ModelID, NodeID: row.NodeID, StorageID: row.StorageID})
				if tc.inspectErr != nil && !tc.gone {
					if w.Code != http.StatusConflict || err != nil || got.ID != row.ID || got.State != row.State || got.Path != row.Path {
						t.Fatalf("inspection error: response %d %s, row %+v, err %v", w.Code, w.Body, got, err)
					}
					var refusal struct{ Code string }
					if err := json.Unmarshal(w.Body.Bytes(), &refusal); err != nil || tc.code != "" && refusal.Code != tc.code {
						t.Fatalf("refusal = %s (%v), want code %q", w.Body, err, tc.code)
					}
					return
				}
				if w.Code != http.StatusOK || !errors.Is(err, store.ErrNotFound) {
					t.Fatalf("removal: response %d %s, row %+v, err %v", w.Code, w.Body, got, err)
				}
				var body map[string]json.RawMessage
				if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
					t.Fatal(err)
				}
				kept, present := body["files_kept"]
				if (tc.remove || tc.gone) && present || !tc.remove && !tc.gone && string(kept) != "true" {
					t.Fatalf("remove=%v gone=%v, files_kept=%s", tc.remove, tc.gone, kept)
				}
			})
		}
	}
}

func TestDeleteModelInStorageWithoutAMountPathKeepsTheImportedRow(t *testing.T) {
	r := newSaveToRig(t)
	if err := r.st.ApplyStorageStatus(r.node.ID, proto.StorageStatusReport{Storages: []proto.StorageStatus{
		{ID: r.nfs.ID, State: proto.StorageStateReady, Writable: true},
	}}); err != nil {
		t.Fatal(err)
	}
	row, err := r.st.UpsertModelFile(&store.ModelFile{ModelID: r.model.ID, StorageID: r.nfs.ID,
		Path: "custom", State: proto.MFPresent, Acquisition: proto.ModelAcquireImported})
	if err != nil {
		t.Fatal(err)
	}
	router, token := modelEvictionRouter(t, r.st, func(_ context.Context, node, method string, params any) (json.RawMessage, error) {
		if node != r.node.UUID || method != proto.RPCStoragePeers || params.(proto.StoragePeersParams).StorageID != r.nfs.ID {
			t.Fatalf("unexpected call to %s: %s %+v", node, method, params)
		}
		return json.RawMessage(`{"peers":[]}`), nil
	})
	w := modelEvictionRequest(t, router, token, fmt.Sprintf("/api/v1/models/%d/storages/%d", r.model.ID, r.nfs.ID))
	var refusal struct {
		Code   string
		Params map[string]string
	}
	if err := json.Unmarshal(w.Body.Bytes(), &refusal); err != nil || w.Code != http.StatusConflict ||
		refusal.Code != ErrorStorageUnavailableOnNode || refusal.Params["node"] != r.node.UUID || refusal.Params["storage"] != r.nfs.Name {
		t.Fatalf("missing mount: %d %s (%v)", w.Code, w.Body, err)
	}
	if _, err := r.st.ModelFileByID(row.ID); err != nil {
		t.Fatal(err)
	}
}

// A forced import may have gone through a newer agent while the storage's
// first writer still runs an older one: the deletion inspects, and removes,
// through a writer that can inspect, and removes nothing when none can.
func TestStorageDeletionInspectsThroughAWriterThatCan(t *testing.T) {
	for _, tc := range []struct {
		name       string
		newerAgent bool
		// unresolved: the first writer reports no mount path, so the
		// directory cannot be named there and it is skipped uninspected.
		unresolved bool
	}{
		{name: "second writer inspects and removes", newerAgent: true},
		{name: "no writer can inspect", newerAgent: false},
		{name: "writer without a mount path is skipped", newerAgent: true, unresolved: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSaveToRig(t)
			if tc.unresolved {
				if err := r.st.ApplyStorageStatus(r.node.ID, proto.StorageStatusReport{Storages: []proto.StorageStatus{
					{ID: r.nfs.ID, State: proto.StorageStateReady, Writable: true},
				}}); err != nil {
					t.Fatal(err)
				}
			} else {
				r.nfsState(t, proto.StorageStateReady, true)
			}
			second, err := r.st.RegisterNode("gpu-b", store.HashToken("b"), "gpu-b")
			if err != nil {
				t.Fatal(err)
			}
			if err := r.st.ApplyStorageStatus(second.ID, proto.StorageStatusReport{Storages: []proto.StorageStatus{
				{ID: r.nfs.ID, State: proto.StorageStateReady, Path: "/mnt/gpuworks/team-nfs", Writable: true},
			}}); err != nil {
				t.Fatal(err)
			}
			row, err := r.st.UpsertModelFile(&store.ModelFile{ModelID: r.model.ID, StorageID: r.nfs.ID,
				Path: "custom", State: proto.MFPresent, Acquisition: proto.ModelAcquireImported})
			if err != nil {
				t.Fatal(err)
			}
			var inspected, removedBy []string
			router, token := modelEvictionRouter(t, r.st, func(_ context.Context, uuid, method string, params any) (json.RawMessage, error) {
				switch method {
				case proto.RPCStoragePeers:
					return json.RawMessage(`{"peers":[]}`), nil
				case proto.RPCModelInspectDir:
					inspected = append(inspected, uuid)
					if uuid == r.node.UUID || !tc.newerAgent {
						return nil, proto.UnknownRPCMethod(proto.RPCModelInspectDir)
					}
					return inspectionAnswer(t, "/mnt/gpuworks/team-nfs/custom", 4096, recognizedReport), nil
				case proto.RPCStorageRemove:
					removedBy = append(removedBy, uuid)
					return json.RawMessage(`{}`), nil
				}
				t.Fatalf("unexpected RPC %s to %s", method, uuid)
				return nil, nil
			})
			w := modelEvictionRequest(t, router, token, fmt.Sprintf("/api/v1/models/%d/storages/%d", r.model.ID, r.nfs.ID))
			want := []string{r.node.UUID, second.UUID}
			if tc.unresolved {
				want = want[1:]
			}
			if !reflect.DeepEqual(inspected, want) {
				t.Fatalf("inspected through %v, want %v (response %d %s)", inspected, want, w.Code, w.Body)
			}
			_, rowErr := r.st.ModelFileByID(row.ID)
			if tc.newerAgent {
				if w.Code != http.StatusOK || !reflect.DeepEqual(removedBy, []string{second.UUID}) || !errors.Is(rowErr, store.ErrNotFound) {
					t.Fatalf("response %d %s, removed by %v, row err %v", w.Code, w.Body, removedBy, rowErr)
				}
				return
			}
			var refusal struct{ Code string }
			if err := json.Unmarshal(w.Body.Bytes(), &refusal); err != nil || w.Code != http.StatusConflict ||
				refusal.Code != messages.ErrorAgentUpgradeRequired || len(removedBy) != 0 || rowErr != nil {
				t.Fatalf("response %d %s, removed by %v, row err %v", w.Code, w.Body, removedBy, rowErr)
			}
		})
	}
}
