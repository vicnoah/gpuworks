# ADR 0125: 成员把自己的日志写与数据库主循环的停顿和本档位能容忍的时长比较并给出带码告警，建议档位的规则归 `storagetier`

日期：2026-12-05 · 状态：已接受；开源仓库的部分已实施（#552：`storagetier` 的建议规则、按分钟的窗口与三个码、带令牌的 healthz、`cluster-storage-stalls` 问答与 `cluster-status` 的一节），决策 3 里重启和升级中的停顿不计入（GWKS-790）尚未实施，企业仓库的三处（辅助程序降低日志写的写出门槛、`clustercli` 改用 `ForLongestStall`、控制台的检查与集群提示）尚未实施（2026-12-05，GWKS-754；GWKS-751 的后半；门槛、信号范围、建议的写法与重启和升级中的停顿由产品负责人 2026-12-05 决定，见「决定记录」与「三次选举的核对」；重启和升级中的停顿不计入一条用于修复 GWKS-790）；2026-12-06 补充（决策 8：三个成员的存储同时停顿、超过任何档位时，产品的承诺止于 `CLUSTER_STALLS_TOO_LONG_FOR_ANY_TIER` 告警，其间的业务中断是环境的限制）产品负责人 2026-12-06 接受

## 背景

控制面集群的每次提交都要等多数成员把 Raft 日志写到盘上。跟随成员要写完才应答 leader；leader 在一个选举超时内收不到多数应答就让位。三个成员时，一个跟随成员停顿只少一份应答，leader 仍有多数；但三个成员共用一种存储时（例如共享的网络存储），它们往往一起停顿，此时 leader 收不到多数而让位。档位（`storagetier`）决定选举超时：数据库延迟 × 15，`standard` 是 150 ms，`slow-storage` 是 750 ms，`slow-storage@<N>ms` 是 15 × N，N 为 10 到 200。

soak 集群三个成员运行 `slow-storage`。在一小时里：

- 辅助程序写出的 `health` 记录中，约 90% 的 `log_write_max_ms` 超过 1 s；最初统计的最长是 1.9 s，三次选举前后的记录里有 2543 ms（「三次选举的核对」；整小时的最大值没有统计）。辅助程序只在某项超过选举超时的一部分时才写这类记录，所以这是按写出的记录数计的比例，不是按分钟计的。
- 每个成员的 `slow_log_write` 有约 70 次在 500–1000 ms，约 110 次超过 1 s。
- 没有注入故障，却有 3 次选举（跟随成员 `election_timeout`，`since_leader_contact_ms` 839–1382）。逐次核对的结果见「三次选举的核对」：两次是 leader 的数据库主循环晚到超过选举超时，一次很可能是两个跟随成员的日志写同时停顿。

运维能看到的只有角色记录里的 `event=health … log_write_max_ms=…`。`roleTracker`（`internal/server/cluster/role_events.go`）解析每一条记录、跟踪 leader 的变化，并按 warn 级别把 `health` 写进日志，但不读出其中的测量值；`cluster-status`、healthz 和控制台都看不到。于是现象是一再出现、原因不明的 leader 切换。

GWKS-751（企业仓库 !111）已经修了安装与预检查的建议：比假设慢的存储建议 `slow-storage@<N>ms`，N 从 50 ms 起按 10 ms 递增，取第一个使选举超时不短于测得最长同步写 1.25 倍的值；最长超过 2.4 s 时按存储过慢处理。这条规则现在写在企业仓库的 `server/clustercli` 里，而运行中的集群没有同样的判断。根因分类：定义。没有任何一处把运行时测得的停顿与本档位的选举超时联系起来。

## 决策

1. **建议档位的规则归开源仓库的 `storagetier`，两个仓库共用。**
   - 新增 `storagetier.ForLongestStall(longest time.Duration) (Tier, bool)`：从 `SlowStorage` 的延迟（50 ms）起，以 `LatencyStep`（10 ms）递增，返回第一个使 `ElectionTimeoutFor(N)` 不短于 `longest × StallMargin` 的档位。`StallMargin` 是 1.25，用整数比 125/100 计算。档位按 `WithLatency` 的唯一写法给出：50 ms 写作 `slow-storage`。超过 `MaxLatency` 仍盖不住时返回 `false`。
   - `LongestCoveredStall()` 是 `ElectionTimeoutFor(MaxLatency) / StallMargin`，即 2.4 s。
   - 企业仓库在升级开源版本号之后改为调用它，并删除 `clustercli` 里自己的那份（`clusterStorageLatency`、`clusterStorageMarginPercent`、`clusterStorageLatencyStep`）。边界表（600 / 600.1 ms、2400 / 2400.1 ms、1.9 s → `@160ms`、2.25 s → `@190ms`）随规则搬到 `storagetier` 的测试里。企业仓库保留安装判定自己的测试。
   - 1.25 倍余量既用于选择延迟（30 秒的测量碰不上更少见的更长停顿），也是运行时告警的门槛（决策 2）：安装检查不会建议的档位，运行时同样告警，两处是同一条规则。
   - 新增 `storagetier.RollingSteps(from, to Tier) []Tier`：从 `from` 到 `to` 逐个成员重启时每一步的档位。每一步取满足 `RollsWith` 的、按 10 ms 步长的最慢延迟，直到 `to`。`slow-storage` 到 `@190ms` 是 `@160ms`、`@190ms`。

