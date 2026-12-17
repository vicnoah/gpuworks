package store

import (
	"errors"
	"slices"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/messages"
)

// Run with the tag that compiles the dynamic check in, as make test does:
//
//	CGO_ENABLED=0 go test -tags tenantguard -run 'TestDeletingPlatformData' ./internal/server/store/

// referencedByTwoTenants makes a stopped deployment in the default tenant
// and one in tenant 2 of st, which place points at the thing being deleted.
func referencedByTwoTenants(t *testing.T, st *Store, place func(*Deployment)) (mine, theirs *Deployment) {
	t.Helper()
	dora, _, err := st.InTenant(DefaultTenantID).CreateExternalUser("dora", "acme", "corp:1")
	if err != nil {
		t.Fatal(err)
	}
	carol, _, err := secondTenant(t, st).CreateExternalUser("carol", "acme", "corp:9")
	if err != nil {
		t.Fatal(err)
	}
	mine = &Deployment{OwnerAccountID: dora.ID, Name: "mine", ServedName: "mine", State: DeployStopped}
	theirs = &Deployment{TenantID: 2, OwnerAccountID: carol.ID, Name: "their-secret", ServedName: "their-secret", State: DeployStopped}
	for _, dep := range []*Deployment{mine, theirs} {
		place(dep)
		if _, err := st.CreateDeployment(dep); err != nil {
			t.Fatal(err)
		}
	}
	return mine, theirs
}

// referenceTenants is the tenant of each reference, in order.
func referenceTenants(refs []DeploymentReference) []TenantID {
	out := make([]TenantID, len(refs))
	for i, ref := range refs {
		out[i] = ref.TenantID
	}
	return out
}

// referrerTenants is the tenant of each deployment a refusal names, every
// tenant's, in order.
func referrerTenants(e *InUseError) []TenantID {
	g, _ := e.Group("deployment")
	out := make([]TenantID, len(g.Items))
	for i, item := range g.Items {
		out[i] = item.Tenant
	}
	return out
}

func assertDeploymentsKept(t *testing.T, st *Store, deps ...*Deployment) {
	t.Helper()
	for _, dep := range deps {
		if _, err := st.GetDeployment(dep.ID); err != nil {
			t.Fatalf("a refused deletion removed deployment %s: %v", dep.Name, err)
		}
	}
}

func assertDeploymentsGone(t *testing.T, st *Store, deps ...*Deployment) {
	t.Helper()
	for _, dep := range deps {
		if _, err := st.GetDeployment(dep.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("deployment %s = %v, want it deleted", dep.Name, err)
		}
	}
}

var (
	defaultTenantMember = Deleter{Tenant: DefaultTenantID}
	platformAdmin       = Deleter{Tenant: DefaultTenantID, PlatformAdministrator: true}
)

