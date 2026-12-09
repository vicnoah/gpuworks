package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// A download onto nodes of a local storage leaves a node that already holds
// the model as it is: no new transfer, no node sync. With every node holding
// it the answer is 200 present, as for a shared storage that holds it; with
// one node left to download, 202 downloading and only that node synced
// (GWKS-757: a model registered again from another address, its weights the
// same, was downloaded again onto the nodes that held it).
//
// go test ./internal/server/api -run TestDownloadToNodesThatAlreadyHoldTheModelStartsNothing
func TestDownloadToNodesThatAlreadyHoldTheModelStartsNothing(t *testing.T) {
	st := urlModelStore(t, "api_download_present")
	m, err := st.UpsertModel(&store.Model{Source: "huggingface", SourceID: "Qwen/Qwen3-0.6B", Revision: "main", Name: "Qwen3-0.6B"})
	if err != nil {
		t.Fatal(err)
	}
	holder, _, err := st.CreateNodePending("holder")
	if err != nil {
		t.Fatal(err)
	}
	empty, _, err := st.CreateNodePending("empty")
	if err != nil {
		t.Fatal(err)
	}
	local := st.DefaultLocalStorageID()
	held, err := st.UpsertModelFile(&store.ModelFile{ModelID: m.ID, StorageID: local, NodeID: holder.ID, State: proto.MFPresent,
		Path: store.SharedModelRelPath(m), SizeBytes: 1 << 30, Acquisition: proto.ModelAcquireDownload, TransferID: "transfer-held"})
	if err != nil {
		t.Fatal(err)
	}
	var synced []string
	h := apiHandlers{d: Deps{Store: st, NodeSync: nodeSyncCallbacks{full: func(uuid string) error { synced = append(synced, uuid); return nil }}}}
	download := func(uuids ...string) *httptest.ResponseRecorder {
		t.Helper()
		body := fmt.Sprintf(`{"storage_id":%d,"node_uuids":["%s"]}`, local, strings.Join(uuids, `","`))
		req := httptest.NewRequest(http.MethodPost, "/api/v1/models/"+fmt.Sprint(m.ID)+"/download", strings.NewReader(body))
		rctx := chi.NewRouteContext()
		rctx.URLParams.Add("id", fmt.Sprint(m.ID))
		rec := httptest.NewRecorder()
		h.downloadModel(rec, req.WithContext(context.WithValue(context.Background(), chi.RouteCtxKey, rctx)))
		return rec
	}
	unchanged := func(when string) {
		t.Helper()
		now, err := st.ModelFileAt(store.FileRef{ModelID: m.ID, StorageID: local, NodeID: holder.ID})
		if err != nil {
			t.Fatal(err)
		}
		if now.State != proto.MFPresent || now.TransferID != held.TransferID || now.Path != held.Path {
			t.Fatalf("%s: the held copy is now %s %q at %q", when, now.State, now.TransferID, now.Path)
		}
	}

	if rec := download(holder.UUID); rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"status":"present"}` {
		t.Fatalf("download onto the holder = %d %s", rec.Code, rec.Body.String())
	}
	unchanged("onto the holder")
	if len(synced) != 0 {
		t.Fatalf("synced %v for a node that holds the model", synced)
	}

	if rec := download(holder.UUID, empty.UUID); rec.Code != http.StatusAccepted || strings.TrimSpace(rec.Body.String()) != `{"status":"downloading"}` {
		t.Fatalf("download onto the holder and an empty node = %d %s", rec.Code, rec.Body.String())
	}
	unchanged("onto both")
	if len(synced) != 1 || synced[0] != empty.UUID {
		t.Fatalf("synced %v, want only the empty node", synced)
	}
	if f, err := st.ModelFileAt(store.FileRef{ModelID: m.ID, StorageID: local, NodeID: empty.ID}); err != nil || f.State == proto.MFPresent {
		t.Fatalf("the empty node's copy = %+v, %v", f, err)
	}
}
