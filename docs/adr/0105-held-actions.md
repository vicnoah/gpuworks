# ADR 0105: 受控动作：核心写入可以先记为待批操作，另一个主体批准后由核心重新校验再执行

日期：2026-12-02 · 状态：提议中（依赖 [ADR 0084](0084-extension-levels-and-table-kind-registry.md) 实施步骤 1、2 的表种类注册表与进程内推送，[ADR 0101](0101-action-authorization.md) 的动作词汇与调用方，[ADR 0102](0102-count-limits-and-resource-scope.md) 的计数上限与资源范围，[ADR 0104](0104-audit-events.md) 的审计事件，[ADR 0100](0100-account-and-tenant-states.md) 的账号与租户状态；补充 [ADR 0071](0071-installable-extensions.md) 决策 8 的推送表种类；租户管理员的裁决随 [ADR 0094](0094-tenant-as-ownership-scope.md) 第 3 步）

## 背景

有的站点要求某些写入先经另一个人同意：成员新建一个部署、给部署加副本、登记一个外部模型、申请一把 API key、提交一个批处理或一次压测，要租户管理员或站点自己的审批系统点头之后才生效。今天的核心里没有「写入先停下、之后由别人放行」的东西：

- 写入要么当场完成，要么当场被拒绝。部署创建（`deployment/create.go` 的 `createOnce`）按步骤校验，只在 `persist` 写部署行；副本数（`api/deployments_replicas.go` 的 `scaleReplicas`）记下期望值，容量在启动时由控制器判断。两者都没有「记下请求、稍后再做」的路径。
- 最接近的形态是 agent 升级（`store/agent_upgrades.go`）：`CreateAgentUpgrade` 记下意图（`RequestedBy`、`IdempotencyKey`、`RequestFingerprint`，同一个键换了请求内容以 `ErrAgentUpgradeRequestChanged` 拒绝），之后由 worker 用一条条件 `UPDATE` 认领（`claimAgentUpgrade`）；重启后 `RecoverAgentUpgrades` 不重做可能已经装好二进制的 I/O。记意图、按状态认领、至多执行一次，这三点可以沿用；但它是平台管理员的平台操作，没有「另一个主体」。
- 插件的安装与升级有同步的确认（`api/plugins.go` 的 `installPlugin`、`extpkg/approval.go` 的 `approvalRequired`）：没带批准哈希的请求以 `PLUGIN_APPROVAL_REQUIRED` 拒绝，参数里带 `approve_hash` 与差异，同一个管理员看过之后带 `?approve=<哈希>` 再提交一次。确认的是同一个调用方，什么都不落库。
- 判断谁要被挡住属于站点，不属于核心：有的站点只审批某个租户的成员，有的审批所有人的部署创建，有的把决定交给外部的工单系统。按 [ADR 0084](0084-extension-levels-and-table-kind-registry.md)，这类答案由扩展以表的形式推给核心，判断点在核心；不再为编译模块新增判定函数（决策 6）。

难点在于「稍后执行」：批准可能在几天之后，那时请求人的角色、账号状态、上限、模板、节点都可能变了。被批准的东西必须仍然是请求人那一刻有权做、按那一刻的世界做得成的事，否则批准就成了绕过授权与校验的通道。

## 决策

