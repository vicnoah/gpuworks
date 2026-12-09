package deployment

import (
	"strings"

	"gpuworks.ai/gpuworks/internal/server/messages"
)

// templateImageWarning is the warning for a request that runs the selected
// template on another image than its own (templateOwnsImage); nil when it
// runs the template's image or names none. The image is the deployer's
// choice, so the platform states the risk instead of refusing it:
//
//   - The spec's arguments were validated on the template's image; another
//     image's engine may not accept them and fail the start
//     (TEMPLATE_IMAGE_OVERRIDDEN).
//   - A spec that patches its own runtime - a pre-start script or assets
//     written for the engine sources of its own image - may also be refused
//     by the patch inside the container (the Voxtral realtime patch refusing
//     vLLM 0.34 sources). The catalog records that such a step exists but not
//     what it does, so a version-agnostic script gets the same warning
//     (TEMPLATE_IMAGE_PINNED_BY_RUNTIME_PATCH). It replaces the first: both
//     say the template belongs to its image, this one more specifically.
//
// Both name the template's image and the requested one, which is what a
// client restores and shows.
func templateImageWarning(requestedImage string, selection templateSelection) *messages.Warning {
	if selection.Spec == nil || requestedImage == "" || templateOwnsImage(selection, requestedImage) {
		return nil
	}
	code := messages.WarningTemplateImageOverridden
	if len(selection.Assets) > 0 || strings.TrimSpace(selection.PreStartScript) != "" {
		code = messages.WarningTemplateImagePinnedByRuntimePatch
	}
	warning := messages.NewWarning(code, map[string]any{"image": selection.Spec.Image, "requested": requestedImage})
	return &warning
}
