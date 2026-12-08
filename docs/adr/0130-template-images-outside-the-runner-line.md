# ADR 0130：内置模板默认用官方 runner；模型首发镜像可以例外，但要登记、钉住内容，官方档出了正式版就迁移

日期：2026-12-07 · 状态：提议中（GWKS-474）；2026-12-07 修订：条目可以在 digest 前保留上游 tag

## 背景

CLAUDE.md 规定，推理模板用的内置（主推）镜像一律发布为 `gpuworks/gpuworks-runner:<backend><框架版本>[-<型号>]-<engine><版本>-rN`，模板里的镜像还必须能从公网直接拉取。这两条只约束我们自己发布的镜像，没有说模板能不能引用别人发布的镜像。实际情况是：

- 2026-12-07 的 GitHub master 上，内置目录 390 个模型、1339 个 spec，其中 97 个 spec（30 个模型）的 `image` 不在 `gpuworks/` 命名空间。
- 2026-11-23 QA 在测试环境盘点时，上游模板里这类 spec 有 69 个。之后修掉约 8 个，又新增约 36 个，主要来自 12-03～12-05 新加的 Qwen4-35B-A3B 模板（23 个 spec 横跨 NVIDIA、昇腾、海光、PPU）。没有约束，所以数量一直在涨。
- 这 97 个里只有约 27 个有现成的官方等价档，可以直接换。其余约 70 个是模型首发（0-day）专用镜像：上游引擎项目或芯片厂商为某个新模型单独出的构建，tag 带模型名，今天模板里按 tag 引用，例如 `lmsysorg/sglang:dev-dsv41`、`vllm/vllm-openai:kimi-k31`、`quay.io/ascend/vllm-ascend:qwen4-35b-a3b-a3`、海光光合社区的 `custom:*-qwen3.8`。官方 runner 线跟进的是引擎正式版，模型首发那几周里，这些镜像就是唯一能跑这个模型的构建。例如 PPU 上 Qwen4-35B-A3B（`qwen4_moe`）在厂商的 `sglang 0.5.23+qwen4` 构建上能跑，官方 `hggc13.0-sglang0.5.23-r1`（`0.5.23+v0.1.0.ppu2.2.1`）没有 `qwen4_moe` 模型类，也没有 `qwen4` 推理解析器。
- 公网可拉取的门禁 `TestBuiltinTemplateImagesArePubliclyPullable` 只拦 `registry.zstack.ai`，所以有 4 个 PPU spec 写进了阿里内网域名（`*.alibaba-inc.com`）下的仓库。另外有滚动 tag（`lmsysorg/sglang:dev`、`eugr/spark-vllm-b12x:latest`）：同一个模板，今天拉到的和明天拉到的不是同一个构建。

要求所有模板立即改用官方 runner 做不到：要逐个出新 runner 档，还要在多数我们手上没有的硬件（H200、B300、MI355X、A3、M890、GB10）上重新验证。不加约束放任也不行：引用会越积越多，滚动 tag、内网地址都会混进来。

## 决策

1. **默认用官方 runner。** 内置模板的 spec 能用 `gpuworks/gpuworks-runner` 的某一档跑通，就必须用那一档（经 Docker Hub、quay.io、SWR 任一前缀引用都算）。gpuworks 发布的其他镜像（`gpuworks/strata` 等，CLAUDE.md 里的非主推内置镜像）照旧按 ADR 0038 声明副本。
   「在 gpuworks 命名空间」只看 spec 的 `image`：去掉 registry 主机后，路径的第一段是 `gpuworks`（Docker Hub 省略主机的写法同样算）。这样的 spec 不是例外，不用登记；`image_sources` 不参与判断。