1. **受控动作是一份封闭清单，每一项是一个带请求 DTO 的用例。** 只有清单上的动作可以被挂起；每一项有一个具名的 Go 类型作为它的请求快照，并说明它挡的是哪些调用：

   | 受控动作 | 挡哪些调用（今天的路由） | 用例与快照类型 | 为什么在清单上 |
   |---|---|---|---|
   | `deployments.create` | `POST /api/v1/deployments`、`POST /api/v1/deployments/{id}/clone` | `deployment.Service.Create`，快照 `dto.DeployRequest`；克隆今天在 `api/deployments.go` 的 `cloneDeployment` 里直接复制行，先改为用例，快照是源部署 id 加新名字 | 新部署是对共享 GPU 的新需求，站点最想先审批的就是谁要占卡 |
   | `deployments.operate`，只限增长 | `PUT /api/v1/deployments/{id}/replicas` 与 `PUT /api/v1/deployments/{id}/pd` 中副本多于现在的；写入含「设副本数」一步的定时计划（`CONTEXT.md`「定时计划」） | 副本的校验今天写在 handler `scaleReplicas` 里，先移进 `deployment` 包（这也是 `CLAUDE.md` 对部署业务逻辑的要求），快照是部署 id 加 `replicasRequest` 的内容 | 只挡创建，就能被「先建一个副本、再扩到十个」绕过；缩减、停止、休眠、唤醒、启动不挡：它们不增加需求，或只回到已经记下的副本数 |
   | `models.create` | ADR 0101 映射到 `models.create` 的登记路由（今天是 `POST /api/v1/models`、`/models/quick-register`、`/models/register-url`、`/models/local`） | 校验今天在各 handler 里（`api/models.go` 的 `createModel` 用匿名结构体），先成为用例与具名请求类型 | 登记把一个外部来源带进目录，平台之后会下载并在 GPU 上运行它；权重目录在物理上共享（`store/model_path.go` 的 `ModelArtifactPath`），一次登记不只影响登记的人 |
   | `deployments.update`，只限增长 | `PUT /api/v1/deployments/{id}` 中让每个副本多占卡或显存的修改；`PUT /api/v1/deployments/{id}/dgpu` 中调高显存上限的 | 校验今天在 handler 里（`api/deployments_edit.go` 的 `editDeployment`，`api/deployments_dgpu_quota.go` 的 `setDeploymentDGPUQuota`），先移进 `deployment`，快照是部署 id 加 `dto.DeploymentEditRequest` 或新的显存上限 | 不挡它，就能被「先建一个占一张卡的部署、再改成八张」绕过；不增加卡与显存的修改不挡 |
   | `apikeys.manage`，只限创建与扩大范围 | `POST /api/v1/apikeys`；`PUT /api/v1/apikeys/{prefix}/scope` 中让 key 能调用它此前不能调用的部署的（受限改为全部，或加入部署） | 先成为用例；创建的快照是名字、范围与优先级绑定，扩大范围的快照是 key 前缀加新范围 | 新 key 与范围扩大后的 key 都是能直达网关的新权限；收窄范围、吊销不挡 |
   | `batches.create` | `POST /api/v1/batches`（控制台，ADR 0101 定为管理员级） | `batch.Service.CreateBatch(owner, CreateRequest)`，快照是批处理的请求快照 `batch.CreateRequest` 加调用方的 key id | 一个批处理在完成窗口内向共享部署发出大量请求；输入文件的上传不挡，只有文件不会运行任何东西 |
   | `batches.submit` | `POST /v1/batches`（OpenAI 兼容接口，用 API key，ADR 0101 定为成员级） | 同一个用例，同一个快照类型 | 与 `batches.create` 是同一种写入，只是入口与动作名不同；只挡控制台那条，被挡住的成员就能用 API key 提交同一个批处理而绕过批准 |
   | `benchmarks.run` | `POST /api/v1/benchmarks` | handler 里的匿名结构体先成为具名请求类型；其中的 `api_key` 在快照里与 `BenchmarkRun.APIKey` 一样用 `store.EncryptAIKey` 封存，从不明文落库 | 压测由 server 进程发起，与控制面共用 CPU，并且可以指向外部端点 |

   - 一个动作只有在 ADR 0101 映射到它、并且能发出它所挡的调用的每一条路由都经过决策 3 的判断点之后，才进入清单。同一种写入经两个动作名进入时（批处理的 `batches.create` 与 `batches.submit`），两个动作都在清单上；要挂起批处理的扩展在规则里两个都点名，只点一个，另一条入口照常放行。漏掉一条路由，挂起就能被另一条路由绕过，所以这由路由清单上的测试检查，而不是靠评审。
   - 不在清单上的：删除（部署、模型、压测记录），因为它们不增加需求，而延迟几天执行的删除对象可能已经换了内容；平台动作（节点、集群、云厂商、存储、网络、镜像、模板、优先级类、设置、插件、server 升级、账号管理），因为它们属于平台管理员，挂起它们还会碰到恢复面（ADR 0071 决策 11）；`held_actions.*` 本身；以及网关的逐请求推理，它不是写入，速率由 ADR 0102 管。以后要加一项，是一个新的 ADR 改这张表。

