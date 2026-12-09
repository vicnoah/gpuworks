# 控制面集群的行为与边界

本文说明三成员控制面集群在成员故障时怎样表现，以及这一版不做什么。

社区发行版不含集群运行时，也没有集群命令：集群引擎留在本仓库的 `dqlite` 构建标签后，默认构建不编入。安装命令、数据库辅助程序 `gpuworks-dqlite` 及其原生构建由带集群运行时的发行版提供，安装步骤见该发行版的文档。

## 组成

- 三个成员各运行一个 `gpuworks` server。server 是纯 Go 程序；数据库由它启动的辅助程序 `gpuworks-dqlite` 承载，三个辅助程序之间用成员证书做双向 TLS，复制同一个数据库。
- 三个成员都是投票成员，写入需要其中两个确认。
- 用户和 agent 只访问一个稳定入口（负载均衡或 keepalived VIP）。成员地址不是受支持的入口。
- 默认构建和 macOS 仍是单个 SQLite 节点，不加入集群。

## 故障时的行为

- **失去一个成员**：其余两个继续服务。入口应当依据 `GET /api/v1/readyz` 把请求转给返回 200 的成员。
- **入口的健康检查**：`/api/v1/readyz` 按成员此刻的状态立即回答，不等资格确认续期。资格确认按集群的存储档位（`gpuworks cluster-status` 输出里的「存储档位」）续期；剩余时间少于这个档位的就绪余量（`standard` 5 秒，`slow-storage` 7 秒）时，readyz 回 503 `proof_headroom`，成员健康检查的 `business_ready`、`entry_candidate` 同为 false，业务照常处理：这个成员快要停止接纳，入口应在余量之内把它摘掉。例行续期不会让剩余时间跌进余量，包括慢存储上一次失败后重试的续期。所以入口检查的 `fall × inter` 不超过余量减 1 秒。readyz 回答时不读数据库，各档位的检查超时都是 2 秒。参考值：

  | 档位 | HAProxy | keepalived `vrrp_script` |
  |---|---|---|
  | `standard` | `inter 2s fall 2 rise 2`，`timeout check 2s` | `interval 2`、`fall 2`、`rise 2`、`timeout 2` |
  | `slow-storage`（含 `slow-storage@<延迟>`） | `inter 2s fall 3 rise 2`，`timeout check 2s` | `interval 2`、`fall 3`、`rise 2`、`timeout 2` |

  readyz 报告的业务库读取由成员在后台做，用它自己的数据库连接，不排在业务的连接后面；每次以档位的续期时限为限（`standard` 1.5 秒，`slow-storage` 5 秒），超过时 readyz 回 503 `request_deadline`，最近一次读取失败时回不带代码的 503。没超过时限的慢读取不让 readyz 变 503，`fall 3` 让慢存储上一次卡顿不摘掉成员。

  失去多数的成员由它自己的数据库节点判定：节点因收不到多数的回答而让位，或没有 leader 超过 max(选举超时, 2 秒)（`standard` 与 `slow-storage` 2 秒，`slow-storage@160ms` 2.4 秒，`slow-storage@200ms` 3 秒）时，readyz 立即回 503 `no_known_leader`，每次都在 2 秒内回答。另两个成员都停掉时，留下的原 leader 在一到两个选举超时后让位（`slow-storage` 0.75–1.5 秒，`@160ms` 2.4–4.8 秒），原 follower 或被切进少数派的 follower 在一到两个选举超时后开始竞选、再过上面的保持时间（`slow-storage` 2.75–3.5 秒，`@160ms` 4.8–7.2 秒；有慢写进行中时再加上那次写的时长），入口随后在 `fall` 次检查内摘掉它。慢存储上只停一个成员时，leader 也可能因一次慢写而让位，在新 leader 选出之前短暂回 `no_known_leader`；只要短于 `fall × inter`，入口不摘它。不投票的成员（stand-by、spare）不受影响。日志里记一行 `this member's database node knows no leader; readyz answers no_known_leader`，恢复时记 `this member's database node knows a leader again`。它的对等方都不回答它，没有答复的续期不再延续它的资格确认：`standard` 上次成功后约 10 秒、`slow-storage` 约 22 秒起 readyz 回 `proof_headroom`，约 15 秒、约 29 秒时业务关闭，此后只有一次成功的续期能重新开放。共用存储卡顿时对等方照常回答，没有答复的续期仍延续资格确认，最多到上次成功后 4 个资格确认窗口（`standard` 60 秒，`slow-storage` 116 秒），卡顿不让入口池整体被摘。推导见 [ADR 0109](../adr/0109-member-serving-state.md) 决策 10 与决策 14。
