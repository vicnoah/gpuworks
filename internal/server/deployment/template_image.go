package deployment

import (
	"slices"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/imagecatalog"
	"gpuworks.ai/gpuworks/internal/server/planning"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/pkg/enginelog"
)

// templateOwnsImage reports whether a deployment that runs image runs the
// selected template's own image. It is the one test for "the template's image"
// on the deploy path: an image the template names is trusted as an override,
// and only that image gets the sources the template declares for it.
func templateOwnsImage(selection templateSelection, image string) bool {
	return selection.Spec != nil && imagecatalog.SameImageRef(selection.Spec.Image, image)
}

// templateImageSources are the further pull references the selected template
// declares for its image, offered only while the deployment runs that image
// (ADR 0038). A request that overrides the image runs something the template
// did not describe, so it gets the platform's own sources for that image, not
// the template's. The deployment snapshot records what this returns, so a
// deployment created with an override never carries the template's sources.
func templateImageSources(selection templateSelection, image string) []string {
	if !templateOwnsImage(selection, image) {
		return nil
	}
	return selection.ImageSources
}

// overriddenTemplateImage is the template's own image for a deployment
// created on another one, which the snapshot records as its template image
// (deploy.CatalogSelection.TemplateImage); "" when the deployment runs the
// template's image or has no template.
func overriddenTemplateImage(selection templateSelection, image string) string {
	if selection.Spec == nil || templateOwnsImage(selection, image) {
		return ""
	}
	return selection.Spec.Image
}

// ArgsRefusedOffTemplateImage names, for a failure whose engine refused a
// command-line argument (enginelog.CodeEngineArgsUnrecognized), the image the
// deployment's template arguments were validated on when the deployment runs
// another one: the arguments likely belong to that image. It returns the
// index of that cause in failure.Causes and the template's image; -1 and ""
// for any other failure, a deployment on its template's image, one without a
// template, or one whose snapshot does not say which image that was. dep is
// read only for a failure that has the cause, so a caller passes a lookup
// that costs nothing until then.
func ArgsRefusedOffTemplateImage(failure proto.RuntimeFailure, dep func() *store.Deployment) (int, string) {
	index := slices.IndexFunc(failure.Causes, func(c proto.FailureCause) bool { return c.Code == enginelog.CodeEngineArgsUnrecognized })
	if index < 0 || dep == nil {
		return -1, ""
	}
	d := dep()
	if d == nil {
		return -1, ""
	}
	snapshot, err := planning.DeploymentTemplate(d)
	if err != nil {
		return -1, ""
	}
	validated := snapshot.ValidatedImage()
	if validated == "" || templateOwnsImage(templateSelection{Spec: &store.InferenceSpecRow{Image: validated}}, d.Image) {
		return -1, ""
	}
	return index, validated
}
