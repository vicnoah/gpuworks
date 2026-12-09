package store

import "testing"

// A store without a replicated database node of its own has none to hand the
// leadership over with.
func TestStoreWithoutADatabaseNodeHasNoHandoverNode(t *testing.T) {
	var nilStore *Store
	if _, ok := nilStore.DatabaseHandoverNode(); ok {
		t.Fatal("a nil store has a handover node")
	}
	if _, ok := (&Store{}).DatabaseHandoverNode(); ok {
		t.Fatal("a store without a database node has a handover node")
	}
}
