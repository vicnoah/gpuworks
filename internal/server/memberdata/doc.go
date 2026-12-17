// Package memberdata declares where a control-plane cluster's data that lives
// on one member goes, and gives business code typed handles to it (ADR 0120,
// docs/adr/0120-member-local-data-in-a-cluster.md).
//
// Every path under the data directory is registered (Registry) with exactly
// one kind:
//
//   - KindMaterial, with its class: copied to a majority of the members by
//     the rules of ADR 0095 and ADR 0115;
//   - KindMemberLocalFanOut: one copy per member, which a read fans out to
//     every member and merges;
//   - KindMemberLocalByDesign: belongs to this member only, with the reason
//     written down;
//   - KindDerivable: a cache rebuilt from other data.
//
// Business code does not join paths under the data directory itself:
// Materials.Put stores material and returns a reference that names no member
// (artifact://<content name>) only once a majority holds the content, and
// FanOut reads every member's part, merges it, and names the members that did
// not answer, so a gap is never shown as nothing. On a single server each
// handle reduces to this member alone.
//
// The material classes, and what a cluster backup archives and a restore puts
// back, are derived from the registry; the architecture check fails on a
// data directory name that is not registered (budget
// server_datadir_paths_undeclared). The package does not import store: the
// cluster transport and the member list are supplied by the composition root.
package memberdata
