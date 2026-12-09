package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// coreMigrationVersions reads the core versions from the output of the
// packaged build's `gpuworks database-migrations` (store.SchemaInventory,
// read here by its wire shape so the tool does not link the store). Empty
// output is no list. The highest version must be the -database-migration
// the build printed as well; the index carries both, the list for consoles
// that check every applied migration and the highest for earlier ones.
func coreMigrationVersions(output string) ([]int, error) {
	if strings.TrimSpace(output) == "" {
		return nil, nil
	}
	var inventory struct {
		Core struct {
			Versions []int `json:"versions"`
		} `json:"core"`
	}
	if err := json.Unmarshal([]byte(output), &inventory); err != nil {
		return nil, fmt.Errorf("read -database-migrations: %w", err)
	}
	versions := inventory.Core.Versions
	if len(versions) == 0 {
		return nil, fmt.Errorf("-database-migrations lists no core migration")
	}
	for i := 1; i < len(versions); i++ {
		if versions[i] <= versions[i-1] {
			return nil, fmt.Errorf("-database-migrations core versions are not strictly ascending at %d", versions[i])
		}
	}
	return slices.Clip(versions), nil
}
