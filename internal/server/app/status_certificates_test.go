//go:build linux && dqlite

package app

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/cluster/identity"
	"gpuworks.ai/gpuworks/internal/server/enrollment"
)

// statusCertificateCluster is one cluster authority and the member
// certificates a status test presents, issued as the cluster issues them.
type statusCertificateCluster struct {
	id, pin string
	ca      []byte
	now     time.Time
	// back is an authority whose certificates were issued in the past, for
	// a certificate that has already expired.
	authority, back *identity.Authority
}

func newStatusCertificateCluster(t *testing.T) *statusCertificateCluster {
	t.Helper()
	c := &statusCertificateCluster{id: strings.Repeat("c", 32), now: time.Now().UTC()}
	// The authority dates from before the expired certificate was issued.
	issuedBack := c.now.AddDate(0, 0, -200)
	ca, caKey, err := identity.NewAuthority(c.id, issuedBack)
	if err != nil {
		t.Fatal(err)
	}
	if c.pin, err = identity.CertificateFingerprint(ca); err != nil {
		t.Fatal(err)
	}
	c.ca = ca
	if c.authority, err = identity.LoadAuthority(ca, caKey, c.id, c.pin, c.now); err != nil {
		t.Fatal(err)
	}
	if c.back, err = identity.LoadAuthority(ca, caKey, c.id, c.pin, issuedBack); err != nil {
		t.Fatal(err)
	}
	return c
}

// memberKey is a member's key and the fingerprint the cluster admits it by.
func (c *statusCertificateCluster) memberKey(t *testing.T) ([]byte, string) {
	t.Helper()
	key, err := identity.NewMemberKey()
	if err != nil {
		t.Fatal(err)
	}
	csr, err := identity.NewMemberCSR(key)
	if err != nil {
		t.Fatal(err)
	}
	fingerprint, err := identity.CSRKeyFingerprint(csr)
	if err != nil {
		t.Fatal(err)
	}
	return key, fingerprint
}

// issue is a certificate for key at address that lasts lifetime from now,
// or, with back, that was issued 200 days ago.
func (c *statusCertificateCluster) issue(t *testing.T, key []byte, fingerprint, address string, lifetime time.Duration, back bool) []byte {
	t.Helper()
	csr, err := identity.NewMemberCSR(key)
	if err != nil {
		t.Fatal(err)
	}
	authority, at := c.authority, c.now
	if back {
		authority, at = c.back, c.now.AddDate(0, 0, -200)
	}
	certificate, err := authority.IssueMember(csr, fingerprint, address, at, lifetime)
	if err != nil {
		t.Fatal(err)
	}
	return certificate
}

// present serves TLS on listener with certificate and the authority, as a
// member's enrollment listener and database port do, completing each
// handshake and closing.
func (c *statusCertificateCluster) present(t *testing.T, listener net.Listener, certificate, key []byte) {
	t.Helper()
	pair, err := tls.X509KeyPair(append(append([]byte{}, certificate...), c.ca...), key)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(c.ca)
	server := tls.NewListener(listener, &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{pair}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: pool})
	t.Cleanup(func() { _ = server.Close() })
	go func() {
		for {
			conn, err := server.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
				_ = conn.(*tls.Conn).Handshake()
			}()
		}
	}()
}

func listenStatusPort(t *testing.T) net.Listener {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	return listener
}

