package enrollment

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"testing"
)

// The member routes a join reads its transport policy, membership and
// origin registration through answer 503 while their authorization write
// cannot commit, with the bodies the server's handlers write. Each request
// reports that as an unavailable StatusError, which is what the join asks
// again on (GWKS-1036); a refusal (403) is not unavailable.
func TestJoinMemberRequestsReportAnUnavailableRoute(t *testing.T) {
	bodies := map[string]string{
		TransportPolicyPath:         "transport authorization snapshot unavailable",
		ClusterMembershipPath:       "cluster membership unavailable",
		ClusterEnrollmentOriginPath: "enrollment origin unavailable",
	}
	for _, code := range []int{http.StatusServiceUnavailable, http.StatusForbidden} {
		f := transportPolicyEndpoint(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, known := bodies[r.URL.Path]
			if r.Method != http.MethodPost || !known {
				t.Errorf("unexpected member request: %s %s", r.Method, r.URL.Path)
			}
			http.Error(w, body, code)
		}))
		served := sha256.Sum256(f.server.Certificate().RawSubjectPublicKeyInfo)
		cert, key := catalogMember(t, f)
		client := f.client(t)
		_, policyErr := client.FetchTransportPolicy(t.Context(), cert, key)
		_, membersErr := client.FetchClusterMembership(t.Context(), cert, key)
		_, _, keyedErr := client.FetchClusterMembershipWithPeerKey(t.Context(), cert, key)
		originErr := client.RegisterClusterEnrollmentOrigin(t.Context(), cert, key, "https://127.0.0.1:9910", hex.EncodeToString(served[:]))
		for name, err := range map[string]error{"transport policy": policyErr, "membership": membersErr, "keyed membership": keyedErr, "origin": originErr} {
			var status *StatusError
			if !errors.As(err, &status) || status.Code != code || status.Unavailable() != (code == http.StatusServiceUnavailable) {
				t.Errorf("%s answered HTTP %d: err = %v", name, code, err)
			}
		}
	}
}
