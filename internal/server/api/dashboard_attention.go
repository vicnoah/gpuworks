package api

import (
	"net/http"
	"strconv"
	"time"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/provider"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// attentionObjectsLimit: with this many things needing attention or fewer in
// all, every item names its things, and the overview links each one.
const attentionObjectsLimit = 5

// attentionFound is one item's things, before the response decides whether
// to name them.
type attentionFound struct {
	list    string
	filter  dto.ListFilter
	objects []dto.AttentionObject
}

// attentionKind counts one code: each item it finds parses its filter with
// its list's own parser and matches with that list's predicate, so the count
// is the total the list gives for the filter.
type attentionKind struct {
	code string
	find func() ([]attentionFound, error)
}

// dashboardAttention answers GET /dashboard/attention. Every kind reads the
// server's snapshots (the fleet's nodes, the GPU inventory, the list rows) or
// a small table (accounts, cluster entries), never every node or instance on
// each poll. A kind that cannot be read is listed in unavailable, and the
// rest are still answered.
func (a *apiHandlers) dashboardAttention(w http.ResponseWriter, _ *http.Request) {
	now := time.Now().UTC()
	kinds := []attentionKind{
		{messages.AttentionNodeOffline, a.attentionOfflineNodes},
		{messages.AttentionGPUUnusable, a.attentionUnusableGPUs},
		{messages.AttentionDeploymentFailed, a.attentionFailedDeployments},
		{messages.AttentionCloudAccountInvalid, a.attentionInvalidAccounts},
		{messages.AttentionClusterEnrollmentStalled, func() ([]attentionFound, error) { return a.attentionStalledClusters(now) }},
	}
	out := dto.DashboardAttention{Items: []dto.AttentionItem{}, Unavailable: []string{}}
	var named [][]dto.AttentionObject
	for _, kind := range kinds {
		found, err := kind.find()
		if err != nil {
			if a.d.Log != nil {
				a.d.Log.Warn("dashboard attention unavailable", "code", kind.code, "error", err)
			}
			out.Unavailable = append(out.Unavailable, kind.code)
			continue
		}
		for _, f := range found {
			if len(f.objects) == 0 {
				continue
			}
			out.Items = append(out.Items, dto.AttentionItem{Code: kind.code, Count: len(f.objects), List: f.list, Filter: f.filter})
			named = append(named, f.objects)
			out.Total += len(f.objects)
		}
	}
	if out.Total <= attentionObjectsLimit {
		for i := range out.Items {
			out.Items[i].Objects = named[i]
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// attentionOfflineNodes: GET /nodes?state=offline.
func (a *apiHandlers) attentionOfflineNodes() ([]attentionFound, error) {
	filter := dto.ListFilter{"state": {store.NodeStateOffline}}
	query, err := parseListValues(filter.Values(), nodeListStates)
	if err != nil {
		return nil, err
	}
	// The shared fleet snapshot, not FreshFleetNodes: this is polled by every
	// open overview and refreshed on every node event, and a rebuild reads
	// every node. The snapshot is rebuilt on the next read after a change a
	// node event announces, so the count agrees with the node list (which
	// rebuilds on every read) except for up to fleetNodesMaxAge after a write
	// that announces nothing.
	nodes, err := a.d.Store.FleetNodes()
	if err != nil {
		return nil, err
	}
	matched := a.filterNodes(a.nodeConnectionViews(nodes), query, nil)
	objects := make([]dto.AttentionObject, 0, len(matched))
	for i := range matched {
		objects = append(objects, dto.AttentionObject{ID: matched[i].UUID, Name: matched[i].DisplayName()})
	}
	return []attentionFound{{list: "nodes", filter: filter, objects: objects}}, nil
}

// attentionUnusableGPUs: GET /gpus?allocation_state=unusable, from the same
// cached inventory the list pages. It is not the dashboard summary's
// unusable_gpus, which counts only the cards the platform owns.
func (a *apiHandlers) attentionUnusableGPUs() ([]attentionFound, error) {
	filter := dto.ListFilter{"allocation_state": {"unusable"}}
	query, err := parseListValues(filter.Values(), nil)
	if err != nil {
		return nil, err
	}
	gpus, err := gpuListFilterOf(filter.Values())
	if err != nil {
		return nil, err
	}
	inventory, err := a.currentGPUInventory()
	if err != nil {
		return nil, err
	}
	var objects []dto.AttentionObject
	for i := range inventory.physical.Items {
		if gpu := &inventory.physical.Items[i]; gpuListMatches(query, gpus, gpu) {
			objects = append(objects, dto.AttentionObject{ID: gpu.UUID, Name: gpu.Name})
		}
	}
	return []attentionFound{{list: "gpus", filter: filter, objects: objects}}, nil
}

// attentionFailedDeployments: GET /deployments?state=failed, by the states
// the list shows (the list snapshot's).
func (a *apiHandlers) attentionFailedDeployments() ([]attentionFound, error) {
	filter := dto.ListFilter{"state": {"failed"}}
	query, err := parseListValues(filter.Values(), deploymentListStates)
	if err != nil {
		return nil, err
	}
	rows, deps, _, err := a.fleetListRows()
	if err != nil {
		return nil, err
	}
	states := rows.States()
	var objects []dto.AttentionObject
	for i := range deps {
		if deploymentMatches(rows, states, &deps[i], query) {
			objects = append(objects, dto.AttentionObject{ID: strconv.FormatUint(uint64(deps[i].ID), 10), Name: deps[i].Name})
		}
	}
	return []attentionFound{{list: "deployments", filter: filter, objects: objects}}, nil
}

// attentionInvalidAccounts: GET /providers?state=invalid&category=<type>, one
// item per platform type an account is filed under.
func (a *apiHandlers) attentionInvalidAccounts() ([]attentionFound, error) {
	accounts, err := a.d.Store.ListProviders()
	if err != nil {
		return nil, err
	}
	var out []attentionFound
	for _, category := range providerListCategories() {
		filter := dto.ListFilter{"state": {provider.AccountInvalid}, "category": {category}}
		accountFilter, err := providerListFilterOf(filter.Values())
		if err != nil {
			return nil, err
		}
		found := attentionFound{list: "providers", filter: filter}
		for i := range accounts {
			if accountFilter.matches(&accounts[i]) {
				found.objects = append(found.objects, dto.AttentionObject{ID: strconv.FormatUint(uint64(accounts[i].ID), 10), Name: accounts[i].Name})
			}
		}
		out = append(out, found)
	}
	return out, nil
}

// attentionStalledClusters: GET /providers?state=stalled, the platforms
// page's rows with a cluster entry no node joined for long: an account whose
// entry is stalled, and an entry connected on its own, each a row of that
// page. The row count and the page's list both take it from
// platformClusterEntries, so they cannot disagree.
func (a *apiHandlers) attentionStalledClusters(now time.Time) ([]attentionFound, error) {
	filter := dto.ListFilter{"state": {string(provider.EnrollmentStalled)}}
	accountFilter, err := providerListFilterOf(filter.Values())
	if err != nil {
		return nil, err
	}
	if accountFilter.entries, err = a.platformClusterEntries(now); err != nil {
		return nil, err
	}
	accounts, err := a.d.Store.ListProviders()
	if err != nil {
		return nil, err
	}
	found := attentionFound{list: "providers", filter: filter}
	for i := range accounts {
		if accountFilter.matches(&accounts[i]) {
			found.objects = append(found.objects, dto.AttentionObject{ID: strconv.FormatUint(uint64(accounts[i].ID), 10), Name: accounts[i].Name})
		}
	}
	for _, entry := range entriesIn(accountFilter.entries, accountFilter.states) {
		if entry.Account == 0 {
			found.objects = append(found.objects, dto.AttentionObject{ID: entry.UUID, Name: entry.Name, List: entry.Kind})
		}
	}
	return []attentionFound{found}, nil
}
