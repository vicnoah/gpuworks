package cli

import (
	"flag"
	"io"
	"testing"
)

// configFlag reads serve's --config the way serve's flag set will, before
// that flag set exists: each case is also parsed by a flag set with serve's
// config flag and a boolean flag, and both must agree.
//
//	go test ./internal/server/cli -run '^TestConfigFlagReadsServesConfigAsTheFlagSetWill$' -count=1
func TestConfigFlagReadsServesConfigAsTheFlagSetWill(t *testing.T) {
	for _, tc := range []struct {
		in   []string
		want string
	}{
		{[]string{"--config", "a.yaml"}, "a.yaml"},
		{[]string{"-config", "a.yaml"}, "a.yaml"},
		{[]string{"--config=a.yaml"}, "a.yaml"},
		{[]string{"-config=a.yaml"}, "a.yaml"},
		{[]string{"--supervise", "--config", "a.yaml"}, "a.yaml"},
		{[]string{"--config=a=b.yaml"}, "a=b.yaml"},
		{[]string{"--config="}, ""},
		{[]string{"--config", "a.yaml", "--config=b.yaml"}, "b.yaml"},
		{[]string{"--config=a.yaml", "-config", "b.yaml"}, "b.yaml"},
		{[]string{"--config", "--", "--config", "b.yaml"}, "b.yaml"},
		{[]string{"--config", "-supervise"}, "-supervise"},
		{[]string{"--config", "a.yaml", "--", "--config", "b.yaml"}, "a.yaml"},
		{[]string{"--", "--config", "a.yaml"}, ""},
		{[]string{"--supervise"}, ""},
		{nil, ""},
	} {
		if got := configFlag(tc.in); got != tc.want {
			t.Errorf("configFlag(%q) = %q, want %q", tc.in, got, tc.want)
		}
		fs := flag.NewFlagSet("serve", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		config := fs.String("config", "", "")
		fs.Bool("supervise", false, "")
		if err := fs.Parse(tc.in); err != nil {
			t.Fatalf("the flag set refuses %q: %v", tc.in, err)
		}
		if *config != tc.want {
			t.Errorf("the flag set reads %q as config %q, the case wants %q", tc.in, *config, tc.want)
		}
	}

	// A --config with no value: the flag set refuses it and serve exits, so
	// there is no configuration to count against.
	for _, in := range [][]string{{"--config"}, {"--supervise", "-config"}} {
		if got := configFlag(in); got != "" {
			t.Errorf("configFlag(%q) = %q, want \"\"", in, got)
		}
		fs := flag.NewFlagSet("serve", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		fs.String("config", "", "")
		fs.Bool("supervise", false, "")
		if fs.Parse(in) == nil {
			t.Errorf("the flag set accepts %q, which has no value for config", in)
		}
	}
}
