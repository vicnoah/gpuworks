package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"gorm.io/gorm"
)

// Every error class a credential check can end with has one outcome, and a
// failure of the store is never a refusal or an acceptance.
func TestCheckOutcomeOfEveryErrorClass(t *testing.T) {
	until := time.Now().Add(time.Hour)
	storeFailure := errors.New("injected: no known leader")
	for _, tc := range []struct {
		name     string
		err      error
		password CheckOutcome
		apiKey   CheckOutcome
	}{
		{"nil", nil, CheckAccepted, CheckAccepted},
		{"rejected credentials", ErrNotFound, CheckRefused, CheckUnchecked},
		{"rejected credentials, wrapped", fmt.Errorf("sign in: %w", ErrNotFound), CheckRefused, CheckUnchecked},
		{"disabled account", ErrUserDisabled, CheckRefused, CheckUnchecked},
		{"locked account", &AccountLockedError{Lock: AccountLock{Reason: "admin", Until: &until}}, CheckRefused, CheckUnchecked},
		{"locked account, bare", ErrAccountLocked, CheckRefused, CheckUnchecked},
		{"invalid API key", ErrInvalidAPIKey, CheckUnchecked, CheckRefused},
		{"disabled API key owner", errAPIKeyOwnerDisabled, CheckRefused, CheckRefused},
		{"store failure", storeFailure, CheckUnchecked, CheckUnchecked},
		{"store failure, wrapped", fmt.Errorf("read API key: %w", storeFailure), CheckUnchecked, CheckUnchecked},
		{"timeout", context.DeadlineExceeded, CheckUnchecked, CheckUnchecked},
		{"cancelled", context.Canceled, CheckUnchecked, CheckUnchecked},
		// The store maps a missing row to its own sentinel; an unmapped
		// gorm error is a read that did not say who the caller is.
		{"unmapped gorm not found", gorm.ErrRecordNotFound, CheckUnchecked, CheckUnchecked},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := PasswordCheckOutcome(tc.err); got != tc.password {
				t.Errorf("PasswordCheckOutcome(%v) = %s, want %s", tc.err, got, tc.password)
			}
			if got := APIKeyCheckOutcome(tc.err); got != tc.apiKey {
				t.Errorf("APIKeyCheckOutcome(%v) = %s, want %s", tc.err, got, tc.apiKey)
			}
		})
	}
}

// The zero value decides nothing: an outcome a caller forgot to set must not
// count as a refusal or confirm a key.
func TestCheckOutcomeZeroValueIsUnchecked(t *testing.T) {
	var o CheckOutcome
	if o != CheckUnchecked || o.String() != "unchecked" {
		t.Fatalf("zero CheckOutcome = %d (%s), want unchecked", o, o)
	}
}
