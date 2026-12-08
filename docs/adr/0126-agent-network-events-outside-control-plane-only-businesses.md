# ADR 0126: 只由控制面回答的业务不随 agent 网络事件另做高可用保证；其中经 agent 会话的路由按 agent 路径的业务保证，由路由分类守护

日期：2026-12-05 · 状态：已接受，决策 3 已实施（三成员控制面集群高可用验证的边界；产品负责人 2026-12-06 接受；决策 3 的检查 `scripts/sessionreach` 2026-12-07 起由 `make check-architecture` 运行）

## 背景

三成员控制面集群的高可用验证按「业务 × 集群事件」逐格给出期望与检查。事件里有两类只作用在 agent 一侧：

- **leader 与 agent 之间网络断开**：成员之间照常连通，落在 leader 上的 agent 连接与 server 主动拨号的连接断开。
- **agent 主机网络抖动**：agent 所在主机断网 2 s、10 s 或 40 s 后恢复。

这两类事件改变的是 agent 会话：会话结束、经入口改落到别的成员、重新登记、节点短暂显示离线，以及期间发往该节点的操作失败。agent 接入、会话保持与中继改接、数据通道、server 主动拨号、节点在线状态、部署与实例操作、模型与镜像下发、终端与日志跟随等业务的期望都写在这些事件的格子里（[ADR 0024](0024-data-lane-no-ctrl-fallback.md)、[ADR 0074](0074-node-connection-state-from-sessions.md)、[ADR 0110](0110-session-migration.md)）。

还有一批业务的回答只用到复制数据库与成员自己的内存，不经过任何 agent 会话：

- `/v1/models` 模型列表，以及网关侧的 API key 与平台令牌鉴权；
- 登录、会话、单点登录与口令；
- 设置类单例写入，以及写进成员本地 `server.yaml` 的配置；
- 资源目录读写（模型、镜像、模板、网络、优先级、拉取规则、存储配置）；
- API key、平台令牌与 SSH key 轮换；
- 在成员之间复制的物料写入（模型图标、导入的数据集与分词器、模板、server 升级包）；
- 插件管理、server 自升级与重启、体验环境；
- 控制台读（仪表盘、事件、通知、清单）与诊断包；
- Kubernetes 与 Slurm 的接入与上报；
- AI 助手、MCP、显存估算与模型适配；
- 企业版的授权检查与锁定、授权申请码、导入与节点授权。

验证表里这些业务与上述两类事件相交的格子共 38 个，至今都是「未知」。它们没有自己的失败方式：事件不碰它们的路径，于是它们在事件期间的行为就是没有事件时的行为，已由「无事件」一列与成员、存储类事件的格子覆盖。要逐格证明这一点，得在每次 agent 网络事件里给 19 类业务都加负载，在真机上又花一轮时间，却只能得到「与无事件相同」这一个结论。

前提「不经 agent 会话」并不是对每条路由都成立。逐条核对这些业务在管理接口上的 195 条路由，加上 `/v1/models` 与网关鉴权（处理函数及其调用的辅助函数与服务各两层以上）的结果：

