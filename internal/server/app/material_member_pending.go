//go:build linux && dqlite

package app

import (
	"context"
	"errors"
	"fmt"

	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// materialMemberPending is a member that was skipped when its source
// published: it answered MATERIAL_MANIFEST_NOT_RECEIVED and never
// acknowledged the published manifest. It is handled like an unreachable
// member, neither a pass nor a verdict; the full pass in the same round sends
// it the bytes (ADR 0095 decision 7).
type materialMemberPending struct {
	member, source uint64
	digest         string
	err            error
}

func (e *materialMemberPending) Error() string {
	return fmt.Sprintf("material member %d has not received manifest %s of member %d yet: %v", e.member, e.digest, e.source, e.err)
}

func (e *materialMemberPending) Unwrap() error { return e.err }

// The manifest actions a source asks a member to confirm, named in a
// refusal (ADR 0095 decision 6).
const (
	materialActionVerify    = "verify"
	materialActionInstalled = "installed"
)

// materialMemberRefusal is one member's failed confirmation of a published
// manifest, with the parameters that go with the receiver's code: who was
// asked, whose manifest, which digest and for which action. The code itself
// stays in the wrapped receiver status (materialManifestRefusalCode).
type materialMemberRefusal struct {
	member, source uint64
	digest, action string
	err            error
}

func (e *materialMemberRefusal) Error() string {
	return fmt.Sprintf("material member %d did not confirm %s of manifest %s of member %d: %v", e.member, e.action, e.digest, e.source, e.err)
}

func (e *materialMemberRefusal) Unwrap() error { return e.err }

// classifyMemberManifestRefusal turns a member's failed manifest check into
// what the self-check counts: a pending member when it answered "not
// received" and the cluster database holds no receipt of it for the published
// digest; otherwise err itself. A receipt means the member acknowledged this
// manifest and has since lost it, a verdict. Receipts are kept per member ID,
// and a member that rejoins with a wiped data directory has a new ID: the
// database process generates one at every join (cluster.PrepareJoinIdentity,
// pinned by TestPrepareJoinIdentityAfterAWipeIsANewMember), so it starts
// without them.
func classifyMemberManifestRefusal(ctx context.Context, st *store.Store, pointer store.MaterialManifestRecord, member store.ClusterTransportMember, err error) error {
	if materialManifestRefusalCode(err) != messages.ErrorMaterialManifestNotReceived {
		return err
	}
	acknowledged, readErr := st.HasMaterialRemoteReceipt(ctx, pointer.Digest, member.ID, pointer.Bytes)
	if readErr != nil {
		// Without the receipt the answer cannot be read either way; the
		// read's own cause decides whether it closes.
		return fmt.Errorf("member %d answered %s and its receipt could not be read: %w", member.ID, messages.ErrorMaterialManifestNotReceived, readErr)
	}
	if acknowledged {
		return err
	}
	return &materialMemberPending{member: member.ID, source: uint64(pointer.SourceMemberID), digest: pointer.Digest, err: err}
}

// confirmMaterialMembers asks every member but the source to confirm the
// published manifest and decides only at the end, so an unreachable or
// pending member never hides another member's verdict. It returns nil when
// every member confirmed, and otherwise one error per member that did not,
// joined: a verdict among them closes, unreachable and pending members alone
// do not (materialReplicationFailureInvalidates).
func confirmMaterialMembers(ctx context.Context, st *store.Store, pointer store.MaterialManifestRecord, sourceID uint64, members []store.ClusterTransportMember, action string, confirm func(store.ClusterTransportMember) error) error {
	var failed []error
	for _, member := range members {
		if member.ID == sourceID {
			continue
		}
		err := confirm(member)
		if err == nil {
			continue
		}
		if ctx.Err() != nil {
			return errors.Join(append(failed, err)...)
		}
		err = explainMemberReachability(ctx, err, member.Address)
		err = classifyMemberManifestRefusal(ctx, st, pointer, member, err)
		var pending *materialMemberPending
		if !errors.As(err, &pending) {
			err = &materialMemberRefusal{member: member.ID, source: sourceID, digest: pointer.Digest, action: action, err: err}
		}
		failed = append(failed, err)
	}
	switch len(failed) {
	case 0:
		return nil
	case 1:
		return failed[0]
	}
	return errors.Join(failed...)
}

// materialMembersPending lists the pending members anywhere in err.
func materialMembersPending(err error) []*materialMemberPending {
	if branches, joined := store.JoinedBranches(err); joined {
		var all []*materialMemberPending
		for _, branch := range branches {
			all = append(all, materialMembersPending(branch)...)
		}
		return all
	}
	var pending *materialMemberPending
	if errors.As(err, &pending) {
		return []*materialMemberPending{pending}
	}
	return nil
}

// logMaterialMembersPending writes one Warn line for each pending member in
// err, with its code; the full pass that follows delivers the bytes.
func (a *App) logMaterialMembersPending(err error) {
	if a.log == nil || err == nil {
		return
	}
	for _, pending := range materialMembersPending(err) {
		a.log.Warn("cluster member has not received the published material manifest; the full pass delivers it",
			"member", pending.member, "source_member", pending.source, "digest", pending.digest, "code", messages.ErrorMaterialManifestNotReceived)
	}
}
