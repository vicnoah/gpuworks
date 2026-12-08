//go:build !unix

package store

import (
	"errors"
	"os"

	"gpuworks.ai/gpuworks/internal/server/cluster"
)

// maintenanceAccount: a replicated database exists on Linux only.
func maintenanceAccount(os.FileInfo, os.FileInfo, string, int) (*cluster.HelperAccount, error) {
	return nil, errors.New("a replicated database requires Linux")
}

func createLockLikeDataDir(string, string) error { return nil }
