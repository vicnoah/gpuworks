//go:build linux && dqlite

package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"gpuworks.ai/gpuworks/internal/benchrun"
	"gpuworks.ai/gpuworks/internal/server/inferencecatalog/packages"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// MaterialFile is a local source. Its digest describes bytes on this member;
// listing it does not prove that another member has received those bytes.
type MaterialFile struct {
	Class  MaterialClass
	Path   string
	SHA256 string
	// ScanSize and ScanModTime are what the scan saw when it hashed the
	// file. They are diagnostics only: when the bytes copied later no
	// longer match SHA256, they show whether the file changed in between.
	ScanSize    int64
	ScanModTime time.Time
}

type MaterialInventory struct {
	Classes []MaterialClass
	Files   []MaterialFile
	// Pending lists the data-directory-relative paths of references this
	// member has not received yet. No published manifest of this member
	// covers them; whether another member's publication does is the
	// readiness proof's question, not the scan's (ADR 0095).
	Pending []string
	// UnmanagedTokenizerRuns lists the server-origin benchmark runs whose
	// tokenizer names a file that is not shaped like one a server keeps: bad
	// data the create endpoint now refuses. They are not material and not a
	// verdict, only reported (ADR 0095, addendum of 2026-12-05).
	UnmanagedTokenizerRuns []uint
}

// CheckCoverage rejects a transfer or archive plan that omitted a required
// class. Empty classes must still be explicitly covered, since a later write
// can add a reference without changing the transfer implementation.
func (i MaterialInventory) CheckCoverage(covered []MaterialClass) error {
	known := make(map[MaterialClass]bool, len(requiredMaterialClasses))
	for _, class := range requiredMaterialClasses {
		known[class] = true
	}
	seen := make(map[MaterialClass]bool, len(covered))
	for _, class := range covered {
		if !known[class] || seen[class] {
			return fmt.Errorf("invalid material coverage class %q", class)
		}
		seen[class] = true
	}
	for _, class := range i.Classes {
		if !known[class] || !seen[class] {
			return fmt.Errorf("required material class %q is not covered", class)
		}
	}
	for _, class := range requiredMaterialClasses {
		if !seen[class] {
			return fmt.Errorf("required material class %q is not covered", class)
		}
	}
	return nil
}

// materialsMissingError is an inventory that found required material (a file
// the database names, or the member's own master key and identity) with
// nothing at its path. It names every one, with its data-directory-relative
// path, so whoever repairs the member sees them all at once.
type materialsMissingError struct {
	files []MaterialFile
}

// materialsMissingNamed bounds how many missing files an error names; the
// count is always complete.
const materialsMissingNamed = 20

func (e *materialsMissingError) Error() string {
	names := make([]string, 0, min(len(e.files), materialsMissingNamed))
	for _, file := range e.files[:min(len(e.files), materialsMissingNamed)] {
		names = append(names, string(file.Class)+" "+file.Path)
	}
	more := ""
	if len(e.files) > materialsMissingNamed {
		more = fmt.Sprintf(" and %d more", len(e.files)-materialsMissingNamed)
	}
	return fmt.Sprintf("%d required material files are missing: %s%s", len(e.files), strings.Join(names, ", "), more)
}

// Unwrap keeps a missing file an os.ErrNotExist, as a single one was before
// the scan named them all.
func (e *materialsMissingError) Unwrap() error { return os.ErrNotExist }

// paths lists the missing files' data-directory-relative paths.
func (e *materialsMissingError) paths() []string {
	paths := make([]string, 0, len(e.files))
	for _, file := range e.files {
		paths = append(paths, file.Path)
	}
	return paths
}

// named is the first materialsMissingNamed paths, with how many it leaves out.
func (e *materialsMissingError) named() (string, int) {
	paths := e.paths()
	shown := paths[:min(len(paths), materialsMissingNamed)]
	return strings.Join(shown, ", "), len(paths) - len(shown)
}

