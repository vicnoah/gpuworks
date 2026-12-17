package store

import (
	"errors"
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
)

// Every way a peer copy ends is a code with message as its English fallback
// (ADR 0067; ADR 0127 decision 5). The writers refuse an ending without one
// and leave the row as it was.
//
// go test ./internal/server/store -run '^TestPeerTransferEndingWithoutACodeIsRefused$' -count=1
func TestPeerTransferEndingWithoutACodeIsRefused(t *testing.T) {
	s := newTestStore(t)
	mf := &ModelFile{ModelID: 991, StorageID: s.DefaultLocalStorageID(), NodeID: 992, State: proto.MFSyncing, TransferID: "copy", Message: "copying"}
	if err := s.db.Create(mf).Error; err != nil {
		t.Fatal(err)
	}
	ref := FileRef{ModelID: mf.ModelID, StorageID: mf.StorageID, NodeID: mf.NodeID}
	if err := s.SetModelSyncDownloadRequiredCode(ref, "copy", "selected source is gone", ""); !errors.Is(err, ErrTransferErrorCodeRequired) {
		t.Fatalf("model ending without a code: err = %v, want ErrTransferErrorCodeRequired", err)
	}
	got, err := s.ModelFileByID(mf.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != proto.MFSyncing || got.TransferID != "copy" || got.Message != "copying" || got.TransferErrorCode != "" {
		t.Fatalf("refused model ending changed the row: %+v", got)
	}

	row := &ImageNode{ImageVersionID: 991, NodeID: 992, State: ImageStateSyncing, TransferID: "copy", Message: "copying"}
	if err := s.db.Create(row).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.FailImageSyncIfActiveCode(991, 992, "copy", "selected source is gone", ""); !errors.Is(err, ErrTransferErrorCodeRequired) {
		t.Fatalf("image ending without a code: err = %v, want ErrTransferErrorCodeRequired", err)
	}
	image, err := s.ImageNode(991, 992)
	if err != nil {
		t.Fatal(err)
	}
	if image.State != ImageStateSyncing || image.TransferID != "copy" || image.Message != "copying" || image.TransferErrorCode != "" {
		t.Fatalf("refused image ending changed the row: %+v", image)
	}
}

// A code the server wrote that says what happened is the copy's outcome, and
// a late failure report of the same transfer keeps it. Only the codes that
// say the server did not know why give way to the target's own code
// (PEER_TARGET_UNCONFIRMED, the fallback PEER_TRANSFER_FAILED; see
// TestTheTargetsCodeWinsOverTheServersFallback); a report without a code, from
// an agent older than coded reports, leaves the fallback as it was.
//
// go test ./internal/server/store -run '^TestALateTargetFailureReportKeepsTheServersOutcomeCode$' -count=1
func TestALateTargetFailureReportKeepsTheServersOutcomeCode(t *testing.T) {
	for _, code := range []string{"PEER_SOURCE_DISCONNECTED", "PEER_TRANSFER_FAILED", "PEER_TARGET_BUSY"} {
		t.Run("image "+code, func(t *testing.T) {
			s, imageID, nodeID := cancelReportStore(t)
			if err := s.FailImageSyncIfActiveCode(imageID, nodeID, "attempt-1", "server outcome", code); err != nil {
				t.Fatal(err)
			}
			if err := s.ApplyImageNodeStatus(imageID, nodeID, proto.ImageNodeStatus{State: ImageStateFailed, TransferID: "attempt-1", Message: "load image archive: unexpected EOF"}); err != nil {
				t.Fatal(err)
			}
			row, err := s.ImageNode(imageID, nodeID)
			if err != nil {
				t.Fatal(err)
			}
			// The report is applied (its message replaces the server's); only
			// the code stays.
			if row.State != ImageStateFailed || row.TransferErrorCode != code || row.Message != "load image archive: unexpected EOF" {
				t.Fatalf("row = state %q code %q message %q, want failed with %s kept", row.State, row.TransferErrorCode, row.Message, code)
			}
		})
		t.Run("model "+code, func(t *testing.T) {
			s := newTestStore(t)
			mf := &ModelFile{ModelID: 991, StorageID: s.DefaultLocalStorageID(), NodeID: 992, State: proto.MFSyncing, Acquisition: proto.ModelAcquirePeer, TransferID: "copy"}
			if err := s.db.Create(mf).Error; err != nil {
				t.Fatal(err)
			}
			ref := FileRef{ModelID: mf.ModelID, StorageID: mf.StorageID, NodeID: mf.NodeID}
			if err := s.SetModelSyncDownloadRequiredCode(ref, "copy", "server outcome", code); err != nil {
				t.Fatal(err)
			}
			if err := s.UpdateModelFileStatus(992, proto.ModelFileStatus{Key: ModelFileKey(mf.ID), State: proto.MFFailed, TransferID: "copy", Acquisition: proto.ModelAcquirePeer, Message: "model validation failed"}); err != nil {
				t.Fatal(err)
			}
			got, err := s.ModelFileByID(mf.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.State != proto.MFFailed || got.TransferErrorCode != code || got.Message != "model validation failed" {
				t.Fatalf("row = state %q code %q message %q, want %s kept", got.State, got.TransferErrorCode, got.Message, code)
			}
		})
	}
}
