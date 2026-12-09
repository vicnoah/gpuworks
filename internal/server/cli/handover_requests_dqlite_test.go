//go:build linux && dqlite && hamatrix

package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
)

// try sends one API request through the live members in order; any member
// forwards business to the leader. The first answer is the one the caller
// gets: a request goes on to the next member only when it got no answer at
// all (resendable; a POST only when it never left, refusedOrNeverSent) or a
// 503 that names why and when to ask again. A bare 503 (GWKS-799), a 5xx or
// any other status from one member is therefore never hidden behind another
// member's success. The error holds every answer up to the one that stopped
// it. Setup that should outlast any answer loops over try (api, retrySetup).
func (c *handoverCluster) try(method, path string, body any, want int, out any) error {
	var errs []error
	for _, m := range c.live() {
		err := c.tryOn(m, method, path, body, want, out)
		if err == nil {
			return nil
		}
		errs = append(errs, err)
		if !resendable(err) || method == http.MethodPost && !refusedOrNeverSent(err) {
			break
		}
	}
	if len(errs) == 0 {
		return errNoMemberLive
	}
	return errors.Join(errs...)
}

// errNoMemberLive is try's error when it found no live member to send to:
// the request never went out.
var errNoMemberLive = errors.New("no member is live")

// resendable reports whether a request that got err from one member may be
// sent to another: it got no answer at all (the member went or lost its
// connection), or a 503 that names why it was refused and when to ask again.
func resendable(err error) bool {
	var status *handoverStatusError
	if errors.As(err, &status) {
		return status.code == http.StatusServiceUnavailable && status.refused
	}
	var transport *url.Error
	return errors.As(err, &transport)
}

// refusedOrNeverSent reports whether a POST that got err may go to another
// member without creating twice: it was refused with a reason (nothing was
// committed), or it never left, its connection refused or never made. A
// POST that went and got no answer may have been committed, so try stops at
// it and the caller sees the lost answer.
func refusedOrNeverSent(err error) bool {
	var status *handoverStatusError
	if errors.As(err, &status) {
		return status.code == http.StatusServiceUnavailable && status.refused
	}
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial"
}

// handoverStatusError is a member's answer with a status other than the one
// asked for.
type handoverStatusError struct {
	method, path, member string
	code                 int
	body                 []byte
	// refused says the answer names why the member refused it and when to
	// ask again (proto.RefusalHeader or Retry-After): the "not here, now"
	// a client may send again.
	refused bool
	// refusal and retryAfter are those headers as answered; took is how
	// long the answer took. Every record of an answer carries them, so a
	// judge tells a refusal from a raw driver error (GWKS-799) and from a
	// documented "cannot commit" answer.
	refusal, retryAfter string
	took                time.Duration
}

func (e *handoverStatusError) Error() string {
	return fmt.Sprintf("%s %s through %s: %d after %s (refusal %q, Retry-After %q) %s", e.method, e.path, e.member, e.code, e.took.Round(time.Millisecond), e.refusal, e.retryAfter, e.body)
}

// refusedOnly reports whether every member that answered err's request
// refused it with a 503 that names a reason or a time to ask again, and at
// least one did.
func refusedOnly(err error) bool {
	if !onlyAnswered(err, http.StatusServiceUnavailable) {
		return false
	}
	var answers []*handoverStatusError
	var walk func(error)
	walk = func(err error) {
		if joined, ok := err.(interface{ Unwrap() []error }); ok {
			for _, e := range joined.Unwrap() {
				walk(e)
			}
			return
		}
		var status *handoverStatusError
		if errors.As(err, &status) {
			answers = append(answers, status)
		}
	}
	walk(err)
	for _, a := range answers {
		if !a.refused {
			return false
		}
	}
	return len(answers) > 0
}

// onlyAnswered reports whether every member that answered err's request
// answered code, and at least one did; members that did not answer at all
// are not counted.
func onlyAnswered(err error, code int) bool {
	var answers []*handoverStatusError
	var walk func(error)
	walk = func(err error) {
		if joined, ok := err.(interface{ Unwrap() []error }); ok {
			for _, e := range joined.Unwrap() {
				walk(e)
			}
			return
		}
		var status *handoverStatusError
		if errors.As(err, &status) {
			answers = append(answers, status)
		}
	}
	walk(err)
	for _, a := range answers {
		if a.code != code {
			return false
		}
	}
	return len(answers) > 0
}

// retryUnavailable sends a request a cell is judged on, again for up to
// bound while every member that answers refuses it with a reason and a time
// to ask again (refusedOnly): a member still starting, or one that does not
// lead. Any other answer from any member, a 503 without a refusal reason
// among them, is the answer the cell gets (try stops at it; GWKS-799: such
// a 503 does not tell a client it may send again). A POST that went out and
// got no answer is never sent again (lostPOST).
func (c *handoverCluster) retryUnavailable(method, path string, body any, want int, out any, bound time.Duration) error {
	for deadline := time.Now().Add(bound); ; time.Sleep(2 * time.Second) {
		err := c.try(method, path, body, want, out)
		if err == nil || !refusedOnly(err) || lostPOST(method, err) || time.Now().After(deadline) {
			return err
		}
	}
}

