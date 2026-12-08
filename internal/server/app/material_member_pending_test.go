//go:build linux && dqlite

package app

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// The wire contract of the manifest receiver's refusals (ADR 0095 decision
// 6): every 503 names its code in this header, literally as here.
const manifestRefusalCodeHeader = "X-Gpuworks-Material-Manifest-Refusal"

func TestManifestRefusalHeaderIsTheWireName(t *testing.T) {
	if materialManifestRefusalHeader != manifestRefusalCodeHeader {
		t.Fatalf("header %q", materialManifestRefusalHeader)
	}
}

// skipManifest makes the fixture's member i+1 one that was skipped while its
// source published: it never received the published manifest, so it has
// neither the manifest's index row nor its bytes. It keeps the files.
func skipManifest(t *testing.T, f *restartMaterialFixture, i int) {
	t.Helper()
	receiver := f.receivers[i]
	if err := f.st.DB().Where("member_id=? AND digest=?", int64(receiver.memberID), f.pointer.Digest).Delete(&store.MaterialReplica{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(receiver.root, f.pointer.Digest[:2], f.pointer.Digest)); err != nil {
		t.Fatal(err)
	}
}

// loseAgentBytes makes the fixture's member i+1 one that lost bytes it had
// received: the index row stays and the canonical copy is gone.
func loseAgentBytes(t *testing.T, f *restartMaterialFixture, i int) {
	t.Helper()
	agent := materialTestDigest([]byte("restart agent bytes"))
	if err := os.Remove(filepath.Join(f.receivers[i].root, agent[:2], agent)); err != nil {
		t.Fatal(err)
	}
}

func recordReceipt(t *testing.T, f *restartMaterialFixture, member uint64) {
	t.Helper()
	receipt := store.MaterialRemoteReceipt{Digest: f.pointer.Digest, MemberID: int64(member), Bytes: f.pointer.Bytes, RecordedAt: time.Now().UTC()}
	if err := f.st.DB().Create(&receipt).Error; err != nil {
		t.Fatal(err)
	}
}

// A member skipped while its source published answers "not received" and
// never acknowledged the manifest: it is pending, handled like an
// unreachable member. The self-check does not succeed, does not close the
// source, and still asks every other member.
//
//	GPUWORKS_DQLITE_BIN=<helper> go test -tags dqlite -run 'TestMaterial.*Pending|TestMaterial.*Closes|TestManifestRefusal' ./internal/server/app/
func TestMaterialSelfCheckTakesASkippedMemberAsPending(t *testing.T) {
	f := newRestartMaterialFixture(t, "")
	skipManifest(t, f, 0)
	_, err := f.check(t.Context())
	if err == nil {
		t.Fatal("a member without the published manifest passed the self-check")
	}
	if materialReplicationFailureInvalidates(err) {
		t.Fatalf("a skipped member closed its source: %v", err)
	}
	if got := f.requests.Load(); got != 2 {
		t.Fatalf("asked %d members, want both", got)
	}
	pending := materialMembersPending(err)
	if len(pending) != 1 || pending[0].member != f.receivers[0].memberID || pending[0].source != f.members[0].ID || pending[0].digest != f.pointer.Digest {
		t.Fatalf("pending members %+v in %v", pending, err)
	}
	if code := materialManifestRefusalCode(err); code != messages.ErrorMaterialManifestNotReceived {
		t.Fatalf("the sender read code %q", code)
	}
}

// The same answer from a member that acknowledged the manifest is a lost
// acknowledged copy: a negative verdict that closes the source.
func TestMaterialSelfCheckClosesWhenAnAcknowledgingMemberLostTheManifest(t *testing.T) {
	f := newRestartMaterialFixture(t, "")
	skipManifest(t, f, 0)
	recordReceipt(t, f, f.receivers[0].memberID)
	_, err := f.check(t.Context())
	if err == nil || !materialReplicationFailureInvalidates(err) {
		t.Fatalf("a member that lost an acknowledged manifest did not close the source: %v", err)
	}
	if pending := materialMembersPending(err); len(pending) != 0 {
		t.Fatalf("an acknowledging member counted as pending: %+v", pending)
	}
}

// A member that still holds the manifest's index row but lost a file's bytes
// is not pending, receipt or not.
func TestMaterialSelfCheckClosesWhenAMemberLostReceivedBytes(t *testing.T) {
	f := newRestartMaterialFixture(t, "")
	loseAgentBytes(t, f, 0)
	_, err := f.check(t.Context())
	if err == nil || !materialReplicationFailureInvalidates(err) {
		t.Fatalf("lost bytes did not close the source: %v", err)
	}
	// The verdict names who refused what, with the code (decision 6).
	var refusal *materialMemberRefusal
	if !errors.As(err, &refusal) || refusal.member != f.receivers[0].memberID || refusal.source != f.members[0].ID ||
		refusal.digest != f.pointer.Digest || refusal.action != materialActionInstalled {
		t.Fatalf("refusal %+v in %v", refusal, err)
	}
	if code := materialManifestRefusalCode(err); code != messages.ErrorMaterialManifestNotCurrent {
		t.Fatalf("code %q in %v", code, err)
	}
}

// An unreachable member no longer hides the verdict of a member after it:
// the self-check asks every member and a verdict wins.
func TestMaterialSelfCheckClosesOnAVerdictAfterAnUnreachableMember(t *testing.T) {
	f := newRestartMaterialFixture(t, "first-interrupted")
	loseAgentBytes(t, f, 1)
	_, err := f.check(t.Context())
	if err == nil || !materialReplicationFailureInvalidates(err) {
		t.Fatalf("the second member's verdict was lost behind the first's interruption: %v", err)
	}
	if got := f.requests.Load(); got != 2 {
		t.Fatalf("asked %d members, want both", got)
	}
}

// With one member pending and the other unreachable, no member confirmed:
// still no verdict, so the source stays open (ADR 0095 decision 7).
func TestMaterialSelfCheckKeepsTheSourceOpenWhenNoMemberConfirms(t *testing.T) {
	f := newRestartMaterialFixture(t, "first-interrupted")
	skipManifest(t, f, 1)
	_, err := f.check(t.Context())
	if err == nil || materialReplicationFailureInvalidates(err) {
		t.Fatalf("pending plus unreachable: %v", err)
	}
	if pending := materialMembersPending(err); len(pending) != 1 || pending[0].member != f.receivers[1].memberID {
		t.Fatalf("pending members %+v in %v", pending, err)
	}
}

// The periodic probe reads a skipped member the same way.
func TestMaterialProbeTakesASkippedMemberAsPending(t *testing.T) {
	f := newRestartMaterialFixture(t, "")
	skipManifest(t, f, 0)
	err := probePublishedMaterialManifest(t.Context(), f.st, f.bundle, f.members[0].ID, f.members[0].KeyFingerprint, f.expected, f.members)
	if err == nil || materialReplicationFailureInvalidates(err) {
		t.Fatalf("probe of a skipped member: %v", err)
	}
	if got := f.requests.Load(); got != 2 {
		t.Fatalf("probed %d members, want both", got)
	}
	f = newRestartMaterialFixture(t, "")
	skipManifest(t, f, 0)
	recordReceipt(t, f, f.receivers[0].memberID)
	err = probePublishedMaterialManifest(t.Context(), f.st, f.bundle, f.members[0].ID, f.members[0].KeyFingerprint, f.expected, f.members)
	if err == nil || !materialReplicationFailureInvalidates(err) {
		t.Fatalf("probe of a member that lost an acknowledged manifest: %v", err)
	}
	var refusal *materialMemberRefusal
	if !errors.As(err, &refusal) || refusal.member != f.receivers[0].memberID || refusal.action != materialActionVerify || refusal.digest != f.pointer.Digest {
		t.Fatalf("refusal %+v in %v", refusal, err)
	}
}

// The receiver tells "never received" from "not current" by what its own
// index holds, and names every refusal in the code header.
func TestManifestRefusalNamesWhatTheReceiverFound(t *testing.T) {
	f := newRestartMaterialFixture(t, "")
	refusal := func(receiver *materialReceiver) *http.Response {
		t.Helper()
		_, err := verifyReceivedMaterialManifestBytes(t.Context(), f.st, receiver, f.expected, f.pointer)
		if err == nil {
			t.Fatal("verified a manifest the member does not hold")
		}
		w := httptest.NewRecorder()
		refuseMaterialManifest(w, manifestNotCurrent, err)
		return w.Result()
	}
	skipManifest(t, f, 0)
	if got := refusal(f.receivers[0]).Header.Get(manifestRefusalCodeHeader); got != "MATERIAL_MANIFEST_NOT_RECEIVED" {
		t.Fatalf("no manifest index row: code %q", got)
	}
	loseAgentBytes(t, f, 1)
	if got := refusal(f.receivers[1]).Header.Get(manifestRefusalCodeHeader); got != "MATERIAL_MANIFEST_NOT_CURRENT" {
		t.Fatalf("indexed bytes lost: code %q", got)
	}
}

// A wrapped "never received" cause still reads as one, alone or joined, and
// a join with any other cause does not.
func TestMaterialNeverReceivedReadsThroughWrapping(t *testing.T) {
	never := fmt.Errorf("%w: material x has no index row", errMaterialNeverReceived)
	other := errors.New("digest mismatch")
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{fmt.Errorf("manifest material is not indexed locally: %w", never), true},
		{errors.Join(never, fmt.Errorf("wrapped: %w", never)), true},
		{errors.Join(never, other), false},
		{other, false},
	} {
		if got := materialNeverReceived(tc.err); got != tc.want {
			t.Errorf("materialNeverReceived(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}
}

// Every reason has its code, and a refusal labelled as reaching no verdict
// always carries the interrupted code, so the two headers never disagree.
func TestManifestRefusalCodes(t *testing.T) {
	noLeader := errors.New("no leader")
	for _, tc := range []struct {
		reason materialManifestRefusal
		cause  error
		code   string
	}{
		{manifestNotCurrent, errors.New("digest mismatch"), "MATERIAL_MANIFEST_NOT_CURRENT"},
		{manifestInterrupted, nil, "MATERIAL_MANIFEST_INTERRUPTED"},
		{manifestReferencesNotPortable, noLeader, "MATERIAL_MANIFEST_REFERENCES_NOT_PORTABLE"},
		{manifestInstallFailed, noLeader, "MATERIAL_MANIFEST_INSTALL_FAILED"},
		{manifestNotInstalled, noLeader, "MATERIAL_MANIFEST_NOT_INSTALLED"},
		{manifestChangedInstalling, noLeader, "MATERIAL_MANIFEST_CHANGED_DURING_CHECK"},
		{manifestChangedInstalled, noLeader, "MATERIAL_MANIFEST_CHANGED_DURING_CHECK"},
		{manifestChangedInstalled, store.ErrClusterAdmissionRejected, "MATERIAL_MANIFEST_CHANGED_DURING_CHECK"},
		{manifestChangedInstalled, io.ErrUnexpectedEOF, "MATERIAL_MANIFEST_INTERRUPTED"},
	} {
		w := httptest.NewRecorder()
		refuseMaterialManifest(w, tc.reason, tc.cause)
		response := w.Result()
		label, code := response.Header.Get(materialRefusalHeader), response.Header.Get(manifestRefusalCodeHeader)
		if code != tc.code {
			t.Errorf("%q (%v): code %q, want %q", tc.reason, tc.cause, code, tc.code)
		}
		if (label != "") != (code == "MATERIAL_MANIFEST_INTERRUPTED") {
			t.Errorf("%q (%v): label %q disagrees with code %q", tc.reason, tc.cause, label, code)
		}
	}
}