- **完全不经会话**：模型列表与网关鉴权、登录与口令、本地配置、key 与令牌轮换、插件、体验环境、显存估算。企业版的授权代码不调用 agent 会话。
- **只读会话状态来显示**：检查更新时随查询带给发布渠道的在线节点数（`GET /api/v1/updates`、`POST /api/v1/updates/prefetch`，经方法值 `fleetReport` 读 `Online`）、仪表盘（`GET /api/v1/dashboard/summary`、`GET /api/v1/dashboard/attention`），以及资源目录里的多条读与少数写返回的节点在线、能力、复制进度字段。它们照常回答，只是显示的值跟着节点状态变。
- **调用会话**：
  - Kubernetes 与 Slurm：`DELETE /api/v1/slurm/clusters/{uuid}`（踢下随条目删除的节点）、`PUT /api/v1/kube/clusters/{uuid}` 与 `PUT /api/v1/kube/clusters/{uuid}/pools`（向节点下发设置、调用节点）；
  - 设置：`PUT /api/v1/settings/{key}`，只在 `orphan_cleanup` 时向每个在线节点推送一次同步；
  - 资源目录：`DELETE /api/v1/images/{id}/nodes/{uuid}`、`DELETE /api/v1/models/{id}` 与 `POST /api/v1/models/batch-delete`（释放部署目录时推送给节点）、`DELETE /api/v1/models/{id}/nodes/{uuid}`、`DELETE /api/v1/models/{id}/storages/{storage_id}`、`DELETE /api/v1/nodes/{uuid}`、`POST /api/v1/nodes/{uuid}/token/regenerate`、`PATCH /api/v1/nodes/{uuid}/accelerator`、`PATCH /api/v1/nodes/{uuid}/runtime`、`PUT /api/v1/nodes/{uuid}/labels`、`POST /api/v1/models/local`、`POST /api/v1/models/local/preview`、`POST /api/v1/models/{id}/register-path`；
  - 物料写入：`POST /api/v1/images/import` 带 `runtime_image` 时；
  - 诊断包：`POST /api/v1/diagnostics/bundles`，在应答之后的后台采集里；
  - AI 助手与 MCP：`POST /api/v1/ai/ask`、`POST /api/v1/mcp`，助手的工具在进程内重新进入路由，读哪条路由由模型决定，其中包括调用节点的读与连接诊断。

所以边界不能按业务整行画，也不能按文件或包画：会话读多半在共享的辅助函数里（节点连接视图、列表行读取、就位汇总、节点同步），好几个包装 hub 的依赖看名字认不出来（诊断、AI 助手、agent 升级、卡健康、模板保存、批处理、用量上报、健康检查的会话计数），而且同一个依赖的方法有的经会话、有的不经，AI 助手与 MCP 重新进入整个路由，还有文件同时包含两类路由。

## 决策

