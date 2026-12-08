package messages

// ErrorSettingJSONInvalid names a setting ({setting}) whose value is not one
// JSON value of the type the setting holds: a request that would store it is
// refused, and a stored one (from an older build, a restore or a direct
// database edit) is reported on that one setting instead of failing the rest.
const ErrorSettingJSONInvalid = "SETTING_JSON_INVALID"
