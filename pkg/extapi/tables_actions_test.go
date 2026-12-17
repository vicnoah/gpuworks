package extapi

import (
	"slices"
	"strconv"
	"strings"
	"testing"
)

// A well-formed table decodes at its kind and schema into the rows as
// pushed: a tenant-wide row of the core's namespace and an account's row
// of an extension's.
func TestActionRestrictionsDecode(t *testing.T) {
	body := `{"rows":[{"allow":["deployments.read","nodes.read"],"tenant_id":1},` +
		`{"allow":["acme_reports.read"],"extension":"acme_reports","tenant_id":1,"user_id":7},` +
		`{"tenant_id":2,"user_id":3}]}`
	tbl, err := DecodeTable(KindActionRestrictions, 1, []byte(body))
	if err != nil {
		t.Fatal(err)
	}
	got := tbl.(*ActionRestrictionsV1)
	if len(got.Rows) != 3 || got.Rows[0].Key() != "1/0/" || got.Rows[1].Key() != "1/7/acme_reports" || got.Rows[2].Allow != nil {
		t.Fatalf("decoded %+v", got.Rows)
	}
	if !slices.Equal(got.Rows[0].Allow, []string{"deployments.read", "nodes.read"}) {
		t.Fatalf("allow = %v", got.Rows[0].Allow)
	}
	raw, err := Marshal(got)
	if err != nil || string(raw) != body {
		t.Fatalf("round trip = %s, %v", raw, err)
	}
}

// Every rule of the body is checked where it breaks, with the row's key.
func TestActionRestrictionsRefuseMalformedRows(t *testing.T) {
	for _, c := range []struct {
		body, field, rule, row string
	}{
		{`{"rows":[{"tenant_id":0}]}`, "rows.0.tenant_id", RuleRange, "0/0/"},
		{`{"rows":[{"extension":"Acme","tenant_id":1}]}`, "rows.0.extension", RuleGrammar, "1/0/Acme"},
		{`{"rows":[{"allow":["nodes"],"tenant_id":1}]}`, "rows.0.allow.0", RuleGrammar, "1/0/"},
		{`{"rows":[{"allow":["nodes.read.all"],"tenant_id":1}]}`, "rows.0.allow.0", RuleGrammar, "1/0/"},
		{`{"rows":[{"allow":["nodes.read","deployments.read"],"tenant_id":1}]}`, "rows.0.allow.1", RuleOrder, "1/0/"},
		{`{"rows":[{"allow":["nodes.read","nodes.read"],"tenant_id":1}]}`, "rows.0.allow.1", RuleDuplicate, "1/0/"},
		{`{"rows":[{"allow":["acme_reports.read","nodes.read"],"extension":"acme_reports","tenant_id":1}]}`, "rows.0.allow.1", RuleRelation, "1/0/acme_reports"},
		{`{"rows":[{"tenant_id":1,"user_id":4},{"allow":[],"tenant_id":1,"user_id":4}]}`, "rows.1", RuleDuplicate, "1/4/"},
		{`{"rows":[{"tenant_id":2},{"tenant_id":1,"user_id":4}]}`, "rows.1", RuleOrder, "1/4/"},
		{`{"rows":[{"tenant_id":1,"user_id":4},{"tenant_id":1,"user_id":3}]}`, "rows.1", RuleOrder, "1/3/"},
		{`{"rows":[{"extension":"acme_z","tenant_id":1},{"extension":"acme_a","tenant_id":1}]}`, "rows.1", RuleOrder, "1/0/acme_a"},
	} {
		_, err := DecodeTable(KindActionRestrictions, 1, []byte(c.body))
		e, ok := err.(*Error)
		if !ok || e.Code != ErrorStateRejected || e.Params["field"] != c.field || e.Params["rule"] != c.rule || e.Params["row"] != c.row || e.Params["kind"] != KindActionRestrictions {
			t.Errorf("%s: %v %v, want %s %s at %s of %s", c.body, err, errParams(err), ErrorStateRejected, c.rule, c.field, c.row)
		}
	}
	// A negative id, or one past the safe integers, is not a number these
	// fields hold.
	for _, body := range []string{`{"rows":[{"tenant_id":-1}]}`, `{"rows":[{"tenant_id":9007199254740992}]}`, `{"rows":[{"tenant_id":1,"user_id":9007199254740992}]}`} {
		if _, err := DecodeTable(KindActionRestrictions, 1, []byte(body)); CodeOf(err) != ErrorWireMalformed {
			t.Errorf("%s: %v", body, err)
		}
	}
	if _, err := DecodeTable(KindActionRestrictions, 1, []byte(`{"rows":[{"tenant":1}]}`)); CodeOf(err) != ErrorWireUnknownField {
		t.Errorf("unknown field: %v", err)
	}
}

func errParams(err error) map[string]any {
	if e, ok := err.(*Error); ok {
		return e.Params
	}
	return nil
}

