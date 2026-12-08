package api

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ModelLogoTemporaryPrefix names the writer's temporary files in the logo
// directory. A crash can leave one behind; no model refers to it.
const ModelLogoTemporaryPrefix = ".logo-"

// IsModelLogoTemporary reports a name the writer gives its temporary files:
// the prefix and the digits os.CreateTemp appends.
func IsModelLogoTemporary(name string) bool {
	suffix, ok := strings.CutPrefix(name, ModelLogoTemporaryPrefix)
	return ok && suffix != "" && strings.Trim(suffix, "0123456789") == ""
}

// RemoveStrayModelLogoTemporaries removes the temporary files a crashed writer
// left in dir. Run it before any writer starts; it removes regular files with
// a temporary name only.
func RemoveStrayModelLogoTemporaries(dir string) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, entry := range entries {
		if entry.Type().IsRegular() && IsModelLogoTemporary(entry.Name()) {
			if err := os.Remove(filepath.Join(dir, entry.Name())); err != nil && !errors.Is(err, os.ErrNotExist) {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// storeModelLogo makes logo bytes durable under their content digest before a
// model row may reference the returned name. A referenced name therefore never
// gets other bytes: a control-plane cluster treats it as immutable published
// material once a member has published it (ADR 0095).
func storeModelLogo(dir string, body []byte, ext string) (string, error) {
	name := fmt.Sprintf("%x%s", sha256.Sum256(body), ext)
	final := filepath.Join(dir, name)
	if existing, err := os.ReadFile(final); err == nil && bytes.Equal(existing, body) {
		return name, nil
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	temporary, err := os.CreateTemp(dir, ModelLogoTemporaryPrefix+"*")
	if err != nil {
		return "", err
	}
	defer os.Remove(temporary.Name())
	if _, err := temporary.Write(body); err != nil {
		_ = temporary.Close()
		return "", err
	}
	if err := temporary.Chmod(0o644); err != nil {
		_ = temporary.Close()
		return "", err
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return "", err
	}
	if err := temporary.Close(); err != nil {
		return "", err
	}
	// Publish without replacing: a concurrent writer of the same bytes may
	// have linked the name first. Only other bytes at the name are replaced.
	// If that name was already published, replacing them changes published
	// material, and the cluster members close on it by design (ADR 0095,
	// decision 3); a name holding the wrong bytes is broken either way.
	if err := os.Link(temporary.Name(), final); errors.Is(err, os.ErrExist) {
		if existing, readErr := os.ReadFile(final); readErr != nil || !bytes.Equal(existing, body) {
			if err := os.Rename(temporary.Name(), final); err != nil {
				return "", err
			}
		}
	} else if err != nil {
		return "", err
	}
	parent, err := os.Open(dir)
	if err != nil {
		return "", err
	}
	if err := errors.Join(parent.Sync(), parent.Close()); err != nil {
		return "", err
	}
	return name, nil
}
