# ADR 0113: Uninstall Recognizes the Product's Own Drop-ins: It Removes Them by Declared Name, and Every Other `.conf` Still Refuses

Date: 2026-12-03 · Status: Accepted, implemented. Supplements the install hooks of [ADR 0070](0070-extension-tiers-and-edition-boundary.md) decision 2 (passed through `cli.Options`, `selfinstall.InstallHook`) and the rule for drop-ins written by hooks in [ADR 0092](0092-host-identity-root-steps-run-system-tools.md) decision 7; takes effect together with the `kill-mode.conf` of [ADR 0112](0112-server-unit-kill-mode-mixed.md). Fixes GWKS-610. On 2026-12-03 the product owner decided four points: an edited product drop-in is removed on uninstall and listed in the plan (decision 5); open-source v26.12.0 is affected too, so the ticket's scope widens and the fix is backported to 26.12.1 (Consequences); `uninstall` refuses cluster members from now on, a host left with a failed join's `.join` marker gets manual steps only, and the member-removal command belongs to GWKS-453 (decision 8); operator overrides that do not touch identity (such as `LimitNOFILE=`) keep blocking uninstall, and the refusal lists each file (first item of What This ADR Does Not Do).

## Background

Before `gpuworks uninstall` deletes `gpuworks.service`, it establishes that the unit belongs to this installation. The base unit has exactly one line `ExecStart=<dir>/gpuworks serve --config <dir>/server.yaml`, and the service account comes from its `User=` (`validateUninstallUnit` in `selfinstall/uninstall_paths.go`, `unitUser` in `installation.go`). A drop-in can change those settings, so `CheckUninstallServiceOverrides` (`selfinstall/uninstall_service.go:14-58`) refuses as soon as it sees one `.conf` not starting with `.` in any systemd search path or prefix directory: `cannot establish service ownership with systemd overrides in …; inspect them before uninstalling`. It cannot tell who wrote a drop-in.

The product writes drop-ins itself:

| Drop-in | Written by | Beside which unit | Since |
|---|---|---|---|
| `host-identity.conf` | The open-source core install hook `hostIdentityHook` (`internal/server/cli/host_identity.go`), command-line `install` and `upgrade` | `gpuworks.service.d/` | 2026-11-19 (8c73eac04), shipped in v26.12.0; its content changed once in ADR 0092. The v26.12.0 drop-in runs `host-identity-exec` from the same directory |
| `license-host-identity.conf` | Enterprise `license.HostIdentityHook` (`install`, `upgrade`); `cluster install` and `cluster upgrade` write the same one for each member | Single server `gpuworks.service.d/`; member `gpuworks-cluster-<hash>.service.d/` | Released in the enterprise edition |
| `kill-mode.conf` (`selfinstall.KillModeDropIn`) | Enterprise `cluster upgrade`, before it stops each member (ADR 0112 decision 6) | `gpuworks-cluster-<hash>.service.d/` | In progress in the enterprise edition; never written for a single server |

No other code in either repository writes a drop-in beside the server's unit (the agent writes `docker.service.d/zz-gpuworks-proxy.conf`, which has nothing to do with the server's unit).

So no server installed under systemd can be uninstalled:

