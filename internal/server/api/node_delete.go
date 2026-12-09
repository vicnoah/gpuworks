package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/provision"
	"gpuworks.ai/gpuworks/internal/server/store"
)

type nodeDeleteResponse struct {
	Status           string `json:"status"`
	AgentUninstalled bool   `json:"agent_uninstalled"`
}

func (a *apiHandlers) deleteNode(w http.ResponseWriter, r *http.Request) {
	force := false
	if values, present := r.URL.Query()["force"]; present {
		var err error
		if len(values) != 1 {
			writeProductError(w, http.StatusBadRequest, ErrorNodeDeleteForceInvalid, "force must be a single boolean", nil)
			return
		}
		force, err = strconv.ParseBool(values[0])
		if err != nil {
			writeProductError(w, http.StatusBadRequest, ErrorNodeDeleteForceInvalid, "force must be a single boolean", nil)
			return
		}
	}
	withIdle, ok := singleBoolQuery(w, r, "delete_stopped_deployments")
	if !ok {
		return
	}
	uuid := chi.URLParam(r, "uuid")
	node, err := a.d.Store.NodeByUUID(uuid)
	if err != nil {
		a.writeNodeDeleteError(w, err)
		return
	}
	// The deployments that use the node are named before anything is
	// uninstalled: one that names it would be left pointing at a node that
	// no longer exists (GWKS-558). Stopped, empty ones may go with it when
	// asked; anything else keeps the node. Another tenant's idle
	// deployment goes with it only when a platform administrator asks (ADR
	// 0099 decision 7), which the deletion checks again in its own
	// transaction.
	by := requestDeleter(r)
	refs, err := a.d.Store.NodeDeploymentReferences(node.ID)
	if err != nil {
		a.writeNodeDeleteError(w, err)
		return
	}
	if len(refs) > 0 && (!withIdle || !by.MayDeleteWith(refs)) {
		writeNodeInUse(w, &store.NodeReferenceError{Deployments: refs}, by, false)
		return
	}
	instances, err := a.d.Store.InstancesForNode(node.ID)
	if err != nil {
		a.writeNodeDeleteError(w, err)
		return
	}
	// A row only waiting to be removed (a replica moved away while the node
	// was offline) does not keep the node: it goes with it. Any other row
	// belongs to a deployment listed above, or to none left.
	running := 0
	for _, inst := range instances {
		if inst.State != proto.InstRemoving && inst.State != proto.InstPendingRemoval {
			running++
		}
	}
	if running != 0 {
		writeProductError(w, http.StatusConflict, ErrorNodeDeleteHasInstances, "stop deployments before deleting the node", nil)
		return
	}
	// Keep the agent available to finish an unresolved deletion. Hold the
	// reservation across SSH uninstall so no new eviction or launch can start
	// after the preflight check but before the node record is removed.
	release, reserved := a.d.Store.TryEvictNodeCache(node.ID)
	if !reserved {
		writeProductError(w, http.StatusConflict, ErrorNodeDeleteCacheBusy, "node cache is busy; retry node deletion later", nil)
		return
	}
	defer release()
	files, err := a.d.Store.ModelFilesForNode(node.ID)
	if err != nil {
		a.writeNodeDeleteError(w, err)
		return
	}
	for _, file := range files {
		if file.State == proto.MFDeleting {
			a.writeNodeDeleteError(w, store.ErrCacheDeletionPending)
			return
		}
	}
	// A Kubernetes node's agent belongs to its cluster's DaemonSet, and a Slurm
	// node's to the cluster's health check; nothing here can uninstall either.
	// The node comes back while the DaemonSet still selects it or the health
	// check still runs (the cluster is where it is removed).
	uninstalled := false
	if !force && node.KubeClusterID == 0 && node.SlurmClusterID == 0 {
		if !node.HasSSHCredential {
			writeProductError(w, http.StatusConflict, ErrorNodeDeleteSSHRequired,
				"normal deletion requires saved SSH credentials to uninstall the agent; node retained. Configure SSH and retry, or uninstall the agent manually and use force=true to remove only its management record", nil)
			return
		}
		if err := a.uninstallNode(r.Context(), node); err != nil {
			writeProductError(w, http.StatusConflict, ErrorNodeUninstallUnconfirmed,
				"agent uninstall over SSH was not confirmed; node and SSH credentials retained. Fix SSH and retry, or uninstall the agent manually and use force=true to remove only its management record: "+err.Error(), map[string]any{"detail": err.Error()})
			return
		}
		uninstalled = true
	}
	deleted, err := a.d.Store.DeleteNodeAndDeployments(uuid, withIdle, by)
	if err != nil {
		var refused *store.NodeReferenceError
		if errors.As(err, &refused) {
			// A deployment named the node while its agent was being
			// uninstalled: the node stays, and the answer says the agent is
			// gone so the operator retries with force.
			writeNodeInUse(w, refused, by, uninstalled)
			return
		}
		if !force {
			err = wrapProductError(ErrorNodeDeleteCleanupFailed,
				"agent uninstalled, but node record cleanup failed: "+err.Error(), map[string]any{"detail": err.Error()}, err)
		}
		a.writeNodeDeleteError(w, err)
		return
	}
	a.releaseDeletedDeploymentDirs(deleted)
	if a.d.CardHealth != nil {
		a.d.CardHealth.ForgetNode(uuid, node.ID)
	}
	// Deleting a Slurm node takes it off its entry's list too (the node may
	// have left the cluster with no agent left to say so); the next report
	// stores the list whole again, even when it is the one remembered, so a
	// node still in the cluster comes back on it.
	if node.SlurmClusterID != 0 {
		a.slurm.ListChanged(node.SlurmClusterID)
	}
	if a.d.KickNode != nil {
		a.d.KickNode(uuid)
	}
	writeJSON(w, http.StatusOK, nodeDeleteResponse{Status: "deleted", AgentUninstalled: !force})
}

