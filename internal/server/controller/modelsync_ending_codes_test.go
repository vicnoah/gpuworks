package controller

import (
	"context"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// A source the user chose that is already offline when the copy is chosen
// never started sending: PEER_SOURCE_UNAVAILABLE, not
// PEER_SOURCE_DISCONNECTED (ADR 0127 decision 5).
//
// go test ./internal/server/controller -run '^TestPeerSyncFromAChosenSourceAlreadyOfflineIsSourceUnavailable$' -count=1
func TestPeerSyncFromAChosenSourceAlreadyOfflineIsSourceUnavailable(t *testing.T) {
	st, model, src, dst, _ := setupModelSyncController(t)
	if err := st.SetModelSyncSource(store.FileRef{ModelID: model.ID, NodeID: dst.ID}, src.ID); err != nil {
		t.Fatal(err)
	}
	dstMF, err := st.ModelFileByModelNode(model.ID, dst.ID)
	if err != nil {
		t.Fatal(err)
	}
	hub := &modelSyncHub{online: map[string]bool{"dst": true}}
	c := New(st, hub, nil)
	if !c.trySyncModelFromPeer(context.Background(), dst, model, dstMF) {
		t.Fatal("the chosen source's row was not handled")
	}
	got, err := st.ModelFileByModelNode(model.ID, dst.ID)
	if err != nil {
		t.Fatal(err)
	}
	if hub.requestCount() != 0 || got.State != proto.MFDownloadRequired || got.TransferErrorCode != messages.ErrorPeerSourceUnavailable {
		t.Fatalf("row = state %q code %q message %q after %d copies, want download_required %s and no copy",
			got.State, got.TransferErrorCode, got.Message, hub.requestCount(), messages.ErrorPeerSourceUnavailable)
	}
}

// Between relay-busy retries the chosen source went away (PEER_SOURCE_UNAVAILABLE:
// it was not sending) or the target did (NODE_OFFLINE on the target's row).
//
// go test ./internal/server/controller -run '^TestPeerSyncEndpointGoneBetweenRelayBusyRetriesRecordsWhichOne$' -count=1
func TestPeerSyncEndpointGoneBetweenRelayBusyRetriesRecordsWhichOne(t *testing.T) {
	for _, tc := range []struct {
		gone, code string
	}{
		{gone: "src", code: messages.ErrorPeerSourceUnavailable},
		{gone: "dst", code: messages.ErrorNodeOffline},
	} {
		t.Run(tc.gone, func(t *testing.T) {
			st, model, src, dst, _ := setupModelSyncController(t)
			if err := st.SetModelSyncSource(store.FileRef{ModelID: model.ID, NodeID: dst.ID}, src.ID); err != nil {
				t.Fatal(err)
			}
			dstMF, err := st.ModelFileByModelNode(model.ID, dst.ID)
			if err != nil {
				t.Fatal(err)
			}
			hub := &modelSyncHub{online: map[string]bool{"src": true, "dst": true}}
			// The copy runs on the sync's own goroutine, which reads online
			// next only after the retry wait: the write is ordered before it.
			hub.copyFn = func(context.Context, proto.ModelSyncCopyRequest) (proto.ModelSyncCopyResult, error) {
				hub.online[tc.gone] = false
				return proto.ModelSyncCopyResult{}, messages.PeerRelayBusy()
			}
			c := New(st, hub, nil)
			if !c.trySyncModelFromPeer(context.Background(), dst, model, dstMF) {
				t.Fatal("not started")
			}
			deadline := time.Now().Add(10 * time.Second)
			for {
				got, err := st.ModelFileByModelNode(model.ID, dst.ID)
				if err != nil {
					t.Fatal(err)
				}
				if got.State == proto.MFDownloadRequired {
					if got.TransferErrorCode != tc.code || hub.requestCount() != 1 {
						t.Fatalf("row = code %q message %q after %d copies, want %s after one", got.TransferErrorCode, got.Message, hub.requestCount(), tc.code)
					}
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("copy did not end: %+v", got)
				}
				time.Sleep(10 * time.Millisecond)
			}
			waitForModelSyncIdle(t, c, store.ModelFileKey(dstMF.ID))
		})
	}
}
