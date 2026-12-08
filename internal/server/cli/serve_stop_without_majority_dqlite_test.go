//go:build linux && dqlite

package cli

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/app"
	"gpuworks.ai/gpuworks/internal/server/cluster"
	"gpuworks.ai/gpuworks/internal/server/cluster/storagetier"
	"gpuworks.ai/gpuworks/internal/testenv/testport"
)

const majorityTestPassword = "gpuworks-test-password-2026"

// clusterServeMember is one member of a three-member control plane run as
// `gpuworks serve` processes on loopback addresses.
type clusterServeMember struct {
	name                         string
	data, http, enroll, database string
	server                       *exec.Cmd
	exited                       chan error
	log                          string
	// frozen is set while a test holds the server process stopped.
	frozen atomic.Bool
	// began is when the member's server process last started.
	began time.Time
	// env is added to the environment of the member's next starts.
	env []string
}

func newClusterServeMember(t *testing.T, name string) *clusterServeMember {
	t.Helper()
	data := filepath.Join(t.TempDir(), "data")
	if err := os.Mkdir(data, 0o700); err != nil {
		t.Fatal(err)
	}
	return &clusterServeMember{name: name, data: data, http: testport.Address(t), enroll: testport.Address(t), database: testport.Address(t), log: filepath.Join(filepath.Dir(data), "server.log")}
}

func (m *clusterServeMember) cfg() app.Config {
	return app.Config{DataDir: m.data, DBPath: filepath.Join(m.data, "gpuworks.db")}
}

// start runs `gpuworks serve` on the member's data directory.
func (m *clusterServeMember) start(t *testing.T) {
	t.Helper()
	m.server = exec.Command(os.Args[0], "serve", "--data", m.data, "--db", filepath.Join(m.data, "gpuworks.db"), "--addr", m.http, "--log-file", m.log, "--recovery-enabled=false")
	m.server.Env = append(append(os.Environ(), serveStopChildEnv+"=1", "GPUWORKS_ADMIN_PASSWORD="+majorityTestPassword), m.env...)
	output, err := os.OpenFile(m.log+".out", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = output.Close() })
	m.server.Stdout, m.server.Stderr = output, output
	m.began = time.Now()
	if err := m.server.Start(); err != nil {
		t.Fatal(err)
	}
	m.exited = make(chan error, 1)
	server := m.server
	exited := m.exited
	go func() { exited <- server.Wait() }()
	t.Cleanup(func() {
		if server.ProcessState == nil {
			_ = server.Process.Kill()
			<-exited
		}
	})
}

// stop sends SIGTERM and waits at most within for the exit, returning the
// exit and how long it took.
func (m *clusterServeMember) stop(t *testing.T, within time.Duration) (error, time.Duration) {
	t.Helper()
	began := time.Now()
	if err := m.server.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-m.exited:
		// Put the exit back: running reads it to tell a stopped member.
		m.exited <- err
		return err, time.Since(began)
	case <-time.After(within):
		_ = m.server.Process.Signal(syscall.SIGQUIT)
		select {
		case <-m.exited:
		case <-time.After(5 * time.Second):
		}
		m.dump(t)
		t.Fatalf("%s did not exit within %s of SIGTERM", m.name, within)
		return nil, 0
	}
}

func (m *clusterServeMember) dump(t *testing.T) {
	t.Helper()
	logged, _ := os.ReadFile(m.log)
	output, _ := os.ReadFile(m.log + ".out")
	t.Logf("%s server log:\n%s\n%s output:\n%s", m.name, logged, m.name, output)
}

func (m *clusterServeMember) get(path string) (int, error) {
	client := &http.Client{Timeout: 3 * time.Second}
	response, err := client.Get("http://" + m.http + path)
	if err != nil {
		return 0, err
	}
	_, _ = io.Copy(io.Discard, response.Body)
	_ = response.Body.Close()
	return response.StatusCode, nil
}

