package api

import (
	"testing"

	"gpuworks.ai/gpuworks/internal/server/store"
)

// controlPlaneIdentityOf is st's identity, created on first use.
func controlPlaneIdentityOf(t *testing.T, st *store.Store) store.ControlPlaneIdentity {
	t.Helper()
	identity, err := st.EnsureControlPlaneIdentity()
	if err != nil {
		t.Fatal(err)
	}
	return identity
}
