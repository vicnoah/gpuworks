//go:build linux && dqlite

package app

import (
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	agentconn "gpuworks.ai/gpuworks/internal/agent/conn"
	"gpuworks.ai/gpuworks/internal/agent/gpu"
)

// How a chain member is asked and its answer checked, for the outer chain
// contract (member_chain_contract_test.go) and the tests built on it.

// send is one request to member 1's public listener.
func (c *chainCluster) send(t *testing.T, token string, path chainPath) (*http.Response, string) {
	t.Helper()
	return c.sendTo(t, c.member(1), token, path)
}

// sendTo is one request to m's public listener.
func (c *chainCluster) sendTo(t *testing.T, m *chainMember, token string, path chainPath) (*http.Response, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	var body io.Reader
	if path.body != "" {
		body = strings.NewReader(path.body)
	}
	req, err := http.NewRequestWithContext(ctx, path.method, m.public.URL+path.path, body)
	if err != nil {
		t.Fatal(err)
	}
	if path.auth {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if path.agent != "" {
		// The handshake an agent opens with; no agent follows it.
		key := make([]byte, 16)
		_, _ = rand.Read(key)
		req.Header.Set("Connection", "Upgrade")
		req.Header.Set("Upgrade", "websocket")
		req.Header.Set("Sec-WebSocket-Version", "13")
		req.Header.Set("Sec-WebSocket-Key", base64.StdEncoding.EncodeToString(key))
	}
	for key, value := range path.header {
		req.Header.Set(key, value)
	}
	// No transparent decompression: a probe such as an entry layer's health
	// check asks for none, and a path that does sets the header itself.
	resp, err := chainClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", path.method, path.path, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusSwitchingProtocols {
		return resp, ""
	}
	var reader io.Reader = resp.Body
	if resp.Header.Get("Content-Encoding") == "gzip" {
		unzipped, err := gzip.NewReader(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		reader = unzipped
	}
	out, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	return resp, string(out)
}

func (c *chainCluster) checkCell(t *testing.T, token string, path chainPath, want chainWant) {
	var problems []string
	report := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	if want.agentOn != 0 || want.agentNowhere {
		c.checkAgent(t, path.agent, want, report)
	} else {
		resp, body := c.send(t, token, path)
		checkAnswer(resp, body, want, report)
	}
	if strings.HasPrefix(path.path, memberRoutePrefix) {
		// Only this state's member route cells send one, so a count is theirs.
		for _, m := range c.members {
			if n := m.asked.Load(); n != 0 {
				report("member %d's route answered %d member questions sent to a public listener", m.id, n)
			}
		}
	}
	if len(problems) != 0 {
		t.Error(strings.Join(problems, "\n"))
	}
}

func checkAnswer(resp *http.Response, body string, want chainWant, report func(string, ...any)) {
	if resp.StatusCode != want.status {
		report("status %d, want %d (body %q)", resp.StatusCode, want.status, body)
	}
	if got := resp.Header.Get(businessRefusalHeader); !slices.Contains(strings.Split(want.refusal, "|"), got) {
		report("refusal %q, want %q", got, want.refusal)
	}
	servedBy := ""
	if want.servedBy != 0 {
		servedBy = fmt.Sprint(want.servedBy)
	}
	if got := resp.Header.Get(chainServedByHeader); got != servedBy {
		report("served by member %q, want %q", got, servedBy)
	}
	if want.noStore && resp.Header.Get("Cache-Control") != "no-store" {
		report("Cache-Control %q, want no-store", resp.Header.Get("Cache-Control"))
	}
	if want.retryAfter != "" && resp.Header.Get("Retry-After") != want.retryAfter {
		report("Retry-After %q, want %q", resp.Header.Get("Retry-After"), want.retryAfter)
	}
	if want.contentType != "" && resp.Header.Get("Content-Type") != want.contentType {
		report("Content-Type %q, want %q", resp.Header.Get("Content-Type"), want.contentType)
	}
	if want.body != "" && body != want.body {
		report("body %q, want %q", body, want.body)
	}
	if want.code == "" && len(want.fields) == 0 && len(want.absent) == 0 {
		return
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		report("body %q is not a JSON object: %v", body, err)
		return
	}
	if want.code != "" && doc["code"] != want.code {
		report("code %v, want %s", doc["code"], want.code)
	}
	for key, value := range want.fields {
		if doc[key] != value {
			report("%s is %v, want %v (body %s)", key, doc[key], value, strings.TrimSpace(body))
		}
	}
	for _, key := range want.absent {
		if _, ok := doc[key]; ok {
			report("%s is present (body %s)", key, strings.TrimSpace(body))
		}
	}
}

// checkAgent runs an agent's own connection code against member 1 and finds
// where its session, or its data lane, ends up.
func (c *chainCluster) checkAgent(t *testing.T, lane string, want chainWant, report func(string, ...any)) {
	t.Helper()
	node, token, err := c.st.CreateNodePending(fmt.Sprintf("chain-%d", c.nodes.Add(1)))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			a := agentconn.New(agentconn.Credentials{ServerURL: c.member(1).public.URL, NodeUUID: node.UUID, NodeToken: token, DataLane: lane == agentData}, nil, nil, gpu.NoAccelerator{}, slog.New(slog.DiscardHandler))
			_ = a.Run(ctx)
			select {
			case <-ctx.Done():
			case <-time.After(100 * time.Millisecond):
			}
		}
	}()
	defer func() { cancel(); <-done }()
	holds := func(m *chainMember) bool {
		if lane == agentData {
			return m.hub.DataLaneState(node.UUID) == "attached"
		}
		return m.hub.Online(node.UUID)
	}
	holders := func() []uint64 {
		var ids []uint64
		for id, m := range c.members {
			if holds(m) {
				ids = append(ids, id)
			}
		}
		slices.Sort(ids)
		return ids
	}
	if want.agentNowhere {
		time.Sleep(2 * time.Second)
		if ids := holders(); len(ids) != 0 {
			report("the agent's %s is held by members %v, want none", lane, ids)
		}
		return
	}
	deadline := time.Now().Add(15 * time.Second)
	for {
		ids := holders()
		if slices.Equal(ids, []uint64{want.agentOn}) {
			return
		}
		if time.Now().After(deadline) {
			report("the agent's %s is held by members %v, want only member %d", lane, ids, want.agentOn)
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// checkInvariant: GET /api/v1/readyz answers 200 exactly when a business
// request sent now is served.
func (c *chainCluster) checkInvariant(t *testing.T, token string) {
	var business, readiness chainPath
	for _, path := range chainPaths {
		switch path.name {
		case "business read":
			business = path
		case "readyz":
			readiness = path
		}
	}
	ready, _ := c.send(t, token, readiness)
	served, _ := c.send(t, token, business)
	if isReady, isServed := ready.StatusCode == http.StatusOK, served.StatusCode/100 == 2; isReady != isServed {
		t.Errorf("readyz answers %d while business answers %d (refusal %q)", ready.StatusCode, served.StatusCode, served.Header.Get(businessRefusalHeader))
	}
}
