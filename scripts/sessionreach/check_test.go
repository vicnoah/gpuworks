package main

import (
	"bytes"
	"reflect"
	"sort"
	"strings"
	"testing"
)

const fixtureHub = "gpuworks.ai/gpuworks/scripts/sessionreach/testdata/fixture/hub"

var fixture = target{api: "./testdata/fixture/api", proxy: "./testdata/fixture/proxy", hub: fixtureHub}

func checkFixture(t *testing.T, tg target) *report {
	t.Helper()
	rep, err := check(".", tg)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func violationLines(vs []violation) []string {
	var out []string
	for _, v := range vs {
		out = append(out, v.class+" "+v.route+" "+v.reach.hit.group+" "+v.reach.hit.what)
	}
	sort.Strings(out)
	return out
}

// The fixture holds one route for each way a handler reaches a member
// (ADR 0126 "验证"): through a helper, a method value, a closure, a
// service's constructor and a closure stored when the router was built;
// a field whose methods span groups handed out whole, and a type assertion
// on a member; the router read to re-enter it; a handler held in a local
// of the router's construction, a closure capturing a local that holds a
// member, a hook put in a package map by init, and a hook set on another
// package's struct. Each is reported once, at its member. A nil
// comparison, a call through an interface of the package, a handler no
// route names, and reads within a session_display route are not.
func TestCheckFindsEveryReachOnTheFixture(t *testing.T) {
	rep := checkFixture(t, fixture)
	want := []string{
		"control_plane GET /api/captured read Online",
		"control_plane GET /api/closure call CallNode",
		"control_plane GET /api/foreign call CallNode",
		"control_plane GET /api/helper read Online",
		"control_plane GET /api/local call CallNode",
		"control_plane GET /api/map call CallNode",
		"control_plane GET /api/service read Online",
		"control_plane GET /api/stored call CallNode",
		"control_plane POST /api/reenter call " + reentryMemberAt,
		"session_display GET /api/assert call AI (used whole)",
		"session_display GET /api/method-value call CallNode",
		"session_display GET /api/whole call Preparation (used whole)",
	}
	sort.Strings(want)
	if got := violationLines(rep.violations); !reflect.DeepEqual(got, want) {
		t.Fatalf("violations\n got %q\nwant %q", got, want)
	}
	for _, v := range rep.violations {
		if len(v.reach.path) == 0 || v.reach.path[0] != v.route {
			t.Fatalf("%s: the path does not start at the route: %q", v.route, v.reach.path)
		}
	}
	stored := rep.reached["GET /api/stored"]
	if len(stored) == 0 || !strings.Contains(strings.Join(stored[0].path, " -> "), "value stored in field hook") {
		t.Fatalf("the stored closure is not reached through the field it is stored in: %+v", stored)
	}
	if rep.violatingRoutes() != 12 {
		t.Fatalf("violating routes = %d, want 12", rep.violatingRoutes())
	}
}

func TestCheckReportsTheTablesAgainstTheCode(t *testing.T) {
	rep := checkFixture(t, fixture)
	for _, c := range []struct {
		name      string
		got, want []string
	}{
		{"unclassified routes", rep.unclassifiedRoutes, []string{"GET /api/unclassified"}},
		{"stale routes", rep.staleRoutes, []string{"GET /api/gone"}},
		{"unclassified members", rep.missingMembers, []string{"Unclassified"}},
		{"stale members", rep.staleMembers, []string{"Removed"}},
		{"routes only in the source", rep.sourceOnly, nil},
		{"routes only in the inventory", rep.inventoryOnly, nil},
	} {
		if !reflect.DeepEqual(c.got, c.want) {
			t.Errorf("%s = %q, want %q", c.name, c.got, c.want)
		}
	}
	if want := []string{"gpuworks.ai/gpuworks/scripts/sessionreach/testdata/fixture/api", fixtureHub}; !reflect.DeepEqual(rep.hubChain, want) {
		t.Errorf("hub import chain = %q, want %q", rep.hubChain, want)
	}
	// The fixture's store is declared in a package that imports the hub, so
	// it cannot be classified as a whole type.
	if joined := strings.Join(rep.errs, "\n"); !strings.Contains(joined, "Store.* classifies all of gpuworks.ai/gpuworks/scripts/sessionreach/testdata/fixture/api at once, but it imports the hub") {
		t.Errorf("errors lack the whole-type store importing the hub:\n%s", joined)
	}
	if !rep.failed() {
		t.Fatal("the fixture's report did not fail")
	}
	var out bytes.Buffer
	rep.write(&out, false, "")
	for _, line := range []string{
		"measure api_route_session_violations 12",
		"measure api_routes_unclassified 1",
		"measure api_deps_members_unclassified 1",
		"measure api_routes_session 11",
		"UNCLASSIFIED route GET /api/unclassified",
		"UNCLASSIFIED member Unclassified",
		"ERROR the api package imports the hub",
	} {
		if !strings.Contains(out.String(), line) {
			t.Errorf("output lacks %q:\n%s", line, out.String())
		}
	}
}

// The gateway's model list reaches a Tunneler field through the route
// table and calls its method, and reaches OpenTunnel through a transport
// whose dialer New built in a local; the authentication only compares the
// hub with nil, and the tunnelling handler is not where the check starts.
func TestCheckFollowsTheGatewayToItsTunnelers(t *testing.T) {
	rep := checkFixture(t, fixture)
	if want := []string{"Proxy.hub", "retryTransport.hub", "routeTable.hub"}; !reflect.DeepEqual(rep.proxy.fields, want) {
		t.Fatalf("Tunneler fields = %q, want %q", rep.proxy.fields, want)
	}
	var got []string
	for _, v := range rep.proxy.violations {
		got = append(got, v.hit.what+" via "+strings.Join(v.path, " -> "))
	}
	want := []string{
		"Tunneler.Online via (*Proxy).ModelsHandler -> func literal at proxy.go:58 -> (*routeTable).servedNames",
		"Tunneler.OpenTunnel via (*Proxy).ModelsHandler -> func literal at proxy.go:58 -> value stored in field transport (proxy.go:24) -> value stored in var t (proxy.go:37) -> func literal at proxy.go:37",
		"field hub of type Tunneler via (*Proxy).ModelsHandler -> func literal at proxy.go:58 -> (*routeTable).servedNames",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("gateway violations\n got %q\nwant %q", got, want)
	}
}

// Leaving one registration helper unread (as if the check did not know it)
// makes the routes read from the source differ from the inventory.
func TestAMissedRegistrationMakesTheRoutesDiffer(t *testing.T) {
	extensionMounts["extraRoutes"] = true
	defer delete(extensionMounts, "extraRoutes")
	rep := checkFixture(t, fixture)
	if want := []string{"GET /api/extra"}; !reflect.DeepEqual(rep.inventoryOnly, want) {
		t.Fatalf("routes only in the inventory = %q, want %q", rep.inventoryOnly, want)
	}
}

// A registration the check cannot read is an error, and the routes it
// would have added are missing from what the source registers; one in a
// switch is read, one registered twice is an error.
func TestUnreadableRegistrationsAreErrors(t *testing.T) {
	rep := checkFixture(t, target{api: "./testdata/unreadable/api", proxy: "./testdata/fixture/proxy", hub: fixtureHub})
	joined := strings.Join(rep.errs, "\n")
	for _, want := range []string{
		"the route's pattern is not a constant",
		"the router is passed to a function the check cannot follow",
		"router call Mount is not one the check reads",
		"a router is used in a statement the check does not read",
		"route GET /known is registered twice",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("errors lack %q:\n%s", want, joined)
		}
	}
	if want := []string{"GET /dynamic", "GET /hidden", "GET /in-goroutine"}; !reflect.DeepEqual(rep.inventoryOnly, want) {
		t.Errorf("routes only in the inventory = %q, want %q", rep.inventoryOnly, want)
	}
	if !rep.failed() {
		t.Fatal("unreadable registrations did not fail")
	}
}

func TestCheckFailsOnAPackageThatDoesNotLoad(t *testing.T) {
	if _, err := check(".", target{api: "./testdata/missing", proxy: "./testdata/fixture/proxy", hub: fixtureHub}); err == nil {
		t.Fatal("a missing package should fail the check")
	}
}