1. **这些「业务 × 事件」组合不在高可用保证范围内，验证表里记为不适用。** 范围是上面列出的业务与「leader 与 agent 之间网络断开」「agent 主机网络抖动」两类事件相交的 38 格。理由：事件不改变这些业务回答所用的任何东西（复制数据库、成员内存、外部服务），它们在事件期间与没有事件时相同；这一点由决策 3 的分类守护，而不是由每次事件里的负载证明。这不是说这些业务在事件期间可以失败：它们在「无事件」一列与成员、存储、升级类事件里的期望不变，事件期间同样适用。
2. **其中经 agent 会话的路由按 agent 路径的业务保证。** 背景里「调用会话」的路由在这两类事件期间的行为，由它所操作的节点或资源那一行规定：发往不在线节点的调用与节点操作、模型与镜像下发、诊断的格子相同（离线节点的调用失败并带码，节点回来之后照常；推送类在节点重新登记时按期望状态补齐）。AI 助手与 MCP 的工具调用按被调用路由的行。「只读会话状态来显示」的路由照常回答，显示的在线、能力、进度按节点在线状态那一行的期望变化（离线判定的上界写在那一行），不另设期望。
3. **每条路由归类，每个依赖成员归类，类别由静态的引用检查守护。**
   - **路由分类表**：在 `internal/server/api` 的全量路由清单旁边加一张表，每条路由三选一：`control_plane`（不读也不调用 agent 会话）、`session_display`（只读会话状态来显示）、`session`（调用会话）。新增路由必须归类，表与路由清单（`fullRouteInventory`）对不上时测试失败。
   - **依赖成员分类表**：`Deps` 的每个字段都归类，表与 `dependencies.go` 同处维护。函数字段整体归为一组；接口字段与具体类型的字段（例如 `Lists *deployment.Lists`、`Terminal *webterm.Manager`、`Providers`、`Networks`）按每个导出方法归组；嵌套结构里的钩子按各自的类型归类（例如 `Health.SessionCount`、`AgentUpgrades.Errors`）。三组：
     - `read`：读取 agent 会话的状态。例如 `Online`、`NodeCaps`、`Health.SessionCount`、`UsageReport` 的预览（在线数取会话计数）、`Preparation` 的复制进度读、`Lists`（装配时带着 `Online` 与准备进度）、`AgentUpgrades.Service` 的 `Fleet`、`Preview`、`ContinuePreview`、`Create` 与 `UpgradeNode`（只读 `Transport` 给出的会话是否在线来判断候选节点；推送与调用发生在之后的升级执行器里，不在请求里）。
     - `call`：向 agent 会话或节点主机发送、等待或打开流，包括经 SSH 到节点主机（主机断网时同样不通）。例如 `CallNode`、`KickNode`、`NodeSync`、`ImageFetch`、`NodeInstaller`、`NodeRuntime.RestartRuntime`、`CardHealth.Detail`、`CatalogTemplates`（经网关探测实例）、`Diagnostics.StartBundle`、`AI.Ask` 与 `AI.ToolEnv`，以及 `Preparation` 里的重试缓存复制。
     - `none`：不经会话。例如 `AI.Available`、`AI.ModelFit`、`AI.InstanceFindings`、`Diagnostics.Bundles`、`Diagnostics.OpenBundle`、`AgentUpgrades.Service.BeginServerUpgrade`、`WakeHeld`（网关自己内存里挂起的请求）、`Terminal`（只用 store 做准入与审计）。
     初始归类按 `internal/server/app` 里的装配逐个核对实现得出。新增字段或方法不归类时测试失败（用反射列出 `Deps` 的全部字段，以及接口字段与具体类型字段的导出方法，与表比较），所以新的包装 hub 的依赖，无论是函数、接口还是具体类型，都不会漏掉。

     2026-12-07 实施时补记：`Store`（`*store.Store`，八百多个方法）与 `Log`（`*slog.Logger`）不逐个列方法，在表里整体写作 `Store.*`、`Log.*` 归 `none`。store 包不能导入 hub（hub 导入 store，反过来是导入环），日志只写日志；检查断言整体归类的类型所在的包不导入 `internal/server/hub`，测试只允许这两个类型整体归类，其余具体类型仍逐个方法归组。
   - **整体使用一个字段时取它最强的组**：处理函数不调用方法、而是把字段本身当作值使用（作为参数传出、赋给变量或结构、对它做类型断言、取它的方法集）时，按这个字段所有方法中最强的组计（`call` 强于 `read` 强于 `none`）；经类型断言得到的方法同样如此，不另列。因此一个字段的方法跨组、又被整体传出时，按 `call` 计。现在就有这种情况：列表、就位汇总与仪表盘把整个 `Preparation` 传给 `deployment` 包，而 `Preparation` 里有调用节点的重试缓存复制。实施时先把重试缓存复制从 `Preparation` 移到已有的 `ModelTransfers` 接口上（它同样由控制器提供，整体归 `call`；只有 `POST /api/v1/models/{id}/nodes/{uuid}/cache/retry` 用到这个方法），`Preparation` 只剩读取方法，归 `read`。这样不新增 `Deps` 字段，不触动 `api_deps_fields` 预算。以后遇到同样的情况也这样把方法移到同组的接口上，不在检查里加例外。
   - **与 nil 比较不算使用**：处理函数里 `a.d.X != nil`、`a.d.X == nil` 这类判断依赖是否装配的比较，不算到达任何组；只有调用方法、或把字段当值传出、赋值、断言才算。所以「助手是否可用」「诊断是否可用」这类判断不会让只读路由到达 `call`。
   - 经一个返回整个字段的辅助函数取用时（例如 agent 升级的各路由经同一个函数取 `AgentUpgrades.Service`），按整体使用计，这些路由都至少到达 `read`；其中只读 store 的列表与详情因此归 `session_display`，这是预期的多报，不为它加例外。
   - **检查的算法**：在 `internal/server/api` 包内建一张引用图，边是静态调用，以及对函数、方法值、闭包的任何引用（取了方法值或写了闭包，就当作会调用它）；不按接口或函数签名展开到所有实现。从每条路由的处理方法出发沿图走，到达对 `a.d` 上某个字段的选取或对它的方法调用时，按依赖成员分类表的组判定：`control_plane` 的路由不能到达 `read` 或 `call`，`session_display` 的路由不能到达 `call`。违反即失败并输出路径。把会话依赖装进一个服务的构造函数（例如 `a.deployments()`）算作到达构造函数引用的全部成员；只用到该服务其他方法的处理函数，拆出不带会话依赖的构造，或改归 `session` 并写明原因，不加例外名单。不按接口展开是有意的：按所有实现展开会经 `net/http` 与数据库事务回调到达每一个会话字段，按函数签名展开会让每个 `func()` 值都指向某个调用节点的闭包，路由无一能通过。
   - **路由到处理方法的对应**：清单来自运行时的 `chi.Walk`，处理函数被鉴权、动作与适配器包着，所以检查从源码里的注册语句取对应：嵌套的 `r.Route` 前缀、插件路由、`analyticsRoute` 这类适配器、注册处写的闭包，以及处理函数就是 `Deps` 字段的路由（`ProxyV1`、`PlaygroundV1`、`UIHandler`、`AgentConnect`，后三者归 `session` 或 `control_plane` 直接写在表里）。取出的路由集合与 `fullRouteInventory` 不一致时检查失败。
   - **检查看不见的地方，按类别写死**：路由表构建时存进 `apiHandlers` 字段、之后才调用的闭包，以及在进程内重新进入路由的处理函数（AI 助手与 MCP 的工具）。后者的路由固定归 `session`；前者在检查里当作从构建处引用，构建时引用了会话依赖的闭包不能存进 `control_plane` 路由会用到的字段。
   - **`/v1/models` 与网关鉴权**在 `internal/server/proxy`，那里不依赖 `internal/server/hub`，经 `Tunneler` 接口（`Proxy.hub`、`routeTable.hub`、`retryTransport.hub` 三个字段；2026-12-06 更正，原文漏了网关重试传输上的第三个）接触 agent。同一个检查从 `ModelsHandler` 与按 key 鉴权的函数出发，到达这三个字段的选取或 `Tunneler` 的方法即失败。
   - **企业版的授权路由**不在本仓库，经扩展注册。它们的分类与检查由企业仓库按同一规则做；在那之前，授权检查与授权申请两行的 4 格只以本次核对为依据。
   - 检查用 `golang.org/x/tools`（已在 `go.mod` 里，`scripts/` 里已有用例）加载这两个包，放进 `scripts/`、由 `make check-architecture` 运行，不进默认 `go test ./...`；两张表的完整性由 `internal/server/api` 里的普通测试检查。