2. **哪些调用被挂起，由推送表 `held_actions.rules` 决定；没有行就什么都不挂起，与今天相同。**
   - 行是 `{tenant_id, user_id, action}`：这个租户里这个账号的这个动作要批准，`user_id` 为 0 表示该租户的所有账号（与 ADR 0081 的 `roles.bindings` 及 ADR 0101、0102、0104 用同一个列名）。`action` 必须在决策 1 的清单上，否则整表拒绝，不悄悄丢弃（与 ADR 0081 的严格解码一致）。行点名的账号不属于行上的租户、或租户不存在时，这一行不匹配任何调用，不拒绝整表（与 ADR 0102 相同），插件状态页显示每张表有多少行不匹配任何东西。行数有上限，超过即拒绝整表。
   - 类别是限制（ADR 0071 决策 8），合并取并集：任何一个获准推这张表的扩展说要批准，就要批准。它不是特权表，与 `node_holds` 一样。它永不失效：推它的扩展掉线或崩溃时规则照常执行，已经挂起的操作仍可经决策 5 的核心路由裁决；管理员可以按 ADR 0071 决策 10 覆盖一条规则。
   - 规则只作用于新的调用。去掉一条规则不会放行已经挂起的操作，它们仍等裁决、取消或过期；加上一条规则不影响已经完成的写入与运行中的工作。规则出现之前写下的定时计划照常按时执行它的设副本数步骤，不需要批准：执行计划不是一次调用，只有写入计划才是（决策 1）。需要管住它们的扩展自己审查已有的计划。
   - 本地管理员（`users.local_admin`）从不被挂起：它是整台安装的恢复身份，挂起它的写入而它又是唯一的管理员时，没有人能批准。其他管理员可以被规则点名，`user_id` 为 0 时也包括他们。
   - 没有账号的调用（`EnsureDefaultAPIKey` 建的 `default` key）只受 `user_id` 为 0 的规则约束，`requester_user_id` 记为 0，只能由管理员取消。
   - 快照编译成按（租户、动作）的 map，值是「全部账号」或一组账号 id。判断是一次原子读加 map 查找，不挂起的路径零分配（`testing.AllocsPerRun` 证明），不调 Store、不做 I/O。

3. **判断点在路由上，位置固定：授权、校验与上限之后，第一笔写入之前。**
   - 顺序：平台上限（ADR 0088、0091：上限下只放行缩减写入，增长写入先在这里被拒绝，不会在上限期间堆积成待批操作；`platformGuard` 是 `api.go` 里的全局中间件，排在 `managementAuth` 之前）；认证；动作授权（ADR 0101）；用例的校验；计数上限与资源范围（ADR 0102）；然后查规则。被挡住的调用写一行 `held_actions`，回 202，正文与拒绝同形，再加上待批操作本身：`{"code":"ACTION_HELD","params":{"held_id":"ha_…","action":"deployments.create"},"held_action":{…}}`。除这一行和它的审计事件（决策 7）之外什么都不写。不被挡住的调用照今天的路径执行，不多跑一遍校验。
   - 「用例的校验」是每个受控动作的检查部分：用例在第一笔写入之前做的全部检查，自身不写库。部署创建可能为模板的权重在平台目录里登记模型行（`deployment/templates.go` 与 `deployment/template_artifacts.go`，经 `UpsertModel`）；按 [ADR 0099](0099-resource-ownership-classified.md)，这一登记是 `deployments.create` 的一部分，所以挂起 `deployments.create` 也就挂起了它。登记只在写入部分发生，从不在检查部分；它也不是一次 `models.create` 调用，不受点名 `models.create` 的规则约束。今天它发生在检查途中（`resolveModel` 的 `selectionWeightModel` 走 `resolveWeightArtifact`，`applyCatalogEstimationConfig` 还会 `UpsertModel`），所以部署创建先把检查与写入分开（预览模式 `previewWeights` 已经是不登记的那条路），才能进入清单；测试用一个拒绝任何写入的 Store 跑检查部分。
   - 同一个请求人对同一动作重复提交同一个请求（指纹相同，决策 4），在它仍待批时回同一个 `held_id`，不另建一行，与 `CreateAgentUpgrade` 的幂等键同理。
   - 一个账号同时待批的操作有上限（默认 100），超过以 `HELD_ACTIONS_TOO_MANY{limit}` 拒绝，所以这张表不会被一个请求人刷满。
   - OpenAI 兼容的 `POST /v1/batches` 同样回 202，正文用批处理接口自己的错误信封（`batch/wire.go`），码与参数相同。OpenAI 的 SDK 会把 2xx 当作批处理对象来解析，认不出这个回答，所以 [API 参考](../reference/api.md)写明它。

