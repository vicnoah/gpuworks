package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// masterStateWire is each listed template's master_state as the wire carries
// it: the raw JSON value, or "" when the key is absent.
func masterStateWire(t *testing.T, body []byte) map[string]string {
	t.Helper()
	var page struct {
		Items []map[string]json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(body, &page); err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, item := range page.Items {
		var id string
		if err := json.Unmarshal(item["model_id"], &id); err != nil {
			t.Fatal(err)
		}
		out[id] = string(item["master_state"])
	}
	return out
}

func (f *sourceIDFixture) file(mf store.ModelFile) {
	f.t.Helper()
	if _, err := f.st.UpsertModelFile(&mf); err != nil {
		f.t.Fatal(err)
	}
}

// The template list says, per template, whether a registered model its
// weight sources offer has its own files in place, by the rule the deploy
// form's model choices show (ready on a node or in a shared storage; a node's
// cache of a shared copy does not count), and leaves the key out of the
// detail.
func TestInferenceTemplateListCarriesMasterState(t *testing.T) {
	f := newSourceIDFixture(t)
	t.Cleanup(func() { _ = f.st.Close() })
	catalog := []store.InferenceModel{}
	for _, id := range []string{"acme/on-nfs", "acme/on-node", "acme/mirror", "acme/cache-only", "acme/no-files", "acme/subfolder-only", "acme/none"} {
		catalog = append(catalog, flatAPIFixture(id, "general"))
	}
	if err := f.st.ReconcileInferenceCatalog(catalog); err != nil {
		t.Fatal(err)
	}
	node, err := f.st.RegisterNode("master-node", store.HashToken("master-node"), "master-node")
	if err != nil {
		t.Fatal(err)
	}
	nfs, err := f.st.CreateStorage(&store.Storage{Name: "team-nfs", Type: proto.StorageNFS, Enabled: true, AllNodes: true,
		Path: "/mnt/gpuworks/team-nfs", Export: "nfs.example.internal:/export/team"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	cache, err := f.st.CreateStorage(&store.Storage{Name: "team-cache", Type: proto.StorageNFSCache, Enabled: true, AllNodes: true,
		Path: "/mnt/gpuworks/team-cache", Export: "nfs.example.internal:/export/cache", CachePath: "/var/cache/gpuworks"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	onNFS := f.model(&store.Model{Source: "huggingface", SourceID: "acme/on-nfs"})
	f.file(store.ModelFile{ModelID: onNFS.ID, StorageID: nfs.ID, Path: "acme/on-nfs", State: proto.MFPresent})
	onNode := f.model(&store.Model{Source: "huggingface", SourceID: "acme/on-node"})
	f.file(store.ModelFile{ModelID: onNode.ID, StorageID: f.st.DefaultLocalStorageID(), NodeID: node.ID, Path: "/opt/gpuworks/models/on-node", State: proto.MFPresent})
	// A mirror at another provider serves the source as the deploy form
	// offers it, so its files count.
	mirror := f.model(&store.Model{Source: "modelscope", SourceID: "ACME/Mirror"})
	f.file(store.ModelFile{ModelID: mirror.ID, StorageID: nfs.ID, Path: "acme/mirror", State: proto.MFRegistered})
	cacheOnly := f.model(&store.Model{Source: "huggingface", SourceID: "acme/cache-only"})
	f.file(store.ModelFile{ModelID: cacheOnly.ID, StorageID: cache.ID, Path: "acme/cache-only", State: proto.MFDownloading, SizeBytes: 100, Downloaded: 10})
	f.file(store.ModelFile{ModelID: cacheOnly.ID, StorageID: cache.ID, NodeID: node.ID, Path: "/var/cache/gpuworks/acme/cache-only", State: proto.MFPresent})
	f.model(&store.Model{Source: "huggingface", SourceID: "acme/no-files"})
	// A copy of only a subfolder does not serve a whole-repository source.
	subfolder := f.model(&store.Model{Source: "huggingface", SourceID: "acme/subfolder-only", ArtifactSubfolder: "weights"})
	f.file(store.ModelFile{ModelID: subfolder.ID, StorageID: nfs.ID, Path: "acme/subfolder-only", State: proto.MFPresent})

	rec := f.get("/api/v1/inference-templates?page=1&page_size=50", true)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body)
	}
	want := map[string]string{
		"acme/on-nfs":         `"present"`,
		"acme/on-node":        `"present"`,
		"acme/mirror":         `"present"`,
		"acme/cache-only":     `"absent"`,
		"acme/no-files":       `"absent"`,
		"acme/subfolder-only": `"unregistered"`,
		"acme/none":           `"unregistered"`,
	}
	if got := masterStateWire(t, rec.Body.Bytes()); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("master_state = %v\nwant %v", got, want)
	}

	detail := f.get("/api/v1/inference-templates/model/acme/on-nfs", true)
	var fields map[string]json.RawMessage
	if detail.Code != http.StatusOK || json.Unmarshal(detail.Body.Bytes(), &fields) != nil {
		t.Fatalf("detail=%d %s", detail.Code, detail.Body)
	}
	if _, ok := fields["master_state"]; ok || fields["model_id"] == nil {
		t.Fatalf("the detail does not answer master_state: %s", detail.Body)
	}
	if got := f.get("/api/v1/inference-templates?page=1&page_size=50", false); got.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous list=%d %s", got.Code, got.Body)
	}
}

// The catalog alone does not decide the ETag: once a model's files land the
// list answers in full again rather than 304 with the old state.
func TestInferenceTemplateListETagFollowsMasterState(t *testing.T) {
	f := newSourceIDFixture(t)
	t.Cleanup(func() { _ = f.st.Close() })
	if err := f.st.ReconcileInferenceCatalog([]store.InferenceModel{flatAPIFixture("acme/landing", "general")}); err != nil {
		t.Fatal(err)
	}
	const path = "/api/v1/inference-templates?page=1&page_size=50"
	read := func(etag string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, path, nil)
		request.Header.Set("Authorization", "Bearer "+f.token)
		if etag != "" {
			request.Header.Set("If-None-Match", etag)
		}
		recorder := httptest.NewRecorder()
		f.router.ServeHTTP(recorder, request)
		return recorder
	}
	first := read("")
	if got := masterStateWire(t, first.Body.Bytes())["acme/landing"]; first.Code != http.StatusOK || got != `"unregistered"` {
		t.Fatalf("first=%d %s", first.Code, first.Body)
	}
	if again := read(first.Header().Get("ETag")); again.Code != http.StatusNotModified {
		t.Fatalf("unchanged list=%d", again.Code)
	}
	model := f.model(&store.Model{Source: "huggingface", SourceID: "acme/landing"})
	registered := read(first.Header().Get("ETag"))
	if got := masterStateWire(t, registered.Body.Bytes())["acme/landing"]; registered.Code != http.StatusOK || got != `"absent"` {
		t.Fatalf("after registering=%d %s", registered.Code, registered.Body)
	}
	node, err := f.st.RegisterNode("landing-node", store.HashToken("landing-node"), "landing-node")
	if err != nil {
		t.Fatal(err)
	}
	f.file(store.ModelFile{ModelID: model.ID, StorageID: f.st.DefaultLocalStorageID(), NodeID: node.ID, Path: "/m/landing", State: proto.MFPresent})
	landed := read(registered.Header().Get("ETag"))
	if got := masterStateWire(t, landed.Body.Bytes())["acme/landing"]; landed.Code != http.StatusOK || got != `"present"` {
		t.Fatalf("after the files landed=%d %s", landed.Code, landed.Body)
	}
}

