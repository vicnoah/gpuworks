package pushstate

import (
	"fmt"
	"reflect"
	"sort"
	"time"

	"gpuworks.ai/gpuworks/internal/server/store/pstate"
	"gpuworks.ai/gpuworks/pkg/extapi"
)

// The tables' typed rows (package pstate) and back. A kind's rows are
// replaced per entry, so a push that changes a few of many rows writes only
// those: a feature key, a node id, a banner id, an attestation name; a fleet
// capacity table is one entry.

const wholeTable = ""

// entriesOf maps each entry of t to the value compared to tell whether it
// changed.
func entriesOf(t extapi.Table) map[string]any {
	if k := kindOf(t); k != nil {
		return k.entries(t)
	}
	return map[string]any{}
}

// tableWrite is the write that replaces old (nil when the core holds none)
// with next: the entries that changed or went away are deleted, those that
// changed or are new inserted.
func tableWrite(old, next *part) pstate.TableWrite {
	w := pstate.TableWrite{Record: pstate.Owner{
		Owner: next.owner, Kind: next.kind, Schema: next.schema, Generation: int64(next.gen),
		Digest: string(next.digest), PushedAtMS: next.pushedAt,
	}}
	nextEntries := entriesOf(next.table)
	if old == nil || kindNamed(next.kind).whole {
		w.DeleteAll = true
		w.Insert = rowsOf(next.owner, next.table, nil)
		return w
	}
	oldEntries := entriesOf(old.table)
	changed := map[string]bool{}
	for e, v := range nextEntries {
		if ov, ok := oldEntries[e]; !ok || !reflect.DeepEqual(ov, v) {
			changed[e] = true
		}
	}
	for e := range oldEntries {
		if _, ok := nextEntries[e]; !ok || changed[e] {
			w.DeleteEntries = append(w.DeleteEntries, e)
		}
	}
	sort.Strings(w.DeleteEntries)
	w.Insert = rowsOf(next.owner, next.table, changed)
	return w
}

type paramRows struct {
	owner, kind string
	out         *[]pstate.NoticeParam
}

func (p paramRows) add(entry, slot string, n *extapi.Notice) {
	if n == nil {
		return
	}
	keys := make([]string, 0, len(n.Params))
	for k := range n.Params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		row := pstate.NoticeParam{Owner: p.owner, Kind: p.kind, Entry: entry, Slot: slot, Key: k}
		switch v := n.Params[k].(type) {
		case string:
			row.Str = &v
		case bool:
			row.Bool = &v
		case int64:
			row.Int = &v
		default:
			continue // normalize keeps only these
		}
		*p.out = append(*p.out, row)
	}
}

func atMS(t *extapi.Time) int64 {
	if t == nil {
		return 0
	}
	return t.UnixMilli()
}

// rowsOf is t's rows; with only set, just the entries it names (a kind's
// header row always).
func rowsOf(owner string, t extapi.Table, only map[string]bool) pstate.Rows {
	var r pstate.Rows
	keep := func(e string) bool { return only == nil || only[e] }
	params := paramRows{owner: owner, kind: t.TableKind(), out: &r.Params}
	if k := kindOf(t); k != nil {
		k.rows(owner, t, keep, params, &r)
	}
	return r
}

// noticeKey names one stored notice.
type noticeKey struct{ owner, kind, entry, slot string }

// tablesOf rebuilds every owner's tables from a snapshot's rows, in
// normalized form. Rows without an owner record are left out.
func tablesOf(snap *pstate.Snapshot) (map[ownerKind]extapi.Table, error) {
	params := map[noticeKey]extapi.Params{}
	for _, p := range snap.Rows.Params {
		k := noticeKey{p.Owner, p.Kind, p.Entry, p.Slot}
		if params[k] == nil {
			params[k] = extapi.Params{}
		}
		switch {
		case p.Str != nil:
			params[k][p.Key] = *p.Str
		case p.Int != nil:
			params[k][p.Key] = *p.Int
		case p.Bool != nil:
			params[k][p.Key] = *p.Bool
		default:
			return nil, fmt.Errorf("pushed state: parameter %s of %s %s %s has no value", p.Key, p.Owner, p.Kind, p.Entry)
		}
	}
	l := &loader{tables: map[ownerKind]extapi.Table{}, params: params}
	for _, o := range snap.Owners {
		k := kindNamed(o.Kind)
		if k == nil {
			return nil, fmt.Errorf("pushed state: owner %s holds a %q table this build does not know", o.Owner, o.Kind)
		}
		l.tables[ownerKind{o.Owner, o.Kind}] = k.empty()
	}
	for _, k := range kindList {
		k.load(&snap.Rows, l)
	}
	out := l.tables
	for k, t := range out {
		out[k] = normalize(t)
	}
	return out, nil
}

func timeOf(ms int64) *extapi.Time {
	if ms == 0 {
		return nil
	}
	t := extapi.NewTime(time.UnixMilli(ms))
	return &t
}
