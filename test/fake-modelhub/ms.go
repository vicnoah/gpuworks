package main

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"path"
	"strconv"
	"strings"
)

// The ModelScope side: the model record, the file listing, the API file
// download and the resolve download, answered in ModelScope's envelope
// ({"Code","Message","RequestId","Success"}, Code 200 on success) with the
// error codes it gives (recorded in internal/server/modelmeta/answer_test.go).

// msDefaultBranch is the branch ModelScope repositories are created with.
const msDefaultBranch = "master"

func requestID() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func msError(w http.ResponseWriter, status, code int, message string) {
	writeJSON(w, status, map[string]any{"Code": code, "Message": message, "RequestId": requestID(), "Success": false})
}

func msOK(w http.ResponseWriter, data any) {
	writeJSON(w, http.StatusOK, map[string]any{"Code": 200, "Data": data, "Message": "success", "RequestId": requestID(), "Success": true})
}

// msRevision accepts what ModelScope resolves: the default branch, the full
// commit id or its abbreviation. lenient adds the conventional "main", which
// the resolve endpoint tolerates and the listing does not.
func msRevision(repo *repository, revision string, lenient bool) bool {
	switch {
	case revision == msDefaultBranch || revision == repo.Commit:
		return true
	case lenient && revision == "main":
		return true
	}
	return len(revision) >= 7 && strings.HasPrefix(repo.Commit, revision)
}

func (h *hub) modelScopeAPI(w http.ResponseWriter, r *http.Request, rest []string) {
	if len(rest) < 2 {
		msError(w, http.StatusNotFound, 10010205001, "获取模型信息失败，信息：record not found")
		return
	}
	repo, ok := h.repos[rest[0]+"/"+rest[1]]
	if !ok {
		msError(w, http.StatusNotFound, 10010205001, "获取模型信息失败，信息：record not found")
		return
	}
	switch {
	case len(rest) == 2:
		msOK(w, msRecord(repo))
	case len(rest) == 4 && rest[2] == "repo" && rest[3] == "files":
		h.msFiles(w, r, repo)
	case len(rest) == 3 && rest[2] == "repo":
		query := r.URL.Query()
		revision := query.Get("Revision")
		file, found := repo.byPath[strings.TrimPrefix(query.Get("FilePath"), "/")]
		if !found || (revision != "" && !msRevision(repo, revision, true)) {
			msError(w, http.StatusNotFound, 10990101007, "获取模型文件失败，文件内容为空")
			return
		}
		h.serveFile(w, r, file, file.SHA256)
	default:
		msError(w, http.StatusNotFound, 10010205001, "获取模型信息失败，信息：record not found")
	}
}

// msRecord is the model record of /api/v1/models/<repo>. The repository has
// no avatar, so the platform shows no logo for it.
func msRecord(repo *repository) map[string]any {
	org, name, _ := strings.Cut(repo.ID, "/")
	return map[string]any{
		"Id": 0, "Name": name, "Path": org, "ChineseName": "", "Avatar": "", "Organization": nil,
		"CreatedTime": repo.Created.Unix(), "LastUpdatedTime": repo.Modified.Unix(),
		"Revision": msDefaultBranch, "Tags": []string{}, "Private": false,
	}
}

// msFiles lists the repository: the top level, or with Recursive=true every
// file and directory, optionally under Root.
func (h *hub) msFiles(w http.ResponseWriter, r *http.Request, repo *repository) {
	query := r.URL.Query()
	recursive := false
	if raw := query.Get("Recursive"); raw != "" {
		parsed, err := strconv.ParseBool(raw)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"Code": 10010202002, "Message": "参数错误，信息：" + err.Error(), "RequestId": requestID(), "Success": false})
			return
		}
		recursive = parsed
	}
	if revision, given := query["Revision"]; given && (len(revision) != 1 || !msRevision(repo, revision[0], false)) {
		msError(w, http.StatusNotFound, 10990101004, "获取模型目录树失败，信息：unihub GET /repos/models/"+repo.ID+"/tree: http=404 code=404")
		return
	}
	root := strings.Trim(query.Get("Root"), "/")
	prefix := ""
	if root != "" {
		prefix = root + "/"
	}
	committed := repo.Modified.Unix()
	files := []map[string]any{}
	for _, d := range repo.dirs() {
		rel, ok := strings.CutPrefix(d, prefix)
		if ok && (recursive || !strings.Contains(rel, "/")) {
			files = append(files, map[string]any{"Name": path.Base(d), "Path": d, "Type": "tree", "Size": 0,
				"Revision": repo.Commit, "CommittedDate": committed, "IsLFS": false, "Sha256": "", "Mode": "040000"})
		}
	}
	for _, f := range repo.Files {
		rel, ok := strings.CutPrefix(f.Path, prefix)
		if !ok || (!recursive && strings.Contains(rel, "/")) {
			continue
		}
		files = append(files, map[string]any{"Name": path.Base(f.Path), "Path": f.Path, "Type": "blob", "Size": f.Size,
			"Revision": repo.Commit, "CommittedDate": committed, "IsLFS": f.LFS, "Sha256": f.SHA256, "Mode": "100644"})
	}
	msOK(w, map[string]any{
		"Files": files,
		"LatestCommitter": map[string]any{
			"Id": repo.Commit, "ShortId": repo.shortID(), "CommittedDate": committed, "AuthoredDate": committed,
			"AuthorName": repo.author(), "CommitterName": repo.author(), "Message": "upload", "Title": "upload",
		},
	})
}

// modelScopeResolve downloads one file by revision.
func (h *hub) modelScopeResolve(w http.ResponseWriter, r *http.Request, id, revision string, fileSegs []string) {
	repo, ok := h.repos[id]
	var file *repoFile
	if ok && msRevision(repo, revision, true) {
		file = repo.byPath[strings.Join(fileSegs, "/")]
	}
	if file == nil {
		msError(w, http.StatusNotFound, 10990101007, "获取模型文件失败，文件内容为空")
		return
	}
	h.serveFile(w, r, file, file.SHA256)
}
