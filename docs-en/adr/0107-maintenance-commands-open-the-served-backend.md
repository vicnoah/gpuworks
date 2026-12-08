# ADR 0107: Commands That Open the Main Database Outside Serve Open It With the Backend the Build Serves; a Replicated Database Belongs to One Process at a Time, and Its Database Process Runs Only as Its Owner

Date: 2026-12-02 · Status: Proposed (GWKS-603, GWKS-604; carries out item 1 of the Consequences of [ADR 0093](0093-install-steps-with-the-service-stopped.md); in the direction of [ADR 0080](0080-cluster-engine-behind-a-runtime-seam.md))

## Background

In a build with the cluster runtime (`linux && dqlite`), the main database of a single server is a single-member replicated database, `gpuworks.db.dqlite`, with no `gpuworks.db`. `serve` picks the backend through `openServeStore`, a pair of files in `app` split by build tag: `store.ReplicatedBackend()` with the cluster runtime, SQLite otherwise. The commands outside `serve` do not go through it and treat everything as SQLite:

| Command | How it opens the database today | On a single-member replicated database |
|---|---|---|
| `reset-password` | `resetPasswordDB` requires `gpuworks.db` to exist, then `store.OpenWith` (SQLite) | Reports "the database does not exist"; the password cannot be reset (GWKS-603) |
| `migrate` | `store.OpenWith(<data>/gpuworks.db)` | Creates and migrates an empty SQLite database; the next start refuses it with `SQLiteConversionRequiredError` (GWKS-604) |
| Every `plugin` subcommand (`openHost`), including `host-setup`, `clock reset`, `pstate clear` and the host setup hook of `install`/`upgrade` | Same | Same |
| `plugin compat` | `store.ReadPluginMarkers`; a missing file counts as no markers | No error, it reports "compatible": the check was not done, yet the result is a pass |
| Extra commands, `cli.Env.OpenMaintenanceStore` | Same as `migrate` | Same |
| The resource checklist of `uninstall` | `store.ReadUninstallInventory` takes a read-only snapshot of `gpuworks.db` | The checklist is always `unknown`; uninstall is impossible without `--keep-resources` |
| `support-bundle` | Shares `resetPasswordDB` with `reset-password`, then `app.CollectDiagnosticsOffline` → `store.OpenWith` | Reports "the database does not exist". As soon as `resetPasswordDB` is relaxed for GWKS-603, it creates `gpuworks.db` beside the replicated database |

A replicated database differs from a SQLite file in three ways, which decide how these commands must change:

- **It belongs to one process at a time.** Opening it starts the database process `gpuworks-dqlite` and holds the runtime lease (`<db>.runtime.lock`), which `serve` holds for as long as it runs. SQLite lets a maintenance command open the same file beside a running server; a replicated database does not.
- **The files the database process writes are accessible to their owner only.** The replicated database's directory is accessible to its owner only (ADR 0093 decision 6). Running the database process as another account (root included) would leave files the owner cannot read, so `store` refuses to open it when the owner is not the effective user.
- **A cluster member is not a single server.** Joining members, enrolled seeds and members of a multi-member cluster are maintained by the cluster commands and cannot be opened as a single member.

## Decision

1. **The backend comes from `app`, and the command line takes it from one place.**
   - `app.ServingBackend() store.RuntimeBackend` lives in the existing pair of files: `serve_store_dqlite.go` returns `store.ReplicatedBackend()`, `serve_store_sqlite.go` returns the zero value (SQLite). `openServeStore` uses it too, so `serve` and the maintenance commands cannot pick different backends.
   - Every maintenance path in `cli` (`Env` included) takes the backend only through the unexported `Options.servingBackend()`, which today returns `app.ServingBackend()`. When step 5 of ADR 0080 turns the backend into a value passed through `cli.Options`, only this one method changes.
   - Not in `store`: `store` selects no backend at compile time and has no `!dqlite` stub files; adding one would add another pair of files split by tag.
   - `cli` gets no build tags.

