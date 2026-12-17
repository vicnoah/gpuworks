package api

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// deleteSlurmCluster answers DELETE /slurm/clusters/{uuid}. An entry with
// nodes is kept (SLURM_CLUSTER_HAS_NODES): the nodes' agents belong to the
// cluster's health check, and deleting the nodes of a cluster that still runs
// it only brings them back. After the agents were uninstalled
// (docs/how-to/connect-slurm-nodes.md) the nodes are offline for good, and
// with_offline_nodes=true deletes the entry together with them, provided none
// is online, none has instances and no deployment names one
// (SLURM_CLUSTER_NODES_ONLINE, SLURM_CLUSTER_NODES_HAVE_INSTANCES,
// SLURM_CLUSTER_NODES_IN_USE); the entry's DTO says which beforehand
// (delete_with_nodes_blocker).
func (a *apiHandlers) deleteSlurmCluster(w http.ResponseWriter, r *http.Request) {
	withNodes := false
	if values, present := r.URL.Query()["with_offline_nodes"]; present {
		var err error
		if len(values) != 1 {
			slurmInvalid(w, "with_offline_nodes", "must be a single boolean")
			return
		}
		if withNodes, err = strconv.ParseBool(values[0]); err != nil {
			slurmInvalid(w, "with_offline_nodes", "must be a single boolean")
			return
		}
	}
	uuid := chi.URLParam(r, "uuid")
	// What the server remembered of the entry's list goes with it.
	gone, lookup := a.d.Store.SlurmClusterByUUID(uuid)
	if errors.Is(lookup, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, lookup)
		return
	}
	if lookup != nil {
		writeErr(w, http.StatusInternalServerError, lookup)
		return
	}
	if withNodes && !a.deleteSlurmNodes(w, r, *gone) {
		return
	}
	switch err := a.d.Store.DeleteSlurmCluster(uuid); {
	case err == nil:
		a.slurm.Forget(gone.ID)
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, store.ErrNotFound):
		writeErr(w, http.StatusNotFound, err)
	case writeInUse(w, r, err):
	default:
		writeErr(w, http.StatusInternalServerError, err)
	}
}

// deleteSlurmNodes deletes the nodes of the entry c, answering the request
// itself and returning false when some cannot go: an agent is online, a node
// has instances, or a deployment names a node. Nothing is revoked or deleted
// then. Otherwise the entry is revoked first, then the nodes are deleted.
func (a *apiHandlers) deleteSlurmNodes(w http.ResponseWriter, r *http.Request, c store.SlurmCluster) bool {
	blockers, err := a.d.Store.SlurmClusterDeleteBlockers(c.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return false
	}
	switch b := blockers[c.ID]; {
	case b.Online > 0:
		writeProductError(w, http.StatusConflict, messages.ErrorSlurmClusterNodesOnline,
			"agents of the cluster are still connected: uninstall them first", map[string]any{"count": b.Online})
		return false
	case b.Instances > 0:
		writeProductError(w, http.StatusConflict, messages.ErrorSlurmClusterNodesHaveInstances,
			"some nodes of the cluster have instances: stop their deployments first", map[string]any{"count": b.Instances})
		return false
	}
	nodes, err := a.d.Store.SlurmClusterNodes(c.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return false
	}
	ids := make([]uint, len(nodes))
	for i, n := range nodes {
		ids[i] = n.ID
	}
	// A node a deployment names is not deleted (GWKS-558): say which
	// deployments before the entry is revoked or any node goes, naming only
	// the caller's tenant's (ADR 0099 decision 7).
	refs, err := a.d.Store.NodeDeploymentReferences(ids...)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return false
	}
	if len(refs) > 0 {
		writeInUse(w, r, store.SlurmClusterNodesInUse(refs))
		return false
	}
	// Revoke before anything is deleted: a node deleted while the token still
	// works is enrolled again by the next health check run, and the entry
	// then has nodes it cannot be deleted with. The entry stays revoked if a
	// deletion below fails; revoked entries only stop taking new nodes.
	if err := a.d.Store.RevokeSlurmCluster(c.UUID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, err)
		} else {
			writeErr(w, http.StatusInternalServerError, err)
		}
		return false
	}
	// The nodes go as the caller deletes them (it takes no deployment), so a
	// refusal from a deployment that named a node since the check above says
	// whether this caller could take it (ADR 0099 decision 7).
	by := requestDeleter(r)
	for _, n := range nodes {
		if _, err := a.d.Store.DeleteNodeAndDeployments(n.UUID, false, by); err != nil && !errors.Is(err, store.ErrNotFound) {
			// A deployment that named the node since the check above.
			if writeNodeRefusal(w, r, err, false) {
				return false
			}
			a.writeNodeDeleteError(w, err)
			return false
		}
	}
	if a.d.Log != nil {
		a.d.Log.Info("slurm cluster nodes deleted with their entry", "cluster", c.Name, "nodes", len(nodes))
	}
	return true
}
