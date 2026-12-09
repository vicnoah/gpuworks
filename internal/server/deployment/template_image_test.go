package deployment

import (
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/pkg/enginelog"
)

// An engine that refused a launch argument names the template's image when
// the deployment runs another one: one created on another image (the
// snapshot records the template's), one edited onto another image (the
// snapshot's own image was the template's), in any spelling of the same
// reference. The deployment is read only for that cause, and nothing is
// named when the snapshot does not say which image the template had.
func TestArgsRefusedOffTemplateImage(t *testing.T) {
	refused := proto.RuntimeFailure{Code: proto.ErrorContainerExited, Causes: []proto.FailureCause{
		{Code: enginelog.CodeCUDAOOM}, {Code: enginelog.CodeEngineArgsUnrecognized, Evidence: []string{"vllm: error: unrecognized arguments: --x"}},
	}}
	lookup := func(image, snapshot string) func() *store.Deployment {
		return func() *store.Deployment { return &store.Deployment{Image: image, CatalogSelectionSnapshot: snapshot} }
	}
	for name, tc := range map[string]struct {
		dep       func() *store.Deployment
		wantIndex int
		want      string
	}{
		"created on another image":  {lookup("other/vllm:1", `{"image":"other/vllm:1","template_id":7,"template_image":"own/vllm:1","deviated_fields":["image"]}`), 1, "own/vllm:1"},
		"edited onto another image": {lookup("other/vllm:1", `{"image":"own/vllm:1","template_id":7}`), 1, "own/vllm:1"},
		"template image":            {lookup("own/vllm:1", `{"image":"own/vllm:1","template_id":7}`), -1, ""},
		"same reference":            {lookup("docker.io/own/vllm:1", `{"image":"own/vllm:1","template_id":7}`), -1, ""},
		"edited back":               {lookup("own/vllm:1", `{"image":"other/vllm:1","template_id":7,"template_image":"own/vllm:1","deviated_fields":["image"]}`), -1, ""},
		"old override":              {lookup("other/vllm:1", `{"image":"other/vllm:1","template_id":7,"deviated_fields":["image"]}`), -1, ""},
		"no template":               {lookup("other/vllm:1", ""), -1, ""},
		"unreadable snapshot":       {lookup("other/vllm:1", "["), -1, ""},
		"no deployment":             {func() *store.Deployment { return nil }, -1, ""},
		"no lookup":                 {nil, -1, ""},
	} {
		index, image := ArgsRefusedOffTemplateImage(refused, tc.dep)
		if index != tc.wantIndex || image != tc.want {
			t.Errorf("%s: = %d %q, want %d %q", name, index, image, tc.wantIndex, tc.want)
		}
	}

	read := false
	other := proto.RuntimeFailure{Code: proto.ErrorContainerExited, Causes: []proto.FailureCause{{Code: enginelog.CodeCUDAOOM}}}
	if index, image := ArgsRefusedOffTemplateImage(other, func() *store.Deployment { read = true; return nil }); index != -1 || image != "" || read {
		t.Fatalf("another failure = %d %q, deployment read %v", index, image, read)
	}
}