2. **Maintenance commands have one way in: `store.OpenMaintenance(ctx, path, bus, OpenOptions)`, with `OpenOptions.Backend` deciding how it opens.** `migrate`, `reset-password`, `plugin` (`openHost`) and `Env.OpenMaintenanceStore` in `cli` all go through it.
   - **SQLite**: the same as today's `store.OpenWith`.
   - **Replicated**: it reuses what exists (the lease and the join, maintenance and restore marker checks of `openRuntimeWith`; the SQLite refusal, owner check and persisted Raft file check of `openRuntimeDatabaseMode`). What is new is only the typed refusals, the read-only decision before the lease, the member check under the lease, and one more kind of open: "existing database + `InitializeSchema`, without closing leftover terminal sessions". In order:
     1. **A read-only decision before the lease, creating nothing.** With no data directory, or no `gpuworks.db.dqlite` directory, it returns `*store.NoDatabaseError`. A maintenance command never creates a replicated database, `migrate` included: the first `serve` creates it. With a `gpuworks.db` it returns `*store.SQLiteConversionRequiredError`, as `serve` does. When the replicated database's owner is not the effective user and the user is not root either, it returns `*store.DatabaseOwnerError` (with the directory and the owner's uid).
     2. **Take the runtime lease.** It does not create the data directory. An existing lock file is opened; a missing one is created, and when root runs the command it is given the data directory's owner, as `ownLikeDataDir` does for `server.lock`. A lease held elsewhere returns `*store.DatabaseInUseError`.
     3. **Decide again under the lease**: step 1 once more, plus refusing an unfinished join, maintenance (`.maintenance`) or restore, and a directory with a second member or a transport identity (`.transport-required`, `.transport`), which returns `*store.ClusterMemberDatabaseError`.
     4. **Open**: the database process runs as the replicated database's owner (decision 4), and the persisted Raft metadata and log are checked. Then the core migrations and defaults (`InitializeSchema`) run, then the extension migrations, as when `serve` starts. Serve's startup business write (closing leftover terminal sessions) does not run.

   **The two read-only reads** (the version markers of `plugin compat`, the resource checklist of `uninstall`) become `store.ReadPluginMarkersWith` and `store.ReadUninstallInventoryWith`. They open on `Backend` the same way, through steps 1 to 3 above, and neither migrate nor check the schema version: `compat` is precisely an older binary reading a newer database. On a replicated database, "read-only" means no business data is written. Starting the database process itself writes Raft term and vote records, and becoming leader may append log entries; the command reference says it in this sense.

   **`store.OpenWith` itself refuses to create a SQLite file beside a replicated database**: with a file path as target, the file missing and `<path>.dqlite` present, it returns `*store.ReplicatedDatabaseError` and creates nothing. This holds for every SQLite opener (`support-bundle`, `seeddemo` and any added later), not only for the maintenance commands. `support-bundle` keeps requiring `gpuworks.db` to exist: `reset-password` gets its own resolver, which decides whether the database exists by the backend served, and no longer shares `resetPasswordDB` with `support-bundle`.

3. **There is one member check, made under `server.lock`.**
   - It is `selfinstall.ClusterMember`, which `install` and `support-bundle` already use: enrolled (`cluster-enrollment/config.json`), joining, and multi-member all count as members. Members are always maintained by the cluster commands, an enrolled seed with a single member included.
   - The order on a replicated database: first the read-only decision of decision 2 step 1, then `server.lock` (`requireServerStopped`, which the plugin lifecycle commands already use), then the member check, and finally the lease of decision 2. A directory without a replicated database is refused at step 1, so not even a `server.lock` appears in it. Not every cluster command takes `server.lock`, so the member check may run concurrently with them; the check again under the lease in decision 2 step 3 is what keeps member directories out.
   - **A lock file is not a way to another file.** The data directory belongs to the service account, yet root takes locks in it. So `server.lock` and `<db>.runtime.lock` are both opened with `O_NOFOLLOW`, and once open they must be a regular file with a single name (neither a symbolic nor a hard link), or they are refused. Root hands only a lock file it owns, which it has just created, to the data directory's owner; a file that already belongs to another account is never chowned.
   - The order is the same as `serve`'s: `server.lock` first, then the lease. A `serve` restarted while a maintenance command runs waits for `server.lock` (up to 10 seconds) instead of failing at once on the lease. `Store.Close` releases both locks: `OpenOptions` gains a release function, on which `cli` hangs `server.lock`.

