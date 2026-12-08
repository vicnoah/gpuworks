# ADR 0024: 数据面 lane 断开时不回退控制面

日期：2026-09-24 · 状态：已接受 · 取代 `artifacts/archive/2026-09-08-tunnel-bandwidth/plan.md` §3.2「data lane 单独掉线」一条

双通道隧道（ADR 前身：`artifacts/archive/2026-09-08-tunnel-bandwidth/plan.md`）原计划在 data lane 掉线期间，把 tunnel/logtail/model.\*/image.\* 这些数据面 stream kind 回退到 ctrl session，「正在飞行的 stream 失败（proxy 返回 502，与今天断线行为一致）」。这个回退违背了双通道设计本身的隔离目的：agent 数据面独立退避重连，上限 30 秒，这段窗口内推理代理、日志跟随、镜像/模型传输的全部流量会挤上 ctrl session，拖慢心跳、状态上报与 web 终端，把一次数据面故障放大成控制面故障，最坏情况下让心跳超时把在线节点误判离线。更细的问题是探测竞态：TCP 已经断开但 yamux 尚未通过 keepalive/读循环察觉（`IsClosed()` 仍报 `false`）时，新流按旧逻辑仍会尝试开在这个「看起来健康」的死 session 上，写头失败后直接向上传播成 502，而不是任何形式的重试。

现在把 `Session` 的 data lane 状态显式分为三态：`none`（从未 attach 过——老 agent、`--data-lane=false`、`server_dial`，单通道是它们的正常、永久形态）、`attached`（当前健康）、`detached`（attach 过，当前掉线）。`none` 态维持原计划的行为，数据面 kind 继续走 ctrl，因为这类节点本来就只有一条物理连接。`attached` 态直接用 data lane。`detached` 态不再回退 ctrl：调用方在自己的 context 内等待 data lane 重新 attach，等待上限是一个固定常量（`hub.dataLaneReattachWait`，5 秒），够覆盖 agent「attach 成功后掉线，第一次重连立即进行、不过退避」这一常见情形的一次往返；等不到，返回类型化哨兵 `hub.ErrDataLaneUnavailable`，调用方按连接级失败处理。

探测竞态的收敛**只在确认会话真的死亡时才生效**：`OpenStream` 失败且该 session 此刻 `IsClosed()` 为真（go-yamux v5 在把由关闭引发的错误返回给调用方之前，一定先设置内部 shutdown 标志再关闭 `shutdownCh`，所以调用返回后立即查 `IsClosed()` 不会漏判也不会误判），或者流已经开出但写头失败（yamux 的发送路径是 fire-and-forget，写失败是这条路径上唯一拿得到的信号，因此无条件按死亡处理）——这两种情况才标记为 detached 并 `Close()` 该 session，再走等待重连-重试，全程不落到 ctrl 上。`OpenStream` 因 ctx 取消/超时、资源作用域限制、流号耗尽等原因失败时，session 本身仍然健康，直接把错误原样返回给调用方，不 detach、不重试、不 close——早期实现曾对任何 `OpenStream`/写头失败都无条件 detach，这会把一次请求取消放大成节点级数据面不可用（等待的 lane 明明还在，却被误判为已断，直到它真的断开才会被替换），已改正。

流已经开出、请求还没拿到响应时 data lane 死亡（2026-10-09 补充）同样按「这个节点的数据通道不可用」报告：数据通道上开出的流（`hub.laneStream`）在读写出错且所属 yamux 会话此刻 `IsClosed()` 为真时，把错误包成 `ErrDataLaneUnavailable`，并立即把这条 lane detach。判断是确定的：go-yamux v5 在用 `stream reset: connection closed` 强制关闭会话内所有流之前已经置好 shutdown 标志；agent 单独 reset 某个流（拨引擎失败、引擎断开）时会话仍然存活，错误原样保留，proxy 照旧回 502。于是 proxy 在响应头之前遇到这类失败，与开流时 lane 已断一样回可重试的 503（带 `Retry-After`），多副本时由连接级重试换副本。响应头已经发出之后的断开改不了状态码，客户端看到的是被截断的响应。

