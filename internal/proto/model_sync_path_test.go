package proto

import (
	"errors"
	"testing"
)

func TestCleanModelSyncTargetPath(t *testing.T) {
	for _, tc := range []struct {
		in, want string
		outside  bool
	}{
		{in: "models/qwen3-0.6b", want: "models/qwen3-0.6b"},
		{in: " models/./qwen3/ ", want: "models/qwen3"},
		{in: "models/a/../b", want: "models/b"},
		{in: "/var/lib/gpuworks/models/qwen3", outside: true},
		{in: "..", outside: true},
		{in: "../models/qwen3", outside: true},
		{in: "models/../../etc", outside: true},
		{in: ".", outside: true},
		{in: "", outside: true},
		{in: "models/..", outside: true},
	} {
		got, err := CleanModelSyncTargetPath(tc.in)
		if tc.outside {
			if !errors.Is(err, ErrModelSyncTargetOutside) || got != "" {
				t.Errorf("CleanModelSyncTargetPath(%q) = %q, %v; want ErrModelSyncTargetOutside", tc.in, got, err)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("CleanModelSyncTargetPath(%q) = %q, %v; want %q", tc.in, got, err, tc.want)
		}
	}
}
