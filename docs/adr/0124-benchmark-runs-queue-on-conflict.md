# ADR 0124: 评测运行在资源冲突时可以排队：`queued` 状态、库内事务准入、准入与 server 发压执行只在 leader 的任期里运行

日期：2026-12-04 · 状态：已接受，已实施（GWKS-473；产品负责人 2026-12-04 采纳设计备忘中的全部建议）；细化 [ADR 0105](0105-held-actions.md) 决策 8，在 [ADR 0109](0109-member-serving-state.md) 决策 2 末段「后台工作者的归属」的归属表里新增一行

2026-12-04：经网关发压的排队运行在准入时检查创建时存下的网关凭据，失效时以 `BENCHMARK_CREDENTIAL_EXPIRED` 结束为失败，见文末 2026-12-04 修订；已实施。

## 背景

GWKS-473 的要求是「支持按资源冲突排队执行任务」：两个评测运行争用同一个发压位置、同一个部署或同一台节点时，后一个能等前一个结束再开始，而不是只能被拒绝或强行同时跑。

- **冲突今天只用于拒绝。** 冲突有四类：同一个发压位置（`load_origin`）、同一个部署（`deployment`）、同一台目标节点上的不同部署（`target_node`），以及本进程里正在执行的 server 发压（`server_active`）（`internal/server/api/benchmark_conflict.go`）。创建时有冲突就回 409 `BENCHMARK_RUN_CONFLICT` 或 `BENCHMARK_SERVER_ACTIVE`；请求带 `allow_conflict` 时照常创建，运行记下警告 `BENCHMARK_CONFLICT_OVERRIDDEN`。控制台在对话框里让用户确认后带 `allow_conflict` 重发。ADR 0105 决策 8 把 `allow_conflict` 定为同步的再次确认，不落库、不跨时间。
- **检查与创建不在一个事务里。** `benchmarkConflicts` 先读、`CreateBenchmarkRun` 后写，两个同时到达的创建都可能看到「没有冲突」。server 发压的进程内登记（`benchmarkExecutions`）只盖住本进程。冲突检查读历史的问题已经由 GWKS-718 解决：`store.ActiveBenchmarkRuns`（`store/benchmark_active.go`）只按状态索引读未结束的运行，目标节点批量查出，代价随未结束的运行数增长，不随历史增长。本 ADR 沿用它。
- **生命周期。** 状态是 `pending → running → done | failed | canceled`（`store/benchmark.go` 的 `validBenchmarkTransition`），`benchmark_runs.state` 有索引。agent 发压的运行经期望状态到达节点，期望状态只列 `pending` 与 `running`（`store/deploy.go`）；server 发压的运行由创建请求的处理函数起一个协程执行（`api/benchmarks.go`、`api/benchmark_execution.go`），登记在处理函数所在进程的内存里。
- **server 发压的执行不属于任何任期。** 控制面集群里业务请求都由 leader 回答（`app/member_forward.go`），所以执行协程起在创建时的 leader 上；但它不在 leader 的任期里，换主之后仍在旧 leader 上发压。新 leader 回答取消时在自己进程里找不到执行，把运行写成 `canceled` 并回成功，负载却还在跑。另外，`RecoverServerBenchmarkRuns` 把所有 `pending`、`running` 的 server 发压运行写成失败（`BENCHMARK_SERVER_RESTARTED`），它在每个成员启动时调用（`app/startup_state.go`），follower 重启也会把 leader 正在执行的运行写失败。这是从代码推出的，没有复现，与 GWKS-705 修过的批处理误判同类。
- **后台工作者的归属（GWKS-705，已在 master）。** 每个后台循环在 `businessWorkerPlan`（`app/business_workers.go`）里以 `leaderterm.Leader(name, run)` 或 `leaderterm.Every(name, reason, run)` 声明归属；只在 leader 上的工作者由 `leaderterm.RunTerm` 在一个领导任期里运行，任期结束时取消并等它们返回（最多排空期限 `termDrainLimitFor`：5 s 随存储档位放大，且不短于最后写入的期限加 2 s，`slow-storage` 上 7 s），之后才记下失去领导。每个任期从新状态开始：控制器的任期记忆由 `beginTerm` 清空，`TestEveryControllerFieldIsTermClassified` 要求每个字段归类；节点故障转移的任期状态由 `nodeFailover.lead()` 返回的 `end` 在任期结束时清掉（`controller/node_failover_term.go`）。有外部副作用的工作者在复制库里**先占后做**（条件更新，按 `RowsAffected` 判断是否占到）。

## 决策

