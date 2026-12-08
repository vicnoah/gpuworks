// Package proxy is the gateway of the fixture: the model list reaches a
// Tunneler field through the route table, the authentication does not.
package proxy

import (
	"context"
	"net"
	"net/http"
)

// Tunneler is how the gateway reaches an agent.
type Tunneler interface {
	OpenTunnel(ctx context.Context, node, dst string) (net.Conn, error)
	Online(node string) bool
}

// Proxy is the gateway.
type Proxy struct {
	hub    Tunneler
	routes *routeTable
	retry  *retryTransport
	keys   map[string]bool
	// transport dials through the hub, set from a local in New.
	transport *http.Transport
}

type routeTable struct {
	hub   Tunneler
	names []string
}

type retryTransport struct{ hub Tunneler }

// New builds the gateway.
func New(hub Tunneler) *Proxy {
	p := &Proxy{hub: hub, routes: &routeTable{hub: hub}, retry: &retryTransport{hub: hub}, keys: map[string]bool{}}
	t := &http.Transport{DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
		return p.hub.OpenTunnel(ctx, "n", addr)
	}}
	p.transport = t
	return p
}

// servedNames reads the hub: the fixture's model list reaches a Tunneler
// field through it.
func (t *routeTable) servedNames() []string {
	var out []string
	for _, n := range t.names {
		if t.hub.Online(n) {
			out = append(out, n)
		}
	}
	return out
}

// ModelsHandler lists the served names.
func (p *Proxy) ModelsHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !p.authenticate(w, r) {
			return
		}
		_ = p.routes.servedNames()
		_, _ = p.transport.RoundTrip(r)
	}
}

// authenticate reads only the keys; comparing the hub with nil is no use.
func (p *Proxy) authenticate(w http.ResponseWriter, r *http.Request) bool {
	if p.hub == nil {
		return false
	}
	return p.keys[r.Header.Get("Authorization")]
}

// Handler is the rest of the gateway, which may tunnel.
func (p *Proxy) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = p.retry.hub.OpenTunnel(r.Context(), "n", "d")
	})
}