// The table and each row's set are bounded: the bound decodes, one more is
// too large and names the field.
func TestActionRestrictionsAreBounded(t *testing.T) {
	rows := func(n int) string {
		parts := make([]string, n)
		for i := range parts {
			parts[i] = `{"tenant_id":1,"user_id":` + strconv.Itoa(i+1) + `}`
		}
		return `{"rows":[` + strings.Join(parts, ",") + `]}`
	}
	if _, err := DecodeTable(KindActionRestrictions, 1, []byte(rows(MaxActionRestrictionRows))); err != nil {
		t.Fatalf("rows at the bound: %v", err)
	}
	_, err := DecodeTable(KindActionRestrictions, 1, []byte(rows(MaxActionRestrictionRows+1)))
	if e, ok := err.(*Error); !ok || e.Code != ErrorStateTooLarge || e.Params["field"] != "rows" || e.Params["max"] != MaxActionRestrictionRows {
		t.Fatalf("rows over the bound: %v", err)
	}
	allow := func(n int) string {
		parts := make([]string, n)
		for i := range parts {
			parts[i] = `"r.v` + strconv.Itoa(1000+i) + `"`
		}
		return `{"rows":[{"allow":[` + strings.Join(parts, ",") + `],"tenant_id":1}]}`
	}
	if _, err := DecodeTable(KindActionRestrictions, 1, []byte(allow(MaxActionsPerRestriction))); err != nil {
		t.Fatalf("allow at the bound: %v", err)
	}
	_, err = DecodeTable(KindActionRestrictions, 1, []byte(allow(MaxActionsPerRestriction+1)))
	if e, ok := err.(*Error); !ok || e.Code != ErrorStateTooLarge || e.Params["field"] != "rows.0.allow" {
		t.Fatalf("allow over the bound: %v", err)
	}
}

// Only compiled modules push action restrictions: the kind decodes and has
// its class, but it is outside the plugin vocabulary, so a manifest asking
// to push it is refused, no handshake offers it, and it is not among the
// kinds a plugin negotiates.
func TestActionRestrictionsAreModuleOnly(t *testing.T) {
	if ClassOf(KindActionRestrictions) != Restrict {
		t.Fatalf("class = %d", ClassOf(KindActionRestrictions))
	}
	if got := ModuleTableKinds(); !slices.Equal(got, []string{KindActionRestrictions, KindCountLimits, KindTenantCapacity}) {
		t.Fatalf("module kinds = %v", got)
	}
	if slices.Contains(TableKinds(), KindActionRestrictions) || TableSchemas(KindActionRestrictions) != nil {
		t.Fatal("a plugin is offered the module-only kind")
	}
	if c, ok := PermissionCapability("push:" + KindActionRestrictions); ok {
		t.Fatalf("push:%s names %q for a manifest", KindActionRestrictions, c)
	}
	if slices.Contains(Permissions(), "push:"+KindActionRestrictions) {
		t.Fatal("the permission vocabulary lists the module-only kind")
	}
	manifest := `{"created":"2026-11-17T00:00:00Z","files":[{"exec":true,"path":"bin/linux_amd64/acme-backup","sha256":"51a1f05af85e342e3c849b47d387086476282d5f50dc240c19216d6edfb1eb5a","size":4096}],` +
		`"id":"acme_backup","permissions":["push:actions.restrictions"],"protocol":{"max":1,"min":1},"publisher":"acme","requires":{"table.actions.restrictions":1},"schema":1,"version":"1.0.0"}`
	_, err := DecodeManifest([]byte(manifest))
	if e, ok := err.(*Error); !ok || e.Code != ErrorWireInvalid || e.Params["field"] != "permissions.0" || e.Params["rule"] != RuleEnum {
		t.Fatalf("a manifest asking to push the module-only kind = %v %v", err, errParams(err))
	}
	// A newer schema of it is too new, as any kind's.
	if _, err := DecodeTable(KindActionRestrictions, 2, []byte(`{}`)); CodeOf(err) != ErrorSchemaTooNew || errParams(err)["known"] != 1 {
		t.Fatalf("schema 2: %v %v", err, errParams(err))
	}
}

// A kind is a word or up to three joined by dots, so a push, its
// acknowledgement and the held state can name the module-only kind; any
// other shape is refused at the kind.
func TestKindGrammarAdmitsDottedKinds(t *testing.T) {
	ok := `{"body":{},"generation":1,"kind":"actions.restrictions","schema":1}`
	p, err := DecodeStatePush([]byte(ok))
	if err != nil {
		t.Fatal(err)
	}
	if tbl, err := p.DecodeBody(); err != nil || tbl.TableKind() != KindActionRestrictions {
		t.Fatalf("decode = %v, %v", tbl, err)
	}
	if _, err := DecodeStateAck([]byte(`{"applied_at":"2026-12-01T00:00:00Z","digest":"sha256:b4267ce93cbba4e415504feb895f662dcced5d7aa406f27e8447c8fd5f0d48c8","generation":1,"kind":"actions.restrictions"}`)); err != nil {
		t.Fatalf("ack: %v", err)
	}
	for _, kind := range []string{"actions.", ".actions", "actions..restrictions", "Actions.restrictions", "a.b.c.d", "actions-restrictions"} {
		_, err := DecodeStatePush([]byte(`{"body":{},"generation":1,"kind":"` + kind + `","schema":1}`))
		if e, ok := err.(*Error); !ok || e.Code != ErrorWireInvalid || e.Params["field"] != "kind" {
			t.Errorf("kind %q: %v", kind, err)
		}
	}
	// A dotted kind no build defines is too new, not invalid.
	p, err = DecodeStatePush([]byte(`{"body":{},"generation":1,"kind":"roles.core_actions","schema":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.DecodeBody(); CodeOf(err) != ErrorSchemaTooNew {
		t.Fatalf("reserved kind: %v", err)
	}
}