1. **新状态 `queued`，在 `pending` 之前。**

   ```
   queued ──准入──> pending ──执行体开始──> running ──> done | failed | canceled
     │  └──准入时目标已不存在──> failed（BENCHMARK_TARGET_GONE）
     └──用户取消 / 等待超过上限──> canceled（用户取消 | BENCHMARK_QUEUE_EXPIRED）
   ```

   - `validBenchmarkTransition` 只新增 `queued → pending | failed | canceled`。`ApplyBenchmarkStatus` 不移动排队中的运行：还没有执行体见过它，给它的状态只能是过期的上报，被已有的转换检查丢弃。
   - 排队中的运行不会到达执行体：期望状态只列 `pending` 与 `running`，agent 与协议都不变；server 发压的执行体只认领 `pending`（决策 6）。
   - 排队中的运行算作未结束：删除前要先取消（`ErrBenchmarkActive`），与今天相同。
   - 与待批操作（ADR 0105）的关系：被持有的评测创建在批准之后才执行创建，这次创建再进入准入。先批准、后排队，两套机制互不嵌套。

2. **冲突策略 `conflict_policy`：`refuse` | `queue` | `start`；API 默认仍是 `refuse`（409），控制台默认排队。**
   - `refuse`：有冲突时回 409，码与参数与今天相同，另加参数 `queue_position`（如果排队，它会排第几位），对话框据此写「排队（第 n 位）」。
   - `queue`：没有冲突时直接进入 `pending`；有冲突时以 `queued` 创建，回 202。
   - `start`：照常创建为 `pending`，记 `BENCHMARK_CONFLICT_OVERRIDDEN`，与今天的 `allow_conflict` 相同。
   - `allow_conflict: true` 继续接受，等于 `start`；同时写了两者且含义不同时回 400 `BENCHMARK_CONFLICT_POLICY_AMBIGUOUS`。
   - 依赖 409 的脚本不受影响；只有明确写 `queue` 的调用方得到新行为。控制台的冲突对话框把「排队（第 n 位）」作为主操作，「仍然立即开始」（今天的强行开始，带测量失真的提示）作为次操作，另有取消。
   - 冲突策略本身不落库：运行处于 `queued`，或带 `BENCHMARK_CONFLICT_OVERRIDDEN`，已经说明了选的是哪一种。
   - **细化 ADR 0105 决策 8：** `allow_conflict`（即 `start`）仍是同步的再次确认，不落库；`queue` 是新的、跨时间的选择，它落成运行的状态，由决策 4 的准入循环兑现。

3. **准入规则：冲突的运行之间先来先到，v1 没有优先级。**
   - 规则是一个纯函数，放在新的叶子包 `internal/server/benchqueue`（不依赖 `store`，`store` 与执行体都调用它）：排队中的运行 R **可以准入**，当且仅当没有 `pending` 或 `running` 的运行与 R 冲突，**并且**没有 id 比 R 小的排队运行与 R 冲突。
   - 冲突的种类与含义不变（`load_origin`、`deployment`、`target_node`）。`server_active` 并入 `load_origin = server`：准入与创建都在库内事务里判断（决策 4），`pending` 已经算作占用，不再需要进程内登记来盖住「执行体还没写第一份状态」的窗口。对外的码不变：server 发压之间的冲突仍以 `BENCHMARK_SERVER_ACTIVE` 拒绝。
   - 先来后到用自增 id，已经落库，不新增列。等在前面的运行即使自己还被挡着，也挡住与它冲突的后来者，所以互相冲突的运行之间不会饿死；与谁都不冲突的运行立即开始，互不等待。
   - 计算是线性的：从未结束的运行建「发压位置 → 首个占用者」「部署 → 首个占用者」「节点 → 首个占用者」三张表，再按 id 顺序走排队的运行并扩展同样的表，每一轮是 O(未结束 + 排队)，不是两两比较。
   - 优先级、手工调整顺序不在 v1：它们需要新的持久化排位。

