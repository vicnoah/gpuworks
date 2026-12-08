package pushstate

import (
	"encoding/json"
	"math"
	"time"

	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/pkg/extapi"
)

// noTime is the instant of a first step without a time: it holds from the
// push on, before any other instant.
const noTime = math.MinInt64

// part is one owner's committed (or pending) table of one kind: the table in
// its normalized form, which is what is persisted and compared, and the
// compiled form the snapshot is combined from.
type part struct {
	owner    string
	kind     string
	schema   int
	gen      uint64
	digest   extapi.Digest
	pushedAt int64
	table    extapi.Table

	// compiled is the kind's compile of table (tableKind.compile); nil
	// for a kind that is never combined.
	compiled any
}

// normalize returns t in the one form the core keeps: display-only data
// dropped (the core never shows it), parameters with integers as int64 and
// empty parameter maps absent, and times rebuilt from their milliseconds, so
// a table read back from the database equals the one that was pushed.
func normalize(t extapi.Table) extapi.Table {
	if k := kindOf(t); k != nil {
		return k.normalize(t)
	}
	return t
}

func normTime(t *extapi.Time) *extapi.Time {
	if t == nil {
		return nil
	}
	n := extapi.NewTime(time.UnixMilli(t.UnixMilli()))
	return &n
}

func copyInt(v *int64) *int64 {
	if v == nil {
		return nil
	}
	c := *v
	return &c
}

func normNotice(n *extapi.Notice) *extapi.Notice {
	if n == nil {
		return nil
	}
	return &extapi.Notice{Code: n.Code, Params: normParams(n.Params)}
}

// normParams turns numbers into int64 (the wire's json.Number, the
// database's int64) and an empty map into nil.
func normParams(p extapi.Params) extapi.Params {
	if len(p) == 0 {
		return nil
	}
	out := make(extapi.Params, len(p))
	for k, v := range p {
		switch v := v.(type) {
		case json.Number:
			n, _ := v.Int64()
			out[k] = n
		case int:
			out[k] = int64(v)
		default:
			out[k] = v
		}
	}
	return out
}

func timeMS(t *extapi.Time) int64 {
	if t == nil {
		return noTime
	}
	return t.UnixMilli()
}

// productError is a pushed notice as the console is shown it. The code's
// text is the package's; the English fallback only names the code.
func productError(n *extapi.Notice, subject string) *messages.ProductError {
	if n == nil {
		return nil
	}
	var params map[string]any
	if len(n.Params) > 0 {
		params = map[string]any(n.Params)
	}
	return messages.NewProductError(n.Code, subject+": "+n.Code, params)
}

// compile fills p's compiled form from its normalized table.
func compile(p *part) {
	if k := kindNamed(p.kind); k != nil && k.compile != nil {
		p.compiled = k.compile(p.owner, p.table)
	}
}

func holdOf(n *extapi.Notice, fallback string) Hold {
	h := Hold{Code: n.Code, Fallback: fallback}
	if len(n.Params) > 0 {
		h.Params = map[string]any(n.Params)
	}
	return h
}

// stepAt is the index of the step in force at now among n steps whose
// instants at(i) ascend, or -1 before the first.
func stepAt(n int, at func(int) int64, now int64) int {
	i := -1
	for j := 0; j < n; j++ {
		if at(j) > now {
			break
		}
		i = j
	}
	return i
}

// nextAfter is the earliest instant among n ascending instants after now,
// or math.MaxInt64.
func nextAfter(n int, at func(int) int64, now int64) int64 {
	for j := 0; j < n; j++ {
		if a := at(j); a > now {
			return a
		}
	}
	return math.MaxInt64
}
