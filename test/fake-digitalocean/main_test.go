package main

import (
	"bytes"
	"testing"
)

func TestCommandLine(t *testing.T) {
	t.Setenv("FAKE_DIGITALOCEAN_TOKEN", "")
	var out bytes.Buffer
	for _, args := range [][]string{nil, {"--token", "x", "--droplet-limit", "0"}, {"--token", "x", "--settle", "-1s"}, {"--token", "x", "--listen", "256.0.0.1:0"}} {
		if err := run(args, &out); err == nil {
			t.Fatalf("run %v succeeded, want an error", args)
		}
	}
}
