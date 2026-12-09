# ADR 0099: 第 2 步：资源表的归属分类，子表从父行得出租户

日期：2026-12-02 · 状态：已接受，第 1 至 5 步与第 7 步已实施，第 6 步部分实施（还有几个读整台安装的方法没改名），第 5 步的 churn 对比还没跑，建第一个非默认租户之前还剩的见实施状态（细化 [ADR 0094](0094-tenant-as-ownership-scope.md) 决策 7.2 与决策 9 的「第 2 步分类」清单；修订其决策 1，让子表从父行得出租户，并修订决策 6 里第 2 步要改写的历史迁移清单；[ADR 0100](0100-account-and-tenant-states.md) 与 [ADR 0103](0103-metering-facts.md) 依赖本 ADR 的 key 与部署归属，[ADR 0101](0101-action-authorization.md) 定谁能写平台数据，[ADR 0102](0102-count-limits-and-resource-scope.md) 定租户能用目录里的哪些条目）

## 背景

ADR 0094 第 1 步让账号与外部身份带上了租户，把 34 个资源类型留给第 2 步分类：在那之前它们都写 `// Ownership: tenant.`，列在 `scripts/check_architecture.sh` 的 `ownership_tenant` 里，再加上「步骤已定」的 `APIKey`、`APIKeyDeployment`。分类要看代码里这些表实际怎样被用：

- 部署没有属主列。服务名不是唯一键，但新建部署时 `servedNameFree`（`store/deployment_requirements.go`）拒绝已被占用的名字（`SERVED_NAME_IN_USE`，参数里带着占用者的名字）；网关的路由表把所有部署按服务名分组（`proxy/route_table.go` 的 `byName`），找不到时回退到 `Store.DeploymentsByServedName`，批处理用 `DeploymentsServingName`。
- 模型权重在物理上共享：目录由 `ModelArtifactPath`（`store/model_path.go`）从来源、来源 id、revision 与子目录算出，共享存储上同一路径只能有一个模型（`idx_mf_shared_path`、`sharedModelPathConflict`），模型本身按 `idx_model_source_id_casefold` 全局唯一。
- `InstanceEvent` 是最大的表：`store/event_retention.go` 记着 100 万行约 600 MB 时，按时间一条语句删掉一半要占住唯一的写连接 47 秒。事件比实例与部署活得久（迁移 87 的说明），按 `deployment_id`、`instance_uuid` 读。
- `ClientRequestClaim` 没有迁移建它，也没有调用方。
- `ux.db`、`stats.db`、`logs.db`、`metrics.db` 不经 Store 的 GORM 连接，行上记的是部署、实例、key 与账号的 id。

ADR 0094 决策 1 要求每一行租户数据都存 `tenant_id`。照字面做，`InstanceEvent`、`DeploymentNodeRequirement` 这些只跟着父行存在的表都要存一个能从父行推出的事实，最大的那张还要在迁移的事务里重建。

## 决策

1. **分类。** 「存」指行上有 `tenant_id` 列；「从父行」指不加列，租户取父行的；租户数据之外都是平台数据。

   | 类型 | 归属 | 理由 |
   |---|---|---|
   | `Deployment` | 租户，存；另存属主账号 `owner_account_id`（决策 3：建它或克隆它的账号） | 根：调度、网关路由与列表都按它过滤 |
   | `DeletedDeployment` | 租户，存；删除部署的事务里从部署复制 | 部署删掉之后，用量、事件与独立存储里的历史靠它认租户 |
   | `Instance` | 租户，存；从部署复制，动态检查核对两者相等，与 `LinkIdentity` 从用户复制同理 | 小（规模目标约 3000 个活的），调度、网关与 ADR 0102 的计数按租户、按节点过滤，按 uuid 读时不必 join；属主账号取部署的，不加列 |
   | `APIKey` | 租户，存；从用户复制，没有用户的 `default` key 属于默认租户 | ADR 0094 决策 4 |
   | `Batch`、`BatchFile` | 租户，存 | 属主可能是 key（`api_key_id`），也可能是账号（`user_id`，0 表示没有），没有唯一的父行；创建者记在 `user_id` |
   | `BenchmarkRun` | 租户，存；从创建者复制 | 外部目标（`BaseURL`）没有部署；创建者记在 `created_by` |
   | `UsageHourly`、`UsageDaily` | 租户，存；主键加上 `tenant_id` | 计量行比 key、账号与部署都活得久（保留 31 天与 400 天）；租户是请求时的租户（ADR 0103） |
   | `DeploymentNodeRequirement`、`LifecycleSchedule` | 租户，从部署 | 与部署同删（`deleteDeploymentTx`） |
   | `InstanceEvent` | 租户，从部署；部署删掉之后从 `DeletedDeployment` | 最大的表，不重建 |
   | `InstanceModelFile` | 租户，从实例 | 与实例同删（`deleteInstanceRecords`） |
   | `BenchmarkPoint` | 租户，从基准测试 | 跟着 `run_id` |
   | `BatchMetadata` | 租户，从批处理 | 跟着 `batch_id` |
   | `APIKeyDeployment` | 租户，从两个父行：key（`api_key_id`）与部署（`deployment_id`）；写范围时核对部署的租户等于 key 的 | 主键是（key、部署），两个父行同属一个租户；删部署时按 `deployment_id` 删它（`store/apikey_scope.go` 的 `dropDeploymentGrants`） |
   | `NoticeRead` | 租户，从账号 | 跟着 `user_id` |
   | `Model`、`ModelFile` | 平台 | 所有租户共用的平台目录：权重在物理上共享，按租户各一行要么撞上 `idx_mf_shared_path`，要么下载两次；租户能部署目录里的哪些条目由 ADR 0102 的资源范围决定 |
   | `InferenceModel`、`InferenceSpecRow` | 平台 | 推理目录，`model_id`、（`model_id`、`source`、`name`）全局唯一；`source = user` 的自定义模板暂时也在其中，租户私有的模板以后单独决定 |
   | `ImageSeries`、`Image`、`ImageNode` | 平台 | 节点上拉好的一个镜像服务所有租户；系列名与 `image_ref` 全局唯一 |
   | `PullSourceRule`（及 `Endpoint`、`Requirement`）、`PullProxy`（及 `Requirement`）、`SyncGroup`（及 `Requirement`）、`SourceCredential` | 平台 | 节点怎样拉取：按节点标签选择，凭据按 host 唯一；与存储、网络同类（ADR 0094 决策 9） |
   | `UsageRolledDay`、`UsageRollupState` | 平台 | 汇总的簿记（哪天已汇总、实时累计从何时开始），整台安装一个答案；现有的 `// Ownership: tenant.` 改正 |
   | `TerminalSession` | 平台 | 节点访问的审计记录：开终端与读记录都只给管理员（`api.go` 的 `managementAdmin`），行上记着用户名，账号没了也读得懂 |

   - `ClientRequestClaim` 从清单里去掉，类型与 `ErrClientRequestOperationMismatch` 删除。`cluster/maintenance_checkpoint_schema.go` 里的 `client_request_claims` 是冷维护检查点线上格式（版本 1、schema 136）的表清单，是字符串，不引用这个类型；那份清单本来就列着今天已不存在的表（如 `legacy_jobs`），保持不变。
   - 之后的清单：租户数据 22 个（第 1、3 步的 5 个，存列的 9 个，从父行的 8 个），平台数据 85 个（今天平台清单上的 67 个，加上改归平台的 18 个），合起来 107 个，比今天四份清单上的 108 个少了删掉的那一个。从父行的类型写 `// Ownership: tenant, from <父类型>.`（如 `// Ownership: tenant, from Deployment.`），`scripts/check_architecture.sh` 为它们另列一份清单，预算 `store_entities_without_ownership`（0）同样核对父类型。

