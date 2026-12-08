package proto

import (
	"errors"
	"path/filepath"
	"strings"
)

// ErrModelSyncTargetOutside is a model sync listen's refusal of a target path
// that does not name something inside the receiver's managed model directory.
var ErrModelSyncTargetOutside = errors.New("model sync target_path must stay inside the managed model directory")

// CleanModelSyncTargetPath is the receiver's rule for a model sync listen's
// target_path: it must be relative and stay below the directory it is
// relative to (ModelSyncListenParams.StorageID's root). It returns the
// cleaned path, or ErrModelSyncTargetOutside for an absolute path, an empty
// one, the directory itself, or one whose ".." escapes it. The receiver
// refuses every listen that breaks it, so the server sends only paths it
// accepts.
func CleanModelSyncTargetPath(path string) (string, error) {
	clean := filepath.Clean(strings.TrimSpace(path))
	if filepath.IsAbs(clean) || clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", ErrModelSyncTargetOutside
	}
	return clean, nil
}
