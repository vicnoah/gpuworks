package dto

import (
	"encoding/json"
	"reflect"
	"testing"
)

// An unreadable setting is listed by GET /settings as one "error" object in
// place of its value: the product code, the setting it names, and the
// English fallback.
func TestUnreadableSettingWire(t *testing.T) {
	in := UnreadableSetting{Error: ProductMessage{
		Code:    "SETTING_JSON_INVALID",
		Params:  map[string]any{"setting": "test.roll"},
		Message: `setting "test.roll" is not valid JSON`,
	}}
	const want = `{"error":{"code":"SETTING_JSON_INVALID","params":{"setting":"test.roll"},"message":"setting \"test.roll\" is not valid JSON"}}`
	raw, err := json.Marshal(in)
	if err != nil || string(raw) != want {
		t.Fatalf("marshal = %s, %v; want %s", raw, err, want)
	}
	var back UnreadableSetting
	if err := json.Unmarshal(raw, &back); err != nil || !reflect.DeepEqual(back, in) {
		t.Fatalf("round trip = %+v, %v", back, err)
	}
}
