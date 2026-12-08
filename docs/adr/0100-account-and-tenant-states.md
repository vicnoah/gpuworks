# ADR 0100: 账号有启用、停用、锁定三种状态，租户可以停用；状态只拒绝新的使用，不中断运行中的工作

日期：2026-12-02 · 状态：提议中（补充 [ADR 0085](0085-external-identity-connectors.md) 决策 4、7 与 [ADR 0094](0094-tenant-as-ownership-scope.md) 决策 3、8；租户状态随 ADR 0094 第 3 步实施，依赖 [ADR 0099](0099-resource-ownership-classified.md) 的 key 归属与 [ADR 0101](0101-action-authorization.md) 的角色上限；`CONTEXT.md` 里「锁定账号」不再指登录限流）

## 背景

账号今天只有两种状态：启用，与 ADR 0085 加的停用（`users.disabled_at` 不为空）。停用是全面的：会话立即删除，登录、登录票据、平台令牌与推理 API key 一律拒绝。每处用到它的代码都自己读这个字段。拒绝分散在七处：

- 密码登录：`TenantStore.AuthenticateUser`（`store/auth.go`），在校验密码之后才判断停用，所以只有证明了密码的人才知道账号被停用；
- 推理 API key：`apiKeyOwnerRefused`（`store/auth.go`），由 `ResolveAPIKey` 调用，被拒绝的结果不进缓存；
- 管理会话：`managementSessionByHash`（`store/session.go`），每个管理请求都读库；
- 平台令牌：`VerifyPlatformToken`（`store/platform_tokens.go`），读进程内缓存（`platformTokenCacheTTL` 1 分钟）；
- 登录票据兑换：`RedeemSignInTicket`（`store/sign_in_tickets.go`）；
- 经外部身份找账号：`TenantStore.FindUserByIdentity`（`store/user_identities.go`）；
- 连接器登录：`Accounts.SignIn`（`internal/server/accounts/accounts.go`），读 `LinkedAccount` 带回的 `Disabled`。

另有三处把状态告诉调用方：管理员的账号 DTO（`api/users.go` 的 `userDTO`），连接器按来源分页读账号（`store/external_accounts.go` 的 `AccountsBySource`），以及交给扩展的账号（`app/extension_accounts.go`）。还有一处是停用与启用本身：`store/user_identities.go` 的 `disableUserTx` 与 `enableUserTx` 判断是否已经停用，底线计数在 SQL 里写着 `disabled_at IS NULL`。

停用之外缺一种较轻的状态。一个人休假、密码疑似泄露、站点规则要求（例如长期未登录）时，要的是这个人暂时不能登录、不能以他的身份做管理，而他名下的 API key 背后的负载与集成照常调用。今天只能停用（集成一起断掉）或什么也不做。

「锁定账号」这个说法今天被占着：`CONTEXT.md`「停用账号」一条的 _Avoid_ 写着「锁定账号（锁定指登录限流）」。登录限流是 `api/auth_throttle.go` 的 `loginThrottle`：进程内、按客户端地址与账号名计失败次数，超过就以 429 `LOGIN_THROTTLED` 让人稍后再试，30 分钟不活动就忘掉，代码注释里把被限流的账号叫 locked account。它不落库，管理员看不到、解不开，集群里每个进程各算各的，不是账号的状态。「锁定」另有一个已定的用法：功能可用性的 `locked`（`CONTEXT.md`「可用性」，ADR 0071 决策 2），它与账号无关，本 ADR 不改它。

租户今天没有状态：`tenants` 的实体 `Tenant`（`store/entities_tenant.go`）只有 slug、名字与创建时间，注释写着还没有任何东西修改租户。ADR 0094 决策 8 把「租户的创建、停用与管理接口」放进第 3 步，但没有说停用的租户拒绝什么。

