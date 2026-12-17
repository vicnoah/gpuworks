package cli

import (
	"errors"
	"path/filepath"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/pkg/extapi"
)

// Run with the tag the server's tests take, as make test does:
//
//	CGO_ENABLED=0 go test -tags tenantguard -run TestMaintenanceCommandsRefuseADatabaseANewerBuildWrote ./internal/server/cli/

// A maintenance command refuses a database a newer build wrote, as serve
// does (ADR 0094 decision 7.4): a tenancy marker this build does not read
// is PLUGIN_STATE_TOO_NEW naming the marker and the release that wrote it,
// before the command changes anything, and the database is closed again
// (the next command opens it). At the version this build reads the
// commands run.
func TestMaintenanceCommandsRefuseADatabaseANewerBuildWrote(t *testing.T) {
	data := t.TempDir()
	db := seedAdmin(t, data)
	mark := func(version int) {
		t.Helper()
		st, err := store.Open(db, bus.New())
		if err != nil {
			t.Fatal(err)
		}
		if err := st.SetPluginMarker(extapi.Marker{Name: store.TenancyMarker, Version: version, WrittenBy: "v99.1.0"}); err != nil {
			t.Fatal(err)
		}
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
	}
	mark(store.TenancyMarkerVersion + 1)
	for name, run := range map[string]func() error{
		"reset-password": func() error {
			return (Options{}).resetPassword(discardLog(), []string{"--data", data, "--password", "new-admin-password-2026"})
		},
		"migrate": func() error { return (Options{}).migrate(discardLog(), []string{"--data", data}) },
		"extra command store": func() error {
			st, err := (Env{}).OpenMaintenanceStore(data, "")
			if err == nil {
				_ = st.Close()
			}
			return err
		},
	} {
		err := run()
		var refusal *extapi.Error
		if !errors.As(err, &refusal) || refusal.Code != extapi.ErrorStateTooNew || refusal.Params["marker"] != store.TenancyMarker || refusal.Params["needs"] != "v99.1.0" {
			t.Fatalf("%s on a newer database = %v, want %s naming %s and v99.1.0", name, err, extapi.ErrorStateTooNew, store.TenancyMarker)
		}
	}
	if !verifyPassword(t, db, "old-admin-password-2026") || verifyPassword(t, db, "new-admin-password-2026") {
		t.Fatal("the refused reset-password changed the password")
	}

	mark(store.TenancyMarkerVersion)
	if err := (Options{}).resetPassword(discardLog(), []string{"--db", filepath.Join(data, "gpuworks.db"), "--password", "new-admin-password-2026"}); err != nil {
		t.Fatalf("reset-password at the version this build reads: %v", err)
	}
	if !verifyPassword(t, db, "new-admin-password-2026") {
		t.Fatal("the new password does not log in")
	}
}
