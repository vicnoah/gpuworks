package dto

// UnreadableSetting stands in GET /api/v1/settings for a setting whose
// stored value the server cannot read (SETTING_JSON_INVALID naming it): the
// other settings are listed as usual, and writing a valid value through
// PUT /api/v1/settings/{key} (security through its own route) replaces it.
type UnreadableSetting struct {
	Error ProductMessage `json:"error"`
}