4. **准入只有两个入口，都是 `store` 里的一个写事务。**
   - **创建时。** `CreateBenchmarkRun(run, policy)` 在一个事务里按状态索引读 `queued`、`pending`、`running` 的运行（沿用 `ActiveBenchmarkRuns` 的读法，加上 `queued`），批量查出目标节点，套用决策 3 的规则，然后插入为 `pending`（可以准入，或 `start`）、`queued`（`queue`），或者不插入、返回冲突（`refuse`）。写事务是串行的，两个同时到达的创建不会都看到「没有冲突」，今天检查与创建之间的竞争就此关闭，不需要进程内的锁：单机上 store 只有一个写连接（`database_open.go` 的 `SetMaxOpenConns(1)`，`AIConfig` 的先读后写依据的也是这一点）；集群上写事务在 dqlite leader 上串行，而创建与准入都只在 leader 进程里发生。读完之后写入时遇到忙（busy）的事务整体重试，不作为错误返回给用户。直接以 `pending` 创建的运行，`admitted_at` 等于 `created_at`。
   - **准入循环。** 它只在 leader 上运行（决策 6），每一轮：
     1. 读 `queued`、`pending`、`running` 的运行，用规则算出这一轮可以准入的候选；
     2. 为每个候选重新检查目标，取目标快照（决策 5）；
     3. 一个写事务 `AdmitBenchmarkRuns`：把等待超过上限的排队运行写成 `canceled`；把目标已不存在的候选写成 `failed`；在事务里**重新读、重新套用规则**，对仍然可以准入的候选执行条件更新 `SET state='pending', admitted_at=?, target_snapshot=? … WHERE id=? AND state='queued'`，连同变化警告一起写入；第 2 步之后变得不可准入的候选留在 `queued`，快照丢弃；
     4. 提交后，每个被准入、过期或失败的运行各发一次 `benchmark` 变化；agent 发压的运行对其发压节点调用一次 `NodeSync.SyncNode`，由已有的期望状态路径完成下发；server 发压的运行由执行体认领（决策 6）。
   - 唤醒：总线上的 `benchmark` 变化（运行结束、取消、新的排队）、`instance` 的移动或删除（目标节点会变），合并成每 500 ms 至多一轮；另有 30 s 的定时轮，只为过期。没有排队运行时（一次按状态索引的计数）这一轮直接跳过，所以 3000 个实例的 churn 在队列为空时不引起任何准入读。
   - 因为更新带条件，换主重叠时两个循环同时运行也不会把同一个运行准入两次（「先占后做」）。

5. **准入时重新检查目标、重新取快照，快照变了给警告。**
   - 部署已删除、`instance_uuid` 指的实例已不存在、或发压节点已删除：运行写成 `failed`，码 `BENCHMARK_TARGET_GONE`，参数 `{what, id}`（`what` 为 `deployment` / `instance` / `node`）。
   - 部署的 leader 实例换了节点：先按当前位置重新解析目标节点，再套用规则，不会把运行准入到一台正被别的运行测量的节点上。
   - 发压节点只是离线：不算失败。运行照常准入为 `pending`，与今天一样等节点回来。
   - 准入时取的目标快照替换创建时的快照，写在已有的 `target_snapshot` 里，记录的是运行真正测量的对象。镜像摘要、启动参数或副本集与创建时的快照不同时，运行记警告 `BENCHMARK_TARGET_CHANGED_WHILE_QUEUED`（写在已有的 `warnings` 列表里）。创建时解析的分词器与数据集属于计划，准入时不变。
   - 快照代码从 `api` 的 `benchmarkTargetSnapshot` 移到执行体所在的包（决策 6），创建与准入用同一份。

