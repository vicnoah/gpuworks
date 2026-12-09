package deployment

import (
	"path/filepath"
	"slices"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/chipmatch"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// A spec that patches its own runtime carries a pre-start script or assets
// written for the engine sources of one image. Running it on another image
// may be refused by the patch inside the container, so the selection warns
// and names both images; it does not refuse the choice.
func TestAPatchedSpecWarnsWhenAnotherImageIsChosen(t *testing.T) {
	fixture := deploymentFlatFixture()
	fixture.Specs[0].PreStartScript = "python3 /opt/gpuworks/patch.py"
	st, err := store.Open(filepath.Join(t.TempDir(), "patched-image.db"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.ReconcileInferenceCatalog([]store.InferenceModel{fixture}); err != nil {
		t.Fatal(err)
	}
	model, err := st.InferenceModelByModelID(fixture.ModelID)
	if err != nil {
		t.Fatal(err)
	}
	service := New(Deps{Store: st})
	hardware := templateHardware{GPU: chipmatch.GPU{Name: "H100", Vendor: "nvidia", CC: 9.0}}

	const other = "gpuworks/gpuworks-runner:cuda13.0-vllm0.34.0-r1"
	req := dto.DeployRequest{TemplateID: model.ID, TemplateSpecName: "fp8-balanced", Image: other}
	selection, err := service.applyTemplateDefaults(&req, hardware)
	if err != nil {
		t.Fatalf("another image was refused: %v", err)
	}
	if req.Image != other {
		t.Fatalf("image = %q, want the choice kept", req.Image)
	}
	if len(selection.Warnings) != 1 || selection.Warnings[0].Code != messages.WarningTemplateImagePinnedByRuntimePatch ||
		selection.Warnings[0].Params["image"] != fixture.Specs[0].Image || selection.Warnings[0].Params["requested"] != other {
		t.Fatalf("warnings = %+v", selection.Warnings)
	}

	// The spec's own image, named explicitly, is the template's choice: no
	// warning.
	own := dto.DeployRequest{TemplateID: model.ID, TemplateSpecName: "fp8-balanced", Image: fixture.Specs[0].Image}
	selection, err = service.applyTemplateDefaults(&own, hardware)
	if err != nil {
		t.Fatalf("the spec's own image was refused: %v", err)
	}
	if len(selection.Warnings) != 0 {
		t.Fatalf("the spec's own image warned: %+v", selection.Warnings)
	}
}

// Without a patched runtime another image still runs arguments validated on
// the template's own image, so the selection warns TEMPLATE_IMAGE_OVERRIDDEN
// with both images. The template's image - left to the template, named, or
// named in another spelling of the same reference - warns nothing and is no
// deviation, and a request without a template has nothing to warn about.
func TestAnUnpatchedSpecWarnsThatAnotherImageMayRefuseItsArguments(t *testing.T) {
	fixture := deploymentFlatFixture()
	st, err := store.Open(filepath.Join(t.TempDir(), "unpatched-image.db"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.ReconcileInferenceCatalog([]store.InferenceModel{fixture}); err != nil {
		t.Fatal(err)
	}
	model, err := st.InferenceModelByModelID(fixture.ModelID)
	if err != nil {
		t.Fatal(err)
	}
	service := New(Deps{Store: st})
	hardware := templateHardware{GPU: chipmatch.GPU{Name: "H100", Vendor: "nvidia", CC: 9.0}}
	own := fixture.Specs[0].Image

	const other = "gpuworks/gpuworks-runner:cuda13.0-vllm0.34.0-r1"
	req := dto.DeployRequest{TemplateID: model.ID, TemplateSpecName: "fp8-balanced", Image: other}
	selection, err := service.applyTemplateDefaults(&req, hardware)
	if err != nil {
		t.Fatalf("an unpatched spec refused another image: %v", err)
	}
	if len(selection.Warnings) != 1 || selection.Warnings[0].Code != messages.WarningTemplateImageOverridden ||
		selection.Warnings[0].Params["image"] != own || selection.Warnings[0].Params["requested"] != other {
		t.Fatalf("warnings = %+v", selection.Warnings)
	}
	if !slices.Contains(selection.Diff, "image") {
		t.Fatalf("diff = %v, want the image", selection.Diff)
	}
	if got := snapshotTemplateSelection(selection, req.Image); got.TemplateImage != own || got.ValidatedImage() != own {
		t.Fatalf("snapshot template image = %q validated %q, want %q", got.TemplateImage, got.ValidatedImage(), own)
	}

	for _, image := range []string{"", own, "docker.io/" + own} {
		req := dto.DeployRequest{TemplateID: model.ID, TemplateSpecName: "fp8-balanced", Image: image}
		selection, err := service.applyTemplateDefaults(&req, hardware)
		if err != nil {
			t.Fatalf("the template's image %q was refused: %v", image, err)
		}
		if len(selection.Warnings) != 0 || slices.Contains(selection.Diff, "image") {
			t.Fatalf("the template's image %q = warnings %+v diff %v", image, selection.Warnings, selection.Diff)
		}
		if got := snapshotTemplateSelection(selection, req.Image); got.TemplateImage != "" || got.ValidatedImage() != req.Image {
			t.Fatalf("snapshot on the template's image %q = template image %q validated %q", image, got.TemplateImage, got.ValidatedImage())
		}
	}

	draft := dto.DeployRequest{Image: other}
	if selection, err := service.applyTemplateDefaults(&draft, hardware); err != nil || len(selection.Warnings) != 0 {
		t.Fatalf("a request without a template = %+v, %v", selection.Warnings, err)
	}
}
