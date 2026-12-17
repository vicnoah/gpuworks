package api

import (
	"net/http"
	"net/url"
	"time"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/provider"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// providerListFilter is GET /providers's filters: each names alternatives
// (comma separated), and an absent one matches every account.
type providerListFilter struct {
	states, categories map[string]bool
	// entries are the accounts' cluster entries, read only when states names
	// an enrollment state: an account's row stands for the entries connected
	// from it, so it is listed when one of them is in that state.
	entries []platformClusterEntry
}

// providerListCategories are the platform types an account is filed under
// (provider.Categories without the cluster types, which no account has).
func providerListCategories() []string {
	var out []string
	for _, c := range provider.Categories() {
		if !c.KubeCluster && c.ClusterKind == "" {
			out = append(out, string(c.ID))
		}
	}
	return out
}

// providerListStates are the states GET /providers takes: an account's own
// (provider.AccountStates) and its cluster entries' (provider.EnrollmentStates),
// so one filter finds the account rows of the platforms page whichever of
// their things is in that state.
func providerListStates() []string {
	out := provider.AccountStates()
	for _, state := range provider.EnrollmentStates() {
		out = append(out, string(state))
	}
	return out
}

// providerListFilterOf reads state (providerListStates) and category
// (providerListCategories); a value outside them is refused, as an unknown
// node state is, rather than matching every account.
func providerListFilterOf(values url.Values) (providerListFilter, error) {
	var f providerListFilter
	var err error
	if f.states, err = listValuesOf(values, "state", providerListStates()); err != nil {
		return f, err
	}
	f.categories, err = listValuesOf(values, "category", providerListCategories())
	return f, err
}

// usesEnrollmentState reports whether states asks about a cluster entry's
// state, which is the only case that needs the entries read.
func (f providerListFilter) usesEnrollmentState() bool {
	for _, state := range provider.EnrollmentStates() {
		if f.states[string(state)] {
			return true
		}
	}
	return false
}

// matches reports whether GET /providers with the filter lists the account
// p, as the platforms page shows its row: the account itself is in one of
// states (or states is empty), or one of its cluster entries is. The list and
// the overview's counts ask it.
func (f providerListFilter) matches(p *store.Provider) bool {
	in := func(set map[string]bool, value string) bool { return len(set) == 0 || set[value] }
	if !in(f.categories, string(provider.CategoryOf(p.Kind))) {
		return false
	}
	if len(f.states) == 0 || f.states[p.State] {
		return true
	}
	for _, entry := range entriesOfAccount(f.entries, p.ID) {
		if f.states[string(entry.State)] {
			return true
		}
	}
	return false
}

// listProviders answers GET /providers: every account, or those state and
// category (each comma separated) keep.
func (a *apiHandlers) listProviders(w http.ResponseWriter, r *http.Request) {
	filter, err := providerListFilterOf(r.URL.Query())
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	all, err := a.d.Store.ListProviders()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	entries, err := a.platformClusterEntries(time.Now().UTC())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if filter.usesEnrollmentState() {
		filter.entries = entries
	}
	ps := make([]store.Provider, 0, len(all))
	for i := range all {
		if filter.matches(&all[i]) {
			ps = append(ps, all[i])
		}
	}
	type providerAlertDTO struct {
		Code     string `json:"code"`
		Severity string `json:"severity"`
		Count    int    `json:"count,omitempty"`
	}
	type providerDTO struct {
		ID   uint   `json:"id"`
		Name string `json:"name"`
		Kind string `json:"kind"`
		// Category is derived from the kind on every read, never stored.
		Category      provider.Category `json:"category"`
		State         string            `json:"state"`
		InstanceCount int               `json:"instance_count"`
		// Resources are what the account's kind connects (provider.ResourcesOf).
		Resources []provider.KindResource `json:"resources"`
		// NodeCount is the compute nodes that joined through the account, on
		// its instances or through its clusters.
		NodeCount int `json:"node_count"`
		// Alerts summarizes issues inside this account's clusters or cloud
		// reads so collapsed account rows surface them without frontend
		// cross-list aggregation.
		Alerts []providerAlertDTO `json:"alerts,omitempty"`
		// SyncedAt is when the account's instances were last listed; absent before the first sync.
		SyncedAt  string `json:"synced_at,omitempty"`
		CreatedAt string `json:"created_at"`
		UpdatedAt string `json:"updated_at"`
	}
	// Every account's counts are read in two grouped queries, however many accounts and instances there are.
	instances, err := a.d.Store.AccountInstanceCounts()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	// The same derivation as the node list's source filter, so "nodes joined" is what that filter lists.
	nodes, err := a.d.Store.NodeCountsByProvider()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	conflictCounts := a.mergedKubeConflictCounts()
	out := make([]providerDTO, 0, len(ps))
	for _, p := range ps {
		var alerts []providerAlertDTO
		conflictNodes, stalledClusters := 0, 0
		for _, entry := range entriesOfAccount(entries, p.ID) {
			if entry.Kind == platformEntryKube {
				conflictNodes += conflictCounts[entry.ID]
			}
			if entry.State == provider.EnrollmentStalled {
				stalledClusters++
			}
		}
		if conflictNodes > 0 {
			alerts = append(alerts, providerAlertDTO{Code: "node_conflict", Severity: "warning", Count: conflictNodes})
		}
		if stalledClusters > 0 {
			alerts = append(alerts, providerAlertDTO{Code: "cluster_stalled", Severity: "warning", Count: stalledClusters})
		}
		readFailed, permMissing := a.d.Providers.ObservedAccountIssues(p.ID)
		if readFailed && p.State == provider.AccountValid {
			alerts = append(alerts, providerAlertDTO{Code: "cluster_read_failed", Severity: "warning"})
		}
		if permMissing {
			alerts = append(alerts, providerAlertDTO{Code: "permission_missing", Severity: "warning"})
		}
		out = append(out, providerDTO{
			ID:            p.ID,
			Name:          p.Name,
			Kind:          p.Kind,
			Category:      provider.CategoryOf(p.Kind),
			State:         p.State,
			InstanceCount: instances[p.ID],
			Resources:     provider.ResourcesOf(p.Kind),
			NodeCount:     nodes[p.ID],
			Alerts:        alerts,
			SyncedAt:      syncedAt(p.SyncedAt),
			CreatedAt:     p.CreatedAt.UTC().Format(time.RFC3339),
			UpdatedAt:     p.UpdatedAt.UTC().Format(time.RFC3339),
		})
	}
	list := providerListDTO[providerDTO]{List: dto.NewList(out)}
	if len(filter.states) > 0 {
		// The platforms page lists the entries connected on their own as rows
		// beside the accounts; the same filter says which of them it keeps,
		// so the page reads every entry (to show each account's clusters) and
		// decides no row itself. Only an enrollment state keeps any: no entry
		// is in an account's state.
		kept := []string{}
		for _, entry := range entriesIn(filter.entries, filter.states) {
			if entry.Account == 0 {
				kept = append(kept, entry.UUID)
			}
		}
		list.StandaloneEntries = &kept
	}
	writeJSON(w, http.StatusOK, list)
}

// providerListDTO is GET /providers: the accounts, and with a state filter
// the UUIDs of the cluster entries connected on their own (Kubernetes or
// Slurm) the filter keeps, which the platforms page lists as rows of their
// own. Absent without a state filter, where every entry is a row.
type providerListDTO[T any] struct {
	dto.List[T]
	StandaloneEntries *[]string `json:"standalone_entries,omitempty"`
}
