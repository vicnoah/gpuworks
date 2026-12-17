package extapi

import (
	"slices"
	"testing"
)

// A well-formed table decodes at its kind and schema as pushed and marshals
// back byte for byte: a capacity with its refusal, and no capacity (null
// or absent) with one.
//
//	go test -tags tenantguard -run 'TestTenantCapacity' ./pkg/extapi/
func TestTenantCapacityDecode(t *testing.T) {
	for _, c := range []struct {
		body, back string
		max        int64
	}{
		{`{"max_tenants":5,"refuse":{"code":"ACME_TENANTS_FULL","params":{"plan":"basic"}}}`, "", 5},
		{`{"max_tenants":1,"refuse":{"code":"ACME_TENANTS_FULL"}}`, "", 1},
		{`{"max_tenants":null,"refuse":{"code":"ACME_TENANTS_FULL"}}`, "", -1},
		{`{"refuse":{"code":"ACME_TENANTS_FULL"}}`, `{"max_tenants":null,"refuse":{"code":"ACME_TENANTS_FULL"}}`, -1},
	} {
		tbl, err := DecodeTable(KindTenantCapacity, 1, []byte(c.body))
		if err != nil {
			t.Fatalf("%s: %v", c.body, err)
		}
		got := tbl.(*TenantCapacityV1)
		if c.max < 0 && got.MaxTenants != nil || c.max >= 0 && (got.MaxTenants == nil || *got.MaxTenants != c.max) || got.Refuse.Code != "ACME_TENANTS_FULL" {
			t.Fatalf("%s decoded %+v", c.body, got)
		}
		want := c.back
		if want == "" {
			want = c.body
		}
		if raw, err := Marshal(got); err != nil || string(raw) != want {
			t.Fatalf("%s round trip = %s, %v", c.body, raw, err)
		}
	}
}

// Every rule of the body is checked where it breaks: a capacity that does
// not hold the default tenant, and a missing or malformed refusal.
func TestTenantCapacityRefusesAMalformedTable(t *testing.T) {
	for _, c := range []struct {
		body, field, rule string
	}{
		{`{"max_tenants":0,"refuse":{"code":"ACME_TENANTS_FULL"}}`, "max_tenants", RuleRange},
		{`{"max_tenants":-3,"refuse":{"code":"ACME_TENANTS_FULL"}}`, "max_tenants", RuleRange},
		{`{"max_tenants":2}`, "refuse.code", RuleRequired},
		{`{"max_tenants":2,"refuse":{"code":"lower"}}`, "refuse.code", RuleGrammar},
	} {
		_, err := DecodeTable(KindTenantCapacity, 1, []byte(c.body))
		e, ok := err.(*Error)
		if !ok || e.Code != ErrorStateRejected || e.Params["field"] != c.field || e.Params["rule"] != c.rule || e.Params["kind"] != KindTenantCapacity {
			t.Errorf("%s: %v %v, want %s %s at %s", c.body, err, errParams(err), ErrorStateRejected, c.rule, c.field)
		}
	}
	// A field schema 1 does not have is refused by the strict decoder, not
	// ignored: an older core never drops a rule it does not understand.
	if _, err := DecodeTable(KindTenantCapacity, 1, []byte(`{"max_orgs":3,"max_tenants":2,"refuse":{"code":"ACME_TENANTS_FULL"}}`)); CodeOf(err) == "" {
		t.Fatal("an unknown field decoded")
	}
	if _, err := DecodeTable(KindTenantCapacity, 1, []byte(`{"max_tenants":9007199254740992,"refuse":{"code":"ACME_TENANTS_FULL"}}`)); CodeOf(err) != ErrorWireMalformed {
		t.Fatalf("max_tenants past the safe integers: %v", err)
	}
	if _, err := DecodeTable(KindTenantCapacity, 2, []byte(`{"max_tenants":2,"refuse":{"code":"ACME_TENANTS_FULL"}}`)); CodeOf(err) == "" {
		t.Fatal("a schema this build does not define decoded")
	}
}

// Only compiled modules push the tenant capacity: the kind decodes and
// restricts, but a plugin is neither offered it nor allowed to ask for it.
func TestTenantCapacityIsModuleOnly(t *testing.T) {
	if ClassOf(KindTenantCapacity) != Restrict {
		t.Fatalf("class = %d", ClassOf(KindTenantCapacity))
	}
	if !slices.Contains(ModuleTableKinds(), KindTenantCapacity) || slices.Contains(TableKinds(), KindTenantCapacity) || TableSchemas(KindTenantCapacity) != nil {
		t.Fatal("a plugin is offered the module-only kind")
	}
	if slices.Contains(Permissions(), "push:"+KindTenantCapacity) {
		t.Fatal("the permission vocabulary lists the module-only kind")
	}
}