2. **子表可以从父行得出租户（修订 ADR 0094 决策 1）。** 只有同时满足下面三条才可以：
   1. 父行是租户数据，且租户永不改变。部署不在租户之间移动，要换租户就删了重建；部署删掉之后，`DeletedDeployment` 带着它的租户，所以比部署活得久的事件仍有父行可查。
   2. 子表上的每条语句都经租户句柄的方法发出，这个方法先在租户内读出父行，或者带着句柄刚读出的父行 id（例如 `deleteDeploymentTx` 删子表时用的部署 id）。
   3. 两层检查都覆盖子表。静态的一层：`store_tenant_tables_outside_handles` 把子表也算进去，数不经句柄方法的语句。动态的一层：store 在 `tenantOwnedTables` 旁边记一份子表到父表的映射（子表、外键列、父表；`instance_events` 的父表是 `deployments` 与 `deleted_deployments`；`api_key_deployments` 有两个外键，经 `api_key_id` 到 `api_keys`、经 `deployment_id` 到 `deployments`）。租户句柄标记的语句落在子表上时，`WHERE` 顶层必须有外键列的 `= ?` 或 `IN ?`，或者有到父表的子查询、join，并且其中带着 `父表.tenant_id = ?` 与句柄的租户；检查再用自己的、不受检查的语句读出点名的父行，有一个不属于句柄的租户就拒绝，所以不是句柄读出来的 id（别的租户的 id）过不去。插入同样核对新行的父行。子表上的原生 SQL（`instance_timeline.go` 的窗口查询）只允许在绑定了父行 id 的句柄方法里，检查按绑定的 id 核对；否则像今天一样拒绝。`api_key_deployments` 有两个父表：经 `api_key_id` 到 `api_keys`，经 `deployment_id` 到 `deployments`（`store/apikey_scope.go` 里 `dropDeploymentGrants` 按部署删，`APIKeyGrants` join `deployments` 读）。语句按哪个外键过滤，检查就读出那个父行核对；join 到哪个父表，就要求那个父表带租户谓词；插入时两个父行都核对。

   - 把租户存到子表上违反仓库的持久化规则：它能从父行推出。`instance_events` 要么在迁移事务里重建约 600 MB、占住唯一的写连接，要么带 `DEFAULT 1` 加列，留下 ADR 0094 决策 6 要避免的默认值。子表的读本来就带着父行 id，按租户过滤不多一次查询。
   - 事件的写入方一律带部署。查过的写入方：`AddInstanceEventCode` 从实例行复制 `deployment_id`（`store/deploy.go`；调用方有 `store/instance_transitions.go`、`store/instance_runtime_failure.go`），直接调 `addEventTo` 的也从实例行或部署 id 填它（`store/residency_events.go` 的 `recordInstanceRemoved`、`store/deploy.go` 的 `createInstance` 与睡眠回滚、`store/deployment_priority.go`）；`AddDeploymentEventCode`（`store/deploy.go`）遇到部署 id 0 直接返回，controller 的调度与故障转移事件（`controller/units.go`、`controller/node_failover.go`）、存储事件（`store/storage_events.go`）与运维事件（`api/operator_events.go`）都经它按部署写；成批建实例的 `CreateInstances`（`store/instance_create.go`，由 `controller/unit_launch.go` 的 `persistGeneration` 调）同样从实例复制。没有写入方写节点级事件，调度结果在实例出现之前也记在部署上。会写出 0 的只有两个没有生产调用方的方法：`Store.AddInstanceEvent`（只给实例 id）与 `SchedulingTx.RecordUnschedulable`（部署 id 不检查），两个方法删除。写入方的签名带上部署的租户（或部署本身）：调用方手里本来就有部署行或实例行（实例存着租户），写一条事件不多一次读；`AddDeploymentEventCode` 今天只收部署 id，改为同时收租户。第 2 步起写入方必须带部署：事件经部署所在租户的句柄插入，动态检查按子表规则读出父行，部署 id 0 没有父行，被拒绝。
   - 已有的 `deployment_id` 为 0 的行（迁移 87 回填时实例已不在、补不回部署的历史行）是平台事件，不属于任何租户，只经平台管理员的跨租户视图读，随保留期删掉。
   - 句柄方法从此跑在逐事件、逐上报的路径上（事件插入、实例状态更新、用量写出），所以 `markTenant`、`markAcrossTenants` 移进带 `tenantguard` 标签的文件，没有标签的构建里什么都不做，生产语句不多一次分配。

3. **存列的表按 ADR 0094 决策 6 迁移。** 9 张表都重建，不加列：`tenant_id` 为 `NOT NULL`、带 `CHECK (tenant_id > 0)`、没有默认值，旧行以 `tenant_id = 1` 复制，带自增的表（`deployments`、`instances`、`api_keys`、`benchmark_runs`）把 `sqlite_sequence` 的高水位带过去。`usage_hourly` 的主键变为（`hour_ms`、`tenant_id`、`api_key_id`、`user_id`、`deployment_id`、`source`），`usage_daily` 同样以 `day` 打头；主键是写出时 `ON CONFLICT` 的目标（`addUsageTx`、`RollupUsageDay`），租户在键里，一行就永远不会把两个租户的用量加在一起，即使快照恢复后 key 的 id 被重新发出（ADR 0094 决策 7.4）。主键本来就变，SQLite 只能重建。
   - 对这些实体在已有表上调 `AutoMigrate` 的历史迁移，改为按冻结的形状只建缺失的表、只加点名的列：`Deployment` 10 处（基线、`migrations.go` 8 处、`migration_legacy_schema.go` 1 处），`Instance` 7 处（基线与 `migrations.go` 6 处），`APIKey` 1 处（基线），`BenchmarkRun` 4 处（`migrations.go`），`Batch`、`BatchFile` 各 1 处（迁移 187），`UsageHourly`、`UsageDaily`、`DeletedDeployment` 各 1 处（迁移 170）。只经 `Migrator().AddColumn` 加点名列的迁移（如 `migration_api_key_revoked.go`）不用改。`Model`、`ModelFile`、`Image` 与 `APIKeyDeployment`（迁移 193）不加列，所以不改写，ADR 0094 决策 6 第 2 步的清单相应缩小。
   - 部署另存属主账号 `owner_account_id`：建部署的账号，创建时从调用方复制（`api/deployments_usecase.go` 调 `deployment.Service.Create`，会话与平台令牌都点名一个账号）。克隆（`POST /api/v1/deployments/{id}/clone`）今天在处理器里复制行（`api/deployments.go` 的 `cloneDeployment` 调 `CreateDeploymentWithRequirements`），绕过 `deployment.Service.Create`；实施状态第 3 步（部署那一组）把它改成 `deployment` 包里与创建并列的用例，克隆的属主是调用方，不是原部署的属主：否则一个账号能把自己的克隆记到别的账号的上限与计量上，克隆一个迁移之前的部署（属主 0）还能躲开账号的上限。之后只有租户内由管理员明确转移才改属主；第 2 步没有转移的路由。它是无法推出的事实：今天部署不记谁建的。它必须是同一租户的账号，由动态检查核对，与外部身份的链接核对用户的租户同理；账号不会被删除，只会停用，所以属主一直读得到。迁移之前已有的部署记 0（没有记下属主），只归到租户，不算在任何账号上；列为 `NOT NULL`、没有默认值，但不带 `CHECK (owner_account_id > 0)`：旧行正当地是 0，而 GORM 给没赋值的 uint 写进 0（ADR 0094 决策 6），所以列本身拦不住忘了写属主的插入。拦它的是检查：动态检查（`tenantguard`）拒绝插入 `owner_account_id` 为 0 的部署，只有这一步的迁移给旧行写 0；静态的一层另数在 `deployment` 包的创建与克隆用例之外插入 `Deployment` 的地方，上限 0。它只用于计数上限（ADR 0102）与计量（ADR 0103）的归属，不决定可见性：租户之内每个账号仍看得到租户的全部行，ADR 0101 给的是按账号的动作集合，不是按对象的所有权。实例的账号取部署的，不加列；批处理的创建者在 `user_id`，基准测试的在 `created_by`。
   - 唯一键：这 9 张表除了随机生成的列，都没有全局唯一的文本键。`Instance.UUID`、`APIKey.Prefix`、`Batch.ID` 与 `BatchFile.ID`（`batch/service.go` 的 `randomID`，结果文件的 id 由批处理 id 哈希得出）按 ADR 0094 决策 9.2 的方式按 `Type.Field` 豁免；预算 `store_global_unique_account_keys`（0）的类型清单加上这 9 张表。代码里的唯一检查也收进租户：`servedNameFree` 只看本租户的部署，`SERVED_NAME_IN_USE` 不会说出别的租户的部署名。
   - 索引按 ADR 0094 决策 5：按整个租户列出或计数的读，加以 `tenant_id` 打头、后接排序列的索引（如 `deployments (tenant_id, served_name)`，`usage_hourly (tenant_id, hour_ms)`，`usage_daily (tenant_id, day)`，`batches (tenant_id, created_at, id)`）。已按账号或 key 过滤的索引（`idx_batches_user_created`、`idx_usage_hourly_key`）不变：账号与 key 本身只属于一个租户。按账号计数（ADR 0102）的读另加 `deployments (tenant_id, owner_account_id)`、`api_keys (tenant_id, user_id)` 与 `batches (tenant_id, user_id)`。跨租户视图仍用原来的有序索引。

