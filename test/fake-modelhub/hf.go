package main

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
)

// The Hugging Face side: the repository record, its revisions, the file
// tree, author avatars and file downloads, with the error answers the Hub
// gives an anonymous client (shapes recorded in
// internal/server/modelmeta/answer_test.go).

const hfTime = "2006-01-02T15:04:05.000Z"

// hfError answers the way the Hub explains an error: the JSON body and the
// X-Error-Code / X-Error-Message headers its clients read.
func hfError(w http.ResponseWriter, status int, code, message string) {
	if code != "" {
		w.Header().Set("X-Error-Code", code)
	}
	w.Header().Set("X-Error-Message", message)
	writeJSON(w, status, map[string]string{"error": message})
}

// hfRepo finds a repository or answers as the Hub does for one it does not
// show: an anonymous client cannot tell a missing repository from a private
// one and gets 401; a logged-in one gets 404.
func (h *hub) hfRepo(w http.ResponseWriter, r *http.Request, id string) *repository {
	auth := r.Header.Get("Authorization")
	if token, _ := strings.CutPrefix(auth, "Bearer "); auth != "" && !h.tokens[token] {
		hfError(w, http.StatusUnauthorized, "", "Invalid credentials in Authorization header")
		return nil
	}
	if repo, ok := h.repos[id]; ok && (!h.private || auth != "") {
		return repo
	}
	if auth == "" {
		hfError(w, http.StatusUnauthorized, "", "Invalid username or password.")
	} else {
		hfError(w, http.StatusNotFound, "RepoNotFound", "Repository not found")
	}
	return nil
}

// hfWhoami answers /api/whoami-v2, where a client checks a token: the
// account behind a token it takes, the Hub's 401 for any other.
func (h *hub) hfWhoami(w http.ResponseWriter, r *http.Request) {
	auth := r.Header.Get("Authorization")
	token, bearer := strings.CutPrefix(auth, "Bearer ")
	switch {
	case auth == "":
		hfError(w, http.StatusUnauthorized, "", "Invalid username or password.")
	case !bearer || !h.tokens[token]:
		hfError(w, http.StatusUnauthorized, "", "Invalid credentials in Authorization header")
	default:
		writeJSON(w, http.StatusOK, map[string]any{
			"type": "user", "id": "000000000000000000000001", "name": "fake-user", "fullname": "Fake User",
			"isPro": false, "orgs": []any{},
			"auth": map[string]any{"type": "access_token", "accessToken": map[string]any{"displayName": "fake-modelhub", "role": "read"}},
		})
	}
}

// hfRevision accepts the default branch and the full commit id.
func hfRevision(w http.ResponseWriter, repo *repository, revision string) bool {
	if revision == "main" || revision == repo.Commit {
		return true
	}
	hfError(w, http.StatusNotFound, "RevisionNotFound", "Invalid rev id: "+revision)
	return false
}

func (h *hub) hfAPI(w http.ResponseWriter, r *http.Request, rest []string) {
	if len(rest) < 2 {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Not Found"})
		return
	}
	repo := h.hfRepo(w, r, rest[0]+"/"+rest[1])
	if repo == nil {
		return
	}
	switch {
	case len(rest) == 2:
		writeJSON(w, http.StatusOK, hfRecord(repo, r.URL.Query().Get("blobs") == "true"))
	case len(rest) == 4 && rest[2] == "revision":
		if hfRevision(w, repo, rest[3]) {
			writeJSON(w, http.StatusOK, hfRecord(repo, r.URL.Query().Get("blobs") == "true"))
		}
	case len(rest) >= 4 && rest[2] == "tree":
		if hfRevision(w, repo, rest[3]) {
			hfTree(w, repo, rest[3], strings.Join(rest[4:], "/"), r.URL.Query().Get("recursive") == "true")
		}
	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Not Found"})
	}
}

// hfRecord is the model record of /api/models/<repo> (and of a revision).
func hfRecord(repo *repository, blobs bool) map[string]any {
	siblings := make([]map[string]any, 0, len(repo.Files))
	for _, f := range repo.Files {
		sibling := map[string]any{"rfilename": f.Path}
		if blobs {
			sibling["blobId"], sibling["size"] = f.BlobID, f.Size
			if f.LFS {
				sibling["lfs"] = map[string]any{"sha256": f.SHA256, "size": f.Size, "pointerSize": f.PointerSize}
			}
		}
		siblings = append(siblings, sibling)
	}
	record := map[string]any{
		"_id": fmt.Sprintf("%08x%016x", repo.Created.Unix(), 0), "id": repo.ID, "modelId": repo.ID,
		"author": repo.author(), "sha": repo.Commit, "private": false, "disabled": false, "gated": false,
		"downloads": 0, "likes": 0, "tags": []string{"transformers", "safetensors"}, "library_name": "transformers",
		"createdAt": repo.Created.Format(hfTime), "lastModified": repo.Modified.Format(hfTime),
		"siblings": siblings, "spaces": []string{},
	}
	if config := repoConfig(repo); config != nil {
		record["config"] = config
	}
	return record
}

