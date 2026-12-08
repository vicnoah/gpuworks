# ADR 0129: Container Options a Deployment Writes Itself Cannot Take Host Access by Default; a Platform Administrator Can Allow Them in the Security Settings

Date: 2026-12-07 · Status: Accepted (GWKS-578; the product owner decided on 2026-12-07: refuse by default, a platform administrator can allow, and merged it), implemented

## Background

Two parts of a deployment's `container_overrides` let whoever writes the deployment decide directly how the container runs: `docker_args` (appended as written to `docker run` / `nerdctl run`) and `extra_mounts[].host_path` (a host directory mounted into the container). Since 2026-11-23 `--privileged` and `--pid` are no longer refused; evaluation only warns about them (`DOCKER_ARG_PRIVILEGED`, `DOCKER_ARG_SHARED_PID`), and v26.12.0 includes that change. The reason given at the time was "deployments and templates are written by administrators only".

That premise does not hold:

- Creating, editing and cloning a deployment needs `deployments.create` / `deployments.update`, which are member-level actions (`internal/server/auth/action_vocabulary.go`), not administrator ones. Only templates (`templates.manage`) and settings (`settings.manage`) require a platform administrator.
- [ADR 0085](0085-external-identity-connectors.md) gives an account created on an external identity's first sign-in the role `user`. Once external sign-in is enabled, anyone who can sign in can create deployments.

Anyone who can create a deployment can therefore run the inference container privileged, put it in the host's PID namespace, or mount `/etc` or `/var/run/docker.sock` into it. That is root on the GPU node: read and write the host's disks, read other deployments' containers, model weights and environment variables on the same node, and read the agent's credentials on the node. Before 11-23 only five literal spellings were refused; `--cap-add SYS_ADMIN`, `--security-opt seccomp=unconfined`, `--device /dev/sda`, `--userns=host`, `--volumes-from`, and `extra_mounts` mounting `/etc` or the docker socket (the mount check only stops `/` and `..`) were always accepted.

## Decision

1. **Only the layer the deployment writes itself is judged, by its author, not by the option.**
   - What is judged is the deployment's own `container_overrides.docker_args` and `container_overrides.extra_mounts[].host_path` in the request. Their author is whoever has `deployments.create` / `deployments.update`, which a member may have.
   - The template layer's `docker_args` is not judged. Templates can only be imported, cloned and deleted by a platform administrator (`templates.manage`), and built-in templates go through release review. Built-in templates do need some of the options below: DeepSeek V4.1 Flash profiles use `--security-opt seccomp=unconfined` (the engine reads its Engram shards with io_uring, and docker's default seccomp profile refuses `io_uring_setup`), and another profile uses `--ipc=host`.
   - Options the platform adds itself are not judged: the compute network's RDMA options (`--cap-add IPC_LOCK`, the RDMA devices), Engram shared memory's `IPC_LOCK`, `memlock_unlimited`, and accelerators that vendor drivers grant as a typed `runtime.DeviceGrant` ([Adding a New Accelerator Vendor](../dev/add-accelerator-vendor.md)). They come from the platform's typed fields, not from a string someone wrote.
   - When the template layer writes any of the items below, or the setting already allows them, evaluation still warns about each one (decision 5); it just does not refuse.
   - So with the default setting (switch off), the built-in DeepSeek V4.1 Flash recipes still deploy, and evaluation only warns; the same args written in the deployment's own overrides are refused. The implementation pins both with one test, using the `docker_args` the built-in templates actually ship.