4. **网关按 key 的租户路由。**
   - `APIKeyIdentity` 加上 `TenantID`，随 key 一起读出、一起缓存。按前缀找 key 是跨租户句柄的（b）类；找到之后按 key 的租户读它的账号，`store_credential_owner_reads` 从 6 降到 5，`apiKeyOwnerRefused` 不再经跨租户句柄。
   - 一把 key 只能用它的租户的部署：`scope.Allows` 之外再要求部署的租户等于 key 的。所以 key 的租户总等于它用到的部署的租户：受限 key 的范围在写入时核对（决策 1 的 `APIKeyDeployment`），不受限的 key 经路由表只看得到本租户的部署；用量行的租户因此没有两个来源要取舍。今天不受限的 key 不把身份放进请求（`proxy/key_scope.go` 的 `withKeyScope`，nil 表示全部）；第 2 步起每个请求都带租户：key 的租户，试验场是登录账号的租户，管理员开放的免 key 网关是默认租户。
   - 路由表的分组键改为（租户、服务名），仍从跨租户的 `RoutingDeployments`、`RoutingInstances`（`store/list_joins.go`）每个版本建一次快照，请求路径上只多比一个整数。`DeploymentsByServedName` 与 `DeploymentsServingName` 带上租户。`/v1/models` 只列 key 的租户的名字。别的租户的服务名对这把 key 来说不存在，答 `MODEL_NOT_FOUND`；`MODEL_ACCESS_DENIED` 只留给本租户内、key 范围之外的部署。
   - 用量的累加键（`rollup.UsageKey`）带上请求的租户。
   - 只有默认租户时，每把 key、每个部署都在租户 1，答案与今天相同。

5. **独立存储第 2 步不加列。** `ux.db`、`stats.db`、`logs.db`、`metrics.db` 的行，归属从部署、实例或 key 推出：部署的租户读 `deployments`，删掉的读 `deleted_deployments`；`ux.db` 的逐请求记录另有 key 与账号；`logs.db` 的实例日志按实例（实例行，实例删掉之后是记着这个 uuid 与部署的事件），`metrics.db` 按序列的 `deployment`、`instance` 标签。节点、卡与卡型的表（`gpu_hourly`、`gpu_capacity_*`、`sched_card_*`、`sched_reason_*`）、节点日志与节点、卡的序列是平台数据。
   - 按租户读时，租户句柄给出这个租户的部署 id（含删掉的）与 key id，类型由 store 定义、只有句柄能构造；这些存储里按租户回答的读方法只收这个类型，按 `deployment_id IN` 过滤，现有以 `deployment_id` 打头的索引服务它。它们不经 GORM，决策 5 的动态检查管不到，由类型兜底：手写的 id 列表到不了按租户的读方法。读整台安装的方法名以 `AcrossTenants` 结尾，列进跨租户句柄的清单。
   - 不加列的理由：这些库不在快照里，可以整体丢弃重建（ADR 0055 决策 5），给它们改表的成本换不来别的保障；快照恢复后 id 重发的风险由 ADR 0094 决策 7.4 第 3 步给它们写的 `tenancy` 标记处理。

6. **第 2 步新增的跨租户调用点与改到租户句柄的接口。** 下面这些必须看所有租户，属于（c）类，逐个按文件与函数写进 `scripts/arch-constraints.md`：
   - 网关路由表：`store/list_joins.go` 的 `RoutingDeployments`、`RoutingInstances`（`proxy/route_table.go`）；
   - 卡的占用与规划：`planning/cards.go`（`HeldGPUs`）、`planning/fleet_cards.go`（`FleetCards`、`FleetAllocations`，读 `store/fleet_ledger.go` 的 `LiveInstances` 与 `ListDeployments`），卡不分租户地被占用；
   - 调度：`store/deploy.go` 的 `InstancesForNode`（`planning`、`agentupgrade/drain.go`），以及 `controller/unit_launch.go` 的 `persistGeneration` 读部署、建实例的路径。`store/scheduling.go` 的 `WithSchedulingTx` 今天没有生产调用方，ADR 0103 给它一个（卡时写出，靠它的调度代数检查挡住过期的 leader，同一分钟不记两次）；它保留，`SchedulingTx` 上留下的 `InstancesForNode`、`InstancesForDeployment` 与 `GetDeployment` 是（c）类调用点，它写到的每张租户数据表都经该行所在租户的句柄写，跨租户句柄不插入；
   - controller 的观察与收敛：`store/observation.go` 的 `DeploymentsForObservation`、`RewriteObservations`，`store/deployment_settle.go` 的 `DeploymentSettleFacts`，以及 agent 上报更新实例行；
   - agent 升级：`agentupgrade/slots.go` 经 `store/deployments_on_nodes.go` 的 `DeploymentsOnNodes`；
   - 保留期与删除：`DeleteEventsBefore`（`store/event_retention.go`）、`RetainUsage`（`store/usage_stats.go`）、`UnfinishedBatches` 与 `DeleteBatchOutputsBefore`（`store/batches.go`）、`DeleteNoticeReadsExcept`（`store/notice_reads.go`）；平台数据删除时的引用检查：`store/node_delete.go`（`nodeReferences`、`DeleteNodeAndDeployments`）、`store/model_delete.go`（`modelReferences`、`DeleteModel`）；`Host.NodeFleetWork` 的每节点实例计数（`store/node_work.go`，可恢复实例要读的部署与实例在 `store/node_work_recovery.go` 的 `readRecoveryRows`）；
   - 基准测试的冲突检查（`api/benchmark_conflict.go`）读所有租户进行中的运行；与别的租户的运行冲突时，拒绝里不带那次运行的 id 与名字。

   平台流程写租户数据时（调度建实例、写调度事件），用读出的部署的租户打开租户句柄写，跨租户句柄仍不插入。计量的写出也照这条，没有例外：ADR 0103 把一次写出的行按租户分组，在同一个事务里经各租户的句柄写（句柄只是语句上的标记，不是另一个连接）；按天汇总（`RollupUsageDay`）同样按租户经句柄写。今天把整张租户数据表返回给任何登录用户的接口改到租户句柄上：部署列表（`api/deployments_list.go` 的 `listRows`）、基准测试列表（`api/benchmarks.go`）、试验场的模型（`api/playground.go`），以及实例、事件、批处理（`BatchCaller.All` 变为整个租户）与用量分析（`GET /api/v1/analytics/key-usage`）。接口取调用方的租户只经 `api` 包里一个从请求得出租户的函数；会话在第 3 步才带租户，在那之前它答默认租户，`store_default_tenant_uses` 不因第 2 步增加。网关与批处理已经有 key 的租户。

