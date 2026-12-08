# ADR 0115: 材料同步每组文件只做一次成员资格授权，授权与这组收据在同一个事务里提交

日期：2026-12-03 · 状态：已接受，已实施（GWKS-455）。产品负责人 2026-12-03 接受「材料同步按组授权，不再每个文件授权一次」的方向，并决定本 ADR 先于企业版安装器按步骤判断进展的设计（企业仓库 ADR 0043）实施；后者依赖本 ADR 的决策 1 与决策 5。本 ADR 给出具体做法，评审之后实施，实施时发现的几处出入见「实施状态」。

## 背景

**材料同步在做什么**

控制面集群的每个成员把自己的材料清单（`InspectRequiredMaterials` 列出的数据库之外的文件，见 `CONTEXT.md`「材料证明」）复制到其他成员并逐字节核对，然后发布清单（`internal/server/app/material_replication.go` `replicateRequiredMaterialsObserving`）。对每个其他成员，`replicateMaterialInventoryToPeerWithYield`（`material_replication_batch.go`）按组处理文件：

- 组的边界：最多 32 个文件（`materialBatchLegacyCount`）、最多 8 MiB（`maxMaterialBatchBytes`）。
- 对方还没有的文件逐个上传（`POST` 副本），整组上传完后用一次批量读取（`POST .../batch`）读回全部字节核对（`flush`）。
- 对方已经有的文件（本地有收据或对方登记过副本）按组用一次批量读取核对（`flushMaterialReceiptHintsWithYield`）。
- 核对通过后，把这一组里还没有收据的（文件，持有者）写进 `material_remote_receipts`，一组一个事务（`RecordMaterialRemoteReceipts`）。

**每个文件一次授权**

在上面的两条路径里，字节核对之后、写收据之前，每个文件各调用一次 `requireCurrentMaterialPeer`（`material_replication_batch.go:46` 在 `flush` 里，`:103` 在 `checkPeer` 里）。它是一次完整的 `GrantClusterMembership`（`store/cluster_membership.go`、`store/zz_ha_dqlite_only.go`）：

1. 观察一次数据库的成员名单；
2. 一个复制写事务：读维护阶段与本成员的接纳记录，把本成员的 `material_grant_sequence` 加一，读全部接纳记录；
3. 再观察一次成员名单，两次一致才算成功。

然后检查目标成员的（ID、公钥指纹、注册地址）三元组仍在名单里。已经有收据的文件也照样授权一次，只是之后不写任何行。

**测到的数字**（三成员容器安装，96 个 CPU 忙循环，load 92–131）

- 一个加入的成员在约 10 分钟里完成 822 次成员资格授权。其中 92 次来自候选材料证明（每次证明一次，已经是多来源合并的 `GrantClusterMembershipKeys`），其余约 730 次来自材料同步的逐文件授权。
- 每次授权 0.30 s（p10）、0.49 s（p50）、0.91 s（p90），最长 1.83 s，合计 457 s。
- 数据库主循环最多晚 7.8 s。
- 同一次运行里，有日志的两台成员在接收端为私有材料请求做的授权（`private_material_grant`，每个 HTTP 请求一次）分别只有 0 次和 15 次（同一批的另一次运行是 13 次和 24 次）。
- 企业版安装器的第 5 步在等这一轮同步，因此在负载下超过它的 15 分钟总时限（load 43 时第 5 步 5:24–10:59）。

**这个设计的来历**

逐文件授权没有 ADR。它来自集群材料同步在开发线上的几次提交（10249c9b1、77f3475a6，收据合并事务是 20003e24c），这些提交后来压缩进主线的 bc95d5caf（「Serve a cluster member: enrollment, material proof and business generations」）；理由只写在它们的提交说明里：

- 「完整的字节核对与当前的成员资格先于每一条收据」（读回改用批量协议时）；
- 合并收据的写事务时，「不合并成员资格授权，否则会削弱业务接纳的证据」，保留「每个文件原有的新鲜授权」；
- 为了不让一组里接连的授权饿住资格确认的续期，每个文件的授权之前都让一次（`beforeWarmBatch`，组内共享原来的 2 秒等待额度）。