2. **The options refused in `docker_args` are a closed set.** The categories follow the Baseline level of the Kubernetes Pod Security Standards, plus a few docker-specific equivalents and options only nerdctl has. A value may follow `=`, a space on the same row, or be the next item; `--privileged` and `--rootfs` are flags and only a value written in the same item counts:

   | Option | Refused when | Why (Baseline category) |
   |---|---|---|
   | `--privileged` | Anything but `--privileged=false` | Every device and every capability, outside seccomp/AppArmor (privileged containers) |
   | `--pid` | Any value (`host`, `container:<name>`) | Sees and signals the host's or another container's processes and can read their `/proc/<pid>/environ` (host namespaces) |
   | `--ipc` | `host`, `container:<name>` | Shares the host's or another container's shared memory and semaphores, including other deployments' `/dev/shm` (host namespaces). `private`, `shareable` and `none` are not restricted; a larger `/dev/shm` is `shm_bytes` |
   | `--uts`, `--userns`, `--cgroupns` | `host` | Joins the host's UTS, user or cgroup namespace; `--userns=host` makes the container bypass the daemon's userns-remap, so root in the container is root on the host (host namespaces). No inference engine needs them |
   | `--cap-add` | Any capability outside docker's default set, and `ALL`; case and a `CAP_` prefix do not matter | Baseline allows only docker's 13 defaults (`AUDIT_WRITE`, `CHOWN`, `DAC_OVERRIDE`, `FOWNER`, `FSETID`, `KILL`, `MKNOD`, `NET_BIND_SERVICE`, `SETFCAP`, `SETGID`, `SETPCAP`, `SETUID`, `SYS_CHROOT`). `SYS_ADMIN` is close to root, `DAC_READ_SEARCH` escapes the container through `open_by_handle_at`, and likewise `SYS_PTRACE`, `SYS_MODULE`, `NET_ADMIN` (capabilities) |
   | `--security-opt` | Anything but `no-new-privileges` (`=true`, `:true` or without a value) | `seccomp=`, `apparmor=`, `label=` and `systempaths=unconfined` all replace or remove confinement the platform relies on, and a custom profile is a file on the node (seccomp, AppArmor, SELinux, `/proc` mount type) |
   | `--device`, `--device-cgroup-rule` | Any value | Hands a host device straight to the container; `/dev/sda` is the host's whole disk. Accelerators are granted by the platform per device (host paths, privileged) |
   | `--sysctl` | A key outside Baseline's safe set | Baseline allows only `kernel.shm_rmid_forced`, `net.ipv4.ip_local_port_range`, `net.ipv4.ip_unprivileged_port_start`, `net.ipv4.tcp_syncookies`, `net.ipv4.ping_group_range`, `net.ipv4.ip_local_reserved_ports`, `net.ipv4.tcp_keepalive_time`, `net.ipv4.tcp_fin_timeout`, `net.ipv4.tcp_keepalive_intvl`, `net.ipv4.tcp_keepalive_probes` (sysctls) |
   | `--volumes-from` | Any value | Mounts every volume of another container, that is, other deployments' data on the node (host paths and volume isolation) |
   | `--cgroup-parent` | Any value | Puts the container outside the platform's cgroup hierarchy, bypassing the limits and accounting of [ADR 0121](0121-container-cpu-and-memory-limits.md) (isolation) |
   | `--cidfile`, `--label-file`, `--pidfile` (nerdctl) | Any value | The agent runs the docker / nerdctl CLI as root, and these options make it write or read a file at any host path |
   | `--rootfs` (nerdctl) | Anything but `--rootfs=false` | The first argument is no longer an image but a host directory used directly as the container's root filesystem; with `/` the container's root is the host's root (host path) |
   | `--init-binary` (nerdctl) | Any value | Mounts a file from any host path into the container as its init process (host path) |
   | `--log-driver` (nerdctl) | A value starting with `binary://` | nerdctl runs the program at that host path as root as the logging driver (host path) |
   | `--log-opt` (nerdctl) | `log-path=` | The json-file logging driver creates and rotates files at that host path (host path) |

   - What is already refused stays as it is: `--network`/`--net`, `-v`/`--mount`, `--env-file` and the other options the platform manages are refused under their existing codes, whatever the setting says.
   - Options outside the set are accepted as before, for example `--ulimit`, `--oom-*`, `--cpuset-cpus`, `--user`, `--group-add`, `--tmpfs`, `--add-host`, `--dns*`, `--init`, `--read-only`, `--cap-drop`, and throttling-only options such as `--device-read-bps`. They do not hand the host or another deployment to the container; resource pressure belongs to ADR 0121 and the host reservation (GWKS-292).
   - Every option of nerdctl `run` has been checked; the result is written in the implementation PR. When a docker or nerdctl option is later found that takes host access, it is added to the same classifier and this table, and this ADR is amended.

3. **Protected directories for `extra_mounts` host paths.** After cleaning `host_path` lexically (`path.Clean`; symlinks on the node are not resolved), the row is refused when the path equals, lies inside, or is a parent of one of these directories (for example `/var`, `/opt`):

   | Directory | Why |
   |---|---|
   | `/etc` | The host's configuration: `passwd`/`shadow`, `sudoers`, cron, systemd units |
   | `/root` | root's home, including `.ssh/authorized_keys` |
   | `/boot` | The kernel and initramfs |
   | `/proc`, `/sys` | The host's kernel interfaces; writing `/proc/sys/kernel/core_pattern`, for example, executes code on the host |
   | `/dev` | Host devices |
   | `/run`, `/var/run` | Runtime sockets (`docker.sock`, `containerd.sock`, rootless `/run/user/<uid>/docker.sock`) and systemd |
   | `/var/lib` | Container runtime state (docker, containerd, kubelet), that is, other containers' file systems, and the agent's udocker state |
   | `/usr`, `/bin`, `/sbin`, `/lib`, `/lib32`, `/lib64`, `/libx32` | The host's programs and libraries; changing them is executing as root |
   | `/opt/gpuworks` (not `/opt/gpuworks/models` or below) | The state directory of a root-installed agent: the agent program, the node credentials and logs; `models` is the default model directory |

   - `/` and paths containing `..` are refused unconditionally as today, whatever the setting.
   - This rule judges the path as written. A symlink on the node pointing at `/etc`, an agent in a non-standard state directory, or a directory not in the table such as `/home/<user>/.ssh` is not stopped; see "Trade-offs".

