package deploy

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
)

// EditedParams is what an edit of a stored configuration states beyond it:
// the request's quick_params whose value differs from base, and the unset
// keys base actually has. A field that restates its stored value is the
// deployment's own (MaterializeInput.Base), so this is the layer an edit is
// held to the dictionary's rules for, as a create is for what it states.
func EditedParams(engine string, base LaunchConfig, raw map[string]any, unset []string) (map[string]any, []string, error) {
	selected, err := SelectEngine(engine)
	if err != nil {
		return nil, nil, err
	}
	params := engineParams(selected.Name())
	stored, other, err := baseValues(params, &base)
	if err != nil {
		return nil, nil, err
	}
	edited := map[string]any{}
	for key, value := range raw {
		if value == nil {
			continue
		}
		spec, known := params[key]
		if !known {
			if previous, kept := other[key]; !kept || !sameValue(previous, value) {
				edited[key] = value
			}
			continue
		}
		canonical, ok := canonicalValue(spec, value)
		if !ok {
			edited[key] = value // invalid as sent: validation names it
			continue
		}
		if previous, kept := stored[key]; !kept || !sameValue(previous, canonical) {
			edited[key] = value
		}
	}
	var removed []string
	for _, key := range unset {
		if _, kept := stored[key]; kept && !slices.Contains(removed, key) {
			removed = append(removed, key)
		}
	}
	return edited, removed, nil
}

// KeepLegacyQuickParams carries forward stored keys that never reached the
// engine and are absent from the draft. Only an explicit unset removes them.
func KeepLegacyQuickParams(stored, edited string, unset []string) (string, error) {
	if strings.TrimSpace(stored) == "" {
		return edited, nil
	}
	var previous map[string]json.RawMessage
	if err := json.Unmarshal([]byte(stored), &previous); err != nil {
		return "", err
	}
	kept := make(map[string]json.RawMessage)
	for key, value := range previous {
		name := strings.TrimSpace(key)
		if fieldOwnedParams[name].keepLegacy && !slices.ContainsFunc(unset, func(k string) bool { return strings.TrimSpace(k) == name }) {
			kept[key] = value
		}
	}
	if len(kept) == 0 {
		return edited, nil
	}
	result := make(map[string]json.RawMessage)
	if err := json.Unmarshal([]byte(edited), &result); err != nil {
		return "", err
	}
	maps.Copy(result, kept)
	encoded, err := json.Marshal(result)
	return string(encoded), err
}