已有的原则是：限制只拒绝新的工作，从不中断运行中的工作（[ADR 0071](0071-installable-extensions.md) 决策 13）；停用账号同样只影响新的请求，已提交的批处理照常完成（ADR 0085 决策 7，[API 参考](../reference/api.md#accounts账号与外部身份)）。

## 决策

1. **账号状态只有三种，每种只由它拒绝什么来定义。**

   | 使用 | 启用 | 锁定 | 停用 |
   |---|---|---|---|
   | 密码登录 `POST /api/v1/auth/login` | 放行 | `ACCOUNT_LOCKED` | `USER_DISABLED` |
   | 经身份连接器登录（`Accounts.SignIn` 与 `GET /api/v1/auth/complete` 的票据兑换） | 放行 | `ACCOUNT_LOCKED` | `USER_DISABLED` |
   | 新建管理会话 | 放行 | 拒绝 | 拒绝 |
   | 已有管理会话 | 有效 | 锁定时删除，之后读作不存在（401） | 停用时删除，之后读作不存在（401） |
   | 平台令牌 | 放行 | 拒绝 | 拒绝 |
   | 推理 API key | 放行 | **放行** | 拒绝 |
   | 数据、key、已提交的批处理、运行中的实例 | 不变 | 不变 | 不变 |

   - 锁定与停用互相独立：一个账号可以同时被锁定和停用，这时按停用拒绝；解锁一个停用的账号，它仍是停用的；启用一个锁定的账号，它仍是锁定的。
   - 锁定的意思是「这个人现在不能登录，也不能以他的身份管理」，不是「这个人的东西停下」：API key 是单独的密钥，背后是负载与集成，要停它们就停用账号或吊销 key。平台令牌是这个人用于管理接口的长期凭证，等同于他的会话，所以一起拒绝。
   - **锁定不切断凭据。** 原因为 `security` 时同样如此：疑似泄露的若是 API key，锁定挡不住拿着它的人。凭据疑似泄露时，管理员停用账号，或吊销它的 key（决策 6 的「吊销全部 key」）。管理员看到的账号 DTO 由 server 写明这一点，控制台不自己推断：`api_keys_active` 是这个账号未吊销的 key 数，`api_keys_usable` 是这些 key 此刻能否调用网关（由决策 7 的拒绝函数按「API key」这一用途算出，锁定的账号为真）；`actions` 给出此刻可做的动作 `{can_lock, can_unlock, can_disable, can_enable, can_revoke_api_keys}`，`can_disable` 已算进最后一个本地管理员的底线（决策 4），`can_revoke_api_keys` 在 `api_keys_active` 大于 0 时为真。
   - 锁定的账号此前经 `/v1/batches` 用 API key 提交的批处理照常发完，之后用 key 新提交的也照常受理：它们走的是 key，不是会话。[ADR 0105](0105-held-actions.md) 的待批操作在执行时按提交的途径重新检查：经 API key 提交的照常执行；经管理接口提交的，按该 ADR 以 `ACCOUNT_LOCKED` 拒绝执行，因为锁定拒绝的正是以这个人的身份管理。
   - 与 `USER_DISABLED` 一样，`ACCOUNT_LOCKED` 只在密码校验通过之后给出（`AuthenticateUser` 的现有顺序），不能用来探测用户名；经连接器登录时，身份源已经确认了这个人。这样的一次登录在登录限流里仍算失败，与今天的停用相同。参数是 `reason`（决策 2）与可选的 `until`。
   - `ACCOUNT_LOCKED` 加进登录页能显示的拒绝集合 `messages.SignInRefusals`（ADR 0085 决策 6），登录页按码与参数显示，不自己判断。

2. **锁定是 `users` 上的三列，不是 `disabled_at` 上的一个标志。**
   - `locked_at`：锁定的时刻，不为空即锁定；`locked_until`：可空，自动解锁的时刻，为空表示直到手动解锁；`lock_reason`：锁定原因，取封闭集合 `admin`、`policy`、`security` 之一。表约束保证 `locked_at` 与 `lock_reason` 同时为空或同时不为空，`locked_until` 为空或晚于 `locked_at`，`lock_reason` 只能取这三个值。三者都无法从现有数据推出，是新的事实。
   - 不放在 `disabled_at` 上：两种状态要互相独立（决策 1），共用一列就表达不了「既锁定又停用」，解锁也会顺带恢复一个停用的账号。
   - 原因的含义：`admin` 是管理员手动锁定、没有更多说明；`policy` 是站点规则（例如扩展实现的长期未登录规则）；`security` 是疑似凭据泄露。`admin` 只由核心的管理接口写，扩展只能写 `policy` 或 `security`（决策 6），所以控制台显示「由管理员锁定」时它是真的。控制台按原因码显示文案，不另存说明文字。
   - 过期按读判断，不写库：每次检查都拿 `locked_until` 与 server 的 UTC 当前时间比较，已过期的锁读作未锁定，没有清扫任务、没有逐个账号的写入，集群里每个进程在同一时刻得出同一个结论。用的是管理会话判断过期的同一个时钟（`managementSessionByHash` 的 `expires_at > now`）。过期的三列留在行上，直到下一次锁定或解锁覆盖它们；所有检查与 DTO 都把它当作没有锁。
   - 锁定时 `until` 必须晚于当前时间，否则以 `ACCOUNT_LOCK_UNTIL_INVALID{until}` 拒绝；原因不在集合里以 `STATE_REASON_INVALID{reason}` 拒绝。
   - 迁移只加三个可空列，不改已有行。历史迁移对 `User` 用冻结的租户前形状（`store/migration_account_shapes.go`，ADR 0094 决策 6），实体加字段不影响它们；新库与升级来的库的列定义按 ADR 0094 第 1 步的做法比对。

3. **登录限流不是账号状态，只叫登录限流。** `loginThrottle` 保持原样：进程内、短暂、按地址与账号名，429 `LOGIN_THROTTLED`。它从不写锁定，锁定也不经过它。从本 ADR 起，说到账号时，「锁定账号」只指决策 2 的状态，限流只叫「登录限流」；功能可用性的「锁定」（`locked`）照旧，不在此列；`CONTEXT.md`「停用账号」的 _Avoid_ 改掉「锁定指登录限流」，另立「登录限流」一条；`auth_throttle.go` 注释里的 locked account 改为 throttled。

4. **最后一个本地管理员的底线把锁定算进去。** 今天的底线是「至少一个启用的本地管理员」（`LAST_LOCAL_ADMIN`，ADR 0071 决策 11，`disableUserTx` 在默认租户里数）。改为：写入之后至少还有一个本地管理员既启用、又在此刻没有锁定。
   - 锁定这样的最后一个，以 `LAST_LOCAL_ADMIN` 拒绝。
   - 停用的检查也改用同一口径，否则先锁定 A、再停用 B，就没有能登录的本地管理员了。
   - 带 `until` 的锁在到期之前算锁定。
   - 只在默认租户里数：本地管理员只能是默认租户的账号（ADR 0094 决策 3）。非默认租户没有自己的底线：租户管理员锁定了本租户最后一个管理员，由平台管理员解开。锁定自己与停用自己一样，只受这条底线限制。

5. **租户有两种状态：活动与停用。** `tenants` 加两列：`disabled_at`（不为空即停用）与 `disable_reason`（同决策 2 的封闭集合）。停用的租户：
   - 它的账号登录（密码与连接器）以 `TENANT_DISABLED` 拒绝，同样在密码或身份源确认之后才给出，只告诉证明了自己是这个租户的账号的人；
   - 它的账号的管理会话在停用的同一个事务里按 `management_sessions.tenant_id` 删除（会话带租户是 ADR 0094 第 3 步），之后的会话读也拒绝；平台令牌拒绝；
   - 它的 API key 以 `TENANT_DISABLED` 拒绝，网关回 403；
   - 它的新的工作被拒绝，范围是一个封闭的列表：创建部署（`deployment/create.go`，在写库之前）、克隆部署（`POST /api/v1/deployments/{id}/clone`，ADR 0099 把它作为创建的一种用例）、调高副本数（`api/deployments_replicas.go`）、启动停止的部署（包括生命周期计划的启动）、创建批处理（`batch/ops.go` 的 `Service.CreateBatch`，控制台与 `/v1/batches` 两个入口共用它）、开始评测，以及控制器放置新的实例：在 `controller/unit_launch.go` 写入实例之前判断，像预留被拒一样记成等待原因 `scheduler.Reason{Code: "tenant_disabled"}`（`controller/reservation_refusal.go`；等待原因与 `scheduler/reasons.go` 里的其他原因一样是 lower_snake，`TENANT_DISABLED` 只是接口拒绝的产品码），副本等着，不报失败；
   - 不被拒绝的：运行中的实例照常运行，已提交的批处理照常完成，数据保留；缩减写入（停止、删除部署，减少副本，ADR 0091 的封闭清单）照常可用，平台管理员要腾出卡时显式地停掉这些实例。

   租户状态不改写账号的行：账号保留各自的状态，租户状态是额外的一层检查。重新启用租户之后，每个账号恰好回到停用租户之前的状态。拒绝码的先后是 `TENANT_DISABLED`、`USER_DISABLED`、`ACCOUNT_LOCKED`：先报租户内谁也解不开的那一层。

   默认租户不能停用（`TENANT_DEFAULT_PROTECTED`）：本地管理员都在其中，不带租户的登录入口也都解析到它（ADR 0094 决策 7.3）。只有平台管理员能改租户状态；租户管理员不能停用或启用自己的租户，按 ADR 0101 的角色上限拒绝。

6. **谁改状态。**
   - 管理员经核心接口。账号：`POST /api/v1/users/{id}/lock`（`{reason, until?}`）与 `POST /api/v1/users/{id}/unlock`，与 `disable`、`enable` 并列；`POST /api/v1/users/{id}/revoke-api-keys` 在一个事务里吊销这个账号全部未吊销的 key，返回吊销的个数与更新后的账号，提交后像逐个吊销一样从缓存里忘掉这些 key。它们都在调用方的角色上限之内（ADR 0101）：租户管理员只能改本租户的账号，别的租户的 id 按 ADR 0094 决策 4 读作 `404 USER_NOT_FOUND`。租户：ADR 0094 第 3 步的租户接口里的 `POST /api/v1/tenants/{id}/disable`（`{reason}`）与 `POST /api/v1/tenants/{id}/enable`，只对平台管理员开放。
   - 整台服务端被限制时（ADR 0091），锁定账号、吊销一个账号的全部 key 与停用租户只收回权限，属于缩减写入，照常可用；解锁与启用租户会给出权限，按改动拒绝。这与今天的停用、启用账号相同。
   - 扩展经账号操作，不经新的判定函数钩子。ADR 0085 决策 4 的 `host.accounts` 加两个操作，只增不改：`lock(source, subject, until, reason)` 与 `unlock(source, subject)`。它们以连接器自己的来源为范围；对管理员以 `IDENTITY_PROTECTED_USER` 拒绝，与 `disable` 相同；原因为 `admin` 时以 `STATE_REASON_INVALID` 拒绝。管理员写下（原因为 `admin`）且还在生效的锁，连接器既不能解开，也不能用自己的锁覆盖：两者都以 `STATE_REASON_INVALID{reason: admin}` 拒绝，否则一次目录同步就能撤掉管理员的决定（比如因疑似凭证泄露加的锁）；已经到期的管理员锁不再是锁，可以覆盖。编译模块经 `app.Host.Accounts()` 得到它们，在默认租户里作用，带租户的形式随 ADR 0094 决策 8 的第 3 步。经 `host.accounts` 的锁定、解锁、停用与启用都写一条 `actor_kind` 为 `extension` 的审计事件（[ADR 0104](0104-audit-events.md)），操作者名是扩展的名字。没有任何扩展操作能改租户状态。
   - 连接器掉线、卸载或崩溃不改任何状态（ADR 0085 决策 7）：它锁定的账号仍是锁定的，带 `until` 的照常到期。

7. **在今天检查 `disabled_at` 的地方执行，判断只有一处。**
   - store 里一个函数按（账号、租户状态、用途、当前时间）给出拒绝：用途是登录、管理会话、平台令牌与 API key 四种，结果是预先建好的 `ErrTenantDisabled`、`ErrUserDisabled`、`ErrAccountLocked` 之一或放行。背景里列的七处拒绝改为调用它；`CreateManagementSession` 在它重读账号的那个事务里也调用它；背景里的三处投影（用户 DTO 的 `state`、`AccountsBySource` 与交给扩展的账号）同样由它算出；停用、启用、锁定、解锁的幂等判断与底线计数放在同一个文件里。新预算 `account_state_reads_outside_refusal`（上限 0）数生产代码里在这个函数所在文件之外读这些状态的地方，迁移与测试除外，有两种写法都算：字段 `DisabledAt`、`LockedAt`、`LockedUntil`、`LockReason` 与租户的 `DisabledAt`、`DisableReason`；以及字符串字面量里的列名 `disabled_at`、`locked_at`、`locked_until`、`lock_reason`、`disable_reason`（SQL 文本、`Select`、`Where`、`Update` 的参数，例如今天 `apiKeyOwnerRefused` 的 `Select("id", "disabled_at")` 与底线计数里的 `disabled_at IS NULL`），因为只读列的查询不经过字段。
   - 账号状态在已经读到的账号行上判断，不多一次读库。租户状态读一个快照：`atomic.Pointer` 指向不可变的「租户 id → 状态」表，启动时从 `tenants` 建立，本进程提交状态写入之后重建，并且每个进程每分钟重读一次 `tenants`（不长于 `platformTokenCacheTTL`，短于 `apiKeyCacheTTL`）。查找是一次原子读加一次 map 查找，放行时零分配（`testing.AllocsPerRun` 证明），从不逐请求读 Store，也不在写事务里等锁。快照里没有的租户 id 按活动处理：新租户建立时总是活动的。
   - 网关：`ResolveAPIKey` 不论命中缓存与否，都按 `APIKeyIdentity` 的租户（ADR 0099 加上）查这个快照；缓存里的 key 条目不必为租户停用作废，结果区分 `TENANT_DISABLED` 与无效的 key。
   - 生效时限：会话按请求读库、停用或锁定时删除，在所有 server 上立即失效。平台令牌在执行写入的进程里立即失效（与停用一样推进缓存的 generation、按用户 id 清条目），其他进程最晚在 `platformTokenCacheTTL` 到期时失效。锁定不动 API key。租户停用在本进程立即生效，在其他进程最晚一分钟后生效。这些上限写进文档，不另造跨进程的失效通道（ADR 0085 决策 7）。

8. **事件在提交之后发布，带租户 id。** 新的总线主题 `account_state` 与 `tenant_state`。账号的停用、启用、锁定、解锁，不论来自接口还是扩展操作，都在提交之后发一条 `account_state`：键由租户 id 与账号 id 组成，原因是新的状态；租户的停用与启用发 `tenant_state`，键是租户 id。读取只经 store 的读取函数（`AccountStateChangeOf`、`TenantStateChangeOf`，同 `NodeFleetChangeOf`），别处不解析键与原因。锁定到期不写库，所以不发事件；要在到期时通知的订阅方按 `until` 自己安排。总线按键合并、会丢中间值，所以事件只是提示，订阅方重读状态；谁在何时改了什么，记录在 [ADR 0104](0104-audit-events.md) 的审计事件里，不在总线上。控制器订阅 `tenant_state`，每个事件（合并之后）把该租户等待中的部署重新排队一次。删除会话照旧发 `management-session` 事件，让打开着的流结束。

9. **旧版本不能在带锁定的数据上运行。** 比本 ADR 早的发布不认识 `locked_at`，`gpuworks upgrade --force` 换回去之后，锁定的账号又能登录。所以第 1 步在加锁定三列的迁移的同一个事务里写一个核心标记（名字 `account_states`，版本 1），并把它加进本构建认识的核心标记（`compat.CoreMarkers`）；第 2 步在加租户状态两列的迁移的同一个事务里把它提到版本 2。标记写下后不再删除、不再降低，即使已经没有被锁定的账号或停用的租户。
   - 从 v26.12.0 起、不认识这个标记或这个版本的发布，按 ADR 0071 决策 16 的检查以 `PLUGIN_STATE_TOO_NEW`（标记名 `account_states`）拒绝启动，与 ADR 0094 决策 7.4 的 `tenancy` 相同；`gpuworks plugin compat` 读同一批标记，`upgrade --force` 探活失败后自动回滚。
   - 早于 v26.12.0 的发布不读任何标记。换到这样的发布之后，锁定的账号可以登录（早于 ADR 0085 的发布同样不认识停用）；本仓库支持的降级只有恢复升级前的快照（[升级与兼容的「回滚」](../how-to/upgrade-and-compatibility.md#回滚)），快照里没有之后写下的锁定。第 1 步的文档写明这一点，以及标记的意思。

10. **不做的事。** 没有带宽限期的「暂停」，没有定时停用（`until` 是锁定的结束时间，不是开始时间；租户没有 `until`），租户状态不级联写进账号的行，登录限流不自动锁定账号，也不为改状态新增判定函数钩子或推送表种类。

## 扩展等级

- 现在：L0。停用的拒绝分散在背景列出的七处，另有三处投影与停用、启用本身，各自读 `disabled_at`；锁定与租户状态不存在。
- 目标：L1。状态集合封闭，拒绝什么只在决策 7 的一处函数里定义，由预算 `account_state_reads_outside_refusal` 守住；扩展只经 `host.accounts` 的操作改账号的状态值，不能新增状态，也不能改变一种状态拒绝什么。
- 准则（ADR 0084 决策 3）：
  1. 现在不是 L1，本 ADR 的第 1 步先收敛到一处；
  2. 何时锁定来自外部（身份源的风险信号、站点规则），所以开放操作；每种状态拒绝什么不随站点变化，停在 L1；
  3. 判断在热路径上（登录、每个管理请求、每个推理请求）：账号状态在已读到的行上判断，租户状态查快照，路径上没有扩展；
  4. 不在 GPU 容器或宿主上执行代码，不授予设备；
  5. 不需要真机验证；
  6. 没有安装任何扩展、也没人锁定账号时，行为与今天相同：三列为空，默认租户不能停用，所以只有一个租户的 server 从不出现 `TENANT_DISABLED`；
  7. 契约成本：`host.accounts` 多 `lock`、`unlock` 两个操作，用户 DTO 多几个字段与动作，`revoke-api-keys` 一条路由，新码与路由黄金文件，都只增不改。

## 取舍

- **加一种锁定 vs 只用停用**：只用停用省一组列，但停用会断掉 API key 背后的负载与集成，管理员在「疑似泄露」时就要在安全与可用之间二选一。锁定把「这个人不能进来」与「这个人的负载停下」分开。
- **独立的列 vs `disabled_at` 加原因或标志**：共用一列更省，但锁定与停用要能同时成立、分别解除；共用一列会让解锁顺带恢复停用的账号。
- **过期按读判断 vs 到期时写回**：写回要一个清扫任务、逐个账号的写事务和到期事件；按读判断没有写入，每个进程同时得出同一结论。代价是过期的列留在行上，到期也没有事件。
- **server 的 UTC 时间 vs 可信时间**：会话过期已经用它；时钟被调动时锁会提前或推迟结束。锁本来随时可以手动解开，误差的代价小，不值得为它引入另一个时钟。
- **扩展经操作改状态 vs 推一张限制表**：推送表的行在核心之外有权威，管理员解不开扩展推的锁，扩展被卸载时又要决定这些锁是保留还是消失。状态是一次写下、带调用方、落在核心库里的事实，与 ADR 0085 的 `disable` 同一形状；操作写的是数据，不是 ADR 0084 决策 6 冻结的判定函数。
- **租户停用只拒绝新的使用 vs 同时停掉运行中的实例**：停掉实例会丢掉热的状态并把卡让给别人，恢复时要重新放置；而拒绝它的 key 已经让这个租户立即不能再用这些实例。停不停实例是平台管理员单独、显式的决定，与 ADR 0071 决策 13 一致。
- **租户状态另算 vs 级联写进账号**：级联要在重新启用时分辨哪些账号原本就停用，结果容易错；另算一层检查，重新启用时每个账号原样回来。

## 实施状态

第 1 步已实施，第 2、3 步未实施。本 ADR 不新增推送表种类，所以不等 ADR 0084 的第 1、2 步。顺序：

1. **账号锁定（在默认租户里，不等 ADR 0094 第 3 步）。已实施：** 迁移 261（`account_lock`），拒绝函数与状态写入在 `store/account_state.go`，路由在 `api/users_lock.go`，契约测试 `internal/testenv/extmodule/contract_account_lock_test.go`。
   - 迁移给 `users` 加 `locked_at`、`locked_until`、`lock_reason` 与表约束，并在同一个事务里写核心标记 `account_states`（版本 1，决策 9），加进 `compat.CoreMarkers`；测试结果 schema、重复打开幂等、中途注入失败时迁移步骤、迁移记录与核心标记一起回滚。
   - 决策 7 的拒绝函数与预算 `account_state_reads_outside_refusal`（登记进 `scripts/arch-constraints.txt`，上限 0），七处检查与 `CreateManagementSession` 改为调用它。
   - 底线改为「启用且未锁定」（决策 4），停用与锁定都按它检查。
   - 路由 `POST /api/v1/users/{id}/lock`、`/unlock` 与 `/revoke-api-keys`：更新 `api/router_inventory_test.go` 的 `fullRouteInventory`，在 `api/platform_limit.go` 的分类表里把锁定与吊销全部 key 列为缩减写入（与 `POST /api/v1/users/{id}/disable` 同处）；用户 DTO 加 `state`（`enabled`、`locked`、`disabled`）、`lock`（`{reason, locked_at, until}`，不在锁定中为 `null`）、`api_keys_active`、`api_keys_usable` 与 `actions`（决策 1）。账号列表的 key 数是每次列表一条按 `user_id` 分组的计数（`api_keys.user_id` 已有索引），先看 `EXPLAIN QUERY PLAN`，不逐个账号查；用字面 wire JSON 测试，覆盖管理员、成员与匿名访问，以及校验、404、405。
   - 码 `ACCOUNT_LOCKED`、`ACCOUNT_LOCK_UNTIL_INVALID`、`STATE_REASON_INVALID` 的 en/zh 文案；`messages.SignInRefusals` 加 `ACCOUNT_LOCKED`；`LAST_LOCAL_ADMIN` 的文案说到锁定。
   - `account_state` 主题与读取函数；`app.Host.Accounts()` 的 `Lock`、`Unlock`，契约测试在 `internal/testenv/extmodule`：编译模块不能锁定或解锁管理员，不能写 `admin` 原因，也不能解开或覆盖还在生效的 `admin` 锁（决策 6，`store.ErrAdminLockInForce`）。
   - 文档：[API 参考](../reference/api.md#accounts账号与外部身份)（跑 `make api-docs`）、[升级与兼容](../how-to/upgrade-and-compatibility.md)与 [CLI 参考](../reference/cli.md#gpuworks-upgrade)里 `account_states` 标记的意思、`CONTEXT.md` 的术语、`auth_throttle.go` 的注释。
2. **租户状态（与 ADR 0094 第 3 步同一发布；在 ADR 0099 给 `APIKeyIdentity` 加上租户、ADR 0101 定下角色上限之后）。**
   - `tenants` 加 `disabled_at` 与 `disable_reason`，同一个事务里把 `account_states` 提到版本 2；租户状态快照与每分钟的重读，`testing.AllocsPerRun` 证明放行零分配。
   - 租户接口的 `disable`、`enable`；决策 5 的拒绝点；控制器的等待原因 `tenant_disabled`（`scheduler/reasons.go`，带 en/zh 文案）；`tenant_state` 主题。
   - 码 `TENANT_DISABLED`、`TENANT_DEFAULT_PROTECTED`；网关的 403 映射。
   - 改动网关与控制器放置路径之后，按仓库的规模规则用 `GPUWORKS_FLEET_NODES=200` 跑 churn 用例并跑 `TestFleetGatewayLoadAcrossProcesses`，对比 server 的 CPU 时间。
3. 插件包的 `host.accounts` 的 `lock`、`unlock`，随 ADR 0085 第 3 步，用假插件进程做契约测试。
