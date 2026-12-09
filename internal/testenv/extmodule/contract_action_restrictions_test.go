package extmodule

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/api"
	"gpuworks.ai/gpuworks/internal/server/app"
	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv"
	"gpuworks.ai/gpuworks/pkg/extapi"
)

// gateModule pushes action restrictions in process; with routes it also
// mounts /x/<name>/items, a read (<name>.read) and a write (<name>.write)
// any signed-in user may call.
type gateModule struct {
	name   string
	routes bool
	host   *app.Host
}

func (m *gateModule) Name() string { return m.name }

func (m *gateModule) Init(_ context.Context, h *app.Host) error {
	m.host = h
	if m.routes {
		h.MountAPI(gateRoutes{name: m.name})
	}
	return h.DeclarePushedState(app.PushedStateDecl{Tables: []string{extapi.KindActionRestrictions}})
}

type gateRoutes struct{ name string }

func (g gateRoutes) Name() string { return g.name }

func (g gateRoutes) Routes(m api.Mounter) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	m.Handle(api.RouteSpec{Method: http.MethodGet, Pattern: "/x/" + g.name + "/items", Action: g.name + ".read", Community: true}, ok)
	m.Handle(api.RouteSpec{Method: http.MethodPost, Pattern: "/x/" + g.name + "/items", Action: g.name + ".write", Community: true}, ok)
}

// gateSite is one installation booted again and again over the same data
// directory, with the modules mods.
type gateSite struct {
	t       *testing.T
	dir, db string
	mods    []app.Module
}

type gateServer struct {
	a    *app.App
	url  string
	stop func()
	// admin and member are login sessions; memberKey is the member's API
	// key; memberID its account.
	admin, member, memberKey string
	memberID                 uint
}

const memberPassword = "gpuworks-test-password-2026"

