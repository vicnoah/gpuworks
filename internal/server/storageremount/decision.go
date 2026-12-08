// Package storageremount remounts a storage on demand (ADR 0116 decisions 4
// and 5): it says per node whether a remount can run now and, when an admin
// asks for one, decides each named node again from fresh facts and sends the
// remount to the nodes that may take it, several at a time. Nothing remounts
// by itself.
//
// The package knows neither HTTP nor the store: the facts come through
// NodeReader, the calls through Caller, and the answers are its own types,
// which the API maps onto its response.
package storageremount

import (
	"fmt"
	"strings"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/messages"
)

// MaxNodes bounds one remount request.
const MaxNodes = 256

// Refusal says why a node was not remounted: a stable code, its parameters,
// and an English fallback.
type Refusal struct {
	Code    string
	Params  map[string]any
	Message string
}

// Check is the node's mount-options check (ADR 0116 decision 1): its status
// and the code of its message.
type Check struct {
	Status string
	Code   string
}

// Decide is decision 4 for one node: a mount whose options are outdated, or
// that the node did not say it mounted with which options, can be remounted
// when the node is online, its agent can remount, and no live instance reads
// the storage on it. readers is how many do. A nil answer means it can.
func Decide(check Check, online, capable bool, readers int) *Refusal {
	switch {
	case !online || check.Code == messages.CheckStorageMountOptionsNodeOffline:
		return &Refusal{Code: messages.ErrorStorageRemountNodeOffline, Message: "the node is offline"}
	case check.Status != proto.CheckWarn && (check.Status != proto.CheckSkip || check.Code != messages.CheckStorageMountOptionsUnknown):
		return &Refusal{Code: messages.ErrorStorageRemountNotNeeded, Message: "the node's mount needs no remount"}
	case !capable:
		return agentTooOld()
	case readers > 0:
		return &Refusal{Code: proto.ErrorStorageRemountInUse, Params: map[string]any{"instances": readers},
			Message: fmt.Sprintf("%d running instance(s) read the storage on this node", readers)}
	}
	return nil
}

func agentTooOld() *Refusal {
	return &Refusal{Code: messages.ErrorStorageRemountAgentTooOld, Message: "the node's agent cannot remount a storage; upgrade it"}
}

// InvalidNodes says what is wrong with a request's node list: empty, more
// than one request may name, an empty name, or a node named twice. An empty
// answer means the list is fine.
func InvalidNodes(uuids []string) string {
	if len(uuids) == 0 {
		return "the list is empty"
	}
	if len(uuids) > MaxNodes {
		return fmt.Sprintf("more than %d nodes", MaxNodes)
	}
	seen := make(map[string]bool, len(uuids))
	for _, uuid := range uuids {
		if strings.TrimSpace(uuid) == "" {
			return "a node is empty"
		}
		if seen[uuid] {
			return "node " + uuid + " is listed twice"
		}
		seen[uuid] = true
	}
	return ""
}
