package tenantscope

import (
	"slices"
	"testing"
)

// A scope names exactly the ids it was built from, never 0, and the zero
// value names nothing.
func TestScopesNameOnlyTheirIDs(t *testing.T) {
	d := NewDeployments([]uint{9, 3, 3, 0, 7})
	if got := d.IDs(); !slices.Equal(got, []uint{3, 7, 9}) {
		t.Fatalf("IDs = %v, want [3 7 9]", got)
	}
	d.IDs()[0] = 99
	if got := d.IDs(); !slices.Equal(got, []uint{3, 7, 9}) {
		t.Fatalf("IDs handed out the scope's own slice: now %v", got)
	}
	if len((Deployments{}).IDs()) != 0 {
		t.Fatal("the zero deployment scope names something")
	}
	k := NewKeys([]uint{5, 0, 2}, false)
	if k.Keyless() || !slices.Equal(k.IDs(), []uint{2, 5}) {
		t.Fatalf("keys without keyless = %+v", k)
	}
	if !NewKeys(nil, true).Keyless() || (Keys{}).Keyless() || len((Keys{}).IDs()) != 0 {
		t.Fatal("keyless requests are in a scope only when it says so")
	}
}
