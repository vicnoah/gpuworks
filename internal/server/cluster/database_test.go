package cluster

import (
	"crypto/tls"
	"crypto/x509"
	"testing"
)

func TestDatabaseConfigRejectsUnprotectedTransport(t *testing.T) {
	base := DatabaseConfig{Dir: t.TempDir(), Address: "127.0.0.1:19000", Name: "gpuworks.db"}
	if err := base.validate(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		change func(*DatabaseConfig)
	}{
		{"public-listener", func(c *DatabaseConfig) { c.Address = "192.0.2.1:19000" }},
		{"public-seed", func(c *DatabaseConfig) { c.Seeds = []string{"192.0.2.1:19000"} }},
		{"wildcard", func(c *DatabaseConfig) { c.Address = ":19000" }},
		{"ephemeral-address", func(c *DatabaseConfig) { c.Address = "127.0.0.1:0" }},
		{"unsafe-name", func(c *DatabaseConfig) { c.Name = "../gpuworks.db" }},
		{"half-tls", func(c *DatabaseConfig) { c.DialTLS = &tls.Config{MinVersion: tls.VersionTLS13} }},
		{"unverified-tls", func(c *DatabaseConfig) {
			c.DialTLS = &tls.Config{InsecureSkipVerify: true}
			c.ListenTLS = &tls.Config{}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := base
			tc.change(&cfg)
			if err := cfg.validate(); err == nil {
				t.Fatal("unsafe configuration accepted")
			}
		})
	}
}

func TestDatabaseConfigRejectsUnspecifiedTLSAddress(t *testing.T) {
	for _, address := range []string{"0.0.0.0:19000", "[::]:19000", "224.0.0.1:19000"} {
		cfg := DatabaseConfig{Dir: t.TempDir(), Address: address, Name: "gpuworks.db",
			ListenTLS: &tls.Config{MinVersion: tls.VersionTLS13, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: x509.NewCertPool()},
			DialTLS:   &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: x509.NewCertPool()},
		}
		if err := cfg.validate(); err == nil {
			t.Fatalf("accepted non-member address %s", address)
		}
	}
}

// A database process run as another account serves only a single member
// without transport: the transport files this process writes would be
// unreadable to it (docs/adr/0107).
func TestDatabaseConfigRefusesRunAsWithTransportOrSeeds(t *testing.T) {
	base := DatabaseConfig{Dir: t.TempDir(), Address: "127.0.0.1:9001", Name: "gpuworks.db", RunAs: &HelperAccount{UID: 990, GID: 991}}
	if err := base.validate(); err != nil {
		t.Fatalf("single member run as another account: %v", err)
	}
	seeded := base
	seeded.Seeds = []string{"127.0.0.1:9002"}
	if err := seeded.validate(); err == nil {
		t.Fatal("accepted seeds for a database process run as another account")
	}
	secured := base
	secured.ListenTLS, secured.DialTLS = &tls.Config{}, &tls.Config{}
	if err := secured.validate(); err == nil {
		t.Fatal("accepted transport for a database process run as another account")
	}
}
