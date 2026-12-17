package displayname

import (
	"errors"
	"strings"
	"testing"
)

// The rule trims surrounding white space, keeps what people's names need,
// and refuses what is not text or is too long (ADR 0135 decision 2).
//
//	go test -tags tenantguard ./internal/server/displayname -run TestClean
func TestCleanKeepsNamesAndTrimsTheirSurroundings(t *testing.T) {
	for in, want := range map[string]string{
		"":                                   "",
		"   ":                                "",
		"Alice":                              "Alice",
		"  Alice Zhang \t":                   "Alice Zhang",
		" 李雷　":                               "李雷",
		"Zoë Ångström":                       "Zoë Ångström",
		"نیما‌رضایی":                         "نیما‌رضایی",
		"👩‍💻 Ada":                            "👩‍💻 Ada",
		"​Ada":                               "​Ada",
		strings.Repeat("名", 128):             strings.Repeat("名", 128),
		" " + strings.Repeat("a", 128) + " ": strings.Repeat("a", 128),
	} {
		got, err := Clean(in)
		if err != nil || got != want {
			t.Errorf("Clean(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
}

func TestCleanRefusesWhatIsNotADisplayName(t *testing.T) {
	for name, in := range map[string]string{
		"invalid UTF-8":     "Al\xffice",
		"129 characters":    strings.Repeat("名", 129),
		"newline inside":    "Alice\nAdmin",
		"escape inside":     "Alice\x1b[31m",
		"DEL inside":        "Ali\x7fce",
		"C1 control inside": "Ali\u0085ce\u0085x",
		"NUL":               "Al\x00ice",
	} {
		if got, err := Clean(in); !errors.Is(err, ErrInvalid) || got != "" {
			t.Errorf("%s: Clean(%q) = %q, %v; want ErrInvalid", name, in, got, err)
		}
	}
}
