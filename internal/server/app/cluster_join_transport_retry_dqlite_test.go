//go:build linux && dqlite

package app

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/cluster/identity"
	"gpuworks.ai/gpuworks/internal/server/enrollment"
)

// busyMemberRoutes answers the join's transport policy and membership reads
// as a member whose authorization write cannot commit for a moment: the
// first unavailable reads of each with the client's StatusError for 503
// (enrollment's TestJoinMemberRequestsReportAnUnavailableRoute pins that
// shape against the handlers' answers), then the snapshot.
type busyMemberRoutes struct {
	unavailable              int
	failWith                 error
	policy                   enrollment.TransportPolicySnapshot
	members                  enrollment.ClusterMembershipSnapshot
	policyReads, memberReads int
}

func (b *busyMemberRoutes) FetchTransportPolicy(context.Context, []byte, []byte) (enrollment.TransportPolicySnapshot, error) {
	b.policyReads++
	if b.failWith != nil {
		return enrollment.TransportPolicySnapshot{}, b.failWith
	}
	if b.policyReads <= b.unavailable {
		return enrollment.TransportPolicySnapshot{}, &enrollment.StatusError{Code: http.StatusServiceUnavailable}
	}
	return b.policy, nil
}

func (b *busyMemberRoutes) FetchClusterMembership(context.Context, []byte, []byte) (enrollment.ClusterMembershipSnapshot, error) {
	b.memberReads++
	if b.memberReads <= b.unavailable {
		return enrollment.ClusterMembershipSnapshot{}, &enrollment.StatusError{Code: http.StatusServiceUnavailable}
	}
	return b.members, nil
}

// A member route that answers 503 for a moment does not end the join's
// transport verification: the read is asked again within the join's
// deadline (GWKS-1036). It used to fail the whole join on the first 503.
func TestAJoinVerifiesTransportPastAnUnavailableMemberRoute(t *testing.T) {
	quickCatalogRetries(t, 5*time.Second)
	cluster := strings.Repeat("c", 32)
	keys := []string{strings.Repeat("1", 64), strings.Repeat("2", 64), strings.Repeat("9", 64)}
	policy := identity.TransportPolicy{ClusterID: cluster, CAFingerprint: strings.Repeat("f", 64), SourceRevision: 4, AllowedKeys: keys}
	info := ClusterJoinInfo{ClusterJoinTarget: ClusterJoinTarget{ClusterID: cluster, CAFingerprint: policy.CAFingerprint, Address: "10.0.0.9:9001"}, KeyFingerprint: keys[2]}
	routes := func(unavailable int) *busyMemberRoutes {
		return &busyMemberRoutes{
			unavailable: unavailable,
			policy:      enrollment.TransportPolicySnapshot{ClusterID: cluster, CAFingerprint: policy.CAFingerprint, SourceRevision: 4, AllowedKeys: keys},
			members: enrollment.ClusterMembershipSnapshot{ClusterID: cluster, CAFingerprint: policy.CAFingerprint, SourceRevision: 4, Members: []enrollment.ClusterMember{
				{ID: 1, Address: "10.0.0.1:9001", Role: "voter", KeyFingerprint: keys[0]},
				{ID: 2, Address: "10.0.0.2:9001", Role: "voter", KeyFingerprint: keys[1]},
				{ID: 9, Address: info.Address, Role: "spare", KeyFingerprint: keys[2]},
			}},
		}
	}
	var probed []string
	probe := func(_ context.Context, member enrollment.ClusterMember) error {
		probed = append(probed, member.Address)
		return nil
	}

	busy := routes(2)
	if err := verifyJoinTransportAgainst(t.Context(), busy, info, policy, probe, nil, nil); err != nil {
		t.Fatalf("verification past two 503 answers on each route: %v", err)
	}
	// Two refused and one served for the first read of each, then the
	// closing reads.
	if busy.policyReads != 4 || busy.memberReads != 4 || len(probed) != 2 {
		t.Fatalf("policy reads %d, membership reads %d, probed %v", busy.policyReads, busy.memberReads, probed)
	}

	// A route that stays unavailable past the join's deadline ends it with
	// the route's answer.
	stuck := routes(1 << 30)
	deadline, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	err := verifyJoinTransportAgainst(deadline, stuck, info, policy, probe, nil, nil)
	cancel()
	var status *enrollment.StatusError
	if !errors.As(err, &status) || !status.Unavailable() || stuck.memberReads != 0 {
		t.Fatalf("a route unavailable to the deadline: %v, membership reads %d", err, stuck.memberReads)
	}

	// Any other answer is not asked again.
	refused := routes(0)
	refused.failWith = &enrollment.StatusError{Code: http.StatusForbidden}
	if err := verifyJoinTransportAgainst(t.Context(), refused, info, policy, probe, nil, nil); !errors.As(err, &status) || status.Code != http.StatusForbidden || refused.policyReads != 1 {
		t.Fatalf("a refusal: %v, policy reads %d", err, refused.policyReads)
	}
}
