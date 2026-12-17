package app

import (
	"errors"
	"fmt"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/pkg/extapi"
)

// Run with the tag the server's tests take, as make test does:
//
//	CGO_ENABLED=0 go test -tags tenantguard -run TestDataFileTenancy ./internal/server/app/

// fakeTenancyFile is a tenancy record that can fail its read or its write.
type fakeTenancyFile struct {
	version           int
	readErr, raiseErr error
	raised            []int
}

func (f *fakeTenancyFile) Tenancy() (int, error) { return f.version, f.readErr }
func (f *fakeTenancyFile) RaiseTenancy(v int) error {
	if f.raiseErr != nil {
		return f.raiseErr
	}
	f.raised = append(f.raised, v)
	f.version = max(f.version, v)
	return nil
}

func tenancyAt(version int) []extapi.Marker {
	return []extapi.Marker{{Name: "pstate.availability", Version: 1}, {Name: store.TenancyMarker, Version: version, WrittenBy: "v26.12.0"}}
}

// A file at or below the database's tenancy version is raised to it; one
// above it refuses the start with DATA_FILE_AHEAD_OF_DATABASE naming the
// file and both versions, before any file is written; a failed read or
// write of a record fails the start with its cause.
func TestDataFileTenancyRefusesAFileAheadOfTheDatabase(t *testing.T) {
	ux, stats := &fakeTenancyFile{}, &fakeTenancyFile{version: 1}
	if err := checkDataFileTenancy(tenancyAt(1), tenancyFile{"ux.db", ux}, tenancyFile{"stats.db", stats}); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(ux.raised, stats.raised) != "[1] [1]" {
		t.Fatalf("raised %v and %v, want both to 1", ux.raised, stats.raised)
	}

	ux, stats = &fakeTenancyFile{version: 1}, &fakeTenancyFile{version: 2}
	err := checkDataFileTenancy(tenancyAt(1), tenancyFile{"ux.db", ux}, tenancyFile{"stats.db", stats})
	var refusal *messages.ProductError
	if !errors.As(err, &refusal) || refusal.Code() != messages.ErrorDataFileAheadOfDatabase ||
		fmt.Sprint(refusal.Params()) != "map[database_version:1 file:stats.db version:2]" {
		t.Fatalf("a file ahead of the database = %v, want %s for stats.db", err, messages.ErrorDataFileAheadOfDatabase)
	}
	if len(ux.raised)+len(stats.raised) != 0 {
		t.Fatalf("a refused start wrote the records: %v %v", ux.raised, stats.raised)
	}

	// A database without the marker (none before migration 257 writes it)
	// refuses a file that has a record, and writes nothing to one without.
	err = checkDataFileTenancy(nil, tenancyFile{"ux.db", &fakeTenancyFile{version: 1}})
	if !errors.As(err, &refusal) || refusal.Code() != messages.ErrorDataFileAheadOfDatabase {
		t.Fatalf("a file with a record beside a database without the marker = %v", err)
	}
	empty := &fakeTenancyFile{}
	if err := checkDataFileTenancy(nil, tenancyFile{"ux.db", empty}); err != nil || len(empty.raised) != 0 {
		t.Fatalf("no marker, no record = %v, raised %v", err, empty.raised)
	}

	readFailed := errors.New("injected read failure")
	if err := checkDataFileTenancy(tenancyAt(1), tenancyFile{"ux.db", &fakeTenancyFile{readErr: readFailed}}); !errors.Is(err, readFailed) {
		t.Fatalf("a failed read = %v", err)
	}
	writeFailed := errors.New("injected write failure")
	if err := checkDataFileTenancy(tenancyAt(2), tenancyFile{"stats.db", &fakeTenancyFile{raiseErr: writeFailed}}); !errors.Is(err, writeFailed) {
		t.Fatalf("a failed write = %v", err)
	}
}
