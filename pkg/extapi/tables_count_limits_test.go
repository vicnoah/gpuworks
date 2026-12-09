package extapi

import (
	"slices"
	"strconv"
	"strings"
	"testing"
)

// A well-formed table decodes at its kind and schema into the rows as
// pushed, and marshals back byte for byte: a tenant's cards of every model,
// of one model with a notice, and a limit of 0.
//
//	go test -tags tenantguard -run 'TestCountLimits' ./pkg/extapi/
func TestCountLimitsDecode(t *testing.T) {
	body := `{"rows":[{"dimension":"cards","max":8,"tenant_id":1},` +
		`{"dimension":"cards","gpu_model":"A100-SXM4-80GB","max":4,"notice":{"code":"ACME_BRANCH_SHARE","params":{"branch":"east"}},"tenant_id":1},` +
		`{"dimension":"deployments","max":0,"tenant_id":2}]}`
	tbl, err := DecodeTable(KindCountLimits, 1, []byte(body))
	if err != nil {
		t.Fatal(err)
	}
	got := tbl.(*CountLimitsV1)
	if len(got.Rows) != 3 || got.Rows[0].Key() != "1/cards/" || got.Rows[1].Key() != "1/cards/A100-SXM4-80GB" || got.Rows[2].Key() != "2/deployments/" {
		t.Fatalf("decoded %+v", got.Rows)
	}
	if *got.Rows[2].Max != 0 || got.Rows[1].Notice == nil || got.Rows[1].Notice.Code != "ACME_BRANCH_SHARE" {
		t.Fatalf("decoded %+v", got.Rows)
	}
	raw, err := Marshal(got)
	if err != nil || string(raw) != body {
		t.Fatalf("round trip = %s, %v", raw, err)
	}
}

// Every rule of the body is checked where it breaks, with the row's key.
func TestCountLimitsRefuseMalformedRows(t *testing.T) {
	for _, c := range []struct {
		body, field, rule, row string
	}{
		{`{"rows":[{"dimension":"cards","max":1,"tenant_id":0}]}`, "rows.0.tenant_id", RuleRange, "0/cards/"},
		{`{"rows":[{"dimension":"Cards","max":1,"tenant_id":1}]}`, "rows.0.dimension", RuleGrammar, "1/Cards/"},
		{`{"rows":[{"dimension":"","max":1,"tenant_id":1}]}`, "rows.0.dimension", RuleRequired, "1//"},
		{`{"rows":[{"dimension":"cards","gpu_model":" A100","max":1,"tenant_id":1}]}`, "rows.0.gpu_model", RuleGrammar, "1/cards/ A100"},
		{`{"rows":[{"dimension":"cards","tenant_id":1}]}`, "rows.0.max", RuleRequired, "1/cards/"},
		{`{"rows":[{"dimension":"cards","max":-1,"tenant_id":1}]}`, "rows.0.max", RuleRange, "1/cards/"},
		{`{"rows":[{"dimension":"cards","max":1,"notice":{"code":"lower"},"tenant_id":1}]}`, "rows.0.notice.code", RuleGrammar, "1/cards/"},
		{`{"rows":[{"dimension":"cards","max":1,"tenant_id":1},{"dimension":"cards","max":2,"tenant_id":1}]}`, "rows.1", RuleDuplicate, "1/cards/"},
		{`{"rows":[{"dimension":"cards","max":1,"tenant_id":2},{"dimension":"cards","max":2,"tenant_id":1}]}`, "rows.1", RuleOrder, "1/cards/"},
		{`{"rows":[{"dimension":"deployments","max":1,"tenant_id":1},{"dimension":"cards","max":2,"tenant_id":1}]}`, "rows.1", RuleOrder, "1/cards/"},
		{`{"rows":[{"dimension":"cards","gpu_model":"B","max":1,"tenant_id":1},{"dimension":"cards","gpu_model":"A","max":2,"tenant_id":1}]}`, "rows.1", RuleOrder, "1/cards/A"},
	} {
		_, err := DecodeTable(KindCountLimits, 1, []byte(c.body))
		e, ok := err.(*Error)
		if !ok || e.Code != ErrorStateRejected || e.Params["field"] != c.field || e.Params["rule"] != c.rule || e.Params["row"] != c.row || e.Params["kind"] != KindCountLimits {
			t.Errorf("%s: %v %v, want %s %s at %s of %s", c.body, err, errParams(err), ErrorStateRejected, c.rule, c.field, c.row)
		}
	}
	// A field the schema does not have (an account's row is not part of
	// schema 1) is refused by the strict decoder, not ignored.
	if _, err := DecodeTable(KindCountLimits, 1, []byte(`{"rows":[{"dimension":"cards","max":1,"tenant_id":1,"user_id":4}]}`)); CodeOf(err) == "" {
		t.Fatal("a row naming an account decoded")
	}
	// A max past the safe integers is not a number the field holds.
	if _, err := DecodeTable(KindCountLimits, 1, []byte(`{"rows":[{"dimension":"cards","max":9007199254740992,"tenant_id":1}]}`)); CodeOf(err) != ErrorWireMalformed {
		t.Fatalf("max past the safe integers: %v", err)
	}
}

// The table holds at most MaxCountLimits rows.
func TestCountLimitsAreBounded(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"rows":[`)
	for i := range MaxCountLimits + 1 {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`{"dimension":"cards","max":1,"tenant_id":` + strconv.Itoa(i+1) + `}`)
	}
	b.WriteString(`]}`)
	_, err := DecodeTable(KindCountLimits, 1, []byte(b.String()))
	if e, ok := err.(*Error); !ok || e.Code != ErrorStateTooLarge || e.Params["max"] != MaxCountLimits {
		t.Fatalf("over the bound: %v %v", err, errParams(err))
	}
}

// Only compiled modules push count limits: the kind decodes and restricts,
// but a plugin is neither offered it nor allowed to ask for it.
func TestCountLimitsAreModuleOnly(t *testing.T) {
	if ClassOf(KindCountLimits) != Restrict {
		t.Fatalf("class = %d", ClassOf(KindCountLimits))
	}
	if !slices.Contains(ModuleTableKinds(), KindCountLimits) || slices.Contains(TableKinds(), KindCountLimits) || TableSchemas(KindCountLimits) != nil {
		t.Fatal("a plugin is offered the module-only kind")
	}
	if slices.Contains(Permissions(), "push:"+KindCountLimits) {
		t.Fatal("the permission vocabulary lists the module-only kind")
	}
}
