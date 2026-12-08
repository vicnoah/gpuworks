package api

import (
	"bytes"
	"encoding/json"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// checkedSettingBody is a PUT /settings/{key} body the store may keep: one
// JSON value of the type key holds (checkSettingValue, the check its readers
// decode by), compacted so a reader comparing the stored text sees
// the value and not the client's whitespace. The error is
// SETTING_JSON_INVALID naming the setting.
func checkedSettingBody(key store.SettingKey, body []byte) ([]byte, error) {
	if err := checkSettingValue(key, string(body)); err != nil {
		return nil, err
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, body); err != nil {
		return nil, store.InvalidSettingError(key, err)
	}
	return compact.Bytes(), nil
}

// settingValueJSON is how GET /settings lists one stored value: the value
// itself, or, when the store cannot read it, a dto.UnreadableSetting naming
// it, so one bad setting does not hide the others.
func settingValueJSON(key store.SettingKey, stored string) json.RawMessage {
	err := checkSettingValue(key, stored)
	if err == nil {
		return json.RawMessage(stored)
	}
	marker := dto.UnreadableSetting{Error: dto.ProductMessage{
		Code:    messages.ErrorSettingJSONInvalid,
		Params:  map[string]any{"setting": key.String()},
		Message: err.Error(),
	}}
	raw, marshalErr := json.Marshal(marker)
	if marshalErr != nil {
		return json.RawMessage(`null`)
	}
	return raw
}

// checkSettingValue is store.CheckSettingValue plus the keys whose reader is
// in this package: a value it refuses is one that reader would refuse.
func checkSettingValue(key store.SettingKey, raw string) error {
	if err := store.CheckSettingValue(key, raw); err != nil {
		return err
	}
	if key == store.SettingImageCommunityCatalog {
		if _, err := decodeCommunityCatalog(raw); err != nil {
			return store.InvalidSettingError(key, err)
		}
	}
	return nil
}
