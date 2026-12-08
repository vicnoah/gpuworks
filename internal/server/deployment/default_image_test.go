package deployment

import (
	"testing"

	"gpuworks.ai/gpuworks/internal/server/deploy"
)

// useDefaultImage sets an engine's process-wide default image for one test and
// puts the previous one back when it ends. The default is global: a case that
// set it and left it changed the warnings later cases in the package saw, so
// their results depended on the order the cases ran in.
func useDefaultImage(t *testing.T, engine, image string) {
	t.Helper()
	before, err := deploy.ProfileForEngine(engine)
	if err != nil {
		t.Fatal(err)
	}
	deploy.SetDefaultImage(engine, image)
	t.Cleanup(func() { deploy.SetDefaultImage(engine, before.DefaultImage) })
}