7. **平台目录照旧共享；第 2 步不改租户标记。**
   - 每个租户照今天这样读模型、镜像与模板。平台数据的写：非默认租户里只有平台管理员能写（ADR 0101 的角色上限），默认租户的成员保持今天的权限。租户能部署目录里的哪些条目由 ADR 0102 的资源范围决定，没有这张表时一切照旧。
   - 删除平台数据时的引用检查（`DeleteModel`、`DeleteNodeAndDeployments`）仍读所有租户（（c）类）。拒绝里只点名调用方租户的部署，别的租户的部署只给个数，参数 `other_tenants`；连同空闲部署一起删的选项，只有引用它的部署全在调用方的租户里、或调用方是平台管理员时才删，否则整个删除被拒绝。第 3 步之前所有部署都在默认租户里，行为不变。
   - 建部署会写平台目录：按模板建部署时，`deployment/templates.go` 与 `deployment/template_artifacts.go` 调 `UpsertModel`，登记模板的权重模型。登记它算 `deployments.create` 的一部分：这样建出的目录行是平台数据，所有租户共用；审计事件把它记作第二个对象（事件写到哪里见 [ADR 0104](0104-audit-events.md) 决策 2）。所以非默认租户只能经模板往目录里加条目，从不经 `models.create`。
   - 核心标记 `tenancy` 保持版本 1。早于第 1 步的发布已经被它拒绝；第 1 步的发布认识版本 1，能在第 2 步的数据上启动，但那时只有默认租户，读不到别的租户的数据，而它往重建过的表里插入时不写 `tenant_id`，被 `NOT NULL` 拒绝，失败看得见，不会写错，与 ADR 0094 决策 7.4 对第 1 步接受的情形相同。降级仍只走快照恢复。第 3 步建第一个非默认租户时提到版本 2。

## 扩展等级

现在的等级：L1。归属是一处定义：实体的归属注释、`scripts/check_architecture.sh` 里的封闭清单与 store 里的子表映射，由预算守住。目标等级：L1，不开放。

1. 已经是 L1 了吗？本 ADR 之后是：每个核心类型只在一份清单里，子表的父行只在一处映射里。
2. 变化来自外部吗？不。核心表归谁不因站点或发布者而不同，停在 L1。
3. 判断在热路径上吗？是：网关路由、调度与放置。所以按租户过滤只在核心的快照与句柄里，不交给扩展。
4. 会在 GPU 容器或宿主上执行代码、授予设备吗？不会。
5. 要真机验证吗？不要。
6. 对没有扩展的 server 有用、或至少行为不变吗？是：只有默认租户时，每个答案与今天相同。
7. 愿意承担契约成本吗？不新增契约。`Host.NodeFleet`、`NodeInventory`、`NodeFleetWork` 读的是平台事实，不变；扩展自己的表按部署 id 记行的，归属由扩展说明（ADR 0094 决策 9），可以照决策 2 从部署得出。

## 取舍

- **子表从父行得出，而不是每张表存列**：换来不重建最大的表、不存能推出的事实；代价是检查要认识父子关系，读子表的方法要先在租户内读出父行或拿着父行 id。
- **`Instance` 存列，而不是从部署得出**：它小、重建便宜，又是调度、网关和计数按租户与节点过滤的表；代价是一个复制的事实，由动态检查核对与部署相等，与 `user_identities.tenant_id` 相同。
- **模型归平台，而不是归租户**：换来同一份权重只下载一次、只占一个目录；代价是一个租户看得见目录里所有的模型，限定谁能部署哪些交给 ADR 0102 的资源范围。租户私有的模型要另算路径并重复下载，到有需要时再决定。
- **自定义模板暂归平台**：今天的模板保持全局唯一，不必改唯一键；代价是一个租户写的模板别的租户也看得见，在租户私有模板单独决定之前，非默认租户里只有平台管理员能写它。
- **部署存属主账号，而不是从别处推出**：账号的上限要有归属，而部署今天不记谁建的，推不出来；代价是一列和创建、克隆时的复制，旧部署没有属主，只归到租户。
- **独立存储不加列**：换来不迁移可以丢弃的库；代价是按租户读时带一组部署 id，按租户的统计读多一个 `IN` 列表。
- **终端会话归平台**：它是节点访问的审计，节点是平台数据；代价是租户管理员看不到自己成员开过的终端，而今天开终端本来就只有管理员能做。

## 实施状态

第 1 至 5 步与第 7 步已实施，第 6 步部分实施：还有几个读整台安装的方法没改名（见第 6 步一条）；第 5 步规模规则要求的 churn 对比还没跑。这两处与建第一个非默认租户之前还剩的其余几处，都在下面「建第一个非默认租户之前还剩的」一条里。

