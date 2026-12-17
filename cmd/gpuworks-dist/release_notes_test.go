package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A release build refuses to start without the version's release notes, so
// a tag cannot publish packages the documentation does not describe. The
// script runs from a copy in a scratch repository whose docs are arranged per
// case; an unsupported architecture stops it right after the notes check, so
// passing that check is visible without building anything.
func TestPackageReleaseRequiresReleaseNotes(t *testing.T) {
	script, err := os.ReadFile(filepath.Join("..", "..", "scripts", "package_release.sh"))
	if err != nil {
		t.Fatal(err)
	}
	const id = "v26.11.9"
	page := "# " + id + "\n"
	row := "| [" + id + "](" + id + ".md) | 2026-11-30 | 补丁版本 | 修复 |\n"
	cases := []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"no page", map[string]string{"docs/releases/README.md": row}, "add docs/releases/" + id + ".md before tagging"},
		{"no English page", map[string]string{"docs/releases/README.md": row, "docs/releases/" + id + ".md": page}, "add docs-en/releases/" + id + ".md before tagging"},
		{"not listed", map[string]string{"docs/releases/README.md": "| [v26.11.8](v26.11.8.md) |\n", "docs/releases/" + id + ".md": page, "docs-en/releases/" + id + ".md": page}, "is not listed in docs/releases/README.md"},
		{"complete", map[string]string{"docs/releases/README.md": row, "docs/releases/" + id + ".md": page, "docs-en/releases/" + id + ".md": page}, "unsupported release arch: none"},
	}
	// The release-line registry (ADR 0122): the tag's line is registered
	// and is the line the tree builds; a tree without the file skips this.
	notes := map[string]string{"docs/releases/README.md": row, "docs/releases/" + id + ".md": page, "docs-en/releases/" + id + ".md": page}
	for _, rc := range []struct{ name, lines, want string }{
		{"no registry", "", "scripts/release-lines.txt does not exist in this tree; the release-line check is skipped"},
		{"line registered and built", "v26.11\nbuilding: v26.11\n", "unsupported release arch: none"},
		{"line registered, spaces around", "  v26.11  \n  building:   v26.11  \n", "unsupported release arch: none"},
		{"line not registered", "v26.12\nbuilding: v26.12\n", "release line v26.11 is not registered in scripts/release-lines.txt"},
		{"master's registry", "v26.11\nv26.12\nbuilding: next\n", "says this tree builds 'next', not v26.11"},
		{"another line built", "v26.1\nv26.11\nbuilding: v26.1\n", "says this tree builds 'v26.1', not v26.11"},
	} {
		files := map[string]string{}
		for name, body := range notes {
			files[name] = body
		}
		if rc.lines != "" {
			files["scripts/release-lines.txt"] = rc.lines
		}
		cases = append(cases, struct {
			name  string
			files map[string]string
			want  string
		}{"registry: " + rc.name, files, rc.want})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := t.TempDir()
			files := map[string]string{"scripts/package_release.sh": string(script)}
			for name, body := range tc.files {
				files[name] = body
			}
			for name, body := range files {
				path := filepath.Join(repo, name)
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.Command("sh", filepath.Join(repo, "scripts", "package_release.sh"))
			cmd.Env = append(os.Environ(), "GPUWORKS_RELEASE_CHANNEL=release", "GPUWORKS_RELEASE_ID="+id,
				"GPUWORKS_RELEASE_ARCHES=none", "GPUWORKS_BUILD_COMMIT=0123456789abcdef", "TMPDIR="+t.TempDir())
			out, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 2 || !strings.Contains(string(out), tc.want) {
				t.Fatalf("err=%v output=%q, want exit 2 with %q", err, out, tc.want)
			}
		})
	}
}

// A nightly build needs no release notes.
func TestPackageReleaseNightlySkipsReleaseNotes(t *testing.T) {
	cmd := exec.Command("sh", filepath.Join("..", "..", "scripts", "package_release.sh"))
	cmd.Env = append(os.Environ(), "GPUWORKS_RELEASE_CHANNEL=nightly", "GPUWORKS_RELEASE_ID=0123abcd",
		"GPUWORKS_RELEASE_ARCHES=none", "TMPDIR="+t.TempDir())
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "unsupported release arch: none") || strings.Contains(string(out), "release notes") {
		t.Fatalf("err=%v output=%q", err, out)
	}
}

// A release/YY.M branch build is packaged on the release channel under its
// short commit: it needs no release notes, while any other id that is not a
// version tag is still refused.
func TestPackageReleaseBranchBuildOnReleaseChannel(t *testing.T) {
	for _, tc := range []struct{ id, want string }{
		{"74285901", "unsupported release arch: none"},
		{"74285901ab34bb6c226e6667c4ed0a8b36d41f65", "unsupported release arch: none"},
		{"v26.12.0-rc.1", "needs a vYY.M.PATCH release id or, for a release branch build, a short commit"},
		{"7428590", "unsupported release arch: none"},
		{"742859", "needs a vYY.M.PATCH release id or, for a release branch build, a short commit"},
		{"7428590G", "needs a vYY.M.PATCH release id or, for a release branch build, a short commit"},
	} {
		t.Run(tc.id, func(t *testing.T) {
			cmd := exec.Command("sh", filepath.Join("..", "..", "scripts", "package_release.sh"))
			cmd.Env = append(os.Environ(), "GPUWORKS_RELEASE_CHANNEL=release", "GPUWORKS_RELEASE_ID="+tc.id,
				"GPUWORKS_RELEASE_ARCHES=none", "TMPDIR="+t.TempDir())
			out, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 2 || !strings.Contains(string(out), tc.want) || strings.Contains(string(out), "release notes") {
				t.Fatalf("err=%v output=%q, want exit 2 with %q", err, out, tc.want)
			}
		})
	}
}