4. **待批操作是一行租户数据，请求整体存为一个具名类型的快照。** 表 `held_actions`，实体 `store.HeldAction`，`// Ownership: tenant.`，建表时就带 `tenant_id`（`NOT NULL`，`CHECK (tenant_id > 0)`，无默认值，ADR 0094 决策 6），读写经租户句柄。列：
   - `id`：随机生成的公开 id（`ha_` 加 26 位 base32），不用自增：恢复快照会把自增序列退回去（ADR 0094 决策 7.4），自增 id 被重新发出时，一条尚未消费的裁决会落到另一个请求上；
   - `tenant_id`，`requester_user_id`（用户 id，没有账号的调用为 0），`requester_name`（提交时的用户名，账号改名或删除后列表仍说得出是谁），`request_id`（原请求的请求 id，`middleware.GetReqID`，长度上限与 ADR 0104 相同；决策 7 的事件都带它），`via`（提交所用的凭据：`session`、`platform_token`、`api_key`，封闭集合，执行时按它重新检查，决策 6）；
   - `action`（决策 1 的清单之一，`CHECK` 约束），`object_kind` 与 `object_name`：这次操作针对的对象与它提交时的名字，只供列表显示与筛选，执行从不读它们；
   - `request`：JSON 列，只放一个具名类型 `heldaction.Request`（store 不能引用该包，所以只写在列注释里）。它是每个受控动作一个指针字段的结构体，恰好一个不为空，且与 `action` 一致，严格解码。它整体写入、整体读出，数据库从不看进它；里面的 id（部署、模型、输入文件）是请求自己的值，没有任何查找经由它们，被删除的对象让执行以常规的「不存在」码失败（ADR 0032 决策 3 的判断）。它不重复别的列：请求人、租户与对象名不在快照里。形状变化时读旧形状兼容，每个发布过的形状留一份黄金文件，测试用旧数据解码；
   - `fingerprint`：快照规范编码的 SHA-256，用于决策 3 的幂等，也随 DTO 给裁决方，用来确认它审的就是这一份；封存的密钥字段以一个由 master key 派生的密钥的 HMAC 参与计算，指纹不泄露密钥；
   - `state`：`pending`、`approved`、`rejected`、`expired`、`cancelled`、`executed`、`failed`；`decided_by`（裁决人的名字）、`decided_via`（`console` 或推裁决的包 id）、`decided_at`，`reason_code`（拒绝的码），`note`（裁决人写的说明，用户文本，原样显示、从不解析，至多 512 字符）；
   - `started_at`（执行开始）、`claimed_by`（认领它的成员 id）与 `lease_until`（认领的租约到期时刻），三者是决策 6 的认领，`result_code`（失败的码），`object_ref`（执行成功后创建或改动的对象的公开 id），`finished_at`；`created_at`，`expires_at`（默认创建后 7 天，平台设置可在 1 小时到 30 天之间调整）。只有过期时间是设置；每账号的待批上限（100）、清扫每批的行数（500）与结束后的保留期（30 天）是常量。
   - 失败只存码，不存参数：参数描述的是执行那一刻的世界，按 ADR 0032 要落库就得是带类型的列，而每个用例的码各不相同。请求人重新提交，就按今天的路径当场得到带参数的拒绝。
   - 索引都以过滤列打头：（`tenant_id`、`state`、`created_at`）给管理员的待批列表，（`tenant_id`、`requester_user_id`、`created_at`）给请求人自己的列表，（`state`、`expires_at`）给清扫，（`tenant_id`、`requester_user_id`、`action`、`fingerprint`）上带 `WHERE state = 'pending'` 的部分唯一索引给幂等。跨租户的列表是 `ListHeldActionsAcrossTenants`（ADR 0094 决策 9.3）。
   - 结束的行（已执行、失败、拒绝、取消、过期）在结束 30 天后由清扫删除；长期的记录是 ADR 0104 的审计事件。
   - 核心标记 `held_actions`（版本 1）只在它有意义时写：第一次写入一行 `held_actions`，或第一次持久化一行 `held_actions.rules`（推送 tick 的写事务），就在那个事务里写；之后不再删除、不再降低，即使行与规则都没了。本构建把它加进认识的核心标记（`compat.CoreMarkers`），与 ADR 0094 决策 7.4 的 `tenancy` 一样。不认识它的旧版本以 `PLUGIN_STATE_TOO_NEW` 拒绝启动，而不是在有待批操作或规则的库上照常运行：旧版本不认识规则，会把本该挂起的写入直接做掉，也不会执行已批准的操作。建表本身不写它：只有空表、没有规则时，降级什么也不丢，没理由拒绝旧版本；从没用过这套机制的安装因此可以照常降级。

