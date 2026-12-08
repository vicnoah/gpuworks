# ADR 0127：节点间传输由协调它的进程持有，协调者不在时由目标节点会话所在的 server 接手，沿用原传输，存活由接收端的进度判断

日期：2026-12-05 · 状态：已接受（产品负责人 2026-12-07 接受；GWKS-778、GWKS-779），未实施（实现见补丁集 C）

## 背景

节点间的镜像与模型同步（peer copy）由 server 协调，字节由源与目标节点的 agent 直接收发。镜像由发起它的 server 进程里的 `runDirectImageSync` 协调，进程内用 `imageSyncOwners` 记下自己正在协调的传输；模型由 controller 一个 leader 任期里的 `runModelSync` 协调，任期内用 `modelSyncRuns` 记下。只有协调者会写这次传输的结局。

协调者可能在传输结束前消失：

- **镜像（GWKS-778）**：server 进程被杀、它的数据库辅助程序被杀，或因没有多数而停止，都写不了结局。行停在 `syncing`。重连沿用和停顿检测靠的都是 `updated_at`：两分钟内有更新就当它还在进行（`docs/how-to/peer-sync-models.md` 原写「两分钟内仍有进度则沿用原传输」）。但目标节点的镜像清单每分钟刷新一次这一行的 `updated_at`（`node_image_presence.go`），所以这一行永远显得新鲜，没有任何路径去处理它。
- **模型（GWKS-779）**：任期结束时 `cancelAllModelSyncs` 取消在途的传输，`runModelSync` 按「结束了的任期不写」的规则什么也不写。部署需要的模型会在下一次 reconcile 被重新要求；运维手动发起的同步不属于任何部署，行停在 `syncing`，手动重试也只返回这一行。

根因分类：定义。在途传输归谁、协调者不在之后归谁，没有定义；各条恢复路径用 `updated_at` 代替存活，而 `updated_at` 不表示有协调者。

还有一个事实决定了接手的做法：agent 处理 RPC 用的是 `context.Background()`，协议里也没有取消一个在途 RPC 的消息（按传输停止的 RPC 有，接手本身会用到）。所以协调者消失后，源节点可能还在发送，目标节点的接收端还在接收（接收端的登记 10 分钟过期）。

## 决策

1. **在途传输由协调它的进程（模型是任期）持有，持有就是存活。** 一行 `syncing` 的节点间传输，只要本进程里有协调者持有它的 transfer id（镜像的 `imageSyncOwners`，模型的 `modelSyncRuns`），就是活的，任何恢复路径都不动它。没有协调者持有的，协调者已经不在。`updated_at` 不再作为存活的依据，取代「两分钟内仍有进度则沿用」这条规则。

2. **由目标节点会话所在的 server 接手。** 传输的 RPC 都经目标节点的 agent 会话，所以持有目标会话的 server 接手（控制面集群里是 leader；不是 leader 的成员没有 agent 会话，从不接手）。接手的时机：
   - 镜像：源或目标节点重连时（`resumeDirectImageTransfers`）、这一行的停顿检测每次检查时、运维发起或重试时。
   - 模型：任期开始时一次。之后，接手时留下等待的行所等的节点（离线的目标或源）记在任期的内存里，路由 tick 在节点事件里看到其中之一时才排一次接手（`flushEventRoutes`），其他节点事件不读库也不排队。运维发起或重试时立即接手。