// lostPOST reports whether a POST that got err went out to a member and got
// no answer: it may have been committed, so it is not sent again, whatever
// the round's other members answered. refusedOnly and onlyAnswered count
// only the members that answered, so a round of a refusal and a lost answer
// would pass them.
func lostPOST(method string, err error) bool {
	if method != http.MethodPost {
		return false
	}
	lost := false
	var walk func(error)
	walk = func(err error) {
		if joined, ok := err.(interface{ Unwrap() []error }); ok {
			for _, e := range joined.Unwrap() {
				walk(e)
			}
			return
		}
		// Anything but a whole answer, a refusal, a dial that failed or no
		// live member is lost: the POST may have gone out, and an answer
		// whose body was cut (it fails to decode) may follow a commit.
		var status *handoverStatusError
		if !refusedOrNeverSent(err) && !errors.As(err, &status) && !errors.Is(err, errNoMemberLive) {
			lost = true
		}
	}
	walk(err)
	return lost
}

// retrySetup sends a request that sets a row up or cleans one up, not one a
// cell is judged on, again for up to bound while every member answers 503,
// whatever the reason; each 503 is logged with logf (t.Logf, or a
// collector for a goroutine that may outlive its test) so the run keeps
// it. A DELETE answered 404 after a 503 is done: the first may have
// committed before its answer was lost. A POST that went out and got no
// answer is not sent again (lostPOST): a second create is not setup.
func (c *handoverCluster) retrySetup(logf func(format string, args ...any), method, path string, body any, want int, out any, bound time.Duration) error {
	sent503 := false
	for deadline := time.Now().Add(bound); ; time.Sleep(2 * time.Second) {
		err := c.try(method, path, body, want, out)
		if err != nil && sent503 && method == http.MethodDelete && onlyAnswered(err, http.StatusNotFound) {
			return nil
		}
		if err == nil || !onlyAnswered(err, http.StatusServiceUnavailable) || lostPOST(method, err) || time.Now().After(deadline) {
			return err
		}
		sent503 = true
		logf("setup or cleanup %s %s: every member answered 503, sending it again: %v", method, path, err)
	}
}

// tryOn sends one API request to member m; want 0 takes any 2xx.
func (c *handoverCluster) tryOn(m *clusterServeMember, method, path string, body any, want int, out any) error {
	var payload []byte
	if body != nil {
		payload, _ = json.Marshal(body)
	}
	req, err := http.NewRequest(method, "http://"+m.http+path, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	sent := time.Now()
	resp, err := handoverHTTP.Do(req)
	if err != nil {
		return err
	}
	data, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if want == 0 && (resp.StatusCode < 200 || resp.StatusCode > 299) || want != 0 && resp.StatusCode != want {
		refusal, retryAfter := resp.Header.Get(proto.RefusalHeader), resp.Header.Get("Retry-After")
		return &handoverStatusError{method: method, path: path, member: m.name, code: resp.StatusCode, body: bytes.TrimSpace(data),
			refused: refusal != "" || retryAfter != "", refusal: refusal, retryAfter: retryAfter, took: time.Since(sent)}
	}
	if out != nil && len(data) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("%s %s: %w: %s", method, path, err, data)
		}
	}
	return nil
}

var handoverHTTP = &http.Client{Timeout: 30 * time.Second}

// api is try repeated until it answers want, for up to a minute: it sets up
// a scenario's state, not the work a cell judges, and around a leader change
// a member can refuse until it observes the new leader.
func (c *handoverCluster) api(t *testing.T, method, path string, body any, want int, out any) {
	t.Helper()
	if err := c.apiWithin(method, path, body, want, out, time.Minute); err != nil {
		t.Fatal(err)
	}
}

// apiWithin is api for up to bound, returning the last error. A POST that
// went out and got no answer is not sent again (lostPOST): it may have
// created what it asked for, and a second one would leave two.
func (c *handoverCluster) apiWithin(method, path string, body any, want int, out any, bound time.Duration) error {
	var err error
	for deadline := time.Now().Add(bound); time.Now().Before(deadline); time.Sleep(250 * time.Millisecond) {
		if err = c.try(method, path, body, want, out); err == nil || lostPOST(method, err) {
			return err
		}
	}
	return err
}

// noDataWithin is how soon a 503 without a refusal reason must be answered
// for the round to have no data on the cell rather than fail it: too soon
// to tell a request the event lost from one the member never served.
const noDataWithin = 5 * time.Second

// noData is a check's outcome when the round tells nothing about its cell:
// the cell is neither passed nor failed, and the record says why.
type noData struct{ err error }

func (n noData) Error() string { return "NO-DATA: " + n.err.Error() }

func (n noData) Unwrap() error { return n.err }