6. **准入循环与 server 发压执行体移出 `api`，只在 leader 的任期里运行；状态归它们自己的任期，任期结束时整体丢弃。**
   - **所有者。** 新包 `internal/server/benchexec` 拥有：准入循环、server 发压执行体（从 `api/benchmark_execution.go` 与 `api/benchmarks.go` 里的协程移来）、目标快照（从 `api/benchmark_snapshot.go` 移来）。`api` 只做解码、调用 `store` 与 `benchexec` 的窄接口、按 `Kind` 映射 HTTP 状态；`app` 只做装配：构造 `benchexec` 并在 `businessWorkerPlan` 里登记一行，不往 `Run` 里加协程。
   - **归属。** 在 ADR 0109 决策 2 末段的归属表里新增一行（随本 ADR 写进 0109，标为待实施）：`benchmarks`（评测准入与 server 发压执行）只在 leader 上；follower 上原来的问题是：执行协程不属于任期，换主后仍在旧 leader 上发压，新 leader 取消不到；`RecoverServerBenchmarkRuns` 在每个成员启动时运行，follower 重启会把 leader 正在执行的运行写失败。登记为 `leaderterm.Leader("benchmarks", exec.RunTerm)`，`TestBusinessWorkerPlacements` 逐项断言它。
   - **任期状态。** 本 ADR 的内存状态只有两样：本任期里正在执行的 server 发压运行（运行 id → 取消函数与完成信号），与准入循环的合并唤醒。它们是 `RunTerm` 每次调用时新建的局部值，不是 `benchexec` 长期对象上的字段，也不在 `Controller` 上，所以 `TestEveryControllerFieldIsTermClassified` 不受影响、不需要 `beginTerm` 式的清空：任期开始时从空开始，`RunTerm` 返回时随之丢弃。取消请求要找本任期的执行，经 `benchexec` 上一个受锁保护的「当前任期」指针，`RunTerm` 开始时设置、返回前清空；指针为空表示本成员此刻没有任期，也就没有执行。
   - **任期开始。** 依次：(1) 把所有 `running` 的 server 发压运行写成 `failed`，码 `BENCHMARK_SERVER_RESTARTED`：任期刚开始，本任期还没有执行任何运行，`running` 的都是上一任期（本进程上一次或别的成员）留下的；同时把 `state = 'pending' AND admitted_at IS NULL` 的 server 发压运行同样写失败：这些是升级前的二进制留下的行，那时处理函数一创建行就起执行协程，行要等第一份状态才变成 `running`，在那之前探测、数据集与分词器加载、预热可能已经发出负载，所以按今天的规则处理（本 ADR 之后写下的 `pending` 行都带 `admitted_at`，见决策 4、8）；(2) 执行体认领 `pending` 的 server 发压运行并开始执行；(3) 准入循环跑第一轮。带 `admitted_at` 的 `pending` server 发压运行不写失败：在本 ADR 里它表示「已准入、还没有执行体开始」，没有负载发出过，由新任期执行是安全的；这也避开了「成员成为 leader 之后、任期开始之前」创建的运行被误判。单机的整个 `Run` 是一个任期，所以单机上的行为与今天的启动恢复相同，只是本 ADR 之后写下的 `pending` 运行改为被执行而不是被写失败。`RecoverServerBenchmarkRuns` 不再在每个成员启动时调用。
   - **先占后做。** 执行体开始一个运行之前，用条件更新 `pending → running`（同时写 `started_at`，`WHERE id=? AND state='pending'`）占住它，`RowsAffected` 为 1 才发压。换主重叠时旧任期与新任期不会同时执行同一个运行；新任期第 (1) 步写失败的运行，旧任期之后的状态写入被终态守卫拒绝。旧任期还可能在重叠期间占住一个 `pending` 运行，之后随旧任期结束而停下，没有人再写它的结局；所以任期开始后过了重叠窗口（`leaderTermOverlap`：随档位放大的 `leaderFreshness` 加排空期限 `termDrainLimitFor`），执行体再做一次第 (1) 步，只针对本任期没有在执行的 `running` 运行。
   - **执行体的每次写入都在任期的 context 下。** 认领、状态、样本、警告与明细引用的写入都用任期的 context（`db.WithContext(termCtx)`），认领之前先检查 `ctx.Err()`，执行的 context 派生自任期的 context。ADR 0109 里卡住超过排空上限的工作者照样记下失去，协程却可能还活着，dqlite 的非 leader 成员也照样能写库（写入转给 leader）；任期的 context 在失去领导时就已取消，所以被放弃的旧执行体之后既占不到运行，也写不进任何东西。旧任期的认领只可能发生在它的 context 结束之前，也就是重叠窗口之内，重叠窗口之后的那一次扫描因此足够，不需要定期重扫。
   - **任期结束。** `RunTerm` 的 context 被取消时，每个执行的 context 随之取消（执行的 context 派生自任期的 context），负载停止；`RunTerm` 等全部执行返回后才返回，落在排空期限（`termDrainLimitFor`）之内。执行用 `context.Cause` 区分「任期结束」与「用户取消」：任期结束时不写 `canceled`，也不写失败（被隔离的旧 leader 可能写不进），由下一个任期的第 (1) 步统一写 `BENCHMARK_SERVER_RESTARTED`。执行在任期结束时已经采到的点位与样本照常保留。重叠期间旧任期在新任期第 (1) 步之后写下的样本与警告（不受状态守卫约束，至多一个重叠窗口）同样保留：它们是真实发生的负载的测量，时间晚于运行的 `ended_at`，与 ADR 0110 记下的迟到样本同类；报告按样本时间画出，运行的结论仍是 `failed` + `BENCHMARK_SERVER_RESTARTED`，不把它当作完整的测量。
   - **取消。** `CancelBenchmarkRun` 接受 `queued`：排队中的运行立即变为 `canceled`，不需要 RPC，也不需要停执行体，回 200。server 发压运行的取消先写 `canceled`，再请本成员当前任期停止这个执行并等待（上限与今天的 `benchmarkCancelTimeout` 相同，超时仍报未确认）。执行体也订阅 `benchmark` 变化，看到自己正在执行的运行变为 `canceled` 时停止。执行从不越过任期，所以「leader 上找不到执行」意味着本成员没有在发压；换主重叠期间旧 leader 的执行至多再跑重叠窗口 `leaderTermOverlap`（随档位放大的 `leaderFreshness` 加排空期限 `termDrainLimitFor`）。agent 发压运行的取消不变。
   - **评测产物在成员本地。** server 发压的明细写在执行它的成员的 `BenchmarkArtifactDir` 里。执行移到任期里之后仍然只写在当时的 leader 上；产物在成员之间如何可得归 [ADR 0120](0120-member-local-data-in-a-cluster.md) 与 [ADR 0095](0095-material-references-bind-through-publication.md) 第 2 步，本 ADR 不改变它。