同一时期的开发线上还有一个没有进入主线的实现（2026-10，`RecordVerifiedMaterialRemoteReceipts`）：一组只授权一次，授权、精确的对方检查与收据写入在同一个写事务里；它拒绝了「先授权、再在另一个事务里写收据」，理由是对方的撤销可能落在两者之间。主线的集群材料同步取自没有这项改动的开发线，所以仍是逐文件授权。本 ADR 的决策 1 就是那个实现的做法。

**已有的按组或合并**

- 字节核对已经按组：一次批量读取最多 32 个文件（证明侧协商后最多 128 个）。
- 收据写入已经按组：一组一个事务（`RecordMaterialRemoteReceipts`，最多 32 行）。
- 候选证明的来源授权已经合并：一次 `GrantClusterMembershipKeys` 覆盖全部来源。
- 接收端每个 HTTP 请求一次授权（`authorizeEnrollmentMember` → `GrantClusterMaterials`），一次批量读取只算一个请求。
- 只有发送端在写收据之前的成员资格检查仍是每个文件一次。

## 逐文件授权保证了什么

把它拆开看，每一项在按组之后怎样：

1. **收据只为当前成员写。** 一条（文件，持有者）收据只在发送方自己仍被接纳、它的写入能到达多数、维护阶段是 `serving`、持有者的三元组仍在名单里时写入。今天：一组的最后一次授权与收据事务是两个事务，持有者在两者之间被撤销，收据照样写入；组里前面 31 次授权对这一点没有任何帮助，它们都在同一次字节核对之后、同一个收据事务之前。
2. **字节核对先于收据。** 一组的字节一次读回，读回之后才授权、才写收据。与授权次数无关。
3. **发现对方被撤销的时机。** 上传在 `flush` 之前进行，`flush` 在攒满一组时才做；所以今天对方在组中途被撤销时，这一组剩下的上传照样发出，要到 `flush` 的第一次授权才发现。逐文件授权并没有把向被撤销成员发送私有字节的窗口缩到一个文件；它本来就是一组。
4. **接收端的门。** 私有字节只在接收端为请求方做过一次新鲜的多数写入之后才回答（`GrantClusterMaterials` 的注释：只读的接纳检查在失去多数时也可能成功，同值 UPDATE 可能被 SQLite 省掉）。这在接收端，与发送端的授权次数无关。
5. **发布前的最后检查。** 发布清单（`PublishMaterialManifest`）自己做一次授权，并核对每个已核对成员仍是当前成员。与组内授权次数无关。

所以在同一组里，第 2 到第 32 次授权不提供任何第 1 项之外的保证，而第 1 项本身有一个空档。

## 决策

