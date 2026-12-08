package api

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/benchexec"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// Every reason a stored credential can be refused for has its own English
// fallback and its own en and zh sentence in the console, so no reason reads
// as the generic text.
func TestEveryCredentialRefusalReasonHasItsOwnCopy(t *testing.T) {
	generic := credentialRefusalFallback(nil)
	for _, reason := range benchexec.CredentialReasons {
		if got := credentialRefusalFallback(reason); got == generic {
			t.Errorf("reason %s has no English fallback of its own", reason)
		}
	}
	for _, locale := range []string{"en", "zh"} {
		raw, err := os.ReadFile(filepath.Join("..", "..", "..", "ui", "src", "i18n", "locales", locale, "evaluations.json"))
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Reasons map[string]map[string]string `json:"benchmarkErrorReason"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		texts := doc.Reasons[store.BenchmarkErrorCredentialExpired]
		for _, reason := range benchexec.CredentialReasons {
			if texts[reason] == "" {
				t.Errorf("%s has no text for %s reason %s", locale, store.BenchmarkErrorCredentialExpired, reason)
			}
		}
		if len(texts) != len(benchexec.CredentialReasons) {
			t.Errorf("%s has %d %s reasons; the server sends %d", locale, len(texts), store.BenchmarkErrorCredentialExpired, len(benchexec.CredentialReasons))
		}
	}
}