7. **最长等待：站点设置，默认 24 h。**
   - 设置键 `benchmark_queue`，值是一个具名类型 `store.BenchmarkQueuePolicy{MaxWaitSeconds}` 的整体 JSON，与其他策略设置相同；取值 60 s 到 7 天，默认 86400。
   - 过期按 leader 的时钟对照 `created_at` 判断：`created_at + max_wait <= now` 的排队运行在准入循环的事务里写成 `canceled`，码 `BENCHMARK_QUEUE_EXPIRED`，参数 `waited_s`。
   - 不重试：过期或失败的排队运行不重新排队。控制台对任何结束的运行都提供「再跑一次」，用同一份计划新建运行。
   - 设置改小之后，已经排队的运行按新值判断；改动只影响尚未准入的运行。

8. **唯一新增的持久化事实：`benchmark_runs.admitted_at`（可空时间，观测值）。**
   - 由准入事务写入，时钟是 leader 的。`started_at` 代替不了它：`started_at` 是执行体开始的时刻，对 agent 发压的运行还包含节点拿到期望状态、加载数据集与分词器的时间；[评测信息与报告规范](../dev/benchmark-reporting-standard.md)「时序、吞吐与统计解释」要求排队与处理时间分开。
   - 排队等待 = `admitted_at − created_at`，下发延迟 = `started_at − admitted_at`，都是推导值、不落库；`admitted_at` 为空（迁移前的运行，或从未准入）时等待是**未知**，不是 0。立即准入的运行等待为 0 s，这是观测到的 0，不是假设。
   - 不记的：冲突策略（状态与警告已经说明）；它曾等在谁后面（只在排队期间由 server 推导、随 DTO 下发；准入之后，放行它的运行可以从它们的 `ended_at` 读出，记录阻塞集合是报告判断测量不需要的事实）。
   - 测量窗口不变：吞吐与墙钟窗口从第一个点位的开始算，从不从 `created_at` 算。报告的时序部分在测量窗口旁写「排队 X（观测，server 准入时钟）」并标明来源。集群上 `created_at` 与 `admitted_at` 可能来自不同成员的时钟，报告写明两者的来源，与 ADR 0110 对曲线样本记下的说明相同。
   - 迁移：加 `benchmark_runs.admitted_at`，表结构与版本标记同一事务，带幂等与中途失败注入的测试。已有行保持为空，读作未知，不回填：没有真实的值可填。如果 `EXPLAIN QUERY PLAN` 显示 `state IN (…)` 加 id 排序用了临时 B 树，同一迁移加 `(state, id)` 复合索引。

9. **API、DTO 与控制台：数都由 server 算好下发，前端不判断。**
   - `POST /api/v1/benchmarks`：新增 `conflict_policy`（决策 2）。`queue` 回 202，`state: "queued"`。
   - 评测 DTO：`state` 可以是 `queued`；`queue: {position, blockers: [{run_id, run_name, kind}], expires_at}` 只在排队时出现；`admitted_at`；`queue_wait_ms`，未知时为 null；`can_cancel`、`can_delete`。位置与阻塞者在每次列表请求里从同一小组运行（`queued`、`pending`、`running`）算一次，不逐行查历史。
   - `POST /api/v1/benchmarks/{id}/cancel`：排队中的运行立即变为 `canceled`，回 200，不走未确认停止的路径。
   - `GET /api/v1/benchmarks/meta`：新增 `queue_max_wait_s` 与冲突种类字典，向导的文字以 server 下发的为准。
   - 新增的码，同一改动补 en/zh 文案：错误 `BENCHMARK_QUEUE_EXPIRED`、`BENCHMARK_TARGET_GONE`、`BENCHMARK_CONFLICT_POLICY_AMBIGUOUS`，警告 `BENCHMARK_TARGET_CHANGED_WHILE_QUEUED`。`BENCHMARK_SERVER_RESTARTED` 的文案改为同时涵盖换主（「执行这个运行的 server 停止了：重启或换主」），码不变。
   - 仪表盘分别显示排队与运行中的数量，两者都由 server 计算（`CountActiveBenchmarkRuns` 只数 `pending`、`running`，另数 `queued`）。
   - 控制台：列表显示「排队中 · 第 n 位 · 等待 <运行名>」；详情的时间线显示排队 → 准入 → 开始 → 结束与观测到的等待；报告的环境部分写排队等待与来源。

