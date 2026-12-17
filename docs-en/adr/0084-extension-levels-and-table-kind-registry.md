# ADR 0084: Extension Levels and Criteria; Pushed Table Kinds Described by a Registry, and Compiled Modules Push the Same Tables as Plugin Packages

Date: 2026-11-27 · Status: Accepted, steps 1 and 2 implemented (adds to [ADR 0071](0071-installable-extensions.md) decisions 3 and 8; does not change the frozen `gwx/1` wire format)

## Background

ADR 0071 settled that decision points live in the core and plugins push typed tables. ADRs 0069, 0081 and 0082 then each decided whether one kind of thing can be extended: KV offload backends are compiled in, plugin routes are authorized by pushed roles, and vendors are only registered at compile time. Each ADR answered "should this be opened" case by case, with no shared terms, so the same question keeps coming back:

- "Make it a plugin" sometimes means a compile-time registry, sometimes a signed data catalog, sometimes a server child process. The meanings differ, and so does the cost, by an order of magnitude.
- Some argue for opening everything by default. Opening a kind of thing freezes an add-only contract in `pkg/extapi` (ADR 0071 decision 7); frozen before there is a second user, it can never change. Some things (device grants, configuration that runs in a GPU container) add a security boundary as soon as they are opened.
- A thing can only be opened once it has a single definition. Vendor knowledge still lives in 39 files outside the definitions (`vendor_name_files_outside_definitions`); opening it now would turn scattered branches into a public contract.

Nor can the pushed table framework add a kind by "adding a row": `intake.go`, `rows.go` and `combine.go` in `internal/server/pushstate` switch on `extapi.Kind*` kind by kind, so each new kind touches several places. The planned tables (resource ranges, role bindings from ADR 0081, count limits, KV offload backend descriptions) all go through here.

Compiled modules (T1) and plugin packages (T2) also express the same thing in two ways: T1 calls dedicated methods on `app.Host` (`HoldScheduling`, `ProvideFeatures`, `AddBannerSource`, ...), while T2 pushes tables. Every concept is designed twice, and moving from T1 to T2 means a rewrite.

## Decision

1. **Extension levels.** Every extensible thing is at one of four levels, and ADRs and reviews use these names:

   | Level | Meaning | Who can add a new one |
   |---|---|---|
   | L0 scattered | Knowledge spread across many branches | A core change, easy to miss a place |
   | L1 one seam | One definition (a descriptor row or an interface), registered explicitly at compile time; its name or id appears nowhere outside the seam | A core change, or a compiled module |
   | L2 open data | The core implements the behaviour; which ones exist and their parameters come from signed data: a catalog in the release channel, or a typed table a plugin pushes | A trusted publisher, without a release |
   | L3 open code | Third-party code runs out of process (a server child process or a node component) and hands results over a protocol; hot paths still only look up tables | A trusted publisher |

2. **L1 is the default for every capability; L2 and L3 are opened by the criteria.** A new capability is a single seam from its first implementation, and a budget in `scripts/arch-constraints.txt` holds names outside the seam (for example `kv_backend_id_literals 0`). Until L1 holds, nothing is opened to L2 or L3; it converges first.

3. **Criteria.** To open a thing to L2 or L3, the ADR answers each of these:
   1. Is it L1 already? If not, converge first.
   2. Does the variation come from outside: different sites or publishers need different answers, or it changes faster than releases? If not, stay at L1.
   3. Is the decision on a hot path (per request, insert, report, claim or placement)? If so, it can only be opened as a table (L2, or a table pushed from L3), executed by the core.
   4. Does it run code or grant devices in a GPU container or on the host? If so, accept only content signed by a trusted publisher, with the core checking the output (device numbers, a closed set of template variables); if that cannot be done, stay at L1.
   5. Does claiming support need real-machine verification? If so, the extension must carry its evidence; if it cannot, stay at L1.
   6. Is the new core mechanism useful to a server with no extension installed, or at least behaviour-neutral for it? If not, do not add the mechanism.
   7. Are we willing to carry the contract cost: add-only schema, compatibility with old plugins, docs and golden files? Without a second user, stay at L1.

   The ADR has a section "扩展等级" (extension level): the level now, the target level, and the answer to each criterion.

