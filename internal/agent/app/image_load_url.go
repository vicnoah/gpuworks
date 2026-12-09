package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"gpuworks.ai/gpuworks/internal/agent/download"
	"gpuworks.ai/gpuworks/internal/agent/runtime"
	"gpuworks.ai/gpuworks/internal/proto"
)

const (
	// imageArchiveDirName is the subdirectory of the runtime's image store the
	// downloaded archives live in. Keeping them next to the image store means
	// the admission check below measures the one filesystem that has to hold
	// both the archive and the layers expanded out of it.
	imageArchiveDirName = "gpuworks-image-archives"
	// imageArchiveSpaceNumerator/Denominator express the 2.2x headroom an
	// archive needs: the tar itself plus the expanded layers, which coexist
	// until the load finishes. Integer arithmetic keeps the check exact for
	// sizes past the float53 boundary.
	imageArchiveSpaceNumerator   = 22
	imageArchiveSpaceDenominator = 10
	// imageArchiveSafetyMargin mirrors the model downloader's margin: a disk
	// with nothing to spare beyond the archive is not a usable disk.
	imageArchiveSafetyMargin = 1 << 30
	// imageArchiveRedirects bounds redirect chains for an operator-supplied
	// archive URL.
	imageArchiveRedirects = 5
	// imageArchiveConnections is the parallel range-request count, matching the
	// model downloader.
	imageArchiveConnections = 4
	// imageArchiveAttempts is how many times one transfer tries the download
	// before it fails: a connection that drops costs a pause, not the bytes
	// already fetched, because each try continues the same partial file.
	imageArchiveAttempts = 5
	// imageArchivePartialMaxAge is how long the partial file of a failed
	// download is kept for a later transfer of the same image to continue.
	// Past it the file is disk nobody is coming back for.
	imageArchivePartialMaxAge = 72 * time.Hour
	// imageArchiveSweepInterval is how often the agent looks for such files
	// by itself, so a node nothing is transferred to again still gives the
	// disk back.
	imageArchiveSweepInterval = 24 * time.Hour
)

// imageArchiveRetryDelay is the pause before download attempt n+1 (n counts
// from 1). A variable so tests do not wait.
var imageArchiveRetryDelay = func(n int) time.Duration {
	d := 2 * time.Second << (n - 1)
	if d > 30*time.Second {
		d = 30 * time.Second
	}
	return d
}

// rpcImageLoadURL downloads an image archive published over plain HTTP and
// loads it under the canonical catalog reference. It mirrors rpcImagePull:
// the RPC acknowledges immediately, the work runs in a background goroutine
// serialized on the image slot, and every state change is reported through
// status.image_node.
func (i *nodeImages) rpcImageLoadURL(ctx context.Context, raw json.RawMessage) (any, error) {
	var p proto.ImageLoadURLParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, errors.New("image load requires canonical_ref and archive_url")
	}
	p.CanonicalRef = strings.TrimSpace(p.CanonicalRef)
	p.ArchiveURL = strings.TrimSpace(p.ArchiveURL)
	if p.CanonicalRef == "" || p.ArchiveURL == "" {
		return nil, errors.New("image load requires canonical_ref and archive_url")
	}
	if strings.Contains(p.CanonicalRef, "@sha256:") {
		return nil, errors.New("digest image refs are not supported")
	}
	if err := checkArchiveURL(p.ArchiveURL); err != nil {
		return nil, err
	}
	loadCtx := context.Background()
	if ctx != nil {
		loadCtx = context.WithoutCancel(ctx)
	}
	go func() {
		loadCtx, cancelLoad := context.WithTimeout(loadCtx, imageOperationTimeout)
		defer cancelLoad()
		unregister := i.ops.begin(p.CanonicalRef, p.TransferID, cancelLoad)
		defer unregister()
		i.lockSlot(p.CanonicalRef, "syncing")
		defer i.slot.Unlock()
		i.loadImageArchiveURL(loadCtx, p)
	}()
	return proto.ImageLoadURLResult{State: "syncing", CanonicalRef: p.CanonicalRef}, nil
}

// checkArchiveURL enforces the same rules the server applied before handing
// the URL over: http/https only and no embedded credentials. The agent
// re-checks because a node must not fetch an arbitrary scheme just because a
// control message said so.
func checkArchiveURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid archive url: %w", err)
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
	default:
		return fmt.Errorf("archive url scheme %q is not http or https", u.Scheme)
	}
	if u.Host == "" {
		return errors.New("archive url has no host")
	}
	if u.User != nil {
		return errors.New("archive url must not embed credentials")
	}
	return nil
}