等待从会话改为按节点（2026-11-27 补充）：agent 重连时 server 先注册新会话、关闭旧会话，原来等在旧会话 detached lane 上的开流会被唤醒成错误，而节点的新会话其实已经（或马上）在表里。现在 `Hub.OpenTunnel` 改为按节点等：旧会话关闭后改等同一节点的下一个会话，agent 再掉一次也继续跟到再下一个；节点此刻没有会话时，只有最近 30 秒内有过心跳的节点才值得等，否则仍立即回答 `node not connected`，是否值得等只在进入等待时判断一次，不随每次唤醒重读库。一次开流遇到的所有等待（等会话、等该会话的 data lane、等下一个会话）共用同一个 5 秒预算，所以单副本最多等 5 秒这一条仍然成立。预算用完时回 `ErrDataLaneUnavailable`（可重试的 503），`message` 按没等到的东西分别是 `has no live agent session`、`data lane did not reattach within 5s` 或 `agent session did not accept the stream within 5s`；预算自己的截止时间不会冒充调用方超时变成 502，调用方自己取消或超时仍返回调用方的错误。等到的新会话如果属于双通道 agent（签发过 `session_id`、data lane 还没挂上），这批积压的开流在剩余预算内等它的 data lane，不转到新的 ctrl 连接上，所以本节「detached 不回落 ctrl」的约束没有放宽；没等就直接找到的会话按上文三态路由，不变。等待按节点唤醒：某个节点注册或注销只唤醒等这个节点的开流，fleet 重连风暴里不会唤醒全部等待者。data lane 的 hello 先于签发它 `session_id` 的 ctrl 会话到达本成员（换主时的转发会话）时，最多等 3 秒让该会话注册，再按原逻辑 attach 或回 `stale_session`；等待中注册了另一个 id 的会话，说明出示的 id 已失效，立即拒绝；server 停止会话时等待立即结束。推理网关不因为 data lane 断开在同一副本上重发：重连由 hub 的按节点等待接住，网关仍按 ADR 0023 换副本或回 503。这一补充有三处代价：其一，旧会话关闭后不再按心跳判断节点是否值得等，一律等满剩余预算，所以节点真的挂掉时，多副本部署换副本最多比原来晚 5 秒（原来 ctrl 会话一关就立即回 503、立即换副本）；其二，没有重连、直接找到会话时，开流同样受这 5 秒预算约束，会话健康但开流卡住（例如 yamux 的 `OpenStream` 等不到窗口）时，5 秒后回 `agent session did not accept the stream within 5s`，原来会一直等到请求自己超时；其三，「data lane 会来」是按会话签发过 `session_id`（agent 用 `?lane=ctrl` 接入）推断的，如果 agent 的 `?lane=data` 升级一直被拒（例如中间代理不放行第二条 WebSocket），会话会一直处于 `none` 态、平时在 ctrl 上正常服务，但每次重连期间积压的开流都要等满 5 秒拿到 503，原来它们会在新会话的 ctrl 上成功。

代价是明确的：detached 窗口内，单副本部署收到的请求会等最多 5 秒再拿到一个可重试的 503（带 `Retry-After`），而不是立即失败的 502；多副本部署由推理网关的连接级重试（ADR 0023）换到另一个副本兜底，用户侧通常感觉不到。这个代价被认为远小于把数据面故障放大成控制面故障的风险，尤其是控制面延迟一旦失控可能连带触发节点误判离线、正在运行的实例被判定失联等更严重的连锁后果。

不做的事：不新增持久化数据结构，不改协议 wire（`DataHello`/`SessionID`/`stale_session` 拒绝逻辑不变）；`file.large_read`（`OpenLargeFileRead`）维持它更严格的既有语义——要求已经 `attached`，`none` 与 `detached` 都直接拒绝，不等待，因为这个 stream 的契约本来就是「没有 lane 就没有这次抓取，调用方立刻走另一条路径」，多等 5 秒只会拖慢那条回退路径。

后续：agent 上送的指标与日志批次也按本规则路由，见 [ADR 0064](0064-telemetry-stream-on-the-data-lane.md)。另，`server_dial` 节点在 agent 开启数据通道时同样由 server 拨入第二条通道，并非永久处于 `none` 态。

另：数据通道被换下时（成员不再领导数据库、同一节点的会话被替换、同一会话的数据通道被替换），声明了 `datalane.retire` 的 agent 的旧通道不再关闭，改为退役，进行中的推理流跑完为止，见 [ADR 0096](0096-inference-streams-survive-a-session-move.md)。`none` 态不变。

另：[ADR 0110](0110-session-migration.md) 实施后，会话结束时数据通道退役还是关闭，不再由各条结束路径各自决定，统一由会话的 `End(reason)` 按结束原因查表执行，晚于会话结束才挂上的数据通道也按同一张表处理。