2. **输入是已有的 `health` 角色记录；数据库辅助程序只降低一个写出门槛。**
   - 辅助程序每分钟统计一次。只有某一项超过选举超时的一部分时，才写一条 `trigger=interval` 的 `health`；今天日志写这一项的门槛正是选举超时本身（`log_write_max_ms ≥ election_timeout_ms`），其余几项的门槛更低（主循环晚到为四分之一，两种应答间隔为二分之一）。角色变化之后另写一条 `trigger=role_change`。所以一条 `health` 不一定是日志写超过，平静的一分钟则没有记录。
   - **辅助程序的改动**：日志写这一项的写出门槛从选举超时降到选举超时 × 4/5（`limitsFor` 的 `logWrite`，企业仓库 `dqlite/cmd/gpuworks-dqlite/rolelog.go`），即决策 1 的 ÷ 1.25；测试表里 749/750 的那一对改为 599/600。不改的话，最长日志写落在选举超时 ÷ 1.25 与选举超时之间的那一分钟没有记录，告警看不到它。主循环晚到的写出门槛已是选举超时的四分之一，低于 ÷ 1.25，不用改。
     - **同一版发布**：辅助程序与 server 随同一个企业版发布。企业版尚未发布，没有兼容承诺，所以不做兼容路径。只记一个事实：旧的辅助程序只会让告警少报，不会误报。
     - **记录量**：`health` 仍是每个成员每分钟至多一条（统计每分钟取一次），角色记录的增长速度不变，只是在日志写处于选举超时 4/5 到 1 倍之间的分钟里也写出那一条。
     - **构建**：这是对使用 cgo 的辅助程序的改动，辅助程序的 sha 会变，必须重跑它的原生构建；升级企业版开源版本号的人要随之重建辅助程序。辅助程序的协议版本（`cluster.HelperProtocolVersion`）不变，因为记录的格式没有变。
   - 每条记录带 `election_timeout_ms`（本成员的数据库正在运行的值）、`log_write_max_ms` 与 `loop_late_max_ms`。
   - **计入两项，都是本成员自己的**：日志写（`log_write_max_ms`）与数据库主循环晚到（`loop_late_max_ms`）。依据见「三次选举的核对」：三次里两次由 leader 的主循环晚到引起，一次很可能由日志写引起。主循环晚到超过选举超时时，这段时间里本成员既不发心跳也不应答，和日志写停顿一样会引起选举。`ack_gap` 与 `leader_gap` 不计入：它们量的是别的成员的停顿（跟随成员写盘慢，或 leader 不发消息），计入会让一个成员为另一个成员的存储告警，而另一个成员自己的窗口已经计了它。
   - 一条记录的停顿 `stall_ms = max(log_write_max_ms, loop_late_max_ms)` 满足 `stall_ms × 1.25 > election_timeout_ms` 时，它所在的那一分钟算作**超过**：本档位按决策 1 盖不住这次停顿。用整数比较（`stall_ms × 125 > election_timeout_ms × 100`）。
   - 窗口读的是每一条记录，不论这条记录是否写进日志：与 `follow` 一样，在 `admit` 的每分钟 240 条预算之前处理。
   - 已知的盲区：辅助程序先读出并清零一段时间的统计，再由它自己的重复限制决定是否写出 `role_change` 的 `health`；被限掉的那一条里的证据就丢了。
   - 不用 `slow_log_write`：它从 500 ms 起写、每 10 秒合并一次，记录条数既不是停顿次数也不是分钟数，而 `health` 已经带了每分钟的最大值。
   - 角色记录的格式不是与辅助程序之间的版本化契约（`role_events.go` 开头已写明）。缺字段或无法解析的记录不计入，也不报错。