- 第 1 步：改归平台的 18 个类型写 `// Ownership: platform.`；8 个子表写 `// Ownership: tenant, from <父类型>.`，两个父行时 `APIKeyDeployment` 写 `from APIKey and Deployment`（两个外键，各到一个父表），`InstanceEvent` 写 `from Deployment or DeletedDeployment`（一个外键，父行在两张表之一）。`scripts/check_architecture.sh` 里 `store` 的清单分为 `ownership_tenant`（存租户的，14 个）、`ownership_tenant_child`（子表，8 个）与 `ownership_platform`（66 个）；`structcount -measure ownership` 认识子表的写法，并核对点名的父类型是本包里在 `ownership_tenant` 上的实体。`ClientRequestClaim` 与 `ErrClientRequestOperationMismatch` 已删除。
- 第 2 步：子表到父表的映射是 `store/entities_tenant.go` 的 `tenantChildTables`（子表、外键列与它可指向的父表；一个外键可以有几张父表，一个子表可以有两个外键），启动时核对父表都在 `tenantOwnedTables` 上；第 3 步各组把自己的子表加在上面。动态检查（`tenant_guard_child.go`，`tenantguard` 标签）对子表上的语句要求 `WHERE` 顶层、不在 OR 之下有外键列的 `= ?` 或 `IN ?`（也认结构体与 map 条件），或者带父表租户谓词、只选出父表 id 的子查询，或者 `JOIN <父表> ON <父表>.id = <子表>.<外键>` 加上 `<父表>.tenant_id = ?`；按 id 点名的父行由检查自己的语句读出，缺失或属于别的租户都拒绝。插入核对每一行每个外键的父行，改到外键的更新核对新的父行；子表上的原生 SQL 只在句柄方法用 `markParentIDs` 绑定了过滤子表的那一个条件（外键列的 `= ?` 或 `IN ?`，照语句里的写法）与这个条件可取的父行 id 时放行：语句里每一处读子表（`FROM`、`JOIN`、`UPDATE` 之后）的同一层 `WHERE` 顶层都以 AND 带着这个条件、旁边没有 OR，条件占位符上的参数都在绑定的 id 里，绑定的父行由检查读出核对；同一层 `WHERE` 只管它自己那一臂（到 `UNION`、`EXCEPT`、`INTERSECT` 为止），两处读子表不能共用一个 `WHERE`，绑定的条件不带别名，`WHERE` 顶层不能有 `BETWEEN` 或 `CASE`（它们的 AND 不连接两个条件）；关键字只在引号之外认，引号里的名字不算；`deployment_id = ? OR …`、取反的外键、`INSERT`、设置外键的 `UPDATE`、多条语句（`;`）与编号或具名的参数（`?2`、`$1`、`:x`、`@x`）都被拒绝（`tenant_guard_raw.go`）。`WHERE` 里与租户或父行谓词并列的条件，连同 GORM 原样写进去的参数（表达式、原生子查询、名字、切片的每个元素、具名表达式的 map 与结构体的值），都不能在顶层写出 OR、提前闭合括号、留下没闭合的引号或注释掉后面的条件；写进去的名字只能是普通的名字，检查读不懂的参数与子句一律拒绝（`tenant_guard_where.go`）。插入与更新写进去的值同样不能注释掉、结束或带走后面的 `WHERE`，写的列只能是普通的名字；冲突时更新的插入（`ON CONFLICT … DO UPDATE`）只在冲突目标含 `tenant_id`（子表：含每个外键列）时放行，冲突时只能把这些列设为插入行的值，`DO NOTHING` 照旧；租户数据表与子表上不许 `OR REPLACE`，`INSERT`、`UPDATE` 子句不许写到语句之外的表；租户句柄的更新不改行的租户，map 的键不分大小写地核对（`tenant_guard_writes.go`）。子表与租户数据表在语句的任何一处（选出的列、`FROM`、`GROUP BY`、`HAVING`、`ORDER BY`、`RETURNING`、插入与更新写进去的值）与任意深的子查询里出现都被找出。标记只收还没开始写语句的 db（store 的 db、事务或另一个标记），带标签的构建遇到别的 db 直接 panic，两种构建的行为因此相同。`markTenant`、`markAcrossTenants`、`markParentIDs` 在没有标签的构建里原样返回、不分配（`tenant_guard_off_test.go`，只在不带标签时运行）。静态的一层：`scripts/check_architecture.sh` 的 `tenant_handle_child_tables`、`tenant_handle_child_types` 与 `tenant_handle_child_helpers`，`structcount -measure tenantqueries -child` 只认子表辅助函数；第 3 步各组把子表、子表类型与子表辅助函数加在上面。检查与度量都只用测试里的夹具表验证（`tenant_guard_child_test.go` 的 `fixture_events`、`fixture_grants`，`scripts/structcount/testdata/tenantqueries/children.go`）。
- 第 3 步接入子表时，跨租户句柄在子表上的原生 SQL 不经 `markParentIDs`：它属于（c）类，按 `scripts/arch-constraints.md` 的清单放行，和跨租户句柄在租户数据表上的语句一样，不要求父行谓词。第一组定下的做法：动态检查对跨租户句柄的读放行，原生 SQL、join、子查询与表表达式都可以（它的调用点按函数列在清单上，由 `make check-architecture` 比对）；它的原生 SQL 只读与删：对租户数据表与子表的原生 `INSERT`、`REPLACE`、`UPDATE` 一律拒绝（表名前带 schema、写在任何引号里、紧跟在关键字之后都算），点名这些表的原生 SQL 里不许有注释（注释里的引号会让检查读错后面的语句）；它改这些表的行只经 GORM，检查拒绝改行的租户或父行的更新（设 `tenant_id`、子表的外键列，或子表所指父表的 `id` 及其别名 `rowid`、`_rowid_`、`oid`），也拒绝 GORM 的插入与写到别的表、`OR REPLACE` 的子句；文本度量不数落在清单上的函数里的行。所以 `DeleteEventsBefore` 的原生 `DELETE`（`deleteEventsOlderThan`）留在 `event_retention.go`，经跨租户句柄发出。
- 第 3 步的第一组（部署、`DeletedDeployment`、实例与它们的子表）：
  - 迁移 265 按实体重建 `deployments`、`deleted_deployments` 与 `instances`（`migration_deployment_tenants.go`）：`tenant_id` 为 `NOT NULL`、带 `CHECK (tenant_id > 0)`、没有默认值，`deployments.owner_account_id` 为 `NOT NULL`、没有默认值也没有 `CHECK`；旧行以 `tenant_id = 1`、属主 0 复制，`sqlite_sequence` 的高水位带过去，早先迁移以 SQL 建的索引在仍有的列上重建，实体已没有的列不带过去，所以升级来的库与新库的表定义完全相同。索引：`deployments (tenant_id)`、`(tenant_id, served_name)`、`(tenant_id, owner_account_id)`，`instances (tenant_id)`，`deleted_deployments` 当时不加（按 id 读）；第 6 步的 `DeploymentScope` 另按租户读它，实体后来点名了 `(tenant_id)` 索引，现在 265 照实体重建时就建它，此前跑过 265 的库由迁移 274 补上。历史迁移对这三个实体的 `AutoMigrate` 改为按冻结的形状（`migration_resource_shapes.go`）：基线、迁移 9、10、11、12、28、30、31、32、35、40、50、57、66、70、72（含 `migration_legacy_schema.go`）与 170。核心标记 `tenancy` 不变（决策 7）。测试：结果 schema、重复打开幂等、注入中途失败时表、行、序列与标记同一事务回滚、自增高水位，以及从 legacy 库与上面每个迁移之前的版本、迁移 265 之前升级之后三张表的定义与新库相同；按租户列出部署与实例、按账号计数、服务名是否被占用的 `EXPLAIN QUERY PLAN` 都走带租户的索引，没有全表排序或扫描。
  - 子表：`deployment_node_requirements`、`lifecycle_schedules`（父表 `deployments`）、`instance_events`（父行在 `deployments` 或 `deleted_deployments`）与 `instance_model_files`（父表 `instances`）登记在 `tenantChildTables`；五张表都在 `tenantOwnedTables` 与两层静态度量的清单上，`store_tenant_tables_outside_handles` 仍为 0。
  - 句柄：租户句柄的方法在 `tenant_store_deployments.go`（建部署、列出部署与实例、按 id 或 uuid 读）与 `tenant_store_timeline.go`（实例与部署的时间线，经 join 到父表或绑定父行 id 的原生 SQL）。其余语句都经跨租户句柄，作为（c）类逐个按文件与函数写进 `scripts/arch-constraints.md`：决策 6 的各类调用点之外，还有按 id 读写一个部署或实例、调用方是平台流程或已按 id 读出部署的 API 处理器的 `Store` 方法；按 id 读的处理器后来改到租户句柄（见下面「按 id 读」一条）。平台流程在部署下写行（建实例、写事件、写节点要求与计划、删除时记下 `deleted_deployments`）时用 `deploymentTenant` 读出部署的租户，经它的句柄写；实例从部署复制租户，动态检查核对两者相等。
  - 属主：建部署与克隆写出调用方的账号（`deployment.Caller`，`api/request_tenant.go` 的 `deploymentCaller`）；克隆成为 `deployment` 包的用例（`deployment/clone_deployment.go`），属主是调用方。动态检查拒绝属主为 0 或属于别的租户的账号的插入；新预算 `store_deployment_inserts_outside_use_cases`（0）数 `store` 里租户句柄建部署之外插入 `Deployment` 的语句，与生产代码里创建与克隆两个用例之外调用这个建部署方法的地方。`Store` 上不带租户的 `CreateDeployment*` 删除。
  - `servedNameFree` 只看本租户的部署，`SERVED_NAME_IN_USE` 只点名本租户的部署。
  - 两个删掉的事件写入方：`Store.AddInstanceEvent` 与 `SchedulingTx.RecordUnschedulable`。写入方带上部署的租户：`AddDeploymentEventCode` 改为同时收租户，`addEventTo` 经租户句柄写。
  - 接口：部署列表、实例列表、实例与部署的事件时间线与试验场的模型经租户句柄读；租户只经 `api` 包的 `requestTenant` 得出（调用方账号的租户，在会话带租户之前总是默认租户），`store_default_tenant_uses` 不变。列表快照（`deployment.Lists`）按租户各存一份，机群视图（仪表盘、卡的清单）与监控清单仍读所有租户。实例时间线只列有部署的事件：`deployment_id` 为 0 的历史行是平台事件（决策 2），不再出现在任何租户的时间线里。
  - 唯一键：`store_global_unique_account_keys` 的类型清单加上这三个存列的类型，`Instance.UUID` 豁免（随机生成）。
  - 建第一个非默认租户之前（ADR 0094 第 3 步）要做的三处已在后面各条里做完：按 id 读的 API 处理器（「按 id 读」），网关按（租户、服务名）路由（「网关」），占卡的拒绝只点名本租户的部署（「占卡」）。出让策略的 `idle_neighbours` 本来就只点名本租户的部署。
  - 测试：第二个租户的夹具上，别的租户的部署与实例列不出、按 id 与 uuid 读不到，时间线读不到，部署删掉之后仍在原租户；克隆的属主是调用方；服务名按租户各自空闲。
