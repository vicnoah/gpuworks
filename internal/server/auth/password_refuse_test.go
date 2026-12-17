package auth

import (
	"strings"
	"testing"
)

// Run with the tag the server's tests take, as make test does:
//
//	CGO_ENABLED=0 go test -tags tenantguard -run 'TestRefusePassword' ./internal/server/auth/

// RefusePassword hashes the password once, with the parameters a stored
// hash has, and matches nothing: not the empty password, not the zero key's
// own bytes.
func TestRefusePasswordDoesTheWorkOfACheckAndMatchesNothing(t *testing.T) {
	stored, err := HashPassword("anything")
	if err != nil {
		t.Fatal(err)
	}
	params := func(encoded string) string { return strings.Join(strings.Split(encoded, "$")[:4], "$") }
	if params(noAccountHash) != params(stored) {
		t.Fatalf("the stand-in hash has %s, a stored one %s", params(noAccountHash), params(stored))
	}
	for _, pw := range []string{"", "anything", strings.Repeat("\x00", argonKeyLen)} {
		before := PasswordChecks()
		if RefusePassword(pw) {
			t.Fatalf("RefusePassword(%q) accepted it", pw)
		}
		if VerifyPassword(pw, noAccountHash) {
			t.Fatalf("%q matches the stand-in hash", pw)
		}
		if n := PasswordChecks() - before; n != 2 {
			t.Fatalf("refusing and checking %q hashed it %d times, want 2", pw, n)
		}
	}
}
