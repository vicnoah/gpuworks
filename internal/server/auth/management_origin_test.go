package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestManagementOriginFallbackBoundaries(t *testing.T) {
	const origin = "https://console.example:18800"
	proxies, _ := NewProxyTrust("192.0.2.20", nil)
	policy := SessionPolicy{Proxies: proxies, TrustedOrigins: []string{origin, "http://[::1]:18800"}}
	for _, tc := range []struct {
		name, origin, site       string
		untrusted, allow, secure bool
	}{
		{name: "unlisted same origin", origin: "https://another.example", site: "same-origin", allow: true, secure: true},
		{name: "configured origin without metadata", origin: origin, allow: true, secure: true},
		{name: "configured HTTP origin", origin: "http://[::1]:18800", allow: true},
		{name: "automatic from untrusted peer", origin: origin, site: "same-origin", untrusted: true},
		{name: "listed origin from untrusted peer", origin: origin, untrusted: true},
		{name: "explicitly cross-site even when listed", origin: origin, site: "cross-site"},
		{name: "same site is not same origin", origin: origin, site: "same-site"},
		{name: "other metadata is not consent", origin: origin, site: "none"},
		{name: "different port", origin: "https://console.example:18801"},
		{name: "different scheme", origin: "http://console.example:18800"},
		{name: "different host", origin: "https://sub.console.example:18800"},
		{name: "opaque origin", origin: "null", site: "same-origin"},
		{name: "malformed origin", origin: "https://console.example/a", site: "same-origin"},
		{name: "direct unchanged", origin: "http://backend:8800", untrusted: true, allow: true},
		{name: "direct same-site despite matching origin", origin: "http://backend:8800", site: "same-site", untrusted: true},
		{name: "command line unchanged", untrusted: true, allow: true},
		{name: "cross site without origin", site: "cross-site"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "http://backend:8800/api/v1/auth/login", nil)
			r.RemoteAddr = "192.0.2.20:12345"
			if tc.untrusted {
				r.RemoteAddr = "198.51.100.7:12345"
			}
			if tc.origin != "" {
				r.Header.Set("Origin", tc.origin)
			}
			if tc.site != "" {
				r.Header.Set("Sec-Fetch-Site", tc.site)
			}
			d := policy.CheckManagementOrigin(r)
			if d.Allowed != tc.allow || d.Secure != tc.secure {
				t.Fatalf("allowed = %t, secure = %t", d.Allowed, d.Secure)
			}
		})
	}
}

// The expose connector can reach the server on loopback while the browser
// addresses the public HTTPS entry. No forwarded authority or configured
// origin is available in this case.
func TestManagementOriginFallbackForSameHostConnector(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8800/api/v1/auth/login", nil)
	r.RemoteAddr = "127.0.0.1:51000"
	r.Header.Set("Origin", "https://console.example:18800")
	r.Header.Set("Sec-Fetch-Site", "same-origin")

	enabled := false
	proxies, _ := NewProxyTrust("", func() bool { return enabled })
	policy := SessionPolicy{Proxies: proxies}
	if policy.CheckManagementOrigin(r).Allowed {
		t.Fatal("disabled connector trusted the loopback request")
	}
	enabled = true
	if got := policy.CheckManagementOrigin(r); !got.Allowed || !got.Secure {
		t.Fatalf("enabled connector: allowed = %t, secure = %t", got.Allowed, got.Secure)
	}
}

func TestManagementOriginRejectsAmbiguousBrowserHeaders(t *testing.T) {
	proxies, _ := NewProxyTrust("127.0.0.1", nil)
	const origin = "https://console.example"
	policy := SessionPolicy{Proxies: proxies, TrustedOrigins: []string{origin}}
	for _, tc := range []struct {
		origins, sites []string
	}{
		{[]string{origin, "https://other.example"}, []string{"same-origin"}},
		{[]string{origin}, []string{"same-origin", "cross-site"}},
		{nil, []string{"cross-site, same-origin"}},
	} {
		r := httptest.NewRequest(http.MethodPost, "http://backend:8800/api/v1/auth/login", nil)
		r.RemoteAddr = "127.0.0.1:1234"
		for _, origin := range tc.origins {
			r.Header.Add("Origin", origin)
		}
		for _, site := range tc.sites {
			r.Header.Add("Sec-Fetch-Site", site)
		}
		if policy.CheckManagementOrigin(r).Allowed {
			t.Fatal("ambiguous browser headers passed the source check")
		}
	}
}

func TestForwardedManagementProxyTrustIsScopedToMemberForwards(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "http://backend:8800/api/v1/auth/login", nil)
	r.Header.Set("Origin", "https://console.example")
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	for _, tc := range []struct {
		name string
		ctx  context.Context
		want bool
	}{
		{"direct", r.Context(), false},
		{"TCP relay", WithRelayedPeer(r.Context(), "192.0.2.1"), false},
		{"member forward", WithForwardedClient(r.Context(), "198.51.100.3", "192.0.2.1", "http://backend:8800"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			marked := r.WithContext(WithForwardedManagementProxy(tc.ctx))
			if got := (SessionPolicy{}).CheckManagementOrigin(marked); got.Allowed != tc.want {
				t.Fatalf("origin allowed = %t, want %t", got.Allowed, tc.want)
			}
		})
	}
}
