package api

import (
	"os"
	"sort"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/batch"
)

const (
	routeActionsBegin = "<!-- route-actions:begin (make api-docs) -->"
	routeActionsEnd   = "<!-- route-actions:end -->"
)

// routeActionPage is one language's API reference and the words of its
// route action table.
type routeActionPage struct {
	path   string
	header string
	scope  map[auth.ActionScope]string
	level  map[auth.ActionLevel]string
}

var routeActionPages = []routeActionPage{
	{
		path:   "../../../docs/reference/api.md",
		header: "| Method | Path | 动作 | 范围 | 级别 |",
		scope:  map[auth.ActionScope]string{auth.ScopeTenant: "租户", auth.ScopeCatalog: "目录", auth.ScopePlatform: "平台"},
		level:  map[auth.ActionLevel]string{auth.LevelMember: "成员", auth.LevelAdmin: "管理员"},
	},
	{
		path:   "../../../docs-en/reference/api.md",
		header: "| Method | Path | Action | Scope | Level |",
		scope:  map[auth.ActionScope]string{auth.ScopeTenant: "tenant", auth.ScopeCatalog: "catalog", auth.ScopePlatform: "platform"},
		level:  map[auth.ActionLevel]string{auth.LevelMember: "member", auth.LevelAdmin: "administrator"},
	},
}

// routeActionRows are the documented routes and their actions: every core
// route that names one, a route mounted for every method once as "*", and
// the /v1 batch routes; by path, then method.
func routeActionRows(t *testing.T) [][3]string {
	t.Helper()
	seen := map[string]bool{}
	var rows [][3]string
	add := func(method, pattern string, a auth.Action) {
		if seen[method+" "+pattern] {
			return
		}
		seen[method+" "+pattern] = true
		rows = append(rows, [3]string{method, pattern, a.Name()})
	}
	for _, route := range coreInventory(t) {
		if a, ok := coreRouteActions[route[0]+" "+route[1]]; ok {
			add(route[0], route[1], a)
		} else if a, ok := coreRouteActions["* "+route[1]]; ok {
			add("*", route[1], a)
		}
	}
	for key, a := range batch.V1RouteActions {
		method, pattern, _ := strings.Cut(key, " ")
		add(method, pattern, a)
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i][1] != rows[j][1] {
			return rows[i][1] < rows[j][1]
		}
		return rows[i][0] < rows[j][0]
	})
	return rows
}

func routeActionTable(t *testing.T, page routeActionPage) string {
	t.Helper()
	var b strings.Builder
	b.WriteString(routeActionsBegin + "\n\n" + page.header + "\n|---|---|---|---|---|\n")
	for _, row := range routeActionRows(t) {
		a, _ := auth.ParseAction(row[2])
		b.WriteString("| " + row[0] + " | `" + row[1] + "` | `" + row[2] + "` | " + page.scope[a.Scope()] + " | " + page.level[a.Level()] + " |\n")
	}
	b.WriteString("\n" + routeActionsEnd)
	return b.String()
}

// The API reference lists every route's action, in both languages, as the
// route table names it. Regenerate with make api-docs, which runs
//
//	go test ./internal/server/api -run '^TestAPIReferenceListsEveryRouteAction$' -update
func TestAPIReferenceListsEveryRouteAction(t *testing.T) {
	for _, page := range routeActionPages {
		data, err := os.ReadFile(page.path)
		if err != nil {
			t.Fatal(err)
		}
		text := string(data)
		begin, end := strings.Index(text, routeActionsBegin), strings.Index(text, routeActionsEnd)
		if begin < 0 || end < begin {
			t.Fatalf("%s has no route action table between %q and %q", page.path, routeActionsBegin, routeActionsEnd)
		}
		got := text[begin : end+len(routeActionsEnd)]
		want := routeActionTable(t, page)
		if got == want {
			continue
		}
		if !*update {
			t.Errorf("the route action table of %s is out of date; regenerate it: make api-docs", page.path)
			continue
		}
		if err := os.WriteFile(page.path, []byte(text[:begin]+want+text[end+len(routeActionsEnd):]), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
