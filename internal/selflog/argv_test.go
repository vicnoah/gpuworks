package selflog

import (
	"log/slog"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/commandlog"
)

// The log center shows the line the collector flattens, so a runtime command
// must read there as it does in the agent's own log: one shell word per
// argument (GWKS-597), never "[... -e A=x y]".
func TestCollectorShowsAnArgvAsShellWords(t *testing.T) {
	log, collector := newTestLogger(t, 4, &captureHandler{})
	log.Warn("runtime command failed", "runtime", "nerdctl", "args", commandlog.Argv{"-n", "gpuworks", "run", "-e", "A=x y", "-e", `B=it's "q"`})
	drained := collector.Drain(4)
	if len(drained) != 1 {
		t.Fatalf("drained = %+v", drained)
	}
	want := `runtime command failed runtime=nerdctl args=-n gpuworks run -e 'A=x y' -e 'B=it'\''s "q"'`
	if drained[0].Line != want {
		t.Fatalf("line = %q, want %q", drained[0].Line, want)
	}
}

// Any LogValuer is resolved before it is flattened, as slog's own handlers
// do, so a type that hides a secret behind LogValue hides it here too.
func TestCollectorResolvesLogValuers(t *testing.T) {
	log, collector := newTestLogger(t, 4, &captureHandler{})
	log.With("login", hiddenSecret("s3cret")).Warn("pull failed", "auth", hiddenSecret("s3cret"))
	drained := collector.Drain(4)
	if len(drained) != 1 || strings.Contains(drained[0].Line, "s3cret") || drained[0].Line != "pull failed login=<redacted> auth=<redacted>" {
		t.Fatalf("drained = %+v", drained)
	}
}

type hiddenSecret string

func (hiddenSecret) LogValue() slog.Value { return slog.StringValue("<redacted>") }
