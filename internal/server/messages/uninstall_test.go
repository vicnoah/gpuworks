package messages

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Every uninstall checklist code has en and zh text, and the text
// interpolates nothing: the item carries its reason in its details.
func TestUninstallDatabaseCodesHaveClientText(t *testing.T) {
	if len(UninstallDatabaseCodes()) != 3 {
		t.Fatalf("UninstallDatabaseCodes lists %v", UninstallDatabaseCodes())
	}
	for _, locale := range []string{"en", "zh"} {
		raw, err := os.ReadFile(filepath.Join("..", "..", "..", "ui", "src", "i18n", "locales", locale, "common.json"))
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			APIError map[string]string `json:"apiError"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		for _, code := range UninstallDatabaseCodes() {
			text := doc.APIError[code]
			if strings.TrimSpace(text) == "" {
				t.Errorf("%s common.json has no apiError.%s", locale, code)
			}
			if strings.Contains(text, "{{") {
				t.Errorf("%s text of %s interpolates a param its item never sets: %q", locale, code, text)
			}
		}
	}
}
