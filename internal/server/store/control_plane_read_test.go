package store

import "testing"

// controlPlaneIdentityOf is st's identity, created on first use.
func controlPlaneIdentityOf(t *testing.T, st *Store) ControlPlaneIdentity {
	t.Helper()
	identity, err := st.EnsureControlPlaneIdentity()
	if err != nil {
		t.Fatal(err)
	}
	return identity
}