// The reference check reads every tenant's deployments, each with its
// tenant; the idle deployments go with the model only when every one is in
// the caller's tenant or the caller is a platform administrator, and
// otherwise the whole deletion is refused and nothing goes (ADR 0099
// decision 7).
func TestDeletingPlatformDataWithIdleDeploymentsOfAnotherTenantNeedsAPlatformAdministrator(t *testing.T) {
	t.Run("model", func(t *testing.T) {
		st := newTestStore(t)
		model, err := st.UpsertModel(&Model{Source: "huggingface", SourceID: "org/shared", Revision: "main", Name: "shared"})
		if err != nil {
			t.Fatal(err)
		}
		mine, theirs := referencedByTwoTenants(t, st, func(d *Deployment) { d.ModelID = model.ID })
		_, err = st.DeleteModel(model.ID, false, defaultTenantMember)
		refused := inUseOf(t, err, messages.ErrorModelInUse)
		if got := referrerTenants(refused); !slices.Equal(got, []TenantID{DefaultTenantID, 2}) {
			t.Fatalf("references' tenants = %v, want [1 2]", got)
		}
		if deletableWith(refused) {
			t.Fatal("a member may delete another tenant's deployments with the model")
		}
		_, err = st.DeleteModel(model.ID, false, platformAdmin)
		if !deletableWith(inUseOf(t, err, messages.ErrorModelInUse)) {
			t.Fatal("a platform administrator may not delete the idle deployments with the model")
		}

		_, err = st.DeleteModel(model.ID, true, defaultTenantMember)
		inUseOf(t, err, messages.ErrorModelInUse)
		out, err := st.DeleteModels([]uint{model.ID}, true, defaultTenantMember)
		if err != nil || len(out) != 1 {
			t.Fatalf("a member's batch deletion with the deployments = %+v, %v; want the refusal", out, err)
		}
		inUseOf(t, out[0].Err, messages.ErrorModelInUse)
		if _, err := st.GetModel(model.ID); err != nil {
			t.Fatalf("a refused deletion removed the model: %v", err)
		}
		assertDeploymentsKept(t, st, mine, theirs)

		deleted, err := st.DeleteModel(model.ID, true, platformAdmin)
		if err != nil || len(deleted) != 2 {
			t.Fatalf("a platform administrator's deletion = %+v, %v; want both deployments deleted", deleted, err)
		}
		if _, err := st.GetModel(model.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("model = %v, want it deleted", err)
		}
		assertDeploymentsGone(t, st, mine, theirs)
	})

	t.Run("node", func(t *testing.T) {
		st := newTestStore(t)
		node, err := st.RegisterNode("shared-node", HashToken("shared"), "shared-node")
		if err != nil {
			t.Fatal(err)
		}
		mine, theirs := referencedByTwoTenants(t, st, func(d *Deployment) { d.NodeID, d.NodeIDs = node.ID, jsonUintList(node.ID) })
		refs, err := st.NodeDeploymentReferences(node.ID)
		if err != nil || len(refs) != 2 || referenceTenants(refs)[1] != 2 {
			t.Fatalf("references = %+v, %v; want both tenants' deployments", refs, err)
		}
		_, err = st.DeleteNodeAndDeployments(node.UUID, true, defaultTenantMember)
		if refused := inUseOf(t, err, messages.ErrorNodeInUse); deletableWith(refused) || len(referrerTenants(refused)) != 2 {
			t.Fatalf("a member's deletion with the deployments: refusal %+v, want both deployments and no deletion offered", refused)
		}
		if _, err := st.NodeByUUID(node.UUID); err != nil {
			t.Fatalf("a refused deletion removed the node: %v", err)
		}
		assertDeploymentsKept(t, st, mine, theirs)

		deleted, err := st.DeleteNodeAndDeployments(node.UUID, true, platformAdmin)
		if err != nil || len(deleted) != 2 {
			t.Fatalf("a platform administrator's deletion = %+v, %v; want both deployments deleted", deleted, err)
		}
		if _, err := st.NodeByUUID(node.UUID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("node = %v, want it deleted", err)
		}
		assertDeploymentsGone(t, st, mine, theirs)
	})
}

// A caller that is no platform administrator still deletes its own
// tenant's idle deployments with the model or node, when no other tenant's
// deployment references it.
func TestDeletingPlatformDataTakesTheCallersOwnTenantsIdleDeployments(t *testing.T) {
	st := newTestStore(t)
	second := secondTenant(t, st)
	carol, _, err := second.CreateExternalUser("carol", "acme", "corp:9")
	if err != nil {
		t.Fatal(err)
	}
	model, err := st.UpsertModel(&Model{Source: "huggingface", SourceID: "org/theirs", Revision: "main", Name: "theirs"})
	if err != nil {
		t.Fatal(err)
	}
	node, err := st.RegisterNode("their-node", HashToken("theirs"), "their-node")
	if err != nil {
		t.Fatal(err)
	}
	onModel, err := st.CreateDeployment(&Deployment{TenantID: 2, OwnerAccountID: carol.ID, Name: "on-model", ServedName: "on-model", ModelID: model.ID, State: DeployStopped})
	if err != nil {
		t.Fatal(err)
	}
	onNode, err := st.CreateDeployment(&Deployment{TenantID: 2, OwnerAccountID: carol.ID, Name: "on-node", ServedName: "on-node", NodeID: node.ID, NodeIDs: jsonUintList(node.ID), State: DeployStopped})
	if err != nil {
		t.Fatal(err)
	}
	tenantMember := Deleter{Tenant: 2}
	// The default tenant's member may not take them.
	if _, err := st.DeleteModel(model.ID, true, defaultTenantMember); !errors.Is(err, ErrReferenced) {
		t.Fatalf("the default tenant's member deleting tenant 2's deployment with the model = %v, want the refusal", err)
	}
	if deleted, err := st.DeleteModel(model.ID, true, tenantMember); err != nil || len(deleted) != 1 || deleted[0].ID != onModel.ID {
		t.Fatalf("tenant 2 deleting the model with its deployment = %+v, %v", deleted, err)
	}
	if deleted, err := st.DeleteNodeAndDeployments(node.UUID, true, tenantMember); err != nil || len(deleted) != 1 || deleted[0].ID != onNode.ID {
		t.Fatalf("tenant 2 deleting the node with its deployment = %+v, %v", deleted, err)
	}
	assertDeploymentsGone(t, st, onModel, onNode)
}
