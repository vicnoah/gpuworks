package pstate

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
)

// ActionSet is the allowed actions of one action restriction row, sorted
// action names ("deployments.read"), stored as one JSON array that is read
// and written whole (ActionRestriction.Allow). An empty set is "[]".
type ActionSet []string

// Value encodes the set as a JSON array.
func (s ActionSet) Value() (driver.Value, error) {
	if s == nil {
		return "[]", nil
	}
	b, err := json.Marshal([]string(s))
	if err != nil {
		return nil, err
	}
	return string(b), nil
}

// Scan decodes a JSON array of strings.
func (s *ActionSet) Scan(src any) error {
	var b []byte
	switch v := src.(type) {
	case string:
		b = []byte(v)
	case []byte:
		b = v
	default:
		return fmt.Errorf("pstate: an action set is stored as text, not %T", src)
	}
	var out []string
	if err := json.Unmarshal(b, &out); err != nil {
		return fmt.Errorf("pstate: action set %q: %w", b, err)
	}
	if len(out) == 0 {
		out = nil
	}
	*s = out
	return nil
}
