package datafloor

import (
	"errors"
	"fmt"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/pkg/extapi"
)

//	CGO_ENABLED=0 go test -run 'TestRelease|TestTheFloorFollows' ./internal/server/datafloor/

// A release is below the floor by its major, minor and patch numbers,
// whatever its build time; a build described from a later tag is not. Any
// other id (a nightly commit, a local build) is below the floor unless it
// was built at or after the floor's commit.
func TestReleasesBelowTheFloor(t *testing.T) {
	for release, below := range map[string]bool{
		"v26.11.9":            true,
		"v26.11.9-3-gabc1234": true,
		"v25.99.99":           true,
		"v26.12.0":            false,
		"v26.12.0-5-gabc1234": false,
		"v26.12.0-rc.1":       false,
		"v26.12.1":            false,
		"v27.1.0":             false,
		"v26.12.0+build.7":    false,
		" v26.12.3 ":          false,
		"26.12.0":             true,
		"dev":                 true,
		"":                    true,
		"v26.12":              true,
		"v26.012.0":           true,
		"v26.12.x":            true,
		"abc1234":             true,
	} {
		if got := BelowReleaseFloor(Release{ID: release}); got != below {
			t.Errorf("BelowReleaseFloor(%q) = %t, want %t", release, got, below)
		}
	}
	for _, release := range []string{"v26.11.9", "v26.11.9-3-gabc1234"} {
		if !BelowReleaseFloor(Release{ID: release, BuiltAt: "2027-06-01T00:00:00Z"}) {
			t.Errorf("%s built after the floor is not below it; a version counts by its number", release)
		}
	}
	for built, below := range map[string]bool{
		ReleaseFloorBuiltAt:         false,
		"2026-11-26T20:48:50+08:00": false,
		"2026-12-08T03:00:00Z":      false,
		"2026-11-26T12:48:49Z":      true,
		"2026-10-11T00:11:18Z":      true,
		"2026-12-08":                true,
		"":                          true,
	} {
		if got := BelowReleaseFloor(Release{ID: "b5137981c", BuiltAt: built}); got != below {
			t.Errorf("a nightly built at %q: below = %t, want %t", built, got, below)
		}
	}
}

// Data that has had a second tenant (tenancy at version 2 or above) refuses
// a release below the floor with SERVER_RELEASE_TOO_OLD_FOR_DATA naming the
// release, the floor and the marker; data that has not, and a release at or
// above the floor, refuse nothing.
func TestReleaseRefusedOnlyForDataItIsTooOldFor(t *testing.T) {
	at := func(v int) []extapi.Marker {
		return []extapi.Marker{{Name: "account_states", Version: 1}, {Name: TenancyMarker, Version: v, WrittenBy: "v26.12.4"}}
	}
	err := CheckRelease(at(2), Release{ID: "v26.11.3", BuiltAt: "2027-01-01T00:00:00Z"})
	var refusal *messages.ProductError
	if !errors.As(err, &refusal) || refusal.Code() != messages.ErrorServerReleaseTooOldForData ||
		fmt.Sprint(refusal.Params()) != "map[marker:tenancy needs:v26.12.0 release:v26.11.3 version:2]" {
		t.Fatalf("a release below the floor on data with a second tenant = %v", err)
	}
	for name, c := range map[string]struct {
		markers []extapi.Marker
		release string
	}{
		"one tenant":                  {at(1), "v26.11.3"},
		"no marker":                   {nil, "v26.11.3"},
		"the floor":                   {at(2), "v26.12.0"},
		"newer":                       {at(3), "v27.1.0"},
		"another marker at version 2": {[]extapi.Marker{{Name: "account_states", Version: 2}}, "v26.11.3"},
	} {
		if err := CheckRelease(c.markers, Release{ID: c.release}); err != nil {
			t.Errorf("%s: %v, want no refusal", name, err)
		}
	}
	if err := CheckRelease(at(2), Release{ID: "dev"}); !errors.As(err, &refusal) {
		t.Fatalf("a local build on data with a second tenant = %v, want the refusal", err)
	}
	if err := CheckRelease(at(2), Release{ID: "b5137981c", BuiltAt: "2026-12-08T03:00:00Z"}); err != nil {
		t.Fatalf("a nightly built after the floor on data with a second tenant = %v, want no refusal", err)
	}
}

// The floor follows the marker the store writes.
func TestTheFloorFollowsTheStoresTenancyMarker(t *testing.T) {
	if TenancyMarker != store.TenancyMarker {
		t.Fatalf("TenancyMarker = %q, the store writes %q", TenancyMarker, store.TenancyMarker)
	}
}