3. **接手不停原传输，沿用它。**
   - 先看结果有没有已经到达：镜像先问目标节点有没有这个镜像，有就记为已就绪。
   - 然后按这一行记下的源节点和限速重新发起。目标节点上原传输的接收端还在时，它会回答新的 listen「进行中」并给出自己的 transfer id。
     - 镜像：目标按镜像登记接收端，答出的可能是别的接收端（路径探测，或别的协调者的传输），所以**只有这个 id 等于这一行原来的 transfer id 时才沿用**，把持有改到原 id 上；其他接收端照旧算目标忙，接手失败。镜像的接手先以新 id 占下这一行，listen 回答后才改回原 id；这段时间里原接收端报来的结果因 id 不符被丢弃，代价是多一次传输（结果是已就绪时）或一次确认等待后以码结束。
     - 模型：以原 id 续传。目标按模型文件登记接收端，答出的总是这一行的接收端，沿用它，不论 id（与改动前相同）。
   - 模型的续传写入用条件更新（`ResumeModelSyncIfActive`：只在这一行仍是 `syncing` 且仍是这个 transfer id 时写，保留已收的计数），所以读行之后才到的目标结论不会被覆盖。
   - 接收端已经不在时，按原源与限速重新开始传输。

4. **沿用的接收端，存活由它的进度判断。** 沿用之后，本进程不知道源节点还在不在发。确认等待从接收端最后一次进度算起：只要已收字节还在变，就重新计时；一整个确认等待（镜像 `imageTransferConfirmWait`，模型 `modelSyncConfirmationTimeout`，都是 2 分钟）里没有变化又没有结论，就停掉这个接收端，并以 `PEER_TRANSFER_INTERRUPTED` 结束。停止是为了让之后的重试从头开始；agent 在接收返回后才放掉接收端，紧接着的重试若碰上还在停止的接收端会再次沿用它，没有进度，一次确认等待后再以这个码结束。模型的这条规则适用于每一个沿用的接收端，不只接手时：本任期没有 run 驱动它，它的协调者同样不在本任期。

5. **源节点不回来，以码结束，可以重试。** 接手时这一行记下的源节点不在线，就给它 1 分钟回来（模型从本任期第一次看到它在等时算起，按行记）。到时仍不在：镜像记为 `failed`，模型记为 `download_required`，`transfer_error_code` 都是 `PEER_TRANSFER_INTERRUPTED`，保留原源与限速供重试。运维的手动重试不等。这一条只在源节点确实不在线时用这个码；源在线、但已经没有这个镜像，或接手在宽限内一直失败，用不带这个码的说法。

6. **结束了的协调者什么都不写，也不再开始新的传输。**
   - 模型：`cancelAll` 在取消的同时忘掉本任期的全部 run，并记下本任期已结束（下一任期开始时清除），所以它留下的确认计时器找不到 run，不会让下一任期以同一 transfer id 续传的传输失败；传输循环在 `modelSyncRuns` 的锁内检查这一标记与任期的 context，运维的发起不带任期的 context，同样在 `cancelAll` 之后登记不了 run。
   - 镜像：会话代际结束（本进程不再服务这些节点，例如 leader 让位）时，传输被取消，协调者不写失败，留给下一个持有目标会话的 server 接手；运维的取消照旧写自己的结局。

7. **新码 `PEER_TRANSFER_INTERRUPTED`**（`messages.ErrorPeerTransferInterrupted`），en/zh 文案同一改动补齐，API 参考的镜像错误码表列出它。

## 不采用的方案

- **接手时先停掉原接收端，再以新 id 重新开始。** 停止 RPC 先回答「stopping」，接收端要等接收返回才从登记里去掉，紧接着的新 listen 会撞上它，结果是沿用了刚停掉的接收端；也白白丢掉了源节点可能还在发的数据。
- **继续用 `updated_at` 判断，只是把清单刷新排除在外。** `updated_at` 表示的是这一行被写过，不是有协调者；把某一种写排除在外，换一种写又会出同样的问题。
- **把协调者写进库（持有者 id、租约）。** 要新增持久化事实和续租写入，每条在途传输每个周期一次写；而「本进程里有没有协调者」在内存里就能回答，持有目标会话的只有一个 server。
- **由 agent 在失去 server 后自行结束传输。** agent 不知道 server 是暂时断开还是永久离开；改协议还要处理新旧 agent 混跑。

## 代价（按 1000 节点 / 3000 实例）