5. **裁决是数据：推送表 `held_actions.verdicts`，或核心路由；不新增 Host 判定方法。**
   - 推送表的行是 `{held_id, verdict, by, reason}`：`verdict` 为 `approve` 或 `reject`，`by` 是扩展报告的裁决人名字，`reason` 是拒绝的码（UPPER_SNAKE，拒绝时必填）。类别是授权，按 ADR 0071 决策 8 的授权类规则处理：批准放行一个被挡住的写入，所以它是特权表，要有命名空间权威给的证书授予才能推（`push:held_actions.verdicts`，与 `roles.*` 一样）；编译模块经 ADR 0084 决策 6 的进程内入口推同一种表。掉线超过宽限后未消费的行不再生效（ADR 0071 决策 9）。
   - 行按 `held_id` 独占：在推送的 tick 里、同一个写事务中消费（ADR 0071 决策 8），把 `pending` 改为 `approved` 或 `rejected`，写审计事件，之后核心从持久化的推送状态里丢掉这一行。之后再推同一行是空操作，因为那个操作已经不是待批；推送结果里按行报告「未知」或「已裁决」，不拒绝整表，因为裁决方的表总会落后于核心。键是独占的：两个推送方对同一个尚未消费的 `held_id` 都给了裁决，后到的那次推送以冲突整表拒绝（ADR 0071 决策 8 的按键独占、冲突即拒绝），不按「拒绝优先」合并。
   - 核心路由 `POST /api/v1/held-actions/{id}/decide`（动作 `held_actions.decide`，正文 `{"verdict":"approve"|"reject","reason":"…","note":"…"}`）：平台管理员可裁决任何租户的操作，租户管理员只能裁决本租户的（ADR 0094 第 3 步之前只有默认租户，所以只有平台管理员）；成员不能裁决。请求人不能裁决自己的操作（`HELD_ACTION_SELF_DECISION`），不是待批的以 `HELD_ACTION_STATE_CONFLICT{state}` 拒绝；别的租户的 id 与不存在的 id 一样读作 `HELD_ACTION_NOT_FOUND`（404）。经控制台拒绝而不给码时，`reason_code` 记为 `HELD_ACTION_REJECTED`。
   - 批准从不授予请求人没有的东西，它只是去掉挡在前面的那一步，执行时一切照常检查（决策 6）。所以加上这张授权类的表，结果仍不会比没有任何扩展时宽松。
   - 扩展要知道有哪些操作在等它，读接口是 `Host.HeldActions()`（编译模块）与插件能力 `host.held_actions`：分页列出待批操作、按 id 读一个，带请求的 DTO（封存的密钥只显示「已设置」）。它是读，不是判定函数。范围以调用请求为界（[ADR 0103](0103-metering-facts.md) 决策 4 修订的 ADR 0094 决策 9.4）：在核心转发给扩展的一次请求里，只读那个请求所在的租户；没有调用请求、也没有跨租户授予的读返回 `HOST_READ_CALLER_REQUIRED{read}`，从不分页读遍所有租户。为所有租户服务的审批扩展按 ADR 0103 决策 4 的跨租户读授予来读：插件包持有权限 `read:held_actions_across_tenants`（能力 `host.held_actions`，风险 `high`），只有发布者证书的 `grants.reads`（ADR 0103 决策 4 新增的字段，主机运营者的授予同样有效）授予时才能持有；编译模块编进构建就是授予，用 `Host.HeldActionsAcrossTenants`；跨租户读同样分页，从不一次返回整张表。
   - 新路由的动作由 [ADR 0101](0101-action-authorization.md) 定义：`held_actions.read`（列表与读一个）、`held_actions.cancel`、`held_actions.collect` 是租户范围、成员级的动作，只作用于自己提交的待批操作（ADR 0101 把待批操作列为按账号的归属之一）；`held_actions.decide` 是租户范围、管理员级。
   - 规则只来自推送表，核心不提供配置规则的界面：没有安装任何推规则的扩展时，什么都不会被挂起，核心路由只是列不出任何东西。

