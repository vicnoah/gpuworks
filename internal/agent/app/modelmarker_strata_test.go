package app

import (
	"os"
	"path/filepath"
	"testing"
)

// A directory of Strata's native packs (config.json beside .strata files, no
// safetensors) is a model that is present.
func TestIsModelPresentWithStrataPacks(t *testing.T) {
	dir := t.TempDir()
	write := func(name string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("config.json")
	if isModelPresent(dir) {
		t.Fatal("a config.json alone is not a model")
	}
	write("Inkling-2-Mini-SQ-15.strata")
	if !isModelPresent(dir) {
		t.Fatal("config.json with a .strata pack is not recognized as present")
	}
}
