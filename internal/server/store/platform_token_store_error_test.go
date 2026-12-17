package store

import (
	"database/sql/driver"
	"errors"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/auth"
)

// A read that fails is the store's error, not a refused token, on each of the
// two reads a check makes; nothing is remembered, so the same token verifies
// as soon as the store answers again.
func TestVerifyPlatformTokenStoreFailureIsNotARefusedToken(t *testing.T) {
	for _, table := range []string{"platform_tokens", "users"} {
		t.Run(table, func(t *testing.T) {
			s := newTestStore(t)
			if _, _, _, err := s.EnsureAdmin("admin", "gpuworks-test-password-2026"); err != nil {
				t.Fatal(err)
			}
			var admin User
			if err := s.db.Where("username = ?", "admin").First(&admin).Error; err != nil {
				t.Fatal(err)
			}
			full, row, err := s.InTenant(DefaultTenantID).CreatePlatformToken(admin.ID, "ci", PlatformTokenWrite, nil)
			if err != nil {
				t.Fatal(err)
			}
			armed, failed := failReadsOf(t, s, table, 0)
			armed.Store(true)
			token, user, err := s.VerifyPlatformToken(full)
			if err == nil || errors.Is(err, ErrInvalidPlatformToken) || !errors.Is(err, driver.ErrBadConn) {
				t.Fatalf("verify during a failed %s read = %v; want the store's error, not ErrInvalidPlatformToken", table, err)
			}
			if token != nil || user != nil {
				t.Fatalf("a failed check named a token or user: %+v %+v", token, user)
			}
			if failed.Load() == 0 {
				t.Fatalf("no %s read was failed; the fixture does not reach the check", table)
			}
			if _, ok := s.platformTokens.lookup(auth.HashPlatformToken(full), time.Now().UTC()); ok {
				t.Fatal("a failed check was remembered")
			}
			armed.Store(false)
			token, user, err = s.VerifyPlatformToken(full)
			if err != nil || token.ID != row.ID || user.ID != admin.ID {
				t.Fatalf("verify after the store recovered = %+v %+v %v", token, user, err)
			}
		})
	}
}

// A refused token stays refused while the store answers: an unknown token
// is ErrInvalidPlatformToken, never the store's error.
func TestVerifyPlatformTokenRefusalsAreErrInvalidPlatformToken(t *testing.T) {
	s := newTestStore(t)
	if _, _, _, err := s.EnsureAdmin("admin", "gpuworks-test-password-2026"); err != nil {
		t.Fatal(err)
	}
	var admin User
	if err := s.db.Where("username = ?", "admin").First(&admin).Error; err != nil {
		t.Fatal(err)
	}
	unknown, _ := auth.NewPlatformToken()
	past := time.Now().Add(-time.Minute)
	expired, _, err := s.InTenant(DefaultTenantID).CreatePlatformToken(admin.ID, "old", PlatformTokenRead, &past)
	if err != nil {
		t.Fatal(err)
	}
	revoked, revokedRow, err := s.InTenant(DefaultTenantID).CreatePlatformToken(admin.ID, "gone", PlatformTokenRead, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.InTenant(DefaultTenantID).DeletePlatformToken(admin.ID, revokedRow.ID); err != nil {
		t.Fatal(err)
	}
	orphan, _, err := s.InTenant(DefaultTenantID).CreatePlatformToken(admin.ID+100, "orphan", PlatformTokenRead, nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, presented := range map[string]string{
		"not a platform token": "gpw_not_a_platform_token",
		"unknown token":        unknown,
		"expired token":        expired,
		"revoked token":        revoked,
		"orphaned token":       orphan,
	} {
		if token, user, err := s.VerifyPlatformToken(presented); !errors.Is(err, ErrInvalidPlatformToken) || token != nil || user != nil {
			t.Errorf("%s = %+v %+v %v, want ErrInvalidPlatformToken", name, token, user, err)
		}
	}
}