1. **每组一次授权，与这组的收据在同一个复制写事务里提交。**
   - 新的 store 方法 `RecordVerifiedMaterialRemoteReceipts(ctx, expected, localKey, peer, receipts)` 取代 `material_replication_batch.go` 里的 `requireCurrentMaterialPeer` 与随后的 `RecordMaterialRemoteReceipts`。`peer` 是精确的 `ClusterTransportMember`。顺序：
     1. 观察一次成员名单（`observeLiveClusterMembers`，单次上限沿用 `clusterMembershipObserveTimeout` 1.5 秒）；
     2. 一个复制写事务（`servingClusterWriteTransaction`，见本决策最后一条）：
        - 读维护阶段、集群身份与本成员的接纳记录（`readClusterMaterialGrantInput`），身份不符即拒绝；
        - 本成员的 `material_grant_sequence` 加一（`grantClusterMaterials`，与今天的授权是同一个递增与回读）；
        - 读全部接纳记录（`readClusterTransportGrantSnapshot`），用第 1 步的名单绑定接纳（`bindLiveClusterAdmissions`），要求结果里有与 `peer` 完全相同的三元组；
        - 写这一组里还没有的收据行，读回这一组的全部收据，大小与之前记下的不一致即拒绝；
        - 再读一次接纳记录，授权修订号与 `peer` 的接纳记录都不变；
        - 本成员的接纳记录与维护阶段仍是授权时的值（`requireClusterMaterialGrantRecordedAndPhase`）；
     3. 提交后再观察一次成员名单（同样的上限），与第 1 步一致才算成功。
   - 任何一步失败，整个事务回滚：没有收据，序号也不加。
   - **成员名单缓存。** 今天每次 `GrantClusterMembership` 成功后都调用 `rememberConfirmedMembership`，把确认过的名单记在内存里，成员通道的 `memberRouteKey`（`cluster_session_route.go`）在两次授权之间读它（`ConfirmedClusterMembership`）。新方法不经过 `GrantClusterMembership`，所以它在第 3 步成功之后也调用 `rememberConfirmedMembership`，传入第 2 步绑定出的名单（与 `GrantClusterMembership` 返回的是同一种 `[]ClusterTransportMember`）；失败时不调用，与今天相同。这样缓存的刷新频率不因授权次数减少而下降。
   - 这一组的文件都已有收据时照样调用，只是不写行：成员资格的确认按组进行，与有没有新收据无关。
   - 这个事务走受写入守卫检查的 `servingClusterWriteTransaction`，与今天的收据事务相同，不走免检的 `membershipWriteTransaction`。理由：
     - `withoutWriterGuard` 的注释写明，成员在服务期间记下的材料事实（副本、收据、清单）都要受检查，免检只留给决定成员资格的写入；收据仍属前者。
     - 免检是为了让一个成员能经授权问到「自己是否仍被接纳」并得到拒绝的回答。这里不需要：本成员已被撤销时，守卫拒绝这次写入、按今天收据写入被拒绝时的路径关闭本成员，结果与授权被拒绝相同。
     - 递增本成员的 `material_grant_sequence` 在受检查的事务里同样是一次真实的复制写入，证明多数确认的那一层不变。
     - 所以 `TestStoreHasNoUnreviewedWayAroundTheGuardedPool`（`store/replicated_writer_test.go`）的盘点名单不变：没有新的免检调用方。

2. **组的边界不变。** 仍是 32 个文件、8 MiB，与批量读取和今天的收据事务相同。大于 8 MiB 的单个文件自成一组，与今天一样。证明侧协商的 128 个不用于这里：一个事务写 128 行收据，在慢存储上的耗时还没有测过。

3. **失败与重试：与 `GrantClusterMembership` 用同一条规则。**
   - 一次尝试没有得到回答（`GrantInterrupted.Unanswered`：找不到 leader、连接断开、观察超时、前后两次观察不一致，也就是提交结果未知的各种情形）时，把第 1–3 步完整地重做，直到成功、得到一个有结论的回答，或用完 `ClusterMembershipGrantTimeout`（5 秒）。这与今天逐文件授权（`observeAndGrantClusterMembership`）的重做规则相同。
   - 可以重做的原因：序号只增不减，提交过的一次多加一下无害（`observeAndGrantClusterMembership` 注释里的同一个理由）；收据插入在主键冲突时什么也不做，读回时核对大小。
   - 有结论的回答（本成员或对方被拒绝、维护阶段变了、调用方取消）不重做，原样返回。5 秒内没有成功也返回最后一次的错误。两种情况下这一轮同步都失败、不发布清单；已经提交的收据可能留下。收据只是计划用的提示（`store/material_receipt.go` 的注释），下一轮仍会逐字节核对，发布前仍有「逐文件授权保证了什么」一节第 5 项的检查。
   - 2026-10 开发线上的实现（见背景）对提交结果未知不重做。本 ADR 不沿用那一点：主线此后为成员资格授权定下了上面的重做规则，同一个事务的两种做法并存没有理由；而负载下 leader 更换频繁，不重做会让整轮同步失败后从头再来。
   - 错误类别：对方不在名单里或接纳变了，返回「material member changed」，与今天 `requireCurrentMaterialPeer` 相同；维护阶段不是 `serving` 是 `ErrMaintenanceNotServing`；本成员已被撤销是写入守卫的拒绝（决策 1 最后一条）。上层的处理不变。

4. **让出续期。**
   - 批量读取成功的一组：`beforeWarmBatch` 调用两次，批量读取之前（今天已有）与这一组的授权之前；组内不再逐文件调用。两次共享原来的等待额度（`materialReproofInterval`）。
   - 批量读取失败、逐个文件退回探测或上传（`recheck`）的一组：保留今天每个文件之前的让出。每个退回的文件各自有探测或上传请求，每个请求在接收端都是一次新鲜的多数写入（`flushMaterialReceiptHintsWithYield` 上方的注释、`TestMaterialWarmBatchYieldFailedHintsYieldBeforeEachFallback`）；这些写入与续期争用的情况没有因本 ADR 改变。退回路径上被核对通过的文件仍收集起来，在这一组的末尾由一次组授权写入收据。