## 不采用的方案

- **只在 `store` 里排队，每个成员都跑准入循环，server 发压执行留在 `api`。** 改动小，但循环准入的 server 发压运行没有 HTTP 处理函数来启动它，每个成员都得扫描未开始的 `pending` 运行并以条件更新认领；执行仍分散在各成员上，取消仍然找不到执行。这是把队列建在 GWKS-705 要关掉的问题上。
- **不在 server 上排队，由控制台重试。** 关掉浏览器运行就没了，别的用户看不到队列，报告里也没有记录。
- **API 默认排队。** 符合工单字面，但今天的 409 会变成 202 `queued`，依赖 409 的脚本行为改变。由产品负责人定为保留 409、控制台默认排队。
- **在创建时取快照、准入时不再取。** 记录的就不是运行真正测量的对象；排队几小时里部署可能已经升级。
- **用 `started_at` 推导排队等待，不加 `admitted_at`。** 会把节点拿到期望状态、加载数据集与分词器的时间算进排队，违反报告规范对排队与处理时间分开的要求。

## 取舍

- **冲突的运行之间先来先到，不做优先级。** 简单、可解释、不饿死；代价是急用的运行要等，用户可以选「仍然立即开始」（带失真提示）或取消前面的运行。
- **一个站点级的最长等待，不按运行设置。** 不新增列；代价是不能给单个运行更长的等待。
- **`pending` 的 server 发压运行在新任期里被执行，而不是像今天一样在启动时写失败。** 依据是在本 ADR 里带 `admitted_at` 的 `pending` 表示还没有发出负载（升级前留下的、没有 `admitted_at` 的行仍按今天的规则写失败）；代价是一个在换主前一刻准入的运行可能由新 leader 晚几秒开始，它的快照取自准入时。
- **任期结束时执行体不写最后一次状态，由下一任期统一写失败。** 被隔离的旧 leader 写不进复制库，把写失败交给新任期的开始，避免每个执行都要一个 `termFinalWriteFor` 期限；代价是从旧任期结束到新任期开始之间，运行在库里仍显示 `running`。
- **准入分两步（事务外取快照、事务内重新判断）。** 快照要读部署与实例、可能较慢，不放进写事务；事务内重新套用规则保证结果正确，第 2 步之后变了的候选只是留到下一轮。

## 后果

- 冲突从「只能拒绝或强行开始」变成三种选择，API 的默认行为不变。
- 检查与创建之间的竞争、server 发压执行越过任期、取消找不到执行、follower 重启误判，四个问题随这次改动一起关闭。
- 新增：一个状态、一个可空列、一个设置、一个只在 leader 上的工作者、四个码；`BENCHMARK_SERVER_RESTARTED` 文案调整。
- `api` 减少约 400 行（冲突、执行、快照），`benchexec` 新增，`app` 只多一行登记。
- 依赖方向：`benchqueue` 是叶子包；`store` 与 `benchexec` 依赖它；`api` 依赖 `benchexec` 的窄接口；`benchexec` 不依赖 `api`。

## 验证

- `benchqueue` 规则的纯表格测试：冲突运行之间先来先到、互不冲突的运行并行、等在前面但自己被挡着的运行仍挡住后来者、leader 实例换节点后按新节点判断。
- `store`：并发创建的测试证明不会两个都以 `pending` 进入，在单机 SQLite 与 dqlite（真实辅助程序）两种存储上都跑；两个准入循环对同一个库各跑一轮，每个运行只被准入一次；状态转换表含 `queued`；迁移的结构、标记、幂等与中途失败回滚。
- 准入事务：过期写 `canceled` + `BENCHMARK_QUEUE_EXPIRED`；目标不存在写 `failed` + `BENCHMARK_TARGET_GONE`；快照变化记警告；事务外候选在事务内变得不可准入时留在 `queued`。
- 任期：经生产的 `RunTerm` 驱动，任期结束时每个 server 发压执行都已返回、运行仍为 `running`、没有写 `canceled`；下一个任期开始时把它写成 `BENCHMARK_SERVER_RESTARTED`，认领并执行 `pending` 的运行；旧任期在新任期开始之后占住的运行在重叠窗口之后被写成 `BENCHMARK_SERVER_RESTARTED`，本任期正在执行的运行不受这次检查影响；任期的 context 结束之后，执行体的认领与写入都不成功；迁移前留下的 `pending` server 运行（`admitted_at` 为空）在升级后的第一个任期里被写成 `BENCHMARK_SERVER_RESTARTED`，不被执行；follower 不启动 `benchmarks`，follower 重启不改任何运行的状态（先在 master 上失败）。
- 取消：排队运行立即 `canceled`；本任期的 server 发压运行被停止并等到返回；当前没有任期的成员上取消不等待。
- API：`conflict_policy` 三种取值与 `allow_conflict` 映射、二者矛盾的 400、`refuse` 的 409 带 `queue_position`、`queue` 的 202，用字面 wire JSON 与 round-trip 检查 DTO 的 `queue`、`admitted_at`、`queue_wait_ms`（未知为 null）。
- 规模：新增一条进程级 fleet 用例，200 个节点上 1000 个排队的 agent 发压运行随运行结束逐步排空，断言准入各轮的 server CPU 秒数，且没有一轮读 `benchmark_runs` 中 `queued`、`pending`、`running` 以外的行；另覆盖队列为空时的实例 churn，断言准入循环不做准入读。
- 控制台：RTL 覆盖冲突对话框的三个操作、列表的排队文案、详情时间线的排队与准入，以及加载、空、错误状态。