func (i *nodeImages) loadImageArchiveURL(ctx context.Context, p proto.ImageLoadURLParams) {
	failed := func(message string) proto.ImageNodeStatus {
		return proto.ImageNodeStatus{ImageRef: p.CanonicalRef, State: "failed", Message: message}
	}
	report := func(status proto.ImageNodeStatus) {
		if status.State == "failed" {
			i.deps.log().Warn("image archive url load failed", "image", p.CanonicalRef, "err", status.Message)
		} else {
			i.deps.log().Info("image archive url loaded", "image", p.CanonicalRef, "host", archiveURLHost(p.ArchiveURL))
		}
		i.deps.report(status)
	}
	d := i.deps.driver()
	if d == nil {
		report(failed("runtime driver is unavailable"))
		return
	}
	loader, ok := d.(runtime.ImageFileLoader)
	if !ok {
		report(failed("runtime " + i.driverName() + " cannot load an image archive from a file"))
		return
	}
	dir, err := i.imageArchiveDir()
	if err != nil {
		report(failed("image archive directory unavailable: " + err.Error()))
		return
	}
	archive := filepath.Join(dir, imageArchiveFileName(p)+".tar")
	sweepStaleImageArchives(dir, archive, time.Now())
	// This transfer continues what is at its path: say so on disk, so the
	// periodic sweep does not take an old partial file from under it.
	touchArchive(archive, time.Now())
	// What an earlier, failed download of this archive left is space the
	// transfer already holds, not space it still needs.
	held := download.PartialBytes(archive)
	if err := checkImageArchiveSpace(dir, p.SizeBytes, held); err != nil {
		// Deliberately before any request: a node that cannot hold the archive
		// must not spend bandwidth discovering that.
		report(failed(err.Error()))
		return
	}
	status, keepPartial := i.fetchAndLoadImageArchive(ctx, d, loader, p, archive)
	// The staged archive is deleted before the outcome is announced: whatever
	// reacts to the terminal state must never find the node still holding a
	// full copy of a multi-gigabyte tar. The one thing kept is the partial
	// file of a download that failed, so the next transfer of this image
	// continues it instead of fetching those bytes again; it sits at the same
	// deterministic path, and one nobody continues is swept after
	// imageArchivePartialMaxAge.
	if keepPartial {
		_ = os.Remove(archive)
	} else {
		removeArchive(archive)
	}
	report(status)
}

// fetchAndLoadImageArchive downloads the archive, loads it, tags it to the
// canonical reference when the archive carried another one, and hydrates the
// catalog metadata. Progress is reported as it goes; the returned status is
// the terminal one, which the caller announces after the staged file is gone.
// The second result says the download failed in a way a later transfer can
// continue, so its partial file is to stay.
func (i *nodeImages) fetchAndLoadImageArchive(ctx context.Context, d runtime.Driver, loader runtime.ImageFileLoader, p proto.ImageLoadURLParams, archive string) (proto.ImageNodeStatus, bool) {
	failed := func(message string) proto.ImageNodeStatus {
		return proto.ImageNodeStatus{ImageRef: p.CanonicalRef, State: "failed", TransferID: p.TransferID, Message: message}
	}
	i.deps.report(proto.ImageNodeStatus{ImageRef: p.CanonicalRef, State: "syncing", TransferID: p.TransferID, SizeBytes: p.SizeBytes, Message: "downloading " + archiveURLHost(p.ArchiveURL)})
	client := imageArchiveClient(httpClientFor(i.deps.network()))
	opts := download.Options{
		URL:          p.ArchiveURL,
		Dest:         archive,
		Concurrency:  imageArchiveConnections,
		RateLimitKBs: p.RateLimitKBs,
		Client:       client,
		// The partial file continues only the file it was started from: a
		// server that now serves other bytes at the address starts over.
		ResumeKey: imageArchiveResumeKey(ctx, client, p.ArchiveURL),
	}
	// The size is the server's word until the download reports its own.
	total := p.SizeBytes
	onProgress := func(progress download.Progress) {
		if progress.Total > 0 {
			total = progress.Total
		}
		i.deps.report(proto.ImageNodeStatus{
			ImageRef: p.CanonicalRef, State: "syncing", TransferID: p.TransferID, SizeBytes: total,
			TransferredBytes: progress.Done, RateBPS: progress.RateBytesPerS,
		})
	}
	var err error
	for attempt := 1; ; attempt++ {
		if err = download.Download(ctx, opts, onProgress); err == nil {
			break
		}
		if attempt == imageArchiveAttempts || !imageDownloadRetryable(ctx, err) {
			break
		}
		i.deps.log().Warn("image archive download interrupted; continuing it", "image", p.CanonicalRef, "attempt", attempt, "err", err)
		i.deps.report(proto.ImageNodeStatus{ImageRef: p.CanonicalRef, State: "syncing", TransferID: p.TransferID, SizeBytes: total,
			Message: fmt.Sprintf("connection to %s lost; continuing the download (attempt %d of %d)", archiveURLHost(p.ArchiveURL), attempt+1, imageArchiveAttempts)})
		select {
		case <-ctx.Done():
		case <-time.After(imageArchiveRetryDelay(attempt)):
		}
	}
	if err != nil {
		message := fmt.Sprintf("download %s: %s", archiveURLHost(p.ArchiveURL), imageOperationError(ctx, err))
		// A transfer the operator cancelled is given up; any other failure
		// may be tried again, and continues from what is on disk.
		if errors.Is(ctx.Err(), context.Canceled) {
			return failed(message), false
		}
		if held := download.PartialBytes(archive); held > 0 {
			message += fmt.Sprintf("; %d of %d bytes are kept, and the next attempt continues from them", held, total)
		}
		return failed(message), true
	}

	// The whole archive is on disk: the loading report carries it as done,
	// since it may take the place of the download's last sample (the
	// progress gate keeps the latest of a second) and the server keeps the
	// bytes of the last report that names any.
	if info, statErr := os.Stat(archive); statErr == nil {
		total = info.Size()
	}
	i.deps.report(proto.ImageNodeStatus{ImageRef: p.CanonicalRef, State: "syncing", TransferID: p.TransferID, SizeBytes: total, TransferredBytes: total, Message: "loading image archive"})
	status, err := loadImageArchive(ctx, d, imageArchiveLoad{
		CanonicalRef: p.CanonicalRef,
		RuntimeName:  i.driverName(),
		Loaded:       "image archive downloaded and loaded",
		Load: func(loadCtx context.Context) (string, error) {
			if reporter, ok := loader.(runtime.LoadedRefReporter); ok {
				return reporter.LoadImageFileRef(loadCtx, p.CanonicalRef, archive)
			}
			return p.CanonicalRef, loader.LoadImageFile(loadCtx, p.CanonicalRef, archive)
		},
	})
	if err != nil {
		return failed(imageOperationError(ctx, err)), false
	}
	status.TransferID = p.TransferID
	if info, statErr := os.Stat(archive); statErr == nil {
		status.SizeBytes, status.TransferredBytes = info.Size(), info.Size()
	}
	return status, false
}

