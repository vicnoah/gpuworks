package store

import (
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
)

// peerModelRow is a peer copy "copy" of a model, syncing on node 992.
func peerModelRow(t *testing.T) (*Store, *ModelFile) {
	t.Helper()
	s := newTestStore(t)
	mf := &ModelFile{ModelID: 991, StorageID: s.DefaultLocalStorageID(), NodeID: 992, State: proto.MFSyncing, Acquisition: proto.ModelAcquirePeer, TransferID: "copy"}
	if err := s.db.Create(mf).Error; err != nil {
		t.Fatal(err)
	}
	return s, mf
}

func modelRowAfter(t *testing.T, s *Store, mf *ModelFile) *ModelFile {
	t.Helper()
	got, err := s.ModelFileByID(mf.ID)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func imageRowAfter(t *testing.T, s *Store, imageID, nodeID uint) *ImageNode {
	t.Helper()
	row, err := s.ImageNode(imageID, nodeID)
	if err != nil {
		t.Fatal(err)
	}
	return row
}

// The target of a peer copy reports its failure with a code of its own
// (proto.IsPeerTargetErrorCode); the row records it, the report's message its
// reason. A code the target cannot give (a server outcome, or one this server
// does not know) records PEER_TRANSFER_FAILED, and so does a report without
// one from an agent older than coded reports (GWKS-1048).
//
// go test ./internal/server/store -run '^TestAPeerTargetFailureReportRecordsItsCode$' -count=1
func TestAPeerTargetFailureReportRecordsItsCode(t *testing.T) {
	for _, c := range []struct {
		name, reported, want string
	}{
		{"disk full", proto.ErrorPeerTargetDiskFull, proto.ErrorPeerTargetDiskFull},
		{"copy invalid", proto.ErrorPeerCopyInvalid, proto.ErrorPeerCopyInvalid},
		{"receive interrupted", proto.ErrorPeerReceiveInterrupted, proto.ErrorPeerReceiveInterrupted},
		{"load failed", proto.ErrorArchiveLoad, proto.ErrorArchiveLoad},
		{"older agent without a code", "", proto.ErrorPeerTransferFailed},
		{"a server outcome is not the target's to give", "PEER_SOURCE_DISCONNECTED", proto.ErrorPeerTransferFailed},
		{"a code this server does not know", "PEER_SOMETHING_NEW", proto.ErrorPeerTransferFailed},
	} {
		t.Run("model "+c.name, func(t *testing.T) {
			s, mf := peerModelRow(t)
			if err := s.UpdateModelFileStatus(992, proto.ModelFileStatus{Key: ModelFileKey(mf.ID), State: proto.MFFailed, TransferID: "copy", Acquisition: proto.ModelAcquirePeer, Message: "target failure", TransferErrorCode: c.reported}); err != nil {
				t.Fatal(err)
			}
			if got := modelRowAfter(t, s, mf); got.State != proto.MFFailed || got.TransferErrorCode != c.want || got.Message != "target failure" {
				t.Fatalf("row = state %q code %q message %q, want failed %s", got.State, got.TransferErrorCode, got.Message, c.want)
			}
		})
		t.Run("image "+c.name, func(t *testing.T) {
			s, imageID, nodeID := cancelReportStore(t)
			if err := s.ApplyImageNodeStatus(imageID, nodeID, proto.ImageNodeStatus{State: ImageStateFailed, TransferID: "attempt-1", Source: "peer", Message: "target failure", TransferErrorCode: c.reported}); err != nil {
				t.Fatal(err)
			}
			if row := imageRowAfter(t, s, imageID, nodeID); row.State != ImageStateFailed || row.TransferErrorCode != c.want || row.Message != "target failure" {
				t.Fatalf("row = state %q code %q message %q, want failed %s", row.State, row.TransferErrorCode, row.Message, c.want)
			}
		})
	}
}

// Only a peer copy's row takes a code from the report: a failed pull or a
// download is not a peer copy, and its report's code is not recorded here.
//
// go test ./internal/server/store -run '^TestOnlyAPeerCopyTakesTheReportsCode$' -count=1
func TestOnlyAPeerCopyTakesTheReportsCode(t *testing.T) {
	s, imageID, nodeID := cancelReportStore(t)
	if err := s.db.Model(&ImageNode{}).Where("image_version_id = ? AND node_id = ?", imageID, nodeID).Updates(map[string]any{"source": "url", "state": ImageStatePulling}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.ApplyImageNodeStatus(imageID, nodeID, proto.ImageNodeStatus{State: ImageStateFailed, TransferID: "attempt-1", Message: "load failed", TransferErrorCode: proto.ErrorArchiveLoad}); err != nil {
		t.Fatal(err)
	}
	if row := imageRowAfter(t, s, imageID, nodeID); row.State != ImageStateFailed || row.TransferErrorCode != "" {
		t.Fatalf("url row = state %q code %q, want failed without a peer code", row.State, row.TransferErrorCode)
	}

	s2 := newTestStore(t)
	mf := &ModelFile{ModelID: 991, StorageID: s2.DefaultLocalStorageID(), NodeID: 992, State: proto.MFDownloading, Acquisition: proto.ModelAcquireDownload, TransferID: "dl"}
	if err := s2.db.Create(mf).Error; err != nil {
		t.Fatal(err)
	}
	if err := s2.UpdateModelFileStatus(992, proto.ModelFileStatus{Key: ModelFileKey(mf.ID), State: proto.MFFailed, TransferID: "dl", Acquisition: proto.ModelAcquireDownload, Message: "failed", TransferErrorCode: proto.ErrorPeerCopyInvalid}); err != nil {
		t.Fatal(err)
	}
	if got := modelRowAfter(t, s2, mf); got.TransferErrorCode != "" {
		t.Fatalf("download row took a peer code: %q", got.TransferErrorCode)
	}
}

// The server and the target can each end a copy, in either order. The
// fallback PEER_TRANSFER_FAILED says the server did not know why; the
// target's code does, and wins whichever lands first. A code the server
// knows (PEER_SOURCE_DISCONNECTED) stays the outcome (GWKS-1048).
//
// go test ./internal/server/store -run '^TestTheTargetsCodeWinsOverTheServersFallback$' -count=1
func TestTheTargetsCodeWinsOverTheServersFallback(t *testing.T) {
	const fallback = proto.ErrorPeerTransferFailed
	t.Run("model, server first", func(t *testing.T) {
		s, mf := peerModelRow(t)
		ref := FileRef{ModelID: mf.ModelID, StorageID: mf.StorageID, NodeID: mf.NodeID}
		if err := s.SetModelSyncDownloadRequiredCode(ref, "copy", "send peer model archive: target rejected model archive: no space", fallback); err != nil {
			t.Fatal(err)
		}
		if err := s.UpdateModelFileStatus(992, proto.ModelFileStatus{Key: ModelFileKey(mf.ID), State: proto.MFFailed, TransferID: "copy", Acquisition: proto.ModelAcquirePeer, Message: "no space", TransferErrorCode: proto.ErrorPeerTargetDiskFull}); err != nil {
			t.Fatal(err)
		}
		if got := modelRowAfter(t, s, mf); got.TransferErrorCode != proto.ErrorPeerTargetDiskFull || got.Message != "no space" {
			t.Fatalf("row = code %q message %q, want the target's", got.TransferErrorCode, got.Message)
		}
	})
	t.Run("model, target first", func(t *testing.T) {
		s, mf := peerModelRow(t)
		if err := s.UpdateModelFileStatus(992, proto.ModelFileStatus{Key: ModelFileKey(mf.ID), State: proto.MFFailed, TransferID: "copy", Acquisition: proto.ModelAcquirePeer, Message: "no space", TransferErrorCode: proto.ErrorPeerTargetDiskFull}); err != nil {
			t.Fatal(err)
		}
		ref := FileRef{ModelID: mf.ModelID, StorageID: mf.StorageID, NodeID: mf.NodeID}
		if err := s.SetModelSyncDownloadRequiredCode(ref, "copy", "send peer model archive: target rejected model archive: no space", fallback); err != nil {
			t.Fatal(err)
		}
		if got := modelRowAfter(t, s, mf); got.State != proto.MFDownloadRequired || got.TransferErrorCode != proto.ErrorPeerTargetDiskFull || got.Message != "no space" {
			t.Fatalf("row = state %q code %q message %q, want download_required with the target's code and reason", got.State, got.TransferErrorCode, got.Message)
		}
	})
	t.Run("model, target first, then an outcome the server knows", func(t *testing.T) {
		s, mf := peerModelRow(t)
		if err := s.UpdateModelFileStatus(992, proto.ModelFileStatus{Key: ModelFileKey(mf.ID), State: proto.MFFailed, TransferID: "copy", Acquisition: proto.ModelAcquirePeer, Message: "stream ended", TransferErrorCode: proto.ErrorPeerReceiveInterrupted}); err != nil {
			t.Fatal(err)
		}
		ref := FileRef{ModelID: mf.ModelID, StorageID: mf.StorageID, NodeID: mf.NodeID}
		if err := s.SetModelSyncDownloadRequiredCode(ref, "copy", "node session closed", "PEER_SOURCE_DISCONNECTED"); err != nil {
			t.Fatal(err)
		}
		if got := modelRowAfter(t, s, mf); got.TransferErrorCode != "PEER_SOURCE_DISCONNECTED" || got.Message != "node session closed" {
			t.Fatalf("row = code %q message %q, want the server's outcome", got.TransferErrorCode, got.Message)
		}
	})
	t.Run("image, server first", func(t *testing.T) {
		s, imageID, nodeID := cancelReportStore(t)
		if err := s.FailImageSyncIfActiveCode(imageID, nodeID, "attempt-1", "send peer image archive: target rejected", fallback); err != nil {
			t.Fatal(err)
		}
		if err := s.ApplyImageNodeStatus(imageID, nodeID, proto.ImageNodeStatus{State: ImageStateFailed, TransferID: "attempt-1", Message: "docker load: invalid tar header", TransferErrorCode: proto.ErrorArchiveLoad}); err != nil {
			t.Fatal(err)
		}
		if row := imageRowAfter(t, s, imageID, nodeID); row.TransferErrorCode != proto.ErrorArchiveLoad || row.Message != "docker load: invalid tar header" {
			t.Fatalf("row = code %q message %q, want the target's", row.TransferErrorCode, row.Message)
		}
	})
	t.Run("image, target first", func(t *testing.T) {
		s, imageID, nodeID := cancelReportStore(t)
		if err := s.ApplyImageNodeStatus(imageID, nodeID, proto.ImageNodeStatus{State: ImageStateFailed, TransferID: "attempt-1", Message: "docker load: invalid tar header", TransferErrorCode: proto.ErrorArchiveLoad}); err != nil {
			t.Fatal(err)
		}
		if err := s.FailImageSyncIfActiveCode(imageID, nodeID, "attempt-1", "send peer image archive: target rejected", fallback); err != nil {
			t.Fatal(err)
		}
		if row := imageRowAfter(t, s, imageID, nodeID); row.TransferErrorCode != proto.ErrorArchiveLoad || row.Message != "docker load: invalid tar header" {
			t.Fatalf("row = code %q message %q, want the target's", row.TransferErrorCode, row.Message)
		}
	})
}

// Every code the target gives a failure whose cause it knows
// (proto.PeerTargetCauseCodes) stays on a model row the server then ends with
// its fallback PEER_TRANSFER_FAILED; the target's own PEER_TRANSFER_FAILED
// knows no more than the server's and gives way to it (GWKS-1048).
//
// go test ./internal/server/store -run '^TestEveryTargetCauseCodeOutlivesTheServersFallback$' -count=1
func TestEveryTargetCauseCodeOutlivesTheServersFallback(t *testing.T) {
	const serverText = "send peer model archive: target rejected model archive"
	for _, code := range append(proto.PeerTargetCauseCodes(), proto.ErrorPeerTransferFailed) {
		t.Run(code, func(t *testing.T) {
			s, mf := peerModelRow(t)
			if err := s.UpdateModelFileStatus(992, proto.ModelFileStatus{Key: ModelFileKey(mf.ID), State: proto.MFFailed, TransferID: "copy", Acquisition: proto.ModelAcquirePeer, Message: "target text", TransferErrorCode: code}); err != nil {
				t.Fatal(err)
			}
			ref := FileRef{ModelID: mf.ModelID, StorageID: mf.StorageID, NodeID: mf.NodeID}
			if err := s.SetModelSyncDownloadRequiredCode(ref, "copy", serverText, proto.ErrorPeerTransferFailed); err != nil {
				t.Fatal(err)
			}
			wantMessage := "target text"
			if code == proto.ErrorPeerTransferFailed {
				wantMessage = serverText
			}
			if got := modelRowAfter(t, s, mf); got.State != proto.MFDownloadRequired || got.TransferErrorCode != code || got.Message != wantMessage {
				t.Fatalf("row = state %q code %q message %q, want download_required %s %q", got.State, got.TransferErrorCode, got.Message, code, wantMessage)
			}
		})
	}
}