// InspectRequiredMaterials reads database references and the managed data
// directory. Missing or unreadable referenced bytes fail the entire scan;
// callers must not treat a partial result as a replication or backup plan.
// Referenced files that are absent do not stop the scan: it reads on and
// fails with all of them (materialsMissingError).
func InspectRequiredMaterials(ctx context.Context, dataDir string, st *store.Store) (MaterialInventory, error) {
	return inspectRequiredMaterials(ctx, dataDir, "", st)
}

// inspectRequiredMaterials is InspectRequiredMaterials over files that a
// member will serve from served once dataDir takes that name, as a restore
// stages them: a reference by full path below served is read at the same
// place below dataDir. An empty served is dataDir itself.
func inspectRequiredMaterials(ctx context.Context, dataDir, served string, st *store.Store) (MaterialInventory, error) {
	if st == nil || dataDir == "" {
		return MaterialInventory{}, errors.New("material inventory requires a store and data directory")
	}
	root, err := filepath.EvalSymlinks(dataDir)
	if err != nil {
		return MaterialInventory{}, err
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return MaterialInventory{}, err
	}
	reference := func(ref string) string { return ref }
	if served != "" {
		reference = func(ref string) string {
			if !filepath.IsAbs(ref) {
				return ref
			}
			rel, err := filepath.Rel(served, filepath.Clean(ref))
			if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return ref
			}
			return filepath.Join(root, rel)
		}
	}
	result := MaterialInventory{Classes: append([]MaterialClass(nil), requiredMaterialClasses...)}
	var missing []MaterialFile
	absent := func(class MaterialClass, path string) {
		if rel, err := filepath.Rel(root, path); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			path = filepath.ToSlash(rel)
		}
		missing = append(missing, MaterialFile{Class: class, Path: path})
	}
	// contained is containedMaterialPath that records a reference with
	// nothing at its path as absent and answers no path for it.
	contained := func(class MaterialClass, dir, ref string) (string, error) {
		path, err := containedMaterialPath(dir, ref)
		if !errors.Is(err, os.ErrNotExist) {
			return path, err
		}
		lexical, lexicalErr := lexicalMaterialPath(dir, ref)
		if lexicalErr != nil {
			return "", lexicalErr
		}
		// A dangling link, at the path or above it, is not an absence.
		if _, err := os.Lstat(lexical); !errors.Is(err, os.ErrNotExist) {
			return "", errors.New("material reference traverses a symbolic link")
		}
		if parent, err := filepath.EvalSymlinks(filepath.Dir(lexical)); err == nil && parent != filepath.Dir(lexical) {
			return "", errors.New("material reference traverses a symbolic link")
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		absent(class, lexical)
		return "", nil
	}
	add := func(class MaterialClass, path string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			absent(class, path)
			return nil
		}
		if err != nil {
			return fmt.Errorf("%s material is unavailable: %w", class, err)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s material is not a regular file", class)
		}
		digest, err := hashMaterialFile(ctx, path)
		if err != nil {
			return fmt.Errorf("read %s material: %w", class, err)
		}
		result.Files = append(result.Files, MaterialFile{Class: class, Path: path, SHA256: digest, ScanSize: info.Size(), ScanModTime: info.ModTime()})
		return nil
	}
	addTree := func(class MaterialClass, path string) error {
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("%s material root is not a directory", class)
		}
		return filepath.WalkDir(path, func(file string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.IsDir() {
				return nil
			}
			if class == MaterialMemberIdentity && (strings.HasSuffix(entry.Name(), ".lock") || entry.Name() == ".pending") {
				return nil
			}
			// The policy writer's temporary bytes are not published identity.
			if class == MaterialMemberIdentity && filepath.Dir(file) == filepath.Join(root, "gpuworks.db.dqlite", ".transport") && strings.HasPrefix(entry.Name(), ".transport-policy-") {
				return nil
			}
			return add(class, file)
		})
	}
	if err := add(MaterialMasterSecret, filepath.Join(root, "master.key")); err != nil {
		return MaterialInventory{}, err
	}
	// The seed and joined member use different identity layouts. Both are
	// necessary when present; a cluster identity with neither is incomplete.
	identityRoots := []string{filepath.Join(root, enrollmentDirectory), filepath.Join(root, "gpuworks.db.join", "materials"), filepath.Join(root, "gpuworks.db.dqlite", ".transport")}
	identityPresent := false
	for _, path := range identityRoots {
		if _, err := os.Lstat(path); err == nil {
			identityPresent = true
		} else if !errors.Is(err, os.ErrNotExist) {
			return MaterialInventory{}, err
		}
		if err := addTree(MaterialMemberIdentity, path); err != nil {
			return MaterialInventory{}, err
		}
	}
	for _, name := range []string{"member.key", "config.json", "materials.commit"} {
		path := filepath.Join(root, "gpuworks.db.join", name)
		if _, err := os.Lstat(path); err == nil {
			identityPresent = true
			if err := add(MaterialMemberIdentity, path); err != nil {
				return MaterialInventory{}, err
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return MaterialInventory{}, err
		}
	}
	if _, err := st.ClusterIdentity(ctx); err == nil && !identityPresent {
		return MaterialInventory{}, errors.New("cluster identity has no local identity materials")
	} else if err != nil && !errors.Is(err, store.ErrClusterNotInitialized) {
		return MaterialInventory{}, err
	}
	if err := ctx.Err(); err != nil {
		return MaterialInventory{}, err
	}
	digests, err := st.CompleteCatalogPackageReferences(ctx)
	if err != nil {
		return MaterialInventory{}, err
	}
	packageRoot := filepath.Join(root, "catalog-packages")
	var cache *packages.Store
	if len(digests) != 0 {
		info, err := os.Lstat(packageRoot)
		switch {
		case errors.Is(err, os.ErrNotExist):
			for _, digest := range digests {
				absent(MaterialCatalogPackage, filepath.Join(packageRoot, digest))
			}
			digests = nil
		case err != nil || !info.IsDir():
			return MaterialInventory{}, errors.New("referenced catalog package root is unavailable")
		default:
			cache, err = packages.New(packageRoot)
			if err != nil {
				return MaterialInventory{}, err
			}
		}
	}
	for _, digest := range digests {
		packageDir := filepath.Join(packageRoot, digest)
		if _, err := os.Lstat(packageDir); errors.Is(err, os.ErrNotExist) {
			absent(MaterialCatalogPackage, packageDir)
			continue
		}
		if _, err := cache.LoadContext(ctx, digest); err != nil {
			return MaterialInventory{}, fmt.Errorf("catalog package %s is unavailable: %w", digest, err)
		}
		if err := addTree(MaterialCatalogPackage, packageDir); err != nil {
			return MaterialInventory{}, err
		}
		// Runtime assets live inside package digests, but are a separate
		// consumer contract: an archive or receiver cannot silently drop them.
		if err := filepath.WalkDir(packageDir, func(path string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil || entry.IsDir() {
				return walkErr
			}
			rel, err := filepath.Rel(packageDir, path)
			if err != nil {
				return err
			}
			if strings.Contains(filepath.ToSlash(rel), "/assets/") {
				return add(MaterialRuntimeAsset, path)
			}
			return nil
		}); err != nil {
			return MaterialInventory{}, err
		}
	}
	images, err := st.OfflineImageBlobRows(ctx)
	if err != nil {
		return MaterialInventory{}, err
	}
	seenImages := make(map[string]MaterialFile, len(images))
	for _, image := range images {
		path, err := contained(MaterialOfflineImage, filepath.Join(root, "images"), reference(image.OfflineBlobPath))
		if err != nil {
			return MaterialInventory{}, fmt.Errorf("%s material: %w", MaterialOfflineImage, err)
		}
		if !validMaterialDigest(image.OfflineBlobSHA256) || image.OfflineBlobBytes <= 0 {
			return MaterialInventory{}, errors.New("offline image material has no valid catalog digest and size")
		}
		if path == "" {
			continue
		}
		file, exists := seenImages[path]
		if !exists {
			listed := len(result.Files)
			if err := add(MaterialOfflineImage, path); err != nil {
				return MaterialInventory{}, err
			}
			if len(result.Files) == listed {
				continue // removed since it was resolved; recorded as absent
			}
			file = result.Files[len(result.Files)-1]
			seenImages[path] = file
		}
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || info.Size() != image.OfflineBlobBytes || file.SHA256 != image.OfflineBlobSHA256 {
			return MaterialInventory{}, errors.New("offline image material differs from the current catalog record")
		}
	}
	runs, err := st.BenchmarkTokenizerRows(ctx)
	if err != nil {
		return MaterialInventory{}, err
	}
	artifactRoot := filepath.Join(root, "benchmark-artifacts")
	for _, run := range runs {
		// Only a server-origin reference shaped like a tokenizer a server
		// keeps is material. The engine, a repository, whatever a node reads
		// and a path no server wrote are not: what follows from the replicated
		// row alone is the same on every member, so it is no verdict on one
		// (ADR 0095, addendum of 2026-12-05). A managed reference keeps every
		// check.
		file, named := benchrun.TokenizerFileRef(run.TokenizerRef)
		if !named {
			continue
		}
		if !benchrun.ManagedTokenizerRef(file, run.LoadOrigin) {
			if benchrun.ServerReadsTokenizer(run.LoadOrigin) {
				result.UnmanagedTokenizerRuns = append(result.UnmanagedTokenizerRuns, run.ID)
			}
			continue
		}
		ref := reference(file)
		if name, ok := benchrun.ArtifactTokenizerName(file); ok {
			ref = name
		}
		path, err := contained(MaterialBenchmarkInput, artifactRoot, ref)
		if err != nil {
			return MaterialInventory{}, fmt.Errorf("%s material: %w", MaterialBenchmarkInput, err)
		}
		if path == "" {
			continue
		}
		if err := add(MaterialBenchmarkInput, path); err != nil {
			return MaterialInventory{}, err
		}
	}
	// Upload returns a path before any benchmark run references it. Preserve
	// these accepted inputs as well; duplicate paths are removed below.
	if entries, err := os.ReadDir(artifactRoot); err == nil {
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), "tokenizer-") && strings.HasSuffix(entry.Name(), ".json") {
				if err := add(MaterialBenchmarkInput, filepath.Join(artifactRoot, entry.Name())); err != nil {
					return MaterialInventory{}, err
				}
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return MaterialInventory{}, err
	}
	points, err := st.BenchmarkDetailRows(ctx)
	if err != nil {
		return MaterialInventory{}, err
	}
	for _, point := range points {
		// A detail file reaches the other members after its reference does,
		// like a logo: absent here, it is pending replication (ADR 0095
		// decision 13).
		detail := reference(point.DetailPath)
		pending, err := pendingMaterialReference(root, artifactRoot, detail)
		if err != nil {
			return MaterialInventory{}, fmt.Errorf("%s material: %w", MaterialBenchmarkDetail, err)
		}
		if pending != "" {
			result.Pending = append(result.Pending, pending)
			continue
		}
		path, err := containedMaterialPath(artifactRoot, detail)
		if err != nil {
			return MaterialInventory{}, fmt.Errorf("%s material: %w", MaterialBenchmarkDetail, err)
		}
		if err := add(MaterialBenchmarkDetail, path); err != nil {
			return MaterialInventory{}, err
		}
	}
	models, err := st.ModelLogoRows(ctx)
	if err != nil {
		return MaterialInventory{}, err
	}
	for _, model := range models {
		logo := reference(model.LogoPath)
		pending, err := pendingMaterialReference(root, filepath.Join(root, "model-logos"), logo)
		if err != nil {
			return MaterialInventory{}, fmt.Errorf("%s material: %w", MaterialModelLogo, err)
		}
		if pending != "" {
			result.Pending = append(result.Pending, pending)
			continue
		}
		path, err := containedMaterialPath(filepath.Join(root, "model-logos"), logo)
		if err != nil {
			return MaterialInventory{}, fmt.Errorf("%s material: %w", MaterialModelLogo, err)
		}
		if err := add(MaterialModelLogo, path); err != nil {
			return MaterialInventory{}, err
		}
	}
	// No row names the SSH host pins, so their absence is not a missing
	// reference: a member without the file trusts on first use again (and
	// pins are not checked while host-key verification is off). A cluster
	// backup's manifest records that the file was there; a restore requires
	// every entry its manifest lists.
	if _, err := os.Lstat(filepath.Join(root, "ssh-hostkeys.json")); err == nil {
		if err := add(MaterialSSHHostKeys, filepath.Join(root, "ssh-hostkeys.json")); err != nil {
			return MaterialInventory{}, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return MaterialInventory{}, err
	}
	if err := addTree(MaterialAgentOverride, filepath.Join(root, "dl")); err != nil {
		return MaterialInventory{}, err
	}
	if len(missing) != 0 {
		sort.Slice(missing, func(a, b int) bool { return missing[a].Path < missing[b].Path })
		missing = slices.CompactFunc(missing, func(a, b MaterialFile) bool { return a.Path == b.Path })
		return MaterialInventory{}, &materialsMissingError{files: missing}
	}
	sort.Slice(result.Files, func(a, b int) bool {
		if result.Files[a].Class != result.Files[b].Class {
			return result.Files[a].Class < result.Files[b].Class
		}
		return result.Files[a].Path < result.Files[b].Path
	})
	files := result.Files[:0]
	for _, file := range result.Files {
		if len(files) == 0 || files[len(files)-1].Class != file.Class || files[len(files)-1].Path != file.Path {
			files = append(files, file)
		}
	}
	result.Files = files
	slices.Sort(result.Pending)
	result.Pending = slices.Compact(result.Pending)
	return result, nil
}