6. **执行：核心以原请求人的身份重新运行同一个用例，一切在那一刻重新检查。**
   - 一个 worker（在 `internal/server/heldaction` 自己的包里，`app` 只做装配）按 `decided_at` 先后认领 `approved` 的行：一条条件 `UPDATE` 在 `state = 'approved'` 且没有未到期的租约时写下 `started_at`、`claimed_by`（本成员 id）与 `lease_until`，执行期间续租，与 agent 升级的认领（`claimAgentUpgrade`）一样是一条条件写入；并发有上限，只在可写的成员上运行。
   - 执行时从 `requester_user_id` 在 `tenant_id` 里读账号，按 `via` 重新判断凭据那一侧：管理接口提交的，账号要启用且此刻没有锁定（ADR 0100 的拒绝函数，`USER_DISABLED`、`ACCOUNT_LOCKED`）；经 API key 提交的，key 要仍然有效、账号启用；租户要启用（`TENANT_DISABLED`）。之后照常走动作授权（ADR 0101 的角色上限与 `actions.restrictions`，按请求人此刻的角色，`ADMINISTRATOR_REQUIRED`、`ACTION_NOT_ALLOWED`）、平台上限、用例的全部校验、计数上限与资源范围，再执行用例。判断点在执行时只对这一个已批准的 `held_id` 跳过，不对请求人放行任何别的调用。
   - 成功记为 `executed`，写下 `object_ref`；用例以带码的拒绝失败记为 `failed`，写下那个码，正是请求人此刻直接调用会得到的码。世界变了（模板删了、卡不够、上限满了、角色被收回）就按常规的码失败，不另造一套。
   - 至多执行一次：重启或主节点切换时，只有认领了、没有结束、并且租约已过期的行记为 `failed`，码 `HELD_ACTION_INTERRUPTED`，不重跑；租约未过期的行仍归持有它的成员。不重跑是因为用例可能已经在崩溃前提交了写入（例如部署行已写），重跑会建出第二个。这与 `RecoverAgentUpgrades` 不重做可能已完成的 I/O 同理。
   - 结果是一次性密钥的动作（今天只有创建 API key：完整的 key 只在创建的响应里出现一次，`api/apikeys.go`）不由 worker 执行：批准之后它停在 `approved`，`expires_at` 从批准起重新计时，请求人调 `POST /api/v1/held-actions/{id}/collect` 时才以他的身份运行用例，响应与 `POST /api/v1/apikeys` 相同。密钥因此从不落库。
   - 请求人在 `pending` 时（对上面那类动作，在 `approved` 时也可以）可以取消：`POST /api/v1/held-actions/{id}/cancel`，动作 `held_actions.cancel`，记为 `cancelled`。
   - 过期由清扫完成：每分钟一次，每个事务至多 500 行，按（`state`、`expires_at`）索引把到期的 `pending`（与未领取的 `approved`）改为 `expired`，并删除结束满 30 天的行；不逐行开事务，热路径上从不比较时间。
   - 运行中的工作从不被这套机制中断：它只决定新的写入何时执行。

7. **待批操作的事件以原请求的 `request_id` 串起来；每次状态变化追加一条 ADR 0104 的审计事件，提交后发布总线主题 `held_action`。** 审计事件没有待批操作 id 这一列：`held_actions` 行存下原请求的 `request_id`（决策 4），之后挂起、裁决与执行的事件都带这同一个 `request_id`，所以按它能找到一个待批操作从提交到执行的全部事件，说出谁要的、谁批的。事件经 `recordAudit` 在改状态的同一个事务里追加：
   - 挂起：动作是被挡住的动作（如 `deployments.create`），对象是这条待批操作（`object_kind` 为 `held_action`，`object_id` 为它的 id），`result` 为 `ok`。对象类型说明写下的只是待批操作，记录从不声称部署已经存在；这条事件也是 ADR 0104 决策 3 的记号，中间件不会再为这个 202 补一条。
   - 裁决：动作 `held_actions.decide`，`object_kind` 为 `held_action`，`object_id` 为它的 id。经核心路由的，操作者是裁决的管理员；推送的裁决被消费时，在推送 tick 的同一个事务里记，`actor_kind` 为 `extension`、`actor_name` 为包 id（推送本身照 ADR 0104 决策 4 不审计，它造成的状态变化要记）。取消记 `held_actions.cancel`；过期由清扫在同一批事务里逐行记，`actor_kind` 为 `system`，来源 `held_actions`（ADR 0104 决策 4 的封闭来源集合里的一项）；两者的对象同样是这条待批操作。
   - 执行：用例写入时的事件以请求人为操作者（`actor_kind` 取 `via`），对象是用例创建或改动的对象（如 `deployment`）。用例拒绝或失败时没有它自己的事件，worker 以同样的操作者记 `refused` 或 `failed` 及其码，对象是这条待批操作；`HELD_ACTION_INTERRUPTED` 同样记一条 `failed`。
   - 提交之后发布总线主题 `held_action`（与已有主题一样是一个 lower_snake 词，常量 `store.HeldActionTopic`）。`bus.Event` 只有 `Topic`、`Key`、`Reason`：键是 `<tenant_id>:<id>`，原因是新状态；只有带类型的读函数 `store.HeldActionChangeOf(ev)`（与 `store.NodeFleetChangeOf` 同形）解析它，返回 `{TenantID, ID, State}`，读不懂的事件 `ok` 为假，别处从不解析键或原因。事件带租户 id，订阅方按租户过滤（ADR 0094 决策 9.4）。总线按键合并、会丢中间状态，所以订阅方（例如发通知的扩展）把事件当作提示，醒来后读当前的行；完整的历史在审计事件里。

8. **同步确认保持原样。** 插件安装与升级的批准哈希（`PLUGIN_APPROVAL_REQUIRED` 加 `?approve=<哈希>`）、压测的 `allow_conflict` 都是同一个调用方看过结果之后再确认一次，不落库、不跨时间，与待批操作是两回事，不并入本机制。

