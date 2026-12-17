package controller

import (
	"context"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store"
)

const remountText = "the storage mounted on /mnt/a is being remounted; try again"

// remountRefusal is an attempt one side refused at its storage gate.
func remountRefusal(target bool) error {
	return messages.PeerRemountRefused(target, messages.NewProductError(proto.ErrorStorageRemounting, remountText, nil))
}

// chosenSourceSync is a copy from the source the user chose (so a failure
// is recorded, not turned into a public download) driven by attempts: the
// n-th copy attempt answers attempts[n-1], and later ones wait to be canceled.
func chosenSourceSync(t *testing.T, attempts ...func() (proto.ModelSyncCopyResult, error)) (*store.Store, *store.ModelFile, *modelSyncHub, *Controller, func() *store.ModelFile) {
	t.Helper()
	st, model, src, dst, _ := setupModelSyncController(t)
	if err := st.SetModelSyncSource(store.FileRef{ModelID: model.ID, NodeID: dst.ID}, src.ID); err != nil {
		t.Fatal(err)
	}
	dstMF, err := st.ModelFileByModelNode(model.ID, dst.ID)
	if err != nil {
		t.Fatal(err)
	}
	hub := &modelSyncHub{online: map[string]bool{"src": true, "dst": true}}
	hub.copyFn = func(ctx context.Context, req proto.ModelSyncCopyRequest) (proto.ModelSyncCopyResult, error) {
		n := hub.requestCount()
		if n <= len(attempts) {
			result, err := attempts[n-1]()
			result.TransferID = req.TransferID
			return result, err
		}
		<-ctx.Done()
		return proto.ModelSyncCopyResult{}, ctx.Err()
	}
	c := New(st, hub, nil)
	if !c.trySyncModelFromPeer(context.Background(), dst, model, dstMF) {
		t.Fatal("not started")
	}
	row := func() *store.ModelFile {
		got, err := st.ModelFileByID(dstMF.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	t.Cleanup(func() {
		_, _ = c.Transfers().Cancel(context.Background(), model.ID, dst.UUID)
		waitForModelSyncIdle(t, c, store.ModelFileKey(dstMF.ID))
	})
	return st, dstMF, hub, c, row
}

func refused(target bool) func() (proto.ModelSyncCopyResult, error) {
	return func() (proto.ModelSyncCopyResult, error) { return proto.ModelSyncCopyResult{}, remountRefusal(target) }
}

func relayBusy() (proto.ModelSyncCopyResult, error) {
	return proto.ModelSyncCopyResult{}, messages.PeerRelayBusy()
}

// waitForRow polls until done reports true, failing after 10 s.
func waitForRow(t *testing.T, what string, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A model copy a side refused because its storage is being remounted waits
// on its row (syncing, STORAGE_REMOUNTING) and retries once; a remount that
// ended by then lets the copy go on (ADR 0116 decision 5, GWKS-1048).
//
// go test ./internal/server/controller -run '^TestAModelCopyRefusedForARemountRetriesOnce$' -count=1
func TestAModelCopyRefusedForARemountRetriesOnce(t *testing.T) {
	// The retry is left running: a confirmed copy would stay registered
	// until the target reports, which this controller (no event loop) never
	// observes.
	_, _, hub, _, row := chosenSourceSync(t, refused(true))
	waitForRow(t, "the remount wait on the row", func() bool {
		got := row()
		return got.State == proto.MFSyncing && got.TransferErrorCode == proto.ErrorStorageRemounting
	})
	waitForRow(t, "the retry", func() bool { return hub.requestCount() == 2 })
	first, second := hub.requests[0], hub.requests[1]
	if first.TransferID == second.TransferID || first.SourceNodeUUID != second.SourceNodeUUID {
		t.Fatalf("retry = %+v after %+v, want the same source under a new transfer id", second, first)
	}
	waitForRow(t, "the retried copy to wait for its target", func() bool {
		got := row()
		return got.TransferID == second.TransferID
	})
	if got := row(); got.State != proto.MFSyncing || got.TransferErrorCode != "" {
		t.Fatalf("row after the retry = state %q code %q, want syncing without a code", got.State, got.TransferErrorCode)
	}
}

// A second refusal in a row ends the copy with the refusing side's code: the
// source is unavailable, or the target's storage is (GWKS-1048).
//
// go test ./internal/server/controller -run '^TestAModelCopyRefusedTwiceForARemountEndsWithTheRefusingSide$' -count=1
func TestAModelCopyRefusedTwiceForARemountEndsWithTheRefusingSide(t *testing.T) {
	for _, c := range []struct {
		name   string
		target bool
		want   string
	}{
		{"target", true, proto.ErrorPeerTargetStorageUnavailable},
		{"source", false, messages.ErrorPeerSourceUnavailable},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, _, hub, _, row := chosenSourceSync(t, refused(c.target), refused(c.target))
			waitForRow(t, "the copy to end", func() bool { return row().State == proto.MFDownloadRequired })
			got := row()
			if got.TransferErrorCode != c.want || !strings.Contains(got.Message, remountText) || hub.requestCount() != 2 {
				t.Fatalf("row = code %q message %q after %d attempts, want %s with the remount as reason after 2", got.TransferErrorCode, got.Message, hub.requestCount(), c.want)
			}
		})
	}
}

// Only refusals in a row count: an attempt that ended another way (a busy
// relay) between two remount refusals starts the count again.
//
// go test ./internal/server/controller -run '^TestARelayBusyAttemptResetsTheRemountRetry$' -count=1
func TestARelayBusyAttemptResetsTheRemountRetry(t *testing.T) {
	_, _, hub, _, row := chosenSourceSync(t, refused(true), relayBusy, refused(true))
	waitForRow(t, "the fourth attempt", func() bool { return hub.requestCount() == 4 })
	if got := row(); got.State != proto.MFSyncing {
		t.Fatalf("row = state %q code %q message %q, want the copy still running", got.State, got.TransferErrorCode, got.Message)
	}
}
