package api

import (
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/nodelabel"
)

// The units of a multi-node or PD deployment the platform picked are judged
// by the image's vendor when an edit changes the image, as a single-node
// automatic deployment's are (ADR 0019, 2026-12-04 amendment, point 5;
// GWKS-709):
//
// go test ./internal/server/api -run 'TestEditingTheImageOfAnAutomaticUnitsDeployment' -count=1

const cudaNext = "vllm/vllm-openai:v0.25.2"

func TestEditingTheImageOfAnAutomaticUnitsDeploymentKeepsItsVendor(t *testing.T) {
	for _, tc := range []struct {
		name string
		body func(r *autoRig) string
	}{
		{name: "multi-node", body: func(r *autoRig) string { return r.multiBody("multi-edit", "") }},
		{name: "PD", body: func(r *autoRig) string { return r.pdAutoBody("pd-edit", `{}`, `{}`, "") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newCUDAPPURig(t)
			catalogImage(t, r.st, dtkImage, "dtk", "26.04")
			catalogImage(t, r.st, cudaNext, "cuda", "12.8")
			dep := r.mustCreate(t, tc.body(r))
			if row := r.storedDeployment(t, dep.ID); !row.UnitsAuto {
				t.Fatalf("stored deployment = units auto %v, want units the platform picked", row.UnitsAuto)
			}
			before := r.storedRequirements(t, dep.ID)
			if !slices.Equal(before[nodelabel.KeyVendor], []string{"nvidia"}) {
				t.Fatalf("created with requirements %v, want the nvidia vendor", before)
			}

			rec, raw, preview := r.editImage(t, dep.ID, dtkImage)
			if preview.OK || !slices.ContainsFunc(fieldErrorsOf(t, raw), func(e dto.FieldError) bool { return e.Code == messages.ErrorNodeRequirementsInvalid }) {
				t.Fatalf("preview of a DTK image = ok %v errors %s, want NODE_REQUIREMENTS_INVALID", preview.OK, raw["errors"])
			}
			code, params := errorBody(t, rec.Body.String())
			detail, _ := params["detail"].(string)
			if rec.Code != http.StatusBadRequest || code != messages.ErrorNodeRequirementsInvalid || !strings.Contains(detail, "hygon") || !strings.Contains(detail, "nvidia") {
				t.Fatalf("edit to a DTK image = %d %s, want 400 NODE_REQUIREMENTS_INVALID naming hygon and nvidia", rec.Code, rec.Body)
			}
			if row := r.storedDeployment(t, dep.ID); row.Image != cudaImage {
				t.Fatalf("a refused edit stored image %s", row.Image)
			}
			if after := r.storedRequirements(t, dep.ID); !maps.EqualFunc(after, before, slices.Equal) {
				t.Fatalf("requirements after a refused edit = %v, want %v", after, before)
			}

			// Stored before its vendor was written at create: no vendor. A new
			// image of the vendor it runs stores that vendor.
			row := r.storedDeployment(t, dep.ID)
			if err := r.st.SetDeploymentRequirements(dep.ID, nodelabel.Requirements{}, row.PlacementStrategy); err != nil {
				t.Fatal(err)
			}
			if rec, raw, preview := r.editImage(t, dep.ID, cudaNext); rec.Code != http.StatusOK || !preview.OK {
				t.Fatalf("edit to another CUDA image = %d %s, preview ok %v errors %s", rec.Code, rec.Body, preview.OK, raw["errors"])
			}
			if reqs := r.storedRequirements(t, dep.ID); !slices.Equal(reqs[nodelabel.KeyVendor], []string{"nvidia"}) {
				t.Fatalf("requirements after a new CUDA image = %v, want the nvidia vendor", reqs)
			}
			if row := r.storedDeployment(t, dep.ID); row.Image != cudaNext {
				t.Fatalf("stored image = %s, want %s", row.Image, cudaNext)
			}
		})
	}
}
