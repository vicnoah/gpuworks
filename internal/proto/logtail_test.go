package proto

import (
	"bufio"
	"strings"
	"testing"
)

// Container lines go through the escaper and come back unchanged, whatever
// they begin with, however the writes split them; the end frame comes back
// as the end, never as a line.
func TestLogtailFramingRoundTrip(t *testing.T) {
	lines := []string{
		"plain line",
		"\x1e{\"code\":\"LOG_FOLLOW_BROKEN\"}", // container output shaped like a frame
		"\x1e\x1e double mark",
		"\x1e",
		"",
		"tail \x1e in the middle",
	}
	end := LogtailEnd{Code: ErrorLogFollowBroken, Runtime: "docker", Restarts: 3}
	for _, chunk := range []int{1, 3, 1 << 20} {
		var out strings.Builder
		esc := NewLogtailEscaper(&out)
		all := strings.Join(lines, "\n") + "\n"
		for i := 0; i < len(all); i += chunk {
			j := min(i+chunk, len(all))
			if n, err := esc.Write([]byte(all[i:j])); err != nil || n != j-i {
				t.Fatalf("chunk %d: wrote %d, %v", chunk, n, err)
			}
		}
		if err := WriteLogtailEnd(&out, end); err != nil {
			t.Fatal(err)
		}
		sc := bufio.NewScanner(strings.NewReader(out.String()))
		var got []string
		var gotEnd *LogtailEnd
		for sc.Scan() {
			text, e := ReadLogtailLine(sc.Text())
			if e != nil {
				if gotEnd != nil {
					t.Fatalf("chunk %d: two end frames", chunk)
				}
				gotEnd = e
				continue
			}
			if gotEnd != nil {
				t.Fatalf("chunk %d: a line after the end frame: %q", chunk, text)
			}
			got = append(got, text)
		}
		if strings.Join(got, "\n") != strings.Join(lines, "\n") {
			t.Fatalf("chunk %d: lines\n%q\nwant\n%q", chunk, got, lines)
		}
		if gotEnd == nil || *gotEnd != end {
			t.Fatalf("chunk %d: end = %+v, want %+v", chunk, gotEnd, end)
		}
	}
}

// A stream of an older agent escapes nothing and has no frame: its lines
// read as themselves.
func TestLogtailLineOfAnOlderAgentReadsAsItself(t *testing.T) {
	for _, line := range []string{"plain", "\x1e not json", "\x1e{\"no_code\":1}", "\x1e{broken"} {
		if text, end := ReadLogtailLine(line); end != nil || text != line {
			t.Fatalf("ReadLogtailLine(%q) = %q, %+v", line, text, end)
		}
	}
}

// Every end code has its own English fallback naming its parameters.
func TestLogtailEndFallbacks(t *testing.T) {
	for _, tc := range []struct {
		end  LogtailEnd
		want string
	}{
		{LogtailEnd{Code: ErrorLogFollowContainerStopped}, "not running"},
		{LogtailEnd{Code: ErrorLogFollowBroken, Runtime: "docker", Restarts: 3}, "docker log reader for the container ended 3 times"},
		{LogtailEnd{Code: ErrorLogFollowUnavailable, Runtime: "nerdctl"}, "through nerdctl"},
		{LogtailEnd{Code: ErrorLogFollowNoRuntime}, "no container runtime"},
	} {
		if got := tc.end.Error(); !strings.Contains(got, tc.want) {
			t.Fatalf("%s: %q does not contain %q", tc.end.Code, got, tc.want)
		}
	}
}
