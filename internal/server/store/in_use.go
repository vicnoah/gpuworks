package store

import (
	"fmt"
	"strings"

	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/server/messages"
)

// InUseError is the one shape of a refused deletion of something that other
// things still use (ADR 0138 decision 4): the product code of the resource
// being deleted and, by kind, what uses it. It is built by the read step of
// the deletion, inside the writing transaction; the API renders it as the
// code's params (Params). What counts as a user is each resource's own rule,
// written beside its reference read; the shape is shared.
type InUseError struct {
	// Code is the resource's product code (NODE_IN_USE, STORAGE_IN_USE, ...).
	Code string
	// Referrers are the users by kind, in the order the params list them.
	Referrers []ReferrerGroup
	// Spec is the param spec of INFERENCE_SPEC_DEPLOYMENT_REFERENCE: the
	// spec the refused deletion named.
	Spec string
	// IsDefault is the param is_default of PRIORITY_CLASS_IN_USE: the class
	// is the default one.
	IsDefault bool
	// Fallback is the English text of the refusal.
	Fallback string
	// Err is the sentinel the refusal stands for (errors.Is).
	Err error
}

// ReferrerGroup is the users of one kind.
type ReferrerGroup struct {
	// Kind names the params: <kind>s is the visible list, <kind>_count the
	// total and deletable_with_<kind>s the flag.
	Kind string
	// Items are the users read, every tenant's; Params lists those the
	// caller may see. A kind that is only counted has none.
	Items []Referrer
	// Count is how many there are, in every tenant.
	Count int
	// Listed: the params carry the list (<kind>s), even when it is empty.
	Listed bool
	// OffersDeletion: the params carry deletable_with_<kind>s, set to
	// DeletableWith: whether they can all go together with the subject.
	OffersDeletion bool
	DeletableWith  bool
}

// Referrer is one user. ID is the public id of a kind numbered by id
// (deployments); UUID that of a kind named by UUID (instances, nodes).
type Referrer struct {
	ID     uint
	UUID   string
	Name   string
	Tenant TenantID // zero for platform data
	// State and Instances are a deployment's, for the codes that have
	// always shown them (NODE_IN_USE, MODEL_IN_USE,
	// SLURM_CLUSTER_NODES_IN_USE); HasFacts says they were read.
	State     string
	Instances int
	HasFacts  bool
}

// VisibleReferrers is the most items a list in the params holds.
const VisibleReferrers = 20

// legacyCountCodes are the codes whose params carried count, the number of
// deployments of the caller's tenant they name, and other_tenants, how many
// other tenants have, before ADR 0138 (ADR 0099 decision 7); they keep
// both.
var legacyCountCodes = map[string]bool{
	messages.ErrorNodeInUse: true, messages.ErrorModelInUse: true, messages.ErrorSlurmClusterNodesInUse: true,
}

func (e *InUseError) Error() string {
	if e.Fallback != "" {
		return e.Fallback
	}
	parts := make([]string, 0, len(e.Referrers))
	for _, g := range e.Referrers {
		parts = append(parts, fmt.Sprintf("%d %s(s)", g.Count, g.Kind))
	}
	return fmt.Sprintf("%s: still used by %s", e.Code, strings.Join(parts, ", "))
}

func (e *InUseError) Unwrap() error { return e.Err }

// Group is the referrers of kind, and whether there are any.
func (e *InUseError) Group(kind string) (ReferrerGroup, bool) {
	for _, g := range e.Referrers {
		if g.Kind == kind {
			return g, true
		}
	}
	return ReferrerGroup{}, false
}

// Params renders the refusal for a caller acting in tenant caller: per kind
// the list of the users the caller may see (its own tenant's and platform
// data, at most VisibleReferrers), the count of all of them, every tenant's,
// and where the code offers it whether they can all go with the subject. A
// caller learns from count > len(list) that there are users it cannot see,
// and nothing about them.
func (e *InUseError) Params(caller TenantID) map[string]any {
	params := make(map[string]any, 1+4*len(e.Referrers))
	if e.Spec != "" {
		params["spec"] = e.Spec
	}
	if e.Code == messages.ErrorPriorityClassInUse {
		params["is_default"] = e.IsDefault
	}
	for _, g := range e.Referrers {
		if g.Listed {
			items := make([]map[string]any, 0, min(len(g.Items), VisibleReferrers))
			for _, item := range g.Items {
				if len(items) == VisibleReferrers {
					break
				}
				if item.Tenant != 0 && item.Tenant != caller {
					continue
				}
				items = append(items, item.params())
			}
			params[g.Kind+"s"] = items
		}
		params[g.Kind+"_count"] = g.Count
		if g.OffersDeletion {
			params["deletable_with_"+g.Kind+"s"] = g.DeletableWith
		}
		if g.Kind == "deployment" && legacyCountCodes[e.Code] {
			own := 0
			for _, item := range g.Items {
				if item.Tenant == 0 || item.Tenant == caller {
					own++
				}
			}
			params["count"] = own
			if others := g.Count - own; others > 0 {
				params["other_tenants"] = others
			}
		}
	}
	return params
}