5. **集群范围的收据数可以远程读取。**
   - 新的导出函数 `ReadRemoteMaterialProgress(ctx, expected, provider, providerKey, requesterKey, databaseName, dial)`，在与 `ReadRemoteClusterMaterials` 相同的远程只读快照（`cluster.ReadRemoteExistingReadSnapshot`）里，用相同的成员发现与接纳检查（`readClosedClusterDiscovery`），返回两个数：已发布清单的来源成员数（绑定成员中在 `material_manifest_records` 里有记录的个数，至多为成员数）与 `material_remote_receipts` 的总行数。
   - 它不复用 `readClosedClusterMaterials`：后者要求恰好三个投票成员、每个都有注册地址、三份清单齐全，否则拒绝（`store/remote_cluster_materials.go`）；而安装的启动步骤里清单还不齐，成员也可能还不是投票成员。新函数只要求请求方在绑定的成员里、维护阶段是 `serving`，清单不齐、成员角色不限。
   - 每次读取在 leader 上做两次屏障（快照前后各一次 `ReadQuorumProof`）。调用方的读取间隔由调用方决定，企业版安装器每 30 秒一次（企业仓库 ADR 0043）。
   - 不改 `ReadRemoteClusterMaterials` 的签名：企业仓库按固定的开源版本编译，改签名会让两边必须同时改。
   - 这是对已有表的一次计数，不新增表、列或持久化的值。企业版安装器用它判断材料同步是否在推进（企业仓库 ADR 0043）。

6. **授权诊断单独标出这一种。** `clusterBeginDiagnosticTimings` 的用途标签加上 `material_receipt_grant`，与 `transport_admissions`、`private_material_grant` 并列；`cluster grant diagnostic` 日志里因此能分开数这一种授权。

## 不做的事

- **接收端改为每个连接授权一次**：成员之间的 HTTP 连接带 keep-alive，可以比一次撤销活得更久；接收端每个请求的新鲜多数写入是私有字节的门（「逐文件授权保证了什么」第 4 项）。测到的接收端授权每台只有 0–24 次，不是瓶颈。
- **候选证明与发布清单的授权**：已经是每次证明、每次发布各一次。
- **改变收据的含义**：收据仍是计划用的提示，不是持有者有字节的证明，也不授权任何后来的操作。

## 取舍

- **先授权一次、再在另一个事务里写收据**：保留了今天的空档（「逐文件授权保证了什么」第 1 项），对方的撤销可以落在两个事务之间。
- **把授权结果缓存一小段时间，组之间复用**（像成员通道 `cluster_session_route.go` 的 `memberRouteKey` 用 `ConfirmedClusterMembership` 那样）：在失去多数时，缓存的结果仍会让收据写进去，而写收据本身是复制写入，到时候会失败；复用省下的只是这一次观察，不值得引入第二套「多旧可以接受」的规则。
- **整个对方一次授权**（一轮同步对每个其他成员只授权一次）：对方中途被撤销时，要到这一轮结束才发现；而且一次授权覆盖的收据可能多达上千行，事务的大小与耗时没有上界。
- **把组扩大到 128**：见决策 2。实现之后若测到每组的事务足够快，另行决定。

## 后果

