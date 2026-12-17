package diagnostics

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// Every reason a debug session ends has its console text in both languages
// (diagnostics.debug.ended.<reason> in the settings namespace), and the
// console has no text for a reason the server never sends.
//
//	go test -run TestEveryEndReasonReadsInBothLanguages ./internal/server/diagnostics/
func TestEveryEndReasonReadsInBothLanguages(t *testing.T) {
	for _, locale := range []string{"en", "zh"} {
		raw, err := os.ReadFile(filepath.Join("..", "..", "..", "ui", "src", "i18n", "locales", locale, "settings.json"))
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Diagnostics struct {
				Debug struct {
					Ended map[string]string `json:"ended"`
				} `json:"debug"`
			} `json:"diagnostics"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		texts := doc.Diagnostics.Debug.Ended
		known := map[string]bool{}
		for _, r := range EndReasons {
			known[string(r)] = true
			if texts[string(r)] == "" {
				t.Errorf("%s: no text for the end reason %q", locale, r)
			}
		}
		for k := range texts {
			if !known[k] {
				t.Errorf("%s: text for %q, which is not an end reason", locale, k)
			}
		}
	}
}