// imageDownloadRetryable reports whether trying the download again can
// help: not when the transfer was stopped, and not when the server answered
// that the file is not to be had.
func imageDownloadRetryable(ctx context.Context, err error) bool {
	if ctx.Err() != nil {
		return false
	}
	var status *download.StatusError
	if errors.As(err, &status) {
		// 408, 429 and 5xx are a server in trouble; any other answer is its
		// word on the file.
		return status.Code == http.StatusRequestTimeout || status.Code == http.StatusTooManyRequests || status.Code >= 500
	}
	return true
}

// imageArchiveResumeKey names the bytes at url: the address together with
// the validators the server gives for the file now. A partial file started
// under another key is not continued, so an archive replaced on the server
// between two attempts is fetched from its first byte. A server that gives
// no validator, or does not answer HEAD, is trusted by address and size.
func imageArchiveResumeKey(ctx context.Context, client *http.Client, url string) string {
	headCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(headCtx, http.MethodHead, url, nil)
	if err != nil {
		return url
	}
	resp, err := client.Do(req)
	if err != nil {
		return url
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return url
	}
	etag, modified := resp.Header.Get("ETag"), resp.Header.Get("Last-Modified")
	if etag == "" && modified == "" {
		return url
	}
	return url + "\n" + etag + "\n" + modified
}

// sweepStaleImageArchives removes what failed downloads left in dir and
// nobody continued within imageArchivePartialMaxAge. keep is the archive the
// transfer about to start writes; its files are that transfer's to judge.
func sweepStaleImageArchives(dir, keep string, now time.Time) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		if entry.IsDir() || (keep != "" && strings.HasPrefix(path, keep)) {
			continue
		}
		info, err := entry.Info()
		if err == nil && now.Sub(info.ModTime()) > imageArchivePartialMaxAge {
			_ = os.Remove(path)
		}
	}
}

// touchArchive marks the files a download left at archive as in use now.
func touchArchive(archive string, now time.Time) {
	matches, _ := filepath.Glob(archive + "*")
	for _, path := range matches {
		_ = os.Chtimes(path, now, now)
	}
}

// sweepArchives removes the partial files nobody continued, once when the
// agent starts and then at every tick, for the life of ctx. A transfer sweeps
// too when it starts, but a node may never see another transfer.
func (i *nodeImages) sweepArchives(ctx context.Context, tick <-chan time.Time) {
	for {
		for _, dir := range i.imageArchiveDirs() {
			sweepStaleImageArchives(dir, "", time.Now())
		}
		select {
		case <-ctx.Done():
			return
		case <-tick:
		}
	}
}

