package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// The files cert writes into its directory. The CA's key stays beside it so
// a later cert run for another host signs with the same CA, and a host that
// trusts ca.pem once trusts every hub certificate issued from it.
const (
	caCertFile = "ca.pem"
	caKeyFile  = "ca-key.pem"
	certFile   = "cert.pem"
	keyFile    = "key.pem"
)

// certValidity is how long the CA and the hub certificates are valid: a
// test fixture's, long enough not to expire under a soak.
const certValidity = 2 * 365 * 24 * time.Hour

// issueCert writes a hub certificate for hosts (names or IP addresses) into
// dir, signed by the CA in dir, which it creates first when dir has none.
// It returns the CA's path.
func issueCert(dir string, hosts []string, now time.Time) (string, error) {
	if len(hosts) == 0 {
		return "", errors.New("no host to issue the certificate for")
	}
	for _, host := range hosts {
		// A name or an address, as clients put it in a URL without the
		// port: "hub.example:8890" or "[::1]" would become a name no client
		// ever checks against.
		if net.ParseIP(host) == nil && strings.ContainsAny(host, ":[]/ ") {
			return "", fmt.Errorf("%q is not a host name or an IP address (leave out the port and brackets)", host)
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	caCert, caKey, err := loadOrCreateCA(dir, now)
	if err != nil {
		return "", err
	}
	if !now.Before(caCert.NotAfter) {
		return "", fmt.Errorf("the CA in %s expired at %s: move %s and %s away to make a new one, and trust the new ca.pem", dir, caCert.NotAfter.Format(time.RFC3339), caCertFile, caKeyFile)
	}
	notAfter := now.Add(certValidity)
	if notAfter.After(caCert.NotAfter) {
		// A certificate outliving its CA would stop verifying silently.
		notAfter = caCert.NotAfter
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", err
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial(),
		Subject:      pkix.Name{CommonName: hosts[0]},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	for _, host := range hosts {
		if ip := net.ParseIP(host); ip != nil {
			tmpl.IPAddresses = append(tmpl.IPAddresses, ip)
		} else {
			tmpl.DNSNames = append(tmpl.DNSNames, host)
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, caCert, &key.PublicKey, caKey)
	if err != nil {
		return "", err
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return "", err
	}
	if err := writePEM(filepath.Join(dir, keyFile), "EC PRIVATE KEY", keyDER, 0o600); err != nil {
		return "", err
	}
	if err := writePEM(filepath.Join(dir, certFile), "CERTIFICATE", der, 0o644); err != nil {
		return "", err
	}
	return filepath.Join(dir, caCertFile), nil
}

func loadOrCreateCA(dir string, now time.Time) (*x509.Certificate, *ecdsa.PrivateKey, error) {
	certPath, keyPath := filepath.Join(dir, caCertFile), filepath.Join(dir, caKeyFile)
	certPEM, certErr := os.ReadFile(certPath)
	keyPEM, keyErr := os.ReadFile(keyPath)
	switch {
	case certErr == nil && keyErr == nil:
		cert, err := parsePEM(certPEM, "CERTIFICATE", x509.ParseCertificate)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", certPath, err)
		}
		key, err := parsePEM(keyPEM, "EC PRIVATE KEY", x509.ParseECPrivateKey)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", keyPath, err)
		}
		return cert, key, nil
	case !errors.Is(certErr, os.ErrNotExist) || !errors.Is(keyErr, os.ErrNotExist):
		// One of the two without the other, or unreadable: a CA hosts may
		// already trust must not be replaced behind their back.
		return nil, nil, fmt.Errorf("%s needs both %s and %s or neither (%v, %v)", dir, caCertFile, caKeyFile, certErr, keyErr)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial(),
		Subject:               pkix.Name{CommonName: "fake-modelhub test CA"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(certValidity),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLenZero:        true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, nil, err
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, nil, err
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, nil, err
	}
	if err := writePEM(keyPath, "EC PRIVATE KEY", keyDER, 0o600); err != nil {
		return nil, nil, err
	}
	if err := writePEM(certPath, "CERTIFICATE", der, 0o644); err != nil {
		return nil, nil, err
	}
	return cert, key, nil
}

func parsePEM[T any](raw []byte, kind string, parse func([]byte) (T, error)) (T, error) {
	block, _ := pem.Decode(raw)
	if block == nil || block.Type != kind {
		var zero T
		return zero, fmt.Errorf("no %s block", kind)
	}
	return parse(block.Bytes)
}

// writePEM replaces path through a temporary file, so a reader never sees
// half a file, and with mode even when path existed with another one.
func writePEM(path, kind string, der []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der})); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func serial() *big.Int {
	n, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		panic(err)
	}
	return n
}

// splitHosts reads the comma-separated --hosts list.
func splitHosts(list string) []string {
	var hosts []string
	for _, host := range strings.Split(list, ",") {
		if host = strings.TrimSpace(host); host != "" {
			hosts = append(hosts, host)
		}
	}
	return hosts
}