func hashMaterialFile(ctx context.Context, path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	return hashMaterialReader(ctx, file)
}

func hashMaterialReader(ctx context.Context, reader io.Reader) (string, error) {
	hash := sha256.New()
	buffer := make([]byte, 128<<10)
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n, err := reader.Read(buffer)
		if n > 0 {
			_, _ = hash.Write(buffer[:n])
		}
		if errors.Is(err, io.EOF) {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			return hex.EncodeToString(hash.Sum(nil)), nil
		}
		if err != nil {
			return "", err
		}
	}
}

// pendingMaterialReference answers the data-directory-relative path of a
// reference with nothing at all at its path: the replicated database already
// names bytes that no publication has brought to this member yet (ADR 0095).
// Anything present, a dangling link included, is left to the full checks, and
// a reference that escapes its directory is still an error.
func pendingMaterialReference(dataRoot, root, ref string) (string, error) {
	path, err := lexicalMaterialPath(root, ref)
	if err != nil {
		return "", err
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	// A missing component below a linked directory is not a plain absence.
	parent, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err == nil && parent != filepath.Dir(path) {
		return "", errors.New("material reference traverses a symbolic link")
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	rel, err := filepath.Rel(dataRoot, path)
	if err != nil {
		return "", err
	}
	return filepath.ToSlash(rel), nil
}

func lexicalMaterialPath(root, ref string) (string, error) {
	if ref == "" {
		return "", errors.New("empty material reference")
	}
	path := ref
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, path)
	}
	path = filepath.Clean(path)
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errors.New("material reference escapes its managed directory")
	}
	return path, nil
}

func containedMaterialPath(root, ref string) (string, error) {
	path, err := lexicalMaterialPath(root, ref)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	if resolved != path {
		return "", errors.New("material reference traverses a symbolic link")
	}
	return path, nil
}
