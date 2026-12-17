package udocker

import (
	"context"
	"os"
	"path/filepath"

	"gpuworks.ai/gpuworks/internal/agent/runtime"
)

// ImagesPresent answers ImageExists for each of refs from one `udocker
// images` listing, run only when some ref is neither complete in the native
// layout nor certainly absent (cliMayListImage). Each listing starts a Python process, which on a small node
// (one vCPU) takes seconds; asking once per catalog image made a node's
// status report take minutes.
func (d *Driver) ImagesPresent(ctx context.Context, refs []string) ([]runtime.ImagePresenceAnswer, error) {
	if err := d.ensureProvisioned(ctx); err != nil {
		return nil, err
	}
	answers := make([]runtime.ImagePresenceAnswer, len(refs))
	listing, listed := "", false
	for i, image := range refs {
		if d.nativeImageComplete(image) {
			answers[i].Present = true
			continue
		}
		if !d.cliMayListImage(image) {
			continue
		}
		if !listed {
			out, err := d.udo(ctx, "images")
			if err != nil {
				return nil, err
			}
			listing, listed = out, true
		}
		answers[i].Present, answers[i].Err = d.listedImagePresent(image, listing)
	}
	return answers, nil
}

// listedImagePresent decides presence from a `udocker images` listing. A
// pinned reference also needs its recorded manifest verification.
func (d *Driver) listedImagePresent(image, listing string) (bool, error) {
	cliImage, pinned := udockerCLIImage(image)
	if !udockerImageListed(listing, cliImage) {
		return false, nil
	}
	if !pinned {
		return true, nil
	}
	return d.pinnedImageVerified(image)
}

// cliMayListImage reports whether `udocker images` could list image. The
// listing names each repos/<repository>/<tag> directory, the same directories
// the native pipeline registers images in, so without that directory the
// image is absent and no Python process is needed. Under runveil, the default
// launcher, this also keeps the udocker CLI from being provisioned just to
// answer that a catalog image has not been pulled: the CLI only matters for
// images it registered earlier, which have that directory.
func (d *Driver) cliMayListImage(image string) bool {
	cliImage, _ := udockerCLIImage(image)
	repository, tag := splitImageRef(normalizeImage(cliImage))
	if repository == "" || tag == "" {
		return true // not a reference the listing can match; the CLI decides as before
	}
	_, err := os.Stat(filepath.Join(d.udockerDir, "repos", filepath.FromSlash(repository), tag))
	return !os.IsNotExist(err)
}
