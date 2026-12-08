package main

import (
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// lfsThreshold is the size from which the Hub stores a file in LFS whatever
// its name (a large tokenizer.json, say).
const lfsThreshold = 10 << 20

// lfsExtensions are the patterns of the .gitattributes the Hub gives a new
// model repository: files with these extensions live in LFS.
var lfsExtensions = map[string]bool{
	".7z": true, ".arrow": true, ".bin": true, ".bz2": true, ".ckpt": true, ".ftz": true,
	".gguf": true, ".gz": true, ".h5": true, ".joblib": true, ".mlmodel": true, ".model": true,
	".msgpack": true, ".npy": true, ".npz": true, ".onnx": true, ".ot": true, ".parquet": true,
	".pb": true, ".pickle": true, ".pkl": true, ".pt": true, ".pth": true, ".rar": true,
	".safetensors": true, ".tar": true, ".tflite": true, ".tgz": true, ".wasm": true,
	".xz": true, ".zip": true, ".zst": true,
}

// repoFile is one file of a repository as both hubs describe it.
type repoFile struct {
	Path    string // slash-separated, relative to the repository root
	Disk    string // where its bytes are
	Size    int64
	ModTime time.Time
	// BlobID is the git blob id the Hub lists as the file's oid: of the
	// file itself, or of its LFS pointer.
	BlobID string
	// SHA256 is the content digest; set for every file (ModelScope lists it
	// for all of them, the Hub names it only for LFS files).
	SHA256      string
	LFS         bool
	PointerSize int
}

// repository is one model repository at its only commit.
type repository struct {
	ID       string // "org/name"
	Commit   string // 40 hex digits
	Created  time.Time
	Modified time.Time
	Files    []*repoFile // sorted by path
	byPath   map[string]*repoFile
	bySHA256 map[string]*repoFile // LFS files, by content digest
}

// author is the namespace of the repository.
func (r *repository) author() string {
	author, _, _ := strings.Cut(r.ID, "/")
	return author
}

// shortID is the abbreviated commit id ModelScope's GitLab names it by.
func (r *repository) shortID() string { return r.Commit[:8] }

// dirs are the directories of the repository, sorted.
func (r *repository) dirs() []string {
	seen := map[string]bool{}
	for _, f := range r.Files {
		for dir := path.Dir(f.Path); dir != "."; dir = path.Dir(dir) {
			seen[dir] = true
		}
	}
	out := make([]string, 0, len(seen))
	for dir := range seen {
		out = append(out, dir)
	}
	sort.Strings(out)
	return out
}

// loadRepositories reads every <root>/<org>/<name> directory as one
// repository. Hidden directories (.git, the .cache a hub client leaves) are
// not part of a repository; hidden files such as .gitattributes are.
func loadRepositories(root string) (map[string]*repository, error) {
	orgs, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	repos := map[string]*repository{}
	for _, org := range orgs {
		orgDir := filepath.Join(root, org.Name())
		if strings.HasPrefix(org.Name(), ".") || !isDir(orgDir, org) {
			continue
		}
		names, err := os.ReadDir(orgDir)
		if err != nil {
			return nil, err
		}
		for _, name := range names {
			dir := filepath.Join(orgDir, name.Name())
			if strings.HasPrefix(name.Name(), ".") || !isDir(dir, name) {
				continue
			}
			// A repository may be a link (to a hub client's cache
			// snapshot, say): walk what it points at.
			if resolved, err := filepath.EvalSymlinks(dir); err == nil {
				dir = resolved
			}
			repo, err := loadRepository(org.Name()+"/"+name.Name(), dir)
			if err != nil {
				return nil, err
			}
			if len(repo.Files) > 0 {
				repos[repo.ID] = repo
			}
		}
	}
	if len(repos) == 0 {
		return nil, fmt.Errorf("no repository under %s: lay one out as <root>/<org>/<name>/ or run the seed command", root)
	}
	return repos, nil
}

// walkRepository adds the files under dir to repo, at paths under prefix.
// Links are followed, as a hub client's cache snapshot links its files (and
// may link directories) into a blob store; seen holds the directories already
// walked, so a link loop ends. A link whose target is missing is an
// incomplete snapshot and refuses the repository: serving it without that
// file would give another commit.
func walkRepository(repo *repository, dir, prefix string, seen map[string]bool) error {
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	if seen[resolved] {
		return nil
	}
	seen[resolved] = true
	// WalkDir does not descend into a root that is a link: walk its target.
	return filepath.WalkDir(resolved, func(p string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if p != resolved && strings.HasPrefix(entry.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(resolved, p)
		if err != nil {
			return err
		}
		rel = path.Join(prefix, filepath.ToSlash(rel))
		mode := entry.Type()
		if mode&fs.ModeSymlink != 0 {
			info, err := os.Stat(p)
			if err != nil {
				return fmt.Errorf("link %s: %w", rel, err)
			}
			mode = info.Mode().Type()
		}
		switch {
		case mode.IsDir():
			if strings.HasPrefix(entry.Name(), ".") {
				return nil
			}
			return walkRepository(repo, p, rel, seen)
		case !mode.IsRegular():
			// Sockets, devices and pipes are not repository files.
			return nil
		}
		file, err := describeFile(rel, p)
		if err != nil {
			return err
		}
		repo.Files = append(repo.Files, file)
		return nil
	})
}

// isDir reports whether a directory entry is a directory, following a link.
func isDir(path string, entry fs.DirEntry) bool {
	if entry.IsDir() {
		return true
	}
	if entry.Type()&fs.ModeSymlink == 0 {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func loadRepository(id, dir string) (*repository, error) {
	repo := &repository{ID: id, byPath: map[string]*repoFile{}, bySHA256: map[string]*repoFile{}}
	if err := walkRepository(repo, dir, "", map[string]bool{}); err != nil {
		return nil, fmt.Errorf("read repository %s: %w", id, err)
	}
	sort.Slice(repo.Files, func(i, j int) bool { return repo.Files[i].Path < repo.Files[j].Path })
	commit := sha1.New()
	for i, f := range repo.Files {
		repo.byPath[f.Path] = f
		if f.LFS {
			repo.bySHA256[f.SHA256] = f
		}
		fmt.Fprintf(commit, "%s %s\n", f.BlobID, f.Path)
		if i == 0 || f.ModTime.Before(repo.Created) {
			repo.Created = f.ModTime
		}
		if f.ModTime.After(repo.Modified) {
			repo.Modified = f.ModTime
		}
	}
	repo.Commit = hex.EncodeToString(commit.Sum(nil))
	return repo, nil
}

// describeFile hashes one file the way the hubs identify it.
func describeFile(rel, disk string) (*repoFile, error) {
	f, err := os.Open(disk)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat() // of the file a link points at
	if err != nil {
		return nil, err
	}
	content := sha256.New()
	blob := sha1.New()
	fmt.Fprintf(blob, "blob %d\x00", info.Size())
	if _, err := io.Copy(io.MultiWriter(content, blob), f); err != nil {
		return nil, err
	}
	file := &repoFile{
		Path: rel, Disk: disk, Size: info.Size(), ModTime: info.ModTime().UTC(),
		SHA256: hex.EncodeToString(content.Sum(nil)), BlobID: hex.EncodeToString(blob.Sum(nil)),
		LFS: info.Size() >= lfsThreshold || lfsExtensions[strings.ToLower(path.Ext(rel))],
	}
	if file.LFS {
		pointer := fmt.Sprintf("version https://git-lfs.github.com/spec/v1\noid sha256:%s\nsize %d\n", file.SHA256, file.Size)
		pointerBlob := sha1.New()
		fmt.Fprintf(pointerBlob, "blob %d\x00%s", len(pointer), pointer)
		file.BlobID, file.PointerSize = hex.EncodeToString(pointerBlob.Sum(nil)), len(pointer)
	}
	return file, nil
}