- 第 3 步的 API key 一组：
  - 迁移 270（`api_key_tenants`）按实体重建 `api_keys`：`tenant_id` 为 `NOT NULL`、带 `CHECK`、没有默认值，旧 key 归默认租户，自增高水位与以 SQL 建的索引带过去，加 `(tenant_id)`、`(tenant_id, user_id)`。基线按冻结形状 `apiKeyBeforeTenants` 建表。
  - `api_key_deployments` 是两个父表的子表（`api_key_id` 到 `api_keys`，`deployment_id` 到 `deployments`）。
  - 租户句柄（`tenant_store_apikeys.go`）建、列、改范围、绑定与吊销本租户的 key，授权只能点名 key 所在租户的部署；动态检查拒绝租户与属主不同的 key，以及默认租户之外没有属主的 key。
  - 网关按前缀找 key 是（b）类（`apiKeyByPrefix`），之后在 key 的租户里读属主，`store_credential_owner_reads` 从 6 降到 5；`APIKeyIdentity` 带 key 的租户。整台安装的 key 列表（监控的名字、首启提示、用量分析）是 `ListAPIKeysAcrossTenants`。
- 第 3 步的批处理一组：
  - 迁移 271（`batch_tenants`）重建 `batches` 与 `batch_files`，旧行归默认租户，原有索引保留，加两表的 `(tenant_id, created_at, id)` 与 `batches (tenant_id, user_id)`。迁移 187 与 215 改按冻结形状。`batch_metadata` 是 `batches` 的子表，外键是文本的批处理 id：动态检查的父键认文本 id（`tenantParentKey.text`）。
  - Batch API 与控制台经租户句柄（`tenant_store_batches.go`）建、列、读、删与取消；`/v1` 的批处理在 key 的租户里，控制台的在账号的租户里（`BatchCaller.Tenant`）；能发往的模型是本租户的（`DeploymentsServingName` 移到句柄），别的租户的服务名是 `model_not_found`。执行器跑所有租户的批处理，读与进度写是（c）类，结果文件经批处理所在租户的句柄写，请求在它的租户里发。
- 第 3 步的基准测试一组：
  - 迁移 272（`benchmark_tenants`）重建 `benchmark_runs`，旧运行归默认租户，带自增高水位，加 `(tenant_id)`、`(tenant_id, state)`、`(tenant_id, created_by)`。改按冻结形状的历史迁移是 41、42、53、58、215 与 263：决策 3 数的是 `migrations.go` 里对 `BenchmarkRun` 的 4 处 `AutoMigrate`，另两处在单独的迁移文件里。`benchmark_points` 是 `benchmark_runs` 的子表。
  - 评测接口经租户句柄（`tenant_store_benchmarks.go`）列、建、读、取消与删除，建运行时记下创建者，动态检查核对创建者与运行同一租户；仪表盘的评测计数只数本租户。准入循环、server 执行器、agent 上报、曲线与明细的写、保留期、优先级类引用与素材清单跨租户读运行，点经运行所在租户的句柄写，都列在清单上。
  - 冲突检查读所有租户未结束的运行（决策 6）。挡住它的是别的租户的运行时，`BENCHMARK_RUN_CONFLICT` 与 `BENCHMARK_SERVER_ACTIVE` 不带 `run_id`、`run_name`；排队运行的 `queue.blockers[]` 里这样的条目 `run_id` 为 0、`run_name` 为空，种类、个数与位置照常。
- 第 3 步的用量一组：
  - 迁移 273（`usage_tenants`）重建 `usage_hourly` 与 `usage_daily`，主键按决策 3（`tenant_id` 在 `hour_ms`、`day` 之后），旧行归默认租户，加 `(tenant_id, hour_ms)`、`(tenant_id, day)`，按 key 的索引不变；两表没有自增。迁移 170 改按冻结形状。
  - `rollup.UsageKey` 带请求的租户（`uxrecord.Request.TenantID`，只在内存）。`AddUsage` 按租户分组，在一个事务里经各租户的句柄写；`RollupUsageDay` 按租户经句柄汇总。从请求日志补历史时，日志不记租户，按部署（含删掉的）、再按 key 得出，都没有时是默认租户。
  - `GET /api/v1/analytics/key-usage` 经租户句柄只读调用方租户的 key 与用量。`/analytics/usage` 与卡时的 token 仍是整台安装的视图，方法改名 `…AcrossTenants`；保留期、行数、汇总时选租户与补历史时读租户是（c）类。
- 第 3 步的 `NoticeRead` 一组：`notice_reads` 不改表、没有迁移，登记为 `users` 的子表。租户句柄（`tenant_store_notices.go`）先在租户里读出账号，再读或记它的已读；通知铃的列表与标记已读用请求的租户。`DeleteNoticeReadsExcept` 是（c）类。至此实体注释点名的每个子表都在 `tenantChildTables` 上。
- 第 4 步：
  - 唯一键：`store_global_unique_account_keys` 的类型清单加上 `Batch`、`BatchFile`（`Batch.ID`、`BatchFile.ID` 豁免），连同前面各组加上的，覆盖决策 3 的 9 张表，计数仍为 0。
  - 删除模型与节点时的引用检查仍读所有租户，`store.DeploymentReference` 带部署的租户。`MODEL_IN_USE`、`NODE_IN_USE` 与 `SLURM_CLUSTER_NODES_IN_USE` 只点名调用方租户的部署，`count` 是点名的条数；别的租户的部署计在 `other_tenants`，没有时不出现。驱逐或删除模型文件（`DELETE /api/v1/models/{id}/nodes/{uuid}`、`DELETE /api/v1/models/{id}/storages/{storage_id}`）时的 `MODEL_IN_USE` 同样只在 `deployment_ids` 里列调用方租户的部署（`store.ModelFileReferencedError` 带每个部署的租户）。
  - 连同空闲部署一起删，由 `store.Deleter.MayDeleteWith` 决定：引用的部署全部空闲，并且全在调用方的租户里，或调用方是平台管理员；否则整个删除被拒绝。`DeleteModel`、`DeleteModels`、`DeleteNodeAndDeployments` 收调用方，在删除自己的事务里判断。调用方由 `api` 的 `requestDeleter` 得出。不能删别的租户的部署时 `deletable_with_deployments` 为 false；批量删除的条目以 `deleted_other_tenants` 计数连带删掉的别的租户的部署。平台自己的删除（`Store.DeleteNode`）以 `store.PlatformProcess` 删，从不连带删部署。
  - 非默认租户的夹具：每组的第二个租户测试（store 的句柄、动态检查与 api、网关、批处理、评测、用量与删除的接口）都在租户 2 上建行，断言另一个租户读不到、写不进。
- 按 id 读：按 id 或 uuid 读写一个部署或实例的 API 处理器（含基准测试目标的 `deployment_id`），先经租户句柄读出它，连同它的实例、节点要求与计划（句柄新增 `DeploymentRequirements`、`LifecycleSchedules`、`LifecycleSchedule`）；别的租户的部署或实例，回答与不存在的相同。之后按 id 的写仍经 `Store`，是已在调用方租户里读出部署的（c）类调用点。原来写之前不读的停止与存为模板，现在先读。部署表单预览编辑（`POST /api/v1/evaluate` 的 `deployment_id`）在调用方租户里读出被编辑的部署，别的租户的与不存在的回答相同：不按它存的启动配置预览，也不把它占的卡算作空出来。AI 助手的提问（`POST /api/v1/ai/ask`）点名的部署或实例，也先在提问者的租户里读出，再组装上下文；别的租户的回答与不存在的相同（`aiService.subjectInTenant`）。`Store.LifecycleSchedules`、`Store.LifecycleSchedule` 删除。节点的副本与驱逐、调度看板是平台视图，仍读所有租户。
- 第 5 步，网关：
  - 路由表按（租户、服务名）分组，仍从跨租户的路由读每个版本建一次。每个请求的调用方带租户（`uxrecord.Caller.TenantID`）：`/v1` 是 key 的租户，试验场是账号的，带 key 的批处理是 key 的，免 key 网关是默认租户。
  - 回退查询 `DeploymentsByServedName` 带租户，经句柄按服务名索引读。`/v1/models` 与 `/v1/key` 只列调用方的租户。别的租户的服务名答 `MODEL_NOT_FOUND`，`MODEL_ACCESS_DENIED` 只留给本租户内、key 范围之外的部署；试验场钉住的别的租户的实例答 `INSTANCE_NOT_FOUND`。
  - 只有默认租户时，`route_answers.golden` 与 `make api-docs` 不变。
