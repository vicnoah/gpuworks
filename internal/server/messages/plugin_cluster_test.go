package messages

import (
	"slices"
	"strings"
	"testing"
)

// Both cluster plugin codes have en and zh text that interpolates only the
// params every call site sets, and the refusal of a cluster names the
// plugins in the way.
func TestPluginClusterCodesHaveClientText(t *testing.T) {
	params := map[string][]string{
		ErrorPluginClusterUnsupported: {"action", "id"},
		ErrorClusterPluginsInstalled:  {"plugins"},
	}
	if len(params) != len(PluginClusterCodes()) {
		t.Fatalf("PluginClusterCodes lists %v", PluginClusterCodes())
	}
	for _, locale := range []string{"en", "zh"} {
		texts := apiErrorTexts(t, locale)
		for _, code := range PluginClusterCodes() {
			text := texts[code]
			if strings.TrimSpace(text) == "" {
				t.Errorf("%s common.json has no apiError.%s", locale, code)
				continue
			}
			for _, p := range placeholders(text) {
				if !slices.Contains(params[code], p) {
					t.Errorf("%s text of %s uses {{%s}}, which its call sites do not set", locale, code, p)
				}
			}
		}
		if !strings.Contains(texts[ErrorClusterPluginsInstalled], "{{plugins}}") {
			t.Errorf("%s text of %s does not name the plugins", locale, ErrorClusterPluginsInstalled)
		}
	}
}
