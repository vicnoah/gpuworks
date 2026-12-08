package cli

import (
	"errors"
	"log/slog"
	"maps"
	"slices"

	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/pkg/extapi"
)

// failureAttrs are the log attributes of the error a command ends with: the
// error, and when it carries a stable code (a messages.ProductError or an
// extapi.Error), the code and its parameters as a params group, so the line
// can be looked up by its code (a downgrade refused by a version marker logs
// code=PLUGIN_STATE_TOO_NEW with the marker and the release it needs).
func failureAttrs(err error) []any {
	attrs := []any{"err", err}
	code, params := failureCode(err)
	if code == "" {
		return attrs
	}
	attrs = append(attrs, "code", code)
	if len(params) > 0 {
		group := make([]any, 0, len(params))
		for _, k := range slices.Sorted(maps.Keys(params)) {
			group = append(group, slog.Any(k, params[k]))
		}
		attrs = append(attrs, slog.Group("params", group...))
	}
	return attrs
}

// failureCode is the code and parameters err carries, the product error's
// first; "" when it carries none. codeText reads codes through it.
func failureCode(err error) (string, map[string]any) {
	var pe *messages.ProductError
	if errors.As(err, &pe) {
		return pe.Code(), pe.Params()
	}
	var ee *extapi.Error
	if errors.As(err, &ee) {
		return ee.Code, ee.Params
	}
	return "", nil
}