## 扩展等级

- 现在：不存在。核心里没有挂起写入的机制，唯一的「批准」是同一个调用方的同步确认。
- 目标：L2，先经 ADR 0084 的进程内推送对编译模块开放，插件包的线上 schema 以后再冻结（ADR 0081 的做法）。哪些调用要批准、谁批准由扩展推的两张表回答；受控动作的清单、判断点的位置、执行与重新检查都在核心，属于 L1：清单是 `internal/server/heldaction` 里每个动作一份描述（名字、快照类型、所挡的路由、检查部分、执行部分），路由清单上的测试守住「映射到受控动作的每条路由都经过判断点」。
- 准则（ADR 0084 决策 3）：
  1. 受控动作清单与执行从第一个实现起就是 L1；开放的只有规则与裁决两张表。
  2. 变化来自外部：要审批什么、审批谁随站点与组织变化，审批人常在站点自己的系统里，变化比发版频繁。
  3. 判断在热路径上（受控动作的每个写入请求），所以只能是表：一次原子读加 map 查找；裁决在推送 tick 的写事务里消费，执行由核心完成。
  4. 不在 GPU 容器或宿主上执行代码，不授予设备：批准只让核心的用例以请求人自己的权限运行。
  5. 不需要真机验证。
  6. 没有安装任何扩展时行为不变：规则快照为空，判断点只是一次 nil 检查，没有任何调用被挂起；新增的核心路由只列得出空列表。
  7. 契约成本：两种表种类的 schema、`Host.HeldActions()` 与插件能力 `host.held_actions`、总线主题、待批操作的 DTO 与新码，都只增不改。现在还没有第二个使用方，所以先只对编译模块开放（进程内推送，契约在 `internal/testenv/extmodule`）；插件包的线上 schema 与 `host.held_actions` 要等第一个要推规则或裁决的插件包有需求时才冻结（同 ADR 0081 的实施顺序）。

## 取舍

- **执行时重新运行用例 vs 批准时就把写入做掉、或执行存下来的结果。** 存下来的结果是提交那一刻的世界，几天后执行它就绕过了那时的授权、上限与校验；重新运行代价是批准之后仍可能失败，而失败的码就是请求人此刻直接调用会得到的。
- **快照存在一个带类型的 JSON 列 vs 每个动作一张表。** 部署创建的请求有几十个字段并随功能增长，拆成列等于把 `dto.DeployRequest` 再维护一份 schema。快照整体读写、数据库从不看进它，正是 ADR 0032 允许 JSON 列的情形；`heldaction.Request` 是唯一的具名类型，每个动作一个成员、恰好一个不为空，并由 `action` 约束，所以这一列不是「一列多形态」。
- **裁决用授权类的表 vs 限制类。** 拒绝收紧、批准放松，放松只能来自权威，所以按授权类处理：特权、只接受命名空间权威给了证书授予的包、按键独占冲突即拒绝、掉线降级。规则正相反，是限制类，谁都能推、永不失效。
- **新加一种推送表 vs 给编译模块一个 `Approve(held)` 方法。** 后者是 ADR 0084 决策 6 冻结的判定函数一类，并让编译模块与插件包各走一条路；表让两者推同样的行，也让核心路由与扩展的裁决走同一个状态转换。
- **至多一次 vs 至少一次。** 用例自己管事务，执行与「标记已执行」无法放进同一个事务；至少一次会在崩溃时建出重复的部署或批处理。选至多一次，代价是偶尔要请求人重新提交，并且看得到 `HELD_ACTION_INTERRUPTED`。
- **待批操作不计入上限 vs 计入。** 待批的操作什么都没占，计入会让站点的审批积压挡住别人的正常写入；代价是几个分别通过上限检查的待批操作，批准后可能有的以上限码失败。
- **一张单独的规则表 vs 在 ADR 0101 的 `actions.restrictions` 里加一种「要批准」的值。** 两张表的键相同（租户、账号、动作），但答案不同：收紧是当场拒绝，规则是先记下、等裁决。放进一张表，「不允许」与「要批准」同时命中时谁优先就成了合并规则的一部分；分开之后顺序是固定的：先按 `actions.restrictions` 判断能不能做，能做的才查要不要批准。
- **随机 id vs 自增 id。** 随机 id 不会在恢复快照后被重新发出，裁决不会落到别的请求上，也不暴露别的租户的操作数量；代价是列表按 `created_at` 排序，要有对应的索引。

## 实施状态

未实施。规则与裁决两张表要等 ADR 0084 的第 1、2 步（表种类注册表与进程内推送）；执行时的重新检查要等 ADR 0100、0101、0102 各自的判断点，审计要等 ADR 0104。顺序：