- **失去多数成员**：剩下的成员拒绝管理写入，返回 503；不会缩小成员集合来继续写。
- **复制库里的设置在每个成员上生效**：数据保留、请求追踪导出、镜像拉取的源规则、同步组与代理存在复制数据库里，经任何成员保存都对三个成员生效。保存它的成员立即按新值做，其余成员最多 5 秒后跟上：按新的保留期清理本成员的日志、指标与请求记录，按新的配置导出追踪，按新的规则拉取。读不到数据库时，数据保留与追踪导出沿用正在生效的值，不退回默认值；拉取设置读不到时这次拉取规划失败、稍后重试，不会退回直连。成员启动或换主时读不到这些设置，也不会把默认值写回复制库。经任何成员吊销的 API key、改过的 key 授权范围和停用的用户，在其他成员上最多 5 秒后也按新状态处理。仍写在成员自己 `server.yaml` 里的设置（监听地址、更新通道与自动检查、用量上报、出站策略）只写进当时 leader 所在成员的文件，leader 换到别的成员后不跟着走。
- **调度跟随数据库 leader**：只有持有数据库 leader 的成员运行调度和控制循环；leader 变化后由新的 leader 接手。没有单独的调度租约。新的 leader 接手时调度代际前进；原 leader 还没停下的放置（新副本的实例；多节点或 PD 部署因节点丢失、排空、自动重选或定时扩缩容而换到的节点）写入时按它自己的调度代际核对，代际已变就整体不提交，它为这次放置向云平台预留的卡随之释放，副本由新的 leader 放置，同一张卡上不会出现两个副本；被拒的定时扩缩容与领导者中途停下的定时动作一样，这一次不记失败、也不再执行（[ADR 0109](../adr/0109-member-serving-state.md) 决策 2）。
- **业务由数据库 leader 所在的成员提供**：其他成员收到业务请求（管理接口、控制台、`/v1` 推理、agent 接入）后，经成员之间的双向 TLS 通道原样转给它，所以经入口访问时落在哪个成员上结果都一样。`/healthz` 和 `/api/v1/readyz` 由收到请求的成员自己回答；`/healthz` 在成员业务关闭时也回 200，只是不带节点数和连接数（见 [API 参考](../reference/api.md)）。暂时观察不到 leader 的成员对业务请求回 503，没有任何内容被提交，客户端可以重发；入口不重放已经发出的请求，只在连接建立失败时改连别的成员。观察不到 leader 的成员 readyz 不因此改变，因为选举期间每个成员都观察不到 leader；只有本成员的数据库节点判定失去多数时 readyz 才回 503 `no_known_leader`（见上面「入口的健康检查」）。
- **到 leader 的成员通道不通的成员不就绪**：不是 leader 的成员每 2 秒经成员通道探测一次观察到的 leader（超时 2 秒，不随存储档位放大），连续 2 次失败（连不上、超时、leader 在这条通道上不接纳本成员）后；只是连接被拒绝或被重置的一轮（leader 进程被杀死时的样子），还要等到第一次失败之后一次选举的时长（3 秒，随存储档位放大），免得选举期间所有成员一起不就绪，`/api/v1/readyz` 和业务请求都立即回 503，拒绝代码 `leader_unreachable`，不再把业务转过去挂住；这同一次判定也结束它中转的 agent 会话，只结束一次（但不早于这一轮第一次失败的探测开始之后一次选举的时长；默认档位丢包时就是判定那一刻，较慢的档位上晚于判定），agent 经入口重连到能到达 leader 的成员（leader 被杀死后的选举期间看到新 leader 时不结束，中转自己把会话接过去）；观察过期不算看到新 leader：成员被切到少数派、自己已经观察不到任何 leader 时，照旧探测它最后观察到的 leader（不据此测时钟），判定与结束中转会话都照常，新的 agent 连接回 503 `no_known_leader`，只有 `readyz` 在没有已知 leader 时保持原样；判定时它到 leader 的全部连接被关闭，经这条通道转发、回应还没有开始的请求得到 503 `leader_unreachable`（带 `Retry-After`），回应已经开始的流被截断；一次失败的探测只关空闲连接。成员通道两端的连接另有与数据库成员连接相同的 keepalive（空闲 1 秒后每秒一次探测，3 个探测没有回答就由内核关闭，随存储档位放大），所以切断之后，已经发出、在等回答的转发通常在约 4 秒内就得到同样的 503，不等客户端超时；对端只是读得慢的连接不受影响。转发失败时记一行 `request not forwarded to the leader`（客户端已经离开时也记）。通道不通期间新的 agent 连接同样回 503；本成员带鉴权的 `/api/v1/healthz` 里 `business_ready`、`entry_candidate` 为 false，升级进度里业务开放为 false。探测成功 1 次即恢复。leader 和能到达它的其他成员不受影响，所以入口只摘掉这一个成员。日志里记一行 `route to the database leader is down`（`connections_closed` 是判定时关闭的连接数），恢复时记 `route to the database leader carries again`。依据见 [ADR 0106](../adr/0106-follower-readiness-follows-the-forward-path.md)。leader 那一侧不等这个成员：经成员通道中继到它的 agent 会话，leader 每秒在会话自己的连接上 ping 一次，3 秒没有回答就结束会话（日志 `relayed agent session stopped answering on the member route`，`agent disconnected` 一行 `reason=relay_lost`），数据通道随之关闭，上面回应还没有开始的推理请求立即得到可重试的 503（回应已经开始的流被截断，不会重试），之后到来的请求在至多 5 秒内等这个节点经别的成员重连。agent 的数据通道经这个成员转发、控制连接却走了别的路时（入口按连接分配），会话本身不受影响，leader 按自己到转发成员的这一段连接判断这条当前数据通道：每秒 ping 一次，ping 有回答、从这条通道读到了字节，或转发成员的内核在 1.5 秒内确认过（成员通道的 keepalive 让空闲的连接每秒确认一次）都算活着，一次 ping 之后满 3 秒这些都没有就关闭它（有进展时 3 秒从那时重新算起，ping 在等回答时每秒看一次），这一段切断之后至多约 4.5 秒；agent 到转发成员那一段慢或停住不由这里判断，留给 agent 的 keepalive（日志 `relayed data lane stopped answering on the member route`），上面回应还没有开始的推理请求得到可重试的 503，并经控制连接通知 agent 立即重拨数据通道（agent 一侧记 `the server found the data lane dead; dialing a new one`），之后到来的请求在至多 5 秒内等新的数据通道；数据通道不经这个成员的 agent 不受影响。依据见 [ADR 0110](../adr/0110-session-migration.md) 决策 10。
- **成员通道的地址跟随当前成员**：每个成员经成员通道转发时用的对端地址，取自它最近一次资格确认的成员列表（成员数据库地址的端口加 1），每 0.5 秒对照一次：之后加入的成员（离线恢复的种子再接纳新成员、扩容、替换成员）在本成员下一次资格确认后即可接收转发，换了地址的成员改用新地址并关闭到旧地址的连接，离开的成员不再出现在路由里；列表与路由一致时什么都不改，已有连接保留。资格确认过期（存储停顿）期间路由保持原样。路由有变化时记一行 `member routes follow the confirmed membership`（`added`、`moved`、`removed` 是成员 id）。不需要为此重启成员。
- **时钟与 leader 相差太大的成员不就绪**：不是 leader 的成员在每次经成员通道探测 leader 时，用 leader 回答里带的墙上时间测一次本成员时钟与 leader 的偏差（往返超过 1 秒的样本丢弃），取最近 5 次探测里样本（至少 3 个）的中位数；已有的结论在样本不足以重新判断时保持，但最多保持 3 次探测：连续 3 次探测没有重新取中位数、或都没有样本（例如往返在 1 秒到探测超时之间，或 leader 的回答不带时钟头）时忘掉，成员照常开放，并记一条警告；隔一次有一次样本时结论保持不变。偏差超过 5 秒记一条警告；超过 30 秒（登录票据有效期 60 秒的一半）后，`/api/v1/readyz`、agent 接入和业务请求都立即回 503，拒绝代码 `clock_skew`，产品码 `CLUSTER_CLOCK_SKEW`，带 `Retry-After: 2`，带鉴权的成员健康回答里 `business_ready`、`entry_candidate` 为 false，升级进度里业务开放为 false；回到 5 秒以内才恢复。leader 是参照，自己从不因时钟拒绝；`/healthz` 不受影响，带鉴权的成员健康回答里的 `clock_offset` 给出偏差、不确定度、参照的 leader 和状态。leader 自己的时钟与多数成员的偏差、以及据此自动交出 leader，目前不做。依据见 [ADR 0109](../adr/0109-member-serving-state.md) 决定 12。
- **向不能提交写入的成员发写请求**：返回 503，没有任何内容被提交，客户端可以重发。
- **数据库 leader 正在做检查点**：数据库 leader 整理预写日志（检查点，或 SQLite 重建 WAL 索引，两者占用同一把锁）期间，收到的语句在执行之前就被拒绝（`SQLITE_BUSY`，`checkpoint in progress`）。被这样拒绝的语句没有执行，所以 server 在同一个连接上重发它，`BEGIN` 与 `COMMIT` 也一样，读和写都是如此（包括读取仲裁快照的连接），所在的事务不受影响。重发的总时长随存储档位：取本档位最长的选举计时，至少 1 秒（`standard` 1 秒，`slow-storage` 1.5 秒）。超过这个时长仍被拒绝时调用失败，管理接口回 503，产品码 `CLUSTER_DATABASE_CHECKPOINT_BUSY`，参数是被拒绝语句的第一个词（`statement`）、发送次数（`attempts`）和已等待的毫秒数（`waited_ms`）；没有任何内容被提交，客户端可以重发。调用方取消时等待立即结束。成员停止的截止时间不截这段等待：语句已经连在 leader 上（[ADR 0112](../adr/0112-server-unit-kill-mode-mixed.md) 决策 9）。数据库的其他忙的回答（例如写者被占用超过节点的忙等时间）来自已经执行过的语句，不重发。
- **成员尚未开放业务**（刚启动、与多数失联，或材料尚未校验完成）：业务请求和 `/api/v1/readyz` 都返回 503，正文是 `member business service is not ready`，带 `Retry-After: 2`。
- **控制面恢复后 agent 多快重连**：成员关闭、正在停止、观察不到 leader 或到 leader 的成员通道不通时，给 agent 接入（`/api/v1/agent/connect`，WebSocket 升级之前）的 503 都带下表的拒绝代码，状态会自己结束的还带 `Retry-After`（一般是 2 秒，集群升级期间是 5 秒）；`member_revoked`、`cluster_identity_conflict`、`target_not_current` 要运维处理才会结束，不带 `Retry-After`。agent 的控制通道和数据通道这样重连：
  - **收到带 `Retry-After` 或拒绝代码的 503 或 429**：按 `Retry-After` 等待（只带拒绝代码时按 2 秒），不少于 1 秒、不多于 10 秒，再加至多一半的随机量（所以最长 15 秒），并把退避从头算。上面三个要运维处理的代码不在此列，见下面最后一条。
  - **server 接受了（回了注册确认）并服务了至少 10 秒的会话断开**（例如 leader 换了）：在 0 至 1 秒内随机选一个时刻重连，退避从头算，不管之前的停机让退避涨到了多少。注册后不到 10 秒就被断开的会话按退避逐级拉长，所以接受了又立刻断开的 server 不会被连续重拨。
  - **连接得不到控制面的回答**（没有 HTTP 回答：拒绝连接、复位、超时、TLS 失败；或入口自己回的、两个头都没有的 5xx）：上一个被服务过的会话断开后的 10 分钟内，等待依次取 1、2、4、5、5……秒的后一半里的随机值，即至多 5 秒；10 分钟足以覆盖全部停机后错峰启动、逐个替换成员和集群升级的关闭窗口，超过之后说明控制面不是在重启，而是长期不在（地址变了、被撤掉），回到通常的 1、2、4……30 秒，免得整个机群一直每几秒探测一次。从没被服务过的 agent 也按通常的序列。
  - **控制面回答了并拒绝，却没说何时再来**（401/403 这类鉴权拒绝及其他 4xx；上面三个要运维处理的代码，即使带了 `Retry-After`；带 `Retry-After` 或拒绝代码的其他 5xx）：通常的 1、2、4……30 秒，被服务过的会话断开后的 10 分钟内也一样，不缩短到 5 秒；握手里 node token 被拒绝仍等 5 分钟。

  `/api/v1/readyz` 在时刻 T 转为 200 之后，agent 多久重新连上取决于入口：
  - **直连成员或 keepalived VIP**（agent 的连接直接到达成员，成员的 503 原样到 agent）：在大约一个 `Retry-After` 内，一般 T 之后 2 至 3 秒，集群升级结束后 5 至 7.5 秒。
  - **按 readyz 摘除成员的负载均衡**（例如 HAProxy `inter 2s fall 2 rise 2`）：全部成员都不就绪时，入口把它们都摘掉，agent 只得到复位或入口自己的 503，收不到成员的 `Retry-After`。入口要在连续 `rise` 次检查成功（上例约 4 秒）后才把成员放回，agent 再在至多 5 秒内连上，所以是 T 之后至多“入口放回成员的时间 + 5 秒”，上例约 9 秒。上一个被服务过的会话断开超过 10 分钟的 agent，以及从没连上过的 agent，最多还要多等一个 30 秒的退避。

  数据通道在退役通知后的约 3 秒里对 503 快速重试（[ADR 0096](../adr/0096-inference-streams-survive-a-session-move.md)），比 `Retry-After` 更快，这段时间里以它为准。agent 只看这两个头在不在，以及代码是不是上面三个要运维处理的，不依赖其他代码的取值。server 对 agent 接入没有准入限流：控制面恢复时整个机群的注册在上面的时间窗里摊开，没有更多的削峰。server 主动拨号（`server_dial`）的 agent 不拨出，不受影响。
- **成员启动时数据库暂时答不上来**：另一个成员正在恢复，或全部停机后错峰启动时，数据库对成员启动时的读取（身份与表结构、扩展模块的表结构、维护阶段、对加入时收到的目录包的数据库引用；读这些包本身的文件不在此列）可能回答忙（`SQLITE_BUSY` 及其恢复中的变体）或中断（`SQLITE_INTERRUPT`）。成员不退出，业务保持关闭（`/api/v1/readyz` 回 503），间隔逐步拉长到 5 秒重新读取，读到后照常开放业务；日志里先记一行 `cluster database cannot answer this member's startup read yet`，仍在等待时每 30 秒再记一行，带读取的步骤（`step`）、已尝试次数、已等待时长和原因，读到之后记一行 `cluster database answered this member's startup read after waiting`。失去多数时同样等待，不缩小成员集合。数据库损坏、表结构或集群身份不符仍让 server 拒绝启动。
- **成员为什么拒绝了请求**：上面这种 503，以及 leader 对未被接纳的成员转来的请求所回的 403，都带响应头 `X-Gpuworks-Refusal`，值是下表中的一个代码；状态会自己结束的 503 另带 `Retry-After`。它在鉴权之前给出，只含代码，不含地址和身份。带令牌的 `GET /api/v1/healthz` 在出现过拒绝之后多一个 `business_refusals` 字段，按代码给出进程启动以来的次数。两者是给运维和采集工具看的诊断信息，代码可能随版本变化，不要让客户端依赖它们；本产品的 agent 只看这个头是否存在、代码是否是 `member_revoked`、`cluster_identity_conflict`、`target_not_current` 之一（见上面“控制面恢复后 agent 多快重连”），这三个代码的含义不会改变。

  | 代码 | 含义 |
  |---|---|
  | `no_business_generation`、`generation_changed`、`no_business_handler` | 成员的业务处理还没装上，或在请求途中被撤下 |
  | `cluster_upgrade` | 集群升级期间业务关闭 |
  | `proof_missing`、`proof_expired`、`proof_stopped`、`proof_run_canceled`、`proof_canceled`、`proof_not_eligible` | 成员当前没有有效的资格确认 |
  | `member_revoked` | 数据库拒绝了这个成员的接纳：它已被撤销 |
  | `cluster_identity_conflict` | 数据库属于另一个集群，或它的协议版本与这个程序的不同 |
  | `sessions_not_routable`、`target_not_current` | 成员不能接收会话调用，或它的目标版本不是当前版本 |
  | `no_known_leader`、`not_the_leader`、`leader_unreachable` | 最近几秒没有观察到 leader，或本成员的数据库节点判定失去多数（这时也出现在 `/api/v1/readyz`）；转来的请求到了不是 leader 的成员；转给 leader 失败，或到 leader 的成员通道被判定不通（这时也出现在 `/api/v1/readyz`） |
  | `clock_skew` | 本成员的时钟与 leader 相差超过 30 秒（产品码 `CLUSTER_CLOCK_SKEW`，也出现在 `/api/v1/readyz`），回到 5 秒以内后自动恢复 |
  | `forward_peer_unidentified`、`forward_not_ready`、`forward_peer_undecided`、`forward_peer_not_admitted` | leader 一侧：转发方没有成员证书；成员通道未就绪；对转发方的资格得不到答复；转发方未被接纳（403） |
  | `stopping` | server 进程，或接纳这个请求的业务代际，正在停止；不计入 `business_refusals`，因为回答它的进程或代际正在离开，之后没有人读这个计数 |
  | `proof_headroom`、`request_deadline` | 只出现在 `/api/v1/readyz`：资格确认的剩余时间少于就绪余量（成员快要停止接纳）；后台的业务库读取超过了档位的时限 |
  | `other` | 表中没有的原因 |