- 占卡：卡由所有租户共用，占卡的拒绝与回答只点名本租户的部署，别的租户的计在 `other_tenants`，没有时不出现：
  - 部署表单的 `held_by_non_yielding`、`does_not_wait_for_yield`（`Input.Tenant` 传进 `LaunchHeld`）；部署表单的休眠建议（`POST /api/v1/evaluate` 的 `eviction`）只列本租户的实例，别的租户的既不列出，也不算进腾出的空间，因为调用方只能让自己租户的部署休眠；
  - controller 的 `waiting_for_yield` 与 `reserved_for_sleepers`（`LaunchYield`、`LaunchReserved` 带租户），以及钉住的卡被占时 `pinned_gpus_unavailable` 的 `holders`（按钉住的部署的租户分开）；
  - 唤醒让出时 `WAKE_YIELD_BLOCKED` 的 `occupants`，以及 `yielded`、`yielded_held`；被叫去睡的别的租户的占用者计在 `yielded_other_tenants`；
  - 不让出时放不下的 `WAKE_INSUFFICIENT_GPU_MEMORY` 与 `WAKE_GPU_HELD_OUTSIDE`：`occupants`、`sleepers` 与 `shortfalls[]`、`refused[]` 只点名本租户的部署，别的租户在卡上醒着或睡着的部署计在答案与每个 `shortfalls[]` 的 `other_tenants`（`refused[]` 条目的 `other_tenants` 只数醒着的）；别的租户的部署一律按部署 id 计数，名字只在租户内唯一；它们照样占着显存，所以 `held_by` 与 `can_yield` 仍把它们算在内（`planning.AdmitWake` 按被唤醒部署的租户分开占用者）；
  - 让位给别的租户的部署时（`YIELDED_FOR_WAKE`，驻留仲裁抢占时的 `AUTO_SLEEP` 与抢占休眠失败的 `SCHEDULE_ACTION_FAILED`），占用者所在租户的时间线去掉 `deployment` 与 `for_deployment`，带 `for_other_tenant`（`TenantStore.EventTargetsOfOtherTenants`），控制台对 `YIELDED_FOR_WAKE` 据它写「为别的租户的一个部署的唤醒让位」；另两个原因的句子照常，抢占的一方没有 id 时写「其他部署」，抢占休眠失败的句子本来不点名。存下的事件不变：驻留统计与调度记录照旧读它（默认租户的成员也能读调度记录，见下面「平台范围的视图」一条）。
  平台之外的进程不属于任何租户，照旧点名。占用者的租户取它的实例行，不多读。
- 第 6 步，独立存储：叶子包 `tenantscope` 定义部署（含删掉的）与 key 的 id 集合类型 `Deployments`、`Keys`，由租户句柄的 `DeploymentScope`、`KeyScope` 构造；独立存储不能引用 store，所以「只有句柄能构造」由新预算 `tenant_scopes_built_outside_store`（0）守住，它数 store 之外调这两个构造函数的地方。按 trace 或请求 id 查请求（`GET /api/v1/monitor/requests/lookup`）只答调用方租户的：它的部署的请求，以及选定部署之前就被拒绝、带着它的 key 的请求（默认租户另有不带 key 的）。读整台安装的改名 `…AcrossTenants`（statsdb 的 `Quality`、`GPUTime`，uxstore 的 `RequestsByDeployment`），列在清单上。uxstore 的 `Requests`、`Grid`、`Coverage`、`Latency` 与日志检索还没有改名，仍读整台安装，见「还剩」里整台安装的视图。迁移 274（`deleted_deployment_tenant_index`）给 `deleted_deployments` 加 `(tenant_id)` 索引：`DeploymentScope` 每次查请求都按租户读这张只增不减的表，有了索引只读本租户的行、不扫别的租户的，`EXPLAIN QUERY PLAN` 只走这个索引。274 以 SQL 写出这个索引，与 265 照实体建的相同，所以从 265 之前升级的库在 265 重建时已有它，274 在那里什么都不做；测试覆盖结果 schema、重新打开与没有标记时重跑都不改变什么、注入失败时索引与标记一起回滚，以及迁移之后 `DeploymentScope` 那条语句的查询计划。
- 平台范围的视图点名所有租户的部署与实例：卡（`GET /api/v1/gpus` 的占用者，`GET /api/v1/dgpus`）、仪表盘（`GET /api/v1/dashboard/summary` 的部署计数，`GET /api/v1/dashboard/attention` 里失败部署的名字）、指标（`GET /api/v1/metrics/query` 的 `deployment_name` 标签）、GPU 利用（`GET /api/v1/analytics/gpus` 的 `deployments`）、调度（`GET /api/v1/scheduling/history`，以及 `board`、`overview`、`timeline`、`activity`；调度记录读存下的事件，让位给别的租户时对方的名字也在里面）、节点的副本（`GET /api/v1/nodes/{uuid}/replicas`）与驱逐（`POST /api/v1/nodes/{uuid}/evict` 让所有租户在这个节点上的副本迁走，答案的 `evicted` 列出它们的 uuid；动作 `nodes.operate`）、存储（`GET /api/v1/storages` 与 `GET /api/v1/storages/{id}` 的 `deployment_ids`，`GET /api/v1/storages/{id}/model-files`）与监控的总览（`GET /api/v1/monitor/overview`）。这是 ADR 0101 定下的：按决策 1，它们的动作（`fleet.read`、`nodes.read`、`nodes.operate`、`storages.read`）是平台范围的，作用于平台数据，其中 `fleet.read` 的答案按节点与卡汇总，不能按租户过滤；按决策 3 的角色上限，默认租户的成员保有今天的全部权限，这些读也在内，非默认租户的账号回 403 `ACTION_NOT_ALLOWED`。站点要收窄默认租户的成员，按决策 5 写一行限制（`tenant_id` 1、`user_id` 0）。
- 事件流（`GET /api/v1/events`）不带动作，每个账号都能连上。账号事件（`account_state`）的 key 写着账号的租户，只发给这个租户的账号，别的租户的账号收不到它。别的事件不带租户，所以非默认租户的账号只在所有租户共用的目录（模型、镜像、推理模板）的事件上收到 key，其余事件（部署、实例、批处理、基准测试、API key，节点、存储、网络、设置等平台数据，以及流不认识的主题）去掉 key：控制台照旧知道它的哪些列表可能变了，不知道别的租户的哪一行变了，也拿不到 ADR 0101 的角色上限不给它看的平台数据。非默认租户收到的原因只留一个词（部署、实例、批处理、基准测试、API key 与模型文件的状态，节点的上下线与例行状态上报；只有小写字母、`_`、`-`、`:` 的短词，带数字、空格或大写字母的原因可能带着 id 或程序的文字，也去掉），节点删除带的 id、agent 的文字等其余原因去掉。默认租户的账号收不到别的租户的账号事件，其余事件原样收到；部署与实例的 key 与上一条的平台范围视图一致（`api.tenantStreamEvent`）。测试：第二个租户的流与默认租户的流各收到哪些事件、key 与原因。
- 建第一个非默认租户之前还剩的：
  - 这些接口仍是整台安装的视图：监控的分布与序列（`GET /api/v1/monitor/distributions`、`series`）与按部署的视图（`GET /api/v1/monitor/deployments/{id}` 及其 `requests`、`latency`、`signals`），AI 助手的实例诊断（`GET /api/v1/ai/instances/{uuid}/findings`）、以节点为对象的提问（`POST /api/v1/ai/ask` 的 `node_uuid`：上下文列出节点上所有租户的实例，也把 `nodes.read` 不给非默认租户看的节点事实交给它）与读部署的工具（AI 助手与 MCP，`POST /api/v1/mcp`；例如 `CompareWithHealthyReplica` 按 uuid 读所有租户的实例），以及 AI 助手把平台事实交给非默认租户的几处（不点名别的租户的部署，但绕过 `nodes.read`、`fleet.read` 的角色上限）：工具 `get_gpu_topology` 按 uuid 直接读任一节点，模型适配（`GET /api/v1/ai/models/{id}/fit` 与 `model.fit` 任务）按卡型给出全集群的卡数、不可用的卡与节点数，实例诊断的上下文带实例所在节点的概况，用量、质量与卡时分析（`GET /api/v1/analytics/usage`、`quality`、`gpu-time`，读 `…AcrossTenants`），以及实例日志的检索（`GET /api/v1/logs/search`、`context`、`histogram`，按调用方给的实例或部署过滤，不限租户）。要么改为按调用方租户读，要么只给平台管理员。
  - `DeploymentScope` 每次查请求都读出租户所有部署的 id，删掉的也在内，随租户的历史增长：要改为只核对 uxstore 查到的请求点名的部署。
  - 免 key、在选定部署之前就被拒绝的请求（例如非默认租户的账号在试验场里的请求）在请求日志里不记租户，查请求时算默认租户的，补用量时也落进默认租户。
  - 删除或修改平台数据时的这些拒绝仍点名所有租户的部署：删除推理模板与规格（`INFERENCE_TEMPLATE_DEPLOYMENT_REFERENCE`、`INFERENCE_SPEC_DEPLOYMENT_REFERENCE`），删除存储（`STORAGE_IN_USE` 的 `deployment_ids` 与 `instance_uuids`），改 Kubernetes 集群的节点选择（`KUBE_SELECTION_DROPS_INSTANCES` 的 `nodes[].deployments`，确认后的 `stopped_instances[].deployment`），以及改它的引擎端口范围时的警告 `KUBE_ENGINE_PORTS_OUTSIDE`（`instances[]` 的 `deployment`）。要像 `MODEL_IN_USE` 那样按调用方租户分开。
  - 非默认租户的控制台从事件流拿不到自己的行的 key：实例的时间线（`useInstanceEvents`）只在重新打开或流重连时更新，评测详情只靠未结束的运行的 10 秒定时刷新与流重连，结束的运行只在流重连时刷新。默认租户的账号反过来收到别的租户的批处理、基准测试与 API key 的 key，它们不在任何平台范围视图里；节点、存储等平台数据的 key 与部署、实例的 key，站点按决策 5 用限制行收窄了的成员也照样收到。都要等事件带上租户（发布方写出行的租户），流再只把调用方租户的 key、以及调用方能做的平台范围动作对应的 key 发给它。
  - 控制台还不显示 `other_tenants`、`deleted_other_tenants` 与 `yielded_other_tenants`。名字列表因此可能是空的：占卡者、休眠者或不让出者都是别的租户的时，`pinned_gpus_unavailable`、`waiting_for_yield`、`reserved_for_sleepers`、`does_not_wait_for_yield` 与 `held_by_non_yielding` 的句子里缺了名字，唤醒的拒绝 `WAKE_INSUFFICIENT_GPU_MEMORY`（「请先停止或休眠 …」，`held_by` 为 `sleepers` 时是休眠者的句子）与 `WAKE_YIELD_BLOCKED`（「无法让位：… 不能休眠」）也是。后两者的 `other_tenants` 把让出的与不让出的占卡者合在一起数，控制台分不出空的是哪个列表，要先在服务端分开计数。
  - 第 5 步规模规则要求的 churn 对比（`GPUWORKS_FLEET_NODES=200`，与改动前比 CPU 秒）还没跑：本地没跑，CI 的 `l2-fleet-redeploy-churn` 只按计划或手动在 1000 个节点上跑，不与改动前对比。
