//go:build linux && dqlite

package app

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"gpuworks.ai/gpuworks/internal/server/cluster/identity"
)

// statusCertificate is the earliest expiry among the member certificates one
// member presented to this report (docs/adr/0119-member-certificate-renewal.md
// decision 6): the one its enrollment listener presents and the one its
// database process presents, which stays an earlier copy until that process
// restarts (decision 5). unread names each of the two that gave no
// certificate, with the reason; expires is zero when neither gave one.
type statusCertificate struct {
	expires time.Time
	unread  []string
}

// The reasons a certificate a member presents is not reported, besides the
// handshake failing.
var (
	errCertificateNotOfThisCluster = errors.New("not a member certificate of this cluster")
	errCertificateOfAnotherMember  = errors.New("another member's key")
	errCertificateOfAnotherHost    = errors.New("a certificate for another host")
)

// readPresentedCertificate reads the leaf a member presents on address. The
// leaf must be a member certificate of this cluster's authority: for the
// member key key when it is known, and otherwise for the host it was reached
// at. One that has expired is checked at a moment it was valid, so the
// report can say when it expired rather than only that the handshake failed.
// The expiry counts only once the handshake has completed, so the peer has
// proved it holds the certificate's key.
func readPresentedCertificate(ctx context.Context, address, key string, trust *identity.Trust, client tls.Certificate, timeout time.Duration) (time.Time, error) {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return time.Time{}, err
	}
	var expires time.Time
	config := &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{client},
		// Verification is replaced, not omitted: VerifyConnection holds the
		// leaf to the cluster authority read from this member's own files.
		InsecureSkipVerify: true, //nolint:gosec // see VerifyConnection
		VerifyConnection: func(state tls.ConnectionState) error {
			if len(state.PeerCertificates) == 0 {
				return errors.New("no certificate was presented")
			}
			leaf := state.PeerCertificates[0]
			at := time.Now()
			if !at.Before(leaf.NotAfter) {
				at = leaf.NotAfter.Add(-time.Second)
			}
			fingerprint, err := trust.VerifyMember(leaf, at)
			switch {
			case err != nil:
				return errCertificateNotOfThisCluster
			case key != "" && fingerprint != key:
				return errCertificateOfAnotherMember
			// Without the member key the leader reports, the host is all
			// that ties the certificate to this member; two members on one
			// host both pass it, which only happens with no leader to ask.
			case key == "" && leaf.VerifyHostname(host) != nil:
				return errCertificateOfAnotherHost
			}
			expires = leaf.NotAfter
			return nil
		},
	}
	dialCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	conn, err := (&tls.Dialer{Config: config}).DialContext(dialCtx, "tcp", address)
	if conn != nil {
		_ = conn.Close()
	}
	if err != nil {
		return time.Time{}, err
	}
	return expires, nil
}

// unreadReason is how a failed read is named on a member's line.
func unreadReason(err error) string {
	for _, known := range []error{errCertificateNotOfThisCluster, errCertificateOfAnotherMember, errCertificateOfAnotherHost} {
		if errors.Is(err, known) {
			return known.Error()
		}
	}
	return "no certificate read"
}

// certificateSource is one place a member presents its certificate, and why
// it is not asked when it is not.
type certificateSource struct {
	name, address, skip string
}

// certificatePlaces are the two places a member presents its certificate:
// its enrollment listener at listener and its database port at database.
func certificatePlaces(listener, listenerSkip, database, databaseSkip string) []certificateSource {
	return []certificateSource{
		{name: "enrollment listener", address: listener, skip: listenerSkip},
		{name: "database port", address: database, skip: databaseSkip},
	}
}

