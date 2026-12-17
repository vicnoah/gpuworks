package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/messages"
)

func relayEnabled(allowed bool, relays []archiveRelay) bool {
	return allowed && len(relays) > 0 && relays[0] != nil
}

// sendPeerArchive asks the source to send and is where a failed send gets
// its outcome code (messages.PeerTransferFailureCode reads it): the source's
// session ending is PEER_SOURCE_DISCONNECTED, and a source that could not
// dial the target and was not relayed is PEER_DIRECT_CONNECT_FAILED. A
// refusal the source answers with carries the source's own code
// (PEER_SOURCE_UNAVAILABLE, PEER_SOURCE_READ_FAILED, or its fallback).
func sendPeerArchive(ctx context.Context, source, method, transferID string, params any, long, allowed bool, call modelSyncCall, relays []archiveRelay) (json.RawMessage, string, error) {
	raw, transport, err := sendPeerArchiveVia(ctx, source, method, transferID, params, long, allowed, call, relays)
	var ended *sessionEndedError
	if errors.As(err, &ended) && ended.nodeUUID == source {
		return nil, "", messages.PeerSourceDisconnected(err)
	}
	return raw, transport, err
}

// Only a negotiated, pre-TLS dial failure can switch transport. Authentication,
// archive and confirmation failures retain their original failure semantics.
func sendPeerArchiveVia(ctx context.Context, source, method, transferID string, params any, long, allowed bool, call modelSyncCall, relays []archiveRelay) (json.RawMessage, string, error) {
	raw, err := call(ctx, source, method, params, long)
	if err != nil {
		return nil, "", err
	}
	var result proto.ModelSyncTransferResult
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, "", err
	}
	if result.DirectDialError == "" {
		return raw, "direct", nil
	}
	if !relayEnabled(allowed, relays) {
		return nil, "", messages.PeerDirectConnectFailed(result.DirectDialError)
	}
	raw, err = relays[0](ctx, method, transferID, params)
	if err != nil {
		return nil, "", fmt.Errorf("relay peer connection: %w", err)
	}
	// Unmarshal into a fresh value: omitted fields must not retain direct failure.
	var confirmed proto.ModelSyncTransferResult
	if err := json.Unmarshal(raw, &confirmed); err != nil {
		return nil, "", err
	}
	if confirmed.DirectDialError != "" {
		return nil, "", errors.New("relay returned a direct dial failure")
	}
	return raw, "relay", nil
}