- 第 7 步：`CONTEXT.md` 的「租户数据」「平台数据」与「租户子表」已随第 1 步更新。

顺序：

1. 分类落到代码：改归平台的 18 个类型（含 `UsageRolledDay`、`UsageRollupState`）的注释改为 `// Ownership: platform.`，子表写 `// Ownership: tenant, from <父类型>.`；`scripts/check_architecture.sh` 分成三份清单，`store_entities_without_ownership` 保持 0；删除 `ClientRequestClaim`。同一改动给 `CLAUDE.md`「为租户留门」第（1）条与 ADR 0094 决策 9.1 补上子表的写法。不改 schema。
2. 子表与检查的框架，只用测试里的夹具表验证：子表到父表的映射（可以有两个父表）；动态检查认识父行 id 与到父表的子查询、join，并读出父行核对；`markTenant`、`markAcrossTenants` 在没有 `tenantguard` 标签时不做任何事。这一步不把真实的表加进 `store_tenant_tables_outside_handles` 或动态检查的清单：那时它们还没有列，也没有句柄方法，加进去检查就会失败。检查自己的测试：子表语句没有父行谓词被拒绝，点名别的租户的父行被拒绝，带父表租户谓词的子查询放行，原生 SQL 按绑定的 id 核对，两个父表的子表按各自的外键核对。
3. 逐组迁到租户：每组在一个能单独落地的提交里加列（或登记为子表）、改写历史迁移、加句柄方法、移走全部查询，并在同一个提交里把这些表加进 `store_tenant_tables_outside_handles`（0）与动态检查的清单、把跨租户调用点写进清单。顺序：部署、`DeletedDeployment`、实例与它们的子表（同时加 `owner_account_id`、克隆改为用例、`servedNameFree` 收进租户、删掉的两个事件写入方）；API key 与 `APIKeyDeployment`（`store_credential_owner_reads` 降到 5，随第 5 条的网关一起）；批处理与 `BatchMetadata`；基准测试与它的点；用量；`NoticeRead`。重建的表每组一个迁移，测试：结果 schema、重复打开幂等、注入中途失败时 schema 与标记同一事务回滚、自增高水位，以及从 legacy 库与改写过的各历史迁移之前的版本升级之后，表定义与新库完全相同；按租户列表与按账号计数的 `EXPLAIN QUERY PLAN` 没有全表排序。
4. 组与组之外的收尾：`store_global_unique_account_keys` 的类型清单随各组加上存列的表并登记豁免（名字不变，`scripts/arch-constraints.md` 里加一行说明它现在覆盖所有存列的租户数据表）；接口改到租户句柄；建部署与克隆写出调用方为属主，动态检查核对属主与部署同一租户、并拒绝属主为 0 的插入；删除模型与节点的拒绝带 `other_tenants`，跨租户的级联删除只给平台管理员，用第二个租户的夹具测试。测试套件按 ADR 0094 决策 5 至少有一部分跑在非默认租户的夹具上。
5. 网关：`APIKeyIdentity.TenantID`、（租户、服务名）的路由表与回退查询。测试：别的租户的 key 看不到、也打不到这个租户的服务名（`MODEL_NOT_FOUND`），`/v1/models` 只列本租户；只有默认租户时路由清单与 API 的黄金文件不变。按仓库的规模规则用 `GPUWORKS_FLEET_NODES=200` 跑 churn 用例，对比 server 的 CPU 时间。
6. 独立存储：只有句柄能构造的部署与 key 的 id 集合类型，按租户的读方法只收它；读整台安装的方法改名为 `…AcrossTenants` 并写进清单。
7. `CONTEXT.md` 的「租户数据」「平台数据」与新增的「租户子表」随第 1 步的改动一起更新。
