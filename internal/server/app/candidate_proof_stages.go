//go:build linux && dqlite

package app

import "context"

// candidateProofFailureStage names the step a member's material proof
// stopped at (ADR 0067: a check id, lower_snake). The admission journal logs
// it as failure_stage, so that a proof that keeps failing says where, also
// when the step ended "not ready" without an error (GWKS-835). It is a
// diagnostic for operators and tests, not shown to users.
type candidateProofFailureStage string

const (
	// The member is not a closed member that proves (no App, not closed,
	// a legacy closed member, or no store).
	proofStageMemberNotClosed candidateProofFailureStage = "member_not_closed"

	// candidateEnrollmentWithCause: the member's own enrollment.
	proofStageEnrollmentNoSessionRoute      candidateProofFailureStage = "enrollment_no_session_route"
	proofStageEnrollmentBundleUnreadable    candidateProofFailureStage = "enrollment_bundle_unreadable"
	proofStageEnrollmentBundleIncomplete    candidateProofFailureStage = "enrollment_bundle_incomplete"
	proofStageEnrollmentState               candidateProofFailureStage = "enrollment_state"
	proofStageEnrollmentCertificate         candidateProofFailureStage = "enrollment_certificate"
	proofStageEnrollmentDataDir             candidateProofFailureStage = "enrollment_data_dir"
	proofStageEnrollmentJoinProvenance      candidateProofFailureStage = "enrollment_join_provenance"
	proofStageEnrollmentJoinRecord          candidateProofFailureStage = "enrollment_join_record"
	proofStageEnrollmentAdmission           candidateProofFailureStage = "enrollment_admission"
	proofStageEnrollmentInvitationUnclaimed candidateProofFailureStage = "enrollment_invitation_unclaimed"
	proofStageEnrollmentRouteChanged        candidateProofFailureStage = "enrollment_route_changed"
	proofStageEnrollmentChangedDuringProof  candidateProofFailureStage = "enrollment_changed_during_proof"

	// checkJoinedStoreMaterialReadiness and proveJoinedStoreMaterial.
	proofStageInputsIncomplete           candidateProofFailureStage = "proof_inputs_incomplete"
	proofStageJoinedStore                candidateProofFailureStage = "joined_store"
	proofStageSessionEnrollment          candidateProofFailureStage = "session_enrollment"
	proofStageLocalCertificate           candidateProofFailureStage = "local_certificate"
	proofStageDataDir                    candidateProofFailureStage = "data_dir"
	proofStageReceiver                   candidateProofFailureStage = "receiver"
	proofStageManifestCount              candidateProofFailureStage = "manifest_count"
	proofStageMembershipGrant            candidateProofFailureStage = "membership_grant"
	proofStageMembershipTooSmall         candidateProofFailureStage = "membership_too_small"
	proofStageSelfNotMember              candidateProofFailureStage = "self_not_member"
	proofStagePointers                   candidateProofFailureStage = "pointers"
	proofStagePointerNotCovered          candidateProofFailureStage = "pointer_not_covered"
	proofStageReceivedManifest           candidateProofFailureStage = "received_manifest"
	proofStageConsumerReferences         candidateProofFailureStage = "consumer_references"
	proofStageInstalledPaths             candidateProofFailureStage = "installed_paths"
	proofStageRemoteQuorum               candidateProofFailureStage = "remote_quorum"
	proofStageRecheckReceivedManifest    candidateProofFailureStage = "recheck_received_manifest"
	proofStageRecheckConsumerReferences  candidateProofFailureStage = "recheck_consumer_references"
	proofStageClosingGrant               candidateProofFailureStage = "closing_grant"
	proofStagePointersChangedDuringProof candidateProofFailureStage = "pointers_changed"

	// Not a proof stage: the replication pass that publishes what the proof
	// reads. Logged with the pass's failure; kept here so one list holds
	// every failure_stage value.
	passStagePersistLocalDigestMismatch candidateProofFailureStage = "persist_local_digest_mismatch"
)

// proofNotReadyClass is the failure class of a step that ended "not ready"
// without an error.
const proofNotReadyClass = "not_ready"

// recordCandidateProofStage keeps stage as the proof's failure unless an
// earlier step already named one. cause is the step's error, nil when it
// ended "not ready" without one.
func recordCandidateProofStage(ctx context.Context, stage candidateProofFailureStage, cause error) {
	recorder, ok := ctx.Value(candidateProofMetricsKey{}).(*candidateProofRecorder)
	if !ok || recorder == nil {
		return
	}
	class := proofNotReadyClass
	if cause != nil {
		class = closedMemberErrorClass(cause)
	}
	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	if recorder.metrics.FailureStage == "" {
		recorder.metrics.FailureStage = string(stage)
		recorder.metrics.FailureClass = class
	}
}
