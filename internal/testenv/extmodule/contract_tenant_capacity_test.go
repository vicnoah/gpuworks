package extmodule

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/app"
	"gpuworks.ai/gpuworks/internal/sqliteutil"
	"gpuworks.ai/gpuworks/internal/testenv"
	"gpuworks.ai/gpuworks/pkg/extapi"
)

// capacityModule pushes the tenant capacity in process.
type capacityModule struct{ host *app.Host }

func (m *capacityModule) Name() string { return "capmod" }

func (m *capacityModule) Init(_ context.Context, h *app.Host) error {
	m.host = h
	return h.DeclarePushedState(app.PushedStateDecl{Tables: []string{extapi.KindTenantCapacity}, Codes: []string{"CAPMOD_TENANTS_FULL"}})
}

func (m *capacityModule) push(t *testing.T, row string) {
	t.Helper()
	tbl, err := extapi.DecodeTable(extapi.KindTenantCapacity, 1, []byte(row))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.host.PushState(context.Background(), tbl); err != nil {
		t.Fatalf("push %s: %v", row, err)
	}
}

// tenantListState is the tenant list's create answer.
func tenantListState(t *testing.T, e *testenv.Env) (canCreate bool, refusal map[string]any, total int) {
	t.Helper()
	status, body := send(t, e.API(t), http.MethodGet, "/api/v1/tenants?page=1&page_size=50", "")
	if status != http.StatusOK {
		t.Fatalf("list tenants = %d %s", status, body)
	}
	var out struct {
		Total   int `json:"total"`
		Actions struct {
			CanCreate bool `json:"can_create"`
		} `json:"actions"`
		CreateRefusal map[string]any `json:"create_refusal"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("%s: %v", body, err)
	}
	return out.Actions.CanCreate, out.CreateRefusal, out.Total
}

// dataFileTenancy is the tenancy record of one of the server's standalone
// data files, read beside the running server.
func dataFileTenancy(t *testing.T, e *testenv.Env, file string) int {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(e.DataDir(), file)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	v, err := sqliteutil.ReadTenancy(db)
	if err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	return v
}

// A compiled module pushes the tenant capacity (tenant_capacity@1, ADR 0136
// decision 11.4). Creating a tenant past it is refused 409 with the
// module's notice, which the tenant list shows before anything is
// submitted; the default tenant counts. The first creation raises the
// server's data files' tenancy records before it answers. Lowering it below the tenants there
// are touches none of them, and a capacity of null lifts the limit. On a
// real server.
//
//	go test -tags tenantguard ./internal/testenv/extmodule -run TestATenantCapacityRefusesNewTenantsAndKeepsTheRest -v
func TestATenantCapacityRefusesNewTenantsAndKeepsTheRest(t *testing.T) {
	mod := &capacityModule{}
	e := testenv.NewWithExtensions(t, app.Extensions{Modules: []app.Module{mod}}, nil)
	mod.push(t, `{"max_tenants":2,"refuse":{"code":"CAPMOD_TENANTS_FULL","params":{"plan":"basic"}}}`)
	if can, refusal, total := tenantListState(t, e); !can || refusal != nil || total != 1 {
		t.Fatalf("one tenant under a capacity of 2: can_create %v, refusal %v, total %d", can, refusal, total)
	}
	for _, file := range []string{"ux.db", "stats.db"} {
		if v := dataFileTenancy(t, e, file); v != 1 {
			t.Fatalf("%s's tenancy record before a second tenant = %d, want 1", file, v)
		}
	}
	if status, body := send(t, e.API(t), http.MethodPost, "/api/v1/tenants", `{"slug":"acme","name":"Acme"}`); status != http.StatusCreated {
		t.Fatalf("the second tenant = %d %s", status, body)
	}
	for _, file := range []string{"ux.db", "stats.db"} {
		if v := dataFileTenancy(t, e, file); v != sqliteutil.SecondTenantTenancy {
			t.Fatalf("%s's tenancy record after the second tenant = %d, want %d", file, v, sqliteutil.SecondTenantTenancy)
		}
	}
	can, refusal, total := tenantListState(t, e)
	if can || total != 2 || refusal["code"] != "CAPMOD_TENANTS_FULL" || refusal["params"].(map[string]any)["plan"] != "basic" {
		t.Fatalf("at the capacity: can_create %v, refusal %v, total %d", can, refusal, total)
	}
	status, body := send(t, e.API(t), http.MethodPost, "/api/v1/tenants", `{"slug":"beta","name":"Beta","admin":{"username":"chief"}}`)
	if code, params := productError(body); status != http.StatusConflict || code != "CAPMOD_TENANTS_FULL" || params["plan"] != "basic" {
		t.Fatalf("past the capacity = %d %s", status, body)
	}

	mod.push(t, `{"max_tenants":1,"refuse":{"code":"CAPMOD_TENANTS_FULL","params":{"plan":"basic"}}}`)
	if status, body := send(t, e.API(t), http.MethodGet, "/api/v1/tenants/2", ""); status != http.StatusOK {
		t.Fatalf("a tenant above a lowered capacity = %d %s", status, body)
	}
	if status, body := send(t, e.API(t), http.MethodPatch, "/api/v1/tenants/2", `{"name":"Acme Labs"}`); status != http.StatusOK {
		t.Fatalf("renaming a tenant above a lowered capacity = %d %s", status, body)
	}
	if _, _, total := tenantListState(t, e); total != 2 {
		t.Fatalf("a lowered capacity left %d tenants, want 2", total)
	}

	mod.push(t, `{"max_tenants":null,"refuse":{"code":"CAPMOD_TENANTS_FULL"}}`)
	if can, refusal, _ := tenantListState(t, e); !can || refusal != nil {
		t.Fatalf("without a maximum: can_create %v, refusal %v", can, refusal)
	}
	if status, body := send(t, e.API(t), http.MethodPost, "/api/v1/tenants", `{"slug":"beta","name":"Beta"}`); status != http.StatusCreated {
		t.Fatalf("without a maximum = %d %s", status, body)
	}
}
