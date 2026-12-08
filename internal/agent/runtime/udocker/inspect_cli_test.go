package udocker

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// fakeUdockerInspect is the udocker 1.3.17 CLI as far as `images` and
// `inspect` go. `images` takes only -l and -p (cli.py do_images); anything
// else is a syntax error. `inspect <repo:tag>` prints the image config of a
// stored image as indented JSON, after any notice udocker writes on stderr,
// and "Error: image not found" for an image it does not hold.
const fakeUdockerInspect = `#!/bin/sh
[ "$1" = --allow-root ] && shift
cmd=$1; shift
case "$cmd" in
--version) echo "udocker 1.3.17" ;;
images)
  for a in "$@"; do
    case "$a" in -l|-p) ;; *) echo "Error: syntax error at: $*" >&2; exit 1 ;; esac
  done
  echo REPOSITORY; echo "legacy/app:v1    ." ;;
inspect)
  if [ "$1" != legacy/app:v1 ]; then echo "Error: image not found $1" >&2; exit 1; fi
  echo "Info: notice on stderr" >&2
  cat <<'JSON'
{
    "architecture": "amd64",
    "config": {
        "Cmd": [
            "--port",
            "80"
        ],
        "Entrypoint": [
            "/serve"
        ],
        "Env": [
            "PATH=/usr/bin:/bin",
            "ASCEND_HOME=/usr/local/Ascend",
            "B=x=y"
        ],
        "Volumes": {
            "/data": {}
        }
    },
    "os": "linux"
}
JSON
  ;;
*) echo ok ;;
esac
`

// An image the udocker CLI registered (not in the native layout) is inspected
// through `udocker inspect`, which udocker 1.3.17 supports, and answers its
// run defaults. `images --list` was rejected as a syntax error, so every such
// inspection failed (GWKS-876), including the image environment the Ascend
// launch seeds its loader variables from.
func TestInspectImageOfACLIRegisteredImageReadsItsConfig(t *testing.T) {
	d := cliFreeDriver(t)
	stub := filepath.Join(t.TempDir(), "udocker-cli")
	if err := os.WriteFile(stub, []byte(fakeUdockerInspect), 0o755); err != nil {
		t.Fatal(err)
	}
	d.udockerExe = stub
	ctx := context.Background()
	inspection, err := d.InspectImage(ctx, "legacy/app:v1")
	if err != nil {
		t.Fatalf("InspectImage: %v", err)
	}
	if inspection.ID != "" {
		t.Errorf("ID = %q, want none: udocker keeps no registry digest for a CLI image", inspection.ID)
	}
	if !slices.Equal(inspection.Entrypoint, []string{"/serve"}) || !slices.Equal(inspection.Cmd, []string{"--port", "80"}) ||
		!slices.Equal(inspection.Volumes, []string{"/data"}) {
		t.Errorf("run defaults = %+v", inspection)
	}
	if inspection.Env["ASCEND_HOME"] != "/usr/local/Ascend" || inspection.Env["B"] != "x=y" || inspection.Env["PATH"] != "/usr/bin:/bin" {
		t.Errorf("Env = %v", inspection.Env)
	}
	if _, err := d.InspectImage(ctx, "legacy/missing:v1"); err == nil || !strings.Contains(err.Error(), "image not found") {
		t.Fatalf("InspectImage of an image udocker does not hold = %v, want its error", err)
	}
}