3. **窗口、触发、解除与滞回。**
   - **窗口**：15 个一分钟格的环形数组，按 server 的单调时钟分格。每格记三项：是否超过、这一分钟最大的 `log_write_max_ms`、最大的 `loop_late_max_ms`。窗口另记一个选举超时：辅助程序正在运行的选举超时只在 server 重启时变化，而 server 重启会清空窗口。档位名取自 `cluster.ProcessStorageTier()`。
   - **按时钟求值**：平静的分钟没有记录，所以窗口不靠记录推进。每次读（healthz、成员的问答、记录到达）都先按当前的单调时钟让过期的格出窗，再求值。状态变化在那一次求值时生效并记日志。没有记录、也没人读时，状态变化要等到下一次读才被看到和记下；这不影响任何人看到的结论。
   - **触发**：窗口内超过的分钟数达到 3 时，告警成立。
   - **解除**：告警成立之后，要到窗口里没有一个超过的分钟（连续 15 分钟没有）才解除。超过的分钟数在 1–2 之间时保持原状态，不在门槛上来回翻。
   - **为什么是 3/15**：一次停顿可能是偶发的（一次快照、一次备份）。15 分钟里 3 次，相当于大约每 5 分钟一次让位的机会，与已观察到的「`standard` 档位在同样的存储上空闲时约每 5–6 分钟自行切换一次」同一个量级。每分钟都有一条超过的记录时，告警在 3 分钟成立；soak 集群一小时里每个成员有 59–68 条 `log_write_max_ms ≥ 600` 的记录（「三次选举的核对」），几乎每分钟一条。
   - **没有记录就没有证据**：辅助程序没写 `health`（存储正常，或辅助程序不写这类记录）时不告警。告警只建立在正面的证据上。
   - **重启与升级中的记录不计入**（GWKS-790）：
     - 辅助程序启动后 90 s 内到达的记录不计入。起点是 `startHelperAs` 启动这个辅助程序进程的时刻，按 server 的单调时钟；辅助程序在同一个 server 进程里原地重启时重新算起。启动时数据库要重放日志、重新加入集群，可能还要选举，这段时间的停顿来自启动本身，不说明存储比档位假设的慢。
     - 本成员等待集群升级期间、以及最后一次表示仍在等待之后 75 s 内到达的记录不计入。成员在置上业务门升级标志的同一处告诉窗口（发现库的结构比本执行程序旧、等待集群升级应用迁移时，或读到维护阶段不是 `serving` 时），每次发现仍在等待都再告诉一次；数据库应答时至少每 15 s 一次（一次 5 s 的分类尝试、一次 5 s 的上报、1 s 的等待，实际约 11 s）。窗口只记最后一次的时刻，不记“正在升级”这个状态，所以不需要谁来清掉它，一条漏掉清除的路径也不会让排除一直延续下去。这是成员自己已经持有的状态，不为此读库、不发请求。没有迁移的滚动升级不经过这段等待（进度文档里的 `rolling` 是读的一侧问各成员的构建得出的，成员自己不持有），它的重启只由上一条盖住。
     - 两个时长都来自辅助程序读测量值的节奏：它每分钟读一次（`roleStatsEvery`，计时从进程启动开始），一条 `health` 记的是从上一次读取起的最长值；角色变化时另读一次。
       - 启动取 90 s：带着启动停顿的那条间隔记录在启动后约 60 s 到，90 s 丢掉它、留下第二条（约 120 s）：按记录到达的时刻算，两边各约 30 s 余量。这一余量只关乎记录何时到达；启动带来、但落在约 60 s 那次读取之后的停顿进入第二条，照常计入（+57.7 s 那次只早了约 2 s）。三成员测试集群上的数据与此相符：754 验证时一个成员重启后的停顿在 +4.5 s、+11.8 s、+57.7 s，下一次在 +283 s；它们曾让集群级建议在之后约 15 分钟里一直是 `@200ms`。同一集群在之后一次滚动升级之后，成员在重启后 167–529 s 仍有超过门槛的停顿，而且不重启时每小时也有几次，那是存储本身的，照常计入，所以不再加长。不按选举超时的倍数取：重放日志、加入集群的时间不随档位变。
       - 升级取 75 s：计时与升级结束不同步，结束后一分钟内到达的记录仍可能带着结束之前的停顿，一分钟之后的不会；再加上两次表示之间最长 15 s。
     - 不计入的记录直接丢弃：不进格，不改窗口记的选举超时，已在窗口里的格不受影响。
     - 代价：一个不到 90 s 就重启一次的成员永远不会告警；升级等待期间真实的存储停顿看不到；一次启动之后告警最快约 4 分钟成立，而不是 3 分钟。前者由重启本身在日志与 `cluster-status` 里显出来；后者在等待结束 75 s 之后照常计入。数据库不应答、成员超过 75 s 没有再表示时，这段时间的记录照常计入：少排除一些，不会误报。重放日志与加入集群超过一分钟时，超出的部分落在第二条间隔记录里，照常计入。
   - **建议档位**：对窗口内超过的格里最大的停顿（两项中较大的）求 `ForLongestStall`。求不出来时（最长超过 2.4 s）给第三个码（决策 4）。建议给出最终档位，并给出从本成员正在运行的档位到它的每一步（`RollingSteps`）。
   - **所有者与生命周期（ADR 0066）**：今天每次启动辅助程序，`cappedStderr` 都新建一个 `roleTracker`。窗口是 `internal/server/cluster` 里一个自带锁的具名类型 `storageStalls`。它经 `DatabaseConfig` 按数据库节点交给 `startHelperAs`，再交给那里每次新建的 `cappedStderr` 和 `roleTracker` 写入；`DatabaseConfig` 不指定窗口时（`nil`）用 server 进程的窗口 `processStorageStalls`，与进程的档位（`ProcessStorageTier`）一样按进程持有。server 启动的数据库节点都不指定，所以一个 server 进程只有这一个窗口，原地重启的辅助程序写进同一个窗口；只有 `cluster` 包自己的测试会指定窗口（字段不导出），让它启动的数据库进程的记录不进入别的测试读的进程窗口。healthz 与注册监听上的问答经只读访问器 `cluster.StorageStalls` 读进程窗口的快照。辅助程序意外退出时 server 随之退出（`helperDied`），所以窗口的生命周期实际上就是 server 进程的生命周期。更换档位要重启成员，旧档位下的证据也就随之作废。一个辅助程序进程的启动时刻随这个进程的 `cappedStderr` 与 `roleTracker` 新建、随它们丢弃，不放在窗口里；窗口只多记本成员最后一次表示在等待集群升级的时刻，由 app 经 `cluster.StorageStallsAwaitUpgrade` 写入，这是包外写窗口的唯一入口（包内只有 `roleTracker` 把记录交给窗口；读仍只经 `cluster.StorageStalls`）。不落库，不新增持久化事实。
   - **日志**：只在状态变化时记一行（成立时 `warn`，解除时 `info`），带下面的全部参数；不逐条记录。

