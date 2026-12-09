package extapi

import (
	"cmp"
	"regexp"
	"strconv"
	"strings"
)

// KindCountLimits is the count limits table (ADR 0102 decision 1): how much
// of a counted dimension one tenant may hold at most. Only a compiled module
// pushes it, in process: no manifest may ask for push:count_limits and no
// plugin is offered table.count_limits, so its rows are not part of the
// frozen gwx/1 corpus yet (ModuleTableKinds).
const KindCountLimits = "count_limits"

// MaxCountLimits bounds the rows of a count limits table
// (ErrorStateTooLarge).
const MaxCountLimits = 20000

// A GPU model as the system label gpuworks.ai/gpu-model carries it: printable
// ASCII without leading or trailing spaces, at most 64 characters.
var gpuModelPattern = regexp.MustCompile(`^[\x21-\x7e]([\x20-\x7e]{0,62}[\x21-\x7e])?$`)

// CountLimitsV1 is table.count_limits@1: the limits one owner sets. A row
// names its tenant by the core's id (ADR 0071 decision 8); a row of a tenant
// that does not exist matches nothing. Rows are sorted by tenant_id, then
// dimension, then gpu_model, one per key; the server keeps, per key, the
// lowest max any owner pushes, so one owner never loosens another's limit.
type CountLimitsV1 struct {
	Rows []CountLimit `json:"rows,omitempty"`
}

// CountLimit is one row: the most of Dimension that TenantID may hold.
// Which dimensions there are, and whether one takes a GPU model, is the
// server's to check: the names are defined once in the core.
type CountLimit struct {
	// TenantID is the tenant's id, at least 1 (the default tenant).
	TenantID uint64 `json:"tenant_id"`
	// Dimension is what the row counts, a lower_snake word.
	Dimension string `json:"dimension"`
	// GPUModel narrows a cards row to the cards of one model, the value of
	// the system label gpuworks.ai/gpu-model; empty counts every card.
	GPUModel string `json:"gpu_model,omitempty"`
	// Max is the most the tenant may hold, 0 to 2^53-1; 0 allows no new
	// use at all.
	Max *int64 `json:"max"`
	// Notice is a code the pushing owner lists, carried with a refusal
	// under the row.
	Notice *Notice `json:"notice,omitempty"`
}

func (*CountLimitsV1) TableKind() string { return KindCountLimits }
func (*CountLimitsV1) TableSchema() int  { return 1 }

// CountLimitKey is the entry a row is kept, merged and overridden under:
// "<tenant_id>/<dimension>/<gpu_model>", for example "2/cards/" for every
// card of tenant 2.
func CountLimitKey(tenantID uint64, dimension, gpuModel string) string {
	return strconv.FormatUint(tenantID, 10) + "/" + dimension + "/" + gpuModel
}

// Key is the row's CountLimitKey.
func (r *CountLimit) Key() string { return CountLimitKey(r.TenantID, r.Dimension, r.GPUModel) }

// Validate checks the body's rules: a well-formed tenant, dimension, GPU
// model, max and notice on every row, rows in key order with one per key.
func (t *CountLimitsV1) Validate() error {
	if len(t.Rows) > MaxCountLimits {
		return tooLarge(KindCountLimits, "rows", MaxCountLimits)
	}
	for i := range t.Rows {
		r := &t.Rows[i]
		at := joinPath("rows", strconv.Itoa(i))
		f := first(
			inRange(joinPath(at, "tenant_id"), int64(min(r.TenantID, maxSafeInteger+1)), 1, maxSafeInteger),
			matches(joinPath(at, "dimension"), r.Dimension, wordPattern),
			optionalMatches(joinPath(at, "gpu_model"), r.GPUModel, gpuModelPattern),
		)
		if f == nil {
			if r.Max == nil {
				f = &fieldError{field: joinPath(at, "max"), rule: RuleRequired}
			} else {
				f = inRange(joinPath(at, "max"), *r.Max, 0, maxSafeInteger)
			}
		}
		if f == nil && r.Notice != nil {
			f = r.Notice.validate(joinPath(at, "notice"))
		}
		if f == nil && i > 0 {
			switch c := compareCountLimitKeys(&t.Rows[i-1], r); {
			case c == 0:
				f = &fieldError{field: at, rule: RuleDuplicate}
			case c > 0:
				f = &fieldError{field: at, rule: RuleOrder}
			}
		}
		if f != nil {
			f.row = r.Key()
			return stateRejected(KindCountLimits, f)
		}
	}
	return nil
}

// compareCountLimitKeys orders rows by tenant_id, then dimension, then
// gpu_model.
func compareCountLimitKeys(a, b *CountLimit) int {
	switch {
	case a.TenantID != b.TenantID:
		return cmp.Compare(a.TenantID, b.TenantID)
	case a.Dimension != b.Dimension:
		return strings.Compare(a.Dimension, b.Dimension)
	}
	return strings.Compare(a.GPUModel, b.GPUModel)
}

// CompareCountLimits orders rows as a table lists them: by tenant_id, then
// dimension, then gpu_model.
func CompareCountLimits(a, b CountLimit) int { return compareCountLimitKeys(&a, &b) }
