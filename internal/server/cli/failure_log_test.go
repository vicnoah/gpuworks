package cli

import (
	"errors"
	"fmt"
	"reflect"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/pkg/extapi"
)

// failureCode reads the code and parameters through wrapping, the product
// error's before a plugin's, and codeText, which the plugin commands print,
// reads its code the same way and falls back to the text.
func TestFailureCodeAndCodeTextReadTheSameCode(t *testing.T) {
	product := messages.NewProductError(messages.ErrorPluginNotInstalled, "not installed", map[string]any{"plugin": "acme"})
	plugin := &extapi.Error{Code: extapi.ErrorStateTooNew, Params: map[string]any{"needs": "v99.1.0"}, Message: "too new"}
	for _, tc := range []struct {
		name       string
		err        error
		wantCode   string
		wantParams map[string]any
		wantText   string
	}{
		{"product error", fmt.Errorf("serve: %w", product), messages.ErrorPluginNotInstalled, map[string]any{"plugin": "acme"}, messages.ErrorPluginNotInstalled},
		{"plugin error", fmt.Errorf("open: %w", plugin), extapi.ErrorStateTooNew, map[string]any{"needs": "v99.1.0"}, extapi.ErrorStateTooNew},
		{"product before plugin", errors.Join(plugin, product), messages.ErrorPluginNotInstalled, map[string]any{"plugin": "acme"}, messages.ErrorPluginNotInstalled},
		{"no code", errors.New("disk on fire"), "", nil, "disk on fire"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, params := failureCode(tc.err)
			if code != tc.wantCode || !reflect.DeepEqual(params, tc.wantParams) {
				t.Fatalf("failureCode = %q %v, want %q %v", code, params, tc.wantCode, tc.wantParams)
			}
			if got := codeText(tc.err); got != tc.wantText {
				t.Fatalf("codeText = %q, want %q", got, tc.wantText)
			}
		})
	}
}