func (s *gateSite) boot() *gateServer {
	s.t.Helper()
	a, err := app.New(app.Config{Addr: "127.0.0.1:0", DataDir: s.dir, DBPath: s.db, AdminUser: "admin", AdminPassword: testenv.AdminPassword,
		Extensions:    app.Extensions{Modules: s.mods},
		PluginRuntime: app.PluginRuntime{TickInterval: 20 * time.Millisecond}}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		s.t.Fatalf("server: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	var once sync.Once
	sv := &gateServer{a: a, stop: func() {
		once.Do(func() {
			cancel()
			select {
			case err := <-done:
				if err != nil {
					s.t.Errorf("server stopped with %v", err)
				}
			case <-time.After(60 * time.Second):
				s.t.Error("the server did not stop")
			}
			if err := a.Close(); err != nil {
				s.t.Errorf("close: %v", err)
			}
		})
	}}
	s.t.Cleanup(sv.stop)
	deadline := time.Now().Add(10 * time.Second)
	for a.Addr() == "127.0.0.1:0" && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	sv.url = "http://" + a.Addr()
	sv.admin = sv.login(s.t, "admin", testenv.AdminPassword)
	st := a.Store()
	var member store.User
	if err := st.DB().Where("username = ?", "mona").Limit(1).Find(&member).Error; err != nil {
		s.t.Fatal(err)
	}
	if member.ID == 0 {
		hash, err := auth.HashPassword(memberPassword)
		if err != nil {
			s.t.Fatal(err)
		}
		member = store.User{TenantID: store.DefaultTenantID, Username: "mona", PasswordHash: hash, Role: "user"}
		if err := st.DB().Create(&member).Error; err != nil {
			s.t.Fatal(err)
		}
	}
	sv.memberID = member.ID
	sv.member = sv.login(s.t, "mona", memberPassword)
	if sv.memberKey, err = st.InTenant(store.DefaultTenantID).CreateAPIKey("mona-batches", member.ID); err != nil {
		s.t.Fatal(err)
	}
	return sv
}

func (sv *gateServer) login(t *testing.T, user, password string) string {
	t.Helper()
	resp, err := http.Post(sv.url+"/api/v1/auth/login", "application/json", strings.NewReader(`{"username":"`+user+`","password":"`+password+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || out.Token == "" {
		t.Fatalf("login %s = %d, %v", user, resp.StatusCode, err)
	}
	return out.Token
}

// answer is a request's status and product code ("-" for none); a /v1
// error's code is under "error".
func (sv *gateServer) answer(t *testing.T, bearer, method, path string) string {
	t.Helper()
	var body io.Reader
	if method != http.MethodGet {
		body = strings.NewReader("{}")
	}
	req, _ := http.NewRequest(method, sv.url+path, body)
	req.Header.Set("Authorization", "Bearer "+bearer)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var product struct {
		Code   string         `json:"code"`
		Params map[string]any `json:"params"`
		Error  struct {
			Code   string         `json:"code"`
			Params map[string]any `json:"params"`
		} `json:"error"`
	}
	_ = json.Unmarshal(raw, &product)
	code, params := product.Code, product.Params
	if code == "" {
		code, params = product.Error.Code, product.Error.Params
	}
	if code == "" {
		code = "-"
	}
	if code == messages.ErrorActionNotAllowed {
		code += " " + params["action"].(string)
		if ext, ok := params["extension"].(string); ok {
			code += "@" + ext
		}
	}
	return resp.Status[:3] + " " + code
}

// actions is the console manifest's action set for bearer.
func (sv *gateServer) actions(t *testing.T, bearer string) []string {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, sv.url+"/api/v1/console/manifest", nil)
	req.Header.Set("Authorization", "Bearer "+bearer)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var m struct {
		Actions []string `json:"actions"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&m); err != nil {
		t.Fatal(err)
	}
	return m.Actions
}

func push(t *testing.T, m *gateModule, rows string) {
	t.Helper()
	tbl, err := extapi.DecodeTable(extapi.KindActionRestrictions, 1, []byte(rows))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.host.PushState(context.Background(), tbl); err != nil {
		t.Fatalf("push %s: %v", rows, err)
	}
}

// probes are requests whose answers the restrictions decide: core reads
// and writes, a compiled extension's routes, and the /v1 batch routes the
// member's API key reaches.
var probes = []struct{ method, path string }{
	{http.MethodGet, "/api/v1/deployments"},
	{http.MethodGet, "/api/v1/nodes"},
	{http.MethodGet, "/api/v1/models"},
	{http.MethodGet, "/api/v1/apikeys"},
	{http.MethodPost, "/api/v1/deployments"},
	{http.MethodGet, "/api/v1/users"},
	{http.MethodGet, "/api/v1/x/gatekeeper/items"},
	{http.MethodPost, "/api/v1/x/gatekeeper/items"},
}

func (sv *gateServer) answers(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, p := range probes {
		out["admin "+p.method+" "+p.path] = sv.answer(t, sv.admin, p.method, p.path)
		out["member "+p.method+" "+p.path] = sv.answer(t, sv.member, p.method, p.path)
	}
	out["member key GET /v1/batches"] = sv.answer(t, sv.memberKey, http.MethodGet, "/v1/batches")
	out["member key POST /v1/batches"] = sv.answer(t, sv.memberKey, http.MethodPost, "/v1/batches")
	return out
}

func newGateSite(t *testing.T, mods ...app.Module) *gateSite {
	dir := t.TempDir()
	return &gateSite{t: t, dir: dir, db: filepath.Join(dir, "gpuworks.db"), mods: mods}
}

// Without a row the restrictions change nothing: a server whose modules
// declare the kind serves the same routes as one whose modules do not, and
// every probe answers the same before any push, after an empty table and
// after a withdrawal; the snapshot stays nil, so no request reads a row.
// The full matrix of every core route's answers is
// internal/server/api/testdata/route_answers.golden, built with no
// restrictions and unchanged by them.
//
//	go test -tags tenantguard -run TestNoActionRestrictionRowChangesNoAnswer ./internal/testenv/extmodule/
func TestNoActionRestrictionRowChangesNoAnswer(t *testing.T) {
	plain := newGateSite(t, &gateModule{name: "gatekeeper", routes: true}).boot()
	plainRoutes, err := plain.a.RouteInventory()
	if err != nil {
		t.Fatal(err)
	}
	plain.stop()

	gk := &gateModule{name: "gatekeeper", routes: true}
	sv := newGateSite(t, gk, &gateModule{name: "warden"}).boot()
	routes, err := sv.a.RouteInventory()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(routes, "\n") != strings.Join(plainRoutes, "\n") {
		t.Fatal("declaring the kind changed the route inventory")
	}
	before := sv.answers(t)
	if sv.a.ActionRestrictions() != nil {
		t.Fatal("restrictions in force before any push")
	}
	for k, v := range before {
		if strings.Contains(v, messages.ErrorActionNotAllowed) {
			t.Fatalf("%s answered %s with no row", k, v)
		}
	}
	push(t, gk, `{}`)
	if sv.a.ActionRestrictions() != nil {
		t.Fatal("an empty table put restrictions in force")
	}
	after := sv.answers(t)
	for k, v := range before {
		if after[k] != v {
			t.Errorf("%s: %s with an empty table, %s before", k, after[k], v)
		}
	}
	push(t, gk, `{"rows":[{"tenant_id":1,"user_id":`+jsonUint(sv.memberID)+`}]}`)
	if err := gk.host.WithdrawState(context.Background(), extapi.KindActionRestrictions); err != nil {
		t.Fatal(err)
	}
	if sv.a.ActionRestrictions() != nil {
		t.Fatal("a withdrawn table left restrictions in force")
	}
	again := sv.answers(t)
	for k, v := range before {
		if again[k] != v {
			t.Errorf("%s: %s after the withdrawal, %s before", k, again[k], v)
		}
	}
}

func jsonUint(v uint) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// Two modules' rows of one account intersect; each binds its namespace,
// the core's and an extension's, on management routes, platform tokens and
// the /v1 batch routes alike, with ACTION_NOT_ALLOWED naming the action;
// the console's action set follows; platform administrators (the local
// administrator among them) are not bound by any row, their own included;
// a table naming an action its namespace lacks is refused whole.
//
//	go test -tags tenantguard -run TestActionRestrictionsOfTwoModulesIntersect ./internal/testenv/extmodule/
func TestActionRestrictionsOfTwoModulesIntersect(t *testing.T) {
	gk, wd := &gateModule{name: "gatekeeper", routes: true}, &gateModule{name: "warden"}
	sv := newGateSite(t, gk, wd).boot()
	before := sv.answers(t)
	member := jsonUint(sv.memberID)
	admin := "1"

	// A name outside the vocabulary, an action the extension does not
	// declare, and a platform action on another tenant's row: refused.
	for _, rows := range []string{
		`{"rows":[{"allow":["quotas.read"],"tenant_id":1}]}`,
		`{"rows":[{"allow":["gatekeeper.delete"],"extension":"gatekeeper","tenant_id":1}]}`,
		`{"rows":[{"allow":["nodes.read"],"tenant_id":2}]}`,
	} {
		tbl, err := extapi.DecodeTable(extapi.KindActionRestrictions, 1, []byte(rows))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := gk.host.PushState(context.Background(), tbl); err == nil || !strings.Contains(err.Error(), "not an action its namespace has") {
			t.Fatalf("push %s = %v, want it refused", rows, err)
		} else if code, _ := refusal(t, err); code != extapi.ErrorWireInvalid {
			t.Fatalf("push %s refused with %s", rows, code)
		}
	}
	if sv.a.ActionRestrictions() != nil {
		t.Fatal("a refused table took effect")
	}

	push(t, gk, `{"rows":[{"tenant_id":1,"user_id":`+admin+`},`+
		`{"allow":["apikeys.read","batches.read","batches.submit","deployments.read","models.read","nodes.read"],"tenant_id":1,"user_id":`+member+`},`+
		`{"allow":["gatekeeper.read"],"extension":"gatekeeper","tenant_id":1,"user_id":`+member+`}]}`)
	push(t, wd, `{"rows":[{"allow":["apikeys.read","batches.read","deployments.create","deployments.read","models.read"],"tenant_id":1}]}`)
	want := map[string]string{
		"member GET /api/v1/deployments":         before["member GET /api/v1/deployments"],
		"member GET /api/v1/models":              before["member GET /api/v1/models"],
		"member GET /api/v1/nodes":               "403 ACTION_NOT_ALLOWED nodes.read",         // warden's row lacks it
		"member POST /api/v1/deployments":        "403 ACTION_NOT_ALLOWED deployments.create", // gatekeeper's row lacks it
		"member GET /api/v1/users":               "403 ADMINISTRATOR_REQUIRED",
		"member GET /api/v1/x/gatekeeper/items":  before["member GET /api/v1/x/gatekeeper/items"],
		"member POST /api/v1/x/gatekeeper/items": "403 ACTION_NOT_ALLOWED gatekeeper.write@gatekeeper",
		"member key GET /v1/batches":             before["member key GET /v1/batches"],
		"member key POST /v1/batches":            "403 ACTION_NOT_ALLOWED batches.submit", // warden's row lacks it
		"admin GET /api/v1/nodes":                before["admin GET /api/v1/nodes"],
		"admin POST /api/v1/deployments":         before["admin POST /api/v1/deployments"],
		"admin GET /api/v1/users":                before["admin GET /api/v1/users"],
		"admin POST /api/v1/x/gatekeeper/items":  before["admin POST /api/v1/x/gatekeeper/items"],
	}
	got := sv.answers(t)
	for k, w := range want {
		if got[k] != w {
			t.Errorf("%s = %s, want %s", k, got[k], w)
		}
	}
	if acts := sv.actions(t, sv.member); strings.Join(acts, ",") != "deployments.read,batches.read,apikeys.read,models.read" {
		t.Errorf("the member's console actions = %v", acts)
	}
	if acts := sv.actions(t, sv.admin); len(acts) != len(auth.AllActions()) {
		t.Errorf("the administrator's console actions = %d of %d", len(acts), len(auth.AllActions()))
	}
	// The bootstrap administrator is the local administrator; a second
	// administrator without the floor is a platform administrator all the
	// same, and rows naming either bind neither.
	var bootstrap store.User
	if err := sv.a.Store().DB().Where("username = ?", "admin").First(&bootstrap).Error; err != nil || !bootstrap.IsLocalAdmin() {
		t.Fatalf("the bootstrap administrator is not the local administrator: %+v %v", bootstrap, err)
	}
	hash, _ := auth.HashPassword(memberPassword)
	other := store.User{TenantID: store.DefaultTenantID, Username: "olga", PasswordHash: hash, Role: auth.RoleAdmin}
	if err := sv.a.Store().DB().Create(&other).Error; err != nil {
		t.Fatal(err)
	}
	push(t, wd, `{"rows":[{"allow":["apikeys.read","batches.read","deployments.create","deployments.read","models.read"],"tenant_id":1},{"tenant_id":1,"user_id":`+jsonUint(other.ID)+`}]}`)
	olga := sv.login(t, "olga", memberPassword)
	if got := sv.answer(t, olga, http.MethodGet, "/api/v1/nodes"); got != before["admin GET /api/v1/nodes"] {
		t.Errorf("a second administrator's nodes = %s", got)
	}
}

// A restriction outlives its module's process: the server restarted, the
// rows are enforced from the first request before the module pushes
// anything, and only the module's own new table loosens them. A module is
// never marked down; a plugin package that pushes this kind waits for a
// frozen wire schema.
//
//	go test -tags tenantguard -run TestActionRestrictionsOutliveARestart ./internal/testenv/extmodule/
func TestActionRestrictionsOutliveARestart(t *testing.T) {
	gk := &gateModule{name: "gatekeeper", routes: true}
	site := newGateSite(t, gk)
	sv := site.boot()
	push(t, gk, `{"rows":[{"allow":["deployments.read"],"tenant_id":1,"user_id":`+jsonUint(sv.memberID)+`}]}`)
	if got := sv.answer(t, sv.member, http.MethodGet, "/api/v1/nodes"); got != "403 ACTION_NOT_ALLOWED nodes.read" {
		t.Fatalf("before the restart = %s", got)
	}
	sv.stop()

	sv = site.boot()
	if got := sv.answer(t, sv.member, http.MethodGet, "/api/v1/nodes"); got != "403 ACTION_NOT_ALLOWED nodes.read" {
		t.Fatalf("after the restart, before any push = %s", got)
	}
	if got := sv.answer(t, sv.memberKey, http.MethodGet, "/v1/batches"); got != "403 ACTION_NOT_ALLOWED batches.read" {
		t.Fatalf("the member's key after the restart = %s", got)
	}
	push(t, gk, `{}`)
	if got := sv.answer(t, sv.member, http.MethodGet, "/api/v1/nodes"); strings.Contains(got, "ACTION_NOT_ALLOWED") {
		t.Fatalf("after the module's empty table = %s", got)
	}
}

// The check on every request is one atomic load of the published snapshot
// and map lookups: with rows in force for the caller, allowing allocates
// nothing (ADR 0101 decision 6).
//
//	go test -tags tenantguard -run TestTheRestrictionCheckAllocatesNothing ./internal/testenv/extmodule/
func TestTheRestrictionCheckAllocatesNothing(t *testing.T) {
	gk := &gateModule{name: "gatekeeper", routes: true}
	sv := newGateSite(t, gk).boot()
	push(t, gk, `{"rows":[{"allow":["deployments.read","nodes.read"],"tenant_id":1},`+
		`{"allow":["deployments.read"],"tenant_id":1,"user_id":`+jsonUint(sv.memberID)+`},`+
		`{"allow":["gatekeeper.read"],"extension":"gatekeeper","tenant_id":1,"user_id":`+jsonUint(sv.memberID)+`}]}`)
	member := auth.Claims{UserID: sv.memberID, Role: "user", TenantID: auth.DefaultTenantID}
	admin := auth.Claims{UserID: 1, Role: auth.RoleAdmin, LocalAdmin: true}
	if n := testing.AllocsPerRun(1000, func() {
		r := sv.a.ActionRestrictions()
		member.Restrictions, admin.Restrictions = r, r
		if member.Decide(auth.ActionDeploymentsRead) != auth.CeilingAllows || !member.MayExtension("gatekeeper", "gatekeeper.read") ||
			admin.Decide(auth.ActionNodesDelete) != auth.CeilingAllows {
			panic("refused")
		}
	}); n != 0 {
		t.Fatalf("the allow path allocates %v times", n)
	}
	member.Restrictions = sv.a.ActionRestrictions()
	if member.Decide(auth.ActionNodesRead) != auth.CeilingActionNotAllowed {
		t.Fatal("the measured snapshot does not restrict the member")
	}
}