4. **码、参数与文案（ADR 0067）。** 定义在 `internal/server/messages`，因为只在 server 之间以带类型的 `code` 字段传递，不经过 readyz。带 `CLUSTER_` 前缀，与集群的其他码一致。门槛参数 `threshold_ms` 是选举超时 ÷ 1.25；`steps` 是 `RollingSteps` 给出的档位列表，由客户端按语言用「→」连接。
   - `CLUSTER_STALLS_EXCEED_TIER`，参数 `tier`、`election_timeout_ms`、`threshold_ms`、`log_write_max_ms`、`loop_late_max_ms`、`over_minutes`、`window_minutes`、`suggested_tier`、`steps`：
     - en：「In {over_minutes} of the last {window_minutes} minutes this member stalled longer than storage tier {tier} allows ({threshold_ms} ms): log writes up to {log_write_max_ms} ms, main loop up to {loop_late_max_ms} ms late. On each member in turn, change the storage tier and restart, going through {steps}.」
     - zh：「近 {window_minutes} 分钟有 {over_minutes} 分钟停顿超过档位 {tier} 能容忍的 {threshold_ms} 毫秒（写盘最长 {log_write_max_ms}、主循环晚到 {loop_late_max_ms} 毫秒）。请逐个成员更换存储档位并重启，依次换到 {steps}。」
   - `CLUSTER_STALLS_TIER_RECORDED`，参数 `tier`、`election_timeout_ms`、`threshold_ms`、`log_write_max_ms`、`loop_late_max_ms`、`over_minutes`、`window_minutes`、`recorded_tier`：本成员记录的档位已经不快于建议档位，只是还没有重启。
     - en：「In {over_minutes} of the last {window_minutes} minutes this member stalled longer than storage tier {tier} allows ({threshold_ms} ms): log writes up to {log_write_max_ms} ms, main loop up to {loop_late_max_ms} ms late. It already records {recorded_tier}, which covers that: restart this member.」
     - zh：「近 {window_minutes} 分钟有 {over_minutes} 分钟停顿超过档位 {tier} 能容忍的 {threshold_ms} 毫秒（写盘最长 {log_write_max_ms}、主循环晚到 {loop_late_max_ms} 毫秒）。已记录的 {recorded_tier} 能容忍，请重启本成员。」
   - `CLUSTER_STALLS_TOO_LONG_FOR_ANY_TIER`，参数 `tier`、`election_timeout_ms`、`threshold_ms`、`log_write_max_ms`、`loop_late_max_ms`、`over_minutes`、`window_minutes`、`limit_ms`（2400）：
     - en：「In {over_minutes} of the last {window_minutes} minutes this member stalled past {threshold_ms} ms, the longest more than any tier allows ({limit_ms} ms): log writes up to {log_write_max_ms} ms, main loop up to {loop_late_max_ms} ms late. Move its data directory to faster storage or a less loaded host.」
     - zh：「近 {window_minutes} 分钟有 {over_minutes} 分钟停顿超过 {threshold_ms} 毫秒，最长超过所有档位的上限 {limit_ms} 毫秒（写盘最长 {log_write_max_ms}、主循环晚到 {loop_late_max_ms} 毫秒）。请换更快的存储或负载更低的主机。」
   - 文案进 `ui/src/i18n/locales` 的 en/zh，受页面文案规则约束（`scripts/ui_copy_audit.mjs`：中文一条消息不超过 80 字，占位符按两字计，至多两句、一个「；」；英文不超过 240 字符）。它只说测得的停顿和下一步（`steps` 的最后一步就是最终档位）。更换档位的命令 `cluster-storage-tier --set` 和停止全部成员后加 `--offline` 一次换完的做法放不进这个长度，由 `cluster-status` 的集群级建议行和企业版 how-to「调整选举时间」给出；控制台的集群提示用企业仓库自己的文案（决策 6）。这改变了决定记录第 6 条的写法，见那里的说明。英文原文同时是 `messages` 里的 fallback，`cluster-status` 直接用它。