4. **范围随分类走，不随业务名单走。** 以后某条 `control_plane` 路由开始用会话，它要么改归 `session`、按决策 2 由 agent 路径的业务保证，要么去掉对会话的依赖；不会悄悄让决策 1 的前提失效。一行业务里 `session` 路由多到决策 1 不再成立时（例如批处理按节点执行），这一行与这两类事件的格子回到验证范围。批处理正是如此，所以不在这 38 格里。

## 不采用的方案

- **在每次 agent 网络事件里给这些业务加负载，逐格做真机验证。** 每次事件多加 19 类负载，换来的只是「与无事件相同」。更要紧的是它守不住以后的改动：一条路由今后开始调用会话，真机场景不会知道。
- **按包或文件画边界（例如「这些文件不引用会话字段」）。** 核对时已经看到：会话读多半在共享辅助函数里，处理函数所在的文件不引用会话字段也会到达；几个包装 hub 的依赖不在会话字段名单上；同一个文件里两类路由都有。这样的规则既漏掉真实的到达，又会误伤。
- **用会话依赖一调用就 panic 的路由测试。** 只能覆盖测试请求走到的分支。条件分支（只在 `orphan_cleanup` 时推送、只在带 `runtime_image` 时调用节点、应答后的后台采集、助手按模型选择调用的工具）都要专门构造输入，漏一个就漏一条路径。引用图按所有路径算，宁可多报。
- **按接口或函数签名展开的调用图（类层次分析）。** 在这棵树上试过：按所有实现展开时，创建 API key、登录、保存遥测导出、启用插件这些路由都经 `net/http` 与数据库事务回调到达全部会话字段；只在本包内按签名展开时，每个 `func()` 值都指向清理存储缓存里调用节点的那个闭包，几十个无关的处理函数被判为到达。两种都无法作为守护。
- **把整行业务记为「不经 agent」、不列例外路由。** 与核对结果不符，读者会以为删除节点、给节点打标签在 agent 断网时也照常成功。