4. **The database process runs only as the replicated database's owner: when root runs a command, only the database process drops privileges.**
   - When the effective user is root and the replicated database's owner is not root, `cluster` starts `gpuworks-dqlite` with `SysProcAttr.Credential` set to the owner and group of the replicated database's directory, with no supplementary groups. The `gpuworks` process itself stays root.
   - **The relaxation and the drop are one value.** `store` has no separate switch: under the lease, the maintenance entry computes "run the database process as uid X, gid Y", and the owner check accepts "the user is root, and the database process runs as the owner" for that one open only. Only `store.OpenMaintenance` and the two read-only entries compute this value, and they pass it to `cluster` explicitly. `serve`, the cluster commands and every other caller do not pass it; the strict owner check of `openRuntimeDatabaseMode` is unchanged for them, and their database process has no credential.
   - **The drop target is taken under the lease, without following symbolic links.** The uid and gid come from `Lstat` of the canonical path `<db>.dqlite` under the lease. A symbolic link or a non-directory is refused. The database process is given this same canonical path. `<db>.dqlite` must belong to the data directory's owner, or `DatabaseOwnerError` refuses it. So the database process runs as root only when the data directory itself belongs to root: the data directory's owner cannot swap `.dqlite` for a directory belonging to root or another account and have root start the database process as that account.
   - **The dropped database process gets a fixed minimal environment**: `PATH`, `HOME=/`, `LANG=C`, and the role record switch `GPUWORKS_RAFT_RECORDS=1` (the only variable the database process reads), not `os.Environ()`. The same uid can read `/proc/<pid>/environ`, and the secrets exported in a root shell must not reach the service account that way. Without the drop (`serve`, the cluster commands) the environment is unchanged.
   - The `gpuworks` process itself writes no file in the replicated database's directory, so the drop concerns the database process only. The audit covers single-member directories without a transport identity (members are refused by decision 3):
     - `StartDatabase` only runs `MkdirAll` on a directory that exists;
     - `writeHelperTLS`, `transportWrite` and publishing the transport policy happen only with a transport identity;
     - the Unix socket is in the abstract namespace and is not on disk;
     - `<db>.dqlite.helper.lock` is created by the database process itself.
   - So `sudo gpuworks reset-password`, `migrate`, every `plugin` subcommand, `uninstall`, `host-setup` and extra commands all complete in one process.
     - Arguments, working directory and environment variables (`SUDO_USER`, `GPUWORKS_DATA_DIR`) are unchanged.
     - `clock reset` and `pstate clear` still require root and record the operator from `SUDO_USER` as before.
     - `host-setup` stays in the root process and verifies manifests against the roots compiled into the build.
   - A user that is neither the owner nor root (an operator in the service group, for example) gets `*store.DatabaseOwnerError`. Its text says to run the command with `sudo` or as the owner. This case is not escalated through `sudo` automatically.
   - When the database process fails to start as the owner, the refusal names the database process path used and says to run the installed binary. The typical cause is that the binary the operator ran sits in a directory the owner cannot enter (a release unpacked under `/root`, for example), and the database process sits beside it.
   - SQLite is unchanged: no drop; the file's own permissions decide.

5. **While the service runs, every command that opens a replicated database refuses.**
   - That includes the read-only commands that run beside a live server on SQLite: `plugin list`, `verify`, `state`, `compat`, `host-setup`.
   - The refusal comes from the `server.lock` of decision 3, and is the existing `serverRunningError`: `the server (pid N) is running; stop it first`. When the lock file names no live pid, it names the lock file.
   - When the lease is still held after `server.lock` is taken (an old process that does not honor `server.lock`, for example), it returns `*store.DatabaseInUseError`. The lease is what decides whether the database "is running"; the earlier checks on the command line only choose the wording.
   - The exception is the host setup hook of `install` and `upgrade`, which runs while the service is still running. When a package declares host setup steps and the replicated database cannot be read, it skips applying altogether (no prune), keeps the applied host setup as it is, and prints one warning telling the operator to run `sudo gpuworks plugin host-setup` once the server is stopped. A refusal would fail the whole `install` or `upgrade`; applying the empty set with prune would remove all host setup.
   - The running service is not asked to do it: `reset-password` is used when one cannot sign in, so there are no credentials to call the API with.
   - SQLite is unchanged.