// repoConfig is the part of config.json the Hub repeats in the record.
func repoConfig(repo *repository) map[string]any {
	file, ok := repo.byPath["config.json"]
	if !ok {
		return nil
	}
	raw, err := os.ReadFile(file.Disk)
	if err != nil {
		return nil
	}
	var config struct {
		Architectures []string `json:"architectures"`
		ModelType     string   `json:"model_type"`
	}
	if json.Unmarshal(raw, &config) != nil {
		return nil
	}
	return map[string]any{"architectures": config.Architectures, "model_type": config.ModelType}
}

// hfTree lists the tree under dir: its direct entries, or with recursive
// every file and directory below it.
func hfTree(w http.ResponseWriter, repo *repository, revision, dir string, recursive bool) {
	prefix := ""
	if dir != "" {
		prefix = dir + "/"
	}
	under := func(p string) (string, bool) {
		if !strings.HasPrefix(p, prefix) {
			return "", false
		}
		rel := strings.TrimPrefix(p, prefix)
		return rel, recursive || !strings.Contains(rel, "/")
	}
	items := []map[string]any{}
	found := dir == ""
	for _, d := range repo.dirs() {
		if d == dir {
			found = true
		}
		if _, ok := under(d); ok {
			items = append(items, map[string]any{"type": "directory", "oid": dirOID(repo, d), "size": 0, "path": d})
		}
	}
	for _, f := range repo.Files {
		if _, ok := under(f.Path); !ok {
			continue
		}
		found = true
		item := map[string]any{"type": "file", "oid": f.BlobID, "size": f.Size, "path": f.Path}
		if f.LFS {
			item["lfs"] = map[string]any{"oid": f.SHA256, "size": f.Size, "pointerSize": f.PointerSize}
		}
		items = append(items, item)
	}
	if !found {
		hfError(w, http.StatusNotFound, "EntryNotFound", fmt.Sprintf("%s does not exist on %q", dir, revision))
		return
	}
	writeJSON(w, http.StatusOK, items)
}

// dirOID stands in for a tree object id: stable for the repository's commit.
func dirOID(repo *repository, dir string) string {
	sum := sha1.Sum([]byte(repo.Commit + "\x00tree\x00" + dir))
	return hex.EncodeToString(sum[:])
}

// hfAvatar answers like the Hub for an account without an uploaded picture:
// the generated .svg, which gpuworks does not take for a logo.
func (h *hub) hfAvatar(w http.ResponseWriter, name string) {
	writeJSON(w, http.StatusOK, map[string]string{"avatarUrl": "/avatars/" + name + ".svg"})
}

// hfResolve downloads a file. A regular file is answered from the repository;
// an LFS file is redirected to its content-addressed object, as the Hub
// redirects to its CDN, so a client has to follow the redirect with its
// range intact.
func (h *hub) hfResolve(w http.ResponseWriter, r *http.Request, id, revision string, fileSegs []string) {
	repo := h.hfRepo(w, r, id)
	if repo == nil || !hfRevision(w, repo, revision) {
		return
	}
	file, ok := repo.byPath[strings.Join(fileSegs, "/")]
	if !ok {
		hfError(w, http.StatusNotFound, "EntryNotFound", "Entry not found")
		return
	}
	w.Header().Set("X-Repo-Commit", repo.Commit)
	if file.LFS {
		w.Header().Set("X-Linked-Size", itoa(file.Size))
		w.Header().Set("X-Linked-Etag", `"`+file.SHA256+`"`)
		// Relative to the request, so the redirect stays under whatever
		// path the hub is reached at: up from resolve/<rev>/<dirs> and the
		// repository to the root.
		location := strings.Repeat("../", 3+len(fileSegs)) + "lfs-files/" + repo.ID + "/" + file.SHA256
		if h.lfsBase != "" {
			location = h.lfsBase + "/lfs-files/" + repo.ID + "/" + file.SHA256
		}
		h.reachedAt.Store(hostname(r.Host), true)
		body := "Found. Redirecting to " + location
		w.Header().Set("Location", location)
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(http.StatusFound)
		if r.Method != http.MethodHead {
			_, _ = w.Write([]byte(body))
		}
		return
	}
	h.serveFile(w, r, file, file.BlobID)
}

// lfsObject serves an LFS object by its digest, the redirect target above.
// Like a CDN's signed URL it takes no Authorization on a hostname no
// redirect came from (see reachedAt).
func (h *hub) lfsObject(w http.ResponseWriter, r *http.Request, id, digest string) {
	if _, hub := h.reachedAt.Load(hostname(r.Host)); !hub && r.Header.Get("Authorization") != "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Only one auth mechanism allowed"})
		return
	}
	repo, ok := h.repos[id]
	var file *repoFile
	if ok {
		file = repo.bySHA256[digest]
	}
	if file == nil || !file.LFS {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Entry not found"})
		return
	}
	h.serveFile(w, r, file, file.SHA256)
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