- **成员为什么关闭了业务**：成员关闭业务接纳时，在日志里留一行 `closed business admission`，其中 `caller` 是下表中的一个原因，`first_of_period` 说明它是不是这一段关闭期的第一次。同一段关闭期里每个原因只记一行；成员已经关闭之后，资格确认自己的失败不再记这一行，而是记在 `candidate material proof failed while business admission is closed` 里。恢复时记一行 `candidate material proof succeeded after business admission closed`，其中 `close_callers` 是这段时间里出现过的原因个数。`caller` 的值只会是表里的词，不含函数名和行号；按旧形式（例如 `caller=app.(*materialEligibility).Reprove:422`）匹配日志的采集脚本需要改成匹配这些词。与拒绝代码一样，它们是诊断信息，可能随版本变化。

  | `caller` | 含义 |
  |---|---|
  | `proof_failed` | 一次资格确认得到了否定结论，或者得到的答复无法归类 |
  | `proof_expired` | 上一次资格确认的有效期用完了 |
  | `proof_canceled`、`proof_context_ended`、`proof_run_canceled` | 进行中的资格确认被取消；在窗口结束前就结束了；或者超出了窗口，但此前没有成功过的证明，或者有过拒绝；确认还没开始，后台任务就结束了 |
  | `proof_stopped`、`member_stopping` | 资格确认的后台任务被停止；成员正在停止自己的业务 |
  | `transport_refresh_refused`、`writer_refused` | 成员间连接的资格刷新得到了否定结论；数据库拒绝了一次写入，成员已不被接纳 |
  | `member_absent`、`own_origin_changed`、`origin_registered` | 成员不在观察到的成员名单里；成员的登记地址与已登记的不一致；有成员登记了变化后的地址 |
  | `material_probe_rejected`、`material_startup_rejected`、`material_check_rejected`、`material_pass_rejected` | 关键文件的检查得到了否定结论：对已发布清单的探测、启动后的第一轮同步、对已安装文件的定期检查、一轮同步 |
  | `other` | 表中没有的原因 |
- **存储短暂卡顿**：成员凭自己最近一次确认过的成员资格接纳请求。确认由后台每隔几秒续期，单个请求不等待它，所以几秒的存储卡顿不会因为授权拒绝或拖慢请求。续期得不到答复（存储卡顿、超时、找不到数据库 leader）时，只要其他成员中至少一半仍回答本成员，成员就继续接纳请求，距上一次成功确认开始满 4 个资格确认窗口（`standard` 60 秒，`slow-storage` 116 秒）仍未续上才关闭业务；与其他成员都断开的成员在一个窗口（15 秒、29 秒）用完时关闭（[ADR 0109](../adr/0109-member-serving-state.md) 决策 11）。向其他成员同步关键文件的一轮如果超时、找不到数据库 leader，或者一时得不到多数成员的应答（例如一个成员停机、另一个暂时拒绝），同样不关闭成员；文件与已校验的内容不一致、缺失或读不出才关闭。成员自己的关键文件在停机时被命令改写（例如 `gpuworks cluster-storage-tier --set` 改写 `cluster-enrollment/config.json`）时，重启后第一次检查按这种否定结论关闭；同一轮同步随即重新发布，发布提交的那一刻再关闭一次在旧发布上做的资格确认，此后开始的资格确认不受它影响，所以业务在下一次资格确认之后就重新开放。关键文件方面，只有否定结论关闭成员：收到其他成员送来的新文件、装上新发布的文件、发布自己的新清单都不关闭，新字节只加在已确认的字节旁边，不替换它们；其他成员的下一次资格确认按新的发布核对。数据库刚引用、还没有成员发布过的模型图标不算缺失：登记模型的成员先写下图标，其余成员要等它下一轮同步才收到，这段时间成员照常服务（[ADR 0095](../adr/0095-material-references-bind-through-publication.md)）。评测的请求明细也是这样：跑评测的成员每完成一个点位先写下明细文件，其余成员要等它下一轮同步才收到，收到之后还要等自己下一轮同步才把它列进自己的清单；资格确认逐个来源核对，某个来源的清单还没列出的明细对这个来源是待复制，两段时间都不关闭成员。来源发布时一时不可达、被跳过的成员也是这样：它恢复后回答 `MATERIAL_MANIFEST_NOT_RECEIVED`，而集群库里没有它对这份清单的回执，来源就把它当作待复制，与不可达同样不关闭，同一轮的完整同步把文件补给它。确认时逐个问完所有成员再下结论，任何一个成员的否定结论都会关闭来源。其他成员拒绝确认时，日志写明接收方的码：

  | 码 | 接收方发现了什么 |
  |---|---|
  | `MATERIAL_MANIFEST_NOT_RECEIVED` | 从来没收到过这份清单：清单本身没有索引行，或所列某个文件没有索引行、路径上也什么都没有。有回执的成员这样回答（丢了确认过的字节）时关闭来源 |
  | `MATERIAL_MANIFEST_NOT_CURRENT` | 收到过但对不上：字节缺失或不同、主密钥不同、清单指针或成员关系不符、数据目录不可用 |
  | `MATERIAL_MANIFEST_INTERRUPTED` | 检查没得出结论就停了（还没开始接收、拿不到授权、数据库或连接中断），按不可达处理 |
  | `MATERIAL_MANIFEST_REFERENCES_NOT_PORTABLE`、`MATERIAL_MANIFEST_INSTALL_FAILED`、`MATERIAL_MANIFEST_NOT_INSTALLED`、`MATERIAL_MANIFEST_CHANGED_DURING_CHECK` | 数据库引用没有指向受管路径；装不上清单里的文件；装好的文件与清单不符；检查的内容在回答前变了 |