- The ticket says enterprise edition, but the open-source edition is affected the same way. The `host-identity.conf` the core hook writes is in `gpuworks.service.d/`, and `CheckUninstallServiceOverrides` refuses it just the same (checked against a temporary directory while drafting this ADR). Every open-source systemd installation since v26.12.0 is affected.
- The existing tests did not catch it: the uninstall fixture of `hooks_test.go` only records the `tee` and `rm` commands, so the drop-in never actually exists on disk and the check passes. This is exactly the "lenient stub" the development rules warn about. Besides, `validateUninstall` scans the real `/etc` and `/run` (`uninstall_paths.go:53`), where a test cannot place files.
- The install layout reference says "uninstall removes only `host-identity.conf` and the legacy `host-identity-exec`, and keeps other drop-ins", which is not what happens.
- The enterprise `scripts/check_server_unit_kill_mode.sh` (ADR 0112's real-systemd case) removes the drop-in directories by hand during cleanup, precisely because `uninstall` refuses.

Cluster members have a separate gap: `install` (its stopped-service steps), `upgrade`, `restart` and `stop` all call `refuseClusterMember` (`selfinstall/cluster_member.go`); `uninstall` does not. A member's unit is `gpuworks-cluster-<hash>.service`, not `gpuworks.service`, so when `uninstall` runs against a member's directory, `readInstallation` finds no unit and carries on as if the installation were detached (nohup). The enterprise edition has no command that removes a member either.

The root cause is architectural: the core does not know which drop-ins the product wrote. The ticket proposed two remedies: hooks declare the file names, or the names are kept in an install record.

## Decision

1. **The product's drop-in names are declared in code, with no separate record; single servers and members each have a set.**
   - `selfinstall` gains an interface `DropInOwner` with the method `DropIns() []string`, written the same way as `ServiceGroups`. Whoever writes drop-ins lists every name (without `.conf`) it has ever written for the server's unit.
   - Once a name has been written it stays declared, including a name no longer written, so later releases still recognize files an earlier release left behind.
   - **The single-server set**, for `gpuworks.service.d/`: the core hook's `host-identity`, plus the names this build's install hooks declare (enterprise `license-host-identity`).
   - **The member set**, for `gpuworks-cluster-<hash>.service.d/`: `kill-mode` (a new constant `selfinstall.KillModeDropInName`, placed with `KillModeDropIn`), plus the names the enterprise `clustercli` declares (`license-host-identity`). Only the enterprise cluster commands write beside a member's unit, so they define this set; the core provides only the constant and the check functions. `kill-mode` is not in the single-server set: a single server never gets it.
   - **Names are checked at write time.** `selfinstall.WriteDropIn` takes the writer (`DropInOwner`) and returns an error, running no command, when the name is not in the writer's `DropIns()`. A hook that forgot to declare fails at `install`, instead of surfacing only at uninstall. The enterprise `clusterWriteDropIn` takes a name instead of a path, builds the path from the member directory and the name, and checks the name against the member set the same way.
   - Not an install record: `installation` holds to "an installation is read from the machine and recorded nowhere else" (`selfinstall/installation.go:27-29`), and a single server has no install record a field could be added to. Moreover, the drop-ins `cluster upgrade` writes on members never pass through the single-server install flow.
2. **A product drop-in's content may use only a closed allowlist (`selfinstall.CheckDropInContent`).**
   - Parsing follows systemd's syntax: comment lines (starting with `#` or `;`) and blank lines are dropped, whitespace may surround `=`, lines ending in a backslash are joined first, and key names are compared whole.
   - Only these are allowed:
     - the section header `[Service]`; no other section;
     - `ExecStartPre=` (the product's pre-start steps; neither `ExecStart=` nor `ExecStartPost=` is on the list);
     - `KillMode=`;
     - `Environment=`: split into words by systemd's quoting rules, one line may carry several assignments, every word must be `name=value`, and the name may not be `GPUWORKS_DATA_DIR`, `GPUWORKS_ADDR` or `GPUWORKS_TRUSTED_PROXIES`. Those three are the settings `serve` reads from the environment when there is no `server.yaml` (`applyLegacyEnv` in `cli/server_config.go`), which older units used to name the data directory; should `serve` ever read another setting from the environment, it is added here.
   - Everything else is refused, including `User=`, `Group=`, `DynamicUser=`, `EnvironmentFile=`, `PassEnvironment=`, `RootDirectory=`, `RootImage=`, `BindPaths=`, `BindReadOnlyPaths=`, and lines that cannot be parsed, such as unbalanced quotes. Anything off the list is taken as possibly changing what the unit runs, as whom, or which data it reads.
   - Every content the product has written is on the list: the core drop-in from before ADR 0092 (v26.12.0 included) has only `ExecStartPre=`; the core and enterprise drop-ins since ADR 0092 add one `Environment=…_HOST_IDENTITY_DIR=…` line; `kill-mode.conf` has only `KillMode=mixed`. The earlier enterprise drop-in that ran `license-host-identity --write` also has only `ExecStartPre=`.
   - Implementation note (2026-12-03):
     - An `Environment=` value may carry `%n`; any other `%` (`%%` included) and any backslash is refused. Since 2026-12-02 the enterprise edition's `license-host-identity.conf` names the unit's own copy directory with `%n` (`Environment=GPUWORKS_EE_HOST_IDENTITY_DIR=/run/gpuworks-ee/host-identity.%n`), and refusing it would break decision 6. `%n` expands to the unit's name, which holds no blank, quote or `=`, so it cannot change how the value splits into words; a variable's name is still letters, digits and underscores only, so `%n` cannot reach a name.
     - Where systemd 255 reads a line differently, the content is refused rather than imitated: a NUL, a lone `\r` not part of `\r\n` (systemd ends a line at either), a line ending in two or more backslashes (systemd reads an even number as escaped backslashes, not a continuation), and a trailing backslash followed by spaces or tabs (systemd continues a line only when its last character is the backslash). All four were checked on systemd 255.4; the product writes none of them.
   - `WriteDropIn` and the enterprise `clusterWriteDropIn` both call it before writing. It is the second rule for drop-ins written by hooks, after "root steps run only system tools" from ADR 0092 decision 7.
3. **How uninstall classifies a `.conf`.** `CheckUninstallServiceOverrides` gains a parameter carrying the single-server set, and judges each `.conf` as follows (files starting with `.` are ignored as before):
   - **The unit's own drop-in directory** is defined by its cleaned path: `filepath.Clean(<directory of the unit file>/<unit name>.d)`. A search path that cleans to the same directory counts as that one directory: `/etc/systemd/system` in the default search list is the unit's own directory and is scanned twice today (`uninstall_service.go:25`); the duplicate goes.
   - In that directory, a file whose name is in the single-server set and whose content passes the allowlist of decision 2 is a product drop-in, not an override.
   - A name in the set whose content is not on the allowlist: refused. The error names the file and its first disallowed line.
   - Every other `.conf` refuses as before: names in this directory that are not in the set, and any `.conf` in the other search paths (`/run/systemd/system`, `/usr/lib/systemd/system` and so on) or prefix directories (`service.d`), even under the same name. The product writes only to the one directory beside the unit.
   - The error lists each refused file, instead of naming only the directory.
   - The search paths are injected through the `Installer`, defaulting to systemd's standard paths; tests pass temporary directories.
   - The public entry point unit (`uninstallExposeUnitOwned`) passes an empty set, so its behavior does not change.
4. **When and in which order things are removed.**
   - Product drop-ins in the unit's own directory are deleted one by one only **after** `RemoveUnit` (`disable` → delete the unit file → `daemon-reload`, `service.go:55-66`) **has succeeded**. When `RemoveUnit` fails, uninstall writes back only the unit file, as it does today (`uninstall.go:183-192`); no drop-in has been touched, so the restored unit still starts with them and the enterprise fingerprint does not lose its two DMI parts.
   - Then hooks' `Uninstall` runs (`runUninstallHooks`). Here the core hook deletes the `host-identity-exec` that v26.12.0 leaves in the same directory.
   - Last, the directory is removed if it is empty; if other files remain, it stays and is listed in the report's `kept`. `rmdir` comes after the hooks because in a v26.12.0 installation the directory still holds `host-identity-exec` until the hooks have run.
   - The preview (`--dry-run`) and the plan before confirmation list each of these drop-ins under `remove:`.
   - Hooks' `RemoveDropIn` for these files becomes a no-op, but needs no change.
5. **An edited product drop-in is removed too, with no comparison against expected content.**
   - Content is not compared, for three reasons: it changes between releases (ADR 0092 changed it once); it depends on host facts (the service group, the primary group of a member's SSH user); and a console upgrade does not run hooks, so the file on disk is often the one an earlier release wrote. Comparing would block exactly the existing installations GWKS-610 is about.
   - An edited product drop-in is removed as well: command-line `install` and `upgrade` overwrite it in full every time, and the install layout reference already says "put your own changes in a drop-in of your own". Keeping on uninstall an edit that no upgrade keeps would serve no purpose.
   - Edits that do matter for ownership are stopped by the allowlist of decision 2: any edit beyond it makes uninstall refuse.
6. **Existing installations need no migration.**
   - The two sets cover every drop-in the product has written, and all of their contents are on the allowlist of decision 2 (see its last item but one).
   - So running `uninstall` with a binary containing this ADR uninstalls an existing system, with no prior upgrade, reinstall or manual file removal.
7. **Downgrades.**
   - A binary from before this ADR still refuses under the old rule. Remedy: uninstall with a binary containing this ADR, or inspect the files the error names and remove them by hand.
   - A binary that contains this ADR but does not know a name a later release added refuses only that file, and gives its path in the error.
   - Refusing is always the safe direction: an unknown name is treated as an override.
8. **`uninstall` refuses a cluster member, and the error gives the manual steps.**
   - Placement matches `upgrade` (`upgrade.go:89-96`) and `restart` (`restart.go:30-35`): `refuseClusterMember("uninstall")` is called after `readInstallation` and `adoptLayout`, before `uninstallPaths` and `validateUninstall`. `refuseClusterMember` reads `i.layout.DataDir`, which is right only after `adoptLayout` when `server.yaml` places the data directory outside the install directory.
   - Removing a member changes the cluster's membership, which a single-server uninstall cannot do; this ADR does not provide it.
   - `ClusterMember` also counts an unfinished join (`gpuworks.db.join`) and a join configuration (`cluster-enrollment/config.json`) as a member. A host left with such a marker by a failed join could then never be uninstalled with `uninstall`, so the refusal message and the [CLI reference](../reference/cli.md#gpuworks-uninstall) give the manual steps:
     1. Stop and disable the unit that runs this install directory: for a member it is `gpuworks-cluster-<first 16 hex characters of the SHA-256 of the install directory's absolute path>.service`; a single server whose join failed may still have `gpuworks.service`.
     2. Delete the unit file and its `.d` directory, then run `systemctl daemon-reload`.
     3. Delete the install directory by hand, plus any data and log directories `server.yaml` points to outside it.
     - If the host is still a voting member of the cluster, a three-member cluster keeps its majority once it is gone, but until the membership is changed one more failure loses the majority. The member-removal product command belongs to GWKS-453.
   - A later member-removal command uses the same check function and the member set on `gpuworks-cluster-<hash>.service.d/`.
9. **Retrying after an interruption: clean up only when the unit file is absent.**
   - Situation: an earlier uninstall deleted `gpuworks.service` but had not yet deleted all of the drop-ins.
   - Both conditions must hold: `os.Lstat(UnitPath())` reports "does not exist", and `systemctl show -p LoadState gpuworks` answers `not-found`. Then product drop-ins in `<unit dir>/gpuworks.service.d/` that are in the single-server set and whose content is on the allowlist are deleted, and the directory too if it is empty; a `.conf` that is not the product's stays and is listed in `kept`.
   - When `systemctl` cannot answer, answers any other state, or the host has no systemd, nothing is touched.
   - The test cannot be "the installation is treated as detached". `readInstallation` counts an installation as nohup both when the unit is absent and when `gpuworks.service` runs the binary of another install directory (`unitRuns` at `installation.go:69-71`). Cleaning up on the latter would delete the `host-identity.conf` and `license-host-identity.conf` of another installation, for example the running one under `/opt/gpuworks`.
10. **Enterprise changes.**
    - `license.HostIdentityHook` implements `DropIns()`, returning `license-host-identity`, and calls `WriteDropIn` with the new signature.
    - `clustercli` declares the member set; `clusterWriteDropIn(ctx, dir, name, content)` checks the name and the content (decisions 1 and 2). `cluster_upgrade_drop_ins.go` uses `selfinstall.KillModeDropInName` instead of the literal `"kill-mode.conf"`.
    - Follow-up: the fallback in the cleanup of `scripts/check_server_unit_kill_mode.sh` that deletes drop-in directories by hand exists only because `uninstall` refuses; once this ADR is implemented it goes, and that real-systemd case cleans up through `uninstall`.

## What This ADR Does Not Do

- It does not change the protection of operator overrides: any `.conf` the product did not write still refuses uninstall, even one that only sets something unrelated to ownership such as `LimitNOFILE=`, and the refusal lists each file. The product owner decided on 2026-12-03 to keep this protection rather than relax it to "refuse only overrides that change ownership settings".
- It adds no signature or hash marker to drop-ins and writes no install record (see Trade-offs).
- It provides no command that removes a cluster member (decision 8); that belongs to GWKS-453.
- It does not change the same kind of check agent uninstall makes on `gpuworks-agent.service.d/`: the agent writes no drop-in beside its own unit, so every `.conf` there is the operator's.
- It does not delete the copies under `/run/gpuworks*/host-identity.*`; they stay until reboot as before (ADR 0092 Consequences).
- It does not change launchd or the detached mode: neither has a unit directory, so hooks never write a drop-in there.

## Trade-offs

- **Declared in code vs an install record.** A record is one more piece of data, plus handling "record and disk disagree". The drop-ins `cluster upgrade` writes on members over SSH would need the record written on every member as well, and existing installations have no record, so a migration rule recognizing files by name would still be needed. Declaring in code needs no migration: the names are already in the binary. The cost is that a downgrade to a binary that does not know some name refuses (decision 7), which is the safe direction.
- **A self-describing marker (a first comment line with the name and the sha256 of the content) vs recognition by name.** A marker can tell whether the content was edited, but the existing unmarked files would still need a by-name migration rule. A command-line upgrade runs the old binary's hooks and a console upgrade runs none, so unmarked files would remain for a long time. And detecting edits buys nothing, since upgrades overwrite edits anyway (decision 5).
- **Verbatim comparison with expected content vs an allowlist.** Comparison blocks exactly the existing installations that went through a console upgrade and carry content from an earlier release. The allowlist looks only at what the content can do.
- **Allowlist vs denylist.** A denylist must name every setting that can change what runs, as whom, or where data lives (`EnvironmentFile=`, `RootDirectory=`, `BindPaths=` and more), and each one it misses gets through; an allowlist that misses something only refuses once too often, and the product's contents use only four kinds of line.
- **An edited product drop-in: remove vs refuse.** Refusing leaves the operator facing a file the product wrote, with no clear course of action, and the next upgrade would overwrite it anyway. Before removal, the plan lists each of these paths, and an interactive uninstall asks for confirmation first.
- **Only the directory beside the unit vs every search path.** The product writes only to `<unit dir>/<unit>.service.d/`. A file of the same name in `/run/systemd/system` or similar was not written by the product; it may be a copy of a product file made in order to change it, and is treated as an override.
- **Checking names at write time vs only at uninstall.** Checked only at uninstall, a hook that forgot to declare surfaces only when someone uninstalls, after it has shipped; checked at write time, the first `install` test fails.

## Verification

- **Open-source unit tests** (default build, `selfinstall` and `cli`):
  - The fixture has to write to disk: the uninstall tests' runner really executes `mkdir`, `tee`, `rm` and `rmdir` on a temporary unit directory, so the drop-ins exist on disk; the search paths are injected as temporary directories, so the real `/etc` and `/run` are never read. Run it once against the code before the change and confirm it reproduces `cannot establish service ownership`.
  - Tests assemble hooks through `Options.installHooks` in `cli` (`plugin_host_setup.go:250`), with the real `hostIdentityHook` rather than a separate fake.
  - A systemd installation with the core `host-identity.conf` can be uninstalled: once with the current content, and once with the v26.12.0 content and `host-identity-exec` in the same directory. In both cases the unit, the drop-in, `host-identity-exec` and the directory are removed, each listed in `removed`.
  - A hook declaring `license-host-identity`: its file is removed; calling `WriteDropIn` with an undeclared name returns an error and runs no command.
  - `kill-mode.conf` in `gpuworks.service.d/`: refused (it is not in the single-server set).
  - An `override.conf` in the same directory: refused, nothing removed, the unit still in place.
  - Allowlist: a product-named file containing `ExecStart=`, `User =` with spaces, `Group=` written across a continuation, `Environment="GPUWORKS_DATA_DIR=/x"`, `Environment=A=1 GPUWORKS_ADDR=:1`, `EnvironmentFile=`, `PassEnvironment=`, `BindPaths=`, a `[Unit]` section, or a line with unbalanced quotes is refused, and the error shows that line. All four current and historical product contents pass.
  - A file of the same name in another search path: refused; the unit's directory appearing twice in the search list is scanned once.
  - A product drop-in with an added line `Environment=FOO=1`: removed, and listed in the plan.
  - `daemon-reload` fails: the unit file is written back, and every drop-in is still there, as is `host-identity-exec`.
  - Interrupted retry: with the unit file absent and `LoadState=not-found`, product drop-ins are removed and a foreign `.conf` stays and is listed in `kept`; when `systemctl` fails or answers `loaded`, nothing is touched; when `gpuworks.service` runs the binary of another directory, its drop-ins are left as they are.
  - `--dry-run` changes nothing and its report lists the drop-ins to be removed.
  - Cluster members: with the data directory placed outside the install directory through `server.yaml`, `uninstall` on the installation returns `ErrClusterMember`; so does an installation with only a `gpuworks.db.join` marker. Neither changes anything, and the error carries the manual steps.
- **The `systemctl` fixture reproduces real behavior** (every unit test above uses it):
  - with the unit file gone and only `<unit>.service.d/` left, `systemctl show -p LoadState gpuworks` answers `not-found` (as real systemd does: a drop-in directory alone does not make a unit `loaded`);
  - `disable` on a unit that does not exist returns an error;
  - `daemon-reload` can be made to fail, leaving the files on disk as they were;
  - any command not scripted returns an error instead of succeeding by default.
  - These answers are checked against the same assertions in the real-systemd case below: where the two disagree, the fixture is corrected to match real systemd.
- **Enterprise repository**:
  - The uninstall round trip uses the hooks really assembled by `cmd/gpuworks-ee/options.go:40`, and asserts that both `license-host-identity.conf` and `host-identity.conf` are removed.
  - `clustercli` asserts that every drop-in name it writes is in the member set, and that `CheckDropInContent` runs before the write.
  - The GWKS-583 real-host scenario script drops its "remove the drop-in by hand first" step.
- **Real systemd, run automatically in the open-source CI, with no new job.**
  - The case `TestUninstallProductDropInsOnRealSystemd` (`internal/server/cli`) sits in the same package as `TestHostIdentityDropInAsRoot`. It joins the existing "Host identity drop-in as root" step of shard 1 of the GitHub workflow's `test` job (`.github/workflows/ci.yml:138-143`): its name is added to the `-test.run` pattern and it runs from the same compiled `cli.test`, with no new job and no new step. That job runs on an `ubuntu-24.04` VM, not in a container, under `sudo`, so PID 1 is systemd; the VM is thrown away afterwards, so the case may write to `/etc/systemd/system` directly.
  - It runs only with `GPUWORKS_TEST_REAL_SYSTEMD=1`, which only that step sets. GitLab's `core-test` also runs as root, but in a container without systemd; it does not set the variable and the case skips. With the variable set, the case fails rather than skips when it is not root, when PID 1 is not systemd (`/run/systemd/system` is missing), or when `gpuworks.service` already exists.
  - Main case: install with a real `install --dir <temp dir> --service-user <temp account> --yes` under systemd, using the server binary built for the test and the real hooks assembled by `Options.installHooks`, plus a test hook declaring `license-host-identity` that writes a second product drop-in. After installing, assert that `systemctl show -p LoadState -p ActiveState gpuworks` is `loaded`, `active` and that `gpuworks.service.d/` holds both drop-ins. Then run `uninstall --dir <temp dir> --purge --yes`. Assert:
    - it exits successfully;
    - `/etc/systemd/system/gpuworks.service`, `host-identity.conf`, `license-host-identity.conf` and the `gpuworks.service.d/` directory no longer exist;
    - `systemctl show -p LoadState gpuworks` is `not-found`.
  - Control case: install the same way, then put a `zz-operator.conf` containing only `[Service]` and `LimitNOFILE=65536` in `gpuworks.service.d/` and run `daemon-reload`. `uninstall --purge --yes` must fail with the path of `zz-operator.conf` in the error. Assert that the unit is still `loaded`, that both product drop-ins and the operator's file are still there, and that the install directory was not deleted. This shows the case tells product drop-ins from operator overrides. The control case finally deletes `zz-operator.conf` itself and uninstalls again, leaving the VM clean.
  - Checking the fixture: before installing, the test creates only `/etc/systemd/system/gpuworks.service.d/` with one product drop-in in it, runs `daemon-reload`, reads `LoadState` and confirms `not-found` (the fixture's answer in that state, and the precondition of decision 9's retry cleanup), then deletes it and runs `daemon-reload` again.
  - On failure: `GPUWORKS_KEEP_ON_FAILURE=1` keeps the installation and the unit so the VM can be inspected; by default `t.Cleanup` stops the service and removes the unit and directories.
- **Enterprise edition**: ADR 0112's `check_server_unit_kill_mode.sh` needs a host with systemd as PID 1; every enterprise pipeline job runs in a container without systemd (the script's header says so at lines 20-23), so it is run by hand and no CI file calls it. Once the fallback named in decision 10 is gone, its cleanup goes through `uninstall --purge`, so each manual run also checks a real enterprise uninstall. Automated real-systemd coverage in the enterprise edition waits for a runner with systemd and gets its own ticket.
- **The implementing PR states** which cases ran on real systemd (the job link of that GitHub step, or the host and systemd version of a manual run) and which ran only against the fixture.

## Consequences

- Single servers of both editions installed under systemd can be uninstalled, existing installations included, with no manual step.
- Release (decided by the product owner on 2026-12-03):
  - GWKS-610's scope widens from the enterprise edition to the open-source edition: since v26.12.0, open-source installations under systemd cannot be uninstalled either.
  - The fix is backported to 26.12.1.
  - Until then, the release notes give the manual workaround: as root, delete `host-identity.conf` (and, in the enterprise edition, `license-host-identity.conf`) from `/etc/systemd/system/gpuworks.service.d/`, run `systemctl daemon-reload`, then run `uninstall`. Any other `.conf` in that directory is an operator's own override; inspect it before deciding whether to delete it.
- The install hook contract gains two rules:
  - whoever writes a drop-in for the server's unit declares its name, or the write fails;
  - the content uses only the allowlist of decision 2.
  - The interface comment in `hooks.go` and [Extension points](../dev/extensions.md#组合方式) state both.
- An operator's own overrides still block uninstall. The error now lists each file, which makes them easier to inspect.
- Manual edits inside a product drop-in are removed on uninstall, consistent with their being overwritten on upgrade.
- `uninstall` no longer proceeds on a cluster member or on a host left with a failed join's marker; those are cleaned up with the manual steps until a member-removal command exists.
- Documents to update alongside:
  - the uninstall notes in [Install layout](../reference/install-layout.md#systemd-单元);
  - the [CLI reference](../reference/cli.md#gpuworks-uninstall), covering the member refusal, the manual steps and the handling of drop-ins;
  - the "Uninstall" section of the enterprise `install-upgrade-rollback.md`, and `control-plane-cluster.md`.

<!-- translation-source-sha256: d06cb5df01059a523c2ae2ae6f018ea90801cff67f0c1f8feb97f0fd81967728 # ADR 0113: Uninstall Recognizes the Product's Own Drop-ins: It Removes Them by Declared Name, and Every Other `.conf` Still Refuses -->
<!-- translation-source-sha256: b8b60f767bc38cd4a080b08586f9557c0196678cf8593e372f31f2dd6393f9f4 ## Background -->
<!-- translation-source-sha256: 96f52531e1a9759e818aee0e7643caccec96ec07990fa7f6d67fe2f2b41f42d8 ## Decision -->
<!-- translation-source-sha256: 54ba4c20de85117fd745f12e37ed64a2b8bd927b72ee5838fee5497eba2d5941 ## What This ADR Does Not Do -->
<!-- translation-source-sha256: 725d7b4033477c5c06438bcb2783b7e543297bb42fe2e28cb251add992ced7b4 ## Trade-offs -->
<!-- translation-source-sha256: e9cfb58e8017d9b9a3715abda170e4676603335f3775cf4adae824040537850c ## Verification -->
<!-- translation-source-sha256: 7a9d3465f318b09b6b13726b2edc41acaa65b353f1f6975085b257bcab872bd0 ## Consequences -->
