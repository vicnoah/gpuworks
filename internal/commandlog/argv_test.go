package commandlog

import (
	"bytes"
	"fmt"
	"log/slog"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// awkwardArguments are values a deployment's environment or command may hold:
// each must stay one argument however a log shows it.
var awkwardArguments = []string{
	"run", "-e", "A=x y", "-e", `B=it's "q"`, "-e", "C=$HOME `id` $(id)", "-e", "D=line1\nline2",
	"-e", "E=a=b=c", "-e", "F=中文 值", "-e", "G=", "", "tab\there", `back\slash`, "semi;colon|pipe&amp",
	"{{.State.Running}}|{{.State.ExitCode}}", "--flag=plain", "/model:ro",
}

// shellArgv is the vector a POSIX shell reads back from words.
func shellArgv(t *testing.T, words string) []string {
	t.Helper()
	out, err := exec.Command("/bin/sh", "-c", "set -- "+words+"\n"+`for a in "$@"; do printf '%s\0' "$a"; done`).Output()
	if err != nil {
		t.Fatalf("shell could not read %q back: %v", words, err)
	}
	fields := strings.Split(string(out), "\x00")
	return fields[:len(fields)-1]
}

func TestShellWordsReadsBackAsTheSameArguments(t *testing.T) {
	words := ShellWords(awkwardArguments)
	if got := shellArgv(t, words); !slices.Equal(got, awkwardArguments) {
		t.Fatalf("ShellWords(%q) = %q, which a shell reads as %q", awkwardArguments, words, got)
	}
	if got := ShellWords([]string{"-n", "gpuworks", "run", "--name", "gpuworks-1", "/model:ro"}); got != "-n gpuworks run --name gpuworks-1 /model:ro" {
		t.Fatalf("plain words are quoted: %q", got)
	}
	if got := ShellWords(nil); got != "" {
		t.Fatalf("ShellWords(nil) = %q", got)
	}
}

// A text log record is what an operator reads on the node. It must not show
// a value with a space as two arguments: GWKS-597 was filed from such a line.
func TestArgvKeepsArgumentBoundariesInATextLog(t *testing.T) {
	var buf bytes.Buffer
	slog.New(slog.NewTextHandler(&buf, nil)).Info("runtime command", "args", Argv(awkwardArguments))
	line := strings.TrimSpace(buf.String())
	_, value, ok := strings.Cut(line, " args=")
	if !ok {
		t.Fatalf("no args attribute in %q", line)
	}
	words, err := strconv.Unquote(value)
	if err != nil {
		t.Fatalf("args attribute %q is not one quoted text value: %v", value, err)
	}
	if got := shellArgv(t, words); !slices.Equal(got, awkwardArguments) {
		t.Fatalf("logged args %q read back as %q, want %q", words, got, awkwardArguments)
	}
}

func TestArgvIsOneStringInAJSONLog(t *testing.T) {
	var buf bytes.Buffer
	slog.New(slog.NewJSONHandler(&buf, nil)).Info("runtime command", "args", Argv([]string{"-e", "A=x y"}))
	if !strings.Contains(buf.String(), `"args":"-e 'A=x y'"`) {
		t.Fatalf("JSON record = %s", buf.String())
	}
}

// zsh expands a bare word that starts with "=" (=cmd is the path of cmd), so
// such a word is quoted for a line an operator pastes into either shell.
func TestShellWordsQuotesALeadingEquals(t *testing.T) {
	if got := ShellWords([]string{"=x", "a=b", "--flag=v"}); got != "'=x' a=b --flag=v" {
		t.Fatalf("ShellWords = %q", got)
	}
}

func TestArgvPrintsAsShellWordsWithoutBeingResolved(t *testing.T) {
	argv := Argv{"-e", "A=x y"}
	if got := fmt.Sprint(argv); got != "-e 'A=x y'" {
		t.Fatalf("fmt.Sprint = %q", got)
	}
	if got := fmt.Sprintf("%s|%v", argv, argv); got != "-e 'A=x y'|-e 'A=x y'" {
		t.Fatalf("fmt verbs = %q", got)
	}
}

// udocker writes the environment as one --env=K=V argument: a credential's
// whole value is redacted, including what follows a space in it.
func TestRedactArgvRedactsTheWholeValueOfAnEnvOption(t *testing.T) {
	in := []string{"run", "--env=HF_TOKEN=a b", "--env=A=x y", "-e", "HF_TOKEN=c d", "--env=API_KEY="}
	want := []string{"run", "--env=HF_TOKEN=" + Redacted, "--env=A=x y", "-e", "HF_TOKEN=" + Redacted, "--env=API_KEY=" + Redacted}
	if got := RedactArgv(in); !slices.Equal(got, want) {
		t.Fatalf("RedactArgv = %q, want %q", got, want)
	}
}