2. **只有模型首发镜像可以例外，三个条件同时满足才行：**
   - 官方 runner 里没有等价档。等价档指同一 backend（有型号的含同一型号，如 `910b`、`a3`）、同一引擎，引擎版本不低于首个支持该模型的正式版，覆盖原镜像的全部平台（例如原镜像有 amd64 和 arm64，档也要两个都有；GB10、GH200 这类节点是 arm64），并且进了镜像目录（不是 `catalog: false`）的档。
   - 镜像由引擎上游项目、芯片厂商或模型发布方发布。个人或社区构建（如 `eugr/*`）不算例外；要用，就把逐字节相同的副本推到 gpuworks 命名空间，把副本写成 `image`，原件可以留在 `image_sources` 里（ADR 0038），如 tensorfold 的 GB10 档。这样的 spec 按决策 1 不是例外。
   - 内容钉死：清单里的条目一律写成 `仓库[:tag]@sha256:<digest>`，必须带 digest；上游的 tag 可以留在 digest 前面，digest 的解析日期写进 `note`；不保留 tag 的，`note` 里同时写上原 tag。今天按 tag 引用的 spec（包括背景里举的 `dev-dsv41`、`kimi-k31`、`qwen4-35b-a3b-a3`），登记时在引用后面加上当天解析到的 digest。必须带 digest，是因为一个 tag 会不会被重推，测试判断不了，按模型命名的 tag 上游也常常重推；同一个部署的两个副本可能跑到不同构建，镜像目录对 `RollingTag` 的处理也是同一个理由。tag 可以保留，是因为镜像目录里没有记录的镜像，引擎版本是从 spec `image` 的 tag 读出来的（`deploy.ImageEngineVersion`），按版本开启的默认参数要用它，例如 vLLM 的 `--max-model-len auto`（0.14 起）和 `--enable-per-request-metrics`（0.25 起）；只写 digest 就读不出版本，这些默认参数会在没有硬件验证的情况下被去掉。保留 tag 不影响内容钉死：拉哪份内容只由 digest 决定。udocker 节点目前对两种钉住写法各有一条路径拉不下来（GWKS-872）：默认的 native 管线解析不了 `仓库:tag@sha256:`，会把 tag 和 digest 拼进同一个 manifest 路径；关掉 native 走 CLI 时，只写 digest 的引用会被补成 `仓库:latest` 去拉，按 digest 校验随后失败，而 tag@digest 在 CLI 路径上解析 digest 时同样经过 native 的解析。所以 GWKS-872 修复合入之前，udocker 节点上的模板不能用 tag@digest；实施本修订的改动排在 GWKS-872 之后。

3. **公网可拉取对所有模板镜像生效，不分是否例外。** `image` 和 `image_sources` 只写普通用户不需要内网就能拉的地址。门禁 `TestBuiltinTemplateImagesArePubliclyPullable` 扩到已知的内网域名（`registry.zstack.ai` 加上 `*.alibaba-inc.com`；以后发现新的就补上）。这是收紧检查，按规则变更单独评审；在现有的 4 个内网引用改成公网副本之前合入会让 CI 变红，所以和改引用同批合入，或者排在改引用之后。

4. **例外要登记，并写明迁移条件。** 新增清单文件 `internal/server/inferencecatalog/seed/upstream_images.yaml`，每个例外镜像一条，带类型的字段：
   - `image`：带 digest 的引用（`仓库[:tag]@sha256:<digest>`），与 spec 的 `image` 整条相同才算匹配。
   - `publisher`：`engine`、`vendor`、`model`，对应决策 2 的三种发布方。
   - `models`：用它的模型 id 列表。
   - `platforms`：条目镜像的平台列表，如 `[linux/amd64, linux/arm64]`。登记时按 digest 解析 manifest 写入；种子测试离线运行，平台信息只能从这里读。
   - `migrate_when`：迁移条件，写成一条 runner 档的文法前缀 `<backend><框架版本>[-<型号>]-<engine><最低版本>`，例如 `cuda13.0-sglang0.5.24`、`hggc13.0-sglang0.5.24`、`cann9.2-a3-vllm0.32.0`。意思是：镜像目录里出现满足下面全部条件的档，就到了迁移的时候。
     - 同一 backend、同一引擎。型号相同：条件写了型号（如 `910b`、`a3`），档要是同一型号；条件没写型号，档也不能带型号。
     - 框架版本不低于条件里的。
     - 引擎版本不低于条件里的，按 PEP 440 比较：`0.30.0rc2` < `0.30.0` < `0.30.0.post1`。所以条件写 `vllm0.30.0` 时，`0.30.0rc2` 档不触发；要让预发布档触发，条件就写预发布版本（如 `vllm0.32.0rc1`）。
     - 档覆盖条目的 `platforms`：拿条目的 `platforms` 和 runner matrix 里这个档的 `platforms` 比。
     - 档进了镜像目录（不是 `catalog: false`）。

     暂时说不出版本的写 `unknown`，并在 `note` 里写原因；`unknown` 的条目在评审里单独看。
   - `note`：为什么官方档跑不了、验证过的硬件，以及 digest 的解析日期（`image` 里没有保留 tag 时，连同原 tag）。

   种子测试强制四件事：
   - 模板里任何不属于 gpuworks 命名空间的 `image`（决策 1）都必须在清单里，没登记的 spec 测试失败。
   - 清单里的条目必须仍被模板引用，模板不再用了的条目测试失败，要求删掉。
   - 有了满足 `migrate_when` 的官方档，测试失败，提示迁移哪几个 spec。
   - 清单里的条目都带 digest，`publisher` 只能是三种发布方之一。

   种子测试同时在日志里输出清单条数，供决策 6 的发版说明取数。

