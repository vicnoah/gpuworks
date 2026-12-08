// Command sessionreach checks that every route of the management API keeps
// the class it is given toward agent sessions (ADR 0126 decision 3,
// docs/adr/0126-agent-network-events-outside-control-plane-only-businesses.md).
//
// The api package classifies every route (routeSessionClasses:
// control_plane, session_display or session) and every member of its
// dependencies (depsMemberGroups: none, read or call). This command reads
// the registrations from the router's construction, checks that they are
// the route inventory, and follows a reference graph inside the package
// from each route's handler and middleware to the dependency members it
// reaches (graph.go). A control_plane route reaching a read or call
// member, or a session_display route reaching a call member, fails with
// its path. A route that reads the router itself re-enters it in process
// (the assistant's tools) and counts as reaching a call.
//
// It also checks that the api package does not import the hub, so that
// sessions reach it only through its dependencies, and that the gateway's
// model list and per-key authentication reach no Tunneler (proxy.go).
//
// The last lines are measurements for scripts/arch-constraints.txt:
//
//	measure api_route_session_violations <n>
//	measure api_routes_unclassified <n>
//	measure api_deps_members_unclassified <n>
//	measure api_routes_session <n>
//
// Exit status: 0 clean, 1 a violation, 2 the packages did not load.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
)

type target struct {
	api, proxy, hub string
}

var server = target{
	api:   "gpuworks.ai/gpuworks/internal/server/api",
	proxy: "gpuworks.ai/gpuworks/internal/server/proxy",
	hub:   "gpuworks.ai/gpuworks/internal/server/hub",
}

func main() {
	dir := flag.String("C", ".", "module root")
	verbose := flag.Bool("v", false, "list the members every route reaches")
	one := flag.String("route", "", `print every path of one route, e.g. "GET /api/v1/nodes"`)
	list := flag.Bool("members", false, "list every member of Deps with its group (- when unclassified)")
	flag.Parse()
	rep, err := check(*dir, server)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sessionreach:", err)
		os.Exit(2)
	}
	if *list {
		for _, k := range rep.members {
			fmt.Println(k)
		}
		return
	}
	rep.write(os.Stdout, *verbose, *one)
	if rep.failed() {
		os.Exit(1)
	}
}

// importChain is the chain of imports from pkg to forbidden, empty when pkg
// does not import it.
func importChain(dir, pkg, forbidden string) ([]string, error) {
	cmd := exec.Command("go", "list", "-deps", "-f", `{{.ImportPath}}{{range .Imports}} {{.}}{{end}}`, pkg)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list %s: %w", pkg, err)
	}
	imports := map[string][]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		f := strings.Fields(line)
		if len(f) > 0 {
			imports[f[0]] = f[1:]
		}
	}
	if _, ok := imports[forbidden]; !ok {
		return nil, nil
	}
	prev := map[string]string{pkg: ""}
	queue := []string{pkg}
	for len(queue) > 0 {
		p := queue[0]
		queue = queue[1:]
		if p == forbidden {
			var chain []string
			for ; p != ""; p = prev[p] {
				chain = append([]string{p}, chain...)
			}
			return chain, nil
		}
		for _, q := range imports[p] {
			if _, seen := prev[q]; !seen {
				prev[q] = p
				queue = append(queue, q)
			}
		}
	}
	return nil, nil
}

func (r *report) write(w io.Writer, verbose bool, one string) {
	if one != "" {
		r.writeRoute(w, one)
		return
	}
	for _, e := range r.errs {
		fmt.Fprintln(w, "ERROR", e)
	}
	if len(r.hubChain) > 0 {
		fmt.Fprintf(w, "ERROR the api package imports the hub: %s\n", strings.Join(r.hubChain, " -> "))
	}
	for _, k := range r.sourceOnly {
		fmt.Fprintf(w, "ERROR route registered in the source but not in the inventory: %s\n", k)
	}
	for _, k := range r.inventoryOnly {
		fmt.Fprintf(w, "ERROR route in the inventory that the check found no registration for: %s\n", k)
	}
	for _, k := range r.unclassifiedRoutes {
		fmt.Fprintf(w, "UNCLASSIFIED route %s: add it to %s\n", k, routeTableVar)
	}
	for _, k := range r.staleRoutes {
		fmt.Fprintf(w, "ERROR %s classifies %s, which is no route\n", routeTableVar, k)
	}
	for _, k := range r.missingMembers {
		fmt.Fprintf(w, "UNCLASSIFIED member %s: add it to %s\n", k, memberTableVar)
	}
	for _, k := range r.staleMembers {
		fmt.Fprintf(w, "ERROR %s classifies %s, which is no member of %s\n", memberTableVar, k, depsType)
	}
	for _, v := range r.violations {
		fmt.Fprintf(w, "VIOLATION %s %s reaches %s member %s:\n    %s -> %s\n", v.class, v.route, v.reach.hit.group, v.reach.hit.what, strings.Join(v.reach.path, " -> "), v.reach.hit.what)
	}
	for _, v := range r.proxy.violations {
		fmt.Fprintf(w, "VIOLATION the gateway reaches %s:\n    %s -> %s\n", v.hit.what, strings.Join(v.path, " -> "), v.hit.what)
	}
	for _, e := range r.proxy.errs {
		fmt.Fprintln(w, "ERROR", e)
	}
	if verbose {
		for _, k := range sortedKeys(r.reached) {
			fmt.Fprintf(w, "route %s (%s):\n", k, r.classOf[k])
			for _, m := range r.reached[k] {
				fmt.Fprintf(w, "    %s %s\n", m.hit.group, m.hit.what)
			}
		}
	}
	fmt.Fprintf(w, "sessionreach: %d routes (%d control_plane, %d session_display, %d session); gateway Tunneler fields: %s\n",
		len(r.inventory), r.classCount[classControl], r.classCount[classDisplay], r.classCount[classSession], strings.Join(r.proxy.fields, ", "))
	fmt.Fprintf(w, "measure api_route_session_violations %d\n", r.violatingRoutes())
	fmt.Fprintf(w, "measure api_routes_unclassified %d\n", len(r.unclassifiedRoutes))
	fmt.Fprintf(w, "measure api_deps_members_unclassified %d\n", len(r.missingMembers))
	fmt.Fprintf(w, "measure api_routes_session %d\n", r.classCount[classSession])
}

// writeRoute prints every member one route reaches, each with its path.
func (r *report) writeRoute(w io.Writer, k string) {
	members, ok := r.reached[k]
	if !ok {
		fmt.Fprintf(w, "no route %q (write it as the inventory does, e.g. \"GET /api/v1/nodes\")\n", k)
		return
	}
	fmt.Fprintf(w, "route %s (%s):\n", k, r.classOf[k])
	if len(members) == 0 {
		fmt.Fprintln(w, "    reaches no member")
	}
	for _, m := range members {
		fmt.Fprintf(w, "    %s %s: %s -> %s\n", m.hit.group, m.hit.what, strings.Join(m.path, " -> "), m.hit.what)
	}
}
