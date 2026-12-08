package commandlog

import (
	"log/slog"
	"regexp"
	"strings"
)

// Argv is an argument vector as a log attribute. A record shows it as the
// words a POSIX shell reads back into the same vector, so an argument holding
// a space, a quote or a newline is one argument on the page as it was to the
// CLI. A plain []string is printed space-joined by the text handler, where
// "-e A=x y" reads as two arguments and an odd quote as a broken command.
// Argv only renders; redact first (RedactArgv) when the vector may hold a
// credential.
type Argv []string

// LogValue implements slog.LogValuer.
func (a Argv) LogValue() slog.Value { return slog.StringValue(ShellWords(a)) }

// String is the same words for whatever prints the vector without resolving
// it as a LogValuer (%v, %s, a handler that formats values itself).
func (a Argv) String() string { return ShellWords(a) }

var plainShellWord = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

// ShellWords writes argv as a shell command line: words a shell reads as
// themselves stay as they are, every other one is single-quoted. A word that
// starts with "=" is quoted too: zsh expands a bare =cmd to a path.
func ShellWords(argv []string) string {
	words := make([]string, len(argv))
	for i, arg := range argv {
		if plainShellWord.MatchString(arg) && !strings.HasPrefix(arg, "=") {
			words[i] = arg
			continue
		}
		words[i] = "'" + strings.ReplaceAll(arg, "'", `'\''`) + "'"
	}
	return strings.Join(words, " ")
}