5. **只是提示，不改变服务。**
   - 告警不进 ADR 0109 的存活、就绪、业务准入与入口候选判定。公开的 `/healthz` 与 `/api/v1/readyz` 不变。
   - 理由：停顿是主机与存储的性质，摘掉一个成员不能让另外两个成员变快；三个成员共用一种存储时，按告警摘除会把它们全部摘掉。
   - 不自动更换档位：更换要逐个重启成员，并改变恢复目标（更慢的档位在 leader 真的故障后恢复得更慢），这是运维的决定。

6. **在哪里看到。**
   - **带令牌的 `/api/v1/healthz`**：`MemberAnswers` 增加 `storage_stalls`，告警成立时才有，字段为 `code`、`tier`、`recorded_tier`、`election_timeout_ms`、`threshold_ms`、`log_write_max_ms`、`loop_late_max_ms`、`over_minutes`、`window_minutes`、`suggested_tier` 与 `steps`（只有第一个码带）和 `since`（成立的时刻）。读本成员自己的窗口，不发请求。
   - **`cluster-status` 与控制台共用一条通道：注册监听上一个新的问答 `cluster-storage-stalls`。** 今天 `cluster-status` 不向其他成员问计时（它连数据库端口、探 readyz）；控制台读的 `ClusterObservation` 就是进程内运行的同一份 `cluster-status` 观察（`observeClusterStatus`）。
     - 新问答由成员凭本安装的成员身份发起，与 `ClusterMemberTimings` 用同一种客户端，答方只读自己的窗口快照和本安装记录档位的文件（用于第二个码），不读库。旧成员不认识这个问答，回答当作「未知」，与「没有告警」分开显示。
     - 观察对每个成员（包括它自己的 server）各问一次。`ClusterObservedMember` 带上每个成员的结果。数据库端口没有探到 open、或不知道注册监听地址的成员不问，记为未知。`ClusterObservation` 另带一个集群级的建议：能盖住各告警成员测得的最长停顿的档位，从告警成员正在运行的最快档位起给出每一步（`storagetier.ForMembers`），因为三个成员必须运行同一个档位；告警成员中有第二个码的（已经记录了更慢的档位、只待重启），取它记录的档位，不让它退回；没有档位盖得住时，集群级只说存储过慢。集群级建议在 server 一侧算出，控制台不再自己合并。逐成员的 `steps` 只按本成员测得的停顿算；三个成员的存储不同时，以集群级建议为准。
     - `cluster-status` 在有成员告警或答不上来时为每个成员写一行：告警写英文 fallback 文案，答不上来写 `unknown` 与原因，没有告警写 `none`；有成员告警时末尾给出集群级建议。全部成员都答复且没有告警时只写一行 `none`。
   - **控制台**：企业仓库的集群模块把每个成员的结果作为成员的一项检查（`MemberDTO.Checks`，名字 `storage_stalls`，级别 warning），把集群级建议作为 `StatusDTO.Notice`。检查按码本地化，用决策 4 的文案；集群提示用企业仓库自己的 `notice.storage_stalls`（参数 `suggested_tier`、`steps`：全部成员需要的档位与逐个成员重启的每一步）与 `notice.storage_too_slow`（参数 `limit_ms`），因为决策 4 的文案说的是一个成员测得的停顿。这一步随后在企业仓库实施。
   - **文档**：`docs/explanation/control-plane-cluster.md` 的角色记录一节说明这条告警与 `health` 的关系；API 参考的 healthz 字段随之更新，并重新生成 `aihelper/apidocs_gen.go`；`CONTEXT.md` 增加「存储停顿告警」词条。

