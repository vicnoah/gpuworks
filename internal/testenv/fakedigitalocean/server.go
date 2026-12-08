// Package fakedigitalocean is a DigitalOcean API with in-memory state for
// tests: GPU droplets are created, listed, read, powered and deleted as
// through the real API (https://docs.digitalocean.com/reference/api/), with
// its authentication, paging, validation, settle times and error answers,
// but nothing is rented and no machine boots. A DigitalOcean cloud account
// whose endpoint is Server.URL drives it through the platform's own driver.
//
// Tests start it in process with Start; test/fake-digitalocean serves the
// same handler as a standalone process for runs on real hosts.
package fakedigitalocean

import (
	"errors"
	"net"
	"net/http"
	"time"
)

// Options configure one fake account. Zero values take the defaults.
type Options struct {
	// Token is the API token the account accepts (required).
	Token string
	// Listen is the address Start listens on; default 127.0.0.1:0.
	Listen string
	// Settle is how long a new droplet takes to become active and a power
	// action to complete; default 5s. Set a negative value for no wait.
	Settle time.Duration
	// DropletLimit is the account's droplet limit; default 25.
	DropletLimit int
	// Now is the clock settling is measured by; default time.Now.
	Now func() time.Time
}

func (o Options) withDefaults() (Options, error) {
	if o.Token == "" {
		return o, errors.New("fakedigitalocean: a token is required")
	}
	if o.Listen == "" {
		o.Listen = "127.0.0.1:0"
	}
	switch {
	case o.Settle == 0:
		o.Settle = 5 * time.Second
	case o.Settle < 0:
		o.Settle = 0
	}
	if o.DropletLimit == 0 {
		o.DropletLimit = 25
	}
	if o.DropletLimit < 1 {
		return o, errors.New("fakedigitalocean: the droplet limit must be at least 1")
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return o, nil
}

// NewHandler is the fake account as an http.Handler, for a caller that
// serves it itself.
func NewHandler(opts Options) (http.Handler, error) {
	opts, err := opts.withDefaults()
	if err != nil {
		return nil, err
	}
	return newAPI(opts), nil
}

// Server is a fake account served on a listener of its own. It is safe for
// concurrent use.
type Server struct {
	// URL is the account endpoint: http://<address>, no trailing slash.
	URL   string
	Token string
	api   *api
	srv   *http.Server
}

// Start serves a fresh fake account.
func Start(opts Options) (*Server, error) {
	opts, err := opts.withDefaults()
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", opts.Listen)
	if err != nil {
		return nil, err
	}
	a := newAPI(opts)
	s := &Server{URL: "http://" + ln.Addr().String(), Token: opts.Token, api: a,
		srv: &http.Server{Handler: a, ReadHeaderTimeout: 10 * time.Second}}
	go func() { _ = s.srv.Serve(ln) }()
	return s, nil
}

// Close stops serving; requests in flight are cut off.
func (s *Server) Close() error { return s.srv.Close() }

// Account is the body of POST /api/v1/providers that adds this fake as a
// DigitalOcean account.
func (s *Server) Account(name string) map[string]string {
	return map[string]string{"kind": "digitalocean", "name": name, "api_key": s.Token, "endpoint": s.URL}
}

// Droplet is what the account holds of one droplet.
type Droplet struct {
	ID       int64
	Name     string
	Status   string // new | active | off
	Region   string
	Size     string
	PublicIP string // empty while new
	Tags     []string
}

// Droplets is the account's droplets now, in creation order. Settling has
// no timer of its own: a droplet's status is brought up to Options.Now
// whenever it is read, here or through the API.
func (s *Server) Droplets() []Droplet {
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	now := s.api.now()
	out := make([]Droplet, 0, len(s.api.droplets))
	for _, d := range s.api.droplets {
		d.settle(now)
		item := Droplet{ID: d.ID, Name: d.Name, Status: d.Status, Region: d.Region, Size: d.Size.Slug, Tags: append([]string(nil), d.Tags...)}
		if d.Status != "new" {
			item.PublicIP = d.PublicIP
		}
		out = append(out, item)
	}
	return out
}

// Created is how many droplets named name the account has created, deleted
// ones included: a create the platform repeated shows here even after the
// duplicate was released.
func (s *Server) Created(name string) int {
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	return s.api.created[name]
}

// Requests are the API requests answered so far, in order of completion.
func (s *Server) Requests() []Request {
	s.api.logMu.Lock()
	defer s.api.logMu.Unlock()
	return append([]Request(nil), s.api.requests...)
}

// QueueFault answers the next matching requests with the fault.
func (s *Server) QueueFault(f Fault) error {
	if err := f.validate(); err != nil {
		return err
	}
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	s.api.faults = append(s.api.faults, f)
	return nil
}

// ClearFaults drops the faults not yet used.
func (s *Server) ClearFaults() {
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	s.api.faults = nil
}
