package pushstate

import (
	"maps"
	"slices"
	"strings"

	"gpuworks.ai/gpuworks/pkg/extapi"
)

// Impact is what uninstalling one owner would change, computed in memory
// by combining every part with the owner left out and comparing the result
// with what is enforced now (plugin-framework §7.6). An administrator
// confirms it by its Digest.
type Impact struct {
	Owner string
	// Version is the package version the caller named; it is digested too,
	// so an upgrade between the preview and the confirmation asks again.
	Version string
	// Tables are the owner's tables the uninstall deletes, by kind.
	Tables []ImpactTable
	// Nodes are the nodes whose hold the uninstall releases, ascending: the
	// owner's explicit holds no other owner also holds, and the nodes held
	// for capacity when no cap is left. When another owner's cap stays but
	// loosens, the nodes it would free are not counted here; Caps names
	// the loosened cap.
	Nodes []uint
	// Features are the feature keys that become locked, sorted.
	Features []string
	// Caps are the fleet caps lifted or loosened (EntryMaxNodesWithCards,
	// EntryMaxCards).
	Caps []string
	// Banners counts the owner's administrator banners shown now.
	Banners int
	// Overrides are the ids of the owner's overrides, which go with it.
	Overrides []int64
	// UsersAffected counts the accounts whose own action restriction
	// (ADR 0101 decision 5) the uninstall loosens; a tenant's row, which
	// binds every account of the tenant, is not counted per account.
	UsersAffected int
	// Digest is over everything above and each table's generation and
	// digest, so a push between the preview and the confirmation changes
	// it. An owner holding nothing has the digest of its id and version
	// alone, the same every time.
	Digest extapi.Digest
}

// ImpactTable is one table the uninstall deletes.
type ImpactTable struct {
	Kind       string        `json:"kind"`
	Entries    int           `json:"entries"`
	Generation uint64        `json:"generation"`
	Digest     extapi.Digest `json:"digest"`
}

// impactBody is what an Impact's digest is over.
type impactBody struct {
	Owner         string        `json:"owner"`
	Version       string        `json:"version"`
	Tables        []ImpactTable `json:"tables"`
	Nodes         []uint        `json:"nodes"`
	Features      []string      `json:"features"`
	Caps          []string      `json:"caps"`
	Banners       int           `json:"banners"`
	Overrides     []int64       `json:"overrides"`
	UsersAffected int           `json:"users_affected"`
}

// UninstallImpact is what uninstalling owner (at version) would change
// now. It reads memory only, never the database, and changes nothing: the
// recombination without the owner is thrown away. It answers for an
// uninstalled owner whose rows are still held (an uninstall that failed
// half way) as for an installed one.
func (s *State) UninstallImpact(owner, version string) (Impact, error) {
	s.mu.Lock()
	im := s.impactLocked(owner)
	s.mu.Unlock()
	im.Owner, im.Version = owner, version
	d, err := extapi.DigestValue(impactBody{Owner: owner, Version: version, Tables: nonNilList(im.Tables), Nodes: nonNilList(im.Nodes),
		Features: nonNilList(im.Features), Caps: nonNilList(im.Caps), Banners: im.Banners, Overrides: nonNilList(im.Overrides), UsersAffected: im.UsersAffected})
	if err != nil {
		return Impact{}, err
	}
	im.Digest = d
	return im, nil
}

func nonNilList[T any](l []T) []T {
	if l == nil {
		return []T{}
	}
	return l
}

func (s *State) impactLocked(owner string) Impact {
	var im Impact
	for _, k := range kindList {
		if p := s.parts[ownerKind{owner, k.name}]; p != nil {
			im.Tables = append(im.Tables, ImpactTable{Kind: k.name, Entries: EntriesOf(p.table), Generation: p.gen, Digest: p.digest})
		}
	}
	for _, id := range slices.Sorted(maps.Keys(s.overrides)) {
		if s.overrides[id].Owner == owner {
			im.Overrides = append(im.Overrides, id)
		}
	}
	for _, b := range s.cur.Load().bannersAdmin {
		if bannerOf(b, owner) {
			im.Banners++
		}
	}

	// Every kind combined as it stands, and again with owner left out of
	// the installed packages, as Uninstall leaves it; the registry is put
	// back before the lock is released, so no reader ever sees it. Each
	// kind then names what it would lose (tableKind.impact).
	with := s.combineAllLocked()
	reg := s.reg
	s.reg = reg.without(owner)
	without := s.combineAllLocked()
	s.reg = reg
	for _, k := range kindList {
		if k.impact != nil {
			k.impact(s, with, without, &im)
		}
	}
	if len(im.Nodes) > 0 {
		slices.Sort(im.Nodes)
		im.Nodes = slices.Compact(im.Nodes)
	}
	return im
}

// combineAllLocked combines every kind at extclock now into a snapshot
// that is never published: no prior snapshot is reused and no kind's
// reaction to a change runs.
func (s *State) combineAllLocked() *Combined {
	c := &Combined{}
	e := &combineEnv{now: s.clock.nowMS(), soon: func(int64) {}, overrides: s.overridesLocked(), dirty: true}
	for _, k := range kindList {
		if k.combine != nil {
			k.combine(s, c, e)
		}
	}
	return c
}

// bannerOf reports whether an administrator banner is owner's: one it
// pushed ("<owner>.<id>"), its down banner, or the notice that its push
// superseded an override.
func bannerOf(b Banner, owner string) bool {
	if strings.HasPrefix(b.ID, owner+".") || b.ID == "plugins.down."+owner {
		return true
	}
	if strings.HasPrefix(b.ID, "plugins.override_superseded.") && b.Notice != nil {
		return b.Notice.Params()["plugin"] == owner
	}
	return false
}

// without is r with package id left out, as SetPackages leaves it once id
// is uninstalled: the keys only it declared are declared by no one.
func (r *registry) without(id string) *registry {
	pkgs := make([]Package, 0, len(r.pkgs))
	for pid, p := range r.pkgs {
		if pid != id && !r.module(pid) {
			pkgs = append(pkgs, p)
		}
	}
	return newRegistry(r.modules, pkgs)
}
