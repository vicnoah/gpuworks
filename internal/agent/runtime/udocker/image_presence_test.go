package udocker

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/agent/runtime"
)

// cliListingDriver is a runveil driver whose udocker CLI is the fake one in
// digest_pull_test.go: `images` lists every repos/<repository>/<tag> holding a
// manifest, and every invocation is appended to the returned calls file.
func cliListingDriver(t *testing.T, cli string) (*Driver, string) {
	t.Helper()
	t.Setenv(launcherEnv, "runveil")
	base := t.TempDir()
	calls := filepath.Join(base, "calls")
	t.Setenv("CALLS", calls)
	t.Setenv("REGISTRY", filepath.Join(base, "registry"))
	d := New(base)
	d.provisioned = true
	d.embeddedBundle = false
	d.bundleDir = ""
	stub := filepath.Join(base, "udocker-cli") // base/udocker is the driver's UDOCKER_DIR
	if err := os.WriteFile(stub, []byte(cli), 0o755); err != nil {
		t.Fatal(err)
	}
	d.udockerExe = stub
	waitNativeBackground(t, d)
	return d, calls
}

// cliRegister leaves repos/<repository>/<tag> as the udocker CLI leaves an
// image it pulled. Without a manifest the directory is there but the fake
// CLI does not list it.
func cliRegister(t *testing.T, d *Driver, repository, tag string, manifest bool) {
	t.Helper()
	dir := filepath.Join(d.udockerDir, "repos", filepath.FromSlash(repository), tag)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if manifest {
		if err := os.WriteFile(filepath.Join(dir, "manifest"), []byte(`{"layers":[{"digest":"sha256:00"}]}`), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func cliCommands(t *testing.T, calls, command string) int {
	t.Helper()
	data, err := os.ReadFile(calls)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	n := 0
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if fields := strings.Fields(line); len(fields) >= 2 && fields[0] == "--allow-root" && fields[1] == command {
			n++
		}
	}
	return n
}

// A whole catalog is answered from one `udocker images` listing: a small
// node started one Python process per catalog image, minutes on one vCPU.
func TestImagesPresentListsTheCLIImagesOnceForTheWholeCatalog(t *testing.T) {
	d, calls := cliListingDriver(t, fakeUdockerCLI)
	registerNativeImage(t, d, "team/native:v1", `{"config":{}}`)
	cliRegister(t, d, "team/legacy", "v2", true)
	cliRegister(t, d, "team/partial", "v3", false)
	refs := []string{"team/native:v1", "team/legacy:v2", "team/partial:v3", "team/missing:v4", "team/legacy:v2", "team/legacy"}
	answers, err := d.ImagesPresent(context.Background(), refs)
	if err != nil {
		t.Fatal(err)
	}
	want := []bool{true, true, false, false, true, false}
	if len(answers) != len(want) {
		t.Fatalf("answers = %+v, want one per ref", answers)
	}
	for i, answer := range answers {
		if answer.Err != nil || answer.Present != want[i] {
			t.Errorf("%s: %+v, want present=%v", refs[i], answer, want[i])
		}
		// Each batch answer is the one ImageExists gives for the ref alone.
		if present, err := d.ImageExists(context.Background(), refs[i]); err != nil || present != want[i] {
			t.Errorf("ImageExists(%s) = %v, %v; the batch said %v", refs[i], present, err, want[i])
		}
	}
	// One listing for the batch, then one for each ImageExists above that the
	// native layout and the repos directories could not settle (legacy twice,
	// partial once).
	if got := cliCommands(t, calls, "images"); got != 1+3 {
		t.Fatalf("udocker images ran %d times, want 1 for the batch + 3 single checks", got)
	}
}

// Under runveil the udocker CLI only knows images it registered itself, each
// with its repos directory. A catalog image with no directory is absent
// without starting, or even provisioning, the CLI.
func TestImagePresenceNeedsNoCLIWhenNoRepositoryDirectoryExists(t *testing.T) {
	d := cliFreeDriver(t) // any udocker CLI call fails
	registerNativeImage(t, d, "quay.io/team/app:v1", `{"config":{}}`)
	refs := []string{"quay.io/team/app:v1", "quay.io/team/other:v1", "team/app@sha256:" + strings.Repeat("a", 64), "plain"}
	answers, err := d.ImagesPresent(context.Background(), refs)
	if err != nil {
		t.Fatalf("ImagesPresent reached the CLI: %v", err)
	}
	for i, answer := range answers {
		if answer.Err != nil || answer.Present != (i == 0) {
			t.Errorf("%s: %+v", refs[i], answer)
		}
	}
	for _, ref := range refs[1:] {
		if present, err := d.ImageExists(context.Background(), ref); err != nil || present {
			t.Errorf("ImageExists(%s) = %v, %v; want absent without the CLI", ref, present, err)
		}
	}
	// A directory the CLI could list still goes to the CLI, as before.
	cliRegister(t, d, "legacy/app", "v1", true)
	if _, err := d.ImagesPresent(context.Background(), []string{"legacy/app:v1"}); err == nil || !strings.Contains(err.Error(), cliUnavailable) {
		t.Fatalf("legacy image did not reach the CLI: %v", err)
	}
	if _, err := d.ImageExists(context.Background(), "legacy/app:v1"); err == nil || !strings.Contains(err.Error(), cliUnavailable) {
		t.Fatalf("legacy image did not reach the CLI: %v", err)
	}
}

// A failed listing answers for none of the images, never absence, and an
// empty catalog asks nothing.
func TestImagesPresentListingFailureIsNoAnswer(t *testing.T) {
	failing := strings.Replace(fakeUdockerCLI, "images)\n", "images)\n  echo 'Error: listing broke' >&2; exit 1\n", 1)
	if failing == fakeUdockerCLI {
		t.Fatal("fake CLI has no images case to break")
	}
	d, calls := cliListingDriver(t, failing)
	cliRegister(t, d, "team/legacy", "v2", true)
	answers, err := d.ImagesPresent(context.Background(), []string{"team/missing:v1", "team/legacy:v2"})
	if err == nil || answers != nil {
		t.Fatalf("ImagesPresent = %+v, %v; want an error and no answers", answers, err)
	}
	if answers, err := d.ImagesPresent(context.Background(), nil); err != nil || len(answers) != 0 {
		t.Fatalf("empty catalog = %+v, %v", answers, err)
	}
	if got := cliCommands(t, calls, "images"); got != 1 {
		t.Fatalf("udocker images ran %d times, want 1", got)
	}
}

var _ runtime.ImageBatchPresenceReporter = (*Driver)(nil)
