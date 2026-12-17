package seed

import (
	"fmt"
	"io/fs"
	"path"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestBuiltinSpecsOfOneVendorAreContiguous keeps the specs of each built-in
// model.yaml grouped by gpus.vendor. A new recipe goes after the last spec of
// its vendor, so pull requests adding recipes for different vendors insert at
// different places in the file instead of all appending at its end, where
// any two of them conflict. Matching never weighs one vendor's spec against
// another's, and grouping keeps the relative order of each vendor's specs,
// so it cannot change which spec is selected. See "model.yaml 与 spec 的关系" in
// docs/reference/inference-catalog-package.md.
//
//	go test ./internal/server/inferencecatalog/seed -run '^TestBuiltinSpecsOfOneVendorAreContiguous$'
func TestBuiltinSpecsOfOneVendorAreContiguous(t *testing.T) {
	checked := 0
	err := fs.WalkDir(embeddedCatalog, "catalog/models", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || path.Base(name) != "model.yaml" {
			return err
		}
		data, err := fs.ReadFile(embeddedCatalog, name)
		if err != nil {
			return err
		}
		var model struct {
			Specs []struct {
				Name string `yaml:"name"`
				GPUs struct {
					Vendor string `yaml:"vendor"`
				} `yaml:"gpus"`
			} `yaml:"specs"`
		}
		if err := yaml.Unmarshal(data, &model); err != nil {
			t.Errorf("%s: %v", name, err)
			return nil
		}
		checked++
		names := make([]string, len(model.Specs))
		vendors := make([]string, len(model.Specs))
		for i, spec := range model.Specs {
			// chipmatch compares vendors trimmed and case-folded.
			names[i], vendors[i] = spec.Name, strings.ToLower(strings.TrimSpace(spec.GPUs.Vendor))
		}
		if problem := vendorGroupProblem(names, vendors); problem != "" {
			t.Errorf("%s: %s", name, problem)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if checked == 0 {
		t.Fatal("found no built-in model.yaml under catalog/models")
	}
}

// vendorGroupProblem names the first spec that comes back to a vendor after
// another vendor's specs, and where it belongs, or returns "".
func vendorGroupProblem(names, vendors []string) string {
	last := map[string]int{}
	for i, vendor := range vendors {
		if at, seen := last[vendor]; seen && at != i-1 {
			return fmt.Sprintf("spec %q (gpus.vendor %q) is separated from the other %q specs by %q (%q); "+
				"move it to follow %q, and add new recipes after the last spec of their vendor",
				names[i], vendor, vendor, names[i-1], vendors[i-1], names[at])
		}
		last[vendor] = i
	}
	return ""
}

func TestVendorGroupProblemNamesTheSpecThatReturnsToAVendor(t *testing.T) {
	for _, tc := range []struct {
		name    string
		vendors []string
		want    string
	}{
		{"empty", nil, ""},
		{"one vendor", []string{"nvidia", "nvidia"}, ""},
		{"grouped", []string{"nvidia", "nvidia", "ascend", "ppu", "ppu"}, ""},
		{"empty vendor grouped too", []string{"", "", "nvidia"}, ""},
		{"interleaved", []string{"nvidia", "ppu", "nvidia"}, `spec "s2" (gpus.vendor "nvidia") is separated from the other "nvidia" specs by "s1" ("ppu"); move it to follow "s0", and add new recipes after the last spec of their vendor`},
		{"returns after two", []string{"ascend", "nvidia", "nvidia", "hygon", "nvidia"}, `spec "s4" (gpus.vendor "nvidia") is separated from the other "nvidia" specs by "s3" ("hygon"); move it to follow "s2", and add new recipes after the last spec of their vendor`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			names := make([]string, len(tc.vendors))
			for i := range names {
				names[i] = "s" + string(rune('0'+i))
			}
			if got := vendorGroupProblem(names, tc.vendors); got != tc.want {
				t.Fatalf("got  %s\nwant %s", got, tc.want)
			}
		})
	}
}