// The list is read often; the master state must not read per template. Ten
// times the templates, and the models they serve, take the same queries.
func TestInferenceTemplateListMasterStateQueriesDoNotGrowWithTheCatalog(t *testing.T) {
	count := func(templates int) (n int64) {
		t.Run(fmt.Sprint(templates), func(t *testing.T) { n = countMasterStateQueries(t, templates) })
		return n
	}
	if few, many := count(10), count(100); few == 0 || few != many {
		t.Fatalf("queries for 10/100 templates = %d/%d; want the same", few, many)
	}
}

func countMasterStateQueries(t *testing.T, templates int) int64 {
	{
		f := newSourceIDFixture(t)
		t.Cleanup(func() { _ = f.st.Close() })
		catalog := make([]store.InferenceModel, 0, templates)
		for i := 0; i < templates; i++ {
			catalog = append(catalog, flatAPIFixture(fmt.Sprintf("acme/scale-%d", i), "general"))
		}
		if err := f.st.ReconcileInferenceCatalog(catalog); err != nil {
			t.Fatal(err)
		}
		node, err := f.st.RegisterNode("scale-node", store.HashToken("scale-node"), "scale-node")
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < templates; i += 2 {
			m := f.model(&store.Model{Source: "huggingface", SourceID: fmt.Sprintf("acme/scale-%d", i)})
			f.file(store.ModelFile{ModelID: m.ID, StorageID: f.st.DefaultLocalStorageID(), NodeID: node.ID, Path: fmt.Sprintf("/m/%d", i), State: proto.MFPresent})
		}
		var queries atomic.Int64
		tally := func(*gorm.DB) { queries.Add(1) }
		if err := f.st.DB().Callback().Query().Before("gorm:query").Register("test:count_query", tally); err != nil {
			t.Fatal(err)
		}
		if err := f.st.DB().Callback().Row().Before("gorm:row").Register("test:count_row", tally); err != nil {
			t.Fatal(err)
		}
		rec := f.get("/api/v1/inference-templates?page=1&page_size=200", true)
		states := masterStateWire(t, rec.Body.Bytes())
		if rec.Code != http.StatusOK || len(states) != templates || states["acme/scale-0"] != `"present"` || states["acme/scale-1"] != `"unregistered"` {
			t.Fatalf("list=%d %v", rec.Code, states)
		}
		return queries.Load()
	}
}

// A failed read of the facts the state needs fails the list, rather than
// answering every template as unregistered.
func TestInferenceTemplateListFailsWhenMasterStateCannotBeRead(t *testing.T) {
	f := newSourceIDFixture(t)
	t.Cleanup(func() { _ = f.st.Close() })
	if err := f.st.ReconcileInferenceCatalog([]store.InferenceModel{flatAPIFixture("acme/broken", "general")}); err != nil {
		t.Fatal(err)
	}
	f.model(&store.Model{Source: "huggingface", SourceID: "acme/broken"})
	for _, table := range []string{"models", "model_files"} {
		const hook = "test:master-state-read-failure"
		if err := f.st.DB().Callback().Query().Before("gorm:query").Register(hook, func(db *gorm.DB) {
			if db.Statement.Table == table {
				db.AddError(errors.New("injected master state read failure"))
			}
		}); err != nil {
			t.Fatal(err)
		}
		got := f.get("/api/v1/inference-templates?page=1&page_size=50", true)
		if err := f.st.DB().Callback().Query().Remove(hook); err != nil {
			t.Fatal(err)
		}
		if got.Code != http.StatusInternalServerError {
			t.Errorf("%s read failure=%d %s", table, got.Code, got.Body)
		}
	}
}