// runArchiveSweep runs sweepArchives daily.
func (i *nodeImages) runArchiveSweep(ctx context.Context) {
	ticker := time.NewTicker(imageArchiveSweepInterval)
	defer ticker.Stop()
	i.sweepArchives(ctx, ticker.C)
}

// imageArchiveDirs are the directories a transfer may stage an archive in,
// the preferred one first; none of them need exist.
func (i *nodeImages) imageArchiveDirs() []string {
	var dirs []string
	for _, root := range []string{i.imageStoreRoot(), filepath.Join(i.deps.stateDir(), "images")} {
		dir := filepath.Join(root, imageArchiveDirName)
		if root != "" && !slices.Contains(dirs, dir) {
			dirs = append(dirs, dir)
		}
	}
	return dirs
}

// imageArchiveFileName names the staged archive after the transfer it belongs
// to, so two concurrent transfers of the same image cannot collide and a
// restarted agent leaves a file the background cleanup can recognise.
func imageArchiveFileName(p proto.ImageLoadURLParams) string {
	name := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '.', r == '_':
			return r
		default:
			return '_'
		}
	}, p.CanonicalRef)
	if name == "" {
		name = "image"
	}
	return name
}

// removeArchive deletes the staged archive and the downloader's resume
// sidecars: after a load, whatever its outcome, and after a download the
// operator cancelled. Leaving a multi-gigabyte tar behind would be a slow
// disk leak.
func removeArchive(path string) {
	for _, name := range []string{path, path + ".part", path + ".part.state"} {
		_ = os.Remove(name)
	}
}

// imageArchiveDir returns the directory staged archives are written to. It
// prefers the runtime's own image store so the admission check and the load
// see one filesystem, and falls back to the agent state directory when that
// store is not writable by this agent.
func (i *nodeImages) imageArchiveDir() (string, error) {
	var firstErr error
	for _, dir := range i.imageArchiveDirs() {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		return dir, nil
	}
	if firstErr == nil {
		firstErr = errors.New("no writable image archive directory")
	}
	return "", firstErr
}

// imageStoreRoot is where this node's runtime keeps its unpacked layers. A
// stand-in driver answers for itself: the name it reports is another
// runtime's, and that runtime's store is not its own.
func (i *nodeImages) imageStoreRoot() string {
	if standIn, ok := i.deps.driver().(runtime.ImageStoreRooter); ok {
		return standIn.ImageStoreRoot()
	}
	return runtimeImageStoreRoot(i.driverName(), i.deps.modelsRoot())
}

// runtimeImageStoreRoot is where each runtime keeps its unpacked layers.
func runtimeImageStoreRoot(driver, modelsDir string) string {
	switch driver {
	case "udocker":
		return filepath.Join(filepath.Dir(modelsDir), "udocker")
	case "nerdctl":
		return "/var/lib/containerd"
	case "docker":
		return "/var/lib/docker"
	default:
		return ""
	}
}

// checkImageArchiveSpace refuses a download the node cannot hold. A zero or
// negative size means the server could not learn the archive's size, in which
// case there is nothing to check and the download proceeds. heldBytes is the
// disk a partial file of this archive already occupies: it is in the
// requirement and no longer in what is available, so it is taken off.
func checkImageArchiveSpace(dir string, sizeBytes, heldBytes int64) error {
	if sizeBytes <= 0 {
		return nil
	}
	required := sizeBytes/imageArchiveSpaceDenominator*imageArchiveSpaceNumerator + imageArchiveSafetyMargin
	if required < sizeBytes {
		return fmt.Errorf("image archive size %d is out of range", sizeBytes)
	}
	if heldBytes > 0 && heldBytes <= sizeBytes {
		required -= heldBytes
	}
	usage := statManagedPath("image", dir)
	if usage.AvailableBytes <= 0 {
		return fmt.Errorf("insufficient disk space at %s: available=%d required=%d", dir, usage.AvailableBytes, required)
	}
	if usage.AvailableBytes < required {
		return fmt.Errorf("insufficient disk space at %s: available=%d required=%d (archive=%d expansion_and_margin=%d)", dir, usage.AvailableBytes, required, sizeBytes, required-sizeBytes)
	}
	return nil
}

// imageArchiveClient bounds the redirect chain on the client the downloader
// will use. base may be nil, which is the downloader's "use your default"
// signal; a bounded copy is still returned so the bound always applies.
func imageArchiveClient(base *http.Client) *http.Client {
	client := &http.Client{}
	if base != nil {
		client = &http.Client{Timeout: base.Timeout, Transport: base.Transport, Jar: base.Jar}
	}
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= imageArchiveRedirects {
			return fmt.Errorf("stopped after %d redirects", imageArchiveRedirects)
		}
		return checkArchiveURL(req.URL.String())
	}
	return client
}

func archiveURLHost(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return "the archive url"
	}
	return u.Host
}
