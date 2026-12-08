package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/storagerules"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

// The length limit applies to options a request submits, not to the options a
// storage saved before the limit already has: an edit that leaves them alone
// (or sends them back unchanged) goes through, as a stored path a later
// denylist covers does (TestStoragePatchPaths); new over-long options are
// refused (ADR 0116 decision 2).
func TestPatchingALegacyStorageChecksOnlySubmittedMountOptions(t *testing.T) {
	legacyOptions := longOptions(storagerules.MaxMountOptionsLen + 1)
	for _, tc := range []struct {
		name, body string
		status     int
		options    string
	}{
		{"rename", `{"name":"renamed"}`, http.StatusOK, legacyOptions},
		{"disable", `{"enabled":false}`, http.StatusOK, legacyOptions},
		{"resubmitted options", `{"name":"renamed","mount_options":"` + legacyOptions + `"}`, http.StatusOK, legacyOptions},
		{"shorter options", `{"mount_options":"vers=4.1"}`, http.StatusOK, "vers=4.1"},
		{"new over-long options", `{"mount_options":"` + longOptions(storagerules.MaxMountOptionsLen + 1)[:storagerules.MaxMountOptionsLen] + `b"}`, http.StatusBadRequest, legacyOptions},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, err := store.Open(memdb.DSN(t, ""), bus.New())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = st.Close() })
			row, err := st.CreateStorage(&store.Storage{Name: "legacy", Type: proto.StorageNFS, Enabled: true, AllNodes: true,
				Path: "/mnt/legacy", Export: "nas.example:/legacy", MountOptions: legacyOptions}, nil)
			if err != nil {
				t.Fatal(err)
			}
			signer, token := roleTestToken(t, st, "admin")
			req := httptest.NewRequest(http.MethodPatch, fmt.Sprintf("/api/v1/storages/%d", row.ID), strings.NewReader(tc.body))
			req.Header.Set("Authorization", "Bearer "+token)
			rec := httptest.NewRecorder()
			Router(Deps{Store: st, AuthSigner: signer}).ServeHTTP(rec, req)
			if rec.Code != tc.status {
				t.Fatalf("PATCH %.80s = %d %s, want %d", tc.body, rec.Code, rec.Body, tc.status)
			}
			if tc.status == http.StatusBadRequest && !strings.Contains(rec.Body.String(), `"code":"`+ErrorStorageOptionsInvalid+`"`) {
				t.Fatalf("refusal = %s, want %s", rec.Body, ErrorStorageOptionsInvalid)
			}
			got, err := st.StorageByID(row.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.MountOptions != tc.options {
				t.Fatalf("stored options = %.40s… (%d characters), want %d characters", got.MountOptions, len(got.MountOptions), len(tc.options))
			}
		})
	}
}