4. **Allowing them is one switch in the platform security settings, off by default.**
   - The security settings (`store.SecurityPolicy`, `GET`/`PATCH /api/v1/security/settings`, writing needs `settings.manage`, a platform administrator) gain a boolean field `container_host_access`, default `false`.
   - When it is off, the items of decisions 2 and 3 are refused on create, edit and clone, and evaluation reports them as field errors. When it is on, all of them are accepted with a warning for each.
   - The switch governs every deployment and every caller, including an administrator creating one. There is no exemption by role: otherwise whether a deployment complies would depend on who edited it last, and a member editing a deployment an administrator created would fail or succeed for no visible reason.
   - There is one switch, not one per category. Each category alone is enough to take the host, so separate switches are no safer; they only suggest to an administrator that opening one category is less risky than opening all.
   - When the setting cannot be read: a request without these items does not read it; a request with them whose setting read fails gets an internal error (500), treated neither as "the administrator has not allowed it" nor as allowed.
   - Persistence: this is a decision an administrator makes and cannot be derived from existing data, so it must be stored. It is added as a key of the existing `security` setting value. That value is read and written as a whole, corresponds to the single named type `store.SecurityPolicy`, and the database never queries its fields. A missing field reads as its zero value, which is off, so old data needs no migration; a test covers an old value. No route is added.

5. **Codes and parameters ([ADR 0067](0067-runtime-outcomes-as-codes.md)).**
   - Refusals: `DOCKER_ARG_HOST_ACCESS_REFUSED` with parameters `arg` (the item as written) and `option` (the option name); `MOUNT_HOST_PATH_HOST_ACCESS_REFUSED` with `host_path` and `protected` (the protected directory it hit). Evaluation reports them on `container_docker_args` and `container_mount_rows` respectively and lists all of them at once, not only the first. Create, edit and clone answer 400 with the same code and parameters as evaluation.
   - Warnings: `DOCKER_ARG_HOST_ACCESS` (`arg`, `option`) and `MOUNT_HOST_PATH_HOST_ACCESS` (`host_path`, `protected`), for items the template layer writes, items accepted because the setting allows them, and items an edit keeps (decision 6).
   - The two warnings `DOCKER_ARG_PRIVILEGED` and `DOCKER_ARG_SHARED_PID` are replaced by `DOCKER_ARG_HOST_ACCESS` and no longer produced. They only appear in evaluation responses, are never stored, and the console that reads them is released with the server, so they have no reader across versions.
   - The four codes are declared in `internal/server/messages`, with en/zh copy in the same change. The copy states the problem and the way out: remove the item, or ask a platform administrator to allow host access for containers under "Settings → Security".

6. **Existing deployments and the upgrade.**
   - Stored rows are not validated again ([ADR 0114](0114-management-request-body-contract.md), decision 6). A deployment that already carries these items keeps running; restart, wake, scaling, node replacement and sleep run the stored launch configuration without judging it again. Refusing at run time would stop running inference at the upgrade without the operator doing anything. Refusal only happens on write.
   - An edit (`PUT /api/v1/deployments/{id}` and its evaluation preview) may keep the items the stored row already has, compared by meaning (the option name plus its normalized value; a mount by its cleaned path), so a different spelling is still the same item; items added by the edit are judged by decision 4; removing is always allowed. Kept items are warned about in the preview. The opposite rule, "an edit must remove them first", would stop nothing: the deployment is already running with them, and it would only block edits that have nothing to do with them (engine arguments, the health check).
   - A clone (`POST /api/v1/deployments/{id}/clone`) creates a new deployment and is refused when the original's row has these items and the setting is off. Today a clone copies the row without going through create's checks, so it is judged separately there.
   - "Export a deployment as a template" is only a read; importing the result as a template still needs `templates.manage`, after which it is the template layer and only warned about.
   - The upgrade notes say: after the upgrade the switch is off; existing deployments are not affected, but members can no longer create or clone such deployments; to keep allowing them, a platform administrator turns the switch on.
   - During a rolling upgrade of the control plane cluster, a member not yet upgraded does not make this judgement on the writes it receives. The window lasts only as long as the rolling upgrade and gets no special handling.

