package serverconfig

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

// Every top-level key of server.yaml says where its value lives on a control
// plane cluster: the member's own (with why) or one replicated value (with
// its settings row). A key added to File without a row fails here, so a new
// business setting is a decision, not a per-member file entry by default
// (ADR 0120 decision 6).
func TestEveryServerYAMLKeyHasAScope(t *testing.T) {
	var keys []string
	typ := reflect.TypeOf(File{})
	for i := range typ.NumField() {
		tag := typ.Field(i).Tag.Get("yaml")
		name, _, _ := strings.Cut(tag, ",")
		if name == "" || name == "-" {
			t.Fatalf("field %s has no yaml key", typ.Field(i).Name)
		}
		keys = append(keys, name)
	}
	scopes := KeyScopes()
	for _, key := range keys {
		scope, ok := scopes[key]
		switch {
		case !ok:
			t.Errorf("server.yaml key %q has no scope: register it in keyScopes as PerMember (with why) or Replicated (with its settings row)", key)
		case scope.Scope == PerMember && (strings.TrimSpace(scope.Reason) == "" || scope.Setting != ""):
			t.Errorf("per-member key %q = %+v: a reason and no settings row", key, scope)
		case scope.Scope == Replicated && (scope.Setting == "" || scope.Reason != ""):
			t.Errorf("replicated key %q = %+v: a settings row and no reason", key, scope)
		case scope.Scope != PerMember && scope.Scope != Replicated:
			t.Errorf("key %q has scope %d", key, scope.Scope)
		}
	}
	for key := range scopes {
		if !slices.Contains(keys, key) {
			t.Errorf("keyScopes registers %q, which server.yaml does not have", key)
		}
	}
}