- 模型：任期开始时一次查询 `state = syncing AND acquisition = peer`（走 `idx_model_files_state`，在途的行很少）。节点事件在路由 tick 里只查任期内存中等待的节点集合，不读库；只有等待的节点回来时才排一次接手。CI 守住的路由用例（`TestReconnectStormCostsReadsPerTickNotPerEvent` 等）不变。
- 镜像：接手发生在已有的重连与停顿检测路径上，每行一次 `ImageExists` 询问，不新增周期性工作。
- 不新增表、列或持久化事实。

## 验证

- 在 master 上失败、在修复后通过的确定性用例：controller 的 `TestTheNextTermTakesOverAnOperatorsPeerSyncTheEndedTermLeftSyncing`、`TestTheNextTermAdoptsAReceiverThatOutlivedTheEndedTerm`、`TestAnAdoptedModelReceiverThatStopsReceivingBecomesRetryable`、`TestARetryOfAPeerSyncAnEndedTermLeftSyncingStartsItAgain`、`TestATakenOverPeerSyncWhoseSourceStaysAwayBecomesRetryable`、`TestATakenOverPeerSyncResumesWhenItsSourceReconnects`、`TestAnEndedTermWritesNothingAboutItsCopies`；hub 的 `TestAReconnectTakesOverAPeerImageCopyWhoseDriverIsGone`、`TestAReconnectCopiesAgainWhenTheOldReceiverIsGone`、`TestAnAdoptedImageReceiverThatStopsReceivingFailsRetryably`、`TestATakeoverDoesNotAdoptAnotherReceiver`、`TestATakeoverFindsTheImageAlreadyOnTheTarget`、`TestAStartOnAPeerImageCopyWhoseDriverIsGoneCopiesAgain`、`TestAPeerImageCopyWhoseDriverIsGoneFailsWhenItsSourceStaysAway`。守住不变行为的用例（master 上同样通过）：`TestAReconnectLeavesAPeerImageCopyThisProcessDrivesAlone`、`TestATakeoverPassLeavesTheTermsOwnCopyAlone`、`TestATakeoverFromAStaleListLeavesAVerdictAlone`，以及路由 tick 的 `TestOnlyANodeATakeoverWaitsForQueuesAPassAtTheTick` 与已有的 `TestReconnectStormCostsReadsPerTickNotPerEvent`、`TestAnEndedSessionEpochWritesNothingAboutItsImageCopies`。测试用的目标节点替身按 agent 的真实行为回答：接收端还在时 listen 回答「进行中」与它自己的 id，停止先回答、稍后才放掉接收端。
- 控制面集群的交接矩阵（`internal/server/cli` 的交接用例，带 `dqlite,hamatrix` 标签，随它所在的 PR 合入）中 GWKS-778 的 `E14/C8`、`E9s/C8` 与 GWKS-779 的 `E10/C7` 从已知未解决清单里删除，按严格规则通过。
- 真实集群：在运维的模型同步与节点间镜像同步进行中杀掉 leader，传输被接手（沿用或重新开始）或以 `PEER_TRANSFER_INTERRUPTED` 结束，没有一行停在 `syncing`。

## 后果

- `docs/how-to/peer-sync-models.md` 的「重试与恢复」改为描述接手，不再有两分钟规则。
- 只要目标节点连着，协调者消失后的传输都会被接手或以码结束，之后可以重试。最坏的时长：源 1 分钟宽限（镜像按停顿检测 30 秒一次检查，最多约 1.5 分钟）加上沿用后的进度判断（每个确认等待检查一次，最后一次进度之后 2 到 4 分钟）。
- 目标节点一直不回来时，镜像行由已有的 15 分钟静默规则结束；模型行保持 `syncing`，直到目标回来或运维取消，这与目标离线时的其他模型状态一致。
- 以后新增节点间传输的种类，按同一条规则：存活看本进程或本任期里有没有协调者持有，接手由持有目标会话的 server 做，沿用原接收端、看进度。