6. **The `uninstall` resource checklist reads the backend served.**
   - SQLite: unchanged.
   - Replicated: opened in the root process as in decision 4, with the same whitelisted queries as SQLite. Starting the database process gets 1 minute of its own; the queries keep 10 seconds.
   - While the service runs, `server.database` is `unknown`; the way out is `gpuworks stop --dir <installation>` and then `uninstall`, or an explicit `--keep-resources`. `uninstall` does not stop the service to read the checklist: `--dry-run` promises not to stop it, and an actual uninstall does not stop it before confirmation either.
   - A build without the cluster runtime that meets a replicated database directory reports `server.database` as `unknown`, saying to run the installed binary (built with the cluster runtime).
   - `server.database` is `unknown` for several reasons, and `--json` scripts should not tell them apart by parsing text. So `uninstallcheck.Item` gains an optional `code` field. Its values are codes declared in `internal/server/messages`, with en/zh text in the same change as ADR 0067 requires, checked by a coverage test like `messages/plugin_hostsetup_test.go`:
     - `UNINSTALL_DATABASE_IN_USE`: the service is running;
     - `UNINSTALL_DATABASE_NEEDS_CLUSTER_RUNTIME`: this build cannot open the replicated database;
     - `UNINSTALL_DATABASE_NOT_READ`: it cannot be read for another reason, given in `details`.
   - All three are produced on the server side only (the agent's uninstall uses `uninstallcheck` too, but never produces them), so they live in `messages`, not in `proto`. `store` already depends on `messages`. The English `summary` stays as the fallback.

7. **The refusals of the maintenance commands add no product codes; the three reason codes of the checklist are declared in `messages` as ADR 0067 requires, with en/zh text.**
   - The refusals of the maintenance commands reach only command-line output and logs, and the command line has no locale (as ADR 0093 decision 7), so the core gives typed errors only: `NoDatabaseError`, `DatabaseOwnerError`, `DatabaseInUseError`, `ClusterMemberDatabaseError`, `ReplicatedDatabaseError`, plus the existing `SQLiteConversionRequiredError`. Callers tell them apart with `errors.As`; an extra command that needs codes maps them to its own (ADR 0067).
   - The checklist codes of decision 6 are different: `uninstall --json` is a check result scripts read. Following ADR 0067 and the repository's rule for codes, these codes are declared in `messages`, carry en/zh text, and are written into the command reference.

8. **`plugin compat` no longer takes "cannot read" as a pass.**
   - It reads the version markers on the backend served. A community build refuses a replicated database directory with `ReplicatedDatabaseError`.
   - Binaries from before this ADR still report "compatible": they treat a replicated database as no database. The command reference says to run `compat` with a release that includes this ADR before downgrading a replicated installation.

9. **The installation is matched by data directory.** `maintenanceDatabasePolicy` recognizes a maintenance command as belonging to an installation by the file `<data>/gpuworks.db`; on a replicated database it never recognizes it and falls back to the owner-only policy. It now matches by data directory: when `--db` names `gpuworks.db` in an installation's data directory, the installation's permission policy applies whether or not that file exists.

## Test plan

Seams needed:
- the effective user check in `store` (the owner check, and whether to drop) is an injectable function, so tests reach "owner mismatch" and "root drop" without root;
- the function in `cluster` that builds the database process command can be called on its own, and tests check the `SysProcAttr.Credential` it gives;
- `cli.Options.servingBackend()` is replaceable in tests, so untagged `cli` tests also reach the command-line part of the replicated branch;
- choosing the drop target (`Lstat` results, data directory owner, effective user → uid/gid or a refusal) is an untagged, unix-only pure function returning uid and gid, not `syscall.Credential`.

| Layer | What | Where it runs |
|---|---|---|
| Untagged, hermetic | `store.OpenWith` refuses a replicated database directory and creates nothing; `support-bundle` creates no file on a replicated database directory; a community build's `compat` refuses instead of passing; the pre-lease decision runs in order (step 1 read-only decision → `server.lock` → member check → lease), and creates nothing with no data directory or no native directory (no directory, no `server.lock`, no lock file); the `reset-password` resolver decides by backend; the host setup hook does not call `Apply` when the read is refused; `clock reset` and `pstate clear` still require root and record `SUDO_USER`; the `code` of `uninstall --json` follows the reason, and each of the three codes has en/zh text in `messages` (coverage test); a `server.lock` or lease file that is a symbolic or hard link is refused and its target left unchanged, and root hands over only a lock file it owns; choosing the drop target: a symbolic link or a non-directory is refused, a `.dqlite` whose owner differs from the data directory's is refused (never root unless the data directory belongs to root), a user who is neither root nor the owner is refused; the dropped database process's environment holds only the fixed variables; `maintenanceDatabasePolicy` matches by data directory; the existing cases of every command on SQLite are unchanged | `make test`, OSS CI |
| Tagged, real database process | The normal path of `OpenMaintenance` (core and extension migrations, leftover terminal sessions stay open); the refusals: lease held, a `gpuworks.db`, join, maintenance, restore markers, a two-member `cluster.yaml`, an empty native directory, owner mismatch (through the injected effective user); `migrate` and `reset-password` succeed end to end on a replicated database and fail on master (`reset-password` reports no database, `migrate` creates `gpuworks.db`); the two read-only entries; `serve` waits instead of failing while a maintenance command holds the locks; the relaxation only comes with the drop: `serve` with an injected root effective user still refuses another account's replicated database, `serve` and the cluster commands build database process commands with no credential, and a user who is neither root nor the owner is refused before any lease or database process | Locally with `GPUWORKS_DQLITE_BIN=<database process> GPUWORKS_TEST_STRICT=1`, by test name with `-run`; OSS CI only compiles them (`make check-tagged-build`); they run in full in the CI of the build that ships the database process, with `make test-dqlite-engine` against the pinned OSS commit |
| Manual (Linux host, across accounts) | Root runs `gpuworks reset-password` on a replicated database owned by another unprivileged account: the database process runs as the owner (`/proc/<pid>/status`); afterwards every file under the replicated database belongs to the owner, and the owner reopens it with the data intact; after `kill -9` on the parent the database process exits; `/proc/<pid>/environ` holds only the fixed variables; an operator in the service group running it without `sudo` gets `DatabaseOwnerError` | The merge request records the host model, kernel, date and results |

## Extension level

No new extension point. `Env.OpenMaintenanceStore` is an existing L1 interface (ADR 0084 decision 1); its signature is unchanged, it only opens on the backend served and gains the typed refusals of decision 2. The exported names a build matches with `errors.As` (`app.ServingBackend`, `store.OpenMaintenance` and the error types of decision 7) are pinned by a surface test.

## Trade-offs

- **Refuse while the service runs vs have the service do it.** Having the service do it needs a local privileged channel (a socket and authentication), and `reset-password` is used exactly when there are no credentials. The cost of refusing: changing a password, migrating, installing a plugin or looking at plugin state on a replicated database all need a brief stop. A single server has only one server anyway, and the stop takes seconds. The user chose to refuse on 2026-12-02.
- **How root reaches a replicated database as its owner: drop only the database process vs re-run the whole command as the owner.** The outcome the user set on 2026-12-02 is that commands such as `sudo gpuworks reset-password` just work on a single server with a replicated database; the mechanism is left to the implementation.
  - Re-running the whole command needs: an argument that guards against recursion; `--data`, `--db` and `--config` resolved to absolute paths; a working directory the owner can enter; the password passed on standard input (a command line through `sudo` reaches the system log); the exit status passed through; logging only once; a binary the owner can execute. It also loses `SUDO_USER`.
  - The commands that need root themselves (`uninstall`, `host-setup`, `clock reset`, `pstate clear`) would also need a separate read subcommand running as the owner and printing JSON. For `host-setup` that output would cross a privilege boundary, so the root side would have to verify the manifests again.
  - Dropping only the database process needs none of that: one process, arguments and environment unchanged. The cost is confirming that the `gpuworks` process itself writes no file in the replicated database's directory (the audit of decision 4), and that the database process is still killed when its parent exits after the drop.
  - On 2026-12-02 this was verified with the real database process on a Linux build host (Ubuntu 24.04, kernel 7.0, Go 1.26):
    - an unprivileged account created a single-member replicated database and wrote one row;
    - root opening it without the drop was refused by the existing owner check;
    - root opening it with the owner's credentials set on the database process wrote a second row; afterwards all 11 files under the replicated database's directory and the data directory (including the new log segment written in this root run) belonged to the original account;
    - the original account reopened it, and both rows were there;
    - after root opened it, `kill -9` on the parent made the database process running as the owner exit at once. Go's `forkAndExecInChild` runs `PR_SET_PDEATHSIG` after setting the credentials, so `Pdeathsig` still holds after the drop;
    - afterwards no file in the directory belonged to root, and the data was intact.
  - So the drop was chosen: smaller, and safer. A non-root operator in the service group needs `sudo` either way; here it gets a typed refusal.
- **`migrate` creating a replicated database in an empty directory vs refusing.** Creating it would do the first `serve`'s work (the cluster identity, the database process's directory layout), while `migrate` exists to upgrade a database that exists. On SQLite, creating an empty database stays.
- **The backend from `store` (as the tickets suggested) vs from `app`.** See decision 1.
- **A code for the checklist reason vs text only.** `uninstallcheck.Item` had no code field; `--json` is read by scripts, and telling three reasons apart by text alone forces scripts to parse it.