// await polls until ok holds, failing the test with the member's log after
// bound.
func (m *clusterServeMember) await(t *testing.T, what string, bound time.Duration, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(bound); ; {
		select {
		case err := <-m.exited:
			m.exited <- err
			m.dump(t)
			t.Fatalf("%s exited while waiting for %s: %v", m.name, what, err)
		default:
		}
		if ok() {
			return
		}
		if time.Now().After(deadline) {
			m.dump(t)
			t.Fatalf("%s: %s did not happen within %s", m.name, what, bound)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func (m *clusterServeMember) awaitStatus(t *testing.T, path string, want int, bound time.Duration) {
	t.Helper()
	m.await(t, fmt.Sprintf("%s answering %d", path, want), bound, func() bool {
		status, err := m.get(path)
		return err == nil && status == want
	})
}

func (m *clusterServeMember) login(t *testing.T) string {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"username": "admin", "password": majorityTestPassword})
	response, err := http.Post("http://"+m.http+"/api/v1/auth/login", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var login struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(response.Body).Decode(&login); err != nil || response.StatusCode != http.StatusOK || login.Token == "" {
		t.Fatalf("login on %s: %d %v", m.name, response.StatusCode, err)
	}
	return login.Token
}

// invite asks the seed's enrollment endpoint for an invitation of joiner.
func (m *clusterServeMember) invite(t *testing.T, token string, joiner *clusterServeMember) dto.ClusterInvitationResponse {
	t.Helper()
	ca, err := os.ReadFile(filepath.Join(m.data, "cluster-enrollment", "ca.pem"))
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		t.Fatal("cluster CA unavailable")
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS13}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
	body, _ := json.Marshal(map[string]any{"valid_for_seconds": 3600, "authorized_enrollment_origin": "https://" + joiner.enroll})
	request, _ := http.NewRequest(http.MethodPost, "https://"+m.enroll+"/api/v1/cluster/invitations", bytes.NewReader(body))
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var invitation dto.ClusterInvitationResponse
	if err := json.NewDecoder(response.Body).Decode(&invitation); err != nil || response.StatusCode != http.StatusCreated {
		t.Fatalf("invitation for %s: %d %v", joiner.name, response.StatusCode, err)
	}
	return invitation
}

// join runs the join steps of `cluster-join` for m and returns the running
// session, which keeps the member's database node up until it serves.
func (m *clusterServeMember) join(t *testing.T, ctx context.Context, invitation dto.ClusterInvitationResponse) *app.ClusterRaftSession {
	t.Helper()
	token := filepath.Join(filepath.Dir(m.data), "invite.token")
	if err := os.WriteFile(token, []byte(invitation.Token), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := m.cfg()
	target := app.ClusterJoinTarget{ClusterID: invitation.ClusterID, CAFingerprint: invitation.CAFingerprint, Protocol: invitation.Protocol,
		EnrollmentURL: invitation.EnrollmentURL, EnrollmentOrigin: "https://" + m.enroll, EnrollmentListen: m.enroll, Address: m.database}
	steps := []struct {
		name string
		run  func() error
	}{
		{"prepare", func() error { _, err := app.PrepareClusterJoin(ctx, cfg, target); return err }},
		{"materials", func() error { _, err := app.ReceiveClusterMaterials(ctx, cfg, target, invitation.Token); return err }},
		{"transport policy", func() error { return app.ReceiveClusterTransportPolicy(ctx, cfg, target) }},
		{"catalog", func() error { return app.ReceiveClusterCatalog(ctx, cfg, target) }},
		{"transport", func() error { return app.VerifyClusterJoinTransport(ctx, cfg, target) }},
		{"origin", func() error { return app.RegisterClusterJoinOrigin(ctx, cfg, target) }},
	}
	for _, step := range steps {
		if err := step.run(); err != nil {
			t.Fatalf("%s join %s: %v", m.name, step.name, err)
		}
	}
	session, _, err := app.JoinCluster(ctx, cfg, target)
	if err != nil {
		t.Fatalf("%s join: %v", m.name, err)
	}
	return session
}

// requireServeDatabaseHelper skips without the database helper, and fails
// without it under GPUWORKS_TEST_STRICT=1.
func requireServeDatabaseHelper(t *testing.T) {
	t.Helper()
	if path := os.Getenv(cluster.HelperBinaryEnv); path != "" {
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
			return
		}
	}
	if os.Getenv("GPUWORKS_TEST_STRICT") == "1" {
		t.Fatalf("%s must name the gpuworks-dqlite executable", cluster.HelperBinaryEnv)
	}
	t.Skipf("%s does not name the gpuworks-dqlite executable", cluster.HelperBinaryEnv)
}

// newThreeMemberServeCluster installs three members the way the cluster
// installation does (seed, invitations, joins, the seed's second start) and
// waits until each one serves business.
func newThreeMemberServeCluster(t *testing.T) []*clusterServeMember {
	t.Helper()
	return newThreeMemberServeClusterOnTier(t, storagetier.Standard)
}

// newThreeMemberServeClusterOnTier is newThreeMemberServeCluster with the
// cluster installed on tier: the seed records it, and the joiners take it
// from the cluster.
func newThreeMemberServeClusterOnTier(t *testing.T, tier storagetier.Tier) []*clusterServeMember {
	t.Helper()
	requireServeDatabaseHelper(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
	defer cancel()
	members := []*clusterServeMember{newClusterServeMember(t, "seed"), newClusterServeMember(t, "second"), newClusterServeMember(t, "third")}
	seed := members[0]
	seed.start(t)
	seed.awaitStatus(t, "/healthz", http.StatusOK, 2*time.Minute)
	if err, _ := seed.stop(t, time.Minute); err != nil {
		seed.dump(t)
		t.Fatalf("the single member stopped with %v", err)
	}
	if _, err := app.InitializeEnrollmentWithTier(ctx, seed.cfg(), seed.enroll, "https://"+seed.enroll, tier); err != nil {
		t.Fatal(err)
	}
	if _, err := app.ActivateDatabaseAddress(ctx, seed.cfg(), seed.database); err != nil {
		t.Fatal(err)
	}
	seed.start(t)
	seed.awaitStatus(t, "/api/v1/readyz", http.StatusOK, 2*time.Minute)
	token := seed.login(t)
	var sessions []*app.ClusterRaftSession
	for _, joiner := range members[1:] {
		sessions = append(sessions, joiner.join(t, ctx, seed.invite(t, token, joiner)))
	}
	for i, joiner := range members[1:] {
		if err := sessions[i].Close(); err != nil {
			t.Fatalf("closing %s's join: %v", joiner.name, err)
		}
		joiner.start(t)
	}
	// The seed opened its database as a single member; it is a member like
	// the others from its next start.
	if err, _ := seed.stop(t, time.Minute); err != nil {
		seed.dump(t)
		t.Fatalf("the seed stopped with %v", err)
	}
	seed.start(t)
	for _, m := range members {
		m.awaitStatus(t, "/api/v1/readyz", http.StatusOK, 3*time.Minute)
	}
	return members
}

// stopBudget is the server unit's TimeoutStopSec less the helper's own stop
// wait: a requested stop must reach the helper's stop with time left for it.
const stopBudget = 15 * time.Second

// A member asked to stop after the other two are gone, so with no majority
// left, ends its own shutdown and exits 0 within the unit's stop
// budget, its database helper stopped by the server rather than killed
// (GWKS-710). It used to wait on replicated writes that cannot commit, exit
// 1 after 15.5 s, and leave the helper for systemd to SIGKILL.
//
//	GPUWORKS_DQLITE_BIN=<helper> GPUWORKS_TEST_STRICT=1 go test -tags=dqlite,nosqlite3 ./internal/server/cli -count=1 -run '^TestServeStopWithoutAMajority'
func TestServeStopWithoutAMajorityExitsCleanly(t *testing.T) {
	stopLeaderWithoutAMajority(t, newThreeMemberServeCluster(t))
}

// The same stop on a cluster installed on the slow-storage tier run at
// 160 ms, the timing of the hosts where it was found: the election timer
// is then 2.4 to 4.8 s, so each leader search the stop gives up costs
// seconds, not the standard tier's 150 to 300 ms. The member must still exit
// 0 within the unit's stop budget, with its business generation drained (the
// leadership term and every business worker ended) and its helper stopped on
// the interrupt. Before the stop's leader waits had one end for the whole
// stop, each write the drain made after the first one given up still asked
// for a leader for a full shortest election timer, one after the other, and
// the generation ran out of its 10 s bound: exit 1 after 15 s, the helper
// SIGKILLed.
//
//	GPUWORKS_DQLITE_BIN=<helper> GPUWORKS_TEST_STRICT=1 go test -tags=dqlite,nosqlite3 ./internal/server/cli -count=1 -run '^TestServeStopWithoutAMajorityExitsCleanlyOnSlowStorage$'
func TestServeStopWithoutAMajorityExitsCleanlyOnSlowStorage(t *testing.T) {
	stopLeaderWithoutAMajority(t, newThreeMemberServeClusterOnTier(t, "slow-storage@160ms"))
}

// stopLeaderWithoutAMajority stops the three members as the full stop on
// the hosts does, the leader last and alone, and requires its clean exit.
func stopLeaderWithoutAMajority(t *testing.T, members []*clusterServeMember) {
	t.Helper()
	// The member that leads the database is the one stopped last, as on the
	// hosts. Any member may lead once the three have formed (the seed's
	// second start can hand the leadership on), so the test finds it. Its
	// leadership term runs the plugin bridge (on every build, and only there
	// on one that keeps leader-only workers to the leader), whose pushed
	// state commits its high-water mark whenever it stops: the leader's stop
	// always has a replicated write to make. One follower stops in order;
	// the other is lost abruptly, as a host that fails is, and the leader is
	// asked to stop once its database has stepped down for want of a
	// majority. Without a majority that write cannot commit, whether the stop
	// begins it or the end of the term already has; either way the stop must
	// give it up, and the test requires that it did. Had the last two
	// stopped in order, the leader could hand over or drain while a majority
	// still existed and its stop would prove nothing (on code without the
	// stop deadline such a stop exits 0 in tens of milliseconds about half
	// the time).
	//
	// The stop waits for the step-down so that every write it makes begins
	// without a leader and can only be given up at the deadline. Asked to stop
	// at once, the leader steps down at a moment the test does not choose: on
	// a slow runner the pushed state's last transaction was between its BEGIN
	// and its COMMIT then, failed on the lost connection before the stop's
	// deadline had any part in it, and the stop had no write left to give up.
	last, followers := leaderWithTermRunning(t, members, 2*time.Minute)
	second, third := followers[0], followers[1]
	if err, took := second.stop(t, time.Minute); err != nil {
		second.dump(t)
		t.Fatalf("%s stopped with a majority left exited %v after %s", second.name, err, took)
	}
	if leader, leads := memberLeads(last); !leads {
		last.dump(t)
		t.Fatalf("%s no longer leads after a follower stopped in order (last seen leader %d)", last.name, leader)
	}
	before := logSize(t, last)
	if err := third.server.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-third.exited:
	case <-time.After(10 * time.Second):
		t.Fatalf("%s did not exit on SIGKILL", third.name)
	}
	awaitSteppedDown(t, last, before, 30*time.Second)
	if status, err := last.get("/api/v1/readyz"); err != nil || status != http.StatusOK {
		t.Logf("readyz of the last member when it is stopped: %d %v", status, err)
	}
	err, took := last.stop(t, 40*time.Second)
	logged, _ := os.ReadFile(last.log)
	var exit *exec.ExitError
	if err != nil {
		last.dump(t)
		if errors.As(err, &exit) {
			t.Fatalf("the member stopped without a majority exited %d after %s, want 0", exit.ExitCode(), took)
		}
		t.Fatalf("the member stopped without a majority: %v after %s", err, took)
	}
	if took > stopBudget {
		t.Logf("server log:\n%s", logged)
		t.Fatalf("the member stopped without a majority took %s, want at most %s", took, stopBudget)
	}
	stopped := false
	for _, line := range strings.Split(string(logged), "\n") {
		if strings.Contains(line, `msg="database node stopped"`) && strings.Contains(line, "exit=interrupt") {
			stopped = true
		}
	}
	if !stopped {
		t.Fatalf("no record of the server stopping its database helper on the interrupt:\n%s", logged)
	}
	// The stop had writes to make and gave at least one up for want of a
	// leader: with the step-down before the stop, they are writes never sent,
	// and a commit lost on its way counts too. Without that, a fast exit
	// proves nothing about the deadline.
	if given := writesGivenUp(string(logged)); given == 0 {
		t.Fatalf("the stop without a majority gave no write up, or logged no summary:\n%s", logged)
	}
	// Exit 0 already means the business generation drained in time; say so
	// in the log's own words, so a failure names the step that ran out.
	if strings.Contains(string(logged), "stop joined business generation") || strings.Contains(string(logged), "close server resources") {
		t.Fatalf("the business generation of the member stopped without a majority did not drain:\n%s", logged)
	}
	// The follower stopped in order while a majority existed gave nothing up.
	if orderly, _ := os.ReadFile(second.log); strings.Contains(string(orderly), "of the stopping member") || strings.Contains(string(orderly), "gave up database calls") {
		t.Fatalf("%s, stopped with a majority, gave up database calls:\n%s", second.name, orderly)
	}
	t.Logf("the member stopped without a majority exited 0 after %s", took)
}

// writesGivenUp is the number of writes the stop's summary line says it gave
// up, never sent or with an unknown outcome; zero without the line.
func writesGivenUp(logged string) int {
	for _, line := range strings.Split(logged, "\n") {
		if !strings.Contains(line, `msg="the stopping member gave up database calls`) {
			continue
		}
		var notSent, unknown int
		for _, field := range strings.Fields(line) {
			if v, ok := strings.CutPrefix(field, "writes_not_sent="); ok {
				notSent, _ = strconv.Atoi(v)
			}
			if v, ok := strings.CutPrefix(field, "writes_outcome_unknown="); ok {
				unknown, _ = strconv.Atoi(v)
			}
		}
		return notSent + unknown
	}
	return 0
}

// steppedDown is a role event that says a member's database lost its
// leadership for want of a majority: the leader stepping down, or its
// elections failing for want of votes. Both carry a reason, so the log's
// throttle keeps them apart from other role events.
var steppedDown = regexp.MustCompile(`msg="cluster database role event".* event=(step_down reason=no_majority_contact|election_retry reason=no_majority_of_votes)`)

// logSize is the length of m's log now.
func logSize(t *testing.T, m *clusterServeMember) int {
	t.Helper()
	logged, err := os.ReadFile(m.log)
	if err != nil {
		t.Fatal(err)
	}
	return len(logged)
}

// awaitSteppedDown waits until m's log, past its first from bytes, records
// that its database lost its leadership for want of a majority.
func awaitSteppedDown(t *testing.T, m *clusterServeMember, from int, bound time.Duration) {
	t.Helper()
	deadline := time.Now().Add(bound)
	for {
		logged, _ := os.ReadFile(m.log)
		if len(logged) > from && steppedDown.Match(logged[from:]) {
			return
		}
		if time.Now().After(deadline) {
			m.dump(t)
			t.Fatalf("%s recorded no step-down for want of a majority within %s", m.name, bound)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// leaderChange is a member's "cluster database leader changed" record: the
// leader it named and whether that is this member.
var leaderChange = regexp.MustCompile(`msg="cluster database leader changed".* new_leader=(\d+) .*this_member=(\d+) leads=(true|false)`)

// termStarted is the record of a member's leadership term starting its
// leader-only work.
var termStarted = regexp.MustCompile(`msg="(re)?starting controller on local database leader"`)

// memberLeads is the leader member m last recorded, and whether m is it.
func memberLeads(m *clusterServeMember) (uint64, bool) {
	logged, _ := os.ReadFile(m.log)
	matches := leaderChange.FindAllSubmatch(logged, -1)
	if len(matches) == 0 {
		return 0, false
	}
	last := matches[len(matches)-1]
	leader, _ := strconv.ParseUint(string(last[1]), 10, 64)
	return leader, string(last[3]) == "true"
}

// termRunning reports whether m's log shows its leadership term started
// after the last leader change it recorded.
func termRunning(m *clusterServeMember) bool {
	logged, _ := os.ReadFile(m.log)
	changes := leaderChange.FindAllIndex(logged, -1)
	starts := termStarted.FindAllIndex(logged, -1)
	return len(changes) > 0 && len(starts) > 0 && starts[len(starts)-1][0] > changes[len(changes)-1][0]
}

// leaderWithTermRunning waits until every member names the same leader, that
// member says it leads, and its log shows its leadership term started after
// it last saw a leader change; it returns that member and the other two.
func leaderWithTermRunning(t *testing.T, members []*clusterServeMember, bound time.Duration) (*clusterServeMember, []*clusterServeMember) {
	t.Helper()
	deadline := time.Now().Add(bound)
	for {
		var leader *clusterServeMember
		var followers []*clusterServeMember
		names := map[uint64]bool{}
		for _, m := range members {
			id, leads := memberLeads(m)
			names[id] = true
			if leads {
				leader = m
			} else {
				followers = append(followers, m)
			}
		}
		if leader != nil && len(followers) == 2 && len(names) == 1 && !names[0] && termRunning(leader) {
			t.Logf("%s leads the database with its leadership term running", leader.name)
			return leader, followers
		}
		if time.Now().After(deadline) {
			for _, m := range members {
				id, leads := memberLeads(m)
				t.Logf("%s names leader %d (leads %t, term running %t)", m.name, id, leads, termRunning(m))
			}
			t.Fatalf("no member led the database with its leadership term running within %s", bound)
		}
		time.Sleep(200 * time.Millisecond)
	}
}
