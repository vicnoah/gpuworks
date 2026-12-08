package hub

import (
	"context"
	"encoding/json"
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
)

func TestPeerProbeRejectsExistingTransfer(t *testing.T) {
	call := func(_ context.Context, _ string, method string, _ any, _ bool) (json.RawMessage, error) {
		if method != proto.RPCImageSyncListen && method != proto.RPCModelSyncListen {
			t.Fatalf("unexpected RPC %s", method)
		}
		return json.RawMessage(`{"in_progress":true,"transfer_id":"old"}`), nil
	}
	_, err := coordinateImageCopy(context.Background(), proto.ImageSyncCopyRequest{ImageRef: "example:test", SourceNodeUUID: "src", TargetNodeUUID: "dst"}, "token", call, true)
	if err == nil {
		t.Fatal("image probe claimed success without handshake")
	}
	_, err = coordinateModelCopyProbe(context.Background(), proto.ModelSyncCopyRequest{Key: "key", SourceNodeUUID: "src", TargetNodeUUID: "dst"}, "token", call)
	if err == nil {
		t.Fatal("model probe claimed success without handshake")
	}
}