## 取舍

- 引用图会多报：取了方法值、写了闭包就当作会调用，构造函数引用的成员全算到达。多报时改代码让路径变清楚（拆出不带会话依赖的构造），或改归 `session`，不加放过的名单；代价是少数处理函数要重构。
- 引用图也会漏：不按接口展开，所以经 `a.d` 以外的接口值接触会话的路径看不见。依赖成员分类表要求 `Deps` 的每个字段都归类、整体使用时取最强的组，会话只能经 `a.d` 进入这个包，前提是 `internal/server/api` 不导入 `internal/server/hub`（现在不导入；检查同时断言这一点，导入时失败）；剩下的盲区在决策 3 里按类别写死。
- `session_display` 承认在线、能力、进度这些显示值会在事件期间变化；这是节点状态的期望，不另算为这些业务的失败。
- 来自客户端主机自己的请求（例如 Slurm 主机上的上报脚本）在该主机断网时到不了 server，是客户端网络的问题，不在任何一行的保证范围内，客户端按自己的重试处理。
- 决策 1 只排除两类 agent 侧事件。成员停机、成员之间断网、存储卡顿、失去多数、升级窗口等事件对这些业务的期望不变，仍要验证。

## 代价（按 1000 节点 / 3000 实例）

运行时没有新增路径、状态或持久化事实。检查只在构建与 CI 里跑，代价与路由数、调用图大小相关，与节点和实例数无关。高可用验证少了 38 格的真机负载。

## 验证

- 路由分类表覆盖 `fullRouteInventory` 的每一条，类别取值只有三种；新增一条路由而不归类时测试失败。依赖成员分类表覆盖 `Deps` 的每个字段，以及接口字段与具体类型字段的每个导出方法；新增字段或方法而不归类时测试失败。
- 现有路由的初始分类按背景的核对填写：调用会话的路由归 `session`，只读会话状态来显示的归 `session_display`，其余归 `control_plane`；背景业务以外的路由按同一办法逐条归类。
- 按背景的核对，对现有代码（先完成上面移动重试缓存复制的改动）运行检查的预期结果是：创建 API key、登录、保存遥测导出、启用插件、server 升级这些路由不到达任何 `read` 或 `call` 成员；检查更新只经 `fleetReport` 到达 `Online`；仪表盘与节点列表只到达 `read` 成员；`/api/v1/agent-upgrades` 下的各条路由（含只读 store 的列表、详情与条目）都到达 `read`、归 `session_display`，按上面的整体使用规则这是预期结果。实施的 PR 写明第一次运行的实际结果，与预期不符的逐条说明是改分类还是改代码。把一条 `session` 路由（例如 `PUT /api/v1/nodes/{uuid}/labels`）改归 `control_plane` 时检查失败并输出经节点同步辅助函数的路径；让一个 `control_plane` 处理函数经辅助函数调用 `Online`，或调用一个新加的 `call` 成员，检查失败。
- 检查自身的测试：给一个夹具包，含经同包辅助函数、方法值、闭包、服务构造与存进处理器字段的闭包到达会话依赖的五种路径，各断言被发现；把一个方法跨组的字段整体传出、或对它做类型断言时，按最强的组判定；只把字段与 nil 比较的处理函数不报；不到达的处理函数不报；经接口的无关调用不被展开成到达。
- 源码里取出的路由集合与 `fullRouteInventory` 一致；故意漏写一个适配器的识别时检查失败。

## 后果

- 验证表把这 38 格记为不适用，并在每格写明「见 ADR 0126」；agent 网络事件的真机场景只给 agent 路径的业务加负载。
- 新增路由多一步归类；`Deps` 新增的字段或方法同样要归类。
- 把重试缓存复制从 `Preparation` 移到 `ModelTransfers`，是这个决定要求的一处代码改动；方法跨组的其他字段（例如 `NodeRuntime`）以后被整体传出时，同样先拆。
- 背景里的「调用会话」路由在这两类事件期间的期望，由节点、部署、模型与镜像、诊断各行负责；那些行的格子仍在验证范围内。