7. **运维怎么处理。** 按告警给出的 `steps` 依次执行 `gpuworks cluster-storage-tier --set <档位>`，每一步都逐个成员重启（企业版 how-to「调整选举时间」里的步骤），或停止全部成员后加 `--offline` 一次换到 `suggested_tier`。
   - 两种时间能并存的条件是 `RollsWith`：较慢一方心跳间隔的三倍不超过较快一方的选举超时。从 `slow-storage`（选举超时 750 ms）出发，一步最远到 `@166ms`（心跳 249 ms × 3 = 747 ms），按 10 ms 步长是 `@160ms`。
   - 更远的建议（例如 `@190ms`）分两步，成员的告警写「依次换到 `@160ms` → `@190ms`」，最后一步就是终点；`cluster-status` 的集群级建议行写「every member needs storage tier `@190ms` … going through `@160ms` → `@190ms`; or stop every member and use `--offline` to go to `@190ms` at once」，运维一次就看到终点和两种做法。命令自己仍会检查并拒绝跨度过大的一步。
   - 换完重启后窗口清空，新档位下有新的证据才会再告警。
   - 第三个码没有档位可换，只能迁移存储或主机。

8. **三个成员的存储同时停顿、超过任何档位时，产品的承诺止于告警（2026-12-06 补充，产品负责人 2026-12-06 接受）。**
   - **情形：** 三个成员共用的存储（例如共享的网络存储）同时停顿，最长的停顿超过任何档位能容忍的上限（`LongestCoveredStall()`，2.4 s）。leader 收不到多数应答而让位，停顿期间没有能提交的 leader，资格确认也续不了期；停顿结束后还要一次选举并重新开放业务。这段时间里业务请求失败，进行中的流中断，中断多长取决于停顿多长，产品不给上限。
   - **这是环境的限制，不是缺陷。** 没有档位能盖住这样的停顿，摘掉或换掉哪个成员都不能让存储变快（决策 5）。产品在这种情形下的承诺到决策 4 的 `CLUSTER_STALLS_TOO_LONG_FOR_ANY_TIER` 为止：告警写明停顿超过 {threshold_ms} 毫秒、最长超过所有档位的上限，并指出下一步是换更快的存储或负载更低的主机。告警按决策 3 的窗口成立（15 分钟里有 3 个超过的分钟），只停顿一两分钟时不成立，停顿只记在角色记录的 `health` 里。
   - **验收怎么判：** 这种停顿里的业务中断不算产品失败；停顿结束之后业务怎样重新开放，仍按 [ADR 0109](0109-member-serving-state.md) 判。本补充只说超过任何档位的三成员同时停顿，不改变档位盖得住的停顿下的要求。

## 不采用的方案

- **由 leader 汇总所有成员的记录**：需要成员之间新的推送，而每个成员只要判断自己的存储。汇总放在读的一侧（`ClusterObservation`）。
- **借用升级状态的问答**（`enrollment.ClusterUpgradeResponse`，`ClusterMemberTimings` 用的那个）：答方每次都要读库里的升级标记，而且会让升级协议的回答带上与升级无关的事实。
- **成员路由**（`/_member/…`，模块经 `AskMember`）：进程内的 server 可以用，但 `cluster-status` 是另一个进程，没有成员路由的传输。注册监听两者都能用。
- **落库或写成员文件**：这是新的持久化事实，而 server 重启后几分钟内就能重新得出。
- **按告警关闭就绪或摘除入口**：见决策 5。
- **自动更换档位**：见决策 5。
- **让辅助程序新写一种记录或新字段**：`health` 已有所需的两个值，只需降低一个写出门槛（决策 2）。新记录或新字段还要动它与 server 之间的协议版本。
- **用 `slow_log_write` 计数**：见决策 2。
- **计入重启后的停顿，告警注明「重启之后」**（GWKS-790 的另一个选项）：见决定记录第 8 条。
- **按选举超时的倍数定启动后不计入的时长**：重放日志与加入集群的时间不随档位变；`standard` 下几倍选举超时只有几百毫秒，盖不住重启。
- **门槛等于选举超时**（只对真的超过选举超时的停顿告警）：安装检查不会建议的档位（例如测得 1.9 s 时的 `@150ms`）运行时却不告警，两处规则不一致。产品负责人 2026-12-05 选了 ÷ 1.25。

## 取舍

- 窗口按分钟计，最快 3 分钟成立（辅助程序启动或等待集群升级结束之后约 4 分钟）、15 分钟解除。比按记录逐条判断慢，但不会因为一次停顿就告警，也不会在门槛上来回翻。
- 判断建立在辅助程序的 `health` 上。辅助程序改了写法时告警会静默消失（失败时不告警），而不会误报。由 `role_events` 的解析测试和 soak 验收发现这种情况。
- 告警是逐个成员的。三个成员的存储不一样时，各成员的建议不同；集群级的建议取盖得住最长停顿的档位，这对较快的成员是多付的恢复时间。
- 只有一个跟随成员停顿时，告警照样成立，尽管单独这一个停顿不会让 leader 让位。它说明这台主机比档位假设的慢，换主之后它当上 leader 时就会让位。

## 代价（按 1000 节点 / 3000 实例）