// cluster-status reports, for every member, when the earliest certificate it
// presents expires, read from the certificates the members present now
// (ADR 0119 decision 6):
//
//   - member 1, this one: its listener presents a renewed certificate but
//     its database process still the earlier copy, which is the one to
//     report, inside the renewal window and so a warning;
//
//   - member 2 presents a current certificate on both;
//
//   - member 3 answers on neither port, so its expiry is unknown and the
//     line says why, rather than a blank or a zero time;
//
//   - member 4's listener presents another member's key, which is not its
//     certificate, and its database port one that has expired;
//
//   - member 5 presents certificates of another cluster's authority, one
//     current and one expired, neither of which counts.
//
//     CGO_ENABLED=0 go test -tags=dqlite,nosqlite3 ./internal/server/app -count=1 -run '^TestStatusReportsEachMembersCertificateExpiry$' -v
func TestStatusReportsEachMembersCertificateExpiry(t *testing.T) {
	c := newStatusCertificateCluster(t)
	selfListen, selfDatabase := listenStatusPort(t), listenStatusPort(t)
	twoListen, twoDatabase := listenStatusPort(t), listenStatusPort(t)
	fourListen, fourDatabase := listenStatusPort(t), listenStatusPort(t)
	threeListen, threeDatabase := closedStatusPort(t), closedStatusPort(t)

	selfKey, selfFingerprint := c.memberKey(t)
	selfCert := c.issue(t, selfKey, selfFingerprint, selfDatabase.Addr().String(), identity.MemberLifetime, false)
	c.present(t, selfListen, selfCert, selfKey)
	earlier := c.issue(t, selfKey, selfFingerprint, selfDatabase.Addr().String(), 100*24*time.Hour, false)
	c.present(t, selfDatabase, earlier, selfKey)

	twoKey, twoFingerprint := c.memberKey(t)
	twoCert := c.issue(t, twoKey, twoFingerprint, twoDatabase.Addr().String(), identity.MemberLifetime, false)
	c.present(t, twoListen, twoCert, twoKey)
	c.present(t, twoDatabase, twoCert, twoKey)

	fourKey, fourFingerprint := c.memberKey(t)
	c.present(t, fourListen, twoCert, twoKey)
	expired := c.issue(t, fourKey, fourFingerprint, fourDatabase.Addr().String(), 100*24*time.Hour, true)
	c.present(t, fourDatabase, expired, fourKey)
	_, threeFingerprint := c.memberKey(t)

	other := newStatusCertificateCluster(t)
	fiveListen, fiveDatabase := listenStatusPort(t), listenStatusPort(t)
	fiveKey, fiveFingerprint := other.memberKey(t)
	other.present(t, fiveListen, other.issue(t, fiveKey, fiveFingerprint, fiveDatabase.Addr().String(), identity.MemberLifetime, false), fiveKey)
	other.present(t, fiveDatabase, other.issue(t, fiveKey, fiveFingerprint, fiveDatabase.Addr().String(), 100*24*time.Hour, true), fiveKey)

	root := writeStatusRaft(t, statusIdentity(1, selfDatabase.Addr().String(), 0), statusMembers(
		statusIdentity(1, selfDatabase.Addr().String(), 0),
		statusIdentity(2, twoDatabase.Addr().String(), 0),
		statusIdentity(3, threeDatabase, 0),
		statusIdentity(4, fourDatabase.Addr().String(), 0),
		statusIdentity(5, fiveDatabase.Addr().String(), 0),
	), map[string]string{"dqlite-lock": ""})
	materials := filepath.Join(root, "cluster-enrollment")
	if err := os.Mkdir(materials, 0o700); err != nil {
		t.Fatal(err)
	}
	config := `{"cluster_id":"` + c.id + `","ca_fingerprint":"` + c.pin + `","protocol":1,"listen_address":"` + selfListen.Addr().String() + `","public_url":"https://` + selfListen.Addr().String() + `"}`
	for name, data := range map[string][]byte{"config.json": []byte(config), "ca.pem": c.ca, "server.pem": selfCert, "server.key": selfKey} {
		if err := os.WriteFile(filepath.Join(materials, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	previousFetch, previousStalls := statusQuorumFetch, statusStallsAsk
	statusQuorumFetch = func(context.Context, clusterStatus, time.Duration) (enrollment.ClusterQuorumFacts, bool) {
		return enrollment.ClusterQuorumFacts{LeaderID: 2, Term: 3, Index: 9, ConfigurationIndex: 4, Members: []enrollment.ClusterMember{
			{ID: 1, Address: selfDatabase.Addr().String(), Role: "voter", KeyFingerprint: selfFingerprint, EnrollmentOrigin: "https://" + selfListen.Addr().String()},
			{ID: 2, Address: twoDatabase.Addr().String(), Role: "voter", KeyFingerprint: twoFingerprint, EnrollmentOrigin: "https://" + twoListen.Addr().String()},
			{ID: 3, Address: threeDatabase, Role: "voter", KeyFingerprint: threeFingerprint, EnrollmentOrigin: "https://" + threeListen},
			{ID: 4, Address: fourDatabase.Addr().String(), Role: "voter", KeyFingerprint: fourFingerprint, EnrollmentOrigin: "https://" + fourListen.Addr().String()},
			{ID: 5, Address: fiveDatabase.Addr().String(), Role: "voter", KeyFingerprint: fiveFingerprint, EnrollmentOrigin: "https://" + fiveListen.Addr().String()},
		}}, true
	}
	statusStallsAsk = func(context.Context, clusterStatus, string, string, time.Duration) statusStalls {
		return statusStalls{unknown: "not asked"}
	}
	t.Cleanup(func() { statusQuorumFetch, statusStallsAsk = previousFetch, previousStalls })

	text, err := ObserveClusterStatus(context.Background(), Config{DataDir: root}, "", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	day := func(at time.Time) string { return at.UTC().Format(time.RFC3339) }
	notAfter := func(certificate []byte) time.Time {
		t.Helper()
		block, _ := pem.Decode(certificate)
		if block == nil {
			t.Fatal("not a PEM certificate")
		}
		leaf, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			t.Fatal(err)
		}
		return leaf.NotAfter
	}
	for _, want := range []string{
		"Member certificates (earliest expiry each member presents; warn inside the last third of its lifetime, when it renews):\n",
		"  1 " + day(notAfter(earlier)) + " (in 99 days) warn: its renewal has not succeeded\n",
		"  2 " + day(notAfter(twoCert)) + " (in 364 days)\n",
		"  3 unknown (enrollment listener: refused; database port: connection refused)\n",
		"  4 expired " + day(notAfter(expired)) + " (100 days ago) critical: it can only join again with a new invitation (not read: enrollment listener: another member's key)\n",
		"  5 unknown (enrollment listener: not a member certificate of this cluster; database port: not a member certificate of this cluster)\n",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("status lacks %q\n%s", want, text)
		}
	}
}

// A member's line, for each way its expiry stands against the renewal
// window: well before it, inside it, past it, and with nothing read.
func TestStatusCertificateLineAgainstTheRenewalWindow(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	window := identity.MemberRenewalWindow
	for _, tc := range []struct {
		name string
		c    statusCertificate
		want string
	}{
		{"current", statusCertificate{expires: now.Add(300 * 24 * time.Hour)}, "2027-10-03T12:00:00Z (in 300 days)"},
		{"just outside the window", statusCertificate{expires: now.Add(window)}, now.Add(window).Format(time.RFC3339) + " (in 121 days)"},
		{"just inside the window", statusCertificate{expires: now.Add(window - time.Minute)}, now.Add(window-time.Minute).Format(time.RFC3339) + " (in 121 days) warn: its renewal has not succeeded"},
		{"expired", statusCertificate{expires: now.Add(-36 * time.Hour)}, "expired 2026-12-06T00:00:00Z (1 day ago) critical: it can only join again with a new invitation"},
		{"nothing read", statusCertificate{unread: []string{"database port: no certificate read"}}, "unknown (database port: no certificate read)"},
		{"never asked", statusCertificate{}, "unknown"},
	} {
		if got := tc.c.line(now); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// Without the member key the leader reports (the database ports' own answer
// names none), a certificate counts only for the host it was reached at: a
// member certificate of this cluster for another host is not this member's.
//
//	CGO_ENABLED=0 go test -tags=dqlite,nosqlite3 ./internal/server/app -count=1 -run '^TestStatusCertificateWithoutAKeyIsHeldToItsHost$' -v
func TestStatusCertificateWithoutAKeyIsHeldToItsHost(t *testing.T) {
	c := newStatusCertificateCluster(t)
	selfKey, selfFingerprint := c.memberKey(t)
	client, err := tls.X509KeyPair(c.issue(t, selfKey, selfFingerprint, "127.0.0.1:1", identity.MemberLifetime, false), selfKey)
	if err != nil {
		t.Fatal(err)
	}
	trust, err := identity.NewTrust(c.ca, c.id, c.pin, c.now)
	if err != nil {
		t.Fatal(err)
	}
	key, fingerprint := c.memberKey(t)
	here, elsewhere := listenStatusPort(t), listenStatusPort(t)
	c.present(t, here, c.issue(t, key, fingerprint, here.Addr().String(), identity.MemberLifetime, false), key)
	c.present(t, elsewhere, c.issue(t, key, fingerprint, "127.0.0.2:1", identity.MemberLifetime, false), key)

	if _, err := readPresentedCertificate(context.Background(), here.Addr().String(), "", trust, client, time.Second); err != nil {
		t.Fatalf("a certificate for the host it was reached at: %v", err)
	}
	_, err = readPresentedCertificate(context.Background(), elsewhere.Addr().String(), "", trust, client, time.Second)
	if got := unreadReason(err); got != "a certificate for another host" {
		t.Fatalf("a certificate for another host: %q (%v)", got, err)
	}
	_, err = readPresentedCertificate(context.Background(), here.Addr().String(), selfFingerprint, trust, client, time.Second)
	if got := unreadReason(err); got != "another member's key" {
		t.Fatalf("the expected key is another member's: %q (%v)", got, err)
	}
}