5. **迁移：官方档出了正式版就迁。** 「正式版」指进入镜像目录的档。runner matrix 新增一档并进入目录，触发了某条 `migrate_when`，同一个改动或紧接着的改动就要把这些 spec 换成官方档，在对应硬件上验证，再删掉清单条目。没有硬件验证的，PR 里写明只做了静态修改。确实迁不了（官方档缺某个补丁或算子），就把 `migrate_when` 推到下一个版本，在 `note` 里写原因。这条改动和其他规则变更一样单独评审。

6. **防止越积越多：清单就是棘轮，不另设总数预算。** 新模型首发是正常业务，给总数设一个只降不升的上限，会把每个新模型都变成"放宽预算"的规则变更，评审噪音大于收益。清单本身已经起到棘轮作用：每加一条就是 diff 里可见的一行，必须写明发布方和迁移条件；每条都有自动触发的到期条件；不再引用的条目会被测试逼着删掉。清单总条数在每次发版说明里列出，供产品检视；数字取自种子测试输出的条数，实现的改动同时把这一步写进[发布指南](../dev/release.md)。

## 不采用的方案

- **立即全部换成官方 runner**：要出约 70 个新档，多数硬件不在手上，会把可用的首发支持换成未经验证的镜像。
- **只要求公网可拉取，不登记**：没有迁移触发，滚动 tag 和社区构建会混进来，就是今天 97 个的由来。
- **允许只写 tag、不带 digest 的条目进清单（哪怕上游承诺这个版本 tag 不移动）**：哪个 tag 会被重推，测试分不出来，只能靠评审逐条判断；按 `dev`、`nightly` 前缀拒绝又会误伤 `dev-dsv41`、`nightly-20260704` 这类首发 tag。一律要求 digest，测试就能完整检查。
- **按总数设预算（`scripts/arch-constraints.txt` 计数）**：只能看到数量，看不到为什么、什么时候该迁；新模型一来就得放宽。
- **在 spec 里加一个"例外"字段**：会把审查依据分散到 390 个模型文件里，而且模板 schema 要随之变化（目录分发到已安装的服务时要兼容）。清单放在 seed 测试旁边，不进模板 schema，不进分发目录。

## 后果

- 现有引用的处理（GWKS-474）：
  - 约 27 个有官方等价档的 spec 分批换掉，顺序是 PPU、昇腾 910B、海光/ROCm/第三方 callable、CUDA omni，每批在有硬件的地方先验证。
  - 4 个内网引用改成公网副本，与门禁扩展同批合入。
  - 其余的进清单，各自写 `migrate_when`。清单和种子测试在同一个改动里落地。同一个改动里：所有按 tag 引用的 spec 加上当天解析到的 digest，解析日期写进 `note`；社区构建（`eugr/*` 5 个 spec）先把 gpuworks 副本写成 `image`，副本没到位的就在这个改动之前迁走或删掉。
- CLAUDE.md 的「内置镜像命名」一节加一句：模板可以引用的非 gpuworks 镜像只限本 ADR 的例外，登记在清单里。
- 本 ADR 不改变镜像目录、部署时的镜像选择和拉取顺序（ADR 0019、0038、0048 照旧），也不改变已安装服务读取模板的方式。