func (r Referrer) params() map[string]any {
	out := map[string]any{"name": r.Name}
	if r.UUID != "" {
		out["id"] = r.UUID
	} else {
		out["id"] = r.ID
	}
	if r.HasFacts {
		out["state"] = r.State
		out["instances"] = r.Instances
	}
	return out
}

// deploymentReferrers is the deployment group of a refusal, from the
// references a resource's reference read found. by is who asked when the
// code offers the deletion together with them, and whether it may
// (Deleter.MayDeleteWith); nil when the code offers none.
func deploymentReferrers(refs []DeploymentReference, by *Deleter) ReferrerGroup {
	g := ReferrerGroup{Kind: "deployment", Count: len(refs), Listed: true, OffersDeletion: by != nil}
	if by != nil {
		g.DeletableWith = by.MayDeleteWith(refs)
	}
	for _, ref := range refs {
		g.Items = append(g.Items, Referrer{ID: ref.ID, Name: ref.Name, Tenant: ref.TenantID, State: string(ref.State), Instances: ref.Instances, HasFacts: true})
	}
	return g
}

// storageInUse is a refused storage change or deletion, STORAGE_IN_USE: the
// deployments and live instances users names, with their names read in db
// (the refusing transaction, or the read pool for a handler's preview).
// Two queries, however many users there are. An instance is listed by its
// UUID and its deployment's name.
func storageInUse(db *gorm.DB, users StorageUserIDs) error {
	var insts []Instance
	if len(users.InstanceUUIDs) > 0 {
		if err := acrossTenants(db).db.Select("UUID", "DeploymentID", "TenantID").Where("uuid IN ?", users.InstanceUUIDs).Order("uuid").Find(&insts).Error; err != nil {
			return err
		}
	}
	ids := append([]uint{}, users.DeploymentIDs...)
	for _, inst := range insts {
		ids = append(ids, inst.DeploymentID)
	}
	ids = sortedUnique(ids)
	names := make(map[uint]Deployment, len(ids))
	if len(ids) > 0 {
		var deps []Deployment
		if err := acrossTenants(db).db.Select("ID", "Name", "TenantID").Where("id IN ?", ids).Find(&deps).Error; err != nil {
			return err
		}
		for _, dep := range deps {
			names[dep.ID] = dep
		}
	}
	deployments := ReferrerGroup{Kind: "deployment", Count: len(users.DeploymentIDs), Listed: true}
	for _, id := range sortedUnique(users.DeploymentIDs) {
		dep, ok := names[id]
		if !ok {
			dep = Deployment{ID: id}
		}
		deployments.Items = append(deployments.Items, Referrer{ID: id, Name: dep.Name, Tenant: dep.TenantID})
	}
	deployments.Count = len(deployments.Items)
	instances := ReferrerGroup{Kind: "instance", Count: len(users.InstanceUUIDs), Listed: true}
	for _, inst := range insts {
		instances.Items = append(instances.Items, Referrer{UUID: inst.UUID, Name: names[inst.DeploymentID].Name, Tenant: inst.TenantID})
	}
	return &InUseError{Code: messages.ErrorStorageInUse, Referrers: []ReferrerGroup{deployments, instances},
		Fallback: fmt.Sprintf("storage is used by %d deployment(s) and %d instance(s)", deployments.Count, instances.Count), Err: ErrStorageInUse}
}

// StorageInUse is the STORAGE_IN_USE refusal for users, read on the read
// pool: a handler's answer before the deletion's own transaction, which
// checks again.
func (s *Store) StorageInUse(users StorageUserIDs) error {
	return storageInUse(s.reader(), users)
}