- 一轮同步的授权次数从「文件数」降到「组数」。按上面那次运行估算，约 730 次降到约 25 次（估算，未测）。
- 收据比今天多一层保证：它与对方仍是当前成员的检查在同一个事务里提交。
- 对方在一组中途被撤销时，与今天一样在这一组结束时发现（「逐文件授权保证了什么」第 3 项），之后不会再写它的收据，也不发布。
- 每组的事务比今天的单次授权大：多写最多 32 行收据、多读两次接纳记录与一次收据。它仍然受每个写事务 5 秒的上限约束（`clusterTransaction`）。这个上限不随存储档位变化；在 `slow-storage@200ms` 上一组的事务要多久还没有测过，见「测试」的最后一条。
- 依赖逐文件授权次数或逐文件让出的测试要改期望，这些是规则的改动，实现的合并请求里逐个写明改了什么、为什么：
  - `material_warm_hint_before_proof_test.go`（「seed+proof+hint+2 per-file grants」）；
  - `material_warm_hint_contract_test.go:131`（「real seed/hint+2 perfile grants」，序号 4）及同一测试里其他按逐文件授权数的序号；
  - `material_warm_batch_yield_test.go`：`TestMaterialWarmBatchYieldChecksBeforeEveryFreshGrant` 等成功路径上逐文件让出的用例改为每组两次；`TestMaterialWarmBatchYieldFailedHintsYieldBeforeEachFallback` 保持不变（决策 4）；
  - `material_warm_wait_budget_test.go`（共享等待额度的次数）；
  - `material_receipt_hints_dqlite_test.go`。
  - `store/replicated_writer_test.go` 的盘点名单不变（决策 1）。
- 需要同时改的代码注释：`material_replication_batch.go:16-18`（「each receipt still follows its own fresh check of the exact admitted peer」）、`store/material_receipt.go:13`（「callers must retain each file's fresh authorization before this transaction」）。

## 测试

全部确定性，不依赖墙钟；dqlite 相关的用例带 `linux && dqlite` 标签，用进程内的真实集群夹具（`newCandidateRemoteSetFixture` 等），不用替身代替复制写入。

- **授权次数**：冷的 33 个文件（两组）→ 发送方的 `material_grant_sequence` 恰好加 2，收据 33 行；暖的 32 个文件、都已有收据 → 加 1，不写行；暖的 32 个、一半没有收据 → 加 1，写 16 行。断言写到接纳记录与收据表的最终值，不是调用次数。
- **组内撤销**：批量读回之后、组授权之前撤销对方（夹具提交真实的撤销）→ 这一组没有收据，序号不变，同步返回「对方已变」，不发布。
- **发送方被撤销** → 这一组没有收据、序号不变；错误是写入守卫的拒绝（`errors.Join(ErrBusinessWritesClosed, ErrClusterAdmissionRejected)`），不再只是授权返回的 `ErrClusterAdmissionRejected`；守卫的 `refused` 回调被调用一次（测试注入回调并计数），成员随之关闭，与今天收据写入被拒绝时相同。
- **维护阶段不是 `serving`** → 同上，`ErrMaintenanceNotServing`。
- **名单缓存**：组授权成功后 `ConfirmedClusterMembership` 返回这次绑定出的名单；组授权失败后缓存保持原值。
- **名单在提交前后变化**（夹具在提交之后改变成员角色）→ 返回错误、不发布，收据可能留下；下一轮重新核对。
- **被打断的提交**：用已有的提交故障注入（`material_manifest_commit_fault_dqlite_test.go` 的做法），断言完整重做一次、收据行不重复、序号最多多加一次。
- **大小矛盾**：已有收据的大小与这一组不同 → 整个事务回滚。
- **让出**：资格确认的续期在一组的批量读取之后开始 → 组授权之前让给它；两次让出共享额度，不会叠加成两份。
- **远程计数**：经真实的远程只读快照读回收据总数与已发布清单；请求方未被接纳 → 拒绝，与 `ReadRemoteClusterMaterials` 相同。
- **诊断标签**：打开 debug 日志时，组授权的事务带 `purpose=material_receipt_grant`。
- **退回路径的让出**：`TestMaterialWarmBatchYieldFailedHintsYieldBeforeEachFallback` 不改，仍要通过。
- **部分清单的远程计数**：只有一个来源发布了清单、成员中有不是投票成员的 → `ReadRemoteMaterialProgress` 照常回答（1 个来源）；同样情形下 `ReadRemoteClusterMaterials` 仍拒绝。
- **回归**：负载下的三成员安装（企业版安装器）比较前后 `cluster grant diagnostic` 里各用途的次数与材料同步一轮的用时。
- **慢档位上的事务时长**：在 `slow-storage@200ms` 的三成员安装上，从 `purpose=material_receipt_grant` 的诊断日志取每组事务的用时。p99 超过 2.5 秒（5 秒上限的一半）时，回到本 ADR 决定这个档位的组边界，不在代码里悄悄改小。

