//go:build linux && dqlite

package app

import (
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"

	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// materialManifestRefusal is one reason the manifest receiver answers 503. Its
// text is the response body.
type materialManifestRefusal string

const (
	manifestNotCurrent            materialManifestRefusal = "material manifest is not current or complete"
	manifestNotReceived           materialManifestRefusal = "material manifest has not been received"
	manifestInterrupted           materialManifestRefusal = "material verification was interrupted"
	manifestReferencesNotPortable materialManifestRefusal = "material consumer references are not portable"
	manifestInstallFailed         materialManifestRefusal = "material consumer paths could not be installed"
	manifestNotInstalled          materialManifestRefusal = "material consumer paths are not installed"
	manifestChangedInstalling     materialManifestRefusal = "material manifest changed during installation"
	manifestChangedInstalled      materialManifestRefusal = "material manifest changed during installed check"
)

// materialManifestRefusalHeader carries the code of every refusal of the
// manifest receiver (ADR 0095 decision 6). The sender reads the code, never
// the body.
const materialManifestRefusalHeader = "X-Gpuworks-Material-Manifest-Refusal"

var materialManifestRefusalCodes = map[materialManifestRefusal]string{
	manifestNotCurrent:            messages.ErrorMaterialManifestNotCurrent,
	manifestInterrupted:           messages.ErrorMaterialManifestInterrupted,
	manifestReferencesNotPortable: messages.ErrorMaterialManifestReferencesNotPortable,
	manifestInstallFailed:         messages.ErrorMaterialManifestInstallFailed,
	manifestNotInstalled:          messages.ErrorMaterialManifestNotInstalled,
	manifestChangedInstalling:     messages.ErrorMaterialManifestChangedDuringCheck,
	manifestChangedInstalled:      messages.ErrorMaterialManifestChangedDuringCheck,
}

// errMaterialNeverReceived marks a check that found no trace of material in
// this member's own index: no row for the manifest, or no row for a file it
// lists and nothing at that file's canonical path. Such a member was skipped
// when its source published (ADR 0095 decision 7). An index row whose bytes
// are gone is a lost copy, never this.
var errMaterialNeverReceived = errors.New("material was never received by this member")

// materialNeverReceived reports whether every cause of err is material this
// member never received.
func materialNeverReceived(err error) bool {
	if every, joined := store.EveryBranch(err, materialNeverReceived); joined {
		return every
	}
	return errors.Is(err, errMaterialNeverReceived)
}

// nothingAtCanonicalPaths reports whether the receiver holds nothing, not
// even a dangling link, at the canonical path of every digest.
func nothingAtCanonicalPaths(receiver *materialReceiver, digests []string) bool {
	for _, digest := range digests {
		if !validMaterialDigest(digest) {
			return false
		}
		if _, err := os.Lstat(filepath.Join(receiver.root, digest[:2], digest)); !errors.Is(err, fs.ErrNotExist) {
			return false
		}
	}
	return len(digests) > 0
}

// refuseMaterialManifest is the only place the manifest receiver answers 503.
// It withdraws a staged receipt and labels the answer when the check stopped
// before it reached a verdict: the request or its progress stream was
// interrupted, or the first read or the final recheck lost its database
// leader. The sender then takes this member as unavailable. Every finding
// about bytes, identity, pointer or membership stays unlabelled and remains a
// verdict.
//
// Every refusal also names its code. A labelled refusal always carries
// MATERIAL_MANIFEST_INTERRUPTED, so label and code never disagree; a manifest
// this member never received is MATERIAL_MANIFEST_NOT_RECEIVED rather than
// MATERIAL_MANIFEST_NOT_CURRENT.
func refuseMaterialManifest(w http.ResponseWriter, reason materialManifestRefusal, cause error) {
	clearMaterialManifestReceipt(w)
	code, body := materialManifestRefusalCodes[reason], string(reason)
	if reason == manifestNotCurrent && cause != nil && materialNeverReceived(cause) {
		code, body = messages.ErrorMaterialManifestNotReceived, string(manifestNotReceived)
	}
	recheck := reason == manifestChangedInstalling || reason == manifestChangedInstalled
	if reason == manifestInterrupted || (recheck && store.ManifestRecheckInterrupted.Unanswered(cause)) ||
		(reason == manifestNotCurrent && store.ManifestReadUnanswered.Unanswered(cause)) {
		w.Header().Set(materialRefusalHeader, materialRefusalInterrupted)
		code = messages.ErrorMaterialManifestInterrupted
	}
	w.Header().Set(materialManifestRefusalHeader, code)
	http.Error(w, body, http.StatusServiceUnavailable)
}