// observeCertificates reads, for every member, this one included, the
// certificates it presents on its enrollment listener and its database port,
// with this member's certificate and its cluster authority. A place whose
// port did not answer the earlier probe is not asked.
func (s *clusterStatus) observeCertificates(ctx context.Context, cfg Config, timeout time.Duration) {
	trust, client, why := statusCertificateTrust(cfg, *s)
	read := func(key string, sources []certificateSource) statusCertificate {
		var out statusCertificate
		for _, source := range sources {
			reason := source.skip
			switch {
			case reason != "":
			case why != "":
				reason = why
			case ctx.Err() != nil:
				reason = "not asked"
			default:
				expires, err := readPresentedCertificate(ctx, source.address, key, trust, client, timeout)
				if err == nil {
					if out.expires.IsZero() || expires.Before(out.expires) {
						out.expires = expires
					}
					continue
				}
				reason = unreadReason(err)
			}
			out.unread = append(out.unread, source.name+": "+reason)
		}
		return out
	}
	var listenerSkip, databaseSkip string
	switch {
	case s.enrollmentListen == "":
		listenerSkip = "not recorded"
	case !strings.HasSuffix(s.enrollment, ": listening"):
		listenerSkip = "not listening"
	}
	if s.database != "listening" {
		databaseSkip = s.database
	}
	own, err := statusMemberKeyFingerprint(s.cert, s.key)
	if err != nil {
		own = ""
	}
	s.certificate = read(own, certificatePlaces(s.enrollmentListen, listenerSkip, s.address, databaseSkip))
	for i := range s.peers {
		peer := &s.peers[i]
		listener, ok := enrollmentOriginAddress(peer.origin)
		switch {
		case !ok:
			listenerSkip = "not known"
		case peer.enrollment != "reached process":
			listenerSkip = peer.enrollment
		default:
			listenerSkip = ""
		}
		databaseSkip = ""
		if peer.database != "open" {
			databaseSkip = peer.database
		}
		peer.certificate = read(peer.key, certificatePlaces(listener, listenerSkip, peer.address, databaseSkip))
	}
}

// statusCertificateTrust is what this member reads the others' certificates
// with: its cluster authority and its own member certificate. why says what
// is missing when it cannot.
func statusCertificateTrust(cfg Config, s clusterStatus) (*identity.Trust, tls.Certificate, string) {
	const missing = "this member has no certificate to ask with"
	if s.clusterID == "not recorded" || s.pin == "" || len(s.cert) == 0 || len(s.key) == 0 {
		return nil, tls.Certificate{}, missing
	}
	ca, err := readStatusFile(filepath.Join(cfg.DataDir, enrollmentDirectory, "ca.pem"))
	if err != nil {
		return nil, tls.Certificate{}, "this member's cluster authority is not readable"
	}
	trust, err := identity.NewTrust(ca, s.clusterID, s.pin, time.Now().UTC())
	if err != nil {
		return nil, tls.Certificate{}, "this member's cluster authority is not valid"
	}
	client, err := tls.X509KeyPair(s.cert, s.key)
	if err != nil {
		return nil, tls.Certificate{}, missing
	}
	return trust, client, ""
}

// enrollmentOriginAddress is the host and port of an enrollment origin.
func enrollmentOriginAddress(origin string) (string, bool) {
	if origin == "" {
		return "", false
	}
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Hostname() == "" {
		return "", false
	}
	port := parsed.Port()
	if port == "" {
		port = "443"
	}
	return net.JoinHostPort(parsed.Hostname(), port), true
}

// formatCertificates writes one line per member: when the earliest
// certificate it presents expires, a warning once less than the renewal
// window is left (renewal starts there, so it has not succeeded), and
// "unknown" when no certificate of it was read.
func (s clusterStatus) formatCertificates(b *strings.Builder) {
	fmt.Fprintln(b, "Member certificates (earliest expiry each member presents; warn inside the last third of its lifetime, when it renews):")
	fmt.Fprintf(b, "  %d %s\n", s.id, s.certificate.line(s.observedAt))
	for _, peer := range s.peers {
		fmt.Fprintf(b, "  %d %s\n", peer.id, peer.certificate.line(s.observedAt))
	}
}

func (c statusCertificate) line(now time.Time) string {
	if c.expires.IsZero() {
		if len(c.unread) == 0 {
			return "unknown"
		}
		return "unknown (" + strings.Join(c.unread, "; ") + ")"
	}
	at := c.expires.UTC().Format(time.RFC3339)
	left := c.expires.Sub(now)
	var text string
	switch {
	case left <= 0:
		text = fmt.Sprintf("expired %s (%s ago) critical: it can only join again with a new invitation", at, wholeDays(-left))
	case left < identity.MemberRenewalWindow:
		text = fmt.Sprintf("%s (in %s) warn: its renewal has not succeeded", at, wholeDays(left))
	default:
		text = fmt.Sprintf("%s (in %s)", at, wholeDays(left))
	}
	if len(c.unread) != 0 {
		text += " (not read: " + strings.Join(c.unread, "; ") + ")"
	}
	return text
}

// wholeDays is d in whole days, rounded down.
func wholeDays(d time.Duration) string {
	if n := int(d.Hours() / 24); n != 1 {
		return fmt.Sprintf("%d days", n)
	}
	return "1 day"
}