// writeNodeInUse refuses a node deletion the deployments using the node keep,
// naming those of by's tenant, counting other tenants', and saying whether by
// may delete them all with it (deploymentReferenceParams). A refusal that
// comes after the agent was uninstalled carries agent_uninstalled: true.
func writeNodeInUse(w http.ResponseWriter, refused *store.NodeReferenceError, by store.Deleter, agentUninstalled bool) {
	params := deploymentReferenceParams(refused.Deployments, by)
	if agentUninstalled {
		params["agent_uninstalled"] = true
	}
	writeProductError(w, http.StatusConflict, ErrorNodeInUse,
		"deployments use this node; stop or delete them first, or delete the node together with its stopped deployments", params)
}

func (a *apiHandlers) uninstallNode(ctx context.Context, node *store.Node) error {
	uninstaller, ok := a.d.NodeInstaller.(interface {
		UninstallAgent(context.Context, provision.SSHProbeRequest) error
	})
	if !ok {
		return fmt.Errorf("SSH agent uninstaller is not configured")
	}
	credential, secrets, err := a.d.Store.GetNodeSSHCredential(node.UUID)
	if err != nil {
		return fmt.Errorf("read node SSH credentials: %w", err)
	}
	return uninstaller.UninstallAgent(ctx, provision.SSHProbeRequest{
		Host: credential.Host, Port: credential.Port, User: credential.User,
		// The token picks this node's agent on a host that runs several.
		ServerURL: node.ServerURL, Token: node.Token,
		SSHAuth: provision.SSHAuth{
			Password: secrets.Password, PrivateKeyPEM: secrets.PrivateKeyPEM, PlatformKey: a.platformKey(),
		},
	})
}

func (a *apiHandlers) writeNodeDeleteError(w http.ResponseWriter, err error) {
	status := http.StatusConflict
	if errors.Is(err, store.ErrNotFound) {
		status = http.StatusNotFound
	}
	writeErr(w, status, err)
}