7. **The server judges the rule; the console only shows it.** The classifier is a pure function in `internal/server/deploy`; create, evaluation, edit and clone all call the same entry point in `internal/server/deployment`, and the edit API handler only calls it. The host access classifier and the check of managed options (`ValidateDockerArgs`) are two functions: the latter is still shared by the deployment layer and the template layer (inferencecatalog), so an option refused in one layer is refused in the other; the template layer uses the former only for warnings and refuses nothing. The console keeps no list of options: the deploy form shows the field errors and warnings the server returns, and the security settings page shows the switch value the server returns and submits changes ("the front end makes no business decisions").

## Trade-offs

- **Judging by author vs judging every layer.** Refusing the template layer too would make the built-in DeepSeek V4.1 Flash profiles undeployable under the default setting, and since only a platform administrator can write templates, judging the template layer would only make administrators block themselves. Judging by author also means that if an administrator imports a template carrying these items, any member who can deploy can use them by choosing it. That is the administrator's responsibility when reviewing templates, and evaluation's warnings list every item.
- **Deny list vs allow list.** `docker_args` exists as an escape hatch for unusual images; an allow list would refuse many options that have nothing to do with host access but that the platform has not recognized one by one. The cost of a deny list is that a dangerous option docker or nerdctl adds later slips through, hence the maintenance rule at the end of decision 2.
- **Host paths judged as written vs resolved on the node.** The server does not know the symlinks on a node, nor each node's agent state directory; resolving on the node would mean sending the switch to the agent so it judges again before mounting, which touches the agent protocol and N-2 compatibility ([ADR 0122](0122-compat-code-support-window.md)). This ADR stops the paths written out directly first; resolving on the node is left as follow-up work, tracked in a new ticket. `/home` is not in the table because model and cache directories are often there; `.ssh` in home directories is likewise left to node-side resolution.
- **One site-wide switch vs approval per deployment or a per-tenant setting.** Per-deployment approval (an administrator approves each one) and a per-tenant switch (after [ADR 0099](0099-resource-ownership-classified.md)) are both finer, but both need new state and a new process. v1 uses one site-wide switch; finer control, when needed, is added under it without changing refuse-by-default.
- **Keeping existing items on edit vs requiring their removal first.** See decision 6. Keeping them does not widen the risk: members cannot add new items, and clones are judged.
- **Listing existing deployments with these items across the site.** Not done: putting it in the deployment list or the home page reminders would decode every deployment's `container_overrides` on every list request, which conflicts with the scale constraint of 1000 nodes / 3000 instances unless a derived index cached by version is built as well. v1 only notes them in the edit preview, and the upgrade notes tell administrators about the change; a site-wide view gets its own ticket when needed.
- **Device selection is outside this ADR.** A deployment's environment variables can state device selection variables such as `NVIDIA_VISIBLE_DEVICES=all`, and the nvidia runtime also reads CDI annotations (`cdi.k8s.io/*`); either can let a container see accelerators the platform did not grant. What this bypasses is the platform's per-device grant, not root on the host; GWKS-846 tracks it.

## Consequences

- Under the default setting, neither members nor administrators can write the items of decisions 2 and 3 in a deployment's own `docker_args` or mounts. Sites that need them have a platform administrator turn on `container_host_access`.
- Existing deployments of this kind keep running; edits may keep the items, and clones are refused until an administrator turns the switch on.
- Four codes are added and two old warning codes are no longer produced. Docs to change: "Items not allowed in docker args" in [Deployment Launch Sources](../reference/deployment-launch-sources.md), the `docker_args` row of [Inference Catalog Spec](../reference/inference-catalog-spec.md), [Security](../reference/security.md), the security settings row of the [API reference](../reference/api.md) (then `make api-docs`), the security card in the [Web UI tour](../reference/web-ui-tour.md), and each page's English translation.

<!-- translation-source-sha256: 81c15a9e375ce5a7aacc5394d3a632495bee7a8c2cf8f50c3ecdb314a8f77bf1 # ADR 0129: Container Options a Deployment Writes Itself Cannot Take Host Access by Default; a Platform Administrator Can Allow Them in the Security Settings -->
<!-- translation-source-sha256: 3bf7fe8ad1edbe78a4b7ebeb9f0cd47ecb628d76d55edfff403431d821185272 ## Background -->
<!-- translation-source-sha256: 74a6fbd85208a9e1c40a9d292f27a84be3d9cfea35da497cf7cd69664801f2a9 ## Decision -->
<!-- translation-source-sha256: 2d4b371a5ad950b8fdc38daab6ad6493fe95641d098ab8d983299026ac37ab94 ## Trade-offs -->
<!-- translation-source-sha256: bf00e2af85e1f9acb06ac346af4b032bccdfdc701a323939cf286e4eccac1f00 ## Consequences -->