## Consequences

- On a single server with a replicated database, `reset-password`, `migrate`, every `plugin` subcommand and extra commands require the server to be stopped, and run as root (`sudo`) or the replicated database's owner. `uninstall` either stops the server first or takes `--keep-resources`. The command reference (including the statement in `cli.md` that reset-password needs no sudo) and its English translation are updated with it.
- Running these commands on a replicated database with a binary outside the installation directory (the one in a downloaded release, for example) finds no database process beside it and reports `gpuworks-dqlite is not installed beside the server executable`. The command reference says to run the installed binary.
- When root runs plugin commands, the owner of new files under `<data>/plugins/` does not depend on the backend; this ADR does not change it.
- `store.OpenWith` refuses, for every caller, to create a SQLite file beside a replicated database. A community build refuses a replicated database directory the same way.
- `support-bundle` is not in this ADR. On a single-member replicated database it still looks for `gpuworks.db` as SQLite and reports that the database does not exist, without creating a file. The user decided on 2026-12-02 to track it in a separate ticket, GWKS-653.
- In a build with the cluster runtime, the experience environment first creates a SQLite database and is then refused by `serve` with `SQLiteConversionRequiredError`, so it does not start. Its data directory has no replicated database at first, so the refusal of decision 2 does not reach it; this ADR does not change how it behaves, and it is tracked in a separate ticket, GWKS-654.
- This ADR closes the gap in item 1 of the Consequences of ADR 0093 (the maintenance commands opening the database as SQLite only); items 2 and 3 (the two upgrade snapshots) are handled separately. Until they are all resolved, the release build of an ordinary single server still cannot switch to the build with the cluster runtime.