4. **Extensions change answers, not where decisions are made.** Decision points are added only in the core (ADR 0071 decision 3); the answers of several extensions only tighten, by the merge rule the table kind declares (ADR 0071 decision 8).

5. **Pushed table kinds are described by a registry.** Each kind has one descriptor in `pushstate`; the framework reads descriptors and no longer branches on kinds:
   - the kind name, the class (restriction, grant, display, opaque; ADR 0071 decision 8), whether it is privileged, and the row cap;
   - strict decoding and validation (wire schema to the core's canonical form, "typed persistence" in ADR 0071 decision 8);
   - the merge rule (union, minimum, exclusive by key, everyone allows): the descriptor names the rule it follows and implements its combine function with the merge helpers the framework provides; a test checks the named rule is one its class allows (a restriction only tightens);
   - the function that compiles the snapshot, and the hook that executes it;
   - the next step time when there is a timeline, and the degradation rule on disconnect (grant class).

   The five existing kinds (`availability`, `fleet_capacity`, `node_holds`, `banners`, `attestations`) move to the registry first, with wire format, persistence and behaviour byte-for-byte unchanged, as the existing golden files and contract tests show. After that, a new kind is one descriptor and its executing hook, and no code in `pushstate` outside the descriptor files names a kind. The budget to be added, `pushstate_kind_refs_outside_descriptors` (registered in `scripts/arch-constraints.txt` with implementation step 1), counts references to `extapi.Kind*` constants in `internal/server/pushstate`, excluding the kind descriptor files and tests, with a baseline of 0. It counts more than `switch`: forms such as `sortedParts(extapi.KindNodeHolds, …)` count too.

6. **Compiled modules push the same tables; decision-function methods are frozen.** `app.Host` gains an in-process push entry: a compiled module pushes the same table kinds as a plugin package, with the same merging and validation; only its identity comes from the module name instead of an fd. From then on, new extension concepts are designed only as table kinds, and no new dedicated `Host` method is added for T1. Existing methods fall into two groups:
   - **Those expressible as data** (registered once, answered by a set of values, such as declaring features or the static content of banners): they become thin wrappers that push tables, with unchanged behaviour, as their contract tests show.
   - **Decision functions** (`SchedulingHolder.Hold`, `CardSchedulingHolder.HoldCard`, `NodeEnrollmentGuard`, `featuregate.Source.Availability`, `BannerSource.Banners` computed per viewer): they are arbitrary Go functions called each time and cannot be written losslessly as a table, so **no rewrite is promised**. These methods are frozen: existing behaviour and contract tests stay, no method of the same kind is added, and the docs say that new concepts go through tables; when what a decision function does can be expressed by a table, deprecating it is decided separately. This matches why the trade-offs of ADR 0081 rejected T1 decision functions.

   When a concept moves from a compiled module to a plugin package, the table content does not change.

7. **This ADR opens nothing new.** It only gives the terms, the criteria and the registry; table kinds such as resource ranges, action authorization for core routes, count limits, external identity and KV offload backend descriptions are each decided by their own ADR under criterion 3.

## Extension level of this ADR

Not applicable: this ADR is a mechanism and adds nothing extensible. The registry itself is L1, and the `pushstate_kind_refs_outside_descriptors` budget holds its seam.

## Trade-offs

- **Open everything by default vs L1 by default, opened by the criteria**: opening by default saves the discussion each time, but each opened thing freezes a contract and may add a security boundary, and most things have no second user. The cost of L1 by default is one convergence, and opening later needs no rework.
- **A registry vs keeping branches per kind**: branches are still readable with five kinds; the planned tables would double them, and every kind follows the same rules for merging, degradation and persistence, so the branches only repeat each other.
- **T1 pushes tables vs keeping dedicated methods**: dedicated methods have more direct types, but every concept gets designed twice, and T1 bypasses the merge rules and disconnect degradation (the trade-offs of ADR 0081 rejected T1 decision functions for that reason). Pushing tables gives both paths the same semantics.

## Implementation status

Steps 1 and 2 are implemented; 3 and 4 are not:

1. Implemented. `internal/server/pushstate` has one descriptor per kind (`tableKind`, each in its own `kind_<kind>.go`): the kind's name, class, what a push needs (by row, answered by the key's authority; a privileged table granted by the certificate; the namespace authority; the approved `push:<kind>`), the merge rule (union, minimum, exclusive by key, none), the ownership check of the rows, the entry count, the normal form, the per-entry difference, the typed rows and their read-back at boot, compilation, combination into the snapshot, the next-step instant, the down grace (grants), overrides and the uninstall impact. The merge rule is a label the descriptor names: the framework does not dispatch on it; each descriptor's combine function implements it with the framework's helpers (the first owner's entry, the tighter limit), and a test checks each descriptor's class against `extapi.ClassOf` and that its merge rule is one its class allows. The framework reads kinds only through the descriptors: the budget counts references to kind constants and table body types (`extapi.*V1`) outside the descriptor files, and the test `TestTheFrameworkNamesNoKindCode` rejects, by syntax tree, any reference outside them to a name they declare. The five existing kinds moved in with the wire format, persistence and behaviour unchanged, and the existing golden files and contract tests untouched. On the wire side (`pkg/extapi`), strict decoding, the row limits and the classes also come from one table of kinds, and `DecodeTable` no longer branches per kind. The `pushstate_kind_refs_outside_descriptors` budget is 0. "Every owner allows" is added with the first kind that needs it. The kind-to-tables map `internal/server/store` uses to delete a kind's rows stays in the store: a new kind adds its typed tables and a migration there anyway.
2. Implemented. A compiled module declares in `Init`, with `Host.DeclarePushedState`, the kinds it pushes, the feature keys its availability rows answer for (`gate` `self` or `none`) and the codes its notices use; once every `Init` has run, `Host.PushState` pushes a whole table and `Host.WithdrawState` withdraws one, through the same decoding, checks, merge, persistence and enforcement as a plugin package's push (`pushstate.Module`). Its identity is the module name, under the project publisher; the kinds it declared stand for both the approved permissions and the certificate's grants, and a kind it did not declare is refused whatever the kind's push rule (`PLUGIN_STATE_NOT_PERMITTED`, availability included). A module that declares `attestations` is the authority of its own keys only, and its attestations are not relayed to the project publisher's packages. Tables that a package pushed before a module took its id (`PLUGIN_ID_TAKEN`): those of kinds the module declares are the module's, and its next push replaces them; those of other kinds are left out at boot (logged), stay stored, take effect again in a build without the module, and are deleted when that package is uninstalled. A module runs in the server's process and is never down, so its grants never narrow. The contract tests are in `internal/testenv/extmodule`; merging with a plugin package's rows needs a real plugin process, so that case is in `internal/testenv/extplugin`.
3. Not implemented: existing methods expressible as data become thin wrappers one by one, one commit each; decision-function methods are marked frozen in the docs.
4. Not implemented: a line in `CLAUDE.md` under "文档与计划": an ADR that adds an extensible capability must have an "扩展等级" section.

<!-- translation-source-sha256: a8de39168a2614656ff62a19ac497e09cd507e0e2e0fbea701211b4dbc0db730 # ADR 0084: Extension Levels and Criteria; Pushed Table Kinds Described by a Registry, and Compiled Modules Push the Same Tables as Plugin Packages -->

<!-- translation-source-sha256: 7ed5284792c5426a692a11983dc57b9f5565fce3ee0e7f26b95e030e1b75cfbe ## Background -->

<!-- translation-source-sha256: 09a19361a9978013b7bb37ba07c7b0a4d700ec97a148f8ba12cfbe91f59193ad ## Decision -->

<!-- translation-source-sha256: 281313ddafa375dc6ee90cce339fa01b05733cdb2acc19e165a6b3a9c99f0928 ## Extension level of this ADR -->

<!-- translation-source-sha256: d656f3ce2a2d900dfd722247fbd08840e4066a0c1d85993a49e1fdc3dbde3d48 ## Trade-offs -->

<!-- translation-source-sha256: 8894818ecd462fc7c832aa61f665da99b5f88344be6d8e0b64863cbdfdc4d7b9 ## Implementation status -->
