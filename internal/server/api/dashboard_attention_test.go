package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/provider"
	"gpuworks.ai/gpuworks/internal/server/slurmcluster"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// attentionListPaths are the list APIs an attention item's list names. The
// nodes, GPU and deployment lists filter a page (without page parameters the
// GPU list returns every card with its overview), so the contract asks for one.
var attentionListPaths = map[string]struct {
	path  string
	paged bool
}{
	"nodes":          {"/api/v1/nodes", true},
	"gpus":           {"/api/v1/gpus", true},
	"deployments":    {"/api/v1/deployments", true},
	"providers":      {"/api/v1/providers", false},
	"kube_clusters":  {"/api/v1/kube/clusters", false},
	"slurm_clusters": {"/api/v1/slurm/clusters", false},
}

// attentionFixture adds to the fleet fixture (node-b offline, node-a's second
// card unhealthy) a failed deployment, an invalid account of each platform
// type, and a Kubernetes and a Slurm entry no node joined in 20 minutes, the
// Kubernetes one from the private cloud account.
func attentionFixture(t *testing.T) *networkAPI {
	t.Helper()
	n := fleetFixture(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	nodes, err := n.store.ListNodes()
	must(err)
	model, err := n.store.UpsertModel(&store.Model{Source: "huggingface", SourceID: "org/attention", Revision: "main", Name: "org/attention"})
	must(err)
	failed, err := createDeployment(n.store, &store.Deployment{Name: "broken", ModelID: model.ID, NodeID: nodes[0].ID, Replicas: 1})
	must(err)
	_, err = n.store.CreateInstance(&store.Instance{UUID: "inst-broken", DeploymentID: failed.ID, NodeID: nodes[0].ID, State: proto.InstFailed})
	must(err)
	_, err = createDeployment(n.store, &store.Deployment{Name: "fine", ModelID: model.ID, NodeID: nodes[0].ID, Replicas: 1, State: store.DeployStopped})
	must(err)
	for _, p := range []store.Provider{
		{Name: "runpod-ok", Kind: "runpod", State: "valid"},
		{Name: "runpod-bad", Kind: "runpod", State: "invalid"},
		{Name: "zstack-bad", Kind: "zstack", State: "invalid"},
	} {
		_, err := n.store.CreateProvider(&p)
		must(err)
	}
	accounts, err := n.store.ListProviders()
	must(err)
	var private uint
	for _, p := range accounts {
		if p.Kind == "zstack" {
			private = p.ID
		}
	}
	old := time.Now().UTC().Add(-20 * time.Minute)
	kube, err := n.store.CreateKubeCluster(store.KubeCluster{Name: "ack-stalled", Namespace: "gpuworks", ProviderID: &private, ProviderClusterID: "c-1"})
	must(err)
	must(n.store.DB().Model(&store.KubeCluster{}).Where("id = ?", kube.ID).Updates(map[string]any{"uuid": "kube-stalled", "created_at": old}).Error)
	_, err = n.store.CreateKubeCluster(store.KubeCluster{Name: "kube-new", Namespace: "other"})
	must(err)
	slurm, err := n.store.CreateSlurmCluster(store.SlurmCluster{Name: "slurm-stalled"})
	must(err)
	must(n.store.DB().Model(&store.SlurmCluster{}).Where("id = ?", slurm.ID).Updates(map[string]any{"uuid": "slurm-stalled", "created_at": old}).Error)
	return n
}

func (n *networkAPI) attention() dto.DashboardAttention {
	n.t.Helper()
	var out dto.DashboardAttention
	if err := json.Unmarshal(n.memberGet("/api/v1/dashboard/attention"), &out); err != nil {
		n.t.Fatal(err)
	}
	return out
}

// platformRowsInState is what the external platforms page shows with state as
// its filter: the account rows /providers returns, and the cluster entries
// connected on their own it names in standalone_entries. The page adds no
// rule of its own; the count of a platforms item must equal these rows.
func (n *networkAPI) platformRowsInState(state string) int {
	n.t.Helper()
	var accounts struct {
		Total             int       `json:"total"`
		StandaloneEntries *[]string `json:"standalone_entries"`
	}
	if err := json.Unmarshal(n.memberGet("/api/v1/providers?state="+state), &accounts); err != nil {
		n.t.Fatal(err)
	}
	if accounts.StandaloneEntries == nil {
		n.t.Fatalf("GET /providers?state=%s has no standalone_entries", state)
	}
	return accounts.Total + len(*accounts.StandaloneEntries)
}

// enrollmentStateIn are the enrollment states an item's filter names.
func enrollmentStateIn(filter dto.ListFilter) string {
	for _, value := range filter["state"] {
		switch provider.EnrollmentState(value) {
		case provider.EnrollmentActive, provider.EnrollmentPending, provider.EnrollmentStalled, provider.EnrollmentRevoked:
			return value
		}
	}
	return ""
}

// The count is the list: each item's filter, sent to the list it names,
// lists exactly count things. A platforms item counts that page's rows: its
// accounts, plus the entries connected on their own. Every kind of item is
// present, so no kind passes by being absent.
func TestDashboardAttentionCountIsTheListTotal(t *testing.T) {
	n := attentionFixture(t)
	got := n.attention()
	seen := map[string]int{}
	total := 0
	for _, item := range got.Items {
		seen[item.Code]++
		total += item.Count
		target, ok := attentionListPaths[item.List]
		if !ok {
			t.Fatalf("%s names list %q, which has no list API", item.Code, item.List)
		}
		query := item.Filter.Values()
		if state := enrollmentStateIn(item.Filter); state != "" {
			if rows := n.platformRowsInState(state); rows != item.Count {
				t.Errorf("%s: the platforms page shows %d rows with state=%s, count = %d", item.Code, rows, state, item.Count)
			}
			continue
		}
		if target.paged {
			query.Set("page", "1")
			query.Set("page_size", "1")
		}
		var list struct {
			Total int `json:"total"`
		}
		if err := json.Unmarshal(n.memberGet(target.path+"?"+query.Encode()), &list); err != nil {
			t.Fatal(err)
		}
		if list.Total != item.Count {
			t.Errorf("%s: GET %s?%s total = %d, count = %d", item.Code, target.path, query.Encode(), list.Total, item.Count)
		}
	}
	want := map[string]int{
		messages.AttentionNodeOffline: 1, messages.AttentionGPUUnusable: 1, messages.AttentionDeploymentFailed: 1,
		// The stalled Kubernetes entry is its account's row; the Slurm one is
		// a row of its own: two rows, not two entries.
		messages.AttentionCloudAccountInvalid: 2, messages.AttentionClusterEnrollmentStalled: 1,
	}
	for code, items := range want {
		if seen[code] != items {
			t.Errorf("%s: %d items, want %d (items %+v)", code, seen[code], items, got.Items)
		}
	}
	if got.Total != total || len(got.Unavailable) != 0 {
		t.Fatalf("total %d unavailable %v, want %d and none", got.Total, got.Unavailable, total)
	}
}

// With five things or fewer, every item names them; the wire carries the
// filter as arrays and a cluster entry its account.
func TestDashboardAttentionWireNamesFewThings(t *testing.T) {
	n := newNetworkAPI(t)
	if _, err := n.store.RegisterNode("node-off", store.HashToken("node-off"), "node-off"); err != nil {
		t.Fatal(err)
	}
	if err := n.store.SetNodeState("node-off", store.NodeStateOffline); err != nil {
		t.Fatal(err)
	}
	account, err := n.store.CreateProvider(&store.Provider{Name: "zs", Kind: "zstack", State: "invalid"})
	if err != nil {
		t.Fatal(err)
	}
	kube, err := n.store.CreateKubeCluster(store.KubeCluster{Name: "ack", Namespace: "gpuworks", ProviderID: &account.ID, ProviderClusterID: "c-1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := n.store.DB().Model(&store.KubeCluster{}).Where("id = ?", kube.ID).Updates(map[string]any{"uuid": "kube-1", "created_at": time.Now().Add(-time.Hour)}).Error; err != nil {
		t.Fatal(err)
	}
	want := `{"items":[` +
		`{"code":"NODE_OFFLINE","count":1,"list":"nodes","filter":{"state":["offline"]},"objects":[{"id":"node-off","name":"node-off"}]},` +
		`{"code":"CLOUD_ACCOUNT_INVALID","count":1,"list":"providers","filter":{"category":["private_cloud"],"state":["invalid"]},"objects":[{"id":"1","name":"zs"}]},` +
		`{"code":"CLUSTER_ENROLLMENT_STALLED","count":1,"list":"providers","filter":{"state":["stalled"]},"objects":[{"id":"1","name":"zs"}]}` +
		`],"total":3,"unavailable":[]}`
	if got := strings.TrimSpace(string(n.memberGet("/api/v1/dashboard/attention"))); got != want {
		t.Fatalf("attention =\n%s\nwant\n%s", got, want)
	}
}

// Past five things the items are counts only, and nothing needing attention
// is an empty list, not null.
func TestDashboardAttentionCountsManyThingsWithoutNamingThem(t *testing.T) {
	n := newNetworkAPI(t)
	if got := strings.TrimSpace(string(n.memberGet("/api/v1/dashboard/attention"))); got != `{"items":[],"total":0,"unavailable":[]}` {
		t.Fatalf("empty attention = %s", got)
	}
	for _, name := range []string{"n1", "n2", "n3", "n4", "n5", "n6"} {
		if _, err := n.store.RegisterNode(name, store.HashToken(name), name); err != nil {
			t.Fatal(err)
		}
		if err := n.store.SetNodeState(name, store.NodeStateOffline); err != nil {
			t.Fatal(err)
		}
	}
	want := `{"items":[{"code":"NODE_OFFLINE","count":6,"list":"nodes","filter":{"state":["offline"]}}],"total":6,"unavailable":[]}`
	if got := strings.TrimSpace(string(n.memberGet("/api/v1/dashboard/attention"))); got != want {
		t.Fatalf("attention = %s\nwant %s", got, want)
	}
}

// The new filters refuse a value they do not know rather than listing
// everything, and every list still answers without one.
func TestPlatformListFiltersRefuseUnknownValues(t *testing.T) {
	n := attentionFixture(t)
	for _, path := range []string{
		"/api/v1/providers?state=broken", "/api/v1/providers?category=kubernetes", "/api/v1/providers?state=invalid,",
		"/api/v1/kube/clusters?state=failed", "/api/v1/slurm/clusters?state=offline",
	} {
		code, out := n.do(n.member, http.MethodGet, path, "")
		if code != http.StatusBadRequest || out["code"] != "LIST_FILTER_INVALID" {
			t.Fatalf("GET %s = %d %v, want 400 LIST_FILTER_INVALID", path, code, out)
		}
	}
	names := func(path string) []string {
		t.Helper()
		var list dto.List[struct {
			Name string `json:"name"`
		}]
		if err := json.Unmarshal(n.memberGet(path), &list); err != nil {
			t.Fatal(err)
		}
		out := []string{}
		for _, item := range list.Items {
			out = append(out, item.Name)
		}
		return out
	}
	for path, want := range map[string]string{
		"/api/v1/providers":               "zstack-bad,runpod-bad,runpod-ok",
		"/api/v1/providers?state=stalled": "zstack-bad",
		"/api/v1/providers?state=invalid": "zstack-bad,runpod-bad",
		"/api/v1/providers?" + url.Values{"state": {"valid,invalid"}, "category": {"public_cloud"}}.Encode(): "runpod-bad,runpod-ok",
		"/api/v1/kube/clusters":                       "ack-stalled,kube-new",
		"/api/v1/kube/clusters?state=pending":         "kube-new",
		"/api/v1/kube/clusters?state=stalled,pending": "ack-stalled,kube-new",
		// An account's state is no entry's: the filter lists nothing rather than refusing a value the page sends to all its lists.
		"/api/v1/kube/clusters?state=invalid":  "",
		"/api/v1/slurm/clusters?state=stalled": "slurm-stalled",
		"/api/v1/slurm/clusters?state=active":  "",
	} {
		if got := strings.Join(names(path), ","); got != want {
			t.Errorf("GET %s = %q, want %q", path, got, want)
		}
	}
}

func TestDashboardAttentionNeedsALogin(t *testing.T) {
	n := newNetworkAPI(t)
	n.expect("", http.MethodGet, "/api/v1/dashboard/attention", "", http.StatusUnauthorized)
}

// One account with two stalled entries is one row; an entry connected on its
// own is another. The overview's count and the platforms page's rows are the
// same number, from the same provider.Enrollment reading.
func TestStalledClustersCountPlatformRows(t *testing.T) {
	n := attentionFixture(t)
	account, err := n.store.CreateProvider(&store.Provider{Name: "zs", Kind: "zstack", State: provider.AccountValid})
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().UTC().Add(-time.Hour)
	for _, name := range []string{"ack-a", "ack-b"} {
		c, err := n.store.CreateKubeCluster(store.KubeCluster{Name: name, Namespace: "gpuworks", ProviderID: &account.ID, ProviderClusterID: name})
		if err != nil {
			t.Fatal(err)
		}
		if err := n.store.DB().Model(&store.KubeCluster{}).Where("id = ?", c.ID).Updates(map[string]any{"uuid": name, "created_at": old}).Error; err != nil {
			t.Fatal(err)
		}
	}
	standalone, err := n.store.CreateKubeCluster(store.KubeCluster{Name: "lab", Namespace: "lab"})
	if err != nil {
		t.Fatal(err)
	}
	if err := n.store.DB().Model(&store.KubeCluster{}).Where("id = ?", standalone.ID).Updates(map[string]any{"uuid": "lab", "created_at": old}).Error; err != nil {
		t.Fatal(err)
	}
	// The account's own state says valid; its entries decide its row.
	got := n.attention()
	found := map[string]dto.AttentionItem{}
	for _, item := range got.Items {
		found[item.Code+"|"+item.List+"|"+item.Filter.Values().Get("category")] = item
	}
	item, ok := found[messages.AttentionClusterEnrollmentStalled+"|providers|"]
	if !ok {
		t.Fatalf("no stalled item in %+v", got.Items)
	}
	// attentionFixture's own rows: its private account (ack-stalled), its
	// standalone slurm entry, this account, and the lab cluster.
	if want := 4; item.Count != want {
		t.Fatalf("stalled count = %d, want %d", item.Count, want)
	}
	if rows := n.platformRowsInState("stalled"); rows != item.Count {
		t.Fatalf("platforms rows = %d, count = %d", rows, item.Count)
	}
	if len(item.Objects) != 0 {
		// Six rows in all with the fixture's other items: the total is past five, so nothing is named.
		t.Fatalf("objects named past the limit: %+v", item.Objects)
	}
}

// A kind whose read fails is listed in unavailable and does not count; the
// others are still answered and the total is theirs.
func TestDashboardAttentionReportsUnavailableKinds(t *testing.T) {
	st, err := store.Open(":memory:", bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if _, err := st.RegisterNode("node-off", store.HashToken("node-off"), "node-off"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetNodeState("node-off", store.NodeStateOffline); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateProvider(&store.Provider{Name: "zs", Kind: "zstack", State: provider.AccountInvalid}); err != nil {
		t.Fatal(err)
	}
	// The GPU inventory cannot be built without the latest metrics, so only
	// the cards' kind fails.
	h := &apiHandlers{d: Deps{Store: st, MetricsLatest: func(string, map[string]string, int64, ...int64) ([]MetricLatest, error) {
		return nil, errors.New("metrics store unavailable")
	}}, slurm: slurmcluster.New()}
	rec := httptest.NewRecorder()
	h.dashboardAttention(rec, httptest.NewRequest(http.MethodGet, "/api/v1/dashboard/attention", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("attention = %d: %s", rec.Code, rec.Body.String())
	}
	var got dto.DashboardAttention
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Unavailable) != 1 || got.Unavailable[0] != messages.AttentionGPUUnusable {
		t.Fatalf("unavailable = %v, want [%s]", got.Unavailable, messages.AttentionGPUUnusable)
	}
	total := 0
	for _, item := range got.Items {
		if item.Code == messages.AttentionGPUUnusable {
			t.Fatalf("an unavailable kind is an item: %+v", item)
		}
		total += item.Count
	}
	if total != 2 || got.Total != total {
		t.Fatalf("total = %d, items sum to %d, want 2 (the offline node and the invalid account)", got.Total, total)
	}
}
