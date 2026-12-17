# ADR 0139: callable 模板可以声明自带接口，网关按路由转发、不读内容；每个部署另有一个按路径寻址的地址 `/serve/<服务名>/`

日期：2026-12-10 · 状态：已接受

## 背景

网关只有一个入口：`/v1/*`。请求按 body 的 `model`、`?model=` 或 `X-GPUWorks-Model` 选部署，路径原样转发到实例的 API 端口；只有 `/v1/tokenize`、`/v1/detokenize` 这两条由代码写死的辅助路由会改写上游路径（`proxy/auxiliary.go`）。模板的 `api.operations` 只能从注册表里选操作，`endpoint` 只能取该操作允许的路径，注册表注释写明「模板不能注入任意路由」。

用户的镜像各式各样。一个时序异常检测服务提供 `POST /api/v4/bianque-inference`、`/api/v4/bianque-threshold`、`/api/v2/bianque-escape` 等接口，路径不在 `/v1` 下，也没有健康接口。现在唯一的接法是在容器里再起一个映射进程：监听平台分配的端口，把 `/v1/bianque-*` 转到原路径，再拉起真正的服务。这样做的问题：

1. 映射层占用一个固定的主机端口（主机网络），同一节点上两个实例、滚动更新时的新旧实例会抢这个端口。
2. 每个模板都要复制一份约 200 行的 HTTP 转发代码（缓冲 body、chunked、逐跳头）。
3. 就绪探测要求健康路径回 200，没有健康接口的服务只能在映射层里自己拼一个，或者只检查端口。
4. 请求体里没有 `model` 字段（服务自己的 `model_name` 是业务参数），调用方必须额外带 `X-GPUWorks-Model`，而且路径前面必须加 `/v1`，原服务的 SDK 和脚本不能直接用。

另外发现一个已有的缺陷：网关会改写**任意** JSON 请求体里的 `priority`（设成网关的优先级值，未启用优先级调度时设为 0）和 `kv_transfer_params`（置为 null）。这两个字段对 vLLM/SGLang 有意义，但 callable 服务的业务字段恰好叫 `priority`（工单、告警等级）时，会被悄悄改成 0。

## 决策

1. **callable 模板可以在 `api.routes` 里声明自带接口。** 每条路由有 `name`（档位内唯一，lower_snake）、`path`（客户端调用的路径）、`upstream`（引擎上的路径，缺省同 `path`）、`methods`（缺省 `[POST]`）。`path` 以 `/*` 结尾的是前缀路由，余下部分原样接到 `upstream` 的前缀后面。校验只在 `inferenceapi.NormalizeContract` 一处：
   - 路径只能用 URL 路径里不需要转义的字符（不含 `$`、`!`，示例会把 URL 放进 shell 双引号），不能有空段、`.`、`..`、`?`、`#`；`*` 只能作为结尾的 `/*`；`path` 与 `upstream` 要么都是前缀，要么都不是。
   - 同一档位内路径、名字不重复；精确路由不能占用平台赋予含义的路径（注册表里的操作路径、`/v1/models`、`/v1/files`、`/v1/batches`、`/v1/key`、辅助路由、`/v1/responses`、`/v1/messages`，以及它们下面的异步与批处理子路径）。前缀路由在运行时也不会匹配这些路径，所以 `/*` 不会把平台路径变成不透明流量。
   - 匹配顺序：精确路由优先，否则取最长的前缀路由。
   - 只有 `engine: callable` 能声明路由（`inferencecatalog` 校验）。vLLM/SGLang 的接口由注册表描述；以后要放开，需另立决策。
   - **不提供「整个引擎原样透传」的开关**，只放行声明过的路径。推理引擎在 `/v1` 之外常有管理接口（vLLM 的 `/sleep`、`/collective_rpc`、`/reset_prefix_cache`），开了全量透传，就等于把这些接口交给所有持有 API key 的调用方。确实要放开全部路径的作者，可以显式写 `path: /*`，评审时看得见。

2. **`api` 段可以只有路由，没有操作。** `operations` 与 `routes` 至少一个非空。只有路由的部署没有服务端健康检查（`CheckOperation` 不选路由），也不进试验场和评测，因为这些都依赖已知协议的输入与用量口径。

