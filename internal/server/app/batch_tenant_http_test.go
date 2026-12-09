package app_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv"
)

// Run with the tag the tests take, as make test does:
//
//	CGO_ENABLED=0 go test -tags tenantguard -run 'TestBatchAPIStaysInTheKeysTenant' ./internal/server/app/

// A batch over /v1 acts in its key's tenant (ADR 0099 decisions 4 and 6): a
// key of tenant 2 cannot send a batch to a served name only the default
// tenant has, and the batches and files of one tenant do not exist for a key
// of the other, nor for the console of the other tenant's administrator.
func TestBatchAPIStaysInTheKeysTenant(t *testing.T) {
	env := testenv.New(t)
	st := env.Store()
	if err := st.DB().Create(&store.Tenant{ID: 2, Slug: "second", Name: "Second"}).Error; err != nil {
		t.Fatal(err)
	}
	second := st.InTenant(2)
	carol, _, err := second.CreateExternalUser("carol", "acme", "corp:9")
	if err != nil {
		t.Fatal(err)
	}
	// A batch's lines go only to deployments whose model declares the
	// endpoint; the two tenants' deployments share one chat model, as
	// every tenant reads the platform's catalog.
	model, err := st.UpsertModel(&store.Model{Source: "huggingface", SourceID: "acme/chat", Revision: "main", Name: "chat",
		Operations: `[{"type":"openai.chat","endpoint":"/v1/chat/completions"}]`})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.InTenant(store.DefaultTenantID).CreateDeploymentWithRequirements(&store.Deployment{Name: "mine", ServedName: "mine", ModelID: model.ID, OwnerAccountID: 1, State: store.DeployStopped}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := second.CreateDeploymentWithRequirements(&store.Deployment{Name: "theirs", ServedName: "theirs", ModelID: model.ID, OwnerAccountID: carol.ID, State: store.DeployStopped}, nil); err != nil {
		t.Fatal(err)
	}
	admin := env.API(t)
	mineKey, err := st.InTenant(store.DefaultTenantID).CreateAPIKey("mine", 1)
	if err != nil {
		t.Fatal(err)
	}
	theirKey, err := second.CreateAPIKey("theirs", carol.ID)
	if err != nil {
		t.Fatal(err)
	}
	mine := &testenv.APIClient{Client: admin.Client, BaseURL: admin.BaseURL, Token: mineKey}
	theirs := &testenv.APIClient{Client: admin.Client, BaseURL: admin.BaseURL, Token: theirKey}
	line := func(model string) string {
		return `{"custom_id":"a","method":"POST","url":"/v1/chat/completions","body":{"model":"` + model + `","messages":[]}}` + "\n"
	}
	create := func(client *testenv.APIClient, model string) (int, []byte) {
		t.Helper()
		var file struct {
			ID string `json:"id"`
		}
		if raw := ownershipUpload(t, client, "/v1/files", line(model)); json.Unmarshal(raw, &file) != nil || file.ID == "" {
			t.Fatalf("upload=%s", raw)
		}
		resp, err := client.PostJSON("/v1/batches", []byte(fmt.Sprintf(`{"input_file_id":%q,"endpoint":"/v1/chat/completions","completion_window":"24h"}`, file.ID)))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, raw
	}
	// The default tenant's served name does not exist for tenant 2's key.
	if code, raw := create(theirs, "mine"); code != http.StatusBadRequest || !bytes.Contains(raw, []byte(`"model_not_found"`)) {
		t.Fatalf("tenant 2's batch to the default tenant's model = %d %s, want model_not_found", code, raw)
	}
	code, raw := create(theirs, "theirs")
	var b struct {
		ID          string `json:"id"`
		InputFileID string `json:"input_file_id"`
	}
	if code != http.StatusOK || json.Unmarshal(raw, &b) != nil || b.ID == "" {
		t.Fatalf("tenant 2's batch to its model = %d %s", code, raw)
	}
	for _, path := range []string{"/v1/batches/" + b.ID, "/v1/files/" + b.InputFileID, "/v1/files/" + b.InputFileID + "/content"} {
		if code, raw := ownershipGet(t, mine, path); code != http.StatusNotFound {
			t.Errorf("the default tenant's key GET %s = %d %s, want 404", path, code, raw)
		}
		if code, raw := ownershipGet(t, theirs, path); code != http.StatusOK {
			t.Errorf("tenant 2's key GET %s = %d %s, want 200", path, code, raw)
		}
	}
	for _, path := range []string{"/v1/batches", "/v1/files"} {
		if code, raw := ownershipGet(t, mine, path); code != http.StatusOK || bytes.Contains(raw, []byte(b.ID)) || bytes.Contains(raw, []byte(b.InputFileID)) {
			t.Errorf("the default tenant's key lists %s = %d %s", path, code, raw)
		}
	}
	resp, err := mine.PostJSON("/v1/batches/"+b.ID+"/cancel", []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	cancelRaw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("the default tenant's key cancels tenant 2's batch = %d %s", resp.StatusCode, cancelRaw)
	}
	// The default tenant's administrator sees every batch of its tenant, and
	// none of tenant 2's.
	if code, raw := ownershipGet(t, admin, "/api/v1/batches"); code != http.StatusOK || bytes.Contains(raw, []byte(b.ID)) {
		t.Errorf("the default tenant's console lists = %d %s", code, raw)
	}
	if code, raw := ownershipGet(t, admin, "/api/v1/batches/"+b.ID); code != http.StatusNotFound {
		t.Errorf("the default tenant's console reads tenant 2's batch = %d %s", code, raw)
	}
}