- 每个成员一份固定 15 格的数组。每条 `health` 记录做一次解析、一次 O(1) 更新：平时每分钟最多 1 条，角色变化前后多几条。
- 不读库、不写库，与节点数和实例数无关：1000 个节点不会多出一次操作。
- 读取：
  - healthz 每次调用按时钟求值一次，再拷贝一个小对象。
  - 每次集群观察向每个成员多发一个注册监听上的 mTLS 请求，答方不读库。三个成员时就是三个请求。观察里的探测是一个接一个做的，所以一个不回答的成员会让观察多等一个探测时限（企业仓库的集群模块里是 2 s）。
  - `cluster-status` 由运维手动运行。控制台的观察由企业仓库的集群模块缓存 3 秒，所以页面开着时每个成员每 3 秒至多一个请求，页面关着时没有请求。

## 验证

- `storagetier`：`ForLongestStall` 的边界表（见决策 1），以及 `LongestCoveredStall() == 2400ms`。
- 窗口（注入单调时钟，不开库）：
  - 第 3 个超过的分钟成立，第 2 个不成立。
  - 1–2 个超过的分钟时保持原状态。
  - 没有任何记录时，读到第 15 个安静的分钟解除，第 14 个不解除。
  - 只有 `ack_gap` 或 `leader_gap` 超过的 `health` 不计为超过；只有 `loop_late` 超过的计为超过。
  - 缺字段或无法解析的记录不计入；没写进日志的记录照样计入。
  - 辅助程序在同一个 server 进程里再次启动时窗口保留。
  - 辅助程序启动后 90 s 内的超过的记录不计入，包括 60.5 s 到达的第一条间隔记录，即使凑满 3 个分钟也不告警；90 s 之后的照常计入。原地重启时重新算起；启动时刻随进程交给它的 `roleTracker`。现在的代码会对这些记录告警，所以这条测试在改动之前失败。
  - 等待集群升级期间与最后一次表示之后 75 s 内的记录不计入；之后的照常计入，不需要谁说“升级结束”。
  - 最长超过 2.4 s 时给第三个码；记录的档位已经不快于建议档位时给第二个码。
  - 状态只在变化时记一行日志。
- 线上格式：
  - healthz 的 `storage_stalls` 与新问答的字面 JSON。告警不成立时省略；第三个码时省略 `suggested_tier`。
  - 旧成员不认识新问答时，显示为「未知」。
- `cluster-status` 的成员行与集群级建议的黄金输出；`ClusterObservation` 的集群级建议。en/zh 文案与 i18n 检查。
- soak 验收：在 `slow-storage` 下几分钟内成立。按「三次选举的核对」里测得的停顿（日志写最长 2543 ms），建议是存储过慢（第三个码）；如果窗口里最长只到 2.25 s，建议是「最终需要 `@190ms`：依次换到 `@160ms` → `@190ms`」。soak 集群现在运行 `@160ms`（选举超时 2.4 s，门槛 1.92 s），按同样的停顿仍会告警。
- 辅助程序：`limitsFor` 的测试表改为日志写 599 不写、600 写（选举超时 750 ms）。
- `RollingSteps`：`slow-storage` → `@190ms` 是 `@160ms`、`@190ms`；`slow-storage` → `@160ms` 是一步；相邻每一步都满足 `RollsWith`。
- 门槛：停顿 600 在 750 下不算超过，601 算；整数比较没有浮点误差。

## 决定记录（2026-12-05）

1. **放在哪里**：新开 ADR 0125，不作为 ADR 0109 的补充（0109 讲成员服务状态，这条告警不改变服务状态）。
2. **触发门槛**（产品负责人）：最长停顿超过选举超时 ÷ 1.25，与 GWKS-751 的安装建议同一条规则；为此辅助程序降低日志写的写出门槛（决策 2）。
3. **信号范围**（产品负责人：先核对再定）：核对结果见下一节。计入本成员自己的日志写与主循环晚到两项，不计 `ack_gap` 与 `leader_gap`（决策 2）。
4. **窗口与滞回**：15 分钟里 3 个超过的分钟成立，连续 15 分钟没有才解除。
5. **通道**：注册监听上的新问答 `cluster-storage-stalls`。
6. **建议的写法**（产品负责人）：给出最终档位并写明步骤，例如「最终需要 `@190ms`：先 `@160ms`，再 `@190ms`（或 `--offline` 一次到位）」。实施时这一写法完整保留在 `cluster-status` 的集群级建议行；成员告警的文案受 80 字规则限制，只给出依次的档位（终点是最后一步），不写 `--offline`（决策 4）。产品负责人 2026-12-05 确认。
7. **可见范围**：公开的 `/healthz` 与 readyz 不带。readyz 决定入口的后端，告警不能让成员被摘掉。
8. **重启与升级中的停顿**（产品负责人，GWKS-790）：辅助程序启动后 90 s 内、本成员等待集群升级期间及之后 75 s 内的记录不计入（见决策 3；时长只盖住启动的重放与选举，不为盖住更晚的停顿而加长），之后的停顿照常计入（决策 3）。没有选择「计入，但告警注明是重启之后」：注明之后运维仍要自己判断要不要换档，而且每次滚动升级之后都会出现。也不在文档里叫运维忽略升级之后的告警。

