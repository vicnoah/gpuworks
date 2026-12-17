package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// site is one line of scripts/compat-sites.txt: a file and a declaration in
// it that is compatibility code.
type site struct {
	path, name string
	line       int
}

func (s site) key() string { return s.path + " " + s.name }

// parseSites reads the site list. Blank lines and lines starting with "#"
// are comments; every other line is a repository-relative path and a
// declaration name separated by blanks.
func parseSites(name string, data []byte) ([]site, []problem) {
	var sites []site
	var problems []problem
	seen := map[string]int{}
	for i, raw := range strings.Split(string(data), "\n") {
		text := strings.TrimSpace(raw)
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		f := strings.Fields(text)
		if len(f) != 2 {
			problems = append(problems, problem{name, i + 1, text, "write a repository-relative file path and one declaration name (Type.Method for a method)"})
			continue
		}
		s := site{path: filepath.ToSlash(f[0]), name: f[1], line: i + 1}
		if first, dup := seen[s.key()]; dup {
			problems = append(problems, problem{name, i + 1, text, fmt.Sprintf("already listed on line %d", first)})
			continue
		}
		seen[s.key()] = i + 1
		sites = append(sites, s)
	}
	return sites, problems
}

// isShell says whether a file is checked as a shell script: a .sh file, or
// one whose first line runs sh or bash.
func isShell(path string, src []byte) bool {
	if strings.HasSuffix(path, ".sh") {
		return true
	}
	first, _, _ := strings.Cut(string(src), "\n")
	if !strings.HasPrefix(first, "#!") {
		return false
	}
	for _, f := range strings.Fields(strings.TrimPrefix(first, "#!")) {
		switch filepath.Base(f) {
		case "sh", "bash", "dash", "ash":
			return true
		}
	}
	return false
}

// findDecl looks a site's declaration up in the working tree. found is false
// when the file or the declaration is gone.
func findDecl(root string, s site) (markers []marker, found bool, err error) {
	src, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(s.path)))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	switch {
	case strings.HasSuffix(s.path, ".go"):
		g, err := parseGo(s.path, src)
		if err != nil {
			return nil, false, err
		}
		m, ok := g.goDecl(s.name)
		return m, ok, nil
	case isShell(s.path, src):
		m, ok := shellDecl(s.path, src, s.name)
		return m, ok, nil
	}
	return nil, false, fmt.Errorf("%s is neither a Go file nor a shell script", s.path)
}

// checkSites reports every listed declaration that is gone or carries no
// well-formed marker.
func checkSites(root, listName string, sites []site) []problem {
	var problems []problem
	for _, s := range sites {
		markers, found, err := findDecl(root, s)
		switch {
		case err != nil:
			problems = append(problems, problem{listName, s.line, s.key(), err.Error()})
		case !found:
			problems = append(problems, problem{listName, s.line, s.key(), "the declaration no longer exists: remove this line together with the code"})
		default:
			ok := false
			for _, m := range markers {
				ok = ok || m.ok
			}
			if !ok {
				problems = append(problems, problem{s.path, 0, s.name, "listed in " + listName + " but its doc comment has no `compat: until vYY.M` marker"})
			}
		}
	}
	return problems
}