## 实施

1. 本 ADR 合入。
2. 一个 PR，在 GWKS-291 第 2b 部分合入之后（2b 在 `api/benchmark_snapshot.go` 里加了 `container_limits`，快照搬到 `benchexec` 时一起带走）：`benchqueue`、`store`（状态、事务准入、迁移、设置）、`benchexec`（准入循环、执行体、快照，从 `api` 移来）、`businessWorkerPlan` 里的一行、API 与码；把 ADR 0109 归属表里 `benchmarks` 一行的「待实施」改为已实施。
3. 一个 PR：控制台（对话框、列表、详情、仪表盘）与报告的时序部分。

## 修订（2026-12-04）：准入时检查经网关发压的运行存下的凭据

GWKS-473 实现评审时发现：经网关发压的运行（托管实例、发压点为 server）在创建时存下一份网关凭据，执行体拿它经本机回环调用 `/api/v1/playground/v1`。这份凭据是创建请求自己的登录态：请求带了平台令牌就存这个令牌；否则存一个按请求的登录身份新签的会话令牌，它带登录会话的 id，有效期是签名令牌的有效期（`auth.NewTokenSigner`，默认 24 h）。排队之前，运行创建后立即执行，凭据总是新的；排队之后，运行可以等到最长等待（默认 24 h，最多 7 天，决策 7）才准入，到那时会话令牌可能已过期、登录会话可能已结束，平台令牌可能已过期或被删除，账号可能已被停用或锁定（[ADR 0100](0100-account-and-tenant-states.md)）。网关对每个请求都拒绝，运行以请求全部失败告终（例如预热请求全部失败），结论里看不出原因和该做什么。外部端点的运行存的是用户自己端点的 key，平台无从判断它是否有效；agent 直连实例的运行不带凭据。两者都不受本修订影响。

1. **准入时检查凭据，判断就是网关的鉴权。** 决策 5 的重新检查对经网关发压的候选再做一步：目标仍在时，问网关的鉴权这份凭据此刻会不会被接受。判断不在 `benchexec` 里另写一份：`benchexec` 在自己的 `Deps` 里声明一个窄接口 `GatewayCredential func(bearer string) error`，由 `app` 在装配时接到 `api` 的 `GatewayCredentialCheck` 上，后者对只带这份凭据的请求调用网关路由同样经过的 `authenticateIdentity`（会话令牌：签名与过期、登录会话存在且未过期、会话的账号就是令牌的账号、账号状态；平台令牌：令牌存在且未过期、账号状态）。依赖方向不变：`benchexec` 不依赖 `api`，`app` 两者都依赖；网关的鉴权以后有变化，准入的判断随之变化。
2. **「拒绝」与「无法检查」用两种 error 区分。** 接口返回 `nil` 表示网关会接受；返回 `*benchexec.CredentialRefused{Reason}` 表示网关会拒绝，`Reason` 是下面的原因之一；返回其他任何 error 表示此刻无法检查（例如读会话或令牌时库返回错误）。`api` 只把鉴权的明确答复翻成 `CredentialRefused`：`auth.ErrExpiredToken`、`auth.ErrInvalidToken`、`store.ErrNotFound`（会话不在了）、`store.ErrUserDisabled` 与平台令牌账号停用、`store.ErrAccountLocked`、平台令牌无效（`store.ErrInvalidPlatformToken` 经鉴权翻成的 `auth.ErrInvalidToken`）；其余原样返回，算作无法检查。
3. **拒绝就结束为失败，带原因。** 被拒绝的候选在准入事务里写成 `failed`，码 `BENCHMARK_CREDENTIAL_EXPIRED`，参数 `reason`，与目标已不存在（`BENCHMARK_TARGET_GONE`）走同一条路径：条件是仍为 `queued`，提交后发一次 `benchmark` 变化，不准入、不发出任何请求。决策 1 的状态图因此多一条 `queued ──准入时凭据被拒绝──> failed（BENCHMARK_CREDENTIAL_EXPIRED）`，状态转换表不变（`queued → failed` 已允许）。`reason` 是一个封闭集合，与鉴权的答复一一对应：

   | `reason` | 鉴权的答复 | 用户该做什么 |
   |---|---|---|
   | `token_expired` | 会话令牌过了签名有效期 | 重新登录后再跑一次 |
   | `token_invalid` | 会话令牌的签名或内容不再能校验（例如服务端密钥已更换） | 重新登录后再跑一次 |
   | `session_ended` | 令牌所带的登录会话已不存在：已退出登录、空闲或绝对超时，或账号被停用、锁定时会话被一并删除（所以会话令牌的运行在这两种情况下读到的是这个原因） | 重新登录后再跑一次；登录不了时请管理员启用或解锁账号 |
   | `platform_token_invalid` | 平台令牌已过期或已被删除（鉴权不区分两者） | 换一个有效的平台令牌后再跑一次 |
   | `account_disabled` | 账号已停用 | 请管理员启用账号后再跑一次 |
   | `account_locked` | 账号已锁定 | 账号解锁后再跑一次 |

   账号锁定立即判失败，不等锁到期自动解除：锁可能很久才解，也可能不会自动解，运行留在队列里只会拖到过期，用户却看不到原因。