3. **每个部署另有一个按路径寻址的地址：`/serve/<服务名>/<路径>`。**
   - 服务名是一个路径段，名字里的 `/` 写成 `%2F`；由这一段选部署，不需要模型名，请求体里的 `model` 字段在这里不参与路由。客户端只要改 base URL（`http://网关/serve/bianque`），接口路径与原服务一字不差。
   - 在这个地址下，部署声明的路由和 `/v1/...` 都可以访问；`/v1/...` 的处理与共享地址完全一样（用量读取、优先级、`model` 改名、辅助路由），相当于给每个部署一个独立的 OpenAI base URL。其他路径回 404 `MODEL_ROUTE_NOT_EXPOSED`，路由不接受的方法回 405 `METHOD_NOT_ALLOWED` 并带 `Allow` 头，`/serve/` 后面没有名字或没有路径时回 404 `ROUTE_NOT_FOUND`。
   - 鉴权、租户和 key 的部署范围与 `/v1` 相同：服务名在 key 所在租户内解析，带范围的 key 只能调用范围内的部署。
   - 共享地址 `/v1` 上，路径在 `/v1/` 下的路由同样可用，仍按模型名选部署。
   - 选固定前缀，而不是让模板直接占用根路径（`/api/v4/...`），原因有三。第一，监听分流必须只看路径：集群里请求转发到 leader 后，到达的是哪个 socket 已经丢失（`app/listener.go` 的 `listenerEntry`），`serverconfig.FunctionOf` 对 `/serve/` 只多一个前缀判断。第二，根路径会与控制台的 `/api/`、`/kube/`、`/slurm/` 和页面路由冲突。第三，不同部署可以声明相同的路径，只有带上服务名才能区分。客户端连 base URL 都改不了，或者服务自带页面、页面里写的是绝对路径时（前缀下会断），要用按 Host 区分的子域名或专用网关端口来暴露根路径，那是另一个决策。

4. **声明路由上的请求是不透明流量。** 网关负责选副本、休眠唤醒、繁忙婉拒、在拿到上游响应之前的连接级重试、在途计数、按状态码记账和请求记录（记录的是客户端看到的路径），但：
   - 不读、不改请求体：不改 `model`，不写 `priority`、`kv_transfer_params`，不请求流式用量，不检查对话输入，不做抢占重放；重试换副本时也不改名。
   - 不改响应：不改写回复里的 `model`，服务自己的 4xx/5xx 也原样返回，不换成网关的上游错误格式。
   - 路径或方法不被任何同名部署暴露时，在选副本、唤醒之前就拒绝；前缀路由不匹配含 `.`、`..` 段的路径。
   - 用量（token）记为未知，不记 0。
   - 路由属于服务行为，以部署创建时的目录快照（`CatalogSelectionSnapshot` 的 `api`）为准：编辑模板不会改变正在运行的部署，更新部署后才生效。这与 `api.request_stats`、`api.metrics` 不同，后两者是观测数据，读模板的当前值。
   - 路由表每次重建时，从部署行的快照里编译路由；快照里不含 `"routes"` 时不解码。请求路径上只多一次 map 查找和一次最长前缀比较，不读库。

5. **就绪探测可以接受「有回应即就绪」：`api.health_probe: responds`。** 健康路径回 2xx–4xx 任一状态都算就绪，5xx 和连不上不算。没有健康接口的服务，在 HTTP 服务起来、开始应答（哪怕是 404）时就绪。这比只检查端口可靠：gunicorn 这类服务会先绑端口、worker 后加载，端口能连上并不代表能应答。这个值经 `ResolvedLaunch.HealthProbe` 下发到 agent，agent 用 `proto.HealthAnswerReady` 判断。老 agent 不认识这个字段，仍然要求 200，会一直判为未就绪，所以用到它的启动只调度到声明了 `launch.health_probe_responds` 能力的 agent（`planning.launchAgentCapabilities`，与 `launch.peers_file` 等能力同一套规则）。

6. **网关只在自己赋予含义的地方拥有请求体字段。** `priority` 与 `kv_transfer_params` 只在注册引擎（非 callable）的请求上，或平台路径（决定 1 列出的那些）上由网关接管；callable 引擎的其他路径是它自己的协议，这两个名字的字段原样送达。callable 里跑 vLLM 的部署，在 `/v1/chat/completions` 等平台路径上仍然受保护，客户端不能自报优先级插队。

## 后果

- 上面那类服务的模板不再需要映射进程：服务直接监听 `${GPUWORKS_API_PORT}`，模板写 `api.routes` 和 `health_probe: responds`，客户端调用 `/serve/<服务名>/api/v4/...`。固定主机端口与端口冲突随之消失。
- `inference_specs.api_contract` 与部署快照里的 contract JSON 多了 `routes`、`health_probe` 两个键。contract 仍是整体读写的不透明快照，对应同一个 Go 类型 `inferenceapi.Contract`；没有这两个键的旧数据读出来行为不变（`TestStoredContractWithoutRoutesReadsUnchanged`）。
- `/serve/` 成为网关保留的路径前缀，控制台页面不能再用它（`serverconfig.TestFunctionOfRoutesPaths` 钉住）。
- 请求记录里有路径，但还没有路由名字段；按路由分组的监控、试验场的通用 HTTP 页面、多端口（`api.ports`）留给后续决策。
- 引擎的非平台路径以前对任何 key 都可以透传（只要在 `/v1/` 下）。这一点不变：共享地址上未声明的 `/v1/...` 路径照旧透传。部署地址只是没有扩大可达范围（`/v1` 之外只有声明过的路由）。