## 三次选举的核对

材料：soak 集群（`slow-storage`，选举超时 750 ms，没有注入故障；10:00–10:04 有一次逐个成员的重启，三个成员仍都是 750 ms）三个成员在每次选举前 70 s 到后 5 s 的角色记录，只读取得；成员记为 m31、m30、m26。时间是主机时间。表里每个日志写的值注明它所在 `health` 记录的时段。

| 选举 | 当时的 leader | leader 一侧 | 跟随成员一侧 | 原因 |
|---|---|---|---|---|
| 09:34:33（m26 当选） | m30 | `loop_late late_ms=1580`，随后因 `higher_term` 让位；09:34:04–09:34:34 的日志写最长 1670 ms（09:34:09），最后一条 `slow_log_write` 是 09:34:27 的 597 ms | m26 `election_timeout`，`since_leader_contact_ms=1158`；m31 `839` | leader 的主循环晚到 1.58 s，超过选举超时，这段时间里没有心跳。此前 40 s（09:33:55）三个成员几乎同时出现约 2 s 的日志写 |
| 09:44:03（m30 当选） | m26 | 主循环正常（`loop_late_max_ms=4`）；`step_down reason=no_majority_contact`，两个跟随成员的应答都 1275–1279 ms 没到 | 覆盖选举的记录里，m30 日志写最长 2252 ms（没有对应的 `slow_log_write`，时刻不明），m31 1546 ms（09:43:47，失去联系前 13 s）；两者 `election_timeout`（m30 1382 ms，m31 1033 ms 与 877 ms 两次） | 很可能是两个跟随成员的日志写同时停顿，leader 收不到多数应答；但记录不能把停顿定位到那一刻。leader 的 `peer_io` 显示它一直在发（`send=75`），m31 却 1033 ms 没收到任何消息、主循环正常，这一点日志写解释不了，也可能是网络。09:33:55 三个成员同时约 2 s 的日志写并没有引起选举 |
| 10:08:26（m30 当选） | m31 | `loop_late late_ms=1853`，`step_down reason=no_majority_contact`（`since_check_ms=1928`）；选举前 26 s 里自己的日志写最长 254 ms（再往前一分钟是 1610 ms） | m30 日志写最长 2543 ms，m26 1576 ms；两者 `election_timeout`（1371、1130 ms） | leader 的主循环晚到 1.85 s，超过选举超时 |

- 三次里两次由 leader 的主循环晚到引起，一次很可能由日志写引起、也可能是网络。两次主循环晚到都没有同时的 `slow_step`，说明循环不是忙在某一步上，而是没有轮到（进程没被调度，或阻塞在某个系统调用里，包括写盘）；角色记录分辨不出是哪一种。10:08:26 那次 leader 自己选举前 26 s 的日志写最长 254 ms，不是写盘；09:34:33 那次排除不了。两项都计入，所以无论哪一种，告警的结论相同。
- `health` 记录：09:12–10:12 每个成员 63–71 条（`interval` 53–59 条，`role_change` 5–12 条，后者含 10:00–10:04 重启带来的），其中 `log_write_max_ms ≥ 600` 的 59–68 条，`≥ 750` 的 59–67 条（只统计了日志写，没统计主循环晚到）。几乎每分钟都超过，所以告警在几分钟内成立。日志写落在 600–750 ms 之间的只有 0–1 条，所以降低辅助程序门槛对这台集群的结论没有影响，但在不那么慢的存储上会影响。
- 三次选举前后的记录里最长的日志写是 2543 ms，比背景里引的 1.9 s 长（整小时的最大值没有统计）。按决策 1，它超过 2.4 s，没有档位能盖住；按窗口里的最大值，这台集群会得到第三个码，而不是一个档位。主循环晚到最长 1853 ms，需要 `@160ms`（2.4 s ≥ 1853 × 1.25 = 2316）。
- 计入哪几项因此定为：本成员自己的日志写与主循环晚到（决策 2）。`ack_gap` 与 `leader_gap` 在这三次里都是别的成员停顿的结果，不计入。如果 09:44:03 那次其实是网络，两项计入的测量都看不到它；网络不属于存储档位的问题，这条告警不覆盖。

## 后果

- 运行中的集群在日志写或主循环的停顿常常超过本档位能容忍的时长时给出带码的告警、最终档位和每一步，运维不必从角色记录里推算。
- 安装建议与运行时建议出自同一个函数，不会给出两种答案。
- 企业仓库需要三处后续变更：辅助程序降低日志写的写出门槛，`clustercli` 改用 `storagetier.ForLongestStall`，控制台显示这项检查和集群级建议。后两处在开源版本号升级之后。