## Implementation status

Implemented: `app.ServingBackend`, `store.OpenMaintenance`, `store.CheckMaintenanceDatabase`, `store.ReadPluginMarkersWith`, `store.ReadUninstallInventoryWith`, the guard in `store.OpenWith`, the error types of decision 7, the database process drop (`cluster.HelperAccount`, `DatabaseConfig.RunAs`), the `code` field of `uninstallcheck.Item` with the three `messages` codes, and the command-line paths of decisions 1 to 9.

Since then (GWKS-653) `support-bundle` also opens the main database with the serving backend through the entry point of decision 2, so the item under "Consequences" saying it still reports a missing database no longer holds: when the replica cannot be opened (the server runs, another owner, and so on), it collects the files and logs alone, marks `db/` as failed to read with the reason, and creates nothing beside the replica.

<!-- translation-source-sha256: 6d4dff7e52d602bafd48f0f053bd5badeed924922f9dde34123ea45c099fd75c # ADR 0107: Commands That Open the Main Database Outside Serve Open It With the Backend the Build Serves; a Replicated Database Belongs to One Process at a Time, and Its Database Process Runs Only as Its Owner -->
<!-- translation-source-sha256: 574d0b6d125f429e392123093dc113bab25d788c8ef45c5e88c5a05a89d533a0 ## Background -->
<!-- translation-source-sha256: aab6afd61ee9a097dac611aae6b9cd5d4039b36d2a278a22b93b5465905e0a45 ## Decision -->
<!-- translation-source-sha256: eb1abed927e2b9a2c45b41a65b0d6f4a77a877993f5e2952472ea4ece6f83e6a ## Test plan -->
<!-- translation-source-sha256: dc6e43c068387cde2fecc95aaff0a62f8b7293d59b6f8aab0cfe186aae87df69 ## Extension level -->
<!-- translation-source-sha256: 07ff779d442a26543deb0472d87a2d13dcd34ec5ca93d67e9c8f86845fc14ce8 ## Trade-offs -->
<!-- translation-source-sha256: a411ab58c956bef9b229523557548c28203afc54fd9544fe4b3ab9d671da1781 ## Consequences -->
<!-- translation-source-sha256: c14a1aee41a392b82874b9ade1a51fbc6d44acb8ce7c09bcb838de36d7ee18a1 ## Implementation status -->
