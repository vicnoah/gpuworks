package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// A download parked while its storage is remounted (ADR 0116 decision 5)
// reaches the model detail as a pending row carrying STORAGE_REMOUNTING and
// nothing else that reads as a failure; the code is gone on the first report
// after it resumes, whether that report is pending or downloading.
func TestAParkedDownloadReachesTheModelDetailAsWaitingForARemount(t *testing.T) {
	for _, resumed := range []string{proto.MFPending, proto.MFDownloading} {
		t.Run("resumes_"+resumed, func(t *testing.T) {
			r := newTokenRig(t, func(d *Deps) { d.Online = func(string) bool { return true } })
			t.Cleanup(func() { _ = r.st.Close() })
			node, err := r.st.RegisterNode("remount-park", store.HashToken("park"), "remount-park")
			if err != nil {
				t.Fatal(err)
			}
			if err := r.st.DB().Model(node).Update("state", "online").Error; err != nil {
				t.Fatal(err)
			}
			model, err := r.st.UpsertModel(&store.Model{Source: "modelscope", SourceID: "org/model", Revision: "abcdef1234567890abcdef1234567890abcdef12"})
			if err != nil {
				t.Fatal(err)
			}
			storage, err := r.st.CreateStorage(&store.Storage{Name: "nfs-park", Type: proto.StorageNFS, Enabled: true, AllNodes: true, Path: "/mnt/models", Export: "nfs.example:/models"}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := r.st.ApplyStorageStatus(node.ID, proto.StorageStatusReport{Storages: []proto.StorageStatus{{ID: storage.ID, State: proto.StorageStateReady, Path: "/mnt/models", Writable: true}}}); err != nil {
				t.Fatal(err)
			}
			row, err := r.st.PrepareModelDownload(store.FileRef{ModelID: model.ID, StorageID: storage.ID}, "org/model")
			if err != nil {
				t.Fatal(err)
			}
			if err := r.st.SetModelFileWriter(row.ID, node.ID); err != nil {
				t.Fatal(err)
			}
			report := func(wire string) {
				t.Helper()
				var status proto.ModelFileStatus
				if err := json.Unmarshal([]byte(wire), &status); err != nil {
					t.Fatal(err)
				}
				if err := r.st.UpdateModelFileStatus(node.ID, status); err != nil {
					t.Fatal(err)
				}
			}
			get := func() map[string]any {
				t.Helper()
				rec := r.do(r.session, http.MethodGet, fmt.Sprintf("/api/v1/models/%d", model.ID), "")
				if rec.Code != http.StatusOK {
					t.Fatalf("get=%d %s", rec.Code, rec.Body)
				}
				var item map[string]any
				if err := json.Unmarshal(rec.Body.Bytes(), &item); err != nil {
					t.Fatal(err)
				}
				rows, ok := item["storages"].([]any)
				if !ok || len(rows) != 1 {
					t.Fatalf("storages=%s", rec.Body)
				}
				return rows[0].(map[string]any)
			}
			// The agent's parked report, as enterOrPark sends it.
			report(fmt.Sprintf(`{"key":%q,"state":"pending","path":"/mnt/models/org/model","transfer_id":%q,"acquisition":"download","transfer_error_code":"STORAGE_REMOUNTING"}`,
				store.ModelFileKey(row.ID), row.TransferID))
			parked := get()
			if parked["state"] != "pending" || parked["transfer_error_code"] != "STORAGE_REMOUNTING" || parked["acquisition"] != "download" {
				t.Fatalf("parked row: %+v", parked)
			}
			// Nothing else on the row says failed: no message, no retry.
			for _, key := range []string{"message", "retry"} {
				if _, ok := parked[key]; ok {
					t.Fatalf("parked row carries %q: %v", key, slices.Sorted(maps.Keys(parked)))
				}
			}

			report(fmt.Sprintf(`{"key":%q,"state":%q,"path":"/mnt/models/org/model","transfer_id":%q,"acquisition":"download"}`,
				store.ModelFileKey(row.ID), resumed, row.TransferID))
			after := get()
			if after["state"] != resumed {
				t.Fatalf("resumed row: %+v", after)
			}
			if _, ok := after["transfer_error_code"]; ok {
				t.Fatalf("resumed row still says remounting: %+v", after)
			}
		})
	}
}
