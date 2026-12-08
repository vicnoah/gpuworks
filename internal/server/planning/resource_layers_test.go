package planning

import (
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/deploy"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// The next container's limits resolve from the deployment's own layer, its
// template snapshot's (not the spec table) and the site default per card,
// for the instance's own cards, decoding the snapshot as a launch does. No
// store is opened.
func TestNextContainerResourcesResolvesTheStoredLayers(t *testing.T) {
	site := deploy.SiteResourceDefault{CPUPerCardMillis: 2000, MemoryPerCardBytes: 8 << 30}
	snapshot := `{"cpu_limit_millis":6000,"memory_limit_bytes":-1}`
	for _, tc := range []struct {
		name  string
		dep   store.Deployment
		cards int
		want  *proto.ContainerResources
	}{
		{"site default times cards", store.Deployment{}, 2, &proto.ContainerResources{CPUMillis: 4000, MemoryBytes: 16 << 30, CPUSource: "site_default", MemorySource: "site_default"}},
		{"template snapshot wins over site, -1 stops it", store.Deployment{CatalogSelectionSnapshot: snapshot}, 2, &proto.ContainerResources{CPUMillis: 6000, CPUSource: "template", MemorySource: "template"}},
		{"deployment wins", store.Deployment{CatalogSelectionSnapshot: snapshot, CPULimitMillis: 1500, MemoryLimitBytes: 4 << 30}, 2, &proto.ContainerResources{CPUMillis: 1500, MemoryBytes: 4 << 30, CPUSource: "deployment", MemorySource: "deployment"}},
		{"everything says none", store.Deployment{CPULimitMillis: -1, MemoryLimitBytes: -1}, 2, nil},
		{"an unreadable snapshot fails the launch, so names nothing", store.Deployment{CatalogSelectionSnapshot: `[]`, CPULimitMillis: 1500}, 2, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := NextContainerResources(&tc.dep, site, tc.cards)
			if (got == nil) != (tc.want == nil) || (got != nil && *got != *tc.want) {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}
