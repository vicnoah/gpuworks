package imagecatalog

import (
	"encoding/json"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/imagecatalog/manifest"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

func TestCatalogOwnsDGPUMemoryQuotaDeclaration(t *testing.T) {
	testImageDeclaration(t, "gpuworks/gpuworks-runner:cann9.2-910b-vllm0.32.0rc1-r1", false)
}

func TestCatalogOwnsMooncakeDeclaration(t *testing.T) {
	testImageDeclaration(t, "gpuworks/gpuworks-runner:dtk26.04-vllm0.18.1-r2", true)
}

func testImageDeclaration(t *testing.T, image string, mooncake bool) {
	st, err := store.Open(memdb.DSN(t, "imagecatalog_capability"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	mirror := "quay.io/" + image
	catalog, err := Seed()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ImportManifest(st, SeedJSON()); err != nil {
		t.Fatal(err)
	}
	check := func(ref string, want *bool) {
		t.Helper()
		row, err := st.ResolveImageRef(ref)
		if err != nil {
			t.Fatal(err)
		}
		got := row.DGPUSupported
		if mooncake {
			got = row.MooncakeSupported
		}
		if (got == nil) != (want == nil) || want != nil && *got != *want {
			t.Fatalf("capability declaration for %q: row=%+v, want %v", ref, row, want)
		}
	}
	check(image, new(false))
	check(mirror, new(false))
	check("swr.cn-southwest-2.myhuaweicloud.com/gpuworks/gpuworks-runner:hggc13.0-vllm0.34.0-r1", nil)

	importCapability := func(version string, support *bool) {
		t.Helper()
		for _, series := range catalog.Series {
			for i := range series.Versions {
				if series.Versions[i].ImageRef == image {
					if mooncake {
						series.Versions[i].Capabilities.Mooncake = support
					} else {
						series.Versions[i].Capabilities.DGPU = support
					}
				}
			}
		}
		catalog.CatalogVersion = version
		catalog.SHA256 = manifest.ComputeSHA256(catalog)
		body, err := json.Marshal(catalog)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ImportManifest(st, body); err != nil {
			t.Fatal(err)
		}
		check(mirror, support)
	}
	importCapability("test-supported", new(true))
	importCapability("test-cleared", nil)
}