1. **表与迁移。** `held_actions` 的实体与迁移，测试结果 schema、重复打开幂等、中途注入失败时步骤与 marker 一起回滚；建表不写核心标记 `held_actions`；第一次写入待批操作与第一次持久化规则各在自己的事务里写它（版本 1），并登记进 `compat.CoreMarkers`，测试建表之后、写入之前没有标记，写入之后有、此后不删，以及不认识它的构建拒绝启动；`store.HeldAction` 写 `// Ownership: tenant.`，加进 ADR 0094 决策 9 的租户数据清单与 `scripts/check_architecture.sh` 里清单的代码形式（预算 `store_entities_without_ownership` 仍为 0）；读写经租户句柄，跨租户列表登记进 `scripts/arch-constraints.md` 的跨租户句柄清单；每条新查询看 `EXPLAIN QUERY PLAN`，没有全表排序。
2. **用例与快照类型。** `scaleReplicas`、`editDeployment` 与 `setDeploymentDGPUQuota` 的校验移进 `deployment`，克隆、模型登记、API key 创建与扩大范围（`setAPIKeyScope`）、压测创建各成为带具名请求类型的用例；部署创建把检查部分与模板权重的登记分开。`heldaction.Request` 与每个成员的黄金文件放在 `internal/server/heldaction/testdata/requests/`，解码旧形状的测试与严格解码（零个或多个成员、与 `action` 不符）的测试。
3. **判断点。** 每个受控动作的描述、检查部分用拒绝任何写入的 Store 测试；路由清单测试：`api/router_inventory_test.go` 的 `fullRouteInventory` 中 ADR 0101 映射到受控动作的每条路由都经过判断点；`testing.AllocsPerRun` 证明不挂起的路径零分配；幂等与每账号上限的测试；部署创建登记模板权重只在写入部分发生、不受 `models.create` 规则约束的测试。`deployments.update` 的增长与 API key 的扩大范围与 `deployments.operate` 的增长在同一步进入清单，各自的路由在路由清单测试里，并各有「增长才挡、其余照旧」的测试。
4. **规则与裁决两种表。** `held_actions.rules`（限制、并集、非特权）与 `held_actions.verdicts`（授权、按 `held_id` 独占、特权），在注册表里各一份描述，先只经编译模块的进程内推送；裁决在推送 tick 的写事务里消费；契约测试在 `internal/testenv/extmodule`，覆盖严格解码、空表即今天、不属于行上租户的账号不匹配、规则掉线照常执行、裁决掉线降级、两个推送方的裁决冲突即拒绝、重复推送为空操作。插件包的线上 schema（`pkg/extapi` 的表种类与特权表清单）与假插件进程上的同一组契约测试，等第一个要推这两张表的插件包。
5. **执行。** worker、带成员与租约的认领与续租、按 `via` 的重新检查、重启与主节点切换时只把租约过期的行记为 `HELD_ACTION_INTERRUPTED`、一次性密钥动作的 `collect`；用会失败的假用例（返回错误、部分完成后崩溃）测试状态与码。
6. **清扫与保留。** 每分钟分批的过期与 30 天后的删除，测试分批上限与「从不逐行开事务」；按仓库的规模规则在大量待批行上测清扫的 CPU 时间。
7. **路由与读接口。** `GET /api/v1/held-actions`（请求人看自己的，管理员看本租户的，平台管理员可看所有租户）、`GET /api/v1/held-actions/{id}`、`decide`、`cancel`、`collect`；更新 `fullRouteInventory`，在 `api/platform_limit_reducing.go` 里把取消与拒绝列为缩减写入；DTO 用字面 wire JSON 测试，覆盖平台管理员、租户管理员、成员与匿名访问，以及校验、404、405。`Host.HeldActions()`（范围以调用请求为界、没有请求时读不到，以及 ADR 0103 的跨租户读授予）、插件能力 `host.held_actions` 与 `held_action` 主题及其读函数 `store.HeldActionChangeOf`，契约测试同第 4 步。
8. **文档与码。** [API 参考](../reference/api.md)（跑 `make api-docs`；含 `POST /v1/batches` 被挡住时的 202 与批处理错误信封）、[扩展点](../dev/extensions.md)的两种表种类与读接口、`CONTEXT.md` 的术语；码 `ACTION_HELD`、`HELD_ACTION_NOT_FOUND`、`HELD_ACTION_STATE_CONFLICT`、`HELD_ACTION_SELF_DECISION`、`HELD_ACTIONS_TOO_MANY`、`HELD_ACTION_INTERRUPTED`、`HELD_ACTION_REJECTED` 的 en/zh 文案。