4. **查不了不算拒绝。** 无法检查时这一轮不判断，候选留在 `queued`，下一轮再查，与重新检查目标时读库出错相同；一直查不了的运行最终按最长等待过期（`BENCHMARK_QUEUE_EXPIRED`）。不因为一次读失败把用户的运行写成失败。
5. **只检查身份，不重复检查权限。** 准入只问凭据还能不能证明这个身份，有意不重复检查网关路由的授权（`playground.use`，成员级）：创建时已经检查过，角色变化之后运行能否继续属于执行本身，与运行执行期间凭据过期一样，本修订不改变。
6. **只在准入时检查。** 直接以 `pending` 创建的运行（没有冲突，或 `start`）用的是刚通过鉴权的凭据，不检查；准入之后到执行体认领之间的时间很短，不再检查。
7. **码与文案。** 新增错误码 `BENCHMARK_CREDENTIAL_EXPIRED`，同一改动补 en/zh 文案：每个 `reason` 一条，写明上表的下一步；英文 fallback 由 server 按 `reason` 生成。控制台按码与 `reason` 显示，「再跑一次」照常可用。
8. **不新增持久化事实。** 检查读已有的会话、平台令牌与账号，凭据仍是创建时存下的那一份；`reason` 写在失败的进度记录里，与其他码的参数相同。

不采用：准入时为运行签发一份专用凭据（不依赖用户的登录态，排队多久都能执行）。它要决定运行以谁的身份、带哪些权限调用网关，凭据存多久、怎样撤销，以及用户被停用或权限变化之后运行还能不能执行，这些需要单独的 ADR，另开单跟进。本修订先让失效的凭据得到明确的结局和可以照做的提示。

后果：
- 排队运行的结局多一种（`failed` + `BENCHMARK_CREDENTIAL_EXPIRED`），新增的码从四个变为五个。
- 用登录会话（而不是平台令牌）创建的经网关发压的运行，存下的签名令牌 24 h 后过期，与登录会话是否续期无关。所以站点把 `max_wait_s` 设得超过 24 h 时，这类运行只要排队超过 24 h 就会以 `token_expired` 失败；需要排得更久的，用平台令牌创建。
- 用户退出登录后，用这次登录创建、仍在排队的经网关发压运行全部在准入时以 `session_ended` 失败。
- 准入的每个经网关发压的候选多一次按主键的会话或令牌读取，只在有候选时发生，队列为空时仍不做任何准入读。

验证：会话令牌过期、签名不对、会话已退出或超时、平台令牌过期或被删除、账号停用、账号锁定，各自让排队的经网关发压运行在准入时变为 `failed` + `BENCHMARK_CREDENTIAL_EXPIRED` 并带对应的 `reason`，没有请求到达端点；每种情况下检查的答复与网关路由对同一凭据的答复一致；凭据仍有效时照常准入；读凭据出错时运行留在 `queued`；外部端点与 agent 直连的运行、直接以 `pending` 创建的运行都不检查；DTO 的 `failure` 用字面 wire JSON 检查；控制台的 en/zh 文案按每个 `reason` 渲染。
