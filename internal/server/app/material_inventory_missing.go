//go:build linux && dqlite

package app

import (
	"fmt"
	"os"
	"strings"
)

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