- **资格确认用完而没有否定结论时，业务代际保留一个资格确认窗口**：资格确认的有效期用完、而最近一次确认没有得到否定结论（例如续期正卡在存储上）时，成员不撤下业务：agent 会话与它们的数据通道、成员之间的通道与后台工作照常保留，只停下调度与控制循环。这个窗口里（`standard` 15 秒，`slow-storage` 29 秒）它不接纳业务：业务请求、新的 agent 接入与 `/api/v1/readyz` 回 503，拒绝代码是 `proof_expired`，其他成员转来的请求同样如此；管理写入被拒绝，agent 的上报照常落库。期间一次续期成功，业务立即恢复，不重新装配，控制循环重新开始；没有答复的续期既不恢复业务，也不撤下；得到否定结论、出现别的关闭原因、成员停止，或窗口用完，就与以前一样撤下业务、之后重新装配。撤下时先停止接纳新请求；已经接纳的请求（含转发到实例的推理流）最多再跑 5 秒，期间 agent 会话保留；仍未结束的被截断，还没开始回答的得到 503、拒绝代码 `generation_changed` 与 `Retry-After`。成员停止时同样排空这 5 秒：进程停止时监听器自己的 5 秒关闭与它同时开始，两者不相加，之后停下业务在 10 秒内完成（[ADR 0112](../adr/0112-server-unit-kill-mode-mixed.md)）。日志里分别有 `material proof ran out with no verdict`、`material proof is valid again inside the grace window` 与 `material proof grace window ran out` 各一行（[ADR 0109](../adr/0109-member-serving-state.md) 决策 9）。
- **成员被撤销或失联之后**：
  - 写入：已被撤销的成员即使仍能连到数据库 leader，写入也在提交前被拒绝，随后它关闭自己的业务；与多数失联的成员本来就提交不了。检查本身失败（写入权被占用、找不到 leader、连接中断、超时）不算拒绝，原样返回给调用方。决定成员资格本身的写入、向空数据库载入备份或导入数据、以及 server 启动时自己的工作不经过这项检查。
  - 读请求和推理请求：数据库答复该成员已被撤销时，成员立即关闭；后台的资格确认被拒绝之后，它上面的请求得到 503，拒绝代码是 `member_revoked`（先由被拒绝的写入关闭、或进程刚重启时，在下一次确认被拒绝之前的几秒里代码是 `proof_missing`）；后台的资格确认在上一次开始后一个节拍（`standard` 5 秒，`slow-storage` 10 秒）开始下一次，所以没有写入的成员通常也在撤销后几秒内关闭。只有针对本成员自己的拒绝才立即关闭它：别的成员被撤销、集群处于不提供服务的维护阶段，都不会让它立即关闭。这一版没有撤销或移除单个成员的命令：撤销只发生在从备份恢复时，恢复出来的是只有一个成员的集群，其余成员重新加入，所以不会出现“已被撤销、却仍在数据库成员集合里”的成员。续期一直得不到答复时，只要其他成员仍回答它，最长到上一次成功确认开始后的 4 个窗口（60 秒、116 秒），与其他成员都断开时一个窗口（15 秒、29 秒）用完就关闭；这段时间里它按最后看到的数据应答。日志里怎么看，见[排障指南](../how-to/troubleshooting.md#控制面集群的成员拒绝请求)。
  - 成员之间的连接：凭一个资格确认窗口（15 秒、29 秒）内确认过的成员名单接纳；确认不了时最长沿用到 4 个窗口（60 秒、116 秒），与成员自己接纳请求的上限相同；因此存储卡顿期间被撤销的成员，最长 4 个窗口内仍会被其他成员接受。提交撤销的那个成员立即丢弃名单。已经建立的连接只在建立时核对一次。

## 边界

下面这些是这一版的限制。

- **进行中的流不续传**。故障切换时，已经打开的流式回答、镜像或模型传输随持有它的成员断开；客户端需要重新发起。请求被转发之后发生的失败不会被重试。
- **leader 变化时 agent 保持连接，进行中的推理请求跑完为止，其余的流中断**。agent 的连接留在接受它的成员上，由该成员把它接到 leader；leader 换到另一个成员后，这个成员改接到新的 leader，agent 只会再收到一次完整的期望状态。已经在转发的推理请求（`/v1`）留在原来的数据通道上照常跑到结束：原来的 leader 不再在这条通道上开新的流，等上面的推理流全部结束才关闭它，agent 同时向新的 leader 重新建立数据通道（[ADR 0096](../adr/0096-inference-streams-survive-a-session-move.md)）。这要求 agent 开着数据通道（默认如此）且不是 `server_dial` 接入；更早版本的 agent、`--data-lane=false` 与 `server_dial` 的节点上，进行中的推理请求仍然中断。切换的这段时间（实测约一秒到数秒）节点可能短暂显示为连接中，新到的推理请求可能返回 503，等待回答的调用和其余已打开的流（日志跟随、终端、传输）中断。控制台的实时日志与实时更新随后自行重新连接（服务端给出 `Retry-After` 时按它等待），重连后通常不重复显示已有的日志行；Web 终端不自行重连，因为重连会打开新的 Shell，页面说明会话结束的原因并在旁边提供「重新连接」。接受 agent 连接的那个成员本身停止时，agent 重新连接，经过它的流随之中断。agent 与 leader 之间的网络断开时，leader 在连接判死之后（约 30–40 秒）结束它的会话，但节点不立即写成离线：在一个重连宽限期内（标准档与 `slow-storage` 档 20 秒，更慢的档位按倍数放大）agent 经入口在任何成员上重新登记，节点就一直是在线（期间可能显示为连接中）；宽限期过了 agent 还没回来，才写成离线，失联计时从会话结束时算起，与立即写离线相同（[ADR 0110](../adr/0110-session-migration.md) 决策 12）。运行中的实例不受影响。全部业务流量经过一个成员，集群提供的是可用性，不增加容量。
- **成员密钥只在从备份恢复时被吊销**。这一版没有在运行中吊销单个成员的命令。恢复要求所有成员停机，恢复出来的那个成员从启动起就拒绝被吊销密钥的数据库连接；运行中的成员不会在运行期把吊销加进自己的数据库连接策略。被吊销的成员自己，写入立即被拒绝，业务在它下一次资格确认时关闭（几秒）。
- **没有恢复时间保证**。故障后恢复写入需要一次 leader 选举和成员重新开放业务，耗时取决于存储的同步写延迟和网络。慢盘上会明显变长；这里不给出任何保证的秒数。安装时确定的[存储档位](#存储档位)决定选举等待时间，它列出的是恢复目标，不是保证。
- **三个成员的存储同时停顿、超过任何档位时，业务会中断**。最长的停顿超过任何档位能容忍的 2.4 秒时，停顿期间没有能提交的 leader，业务请求失败、进行中的流中断，停顿结束后还要一次选举并重新开放业务，中断多长取决于停顿多长。这是环境的限制：产品在这种情形下给出的只有[存储停顿告警](#存储停顿告警)的 `CLUSTER_STALLS_TOO_LONG_FOR_ANY_TIER`，下一步是换更快的存储或负载更低的主机（[ADR 0125](../adr/0125-storage-stalls-against-the-election-timeout.md) 决策 8）。
- **成员不能用单机的命令升级、重启或停止**。`gpuworks upgrade`、`gpuworks restart`、`gpuworks stop` 和控制台里的升级只作用于一台 server，不认识成员自己的服务单元、它的数据库辅助程序和其他成员；在集群成员的安装目录上它们会直接拒绝，不做任何改动。集群用提供集群的发行版的 `gpuworks cluster upgrade` 升级；成员的启停通过它自己的服务单元进行。
- **成员停止时先排空、撤出，最后停辅助程序；时限内停不完的停止以 `failed` 结束**。成员的服务单元用 `KillMode=mixed`：`systemctl stop`、`systemctl restart` 与升级换台时的停止只给 server 发 SIGTERM。server 先排空进行中的请求（5 秒后断开仍未结束的连接），停下业务（从停止开始最多 10 秒），撤出成员，最后自己停辅助程序：此刻本成员若是数据库 leader，并且还有别的投票成员，先请自己的数据库进程把领导权交出去，其他成员因此不用等一次选举超时。接手的是 Raft 挑的投票成员：有日志已追上的就挑它，没有就挑另一个、等它追上，不看它的就绪或其他状态。交接最多等最长的选举计时（`slow-storage@160ms` 下 4.8 秒，最少 1 秒），排在停止中写入的时限之后：此时连接池已关，停止中的写入都已结束。每次停止记一行带码的日志：交成了是 `database leadership handed over`（码 `CLUSTER_LEADERSHIP_HANDED_OVER`，带接手的 `leader`）；没有可交的是 `database leadership handover skipped`（码 `CLUSTER_LEADERSHIP_HANDOVER_SKIPPED`，`reason` 是 `not_leader`，例如升级的 `lead` 步骤已经交出，或 `no_other_voter`）；没交成是 `database leadership not handed over`（码 `CLUSTER_LEADERSHIP_NOT_HANDED_OVER`，`reason` 是 `node_unreachable`、`refused`、`timed_out` 或 `no_successor`），随后照常停止，由其他成员按选举超时选出 leader。辅助程序停下后 server 记一条 `database node stopped`，带耗时 `duration_ms` 与辅助程序的退出方式 `exit`（`interrupt` 是响应中断退出，`killed` 是 15 秒内没有退出、被杀）。server 退出后，单元里剩下的进程由 systemd 以 SIGKILL 清理。空闲的成员一秒内停完，单元以 `inactive` 结束。停止开始 5 秒后，等数据库 leader 的调用（找 leader、排队等写入）在再等一个选举窗口后被放弃；已经连到 leader 的写入从不被截，所以有多数派时停止中的写入（会话结束、插件状态、用量的最后一次落库）照常提交。没有多数派时（例如三个成员中两个已经停了或故障，再停最后一个），这些写入提交不了：从未发出的每条记一行 `a write of the stopping member was not sent`，提交途中失去 leader、可能已经提交的每条记一行 `the outcome of a write of the stopping member is unknown`，最后一行汇总 `the stopping member gave up database calls`；停止照常以 0 退出，单元以 `inactive` 结束。下一次启动从集群已提交的状态恢复，与成员在那一刻被杀相同；最后不到一分钟的用量增量可能丢失，但不会被重复计算。停止过的 server 进程不再在同一进程里重新运行。有进行中的工作、并在这些时限内停不完时（例如不理会取消的请求，或用满停止余量的插件），server 以非零状态退出，单元以 `failed` 结束；30 秒（`TimeoutStopSec`）内还没退出的，systemd 以 SIGKILL 结束全部进程，结果是 `timeout`。被杀的辅助程序留下的 Raft 日志仍是一致的，下次启动照常恢复（[ADR 0112](../adr/0112-server-unit-kill-mode-mixed.md)）。
- **少于三个成员不受支持，也不要手工移除成员**。集群只剩两个成员时，数据库辅助程序只保留一个投票成员，另一个成员不再接收数据，再有一台故障集群就停止服务。成员所在的主机故障后，把它留在成员集合里：三个投票成员剩下两个，仍能提交写入。这一版没有更换成员的操作步骤。成员离开、失去投票权，或有投票成员连不上时，集群状态报告显示 `Overall: degraded` 并写明原因，不再显示 `ready`；集群还在组建时不算：最近一次准入成员后的五分钟内，且从未吊销过成员。
- **备份是手动的，恢复要停掉整个集群**。集群不自动备份。一个成员可以在集群照常服务时把数据库的完整镜像、主密钥、集群身份和数据库引用的文件写成一个归档；数据库引用的文件（目录包、离线镜像、评测的 tokenizer 与请求明细、模型图标）以及 SSH 主机指纹、agent 覆盖文件按成员读取它们的路径存进归档。写归档之前，备份对这份数据库镜像做恢复时会做的同一遍文件核对：本成员缺少镜像引用的文件就拒绝备份（`CLUSTER_BACKUP_MATERIAL_MISSING`，列出全部缺失文件），文件读不了或与库中记录不符也拒绝（`CLUSTER_BACKUP_MATERIAL_INVALID`），都不写归档；补齐文件后重新备份。所以检查归档只核对归档与清单一致，不再重做这项核对。SSH 主机指纹与 agent 覆盖文件不被数据库引用，没有不算缺少；备份时有，归档就带着它，恢复时与其他条目一样按清单核对。恢复时全部成员停止，由取备份的那个成员用归档在原来的数据目录路径上重建数据目录（数据库按完整路径引用评测文件），另外两个成员重新加入。恢复先核对重建的数据库引用的每个文件都在归档里、内容一致，有缺少或不一致的就拒绝恢复，什么都不留下。恢复出来的成员只记录归档给它的文件副本、记在它自己的数据目录下，镜像里各成员的副本记录、复制回执和清单发布都不保留；另外两个成员重新加入后，各成员重新发布清单、重新同步文件。所以取备份的成员不是原来的种子、数据目录路径也与原来的种子不同时，恢复同样可用。归档里名称与内容不符的复制副本（取备份的成员磁盘上已损坏的缓存）不会被恢复，恢复照常完成，并以 `CLUSTER_RESTORE_REPLICA_COPY_DISCARDED` 报出它们的个数和路径；成员会重新同步这些副本，但应检查那台成员的磁盘。归档之后的写入和登录会话在恢复后不存在。单机的 `gpuworks upgrade` 备份不适用于集群：复制库不接受它用的快照方式。
- **首次启动慢**。新数据库上的迁移逐个提交并同步到多数成员。
- **只支持 Linux amd64 成员**；辅助程序是唯一使用 cgo 的制品。

## 成员证书

成员之间的每一条连接都是双向 TLS：数据库辅助程序之间的复制、server 对数据库的连接、成员通道、注册监听器上的成员路由。每次建立连接都按当前时间校验对方的成员证书，过期的证书连不进来。依据见 [ADR 0119](../adr/0119-member-certificate-renewal.md)。

- **有效期**：每个成员证书都是 365 天，首节点初始化、加入、续期都一样。
- **续期**：剩余不足 122 天（三分之一个有效期）时，成员用当前证书向数据库 leader 申请续期，换来的新证书用同一个密钥，覆盖同样的地址，有效期重新算满 365 天。新证书写进 `<数据目录>/cluster-enrollment/server.pem` 以及数据库自己的两份副本。server 自己的连接不重启就换上新证书，之后建立的连接出示它，已经建立的连接不受影响。
- **续期之后要重启一次成员**：这一版的数据库辅助程序只在启动时读取证书，续期之后它在复制连接上仍出示旧证书，直到这个成员重启。所以每个成员续期之后，要在旧证书到期之前重启它一次，一次只重启一个，等集群恢复三个投票成员、该成员就绪后再重启下一个；不重启的话，旧证书到期时这个成员的复制连接就断开。日志 `database process presents an earlier member certificate` 和 `certificate_expires_at` 都会提示这件事。辅助程序支持重新读取证书之后，这一步就不再需要。
- **续期之后重做一次备份**：备份里存的是备份那一刻的证书。续期之前取的备份带着旧证书，旧证书到期之后不能再用它恢复。
- **日志**：续期成功记 `member certificate renewed`。失败记 `member certificate renewal failed`，被拒绝记 `member certificate renewal refused`（`code=CLUSTER_CERTIFICATE_RENEWAL_REFUSED`：成员已被吊销，或接纳记录与证书不符），都带 `expires_in_days`，按 1 分钟起、最长 1 小时的间隔重试。数据库辅助程序还在出示旧证书时，记 `database process presents an earlier member certificate`，要在 `database_not_after` 之前重启这个成员。
- **看到期时间**：带令牌的 `GET /api/v1/healthz` 里的 `certificate_expires_at` 是这个成员出示的证书中最早的到期时间。离现在不足 122 天说明续期一直没有成功。`cluster-status` 的 `Member certificates` 一节（诊断包里的状态报告同样有）每个成员一行：这次握手读到的、它在注册监听器和数据库端口上出示的证书中最早的到期时间与剩余天数；进入最后三分之一的有效期（续期本该已经发生）标 `warn`，已经过期的标 `critical`。两处都没读到这个成员的证书时写 `unknown` 并写明每处的原因：端口不通、`not a member certificate of this cluster`（不是本集群根证书签发的）、`another member's key`（出示的是别的成员的密钥）、`a certificate for another host`（没有 leader 报的成员密钥可比时，证书不是签给连上的这个地址的）、`no certificate read`（握手没完成）。
- **过期之后**：证书已经过期的成员（例如停机超过了到期时间）不能再续期，日志记 `member certificate expired`。其余两个成员照常服务。把它从集群里移除，清掉这台主机的集群状态，再用新邀请让它重新加入；它会得到新的密钥和证书。两个成员同时过期时集群已经失去多数，只能从备份恢复。
- **集群根证书**有效期 10 年，这一版不能轮换。

## 存储档位

集群的每次提交都要等多数成员完成一次同步写。数据库在一段时间联系不上 leader 后重新选举，这段时间由存储档位决定，三个成员必须相同。档位在安装时确定，由首节点记录在 `<数据目录>/cluster-enrollment/config.json` 的 `storage_tier` 里（`standard` 不写该键），其余成员加入时从集群取得。

| 档位 | follower 发起选举前的等待 | 适用存储 | 杀掉 leader 进程后的恢复目标 |
|---|---|---|---|
| `standard` | 150–300 ms | 同步写不出现 150 ms 以上停顿 | 10 秒 |
| `slow-storage` | 0.75–1.5 s | 同步写有数百毫秒到数秒的停顿（如共享的网络存储） | 6 秒 |

恢复目标来自小样本实测，不是对其他存储的保证。三个成员的存储同时停顿数秒时，两个档位都会有请求失败。

档位名之后可以写它运行的数据库延迟，例如 `slow-storage@100ms`：整数毫秒，10 到 200，一种时间只有一种写法：延迟等于某个档位的原值（`standard` 10 ms、`slow-storage` 50 ms）时就是那个档位，其他延迟一律写在 `slow-storage` 上（`standard@50ms` 记录为 `slow-storage`）。只有本版本及之后的程序认识带延迟的写法，更早的 server 读到它会拒绝启动。数据库的其余时间都从延迟得出：心跳间隔是延迟的 1.5 倍，选举超时是 15 倍（leader 这么久收不到多数应答就让位，follower 等一到两个选举超时后发起选举）。跟着变的还有成员资格授权的重试时间（两个选举超时加一次提交，不少于 2.2 秒，不超过 4.7 秒；延迟约 140 ms 以上时一次选举可能比它长）和恢复目标（加上两个多出来的选举超时）。延迟超过 50 ms 时按比例加长的还有两个原本固定的时限：业务层把 leader 观察当作有效的 3 秒（100 ms 时 6 秒，200 ms 时 12 秒），和成员之间 Raft 连接与成员路由无确认即断开的 3 秒（同样 6 秒、12 秒）；否则一次正常的选举就会让每个成员拒绝业务，或在让位的同一时刻断开连接。成员连到 leader 执行 SQL 的连接不加长，始终是 3 秒：一个成员在写事务进行中失联时，leader 的写锁要等这条连接断开才释放，其间所有写入排队，而成员资格授权与资格证明都是有 5 秒时限的写入。不随延迟变化的是成员资格授权本身的 5 秒时限（重试时间的上限 4.7 秒由它而来）和依赖它的材料资格证明窗口。成员的 server 启动时读记录，所以改记录后要重启该成员才生效；三个成员应当记录相同的值，逐个重启期间允许并存的条件是较慢一方的三个心跳间隔不超过较快一方的选举超时。企业版的 `gpuworks cluster-storage-tier` 命令显示和更换这个记录。

## 数据库 leader 为什么换了：角色记录

数据库 leader 每换一次，在途的业务请求、终端和日志跟随会被切断，agent 的会话要向新的 leader 重新登记。每个成员的 server 日志（集群安装的成员是 `<安装目录>/logs/server.log`；[收集诊断信息](../how-to/troubleshooting.md#控制面集群诊断包里有三个成员的记录)把三个成员的都带走，放在 `members/<成员>/` 下，角色记录另抽出为 `role-events.log`）都记下本成员的数据库进程在 Raft 里做了什么、为什么，一直开着，不需要调试构建：

- `cluster database role event`：数据库进程的一条角色记录。`observed_at` 是事情发生的时间（数据库进程的时钟，纳秒），日志行自己的时间晚不到一秒。
- `cluster database leader changed`：本成员认到了新的 leader。写明原来的 leader（`old_leader`）、新的 leader（`new_leader`，成员 id）、任期（`term`）、本成员是不是新的 leader（`leads`）、本成员看到的原因（`reason`）和本成员没有 leader 的时长（`without_leader_ms`，按数据库进程的单调时钟量，不受校时影响）。
- `cluster database leader kept after a campaign`：本成员发起过选举，但随后跟随的还是原来的 leader（`leader`），任期没有变。它不是 leader 变化，查 leader 变化时只看上一条。同一个成员丢掉 leader 又重新当选是一次变化：上一条里 `old_leader` 与 `new_leader` 相同，`old_term` 与 `term` 不同。
- `business follows a new database leader`：本成员的业务层开始把请求发给另一个 leader。`agent_sessions_closed` 是它为了让 agent 会话向新的 leader 登记而关掉的会话数。声明了 `datalane.retire` 的 agent 的数据通道不随会话关闭，而是退役：上面的推理流跑完后才关闭，开始与结束各记一行 `data lane retiring`、`data lane retired`（`reason=leader_changed`，带退役时的 `tunnel_streams`、通知是否写出的 `notice`（`sent` 或 `failed`；`sent` 只表示通知已交给 yamux 的发送队列，不代表 agent 已收到）与结束时的 `duration`）。中继有时先于这次观察把 agent 会话移到新的 leader，会话已自行结束，`agent_sessions_closed` 为 0：本成员自己的中继改接的会话同样以 `reason=leader_changed` 结束；经别的成员中继来的会话，这时数据通道随会话结束退役或关闭，退役日志的原因是 `reason=session_closed`。旧 leader 正在向 agent 写 ctrl 时中继断开了它那一端，写入先失败，原因是 `reason=ctrl_write_failed`，数据通道同样退役；agent 30 秒没读 ctrl、写入超时时，数据通道关闭，不退役。会话结束的原因也记在 `agent disconnected` 一行的 `reason` 上。经成员通道到达、退役中的通道不再回答 ping 时（例如它经过的成员通道被切断了），在约 4 秒内关闭，记一行 `retiring data lane stopped answering`（带同一个 `notice`：`sent` 之后出现这一行，说明通知可能没有送到 agent），上面回应还没有开始的推理请求得到可重试的 503、回应已经开始的被截断，不再挂到超时；agent 直接连到 leader 的退役通道不做这个检查，仍跑到流结束。成员进程停止（滚动升级、重启）时，它自己持有的会话以 `reason=stopping` 结束，不把节点写成离线；经它中继到 leader 的会话在 leader 上以 `session_closed` 结束，同样不写离线。经别的成员中继到 leader 的会话（`agent disconnected` 一行带 `relayed=true`）以 `session_closed`、`ctrl_write_failed` 或 `relay_lost` 结束时都不写离线：leader 分不清 agent 走了还是中继它的成员停了、断了，agent 真的不再回来时，由过期清扫在最后一次心跳之后约 90–120 秒写成离线。依据见 [ADR 0110](../adr/0110-session-migration.md) 决策 11。

`event` 的取值：

| `event` | 谁写 | 含义与要看的字段 |
|---|---|---|
| `state` | 每个成员 | 角色变化，`old` → `new`（`FOLLOWER`、`CANDIDATE`、`LEADER`，`UNAVAILABLE` 是启动前和停止后）；`id`、`address` 是本成员 |
| `election_start` | 发起选举的成员 | `reason=election_timeout`：这么久没听到 leader（`since_leader_contact_ms`，不小于选举超时 `timeout_ms`）；`reason=transfer_requested`：原 leader（`from`）要求它接手 |
| `election_retry` | 候选成员 | 一轮选举没拿到多数票，再来一轮 |
| `pre_vote_won`、`election_won` | 候选成员 | 预投票通过；当选，`votes`/`voters` 是得票与投票成员数，`term` 是新任期 |
| `vote_reply` | 被请求投票的成员 | `candidate` 是谁，`granted=1/0`，不给票时 `reason` 是 `has_leader`（它还听得到 leader）、`local_term_higher`、`log_or_earlier_vote`、`installing_snapshot`；`disrupt_leader=1` 表示这是一次交接 |
| `step_down` | 原 leader | `reason=no_majority_contact`：一个选举超时内没有收到多数成员的应答，`peer_ack_age_ms` 是每个其他成员 `id:角色:上次应答距今毫秒`（`-1` 为从未应答）；`reason=higher_term`：`from` 那个成员已经进入更高的任期 |
| `term_bump` | 跟随的成员 | 从 `from` 听到更高的任期 |
| `following` | 跟随的成员 | 开始跟随 `leader`（`leader_address`）；同一个 leader 在新任期重新当选时也写 |
| `transfer_start`、`transfer_end`、`transfer_timeout` | 原 leader | 把 leader 交给 `to`；`result=leadership_left` 是交出去了，`still_leader` 是没交成 |
| `membership_request`、`configuration` | leader；每个成员 | 成员集合或角色的变更请求（`op=add/assign/remove`）；收到的新成员表 `members=id:角色,…` |
| `snapshot_take`、`snapshot_install` | 每个成员 | 做了一次快照、装入了 leader 发来的快照；`took_ms` 是用时，`status` 是 `ok`、`failed`（带 `code`）或 `unfinished`。不到 250 毫秒的每 10 分钟只写一条 |
| `slow_step` | 每个成员 | 数据库进程主循环里的一步用了 `took_ms` 毫秒（达到 100 毫秒才写）：`step` 是 `recv`（处理一条消息）、`tick`、`apply`（应用已提交的日志，`entries` 条）、`fsm_apply`（其中一条）、`snapshot_begin`、`snapshot_restore`。这一步进行时本成员既不发心跳也不应答 leader |
| `loop_late` | 每个成员 | 数据库进程的主循环晚了 `late_ms` 才轮到（进程没被调度，或循环里有一步太久）；达到 250 毫秒才写 |
| `slow_log_write` | 每个成员 | 一次 Raft 日志落盘用了 `ms` 毫秒；达到 500 毫秒才写 |
| `local_append_failed`、`failstop` | 写本地日志失败的成员 | 从 `index` 起的一次 Raft 日志落盘失败（`code` 是 Raft 的错误码，磁盘满是 22，其他 I/O 错误是 18），而其他投票成员已经提交了其中的条目（`commit`，本成员已落盘到 `last_stored`）。这些条目本成员既不能丢，也存不下，于是停止参与集群（`failstop`），数据库进程以状态 75 退出，server 随之退出并写一条 `dqlite helper stopped code=CLUSTER_DATABASE_LOCAL_WRITE_FAILED`，带数据目录 `path` 和它所在文件系统的 `available_bytes`、`total_bytes`。服务单元重新拉起这个成员后，它从磁盘上已有的日志接着向 leader 追。两条都按错误记录，不占每分钟 240 条的上限（见下文）；一次停止可能有几条 `local_append_failed`（每个待完成的写一条），`failstop` 只有一条 |
| `peer_connect_failed`、`peer_send_failed` | 每个成员 | 到另一个成员（`peer`、`peer_address`）的连接失败（第 `attempts` 次）、发送失败 |
| `peer_connected`、`peer_accepted`、`peer_disconnected` | 每个成员 | 到另一个成员的连接建立（试了 `attempts` 次，用时 `took_ms`）、接受了它连过来的连接、连接断开（`dir=out` 是本成员连出去的，`dir=in` 是对方连进来的） |
| `peer_io` | 原 leader；发起选举的成员 | 每条记录最多两个成员，成员多时连写几条；数据库进程记住最先见到的八个成员。紧跟 `step_down reason=no_majority_contact`（`trigger=step_down`）和 `election_start reason=election_timeout`（`trigger=election_start`）：每个其他成员 `id:send=…:sent=…:recv=…:out=<状态>/<毫秒>:in=<条数>/<毫秒>`。`send` 是上一条给它的消息交给连接距今多少毫秒，`sent` 是上一次写完成距今，`recv` 是上一次从它读到消息距今（`-1` 为从未）；`out` 是连出去的连接的状态（`up`、`trying`、`down`）和进入该状态多久，`in` 是它连进来的连接数和上次变化多久 |
| `tcp` | 每个成员 | 内核对数据库进程持有的每条 TCP 连接的记录，按对端地址和方向汇总：除了成员之间的连接，本成员自己的 server 和其他成员的 server 连到数据库端口的连接也算在内，所以会有一条对端是本成员自己地址的 `/in`。`peers=<地址>/<out 或 in>;…`：连接数 `n`，上次发出数据、收到数据、收到确认距今的毫秒（`sent`、`recv`、`ack`），重传定时器 `rto`（毫秒）与已退避的次数 `backoff`，未确认的包数 `unacked`，往返时间 `rtt_us`；`max_rto`、`max_backoff`、`max_unacked`、`retrans`（重传包数）是上一条 `tcp` 记录以来的最大值和累计。角色变化之后必写一条（`trigger=role_change`）；平时只在有连接正在重传，或重传定时器达到半个选举超时（不低于 400 毫秒，内核的最小值是 200 毫秒）时写，每 10 秒至多一条（`trigger=interval`） |
| `health` | 每个成员 | 一段时间内量到的最大延迟：主循环晚到（`loop_late_max_ms`）、日志落盘（`log_write_max_ms`）、某个跟随成员两次应答的间隔（`ack_gap_max_ms`，`ack_gap_peer_<id>_max_ms`）、leader 两条消息的间隔（`leader_gap_max_ms`）；`*_over=a/b/c/d` 是达到 100、250、750、3000 毫秒的次数。角色变化之后必写一条（`trigger=role_change`），平时每分钟只在超过选举超时的一部分时写（`trigger=interval`） |
| `app` | 每个成员 | 数据库进程自己的告警（调整角色、加入集群） |
| `proxy_closed` | 每个成员 | 一条经本成员到它自己数据库节点的连接没有道别就断了；健康的集群每秒有好几条，所以每 10 分钟只写一条并带略去的条数 |
| `dropped` | 每个成员 | 有记录没写出来：`reason=reader_behind` 是 server 没来得及读，`library_queue_full` 是数据库进程内的队列满了 |

重复出现的情况（`loop_late`、`slow_log_write`、`slow_step`、同一个成员的连接失败、同一条 `app` 告警）每 10 秒只写一条，`suppressed` 是其间略去的条数。一个与其他成员失联的成员每个选举超时发起一次选举：`election_start`、`election_retry`、`pre_vote_won`、对同一个候选成员的 `vote_reply`、候选与跟随之间的 `state`、角色变化后的 `health`，每一种先照常写 6 条，之后同样每 10 秒一条；安静满一分钟后重新计。server 另有自己的上限：一个数据库进程一分钟最多记 240 条，超出的只计数，下一分钟写一行 `cluster database role events suppressed suppressed=…`。`step_down`、`election_won`、`following`、`dropped`、`local_append_failed`、`failstop`、进入或离开 `LEADER` 的 `state`、紧跟让位、选举和角色变化的 `peer_io` 与 `tcp`，以及 leader 变化的汇总不占这个上限，另有自己的上限：每分钟 1200 条，每一种的第一条必写，超出的同样只计数，下一分钟写一行带 `kind=leadership` 的 `cluster database role events suppressed`。连接的建立与断开（`peer_connected`、`peer_accepted`、`peer_disconnected`，按成员和方向分别计）先照常写 6 条，之后每 10 秒一条。数据库进程每 0.2 秒把攒下的记录交出一次，所以相邻几行在日志里的先后可能与发生的先后差零点几秒，要排先后时按 `observed_at`。数据库进程把记录放进内存里的定长队列，另一个线程写出；写不出去时丢记录并计数，Raft 的主循环不等它。

**怎么读一次 leader 变化**：先在三个成员的日志里找同一时刻的 `cluster database leader changed`，`reason` 说的是这个成员自己看到的；说 `not seen by this member` 时到另外两个成员的日志里看。然后按下面对照：

| 看到的记录 | 结论 |
|---|---|
| 原 leader：`step_down reason=no_majority_contact`，`peer_ack_age_ms` 里两个成员都超过选举超时（下面三行按紧跟它的 `peer_io`、`tcp` 细分） | 原 leader 一个选举超时内没收到应答。再看它此前的 `health`、`loop_late`、`slow_log_write`：`loop_late` 大是它自己没被调度；都正常则是网络或另外两个成员的问题，到它们的日志里看同一时刻的 `loop_late`、`slow_log_write` |
| 其后的 `peer_io trigger=step_down`：两个成员 `send`、`sent` 都小（不到一个心跳间隔的几倍），`out=up`，`recv` 超过选举超时 | 发出去了，没有回来。看同一时刻的 `tcp`：`backoff` 大于 0、`max_rto` 接近或超过选举超时、`unacked` 不为 0，是包在网络上丢了、内核在重传，重传间隔比选举超时长；`tcp` 正常则对端收到了但没有应答，到对端的日志里看 `loop_late`、`slow_step`、`slow_log_write` |
| 其后的 `peer_io`：`send` 或 `sent` 本身就超过选举超时 | 本成员没有发：`send` 大是主循环没有产生心跳（看 `loop_late`、`slow_step`），`send` 小而 `sent` 大是写卡在连接上 |
| 其后的 `peer_io`：`out=trying` 或 `out=down`，此前有 `peer_disconnected`、`peer_connect_failed` | 连接正在重建。`peer_connected` 的 `took_ms`、`attempts` 是重建用了多久 |
| 某个跟随成员：`election_start reason=election_timeout`，原 leader 没有 `step_down`，而是随后 `step_down reason=higher_term from=<那个成员>` | 那个跟随成员这么久没听到 leader 就发起了选举。看它的 `since_leader_contact_ms` 和此前的 `health`（`leader_gap_max_ms`）、`loop_late`：自己的循环晚到，说明是它这一侧的问题；循环正常而 leader 的消息间隔大，是 leader 那一侧或两者之间的网络 |
| 原 leader：`transfer_start`，目标成员：`election_start reason=transfer_requested` | 有人要求交接（升级命令，或成员正常停止） |
| 某个成员的数据库进程刚启动：`following` 之后不到一秒出现 `slow_step step=apply entries=<N> took_ms=<几千>`，随后 `loop_late` | 重启的成员在第一次听到 leader 时，把上一次快照之后的全部日志（最多约 1024 条）在主循环里一次应用完，这几秒里它不应答。用时随条数增长，与数据库总大小无关。此时若另一个成员也不在，leader 会因为收不到多数应答而让位 |
| 原 leader 的日志在那一刻中断，重新开始于 `state old=UNAVAILABLE` | 原 leader 的进程退出或被重启 |
| 原 leader 中断前最后是 `local_append_failed` 与 `failstop`，随后 `dqlite helper stopped code=CLUSTER_DATABASE_LOCAL_WRITE_FAILED` | 原 leader 写不进自己的日志（`code=22` 是磁盘满），停下并退出。看 `available_bytes`；清出空间后服务单元拉起的成员自己追上，不需要别的操作。另外两个成员照常选出新 leader，已确认的写入都在 |

例子（三个成员，原 leader 的数据库进程被冻结 2 秒）。跟随成员的 `health` 里自己的循环正常（`loop_late_max_ms=23`），原 leader 恢复后的第一条记录是 `loop_late late_ms=1990`：问题在原 leader 自己这一侧。

```text
# member 13029695054750815211 (10.240.4.6), a follower: it stopped hearing the leader and won the election
time=2026-11-23T22:50:56.000Z level=WARN msg="cluster database role event" observed_at=2026-11-23T22:50:55.994851832Z event=election_start reason=election_timeout term=2 leader=12341872649424584096 since_leader_contact_ms=1257 timeout_ms=1193
time=2026-11-23T22:50:56.000Z level=INFO msg="cluster database role event" observed_at=2026-11-23T22:50:55.995559204Z event=pre_vote_won term=2 next_term=3
time=2026-11-23T22:50:56.000Z level=WARN msg="cluster database role event" observed_at=2026-11-23T22:50:56.000035853Z event=health trigger=role_change election_timeout_ms=750 loop_late_max_ms=23 loop_late_n=565 loop_late_over=0/0/0/0 log_write_max_ms=32 log_write_n=330 log_write_over=0/0/0/0 leader_gap_max_ms=164 leader_gap_n=651 leader_gap_over=83/0/0/0 leader_gap_peer_12341872649424584096_max_ms=164
time=2026-11-23T22:50:56.203Z level=INFO msg="cluster database role event" observed_at=2026-11-23T22:50:56.019313298Z event=election_won term=3 votes=2 voters=3
time=2026-11-23T22:50:56.203Z level=INFO msg="cluster database leader changed" old_leader=12341872649424584096 new_leader=13029695054750815211 term=3 this_member=13029695054750815211 leads=true reason="this member started an election: election_timeout since_leader_contact_ms=1257 timeout_ms=1193" observed_at=2026-11-23T22:50:56.019320067Z without_leader_ms=24
time=2026-11-23T22:50:56.819Z level=INFO msg="business follows a new database leader" new_leader=13029695054750815211 this_member=13029695054750815211 leads=true learned="leader observation" agent_sessions_closed=0 old_leader=12341872649424584096 since_last_observation_ms=2381

# member 12341872649424584096 (10.240.4.7), the leader before: its own loop was 1990 ms late, then it met the higher term
time=2026-11-23T22:50:56.828Z level=WARN msg="cluster database role event" observed_at=2026-11-23T22:50:56.751267272Z event=loop_late late_ms=1990 period_ms=75
time=2026-11-23T22:50:56.829Z level=WARN msg="cluster database role event" observed_at=2026-11-23T22:50:56.754016735Z event=step_down reason=higher_term was=leader term=2 new_term=3 from=3297041220608546238 from_address=10.240.4.5:9061
time=2026-11-23T22:50:56.829Z level=INFO msg="cluster database role event" observed_at=2026-11-23T22:50:56.765822683Z event=following leader=13029695054750815211 leader_address=10.240.4.6:9061 term=3
time=2026-11-23T22:50:56.829Z level=INFO msg="cluster database leader changed" old_leader=12341872649424584096 new_leader=13029695054750815211 term=3 this_member=12341872649424584096 leads=false reason="this member stepped down: higher_term from=3297041220608546238 new_term=3" observed_at=2026-11-23T22:50:56.765822683Z without_leader_ms=11
```

## 存储停顿告警

成员用自己的 `health` 角色记录判断本成员的存储是否跟得上档位（[ADR 0125](../adr/0125-storage-stalls-against-the-election-timeout.md)）。数据库辅助程序在日志写达到选举超时、主循环晚到达到选举超时的四分之一、或 `ack_gap`/`leader_gap` 达到选举超时的一半时写出那一分钟的 `health`（本成员卸任 leader 或发起、重试选举时也写一条，带此前测得的值）；server 读每一条（包括超过每分钟 240 条上限、没写进日志的），取本成员自己的两项：日志写 `log_write_max_ms` 与主循环晚到 `loop_late_max_ms`，较大的一项超过选举超时 ÷ 1.25（`slow-storage` 是 600 毫秒）时，这一分钟算作超过。`ack_gap` 与 `leader_gap` 量的是别的成员，不计入。一分钟里最长的日志写落在门槛与选举超时之间（`slow-storage` 上 600 到 750 毫秒）、那一分钟又没有别的原因写出 `health` 时，server 看不到这一分钟，告警会少算；ADR 0125 决策 2 要求辅助程序把日志写的写出门槛降到选举超时的五分之四，这一改动还没有进入辅助程序。

- 最近 15 分钟里有 3 分钟超过，告警成立，server 日志写一行 `WARN` 的 `cluster database storage stalls past the storage tier`；之后连续 15 分钟没有超过才解除，写一行 `INFO` 的 `cluster database storage stalls cleared`。窗口在 server 内存里，server 重启后清空；数据库进程被原地重启时保留。
- 重启与升级中的停顿不计入：数据库进程启动后 90 秒内的记录，以及本成员等待集群升级期间与之后 75 秒内的记录，都直接丢弃。启动时重放日志、加入集群、选举带来的停顿不说明存储慢；数据库进程每分钟读一次测量值，90 秒盖住带着这些停顿、在启动后约 60 秒到达的第一条记录，之后的停顿照常计入。所以重启本身不会带来换档建议，一次启动之后告警最快约 4 分钟成立；重启几分钟后仍有的停顿是存储本身的。
- 告警给出三种码之一：`CLUSTER_STALLS_EXCEED_TIER` 给出能盖住这些停顿的档位与逐个成员重启时依次换到的档位（`cluster-storage-tier --set`，或停止全部成员后加 `--offline` 一次到位）；`CLUSTER_STALLS_TIER_RECORDED` 说本成员记录的档位已经够用，重启即生效；`CLUSTER_STALLS_TOO_LONG_FOR_ANY_TIER` 说停顿超过了任何档位能容忍的 2.4 秒，要换更快的存储或负载更低的主机。建议的档位与安装检查用同一条规则：选举超时不短于最长停顿的 1.25 倍。
- 在哪里看：带令牌的 `/api/v1/healthz` 的 `storage_stalls`；`cluster-status` 的 `Storage stalls` 一节（提供集群的发行版带上含这一节的 server 之后才有；逐个成员向注册监听问一次，数据库端口不通的成员不问；有成员告警或答不上来时每个成员一行，没有告警的写 `none`，答不上来的与旧版本的成员写 `unknown`），末尾给出整个集群需要的档位（能盖住各成员最长停顿的档位，成员已记录、待重启的更慢档位不被退回）。企业版控制台的集群页还不显示这条告警。
- 告警只是提示：不影响 readyz、业务准入和入口候选，也不自动更换档位。

## 成员追上了没有：Raft 进度

`cluster-status` 的 `Leader commit index` 是 leader 一次新屏障的索引，在每个成员上看到的都是 leader 的这个数，说明不了本成员自己到了哪里。每个成员自己的进度在 `Raft progress` 一节，每个成员一行，由那个成员自己的数据库节点回答（[ADR 0109](../adr/0109-member-serving-state.md) 决策 16）：

```text
Raft progress:
  3297041220608546238 192.0.2.5:9061 applied=1520 stored=1520 commit=1520 term=3 state=leader leader=3297041220608546238 observed_at=2026-12-07T06:12:03.418Z
  12341872649424584096 192.0.2.7:9061 applied=1388 stored=1388 commit=1388 term=3 state=follower leader=3297041220608546238 observed_at=2026-12-07T06:12:03.431Z
  13029695054750815211 192.0.2.6:9061 unknown (not_asked: database connection refused)
```

- `applied` 是本成员已应用到状态机的最后一条，`stored` 是本成员磁盘上的最后一条（正在装入 leader 发来的快照时为 0），`commit` 是本成员知道的提交索引，`state` 与 `leader` 是本成员的角色与它知道的 leader（`none` 为不知道；正在交出 leader 的 leader 也写 `none`），`observed_at` 是回答到达运行 `cluster-status` 的主机时那台主机的时间（UTC）。
- 判断一个成员追上了一次写：那次写确认之后运行一次 `cluster-status`，记下 `Leader commit index`；之后这个成员的 `applied` 不小于它时，就追上了。经这个成员的业务读会转给 leader，证明不了它已经应用。追上的用时没有承诺的上界：取决于积压的条数、是否经过一次重启（写盘失败的 follower 以 75 退出、由服务单元拉起）和存储档位。
- `unknown` 不是 0，括号里是原因的代码和说明：`not_asked` 是数据库端口不通、没有问；`no_transport` 是本成员没有可用的成员证书或传输策略，谁都没问；`timeout` 是在时限内没有回答；`no_answer` 是连接失败或断开；`refused` 是数据库进程回了失败（早于这个问题的数据库进程回 `code 1005 unrecognized cluster format`）；`unusable` 是回答不是所问成员自己的，或数不合理。刚启动、还没有应用任何条目的成员回答的 `applied=0` 是测得的 0。
- 本成员与数据库端口通的成员同时各问一次，用本成员的成员证书，时限取探测超时与 5 秒中较短的一个，所以一个不回答的成员只让这次观察多等一个时限。企业版读的集群观察（`ClusterObservation`）里每个成员带同样的值（`RaftProgress`，问不到时为空，`RaftProgressUnknown` 给出原因代码）。带令牌的 `/api/v1/healthz` 不给这一项。

## 数据库辅助程序的协议版本

server 启动辅助程序时读它的一行就绪声明，其中 `protocol` 是辅助程序实现的协议版本。server 只接受自己支持的版本；版本不同或声明里没有版本时拒绝启动数据库，错误信息写出两边的版本。辅助程序与 server 要成对安装。

辅助程序运行中退出时 server 跟着退出，由服务单元把两者一起拉起。辅助程序因写本地日志失败而停下时以状态 75 退出（见上面的 `failstop`）；认得这个状态的 server 退出时写明失败码 `CLUSTER_DATABASE_LOCAL_WRITE_FAILED` 和数据目录，不认得的 server 把它当作一次普通的意外退出。这个状态不属于协议版本：两边版本不同不影响启动。`cluster-status` 问各成员 Raft 进度的问题同样不属于协议版本：早于它的辅助程序回失败，server 记 `unknown`。

## 升级集群的表结构

带新迁移的版本不能逐台滚动上线：三个成员共用一个数据库，迁移一执行，表结构对三台同时生效。集群用一个短的维护窗口完成这一步。

表结构是数据库记录的迁移标记的集合（版本号加名字），不是最高版本号。迁移按合入顺序而不是编号顺序进入构建：一个构建可能带 266 而没有 265，下一个构建两个都有，它打开的数据库就差 265。数据库的每个标记都是某个程序认得的迁移、并且缺了这个程序的一些迁移（不论缺的在列表的哪个位置）时，数据库落后于这个程序；缺的迁移在窗口里执行，编号更低的排在已执行的更高编号之后执行，和单机 server 启动时一样。成员报告与窗口记录的位置带全部标记的摘要，标记数和最高版本相同、中间不同的两个程序报告的位置不同。`gpuworks cluster upgrade` 判断新版本是否改表结构时比较的是两个 server 的 `database-migrations`，不是最高版本号（[CLI 参考](../reference/cli.md)，[ADR 0134](../adr/0134-schema-is-the-set-of-migration-markers.md)）。

- **换上新程序的成员先等待**。新版本的 server 在旧表结构上能启动：它继续提供数据库副本，业务保持关闭，并在数据库里记下自己的迁移列表。其余成员照常提供业务，但成员的资格确认要多数成员核对它的物料，而等待中的成员不参与核对：三个成员时，第二台换上新程序之后，剩下那台的资格确认续不上，至多一个资格确认窗口（随存储档位，`standard` 15 秒，`slow-storage` 29 秒）后它也停止业务，直到它被替换、迁移完成。所以带迁移的升级，业务从第二台被替换之后不久就停止，而不是从进入维护窗口才停止。等待中的成员对物料请求的拒绝另带 `X-Gpuworks-Material-Awaiting: cluster-upgrade`；剩下那台的续期只因回了这个头的成员凑不够票时，它把资格确认失效引起的拒绝（readyz 的 `proof_headroom`、`proof_expired`、`proof_missing`、`proof_stopped`、`no_business_generation`）换成窗口内的回答，升级进度回 `waiting`，并在日志里记一行 `material proof is blocked by a cluster upgrade`，带每个对等方的结果。第二台正在重启、还没以等待中的身份回答时不算：这段空档里资格确认先过期的话，回的仍是 `proof_expired`。其余拒绝（否定结论、要运维处理的状态、`stopping`、磁盘满）保留各自的代码（[ADR 0109](../adr/0109-member-serving-state.md) 决策 13）。比数据库表结构旧的程序仍然拒绝启动；缺少数据库里已有的某个扩展模块的程序也一样。
- **三步由数据库主成员执行**，每一步都要求三个成员报告的是同一份迁移列表：
  1. 开始：维护阶段从 `serving` 进到 `upgrading`。从这一刻起任何成员都不再接受业务写入，包括还在运行旧程序的成员。
  2. 迁移：核心的迁移和各扩展模块自己的迁移中未执行的部分依次执行一次，每个迁移与它的标记在同一个事务里提交。新版本多出一个模块时，它的表也在这一步建立。中途换主或失败后，在新的主成员上重做这一步，已提交的迁移会被跳过。
  3. 完成：维护阶段回到 `serving`，成员不需要重启，各自重新打开业务。
- **窗口内的回答**：每个成员对业务请求（包括 `/api/v1/readyz`）回 503，产品码 `CLUSTER_UPGRADE_IN_PROGRESS`，带 `Retry-After`。`/healthz` 照常回 200，正文是业务关闭时的那一份。因升级关闭过业务的成员读到维护阶段回到 `serving` 之后，在业务真正打开之前仍这样回答资格确认、代际与 leader 的过渡拒绝（`proof_*`、`no_business_generation`、`no_known_leader`、`leader_unreachable`，以及经转发回来的 leader 的 `no_known_leader`、`not_the_leader`、`forward_peer_undecided`），至多一个资格确认窗口。「真正打开」指代际已装上、资格确认有效，并且转发的成员到 leader 的成员通道已经得到一次计数的回答；经转发得到一次正常回答也算；出现否定结论或要运维处理的状态时立即改回各自的代码。
- **窗口内看进度**：每个成员在业务监听上回答 `GET /api/v1/cluster/upgrade-progress`，业务打开或关闭时都答，不需要登录（窗口内无法校验登录会话，会话记在业务库里）。内容只有状态码（`idle`、`rolling`、`waiting`、`window`、`migrating`、`unobserved`）、本成员业务是否已打开、迁移的已应用数与目标数、成员总数与已就位数，不含地址、版本和错误原文；同一秒内的请求共用一次读取。表结构不变的升级逐台替换成员时，业务一直开着，应答的成员经成员路由问其他成员各自运行的构建：有成员运行另一个构建就回 `rolling`，已就位数是运行应答成员这个构建的成员数（含自己）；不回答的成员不计，所以正在重启的那一个成员不会被数进去（[ADR 0123](../adr/0123-member-file-stream.md) 决策 6）。控制台收到带上述产品码的 503 后切到「控制面正在升级」页并轮询这份进度，成员恢复服务后自动重新加载。窗口内用浏览器新打开控制台，成员回一张自带全部内容的进度页，状态码仍是 503。
- **中止**只在还没有迁移被执行时可用，维护阶段回到 `serving`；这时成员要换回原来的程序。迁移执行之后没有退路，只能从升级前的备份恢复，所以升级前必须有备份。
- **替换主成员之前先交出主成员身份**。同一个监听器上还有 `lead` 步骤：它发给哪个成员，哪个成员就向当前的数据库主成员要来主成员身份，并在自己成为主成员之后才回答。原来的主成员随后可以停止，其余成员不必等一次选举。只有维护阶段是 `serving`、并且该成员的程序与数据库表结构一致时才接受，因为主成员就是提供业务的成员；交接没有在 10 秒内完成时回答里带原因，主成员仍是原来那个。交接期间正在取的集群备份不受损：备份在读取前后各确认一次主成员；主成员变了、读取中断或一时没有主成员，就稍等后重读，三次都不成才报错，不会留下半份归档。`status` 的回答另带该成员自己持有的 agent 连接数（`agent_connections`），成员说不准时不带这个字段：agent 的连接留在接受它的成员上，停止该成员会让这些 agent 重连一次，升级命令据此决定替换顺序。
- **这些步骤由成员自己的注册监听器提供**，调用方要出示集群成员的证书，也就是要在成员主机上以安装账户执行。业务关闭时管理会话不可用，所以它们不走管理接口。
- **以单成员方式运行的成员只回答状态**。只有一个成员的集群，它的成员一直这样运行；创建集群的那个成员在其他成员加入之后、自己下一次启动之前也是这样。它照常回答其他成员和集群命令向每个成员问的问题（状态、成员发现、仲裁事实、它在诊断采集里的那一份）；`begin`、`migrate`、`finish`、`abort`、`lead` 在它这里被拒绝，回答里带理由，集群不变。集群里已有其他成员时，这个成员重启一次后即可参与升级；只有一个成员的集群在新程序启动时应用迁移，`gpuworks cluster upgrade` 不需要它执行任何步骤。

目前的限制：

- 成员每次启动都报告自己的程序，等待升级期间每隔几秒重报一次。某个成员在窗口内被换成另一个版本的程序并启动后，它的报告随之改变，后面的步骤会被拒绝。不带这项功能的旧版本不会报告，这种情况察觉不到；迁移完成之后它会因为表结构比它新而拒绝启动。
- 成员停机时它最后一次报告仍然有效，只要多数成员在最近 30 秒内重报过，步骤就继续，停机的成员回来后再追上。
- 逐台替换程序并依次调用这些步骤的是提供集群的发行版的 `gpuworks cluster upgrade`；这个仓库的构建没有这条命令。控制台入口和入口层的进度展示还没有。
