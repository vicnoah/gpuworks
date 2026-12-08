package deploy

import (
	"errors"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/messages"
)

// Text the argument parser cannot read is refused with a typed reason, so the
// console words it in the reader's language; the English text is only the
// fallback (ADR 0067, GWKS-635). The command boxes and extra_args share the
// parser and the reasons.
func TestArgumentTextRefusalsNameTheirReason(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		want       ArgvTextReason
	}{
		{"unterminated double quote", `--x "open`, ArgvTextUnterminatedQuote},
		{"unterminated single quote", `--x 'open`, ArgvTextUnterminatedQuote},
		{"trailing escape", `--x \`, ArgvTextTrailingEscape},
		{"bad JSON array", `["a",`, ArgvTextJSONArrayInvalid},
		{"JSON array of numbers", `[1, 2]`, ArgvTextJSONArrayInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseArgsText(tc.text)
			var refused *ArgvTextError
			if !errors.As(err, &refused) || refused.Reason != tc.want {
				t.Fatalf("ParseArgsText(%q) = %v, want reason %s", tc.text, err, tc.want)
			}
			var paramErr *ParamError
			if !errors.As(err, &paramErr) || paramErr.Key != ParamFieldExtraArgs {
				t.Fatalf("ParseArgsText(%q) = %v, want it on %s", tc.text, err, ParamFieldExtraArgs)
			}

			_, err = ParseCommandDisplay(ParamFieldContainerCmd, tc.text)
			var product *messages.ProductError
			if !errors.As(err, &product) || product.Code() != messages.ErrorFieldInvalid {
				t.Fatalf("ParseCommandDisplay(%q) = %v, want FIELD_INVALID", tc.text, err)
			}
			if product.Params()["reason"] != string(tc.want) || product.Params()["field"] != "container_overrides.cmd_display" {
				t.Fatalf("params = %v, want reason %s on container_overrides.cmd_display", product.Params(), tc.want)
			}
		})
	}
	_, err := ParseCommandDisplay(ParamFieldContainerEntrypoint, "   ")
	var product *messages.ProductError
	if !errors.As(err, &product) || product.Params()["reason"] != string(ArgvTextEmpty) || product.Params()["field"] != "container_overrides.entrypoint_display" {
		t.Fatalf("an empty command = %v, want reason %s", err, ArgvTextEmpty)
	}
}