## 文档改动

- `docs/adr/README.md` 与 `docs-en/adr/README.md`：加本 ADR 一行。
- `docs-en/adr/0115-material-receipts-share-one-grant-per-group.md`：本页译文，记录源文件哈希。
- [控制面集群](../explanation/control-plane-cluster.md)不需要改：它描述的是同步失败时成员怎样表现，没有写授权次数；行为不变。实现若改变了任何一条已写明的表现，再在同一个合并请求里改它和它的译文。

## 实施状态

已实施，实现与它的测试是一个合并请求；企业仓库跟进固定的开源版本之后，企业版安装器（企业仓库 ADR 0043）才实施。

- 组授权是 `store.RecordVerifiedMaterialRemoteReceipts`，它与 `GrantClusterMembership` 共用同一段重做循环（`repeatInterruptedClusterGrant`）。`material_replication_batch.go` 里的 `requireCurrentMaterialPeer` 删除；`RecordMaterialRemoteReceipts` 没有其他调用方，一并删除，它的校验并入新方法。
- 授权次数（确定性测试 `TestNativeMaterialReceiptsShareOneGrantPerGroup`，三个真实投票成员）：344 个文件的清单发给一个成员，清单同步这一段（`replicateMaterialInventoryToPeer`）里发送方自己的授权从 344 次降到 11 次，冷、暖两种情况相同。一轮同步里，每个对方之后的那次 `GrantClusterMembership` 与发布时的那次授权不变，所以一轮是 11 次加上每个对方 1 次、发布 1 次（以前是 344 次加上同样这些）。发给两个对方时清单这一段是 22 次，这是按同样的算法推算的，没有单独测。负载下三成员安装的前后对比（「测试」里的回归一条）与 `slow-storage@200ms` 上的事务时长不在这个合并请求里测。
- 与「测试」的写法有三处出入：
  - 发送方的 `material_grant_sequence` 也被接收端每个请求的授权加一（接收端递增的是请求方的接纳记录），所以「恰好加 2」量的是发送方自己的授权，即序号的增量减去接收端收到的请求数。
  - 名单在提交前后变化属于决策 3 的「没有回答」，会整段重做：变化很快稳定时重做成功，序号多加一次；一直不稳定时重做到调用方取消或 5 秒用完为止，返回名单变化的错误，已提交的收据留下。两种都测了。
  - `ReadRemoteMaterialProgress` 只把来源键与该成员当前公钥、集群 ID 都相符的清单指针算作已发布，同一个 ID 上旧持有者留下的指针不算。
- 让出：批量读取成功的一组，第二次让出在批量读取之后、逐个接受文件之前；接受完文件后紧接着就是组授权。若此前有尚未读回的上传，组授权之前先读回并授权这批上传，这与今天的顺序相同。
- 改了期望的已有测试（规则改动）：`material_receipt_hints_dqlite_test.go` 的 warm33 由 35 次授权改为 4 次（2 次接收端读取 + 2 组）；`material_warm_hint_before_proof_test.go` 由 5 改为 4；`material_warm_hint_contract_test.go` 的 shared-budget、partial-bytes、no-yield 序号各减去逐文件的授权、改为一次组授权，shared-budget 的让出由 3 次改为 2 次；`material_warm_batch_yield_test.go` 里 `TestMaterialWarmBatchYieldChecksBeforeEveryFreshGrant` 的让出由 35 次改为 4 次，`TestMaterialWarmBatchYieldAtFullByteLimit` 成功的一组由 3 次改为 2 次，`TestMaterialWarmBatchYieldRenewalStartingAfterFirstCheck` 改写为 `TestMaterialWarmBatchYieldRenewalStartingDuringBatchRead`（续期在批量读取进行中开始，组授权之前让给它）；`material_warm_wait_budget_test.go` 的 `TestMaterialWarmWaitBudgetRepeatedValidRenewalsAndNextGroup` 改为第二次续期在批量读取之后开始、两次让出共享额度，钩子由 6 次改为 4 次。`TestMaterialWarmBatchYieldFailedHintsYieldBeforeEachFallback` 与 `store/replicated_writer_test.go` 的盘点名单不变。
