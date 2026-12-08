package deploy

import "errors"

// ArgvTextReason is why argument text could not be read, as a stable word
// the console words in the reader's language (ADR 0067): the command boxes
// (cmd_display, entrypoint_display) and extra_args share the parser and
// these reasons.
type ArgvTextReason string

const (
	// ArgvTextUnterminatedQuote: a single or double quote is never closed.
	ArgvTextUnterminatedQuote ArgvTextReason = "unterminated_quote"
	// ArgvTextTrailingEscape: the text ends with a backslash that escapes
	// nothing.
	ArgvTextTrailingEscape ArgvTextReason = "trailing_escape"
	// ArgvTextJSONArrayInvalid: text starting with "[" is read as a JSON
	// array of strings, and is not one.
	ArgvTextJSONArrayInvalid ArgvTextReason = "json_array_invalid"
	// ArgvTextEmpty: a command box holds no command.
	ArgvTextEmpty ArgvTextReason = "empty"
)

// ArgvTextError is argument text the parser refused: Reason is the typed
// reason, Err the English fallback (and, for a JSON array, the decoder's
// error).
type ArgvTextError struct {
	Reason ArgvTextReason
	Err    error
}

func (e *ArgvTextError) Error() string { return e.Err.Error() }
func (e *ArgvTextError) Unwrap() error { return e.Err }

// argvTextError is a refusal of the text in field key: a ParamError, so it
// lands on the field, around the typed reason.
func argvTextError(key string, reason ArgvTextReason, err error) error {
	return &ParamError{Key: key, Err: &ArgvTextError{Reason: reason, Err: err}}
}

// ArgvTextParams are the product error params of a refusal of argument text:
// the typed reason, and the English detail as the fallback older clients
// show. An error that is not a refusal of argument text gives the detail
// alone.
func ArgvTextParams(err error) map[string]any {
	params := map[string]any{"detail": err.Error()}
	var refused *ArgvTextError
	if errors.As(err, &refused) {
		params["reason"] = string(refused.Reason)
	}
	return params
}
