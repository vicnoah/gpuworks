# 架构约束说明

`scripts/arch-constraints.txt` 的每一行是一条预算：`键<TAB>上限/下限<TAB>方向`。
`max` 表示实测值必须 ≤ 限额（只允许下降），`min` 表示实测值必须 ≥ 限额（只允许上升）。
`scripts/check_architecture.sh` 读取该文件，逐项实测并打印 `键 实测/限额 (方向)`。

规则来自 `artifacts/archive/2026-09-09-architecture-cleanup/plan.md` §3 P0 与 §6：

- 超限、统计命令执行失败或计数无效时，门禁失败（exit 1）。
- `max` 键实测**严格低于**限额时打印 WARNING（不失败），提示在同一个 MR 里把限额收紧到新实测值。
- 误报以**修模式为先**，不以调预算为先。每条排除项都记录在本文；改脚本时必须同步本文。
- **预算行只有三个字段**：键、限额、方向。理由、历史一律写在本文该键的小节里，不写在
  `arch-constraints.txt` 行尾——行尾注释会让改同一条预算的两个 MR 必然冲突。带第 4 个字段的行直接 FAIL。
- **放宽（`max`/`warn` 变大、`min` 变小）必须留记录**：`check_architecture.sh` 把预算文件与基线版本
  比较——基线优先取 CI 给出的合并请求基线 `$GPUWORKS_ARCH_BASELINE`，否则取
  `git merge-base HEAD origin/master`；解析不出基线（浅克隆、没有 `origin` remote、当前就在
  default branch 上）时打印 NOTE 并跳过，不算失败。被判定为放宽的键，必须在本文该键小节的
  "调整记录"里有一行（独占一行、从行首写起）：

  ```text
  - 放宽 `<键>` <基线限额>→<新限额>（GWKS-<单号>）：<原因>；回落条件：<什么落地后把限额降回去>
  ```

  例如 ``- 放宽 `api_fanout` 52→53（GWKS-123）：api 新增对 foo 包的调用；回落条件：GWKS-124 把 foo 的入口并进 bar 后降回 52``。
  脚本按键名、基线限额、新限额、`GWKS-<数字>` 和非空的"回落条件"逐项匹配，缺一项就 FAIL，并打印要补的那一行。
  新增或删除的键不算放宽；基线里已有的历史上调不追溯。收紧限额不需要记录。
- **`warn` 是软预算**：实测超过限额只打印 WARNING（附该键的替代做法提示），实测低于限额提示可收紧，
  **从不失败**。用于不宜硬拦、但需要在评审里被看见的趋势（`ui_antd_icon_import_files`、
  `ui_bundle_gzip_kb`、`app_prod_lines`）。上调 `warn` 限额同样要写上面的放宽记录。
- 需要额外前置条件才能测的键（如 `ui_bundle_gzip_kb` 需要先构建 UI），在 `measure()` 里返回
  `EXTERNAL`，预算循环只打印并跳过，由专门脚本测量。

文案长度、免责短语、`common` namespace 的 key 数、覆盖层导入和逐文件 antd 检查由 `./scripts/check_ui_architecture.sh` 执行。
GitLab 的 `core-ui`、GitHub 的 `ui` 和本地 `make ui` 共用这个入口。`./scripts/check_architecture.sh`
在有 Node 时也调用它；无 Node 时打印提示，由 UI 构建执行这五项检查。前四项预算仍由架构脚本对比基线。

初值取 2026-09-09 `refactor/refactor-2` 分支上的实测结果，不是计划正文里的人工估算值。

公共 provider 主线另有不可豁免的依赖方向检查：`provider` 根包和 `controller` 不得导入具体 provider 子包；`app` 只允许导入 `provider` 根包和注册入口 `provider/all`。具体驱动的初始化、节点归属规则及后台业务必须保留在实现模块内，不通过搬到公共包绕过这条边界。

---

## 逐项说明

下表的"命令"是脚本 `measure()` 中该键的实测逻辑（此处按可直接粘贴运行的形式书写）。
所有命令都在仓库根目录执行。

### pending_removal_literal（初值 14）

意图：`"pending-removal"` 是真实的实例状态但不在 `proto.Inst*` 枚举里（计划 A3）。
收敛后应为 0。

```sh
grep -rn '"pending-removal"' internal --include='*.go' | grep -v '_test\.go' \
  | grep -v '^internal/proto/instance\.go:' | grep -c .
```

排除：`*_test.go`（测试断言字面量是合理的）；`internal/proto/instance.go`（`InstPendingRemoval`
常量的定义处，即唯一产地——预算的意思是"proto 之外没有字面量"，把定义本身计进去会让 0 永远不可达）。

### deployment_state_literal（初值 8）

意图：`Deployment.State` 无枚举，比较与写入都用裸字符串（计划 A1）。

```sh
{ grep -rnE 'dep(loyment)?\.State (==|!=) "[a-z-]+"' internal --include='*.go' | grep -v '_test\.go'
  grep -rnE 'SetDeploymentState\([^)]*"[a-z-]+"' internal --include='*.go' | grep -v '_test\.go'; } | grep -c .
```

排除：`*_test.go`。计划正文估的 9 是把两类合并后的手工计数；实测按行去重后为 8（比较 6 处 + 写入 2 处）。

### engine_literal_server（初值 21）

意图：引擎名有注册表却仍有 `"vllm"` / `"sglang"` 字面量散落（计划 A7）。计数单位是**文件数**，
不是出现次数——目标是让引擎名只在注册表所在文件出现。

```sh
grep -rlE '"vllm"|"sglang"' internal pkg cmd --include='*.go' \
  | grep -v '_test\.go' \
  | grep -v '^internal/engines/engines\.go$' \
  | grep -v '^internal/server/deploy/engine\.go$' \
  | grep -v '^pkg/enginelog/' | grep -c .
```

排除：

- `*_test.go`。
- `internal/engines/engines.go`：P1 落地后引擎名的唯一产地（纯叶子包，无 import）。
- `internal/server/deploy/engine.go`：注册表本身，其 `EngineVLLM` 等常量是对 `internal/engines` 的再导出。
- `pkg/enginelog/**`：`pkg` 不能依赖 `internal`，方言名必须自带（计划 P1 任务 4）；
  两份名单由 `internal/server/deploy/engine_names_test.go` 断言相等。

计划正文估的 20 未含 `cmd/`；实测把 `cmd/` 一并纳入后为 21。

P1 变更：`internal/server/deploy/sglang.go` 的排除项已**删除**——该文件已全部改用 `EngineSGLang`
常量，不再需要豁免；同时新增 `internal/engines/engines.go` 排除项（新的唯一产地）。

P1 收敛后实测 2，是这两个文件：

- `internal/server/imagecatalog/pullref/pullref.go`：注释里用 `"vllm"` 举例说明 Docker Hub
  仓库路径的分段规则；
- `internal/agent/runtime/udocker/udocker.go`：注释里用 `["vllm", "serve"]` 举例说明 argv 前缀。

两处都在注释中，都不是引擎名选择逻辑，也都没有加排除项——预算停在 2 而不是 0，是因为
本条计数单位是**文件**且这两个文件确实含该字符串。若将来要归零，应改写这两句注释的措辞
（例如换成占位符），而不是加排除项。

### engine_literal_ui（初值 15）

意图：前端硬编码引擎列表，应改读 server `/engines` 下发的字典（计划 A7、C5）。计数单位是**出现次数**。

```sh
grep -rnE "'vllm'|\"vllm\"|'sglang'|\"sglang\"" ui/src --include='*.ts' --include='*.tsx' \
  | grep -v '\.test\.' | grep -v '^ui/src/i18n/' | grep -c .
```

排除：`*.test.*`；`ui/src/i18n/**`（引擎名作为展示文案出现在 locale 里是合理的）；控制台覆盖层 `ui/src/extensions/<id>/`（见 ee_ui_internal_imports）。

### ui_antd_import_files（迁移基线 349，2026-11-09）

意图：antd 与 Zeron 并存期间，引用 antd 的源文件数只降不升（迁移收尾清单见 `docs/dev/ui.md`）。计数单位是**文件**，
含 re-export、动态 import 与 `antd/es/...`、`antd/locale/...` 子路径。

```sh
grep -rlE "['\"]antd(/[^'\"]*)?['\"]" ui/src --include='*.ts' --include='*.tsx' \
  | grep -v '\.test\.' | grep -c .
```

排除：`*.test.*`；控制台覆盖层 `ui/src/extensions/<id>/`（见 ee_ui_internal_imports）。降到 0 时脚本额外提示加 `ui_raw_color` / `ui_raw_radius` 规则。

文件数只能拦"新文件引入 antd"，拦不住已有文件里继续加 antd 用法；逐文件的棘轮由下面的
`ui/antd-inventory.json` 负责。

调整记录（原 `scripts/arch-constraints.txt` 行尾注释，原文照录；新的放宽按文首规则写 `- 放宽` 行）：

- `ui_antd_import_files`（限额 287 时）：raised: master added antd before this ratchet existed (ModelSourceIDField, OutboundPolicyCard, the benchmark report export in benchmarkReportExport.css and EvaluationDetailPage, and the deploy diagnostics in DeployDiagnostics and DeploySubmissionError); the per-file snapshot (ui/antd-inventory.json) starts from that tree

### ui_copy_long_strings / ui_copy_caveat_strings（基线 0 / 0，2026-11-13）

意图：页面只写事实和下一步，公式、口径、免责放进 `ui-kit/HelpTip` 或文档（`docs/dev/ui.md` "Copy on the page"）。
`ui_copy_long_strings` 数中文 locale 里超过 120 字（key 以 `Help` 结尾的 HelpTip 内容放宽到 200 字）的字符串；
`ui_copy_caveat_strings` 数非 `Help` key 中带免责短语（不保证、仅供参考、不代表、未经实测、并不意味、不改变、仅用于界面演示）的字符串。只降不升。

```sh
node scripts/ui_copy_audit.mjs long     # 或 caveat；list 逐条列出
```

排除：无。超长说明改写或移进文档；"不包含模型文件"这类事实不算免责，正则不收。

### ui_copy_helper_strings / ui_copy_message_strings / ui_copy_sentences_strings / ui_copy_en_strings / ui_copy_inline_help_refs（基线 305 / 42 / 26 / 56 / 95，2026-11-21）

意图：上面两条只拦 120 字，而规范写的是一行 40 字，文案于是贴着 120 字写，`Help` 后缀的 key 又只看名字不看渲染。这五条按规范本身计数，存量记为基线，只降不升。

- `ui_copy_helper_strings`：非 `Help`、非消息 key 的中文字符串超过 40 字。
- `ui_copy_message_strings`：消息 key（路径里有 `apiError`、`warning(s)`、`error(s)`、`schedule`、`finding`、`fallback`、`blocked`、`unavailable`、`todo`、`reason`，或以 `Reason`/`Error`/`Warning` 结尾的一段）超过 80 字。
- 长度按渲染后的样子数：`$t(...)` 引用和 `{{占位符}}` 各算两个字。
- `ui_copy_sentences_strings`：非 `Help` 的中文字符串超过两句（数 `。！？`）。
- `ui_copy_en_strings`：英文 locale 超过 240 字符（`Help` key 400）。
- `ui_copy_inline_help_refs`：`.tsx` 里把 `Help` key 放进表单项 `extra`，或直接作为 `p`/`span`/`div`/antd `Text` 的文字，而不是 `HelpTip` 的内容。

```sh
node scripts/ui_copy_audit.mjs helper   # 或 message、sentences、en、inlinehelp；list 逐条列出
```

排除：无。超出的文案删减、拆成"事实 + 下一步"、移进 `HelpTip` 或文档；不靠改 key 名或拆 key 过关。

### ui_copy_clauses_strings / ui_copy_command_strings（基线 24 / 12，2026-11-21）

意图：上面几条按长度和句号计数，文案于是用"：…，…；…"把三句话串成一句，或把处理命令写进 `HelpTip` 的句子里；
页面上读不懂、命令也复制不了（`docs/dev/ui.md` "No chained clauses"、"Problems and what to do"）。只降不升。

- `ui_copy_clauses_strings`：非 `Help` 的中文字符串里 `；` 出现两次及以上，或一个 `；` 之前还有引出它的 `：`。
- `ui_copy_command_strings`：中文字符串（含 `Help` key）的句子里带用户要敲的命令：`sudo <命令>`、`gpuworks`/`gpuworks-agent` 的子命令、
  `kubectl`/`systemctl`/`journalctl`。key 以 `Command` 结尾的是命令块的内容，不计。

```sh
node scripts/ui_copy_audit.mjs clauses  # 或 command；list 逐条列出
```

排除：无。串句拆成 summary / fix 等独立 key 或改成 `标签 值 · 标签 值`；命令由组件拼成可复制块。
句子是否说清了问题和下一步，预算数不出来，由 `docs/dev/ui.md` "Reviewing copy" 的 maintainer review 把关。

### ui_common_locale_keys（初值 590，2026-11-21）

意图：`ui/src/i18n/locales/{en,zh}/common.json` 是每个功能都往里加文案的地方，2026-11-21 审计主线前一周的 185 次合并，51 次改了它，
分支在这里冲突。`common` 只放多个功能共用的词（导航、通用动作、状态、表格与表单的通用文字）；一个功能自己的文案
写进它自己的 namespace 文件（`nodes.json`、`deploy.json`、`deployments.json`、`models.json`、`settings.json`、`storage.json` 等，
全部见 `ui/src/i18n/locales/en/`），没有合适的文件就新建一个。存量记为基线，只降不升：把某个功能的 key 搬出
`common` 时，在同一个 MR 里把限额收紧到新实测值。

计数对象是 `en/common.json` 里值为字符串的叶子 key（`zh` 与 `en` 的 key 一致，由 `make i18n-check` 保证，数一份即可）。

```sh
node scripts/ui_copy_audit.mjs commonkeys
```

排除：`apiError.*`（2026-11-21 为 1022 条，连同它整份文件是 1612 条）。每个产品错误码在这里有且只有一条文案，
`scripts/i18n-check.mjs` 逐码核对缺失与多余，UI 也固定从 `common:apiError.<码>` 取文案；新增错误码必然新增一条，
不是可以放进功能 namespace 的文案，计入就等于每个新错误码都要放宽一次预算。

### ee_ui_internal_imports（初值 0，2026-11-16）

意图：控制台覆盖层模块（单独构建的控制台复制进 `ui/src/extensions/<id>/` 的代码，本仓库 git 忽略）只通过
`ui/src/extensions/sdk.ts` 使用控制台，这样控制台内部可以自由重构而不破坏覆盖层；`sdk.ts` 的导出清单由
`ui/tests/consoleExtensionsSdk.test.ts` 钉住，只增不改。本项数覆盖层里越过 SDK 的 import。

```sh
node scripts/ui_overlay_imports.mjs | grep -c .   # 脚本逐条列出 file:line: specifier，预算取行数
```

计入：`ui/src/extensions/<id>/` 下任一 `.ts/.tsx/.js/.jsx/.mjs/.cjs` 文件（含测试）的静态 import、re-export、
副作用 import、`import()` 与 `require()`，只要目标既不是 `sdk.ts`（相对路径或 `@/extensions/sdk`），也不在该覆盖层
自己的目录里。npm 包同样计入（React、i18n、路由都经 SDK 再导出），整行注释不计入。社区树里没有覆盖层，恒为 0；
单独构建的控制台在自己的 CI 里把覆盖层复制进来后跑同一个脚本。

盲区（归 review）：拼接出来的动态 import 路径、写在字符串里的 `from "x"` 文本，正则分不清。

同一组覆盖层目录被其他 UI 测量排除（`check_architecture.sh` 的 `drop_ui_overlays` 与 `ui_antd_inventory.mjs` 的
范围），这只在覆盖层从不提交时成立，所以脚本的「console overlays」一节硬性要求 `git ls-files 'ui/src/extensions/*/*'`
为空。

### ui_untested_shared_files（基线 0，2026-11-11）

意图：每个页面都会复用的 UI 构件各有自己的单元测试，改它的人改得到对应测试，新加的构件不会没有测试就进来。范围：
`ui/src/ui-kit/**`、`ui/src/app/**`、`ui/src/components/detail/**`、`ui/src/components/resourceTable/**`，
以及 `ui/src/components/PageHeader.tsx`、`EmptyState.tsx`。`ui/tests/` 下某个测试直接 import 它，或经真实宿主驱动它（侧栏经 App、列筛选经 ResourceTable）并在注释写明其 `ui/src/...` 路径，才算有测试；
只被页面测试顺带渲染不算。超出时脚本列出缺测试的文件。

```sh
# 见 check_architecture.sh 的 untested_shared_ui：对范围内每个 .ts/.tsx，
grep -rqE "['\"](\.\./)+<去掉 ui/ 与扩展名的路径>(\.tsx?)?['\"]|ui/<同一路径>\.tsx?" ui/tests --include='*.ts' --include='*.tsx'
```

排除：无。不再使用的构件直接删掉，不为它补测试。

### antd 逐文件棘轮（`ui/antd-inventory.json`，硬检查，非预算行）

`check_ui_architecture.sh` 在 UI 预算检查后运行
`node scripts/ui_antd_inventory.mjs --check ui/antd-inventory.json`，与提交的快照逐文件比较，以下任一情况 FAIL：

- 某文件的 antd 使用点（sites）变多；
- 某文件新引入了快照里没有的 antd 名字（含 `import type`）；
- 某文件的 `@ant-design/icons` 引入数变多，或 CSS 的 `.ant-*` 规则数变多；
- 快照里没有的文件开始使用 antd / `@ant-design/icons` / `.ant-*` 选择器。

减少一律通过（打印 NOTE 提示刷新快照）。迁移 MR 在同一提交里运行
`node scripts/ui_antd_inventory.mjs --write` 刷新快照；快照每个文件一行，diff 只显示动到的文件。
该检查随 UI 构建执行，缺少 Node 或快照检查失败都会使作业失败。

计量口径（`scripts/ui_antd_inventory.mjs`，只用 Node 内置模块）：

- 范围：`ui/src` 下 `*.ts(x)`、`*.js(x)`、`*.css`；排除 Zeron 托管代码 `src/components/ui/`、`src/lib/`、
  `src/hooks/use-*`，以及 `*.test.*` 与 `src/i18n/`。
- 使用点 sites = JSX `<Name` / `<Name.Sub` + 静态调用 `name.fn(`（`message.success(`、`Modal.confirm(`、
  `Form.useForm(`），按 import 的本地别名匹配；`const { Text } = Typography` 解构出的名字记到 `Typography`。
- 只识别行首注释（`//`、`/* */`、`{/* */}`），行尾注释里的 `<Name` 会被计入；作为值传递
  （`component={Table}`）、仅用于类型位置的名字不计 sites，但计入 imports/types，新增照样被拦。
- `@ant-design/icons` 按引入的名字数计；CSS 按选择器含 `.ant-` 的规则块计（`@media` 内的规则同样计）。

另有页面归属（`--json` 的 `attribution`、`--affected <file...>`、`--base <ref>`），供浏览器检查按改动文件
挑页面重查：`App.tsx` 的 `<Route path element={<X`> 解析出路由元素模块，按 `navigation.tsx` 菜单项
（含 `also`）的首段路径归到菜单 key；某文件归属每个能经 import 图（静态、re-export、`import()`、CSS `@import`）
传递到达它的页面。从 `main.tsx` / `App.tsx` 外壳（不走 App 到路由元素的边）能到达的文件记为 `shared`，
改动时输出 `["*"]`；`styles.css`、`app.css`、`theme/`、`main/App/navigation.tsx` 与 UI 构建配置同样输出 `["*"]`。
已知缺口：`App.tsx` 全局引入的页面 CSS（如 `pages/batches/batches.css`）因此记为 `shared`；
不被任何页面引用的文件（死代码）输出空；不在 import 图里的现存非 md 文件（如静态资源）保守输出 `["*"]`。
locale JSON 同样不在 import 图里、保守输出 `["*"]`；删掉的 locale 文件同样输出 `["*"]`（语言包按目录 glob 加载，
没有随之改动的 importer）。`--base` 下有一种改动不计入（`scripts/ui_locale_changes.mjs`）：只新增 key、每种语言
都新增、key 是 `common` 的 `apiError.` 下的错误码文案、不是已有 key 的复数或 context 变体也不是已有变体的基础
key、未改动的源码里没有字面引用它。其余情况（改值、删 key 或文件、只在部分语言新增、其他前缀）仍输出 `["*"]`。

**这是一次有意的覆盖面收窄**（[ADR 0086](../docs/adr/0086-ui-check-skips-new-error-texts.md)）：控制台对服务端
下发的码是通用渲染的（`t(\`apiError.${code}\`)`、`productMessageText`，用在部署预检、诊断、设置页的更新检查等
处），同一 PR 让已有接口返回新码时，新文案会出现在现有页面上，而 walk 不再走这些页面。收回条件见该 ADR。

### ui_antd_icon_import_files（软预算 warn，初值 103，2026-11-09）

意图：外壳与新页面的图标统一走 `ui/src/ui-kit/consoleIcons.ts`（HugeIcons），`@ant-design/icons` 的引用
只减不增。软预算：超出只告警（提示改用 `consoleIcons.ts`），不失败；新文件引入 antd 图标由上面的逐文件棘轮硬拦。

```sh
grep -rlE "['\"]@ant-design/icons(/[^'\"]*)?['\"]" ui/src --include='*.ts' --include='*.tsx' \
  | grep -v '\.test\.' | grep -v '^ui/src/components/ui/' | grep -c .
```

排除：`*.test.*`；`ui/src/components/ui/`（Zeron 托管代码）；控制台覆盖层 `ui/src/extensions/<id>/`。

### ui_bundle_gzip_kb（软预算 warn，初值 2450，2026-11-09）

意图：内嵌 Web UI 的发布体积可见。由 `scripts/check_ui_bundle_size.sh` 在 `make ui` 末尾测量
（`check_architecture.sh` 不构建 UI，跳过该键）：

```sh
tar -C internal/server/webui/dist -czf - . | wc -c   # 字节，向上取整到 KB
```

与 `scripts/package_release.sh` 打包方式一致。超出只告警并列出最大的 5 个资产（原始 / gzip KB），从不失败。
初值为 2026-11-09 实测 2400 KB（macOS bsdtar，含其 10 KiB 块填充；GNU tar 略小）向上取到下一个 50 KB。

### setting_key_literal（初值 27）

意图：设置键无常量，`GetSetting("…")` / `SetSetting("…")` 字面量散落多包（计划 A9）。

```sh
grep -rnE '(Get|Set)Setting\("' internal --include='*.go' \
  | grep -v '_test\.go' | grep -v '^internal/server/store/settings_keys\.go:' | grep -c .
```

排除：`*_test.go`；`internal/server/store/settings_keys.go`（P1 新建的常量文件，是唯一产地）。

P1 收敛后为 0：`GetSetting` / `SetSetting` / `DeleteSetting` 三者的形参类型都改成了
`store.SettingKey`，字面量在编译期就过不去。唯一允许未定型键进入 store 的位置是
`/settings/{key}` 通用路由（`api/provider.go`），那里显式写 `store.SettingKey(key)` 做边界转换，
不匹配 `(Get|Set)Setting\("` 因而不计数——这是有意的：路径参数本来就来自 HTTP，不可能是常量。

### vendor_normalize_funcs（初值 2）

意图：vendor 规范化有两份实现（计划 A4）。目标 1。

```sh
grep -rnE 'func (normalizeVendor|NormalizeVendor)\(' internal pkg cmd --include='*.go' \
  | grep -v '_test\.go' | grep -c .
```

排除：`*_test.go`。

### infer_vendor_callers（基线 4，目标 0，当前 0）

意图：`deploy.InferVendor` 已迁入 `internal/accelerator/infer.go`（`accelerator.InferVendor`），`deploy.InferVendor` 函数定义已删除。
该预算现在度量的是 `deploy.InferVendor(` 调用点的残留数量——目标仍是 0；函数本身仍然存在于 accelerator，调用点统一以 `accelerator.InferVendor(` 形式，不计入此预算。

```sh
grep -rn 'deploy\.InferVendor(' internal pkg cmd --include='*.go' | grep -v '_test\.go' | grep -c .
```

排除：`*_test.go`。原 4 处调用（`api/deployments_evaluate.go`、`api/deployments_node_helpers.go`、`api/deployments_chipmatch.go`、`controller/schedule.go`）已全部改调 `accelerator.InferVendor`。

### store_list_nodes_callers / store_list_deployments_callers / store_list_instances_callers（初值 23 / 10 / 5，2026-11-14；ListNodes → 11，节点快照；→ 9，控制器对账；ListDeployments → 9、ListInstances → 4，列表快照；→ 6 / 1，状态记忆）

意图：`store.ListNodes()`（每个节点的整行加全部卡）、`ListDeployments()`、`ListInstances()`（整表整行）不再是各层默认的读法。只要节点的标识、状态、标签或一个计数的读用已有窄读（`NodeIdentities`、`NodeUUIDsByID`、`NodesForAgentUpgrade`、`CountNodes`）；需要全机群整行的热路径（列表、仪表盘、对账）由机群快照统一读一次（架构评审 R-32）。预算只降不升；新增调用点先问能否用窄读或快照。

```sh
grep -rnE '\.ListNodes\(\)' internal pkg cmd --include='*.go' | grep -v '_test\.go' | grep -v '^internal/testenv/' | grep -c .
grep -rnE '\.ListDeployments\(\)' internal pkg cmd --include='*.go' | grep -v '_test\.go' | grep -v '^internal/testenv/' | grep -c .
grep -rnE '\.ListInstances\(\)' internal pkg cmd --include='*.go' | grep -v '_test\.go' | grep -v '^internal/testenv/' | grep -c .
```

排除：`*_test.go` 与 `internal/testenv/`（进程内测试夹具）。`\(\)` 只匹配无参调用，云厂商驱动的 `ListInstances(ctx, …)` 不计入。初值 `ListNodes` 39 → 23：`/healthz` 改用 `CountNodes`；放置选择（`LoadUnitSuggestFacts` 的调用方）不再为构造回退的在线判断先读一遍；存储、镜像、节点同步、镜像引用推送、agent 升级明细、部署运行时状态推导改用窄读。`ListNodes` 23 → 11：节点列表、筛选项、仪表盘、存储用量与节点探测、监控清单、`/gpus`、调度中心概览与看板、部署候选池、用量分析、拉取规则计数、网络状态、`NodesForStorage` 改读 `store.FleetNodes()`（节点快照，`store/fleet_nodes.go` 内部的 2 处调用计入）。`ListDeployments` 10 → 9、`ListInstances` 5 → 4：部署与实例列表改读 `deployment.Lists`（列表快照）；按请求读的回退也收进 `deployment.ReadListRows`，两条路径共用 `list_snapshot.go` 里的一处整表读。`ListDeployments` 9 → 6、`ListInstances` 4 → 1：仪表盘、监控清单与批处理模型列表改读同一份快照及其 `ListRows.States()`（每份快照只算一次全部部署的状态）。剩下的 `ListDeployments`：快照内部、启动时的启动配置规整与缓存拷贝认领、下载依赖索引、试验场、PD 校验；`ListInstances` 只剩快照内部。`ListNodes` 11 → 9：控制器的池副本放置、节点失联替换（`anotherNodeMayRun`、`planning.LoadUnitSuggestFactsFromSnapshot`）改读 `FleetNodes()`；控制器每批状态上报入队前先 `RefreshFleetNodes()`。运维者的交互式选择（部署评估 `evaluateEligibleNodes`、`rankEligible`、`CandidateNodes`，扩缩、建议与自动放置经 `planning.LoadUnitSuggestFacts`）保留直读：它们要按 agent 刚发来的上报回答，快照的 2 s 上报窗口会让刚报的磁盘不足在评估里晚 2 s 出现（`TestExistingModelDirectoryCanBeRegisteredAfterDiskRefusal`）。剩下的：快照内部 2 处、上述 4 处交互式选择、诊断包、网络测试、agent 升级预览。

### agent_node_runtime_fields / agent_node_runtime_mutexes / agent_node_runtime_methods / agent_onrpc_cases / agent_engine_struct_maps（初值 77 / 12 / 233 / 51 / 9，2026-11-15）

意图：agent 的组合根只做接线（ADR 0066）。`NodeRuntime` 的字段、互斥锁、方法与 `OnRPC` 分发的 RPC 数只降不升：镜像、模型文件、卡健康、doctor 各自成为带锁的子系统，`NodeRuntime` 每个子系统一个字段，RPC 改为「方法 → handler」表。方法数守护行为：只把字段搬进子系统、方法仍挂在 `NodeRuntime` 上直接碰那些状态，不算拆开。`Engine` 的 map 字段只降不升：一个实例的状态按生命周期收进记录（`processFacts` 是引擎进程那一份），不再加按 UUID 的并行 map；`TestEveryEngineFieldIsClassified` 与 `TestRemovingAnInstanceLeavesNothingUnderItsUUID` 要求每个新字段分类、按实例的真的随移除清理。

```sh
# scripts/structcount 解析非测试文件的语法树，打印一个数
go run ./scripts/structcount -dir internal/agent/app    -type NodeRuntime -measure fields    # 69
go run ./scripts/structcount -dir internal/agent/app    -type NodeRuntime -measure mutexes   # 9
go run ./scripts/structcount -dir internal/agent/app    -type NodeRuntime -measure methods   # 203
go run ./scripts/structcount -dir internal/agent/app    -type NodeRuntime -measure rpcs      # 35
go run ./scripts/structcount -dir internal/agent/engine -type Engine      -measure maps      # 9
```

口径（`scripts/structcount/main_test.go` 的夹具逐条覆盖）：一行多个名字按名字计；指针锁、`sync.Map`、包内声明的 map 类型都计；匿名 struct 里的字段、锁与 map 照样计（包一层不算离开）；具名类型的字段只计这一个字段（移进具名子系统类型才算离开）；方法按接收者计，值与指针都算；`rpcs` 是包内所有 switch 的 case 里出现的不同 `proto.RPC*` 常量数，`OnRPC` 转交给辅助 switch（`kubeRPC`）的也计。

初值是 R-23 第一个 MR（GWKS-321）之后的值：`Engine` 的 12 张按 UUID 的 map 中，描述引擎进程的四张（睡眠级别、预热、L1 主机缓冲、卡上进程）收成 `processes map[string]*processFacts`，12 → 9。

77 / 12 / 233 / 51 → 70 / 9 / 218 / 43（2026-11-25，GWKS-503）：镜像成为第一个有自己类型的所有者 `nodeImages`，带走 8 个字段、3 把锁；镜像的 17 个 RPC 走它自己的两张表。同一次改动扩大了统计范围：`methods` 把以该类型为参数的函数也算作方法，不论它挂在谁身上（当时 4 个：`storageUsers`、`startSlurm`、`Agent.runServerDial`、`Agent.handlers`）；`rpcs` 把 `==` / `!=` 比较、值类型提到该类型的 map 字面量的键、以该类型为接收者或参数的函数里任何 map 字面量的键也算进去，另一个具名类型的、不接该类型的方法里的分发不算。按旧口径方法数是 214。

218 / 43 → 203 / 35（2026-12-03，GWKS-695）：存储成为第二个有自己类型的所有者 `storageRuntime`（字段 `storage`，访问函数 `storageWork`）。`storage.*` 的 8 个 RPC 走它自己的表；挂载对账、心跳、上传暂存清理与等存储的模型文件队列的状态与锁只由它的方法读写，`NodeRuntime` 上留下的方法只做发事件、取模型根目录、重试任务这些节点一侧的事。`fs.list` / `fs.read_file` / `fs.stat`、`StreamLargeFileRead` 与 `StreamLargeFile` 读的是节点上任意路径、没有状态，归新的所有者 `paths`。

### agent_image_deps_fields（初值 9，2026-11-25）

意图：`nodeImages` 向 `NodeRuntime` 要的东西只降不升（ADR 0066 决策 4：依赖收窄）。依赖一多，子系统就是换了名字的 `NodeRuntime`。

```sh
go run ./scripts/structcount -dir internal/agent/app -type imageDeps -measure fields    # 9
```

### store_concrete_importers（初值 17）

意图：`*store.Store` 具体类型贯穿全服务端，无窄接口（计划 B6）。

```sh
go list -e -f '{{.ImportPath}}{{"\t"}}{{join .Imports " "}}' ./... \
  | grep -v '\.test$' \
  | grep -v '^gpuworks\.ai/gpuworks/internal/integrationtest/gpuallocation/internal/fixtures[[:space:]]' \
  | awk -F'\t' '$2 ~ /gpuworks\/internal\/server\/store( |$)/ {print $1}' | sort -u | grep -c .
```

排除：`.test` 伪包（`go list` 为带测试的包生成的合成包）；`internal/integrationtest/gpuallocation/internal/fixtures`，
它是分配测试共用的建库夹具，写成普通 `.go` 文件只为让多个测试包导入，不是生产依赖。只排除这一个包，
新的生产包或测试辅助包导入 store 仍然计数。
计划正文列了 16 个包；实测 17，多出的是 `scripts/seeddemo`（同属 module，计划正文漏计）。

`go list` 说明：本仓库缺少 `internal/server/webui/dist` 时 `go list` 会因 `go:embed all:dist`
匹配不到文件而报错，因此脚本一律用 `go list -e`（保留可用的包信息，只把出错的包降级）。
`internal/server/webui` 自身不 import 任何一方包，降级不影响任何一项实测。这样 CI 与本地
都无需先构建前端即可跑门禁，也不需要临时造占位文件。

2026-09-29：ZStack Cloud 资源服务（`internal/server/provider/zstack/cloud`）负责持久化主机资源快照与资源租约，
新增对 `store` 的依赖；`store_concrete_importers` 上限由 18 调整为 19。

2026-10-17：资源占用职责独立为 `provider/zstack/cloud/resourceclaim`。父包继续负责主机接入与快照保存，
子包读取节点/GPU 并管理资源占用；实际持久化职责未扩大，但包级直接导入数从 19 增加到 20，
相应调整上限。公共 provider/controller 的接口和依赖不变。

2026-10-31：调度活动（`docs/reference/api.md` 的「调度活动」）。新包 `internal/server/schedactivity` 按 store 交出的事件
（`store.ObservedEvent`，事件写入后由 `store.SetEventObserver` 回调）在内存里累加最近 24 小时，并从 store 回放与读取部署名，
`store_concrete_importers` 21→22；`api_deps_fields` 56→57（`Deps.SchedulingActivity`，调度活动路由、共卡部署统计与节点时间线
共读的这份内存汇总，没有对应的 store 行）。

2026-11-12：部署用例（用例层拆分的第一组）。新包 `internal/server/deployment` 承接部署的创建、评估与读模型（行查找、运行时状态
推导、模型准备观测），不依赖 `net/http` 与 `api`（依赖方向检查守护）；`api` 的 handler 只做解码、调用、映射。该包按 store 写入
与读取，`store_concrete_importers` 22→23；`api` 仍为其余 handler 依赖 store，故没有随之减少。

2026-11-24：推理网关不再持有 store（转发面拆分第 1 步）。`internal/server/proxy` 原先直接持有 `*store.Store`、
订阅事件总线并引用 hub 的错误；现在只持有 `proxy/plane` 里的接口（路由行快照、请求路径上的查找、回写、少数需要控制面的调用），
由 `proxy/storeplane` 用本进程的 store 与总线实现。句柄从 proxy 移进了 `storeplane`，行类型（`store.Deployment` 等）暂时仍是
store 的实体，所以 `plane` 也导入 store：包级导入数 24→26，而 proxy 对句柄的依赖由新增的 `proxy_store_handle_refs`、
`proxy_bus_hub_imports`、`proxy_adapter_refs` 三项守在 0。

- 放宽 `store_concrete_importers` 24→26（GWKS-460）：网关的 store 句柄移进新包 `proxy/storeplane`，接口包 `proxy/plane` 因行类型仍是 store 实体而导入 store；回落条件：转发面拆分第 2 步给快照定义自己的行类型后，`proxy` 与 `proxy/plane` 不再导入 store，降回 24

2026-12-04：评测准入与 server 发压执行（ADR 0124 决策 6）。新包 `internal/server/benchexec` 承接准入循环、server 发压执行体、
目标快照与明细文件格式，从 `api` 与 `app` 移来，作为 leader 任期里的业务工作者运行；它按评测运行、部署、实例与节点的 store 行
读写（`store.BenchmarkRun` 等），经 `store.BenchmarkExecutionWrites` 做任期内的条件写。`api` 仍为评测的其余 handler 依赖 store，
故没有随之减少。

- 放宽 `store_concrete_importers` 26→27（GWKS-473）：评测准入与 server 发压执行移进新包 `benchexec`（ADR 0124 决策 6），它读写评测运行、部署、实例与节点的 store 行；回落条件：评测运行的行类型与任期写接口移出 store（与转发面拆分第 2 步同类），`benchexec` 只经自己声明的窄接口读写后，降回 26

调整记录（原 `scripts/arch-constraints.txt` 行尾注释，原文照录；新的放宽按文首规则写 `- 放宽` 行）：

- `store_concrete_importers`（限额 24 时）：raised: the Slurm entry use cases (internal/server/slurmcluster) moved out of the HTTP handlers: the entry views read the store in grouped queries and report ingestion replaces an entry's node list, over the store's own Slurm rows (SlurmCluster, SlurmGPUNode, the counts and blockers), behind narrow interfaces; earlier: the deployment use cases (internal/server/deployment) create and evaluate a deployment and keep its read model (row lookups, runtime state) over the store, moved out of the HTTP handlers so the automation, batches and MCP can call them; api still imports store for the handlers not yet moved; earlier: the scheduling activity (internal/server/schedactivity) counts the events the store hands over (store.ObservedEvent, store.ResidencyMachine) and reads the replay and the deployments it names from the store; earlier: Cloud resource ownership moved into provider/zstack/cloud/resourceclaim; cloud retains host onboarding, while resourceclaim owns node/GPU reads and lease lifecycle state; internal/server/analytics answers the usage analytics queries over the usage tables, whose rows are store's own typed entities (UsageCounts, UsageGroup, the deployment and user name lookups) - a narrow interface would need a parallel set of row types for the same tables

### proxy_store_handle_refs / proxy_bus_hub_imports / proxy_adapter_refs（初值 0，2026-11-24）

意图：推理网关只经 `internal/server/proxy/plane` 的接口取数据与回写，不持有 `*store.Store`、不订阅事件总线、不导入 hub。
这样网关所依据的数据以后可以由别的成员提供，或者放在进程边界另一侧（GWKS-460 转发面拆分）。本进程的实现在
`internal/server/proxy/storeplane`，不在统计范围内。

```sh
grep -nE '\*store\.Store|store\.Open(With)?\(|\.Bus\b' internal/server/proxy/*.go internal/server/proxy/plane/*.go \
  | grep -v '_test\.go' | grep -vE '^[^:]+:[0-9]+:[[:space:]]*//' | grep -c .
grep -nE '"gpuworks\.ai/gpuworks/internal/server/(bus|hub)"' internal/server/proxy/*.go internal/server/proxy/plane/*.go \
  | grep -v '_test\.go' | grep -c .
grep -nE '"gpuworks\.ai/gpuworks/internal/server/proxy/storeplane"|storeplane\.' internal/server/proxy/*.go internal/server/proxy/plane/*.go \
  | grep -v '_test\.go' | grep -vE '^[^:]+:[0-9]+:[[:space:]]*//' | grep -c .
```

`proxy_adapter_refs`：适配包 `storeplane.Source` 内嵌 `*store.Store`，网关的生产代码一旦导入它，一次类型断言就拿回句柄，
前两项却数不到；所以网关的非测试文件不得导入或引用 `storeplane`，接线只在 `app`。

排除：`*_test.go`（测试用真实 store 搭夹具）与注释行。只数 `proxy` 与 `proxy/plane` 两个目录本身，不含 `storeplane`。

### proxy_store_type_files（初值 15，2026-11-24）

意图：网关里还把 store 的实体当行类型用的文件数（`store.Deployment`、`store.Instance`、`store.APIKeyIdentity` 等；
`planning` 与 `deploy` 的函数以这些类型为参数）。只降不升；第 2 步给快照定义自己的行类型后归零。

```sh
grep -lE '"gpuworks\.ai/gpuworks/internal/server/store"' internal/server/proxy/*.go internal/server/proxy/plane/*.go \
  | grep -v '_test\.go' | grep -c .
```

### store_db_accessor_callers（初值 0，2026-11-14）

意图：store 之外的生产代码不拿原始 `*gorm.DB`。`(*store.Store).DB()` 只留给测试；
其他包经 `Store` 的方法读写，ZStack Cloud 的主机与租约台账经 `(*store.Store).CloudLedger()`，
单独构建的服务器所加模块的表经 `(*store.Store).ExtensionTables(namespace)`（只限该命名空间前缀的表）。

```sh
grep -rnE '\.(Readiness)?DB\(\)' internal cmd pkg scripts test --include='*.go' \
  | grep -v '_test\.go' | grep -v '^internal/server/store/' | grep -c .
```

排除：`*_test.go` 与 `internal/server/store/` 自身（store 内部对 `*gorm.DB` 取连接池的 `gdb.DB()` 不算）。
模式按文本匹配任何 `.DB()`，所以 store 之外直接持有 gorm 再取 `*sql.DB` 也会计入——那同样是绕过 store，计入是有意的。
建立时实测 0：ZStack Cloud 的三处调用改走 `CloudLedger()`，`scripts/seeddemo` 改为按节点接入的真实路径写入
（`RegisterNode` + `UpdateNodeStatus`，拓扑以 `nvidia-smi topo -m` 文本给出）。

- 收紧（GWKS-781 后续，2026-12-06）：模式同时匹配 `.ReadinessDB()`。`(*store.Store).ReadinessDB()` 把 readyz 业务读所用的就绪连接池句柄（ADR 0109 决策 14）交给测试，与 `DB()` 一样只留给测试；预算仍为 0。

### store_global_unique_account_keys（初值 3，2026-11-30；收紧到 0，2026-12-01）

意图：账号实体上不新增全局唯一键（ADR 0094 决策 9.2）。账号按租户各自独立，用户名与外部身份将来只在租户内唯一；
每多一个全局唯一键，引入租户时就多一处要改成复合键的地方。账号实体是这七个类型：`User`、`UserIdentity`、`SignInTicket`、
`APIKey`、`APIKeyDeployment`、`ManagementSession`、`PlatformToken`。

```sh
go run ./scripts/structcount -dir internal/server/store \
  -type User,UserIdentity,SignInTicket,APIKey,APIKeyDeployment,ManagementSession,PlatformToken,Deployment,DeletedDeployment,Instance,Batch,BatchFile,BenchmarkRun,UsageHourly,UsageDaily \
  -measure uniquekeys \
  -exempt APIKey.Prefix,PlatformToken.Hash,ManagementSession.TokenHash,SignInTicket.TokenHash,Instance.UUID,Batch.ID,BatchFile.ID
```

2026-12-04：ADR 0099 第 3 步起，类型清单随各组加上存 `tenant_id` 的租户数据表（ADR 0099 决策 3）：预算的名字不变，它现在覆盖账号实体与所有存列的租户数据表。第一组加上 `Deployment`、`DeletedDeployment`、`Instance`；`Instance.UUID` 是随机生成的实例 id（controller 建实例时生成），按 `Type.Field` 豁免。部署的服务名不是唯一键，代码里的唯一检查 `servedNameFree` 只看本租户的部署（评审看）。 基准测试一组（2026-12-07）加上 `BenchmarkRun`：它唯一的唯一键是整数主键，没有文本唯一键。

2026-12-07：用量一组加上 `UsageHourly`、`UsageDaily`。它们的唯一键只有主键，全是整数列（`tenant_id` 在其中），不数，不要豁免。

2026-12-07：批处理一组补上 `Batch`、`BatchFile`。它们的文本主键 `Batch.ID`、`BatchFile.ID` 是 server 生成的 id（批处理的随机 id、结果文件由批处理 id 派生的 id），不是账号选的名字，按 `Type.Field` 豁免；元数据 `BatchMetadata` 是子表，不存租户，不在清单里。

`structcount -measure uniquekeys` 读语法树，按 GORM v1.31 读标签的方式判断，表名与列名用 GORM 自己的默认 NamingStrategy（`scripts/structcount/uniquekeys.go`）：
- 列：带 `-` 或 `-:all` 的字段不是列；`-:migration` 的字段 GORM 不建列（它的索引 GORM 仍会去建），测量照样把它当列、照算它的唯一键，是有意多算的方向。本包里嵌入的结构体（匿名、带 `embedded` 的具名字段、指针）的字段算作这个类型自己的，列名加上 `embeddedPrefix`；同一个结构体嵌入两次就是两组列。
- 唯一键：主键（`primaryKey` 或 `primary_key` 的字段、`type:` 里带 `PRIMARY KEY` 的，都没有时是 `ID` 字段）；值为真的 `unique`（GORM 的 CheckTruth：除空与 `false` 外都算）；`type:` 里带 `UNIQUE` 的；以及有任一字段标成唯一的索引（`uniqueIndex`，或选项里带 `unique`、`class:UNIQUE`）。索引按名字合并，和 GORM 一样：同名索引持有所有点到它名字的字段，只要其中一个字段标了唯一，整个索引就唯一；没写名字的索引用 GORM 给它起的名字（`naming.IndexName(表名, 字段名)`，即 `idx_<表名>_<字段名的蛇形写法>`；有 `composite:` 时用它给的名字代替字段名），所以也和同名的具名索引合并。
- 原始 DDL：本包里的字符串常量（字面量、常量与它们用 `+` 的编译期拼接，先按 Go 字符串解开，所以 `ON \"users\"` 能读到）对这七张表的 `CREATE UNIQUE INDEX`，以及 `CREATE TABLE` 里的 `UNIQUE` 约束、列级 `UNIQUE` 与主键。不分大小写、可以跨行、可以带 schema 前缀（`main.users`）。表名后接 `_` 加后缀的（重建用的临时表名）也算这张表，这可能把真正的另一张表（如 `users_backup`）算进来，是多算的方向。
- 计数单位是列，标签与 DDL 合在一起：DDL 的键按列名对回类型的字段，一个两列的文本键算两列，整数列不算；标签里的索引再用 DDL 写一遍，还是那几列。DDL 里有而类型没有的列，用 `CREATE TABLE` 给的 SQL 类型判断是不是文本。
- 一个键只有在它的列里有 `tenant_id` 列时才算带租户，索引叫什么名字不算数。
- 只数文本列：`string`、`[]byte` 与字节数组、`sql.NullString`，以及本包里底层是它们的命名类型与别名（含指针）。整数、布尔、浮点与时间列不数。一列不管被几个键持有只算一次；一行声明的几个字段各算一个。
- 测不了就拒绝，检查报 REFUSED 失败，并把原因打出来，而不是少算：七个类型里任一个找不到、嵌入别的包的结构体、唯一键落在分不出类型的列上、七个类型之一的 `TableName()` 返回的不是字符串常量（字面量、包内常量与它们的 `+` 拼接）、本包另一个导出类型的 `TableName()` 返回这七张表之一（它的标签在同一张表上声明键，要一起测；未导出的类型是迁移里冻结的旧表形状，不算）、DDL 的唯一键落在类型没有、DDL 也没给类型的列上，以及豁免清单里的 `Type.Field` 不存在或没有任何唯一键持有它（拼错、改名或已经失效）。
- 豁免是显式的 `Type.Field` 清单，只给随机生成的凭证列（key 前缀、令牌哈希），不按字段名猜。新增豁免改这里的命令与 `check_architecture.sh`，在评审里写明它为什么是随机生成的。

建立时实测 3：`User.Username` 与 `UserIdentity` 的 `(Source, Subject)` 两列。账号带租户（ADR 0094 第 1 步，迁移 257）后，这三列都进带 `tenant_id` 的复合键，收紧到 0。
不加豁免时是 7（多出 `APIKey.Prefix`、`PlatformToken.Hash` 与两个 `TokenHash` 主键）。

测不到的写法：账号实体放进上面七个之外的新类型（新增账号实体时把它加进 `-type`）、`db.Table("users")` 配别的结构体建表或建索引、整数列上的全局唯一键（如工号：它同样违反决策 9.2，但预算只数文本列）、代码里先计数再插入的唯一性检查（如 `external_accounts.go` 按 `username` 计数）、
`internal/server/store` 之外的 SQL 与 `.sql` 文件、运行时拼出的语句（`fmt.Sprintf`、循环里拼接），以及先建成别的表名、再改名成这七张表之一的 DDL（临时名不以表名加 `_` 开头时）；这几种由评审看。

### store_entities_without_ownership（初值 0，2026-12-01）

意图：每个核心实体类型都写明归属（ADR 0094 决策 9.1），并且与决策 9 的封闭清单一致（第 2 步的分类按 ADR 0099 决策 1）。
数的是 `internal/server/store`、`internal/server/store/zstack/cloud` 与 `internal/server/store/pstate` 里带 GORM 标签的导出结构体：文档注释里没有 `// Ownership:` 一行、这行不是认识的写法、或与清单不符、或类型不在任何一份清单里、或同时在两份里的，各算一个；清单上写了却找不到这个类型的，也算一个。
认识的写法：`// Ownership: tenant.`（存 `tenant_id` 的租户数据）、`// Ownership: platform.`，以及租户子表的 `// Ownership: tenant, from <父类型>.`。子表有两个父行时写 `from P and Q`（两个外键，各到一个父表，如 `APIKeyDeployment` 的 `from APIKey and Deployment`）或 `from P or Q`（一个外键，父行在两张表之一，如 `InstanceEvent` 的 `from Deployment or DeletedDeployment`）。子表点名的父类型必须是本包的实体、并在存租户的清单上，否则也算一个：子表的租户取父行上存着的那一个（ADR 0099 决策 2）。

```sh
CGO_ENABLED=0 go run ./scripts/structcount -dir internal/server/store -measure ownership \
  -tenant "$ownership_tenant" -child "$ownership_tenant_child" -platform "$ownership_platform"
CGO_ENABLED=0 go run ./scripts/structcount -dir internal/server/store/zstack/cloud -measure ownership \
  -platform "$ownership_cloud"
CGO_ENABLED=0 go run ./scripts/structcount -dir internal/server/store/pstate -measure ownership \
  -platform "$ownership_pstate"
```

清单按包写在 `check_architecture.sh` 的 `ownership_tenant`、`ownership_tenant_child`、`ownership_platform`、`ownership_cloud`、`ownership_pstate` 里：`store` 的三份是存租户的租户数据（14 个）、租户子表（8 个）与平台数据（66 个），与 ADR 0094 决策 9 的清单经 ADR 0099 决策 1 分类后一一对应；`store/zstack/cloud` 的 `CloudHost` 与 `CloudResourceLease`，以及 `pstate.Models()` 的推送状态表，都是平台数据。每个包只传它自己的清单，清单上的名字在这个包里找不到也算一个。
加 `-v` 逐个打印不符的类型。新增核心实体类型时，把它加进清单、写进 ADR，并给它写这行注释，三者在同一个改动里。
不算实体的：没有 GORM 标签的结构体（DTO、扫描目标），以及未导出的类型（如迁移里冻结的旧表形状 `usersBaseline`、`userIdentitiesV252`）。

### store_tenant_tables_outside_handles（初值 0，2026-12-01）

意图：生产代码只经租户句柄（`Store.InTenant`，`tenant_store.go`）或跨租户句柄（`cross_tenant.go`）读写租户数据表与租户子表（ADR 0094 决策 5 的静态一层，子表见 ADR 0099 决策 2）。
表与实体类型写在 `check_architecture.sh` 的两组变量里：存 `tenant_id` 的 `tenant_handle_tables`、`tenant_handle_types` 与它们的租户辅助函数 `tenant_handle_helpers`；租户子表的 `tenant_handle_child_tables`、`tenant_handle_child_types` 与子表辅助函数 `tenant_handle_child_helpers`（绑定句柄读出的父行的句柄方法，按 `类型:函数` 成对写，如 `InstanceEvent:eventsUnder`：一个子表的辅助函数不算作另一个子表的）。今天前一组是 `users`、`user_identities`、`deployments`、`deleted_deployments`、`instances`、`api_keys`、`batches`、`batch_files`、`benchmark_runs`、`usage_hourly` 与 `usage_daily`，子表一组是 `deployment_node_requirements`、`lifecycle_schedules`、`instance_events`、`instance_model_files`、`api_key_deployments`、`batch_metadata`、`benchmark_points` 与 `notice_reads`（ADR 0099 第 3 步的第一组，2026-12-04；API key、批处理、基准测试、用量与 `NoticeRead` 五组，2026-12-07）；之后的组与动态检查的清单（`entities_tenant.go` 的 `tenantOwnedTables`、`tenantChildTables`）在同一个提交里加入。跨租户句柄 `acrossTenants` 对每张表都算辅助函数：它的调用点按函数逐个列在下面的清单里（「跨租户句柄的调用点」），由 `make check-architecture` 比对；从它开始语句的查询构造函数（`tenant_handle_across_builders`，如 `liveInstancesQuery`）本身也在清单上，同样算。数两部分之和：

- 文本里点名这些表的地方：`Table("users"…)`，以及读写它们的 SQL 文本（关键字不分大小写，含 `FROM`、`JOIN` 列表里逗号之后的表）；落在跨租户句柄的某个调用点（清单上的函数）里的不算，那里的语句经这个句柄发出；
- 经 GORM 模型或目标读、改、删这些实体的语句（`First`、`Find`、`Count`、`Update`、`Delete`、`Save` 等）：目标或链上 `Model(…)` 的类型是这些实体（本身、指针、切片，或字段），而链上没有调用对应的辅助函数：存租户的实体要租户辅助函数（句柄的 `users`、`identities`，`tenantUsers`、`tenantIdentities`、`credentialOwners`、`credentialOwnerLinks`），子表的实体只认它自己的子表辅助函数（只加 `tenant_id = ?` 的租户辅助函数管不到没有这一列的表）。链从局部变量开始时，追到赋给它的每一个值，有一个不经辅助函数就算；参数一律算作不经辅助函数。按 go/types 读，默认构建与 `dqlite` 构建各读一遍，同一处只算一次。

```sh
skip='^(tenant_store[a-z_]*|cross_tenant[a-z_]*|tenant_guard[a-z_]*|migrations|migration[a-z0-9_]*|import_sqlite[a-z0-9_]*|uninstall_inventory)\.go$'
tables='users|user_identities'   # tenant_handle_tables 与 tenant_handle_child_tables，以 | 连接
find internal/server/store -type f -name '*.go' ! -name '*_test.go' | grep -vE "/${skip#^}" \
  | xargs grep -nHiE "Table\(\"[\`\"]?($tables)([^a-z0-9_]|\$)|(FROM|INTO|UPDATE|JOIN)[[:space:]]+[\`\"]?($tables)([^a-z0-9_]|\$)|(FROM|JOIN)[^\"\`]*,[[:space:]]*[\`\"]?($tables)([^a-z0-9_]|\$)" \
  | grep -vE '^[^:]+:[0-9]+:[[:space:]]*//' | grep -c .
CGO_ENABLED=0 go run ./scripts/structcount -dir internal/server/store -measure tenantqueries \
  -type User,UserIdentity -helpers users,identities,tenantUsers,tenantIdentities,credentialOwners,credentialOwnerLinks \
  -child "" -childhelpers "" -tags dqlite -skip "$skip" -v
```

上面的命令只是文本那一部分的近似：`check_architecture.sh` 的 `tenant_table_hits` 另外去掉落在跨租户句柄调用点里的行。
子表上的原生 SQL（只有带 `markParentIDs` 绑定的句柄方法能发出，ADR 0099 决策 2）在文本里点名子表，所以它写在两层静态度量跳过的句柄文件里（`skip` 匹配的文件：`tenant_store*.go`，如 `tenant_store_timeline.go` 的时间线；跨租户句柄在整个机群上的原生 SQL 在 `cross_tenant_queries.go`）；写在别处就算进这里。
排除：两个句柄的文件本身（`tenant_store*.go`、`cross_tenant*.go`）；`tenant_guard*.go`（动态检查，只编进测试）；迁移（`migration*.go`、`migrations.go`，在两层检查之前运行）；导入（`import_sqlite*.go`，整表复制，写入时必须带 `tenant_id`，见 `writesTenant`）；卸载清单（`uninstall_inventory.go`，卸载前在只读快照上经 `database/sql` 数所有租户的行，不经 GORM，两个句柄都管不到）。
插入不在其中：句柄在行上写好租户，忘了写的由动态检查与列上的 `CHECK` 拒绝（决策 6）；子表的插入由动态检查读出新行的父行、核对它们的租户（ADR 0099 决策 2）。
宁可多算的：链从多返回值赋给的变量开始时，算作不经辅助函数。
测不到的写法：运行时拼出的 SQL 文本（`fmt.Sprintf`、字符串拼接），以及只在默认与 `dqlite` 之外的构建标签下编译的文件；这些由动态检查兜底（构建标签 `tenantguard`，`make test` 与 CI 都带它）。

### store_deployment_inserts_outside_use_cases（初值 0，2026-12-04）

意图：部署只由 `deployment` 包的创建与克隆两个用例建出（ADR 0099 决策 3），它们把调用方的账号写进 `owner_account_id`；在别处插入部署，属主就可能是 0 或别的账号，账号的上限（ADR 0102）与计量（ADR 0103）就记错了人。数两部分之和：

- `store` 里插入 `Deployment` 的语句（`Create`、`CreateInBatches`、`Save`、`FirstOrCreate`，行是这个类型，或链上 `Model(&Deployment{})`、`Table("deployments")` 的行），租户句柄的建部署方法（`tenant_store_deployments.go` 的 `createDeployment`）之外的；按 go/types 读，默认与 `dqlite` 构建各读一遍，迁移与导入不读；
- 服务端生产代码（`internal`、`cmd`、`pkg`，测试与分配测试共用的夹具 `internal/integrationtest/gpuallocation/internal/fixtures` 除外）里调用 `CreateDeploymentWithRequirements` 或 `CreateDeploymentFromTemplate` 的地方，`deployment/create.go` 的 `persist` 与 `deployment/clone_deployment.go` 的 `Create` 之外的。

```sh
CGO_ENABLED=0 go run ./scripts/structcount -dir internal/server/store -measure inserts -type Deployment \
  -allow tenant_store_deployments.go:createDeployment -tags dqlite \
  -skip '^(migrations|migration[a-z0-9_]*|import_sqlite[a-z0-9_]*)\.go$' -v
grep -rnE '\.CreateDeployment(WithRequirements|FromTemplate)\(' internal cmd pkg --include='*.go' | grep -v '_test\.go:'
```

允许的函数不再插入时，度量报错（清单写的是插入在哪里，不是可能在哪里）。动态检查（`tenantguard`）另拒绝 `owner_account_id` 为 0 或属于别的租户的账号的插入，只有迁移 265 给旧行写 0。
测不到的写法：原生 SQL 的插入（动态检查拒绝从句柄之外插入租户数据表）；静态类型是接口的行（`var row any = d`，`pushed_state.go` 的通用写入就这样插入平台数据，度量不把它算到任何实体上）；以方法值调用建部署方法（`f := t.CreateDeploymentWithRequirements`，文本匹配找不到调用）；`scripts/` 下的开发工具（如 `scripts/seeddemo` 建的演示部署，属主写 1）。前三种在评审里看，动态检查仍拒绝属主为 0 或别的租户的账号。

### tenant_scopes_built_outside_store（初值 0，2026-12-07）

意图：独立存储（`ux.db`、`stats.db`、`logs.db`、`metrics.db`）不存租户，按租户回答的读方法收租户的部署与 key 的集合（`internal/server/tenantscope` 的 `Deployments`、`Keys`），这些集合只由 store 的租户句柄读出（`tenant_store_scopes.go` 的 `DeploymentScope`、`KeyScope`，ADR 0099 决策 5）。`tenantscope` 是叶子包（独立存储不能依赖 store），Go 管不住谁调它的构造函数，所以由这个预算管：数生产代码（`internal`、`cmd`、`pkg`，测试除外）里 `tenant_store_scopes.go` 之外调用 `tenantscope.NewDeployments`、`tenantscope.NewKeys` 的地方。集合的零值是空集合，什么都不点名，所以没有构造的值到了读方法也读不到任何租户的行。

```sh
grep -rnE 'tenantscope\.New(Deployments|Keys)\(' internal cmd pkg --include='*.go' | grep -v '_test\.go:' \
  | grep -vE '^internal/server/store/tenant_store_scopes\.go:'
```

测不到的写法：以函数值调用构造函数（`f := tenantscope.NewKeys`），评审里看。

今天按租户回答的读：`uxstore.Store.LookupInTenant`（`GET /api/v1/monitor/requests/lookup`，按 trace id 或请求 id 找请求，范围是调用方租户的部署与 key）。读整台安装、名字以 `AcrossTenants` 结尾的独立存储读方法（它们不经 store 的句柄，不在下面的跨租户句柄清单上，列在这里）：

- `statsdb.Store.QualityAcrossTenants`、`statsdb.Store.GPUTimeAcrossTenants`：用量分析的服务质量与卡时（`GET /api/v1/analytics/quality`、`/analytics/gpu-time`），不给部署时读所有部署；
- `uxstore.Store.RequestsByDeploymentAcrossTenants`：用量报告按部署数请求（`app/usage_report.go`）。

按一个部署读的方法（`uxstore` 的 `Requests`、`Grid`、`Coverage`、`Latency`，`statsdb` 带部署 id 的读，`logstore` 按实例的读）由处理器按 id 读出部署之后调用；监控按部署的视图与实例日志检索还不按调用方租户读出部署，列在 ADR 0099 实施状态的「还剩」里；节点、卡与卡型的表与节点日志是平台数据（ADR 0099 决策 5）。

### store_default_tenant_uses（初值 22，2026-12-01）

意图：在第 3 步让调用方带上租户之前，store 里不新增「因为输入不带租户而在默认租户里做」的地方（ADR 0094 决策 4）。
计数的是 `tenant_store.go` 之外对 `defaultTenant()` 的调用，22 处分两类（按文件与函数）：

- `Store` 上保持旧签名、转给默认租户的方法，18 处：`auth.go` 的 `AuthenticateUser`、`SetUserPassword`、`RecoverUserPassword`；`external_accounts.go` 的 `AccountsBySource`、`CreateExternalUser`、`DisableLinkedAccount`、`EnableLinkedAccount`、`LinkedAccount`、`RenameLinkedAccount`、`RevokeLinkedAccountSessions`；`user_identities.go` 的 `UserByID`、`ListUsers`、`FindUserByIdentity`、`ExternalIdentities`、`LinkIdentity`、`UnlinkIdentity`、`DisableUser`、`EnableUser`。第 3 步把调用方移到 `InTenant` 上，它们随之删掉。
- 按设计就属于默认租户的，4 处：`account_state.go` `disableUserTx` 的本地管理员兜底计数（本地管理员只能是默认租户的账号，由 `CHECK (local_admin = 0 OR tenant_id = 1)` 保证）、`cluster_admission.go` `IssueClusterInvitationWithOrigin` 签发邀请的管理员、`auth.go` `EnsureAdmin` 启动时建立的管理员、`business_readiness.go` `CheckBusinessReads` 就绪探针读的一行账号（它只证明账号表可读，读哪个租户都一样）。

```sh
find internal/server/store -type f -name '*.go' ! -name '*_test.go' | grep -v '/tenant_store\.go$' \
  | xargs grep -hE 'defaultTenant\(\)' | grep -vE '^[[:space:]]*//' | grep -c .
```

第 3 步把账号方法的调用方移到 `InTenant` 上，转发随之删掉，预算降到只剩按设计属于默认租户的几处。

### account_state_reads_outside_refusal（初值 0，2026-12-03）

意图：账号（第 2 步起还有租户）的状态拒绝什么只在一处决定（ADR 0100 决策 7）：`internal/server/store/account_state.go` 里的拒绝函数 `AccountRefusal` 与投影 `AccountStateOf`，停用、启用、锁定、解锁的幂等判断与最后一个本地管理员的底线计数也在这个文件里。别处读状态就是在拒绝函数之外又判断了一次。
计数的是 `internal` 与 `cmd` 下生产代码里、这个文件之外的三种读法，从语法树读：字段 `DisabledAt`、`LockedAt`、`LockedUntil`、`LockReason`、`DisableReason` 的选择表达式（`u.DisabledAt`）；这些字段作为 `store.User`、`store.Tenant` 复合字面量的键（`Where(&User{LockedAt: ...})` 这样写的条件，按值、按指针、经包名都算）；以及点名列 `disabled_at`、`locked_at`、`locked_until`、`lock_reason`、`disable_reason` 或上面这些字段名（整词；GORM 两种写法都认）的字符串字面量（SQL 文本、`Select`、`Where`、`Update` 的参数），因为只读列的查询不经过字段。
不算：测试文件；迁移（按仓库的命名约定，`store/migration_<名字>.go` 与迁移清单 `store/migrations.go`；生产辅助函数不放进以 `migration_` 开头的文件，评审核对）；`internal/testenv` 下的测试辅助（其中云厂商夹具有同名的 `LockReason` 字段）；字段声明、结构体标签（DTO 的 json 名）、别的类型的复合字面量（`dto.User{DisabledAt: ...}`）与注释；生成的文件（`aihelper/apidocs_gen.go`）；`testdata` 目录；只是包含列名的更长的词。

```sh
CGO_ENABLED=0 go run ./scripts/structcount -dir internal,cmd -measure statereads \
  -fields DisabledAt,LockedAt,LockedUntil,LockReason,DisableReason \
  -columns disabled_at,locked_at,locked_until,lock_reason,disable_reason \
  -type store.User,store.Tenant \
  -skip '^internal/(testenv/|server/store/(account_state|migration_[a-z0-9_]+|migrations)\.go$)' -v
```

`-v` 逐条打印位置。测不到的写法：运行时拼出的列名，以及换了名字的字段；评审按 ADR 0100 决策 7 核对。

### store_credential_owner_reads（初值 6，2026-12-01）

意图：凭证还不带租户时，按凭证读出它的账号一律在默认租户里读，并把租户谓词写出来（ADR 0094 决策 4）；这样的地方只减不增。
计数的是 `tenant_store.go` 之外对 `credentialOwners(`、`credentialOwnerLinks(` 的调用，5 处：`session.go` 的 `CreateManagementSession` 与 `managementSessionByHash`、`platform_tokens.go` `VerifyPlatformToken`、`sign_in_tickets.go` `RedeemSignInTicket` 的两处（账号与它记下最近登录的外部身份）。

- 收紧（2026-12-07，ADR 0099 决策 4）：6 → 5。API key 存着租户，`auth.go` `apiKeyOwnerRefused` 按 key 的租户读属主，不再是默认租户读取。

```sh
find internal/server/store -type f -name '*.go' ! -name '*_test.go' | grep -v '/tenant_store\.go$' \
  | xargs grep -hE 'credentialOwner(s|Links)\(' | grep -vE '^[[:space:]]*//' | grep -c .
```

API key 在第 2 步带上租户，它的那一处随之改为按 key 的租户读；会话、平台令牌与登录票据在第 3 步。

### 跨租户句柄的调用点（清单，不是预算，2026-12-01）

跨租户句柄（ADR 0094 决策 5，`cross_tenant.go` 的 `acrossTenants`）的调用点在三步里会增加，所以不用只减不增的预算，而是逐个列在这里。
`make check-architecture` 比对代码与清单：用了它却没列出、或列出了却不再用、或没写种类，都失败。每一项写函数所在的文件、函数名与种类：

- （a）跨租户视图，方法名以 `AcrossTenants` 结尾；
- （b）在知道租户之前按凭证找到凭证行本身：按前缀找 API key，按哈希找管理会话、平台令牌或登录票据；
- （c）整台安装的维护与平台流程，如启动时的种子、按时间的清扫。迁移与内存库的 schema 回放在两层检查之外，不用句柄。

第 1 步只有账号与外部身份是租户数据，所以清单只含碰这两张表的调用点。凭证表还不是租户数据，按凭证找行不经这个句柄；按凭证读出账号是决策 4 的默认租户读取，由预算 `store_credential_owner_reads` 计数。ADR 0099 第 3 步的 API key 一组之后，API key 是租户数据：网关按前缀找 key 是（b）类（`apiKeyByPrefix`、`verifyAPIKey`），找到之后按 key 的租户经句柄读属主。

ADR 0099 第 3 步的第一组（部署、`DeletedDeployment`、实例与它们的子表：节点要求、计划、实例事件、实例的模型读取）把这些表的调用点加进来，都是（c）类：调度、规划与卡的占用、controller 的观察与收敛、agent 上报、agent 升级、保留期、平台数据删除时的引用检查、`Host.NodeFleetWork`，以及按 id 读写一个部署或实例的 `Store` 方法（调用方是平台流程，或已经在调用方租户里按 id 读出了部署的 API 处理器：处理器先经租户句柄读出请求点名的部署或实例，另一个租户的读作不存在，之后的写仍按 id 经这些方法，2026-12-07）。跨租户句柄不插入：平台流程在一个部署下写行（建实例、写事件、写节点要求与计划、删除部署时记下 `deleted_deployments`）时读出部署的租户，经那个租户的句柄写（`deploymentTenant`）。把整张租户数据表交给登录用户的接口（部署与实例列表、事件时间线、试验场的模型）与按 id 或 uuid 读一个部署或实例的接口（连同它的实例、节点要求与计划）经租户句柄读（`tenant_store_deployments.go`、`tenant_store_timeline.go`）。

ADR 0099 第 3 步的基准测试一组（评测运行与它的负载点，2026-12-07）把这两张表的调用点加进来，都是（c）类：准入循环、server 发压执行体、agent 下发与上报、负载曲线与明细的写入、保留期与托管材料的引用，以及冲突检查（它读所有租户未结束的运行，回答只点名本租户的运行，决策 6）。按 id 读运行的 `Store.GetBenchmarkRun` 只给平台流程用；评测接口的列表与按 id 的读写都经租户句柄（`tenant_store_benchmarks.go`），另一个租户的运行按 id 读不到。平台流程写负载点时先读出运行的租户，再经那个租户的句柄写（`benchmarkRunTenant`）。
- `analytics_names.go` `UserNamesAcrossTenants`（a）：用量分析的整台安装视图按用户 id 取名字。
- `auth.go` `EnsureAdmin`（c）：启动时判断整台安装有没有任何账号。
- `analytics_names.go` `DeploymentNames`（c）：按部署 id 取名字。回答里只出现调用方能点名的名字：钉住的卡与按 trace 查请求先按租户筛出本租户的部署再取名；规划的占卡读出所有租户的不让出者的名字，`HeldRefusal` 在拒绝里去掉别的租户的；其余是平台视图（用量、质量、卡时与 GPU 利用分析的整台安装视图，指标的 `deployment_name` 标签，调度记录）。
- `api_key_auth.go` `AuthenticateAPIKey`（c）：网关没有任何 key 时的开发策略，在业务写事务里再确认整台安装（所有租户）没有 key。
- `api_key_auth.go` `HasAnyAPIKeyContext`（c）：整台安装有没有任何 key，决定不带 key 的请求怎样处理。
- `api_key_auth.go` `verifyAPIKey`（b）：按请求出示的前缀找 key，那时还不知道它的租户；`last_used` 经 key 所在租户的句柄写。
- `apikey_scope.go` `APIKeyScopeByID`（c）：批处理按 key id 代 key 发请求，读出 key 与它的租户；范围经 key 所在租户的句柄读。
- `apikey_scope.go` `dropDeploymentGrants`（c）：删除部署的事务里删掉点名它的范围，并读出受影响 key 的前缀。
- `auth.go` `ListAPIKeysAcrossTenants`（a）：监控按 id 取 key 的名字、启动提示看有没有可用的 key、用量分析的整台安装视图（`GET /api/v1/analytics/usage`）给 key 取名字；各 key 的用量（`GET /api/v1/analytics/key-usage`）只列调用方租户的 key（`TenantStore.ListAPIKeys`）。
- `auth.go` `apiKeyByPrefix`（b）：网关按请求出示的前缀找没有吊销的 key，那时还不知道它的租户；找到之后按 key 的租户读属主（决策 4）。
- `batches.go` `BeginBatchFinalize`（c）：批处理执行器按 id 把运行中的批处理改为收尾。
- `batches.go` `DeleteBatchOutputsBefore`（c）：保留期删除所有租户过期的结果文件行（决策 6）。
- `batches.go` `FinishBatch`（c）：执行器按 id 结束批处理；结果文件经批处理所在租户的句柄写。
- `batches.go` `HoldBatch`（c）：执行器按 id 记下批处理为什么没在这里执行。
- `batches.go` `SaveBatchProgress`（c）：执行器按 id 写检查点。
- `batches.go` `StartBatch`（c）：执行器按 id 把校验过的批处理改为运行。
- `batches.go` `UnfinishedBatches`（c）：执行器启动时读所有租户没结束的批处理（决策 6）。
- `benchmark.go` `ApplyBenchmarkStatus`（c）：agent 与 server 执行体按 id 上报运行的状态；负载点经运行所在租户的句柄写。
- `benchmark.go` `GetBenchmarkPoint`（c）：明细写入按运行 id 与序号读负载点。
- `benchmark.go` `GetBenchmarkRun`（c）：准入循环、执行体、agent 上报与明细写入按 id 读运行；评测接口经租户句柄的同名方法。
- `benchmark.go` `SetBenchmarkPointDetail`（c）：明细写入按运行 id 与序号记下负载点的明细文件。
- `benchmark.go` `benchmarkRunTenant`（c）：平台流程写负载点之前读出运行的租户，再经该租户的句柄写（决策 6）。
- `benchmark_active.go` `deploymentLeaderNodes`（c）：同上，读运行所测部署的主实例所在的节点。
- `benchmark_active.go` `instanceNodes`（c）：基准测试的冲突检查读所有租户进行中的运行所在的节点（`api/benchmark_conflict.go`，决策 6）。
- `benchmark_active.go` `openBenchmarkRunsQuery`（c）：冲突检查与准入读所有租户未结束的运行；回答里另一个租户的运行不带 id 与名字（`blockersSeenBy`，决策 6）。
- `benchmark_canceled_point.go` `preserveCanceledBenchmarkPoint`（c）：取消的运行上报时保留进行中的负载点；负载点经运行所在租户的句柄写。
- `benchmark_curve.go` `AppendBenchmarkCurveSample`（c）：执行体按运行 id 写负载曲线的采样；负载点经运行所在租户的句柄写。
- `benchmark_curve.go` `mergeBenchmarkWarnings`（c）：执行体与准入循环按 id 给运行记警告。
- `benchmark_queue.go` `AdmitBenchmarkRuns`（c）：准入循环按创建先后准入所有租户排队的运行。
- `benchmark_queue.go` `endQueuedBenchmarkRun`（c）：准入循环结束目标已删除、凭据失效或排队超时的运行。
- `benchmark_queue.go` `queuedBenchmarkRunsQuery`（c）：准入循环与排队视图读所有租户排队的运行。
- `benchmark_term.go` `Claim`（c）：server 执行体认领一个待开始的运行。
- `benchmark_term.go` `FailInterrupted`（c）：server 停止后把它执行到一半的运行记为失败。
- `benchmark_term.go` `PendingServerRuns`（c）：server 执行体读所有租户待开始的 server 发压运行。
- `bootstrap_api_key.go` `EnsureDefaultAPIKey`（c）：启动时整台安装没有任何 key 才建默认 key；默认 key 没有属主，经默认租户的句柄写。
- `catalog_package_gc.go` `readCompleteCatalogPackageReferences`（c）：目录包回收在写屏障之后读所有租户的部署与实例引用的包。
- `catalog_package_references.go` `ReferencedCatalogPackageDigests`（c）：目录包回收读所有部署与实例引用的包。
- `catalog_package_references_complete.go` `CompleteCatalogPackageReferences`（c）：同上，完整清单。
- `deploy.go` `DeploymentEvents`（c）：诊断快照与监控按部署读事件。
- `deploy.go` `DesiredStateForNode`（c）：给节点下发期望状态时读所有租户在这个节点发压的运行。
- `deploy.go` `GetDeployment`（c）：调度、controller、平台视图（节点的副本与驱逐、调度看板）与 AI 助手的上下文（提问点名的部署已在提问者租户里读出）按 id 读部署；接口读请求点名的部署经租户句柄的 `Deployment`。
- `deploy.go` `HealthCheckedDeployments`（c）：健康检查器读所有开着检查的部署，经网关发请求。
- `deploy.go` `InstanceByUUID`（c）：agent 上报、controller、网关与 AI 助手按 uuid 读实例；接口读请求点名的实例经租户句柄的同名方法。
- `deploy.go` `InstanceEvents`（c）：按实例 id 读事件（测试与诊断）。
- `deploy.go` `InstanceEventsByUUID`（c）：PD 校验按实例 uuid 读事件。
- `deploy.go` `InstancesForDeployment`（c）：调度、controller、平台视图（驱逐节点、调度看板）与 AI 助手的上下文按部署读实例；调用方按 id 读出了部署。接口经租户句柄的同名方法。
- `deploy.go` `InstancesForDeployments`（c）：列表快照的跨租户视图按部署读实例。
- `deploy.go` `InstancesForNode`（c）：调度、规划与 agent 升级读一个节点上的所有实例（`agentupgrade/drain.go`）；AI 助手以节点为对象的提问也读它，列出所有租户的实例（ADR 0099 实施状态「还剩」）。
- `deploy.go` `ListDeployments`（c）：整台安装的部署列表：controller 的模型下载与缓存、启动规范化、PD 校验与列表快照的跨租户视图。
- `deploy.go` `ListInstances`（c）：列表快照的跨租户视图（监控清单、批处理模型）。
- `deploy.go` `SetDeploymentHealthCheck`（c）：按 id 改健康检查；调用方按 id 读出了部署。
- `deploy.go` `SetDeploymentPlacement`（c）：PD 部署按角色缩容时按 id 改放置，只在存的放置仍是调用方读到的那个时写；调用方按 id 读出了部署。
- `deploy.go` `SetDeploymentRoutingPolicy`（c）：按 id 改路由策略；调用方按 id 读出了部署。
- `deploy.go` `SetDeploymentState`（c）：按 id 改部署的目标状态；调用方按 id 读出了部署。
- `deploy.go` `SetDeploymentTokenize`（c）：按 id 开关 tokenize；调用方按 id 读出了部署。
- `deploy.go` `UpdateDeploymentLaunchConfig`（c）：启动时规范化部署的启动配置。
- `deploy.go` `UpdateInstanceDesiredState`（c）：controller 按 uuid 改实例的目标状态。
- `deploy.go` `addPhaseSummary`（c）：agent 上报写事件前读同一实例上一段的事件。
- `deploy.go` `deleteInstanceRecords`（c）：删除实例的行与它的模型读取。
- `deployment_tenant.go` `deploymentTenant`（c）：平台流程在部署下写行之前读出部署的租户，再经该租户的句柄写（决策 6）。
- `deployment_tenant.go` `deploymentTenants`（c）：读出一批部署各自的租户：平台流程在部署下写行之前（同上）、只点名调用方租户的拒绝与时间线（删除模型文件时的 `MODEL_IN_USE`，让位给别的租户时的时间线去名），以及补用量时取请求的租户。
- `deploy.go` `scheduleEvent`（c）：controller 与 AI 助手的上下文读部署最早、最新的调度事件。
- `deploy.go` `applyInstanceStatus`（c）：agent 上报更新实例行（决策 6）。
- `deployment_delete.go` `deleteDeploymentsTx`（c）：删除部署与它的子表；`deleted_deployments` 的行经部署所在租户的句柄写。
- `deployment_dgpu_quota.go` `SetDeploymentDGPUQuota`（c）：按 id 改部署的 dGPU 配额；调用方按 id 读出了部署。
- `deployment_edit.go` `EditDeployment`（c）：按 id 改部署；新的节点要求经部署所在租户的句柄写。
- `deployment_edit.go` `requirementsTx`（c）：编辑部署时在事务里读它的节点要求。
- `deployment_priority.go` `DeploymentsWithPrioritySchedulingOn`（c）：按引擎能力关掉优先级调度的平台流程。
- `deployment_priority.go` `turnOffPriorityScheduling`（c）：同上，事件经各部署所在租户的句柄写。
- `deployment_references.go` `deploymentReferences`（c）：删除平台数据（模型、存储、节点）前读引用它的部署与实例（决策 7）。
- `deployment_replicas.go` `scaleDeploymentReplicas`（c）：按 id 改副本数（`ScaleDeploymentReplicas` 与按任期写的 `ScheduleDeploymentReplicas`）；调用方按 id 读出了部署。
- `deployment_replicas.go` `setDeploymentReplicaUnits`（c）：controller 与规划按 id 改多机部署的单元（`SetDeploymentReplicaUnits` 与按任期写的 `ScheduleDeploymentReplicaUnits`）。
- `deployment_requirements.go` `DeploymentRequirementsFor`（c）：调度、列表快照与 AI 助手的上下文按部署读节点要求。
- `deployment_requirements.go` `DeploymentsRequiring`（c）：删除网络、清空节点时找点名它的部署。
- `deployment_requirements.go` `SetDeploymentRequirements`（c）：按 id 改节点要求；新行经部署所在租户的句柄写。
- `deployment_restart.go` `FinishRollingRestart`（c）：controller 结束滚动重启。
- `deployment_restart.go` `HasDeploymentEventSince`（c）：controller 读部署最近的事件。
- `deployment_restart.go` `InstancesWithEvent`（c）：controller 与列表快照读带某个事件的实例。
- `deployment_routes.go` `DeploymentIDs`（c）：controller 启动时收敛所有部署。
- `deployment_routes.go` `DeploymentIDsOnNodes`（c）：controller 按节点找要收敛的部署。
- `deployment_routes.go` `InstanceRefs`（c）：controller 按实例 uuid 找它的部署与节点。
- `deployment_settle.go` `DeploymentSettleFacts`（c）：controller 的收敛读所有部署的实例计数（决策 6）。
- `deployment_sleep.go` `OrderDeploymentSleep`（c）：规划与 API 按 id 下达部署的睡眠。
- `deployment_sleep.go` `OrderInstancesSleepHeld`（c）：规划与 API 按实例下达保持的睡眠。
- `deployment_sleep.go` `rollbackSleepIntent`（c）：agent 上报睡眠失败时回滚实例与部署的睡眠目标。
- `deployment_sleep.go` `stampDeploymentSleep`（c）：建实例前读部署的睡眠目标。
- `deployment_sleep.go` `writeSleepHeld`（c）：写实例的保持睡眠标记。
- `deployment_sleep.go` `writeSleepIntent`（c）：写实例的睡眠目标。
- `deployments_on_nodes.go` `DeploymentsOnNodes`（c）：agent 升级读节点上的部署（`agentupgrade/slots.go`，决策 6）。
- `event_retention.go` `deleteEventsOlderThan`（c）：保留期按时间成批删所有租户的事件（`DeleteEventsBefore`，决策 6）。
- `event_retention.go` `readEventsSize`（c）：保留期读事件表的大小。
- `event_retention.go` `trimEventsToBytes`（c）：保留期按大小删最旧的事件。
- `fleet_ledger.go` `DeploymentCountsAcrossTenants`（a）：计数上限的用量按租户数没在删除的部署（ADR 0102 决策 2，`planning/tenant_charges.go`），一次读所有租户。
- `fleet_ledger.go` `LaunchConfigsAcrossTenants`（a）：计数上限的用量一次读没记下占用的显存切片所属部署的启动配置（`gpu_mem_util`），按 id 分块，所有租户一起（ADR 0102 决策 2）。
- `fleet_ledger.go` `SharedDeploymentIDs`（c）：共卡统计读所有租户共卡的部署。
- `fleet_ledger.go` `ledgerDeploymentsQuery`（c）：卡的占用读所有部署的让出策略与模型。
- `fleet_ledger.go` `liveInstancesQuery`（c）：卡的占用（`planning/fleet_cards.go`）读所有节点上活的实例，卡不分租户。
- `fleet_ledger.go` `yieldEventsQuery`（c）：让出统计读所有租户的自动化事件。
- `image_references.go` `imageReferenceCounts`（c）：删除镜像前读引用它的部署与实例。
- `images.go` `ApplyImageNodeStatus`（c）：节点上报镜像状态后唤醒等它的实例。
- `import_runtime_secrets.go` `validateImportedSecrets`（c）：导入后检查所有租户的评测运行存下的凭据能否解开。
- `inference_catalog_delete.go` `refusePinnedInferenceTemplate`（c）：删除推理模板前读钉住它的部署（决策 7）。
- `instance_gpu_binding.go` `realignInstanceGPUs`（c）：节点上报卡后按卡的身份重排它上面所有实例的卡号。
- `instance_model_files.go` `InstanceModelFiles`（c）：列表快照与诊断读实例的模型读取。
- `instance_model_files.go` `liveReads`（c）：模型文件与存储是否在用：读所有活的实例的模型读取。
- `instance_model_files.go` `touchInstanceModelFiles`（c）：agent 上报后刷新实例读取的模型文件的使用时间。
- `instance_progress.go` `ApplyInstanceProgress`（c）：agent 上报的下载进度。
- `instance_runtime_failure.go` `AddFailurePeers`（c）：controller 写多机实例失败时的同组输出。
- `instance_runtime_failure.go` `setInstanceState`（c）：controller 按 uuid 改实例状态。
- `instance_spec.go` `rewriteDesiredState`（c）：按实例改目标状态。
- `instance_transitions.go` `StartDeployment`（c）：按 id 启动部署。
- `instance_transitions.go` `requestRollingRestartTx`（c）：按 id 开始滚动重启。
- `instance_transitions.go` `restartDeploymentNowTx`（c）：按 id 立即重启部署。
- `instance_transitions.go` `transitionInstances`（c）：按部署改实例状态。
- `kube_cluster_instance_ops.go` `KubeClusterInstancePorts`（c）：Kubernetes 集群的端口转发读它的节点上的实例。
- `kube_cluster_instance_ops.go` `stopInstancesOnNodesTx`（c）：Kubernetes 节点离开时停掉它上面所有租户的实例。
- `kube_cluster_instances.go` `KubeNodesWithInstances`（c）：删除 Kubernetes 集群前看它的节点上的实例。
- `kube_cluster_instances.go` `deploymentNamesOn`（c）：同上，读这些实例的部署名。
- `latest_event.go` `DeploymentEventsByCode`（c）：controller 按码读部署的事件。
- `latest_event.go` `LatestDeploymentEvent`（c）：自动化读部署最新的事件。
- `lifecycle_schedules.go` `DeleteLifecycleSchedule`（c）：按部署与 id 删一条计划。
- `lifecycle_schedules.go` `EnabledLifecycleSchedules`（c）：自动化每分钟读所有启用的计划。
- `lifecycle_schedules.go` `ClaimLifecycleScheduleOccurrence`（c）：自动化认领计划的一次执行。
- `lifecycle_schedules.go` `UpdateLifecycleSchedule`（c）：按部署与 id 改一条计划。
- `list_joins.go` `FirstScheduleEvents`（c）：部署列表快照读每个部署最早的调度事件，与所有租户的列表快照共用。
- `list_joins.go` `LatestScheduleEvents`（c）：部署列表快照读每个部署最新的调度事件。
- `list_joins.go` `RoutingDeployments`（c）：网关路由表每个版本建一次的快照，读所有租户的部署（ADR 0099 决策 6）。
- `list_joins.go` `RoutingInstances`（c）：网关路由表的实例快照，读所有租户的实例（决策 6）。
- `list_joins.go` `recentScheduleEventsQuery`（c）：`RecentLatestScheduleEvents` 的语句，调度看板读窗口内的调度事件。
- `managed_dir_groups.go` `ReleasedManagedDirGroups`（c）：托管目录回收读还在用的组。
- `material_consumer_reads.go` `BenchmarkDetailRows`（c）：集群成员要持有的文件：读所有租户的负载点引用的明细文件。
- `material_consumer_reads.go` `BenchmarkTokenizerRows`（c）：同上，所有租户的运行引用的 tokenizer。
- `model_delete.go` `modelReferences`（c）：删除模型前读引用它的部署（决策 6、7）。
- `model_eviction.go` `modelFilesInUse`（c）：淘汰模型文件前读在用它的实例。
- `model_file_retract.go` `retractMissingModelFiles`（c）：agent 上报模型路径缺失后收回节点上实例读的模型文件。
- `node_delete.go` `DeleteNodeAndDeployments`（c）：删除节点与它上面空闲的部署（决策 7）。
- `node_delete.go` `nodeUsers`（c）：删除节点前读用它的部署（决策 6、7）。
- `node_drain_feedback.go` `LatestDrainFailure`（c）：清空节点时读部署最近失败的实例。
- `node_occupancy.go` `AwakeGPUHolders`（c）：规划读所有醒着的实例占的卡（`planning/cards.go` 的 `HeldGPUs`）。
- `node_occupancy.go` `SleepingGPUHolders`（c）：规划读所有睡着的实例占的卡。
- `node_replacement.go` `SetDeploymentNodeReplaceAfter`（c）：按 id 改节点替换的等待时间。
- `node_work.go` `NodeFleetWork`（c）：`Host.NodeFleetWork` 的每节点实例计数（决策 6）。
- `node_work.go` `busyNodes`（c）：同上，跑着活的节点。
- `node_work_recovery.go` `read`（c）：可恢复实例要读的部署与实例（`readRecoveryRows`，决策 6）。
- `node_work_recovery.go` `readReturned`（c）：同上，回到节点的部署。
- `notice_reads.go` `DeleteNoticeReadsExcept`（c）：渠道不再发布的通知，所有租户的账号对它的已读标记一起删掉（决策 6）。
- `priority_class.go` `DeletePriorityClass`（c）：删除平台数据（优先级）前看所有租户有没有活的 key 绑定它，并清掉吊销的 key 上的绑定。
- `priority_class.go` `PriorityClassesBound`（c）：同上，列出被活的 key 绑定的优先级。
- `priority_class.go` `activeBenchmarkClasses`（c）：同上，列出所有租户还在发请求的评测运行点名的优先级。
- `priority_class.go` `unfinishedBatchClasses`（c）：同上，列出所有租户没结束的批处理点名的优先级。
- `observation.go` `DeploymentsForObservation`（c）：controller 的观察读所有部署（决策 6）。
- `residency_stats.go` `ResidencyDeployments`（c）：驻留统计按部署 id 读部署名与策略。
- `residency_timeline.go` `residencyBoundaryQuery`（c）：驻留时间线（节点视图）把时间换成事件 id。
- `residency_timeline.go` `residencyFollowers`（c）：驻留时间线读多机实例的从属实例。
- `residency_timeline.go` `residencyInputs`（c）：驻留时间线读节点上活的实例。
- `residency_timeline.go` `residencyPriorQuery`（c）：驻留时间线读一批实例窗口之前最近的事件。
- `residency_timeline.go` `residencyRemovedQuery`（c）：驻留时间线读窗口内所有节点的实例移除事件。
- `residency_timeline.go` `residencyWindowQuery`（c）：驻留时间线读一批实例窗口内的事件。
- `scheduled_placement.go` `setDeploymentPlacement`（c）：controller 与规划按 id 改 PD 部署的放置（`SetDeploymentPlacement` 与按任期写的 `ScheduleDeploymentPlacement`）。
- `scheduling_activity.go` `InstanceUUIDs`（c）：调度活动回放读所有活的实例 uuid。
- `scheduling_activity.go` `LiveCardsOf`（c）：调度活动读部署活的卡。
- `scheduling_activity.go` `instancePlacements`（c）：调度活动读实例所在的卡。
- `scheduling_activity_replay.go` `LastEventID`（c）：调度活动回放读事件的最大 id。
- `scheduling_activity_replay.go` `activityReplayQuery`（c）：调度活动回放读所有租户的调度事件。
- `scheduling_activity_replay.go` `replayLiveRows`（c）：调度活动回放读所有活的实例。
- `scheduling_history.go` `historyIDRange`（c）：调度历史（节点视图，fleet.read）把时间窗换成事件 id 区间。
- `scheduling_history.go` `historyKindQuery`（c）：调度历史（fleet.read）按种类读所有租户的调度事件。
- `scheduling_history_nodes.go` `EventNodeRefs`（c）：调度历史一页里点名的节点与实例的节点。
- `scheduling_history_nodes.go` `NodeUUIDsOfInstances`（c）：调度历史按实例找节点。
- `sleep_held.go` `ReleaseSleepHolds`（c）：按部署解除保持的睡眠。
- `slurm_cluster_delete.go` `SlurmClusterDeleteBlockers`（c）：删除 Slurm 集群前读它的节点上的部署。
- `storage.go` `deploymentsUsingStorage`（c）：存储在用：读保存到它的部署。
- `storage_delete.go` `DeleteStorage`（c）：删除存储前读引用它的部署。
- `storage_references.go` `StorageModelReferences`（c）：删除存储前读它上面的模型被哪些部署引用。
- `storage_references.go` `StorageUsers`（c）：存储在用的拒绝。
- `storage_references.go` `storageDirectUsers`（c）：删除存储前读引用它的部署。
- `storage_update.go` `checkStorageReaderTargets`（c）：改存储的目标节点前读在用它的实例的节点。
- `tenant_store_batches.go` `BatchMetadataAcrossTenants`（c）：执行器读所有租户没结束的批处理时，按批处理 id 读它们的元数据。
- `tenant_store_timeline.go` `DeploymentTimeline`（c）：`Store.DeploymentTimeline`：监控按部署 id 读时间线；接口经租户句柄的同名方法。
- `tenant_store_timeline.go` `InstanceTimeline`（c）：`Store.InstanceTimeline`：AI 助手按实例 uuid 读时间线；接口经租户句柄的同名方法。
- `tenant_store_timeline.go` `EventTargetsOfOtherTenants`（c）：租户的时间线里，事件让位给的部署（`for_deployment`）是不是别的租户的，按 id 读所有租户的部署与删掉的部署；是别的租户的就不点名（决策 7）。
- `units_auto.go` `SetDeploymentUnitsAuto`（c）：按 id 改单元自动放置。
- `usage_report.go` `UsageFacts`（c）：卡时报表读所有租户的实例与事件。
- `usage_report.go` `usageLifecycle`（c）：同上，实例的生命周期事件。
- `usage_query.go` `UsageEarliestAcrossTenants`（a）：用量分析的整台安装视图读所有租户最早的小时与天。
- `usage_query.go` `usageBucketsAcrossTenants`（a）：`UsageHourBucketsAcrossTenants`、`UsageDayBucketsAcrossTenants` 的读：用量分析的整台安装视图（`GET /api/v1/analytics/usage`）按小时或天汇总所有租户的用量（ADR 0099 决策 6 只把各 key 的用量改到租户句柄）。
- `usage_query.go` `usageByDeploymentAcrossTenants`（a）：`UsageByDeploymentAcrossTenants`、`UsageDayByDeploymentAcrossTenants` 的读：卡时（`GET /api/v1/analytics/gpu-time`）按部署读所有租户的 token。
- `usage_query.go` `usageGroupsAcrossTenants`（a）：`UsageHourGroupsAcrossTenants`、`UsageDayGroupsAcrossTenants` 的读：整台安装视图按 key、账号、部署与来源分组。
- `usage_stats.go` `DeletedDeployments`（c）：用量按部署 id 取删掉的部署的名字。
- `usage_stats.go` `GPUTimeSnapshot`（c）：卡时快照读所有活的实例。
- `usage_stats.go` `RetainUsage`（c）：保留期删除所有租户过期的小时与天（决策 6）。
- `usage_stats.go` `UsageRowCounts`（c）：数据保留的状态数整台安装的用量行。
- `usage_stats.go` `backfillTenants`（c）：从请求日志补历史用量时，日志不记租户（决策 5），按部署 id 读部署（删掉的读 `deleted_deployments`）、按 key id 读 key 的租户；行经各租户的句柄写。
- `usage_stats.go` `usageDayTenants`（c）：按天汇总先读这一天有小时或天行的租户，再经各租户的句柄汇总（决策 6）。
- `wake_waiting.go` `EndWakeWaiting`（c）：结束等待唤醒。
- `wake_waiting.go` `InstancesWakeWaiting`（c）：自动化读所有等待唤醒的实例。
- `wake_waiting.go` `MarkWakeWaiting`（c）：记下等待唤醒的实例。
- `yield_policy.go` `SetDeploymentYieldPolicy`（c）：按 id 改部署的让出策略；调用方按 id 读出了部署。
- `yield_policy.go` `SharingDeployments`（c）：规划与共卡读所有让出策略不是 never 的部署；卡由所有租户共用。设出让策略的回答（`api/deployments_yield_policy.go` 的 `idleNeighbours`）只点名其中与该部署同租户的。

### Controller、planning、app 三个枢纽（2026-11-14，初值取当日主线 0a0b5fa6c 实测）

意图：这三个包是每个功能都要改的地方（架构评审 R-20）。拆分工作见总单 GWKS-313（子单 GWKS-303 至 GWKS-312）；
这组预算先把现状钉住，拆分落地时在同一个 MR 里把对应限额收紧到新实测值。

| 键 | 初值 | 方向 | 守护什么 |
|---|---|---|---|
| `controller_struct_fields` | 39 | max | `Controller` 结构体的字段行数 |
| `controller_struct_mutexes` | 5 | max | 直接放在 `Controller` 上的锁 |
| `controller_struct_maps` | 6 | max | 直接放在 `Controller` 上的 map |
| `controller_exported_methods` | 18 | max | `*Controller` 的导出方法（API 操作挂在 Controller 上） |
| `planning_concrete_store_refs` | 72 | max | planning 生产代码里含 `*store.Store` 的非注释行 |
| `planning_sync_files` | 2 | max | planning 中 import `sync` / `sync/atomic` 的生产文件（包级锁） |
| `app_new_lines` | 300 | max | `app.New` 的行数 |
| `app_run_lines` | 192 | max | `(*App).Run` 的行数 |
| `app_run_goroutines` | 23 | max | `(*App).Run` 里直接起的协程 |
| `app_prod_lines` | 10012 | warn | app 生产代码总行数 |

2026-11-14 合入后校正：GWKS-304（!1154）把 `Controller` 上的 4 组锁和 map 收进自带锁的类型，三项收紧为 34 / 1 / 1；
预算 MR 的 CI 跑完到合入之间，r32-fleet-nodes、r32-list-states、r32-controller-nodes 先合入，`app.New` 增加共享的节点快照与
部署/实例列表快照（300 → 307），planning 新增两个以节点快照为参数的入口（72 → 74，GWKS-309 会把这些读改走窄接口），
`app_prod_lines` 随之到 10043。

GWKS-305：sleep/wake 的顺序锁与放置提示从 planning 的包级全局变量移进叶子包 `internal/server/lifecycle` 的 `Orders`，
由 controller 建、经 `Controller.Orders` 交给 app，再交给 API（`Deps.Orders`）与自动化。状态本身没有增加，只是从隐藏的
全局变量变成显式传递：`planning_sync_files` 2 → 0；`controller_struct_fields` 34 → 35、`controller_exported_methods`
18 → 19、`api_deps_fields` 63 → 64、`api_fanout` 48 → 49、`app_new_lines` 307 → 308，各带 `# raised:` 理由。

GWKS-306：模型传输的 API 操作移出 Controller。`SyncModelToNode`、`SyncModelToNodeWithOptions`、`ProbeModelSync`、
`CancelModelSync`、`CopyModelFile` 五个导出方法改为 `Controller.Transfers()` 返回的 `ModelTransfers`（Sync / Probe / Cancel /
Copy），api 只依赖一个 `ModelTransfers` 接口（`Deps.SyncModel`、`Deps.CancelModelSync` 与 `PeerSyncHooks` 里三个模型钩子合为
`Deps.ModelTransfers`）；传输运行表 `syncMu`/`modelSyncs` 收进 `modelSyncRuns`。收紧为 `controller_struct_fields` 34、
`controller_struct_mutexes` 0、`controller_struct_maps` 0、`controller_exported_methods` 15、`api_deps_fields` 63，
`app_new_lines` 304、`app_prod_lines` 10046。这只是第一步：`ModelTransfers` 指回 Controller，传输的实现与运行表仍在
Controller 上，收窄的是 api 的依赖面与 Controller 的导出面，不是把传输逻辑搬出 Controller。

GWKS-307：指标与日志的采集管线（队列、单写者、deployment 标签回填、直方图分位数折算、TTL 缓存淘汰）从 app 搬进叶子包
`internal/server/obsingest`（约 1,140 行），app 只留约 150 行的适配：把 store 读成 API、自动化与 AI 助手要的形状。
`app_prod_lines` 10046 → 8973；依赖方向检查新增「obsingest 只依赖 proto、selflog、logstore、tsdb、uxstore」。

结构体与函数的五项由 `decl_count 目录 声明模式 行模式 [body]` 测量：在该包的非测试文件里找到匹配声明模式的顶层声明，
从它数到第一个顶格的 `}`，只数匹配行模式的行（行模式为空时数全部行；`body` 表示不数声明行本身）：

```sh
decl_count internal/server/controller '^type Controller struct' '^[[:blank:]][*A-Za-z_]' body   # fields
decl_count internal/server/controller '^type Controller struct' \
  '^[[:blank:]](\*?sync\.(RW)?Mutex|[A-Za-z_][A-Za-z0-9_, ]*[[:blank:]]+sync\.(RW)?Mutex)' body # mutexes
decl_count internal/server/controller '^type Controller struct' \
  '^[[:blank:]][A-Za-z_][A-Za-z0-9_, ]*[[:blank:]]+map\[' body                                    # maps
decl_count internal/server/app '^func New\(' ''                                                   # app_new_lines
decl_count internal/server/app '^func \(a \*App\) Run\(' ''                                       # app_run_lines
decl_count internal/server/app '^func \(a \*App\) Run\(' '^[[:blank:]]+(goBG\(|bg\.start\(|go[[:blank:]])' # app_run_goroutines
```

其余四项：

```sh
grep -rnE '^func \(c \*Controller\) [A-Z]' internal/server/controller --include='*.go' | grep -v '_test\.go' | grep -c .
grep -rnE '\*store\.Store' internal/server/planning --include='*.go' | grep -v '_test\.go' \
  | grep -vE '^[^:]+:[0-9]+:[[:space:]]*//' | grep -c .
grep -rlE '^[[:space:]]*"sync(/atomic)?"|^import "sync(/atomic)?"' internal/server/planning --include='*.go' \
  | grep -v '_test\.go' | grep -c .
find internal/server/app -maxdepth 1 -type f -name '*.go' ! -name '*_test.go' -exec cat {} + | grep -c ''
```

- 声明在包内换文件仍照常测量；整个声明找不到（改名、搬出包）时 `decl_count` 输出 `NOTFOUND`，预算循环直接失败——
  搬走声明的 MR 必须把测量一起搬走，不能让预算静默变成 0。
- 模式经环境变量传给 awk（`awk -v` 会吃掉反斜杠转义），并用 `[[:blank:]]` 而不是 `\t`（busybox awk 在动态正则里
  不展开 `\t`）。gawk、mawk、busybox awk 实测结果一致。字段、map、锁的行模式要求恰好一级缩进，嵌套结构体的成员不计。
- 已知口径：多名字段（`a, b int`）算一行；`sync.Map`、具名 map 类型、`atomic.*` 不计入锁或 map；
  有多个文件声明同一个名字时（build tag 变体）只量文件名排序的第一个；
  `app_run_goroutines` 只数行首的 `goBG(`、`bg.start(`、`go `，再别名、`wg.Go`、写在同一行的 `if … { go … }` 数不到；它只看 `Run` 本身，`Run` 之外起的协程（如 `automation_adapter.go:56`）由 GWKS-308 收进组件表。
  把 `Run` 的一段搬进辅助方法会同时降低 `app_run_lines` 与 `app_run_goroutines`，这两项防的是 `Run` 变长，不是协程总数。
- 状态收进自带锁的具名类型后（`nodeFailover`、`imageWaits` 等），字段仍计入 `controller_struct_fields`，锁和 map
  不再计入——这正是要的方向。
- 不用 planning 中 import store 的文件数（57）：其中 30 个只用实体类型，压它就要另建一套平行的行类型，
  `store_concrete_importers` 的 `# raised` 已否掉这条路；用 `*store.Store` 引用代替。包级可变变量（如 `placementHints`
  的 map）没有单独的计量，原有的两处由 `planning_sync_files` 覆盖；GWKS-305 把它们移进叶子包 `lifecycle` 后该项为 0。
- 不量 `forgetDeployment` 的行数：缺陷正是它太短（漏清 5 份状态）。改用 `controller_struct_maps` 加 GWKS-303 的完整性测试。
- `app_prod_lines` 是软预算：搬出功能服务会降它，新的装配代码合理地会涨它，只要在评审里被看见。

调整记录（原 `scripts/arch-constraints.txt` 行尾注释，原文照录；新的放宽按文首规则写 `- 放宽` 行）：

- `controller_struct_fields`（限额 34 时）：lowered by GWKS-306 (the transfer run table became one field, Controller.syncs); earlier raised: the server's sleep and wake order lock and the placement hints moved from package globals in planning (lifecycleMu, placementHints) into lifecycle.Orders, built by the controller and handed to the API and the automation (GWKS-305); the controller holds it (Controller.orders)
- `controller_exported_methods`（限额 15 时）：lowered by GWKS-306 (the five model transfer methods became Controller.Transfers); earlier raised: the server's sleep and wake order lock and the placement hints moved from package globals in planning (lifecycleMu, placementHints) into lifecycle.Orders, built by the controller and handed to the API and the automation (GWKS-305); Controller.Orders hands it to the app
- `planning_concrete_store_refs`（限额 74 时）：raised: the controller plans unit suggestions on the fleet node snapshot (LoadUnitSuggestFactsFromSnapshot, UnitSuggestFactsOn), merged with r32-controller-nodes before this budget landed; GWKS-309 moves these reads behind a narrow interface
- `app_new_lines`（限额 301 时）：lowered: New closes its store on every error path through one deferred close instead of seven, and runs the extension modules through one startExtensions call (app/extension_start.go); earlier lowered by GWKS-306 (one Deps.ModelTransfers in place of five transfer hooks); earlier raised: the server's sleep and wake order lock and the placement hints moved from package globals in planning (lifecycleMu, placementHints) into lifecycle.Orders, built by the controller and handed to the API and the automation (GWKS-305); New hands it to the API (Deps.Orders); earlier: New builds the shared fleet node snapshot and the deployment and instance list snapshot (r32-fleet-nodes, r32-list-states), merged before this budget landed
- `app_run_lines`（限额 191 时）：lowered: the health checks, card records, usage report, notices and extension services start through one services() loop (app/services.go)
- `app_run_goroutines`（限额 20 时）：lowered: one services() loop starts four loops and the extension services
- `app_prod_lines`（限额 8973 时）：lowered by GWKS-307 (the metrics and log ingestion pipeline moved to the leaf package obsingest); raised: the app wires coded failures (ADR 0067): the assistant reads an instance's runtime failure before its logs, a template export maps its checks to the check shape, and a path a socket does not serve answers in its function's error shape (gateway code table, API error writer); earlier: lowered by GWKS-306 (one Deps.ModelTransfers in place of five transfer hooks); earlier raised: the server's sleep and wake order lock and the placement hints moved from package globals in planning (lifecycleMu, placementHints) into lifecycle.Orders, built by the controller and handed to the API and the automation (GWKS-305); app hands it to the API and the automation; earlier: the fleet node and list snapshots are wired in app (r32-fleet-nodes, r32-list-states, r32-controller-nodes), merged before this budget landed

### api_fanout（初值 36）

意图：`api` 包扇出全仓最高（计划 B1）。计数为 `api` 直接 import 的**本仓库**包数。

```sh
go list -e -f '{{join .Imports "\n"}}' ./internal/server/api \
  | grep '^gpuworks\.ai/gpuworks/' | sort -u | grep -c .
```

排除：标准库与第三方 import。

2026-09-27：网络模块化（`artifacts/archive/2026-09-27-network-module/plan.md`）把网络解析从
`store` 搬到纯叶子包 `internal/server/netplan` 与服务包 `internal/server/network`。三项预算各
抬 1：`store_concrete_importers` 17→18（`network` 服务要读节点与网络行，它承载的解析原先是
`*store.Store` 的方法，调用方仍因其他用途依赖 store，没有随之减少）；`api_fanout` 36→37（api 改为
依赖 `network` 与 `netplan` +2，`nodeaddr` 收进 `planning.PeerHost` −1）；`api_deps_fields`
49→50（`Deps.Networks`，全服务端共享的唯一网络服务实例）。

2026-10-11：发布通道（[ADR 0040](../docs/adr/0040-signed-multi-source-distribution.md)）。`api_fanout` 38→39：检查更新与官方目录更新要读
签名索引，api 直接依赖叶子包 `internal/server/distribution`（它不依赖本仓库任何包，见下文依赖方向检查）。`api_deps_fields`
不变：渠道客户端放进原来的 `Deps.ImageCatalog`（改名 `Deps.Outside`，社区仓库浏览器与渠道客户端同属「从外部读取」），
界面升级 server 用的是已有 `Deps.Server` 接口上的方法。

2026-10-22：用户体验改进计划（`docs/reference/usage-report.md`）。`api_fanout` 43→44：api 把调用、产品错误码与 panic
计入叶子包 `internal/server/usagereport`，更新检查附带的装机规模参数（原 `distribution.Report`）也搬进该包，`distribution`
因此仍不依赖本仓库任何包。

2026-11-10：Kubernetes 集群接入（[ADR 0052](../docs/adr/0052-kubernetes-nodes.md)）。`api_fanout` 48→49：集群的接入 manifest
由纯叶子包 `internal/server/kubemanifest` 渲染（不依赖 store，参数进、YAML 出），api 直接依赖它返回 manifest；`api_deps_fields`
不变（manifest 不经 Deps 注入）。

2026-11-17：Slurm 集群接入。`api_fanout` 49→50：集群的 setup 与检查脚本由纯叶子包 `internal/server/slurmboot` 渲染
（参数进、shell 文本出，不依赖本仓库任何包，`check_architecture.sh` 守护），api 直接在 `/slurm/setup.sh`、
`/slurm/check.sh` 返回它们；脚本不经 Deps 注入，`api_deps_fields` 不变。

2026-11-12：部署用例（用例层拆分的第一组）。创建与评估搬进 `internal/server/deployment`，api 改为依赖它（+1），不再直接依赖
`acquisition` 与 `placement`（−2），`api_fanout` 49→48。

调整记录（原 `scripts/arch-constraints.txt` 行尾注释，原文照录；新的放宽按文首规则写 `- 放宽` 行）：

- 放宽 `api_fanout` 52→53（GWKS-695）：按需重新挂载（ADR 0116 决定 4、5）要逐节点并行调用，而 handler 不能再起协程（`api_goroutines` 保持 5），用户 2026-12-04 决定把判定与并行调用移出 api，放进 `internal/server/storageremount`，api 因此多 import 这一个包；回落条件：GWKS-737 把存储的节点调用用例（试挂、文件浏览、缓存与重新挂载）收进一个存储服务包、api 只依赖它之后，降回 52

- `api_fanout`（限额 52 时）：raised: api calls the Slurm entry use cases in internal/server/slurmcluster (views, report ingestion, one-time codes, what was seen of a setup, with one Forget per entry) instead of keeping them in its handlers; earlier: master and the Slurm branch each added one import while apart (the feature gate below, and the Slurm leaf internal/server/slurmboot), so the merge is one above both; earlier: Slurm clusters (like Kubernetes ones) join through scripts rendered by a pure leaf package, internal/server/slurmboot (parameters in, shell text out, imports nothing from this repository, guarded by check_architecture.sh), which api serves directly at /slurm/setup.sh and /slurm/check.sh; the scripts carry the entry settings and are not part of Deps, so api_deps_fields stays; earlier: extension routes answer to the feature gate (internal/server/featuregate, a leaf whose only dependency is messages): api applies it in the extension route wrapper and reads it for GET /console/manifest; earlier: the server's sleep and wake order lock and the placement hints moved from package globals in planning (lifecycleMu, placementHints) into lifecycle.Orders, built by the controller and handed to the API and the automation (GWKS-305); api imports the leaf lifecycle (no store import) for it; earlier: Kubernetes clusters (ADR 0052) render their join manifest in the leaf package internal/server/kubemanifest (no store import; parameters in, YAML out), which api serves directly; earlier: diagnostics: api starts and stops debug sessions and diagnostics collections and maps their records (internal/server/diagnostics, which holds the sessions, the request recorder and the collection builder; no store import), the one new import; earlier: card health checks: api reads each card's check states from the in-memory tracker and builds the health tab's table from them (internal/server/cardhealth), which keeps them out of the store because every status report brings them again; earlier: yield policies: api validates a deployment's yield policy and parameters with the yieldpolicy leaf (then named servicelevel; the policy model, no store import), the one new import (the service level constants it used to take from store are gone); earlier: the user experience improvement program (docs/reference/usage-report.md), api counts its calls, product errors and panics into the leaf usagereport package; and the scheduling center: api reads a deployment's schedule the way the automation does (internal/server/automation, a leaf with no store import: the next occurrence of each order and the automation's event codes), so the one new import is that leaf (44 was master's own count)

### api_opaque_response_fields（初值 40，2026-10-11）

意图：API 响应里类型为 `any`、`map[string]any`、`json.RawMessage` 的字段，`scripts/apiconv` 看不到其中的字段名，
无法检查 snake_case 与集合信封（`docs/reference/api-conventions.md`）。只降不升：新接口用具名 DTO。

```sh
CGO_ENABLED=0 go run ./scripts/apiconv -opaque      # 加 -v 列出字段
```

2026-10-26：编辑部署（`docs/reference/api.md#编辑部署`）40→43：`GET /deployments/{id}/draft` 把部署读回成创建请求
`dto.DeployRequest` 本身，创建请求里原有的三个开放字段（按服务端参数字典取键的 `quick_params`、`placement`、
`container_overrides`）因此也出现在响应里。它们是同一个请求契约，不是新加的不透明字段；编辑计划里逐字段的变化
（`DeploymentChange.from/to`）用字符串而不是 `any`。

2026-11-21：云平台连接测试（`docs/reference/api.md#云平台连接测试`）44→45：`POST /providers/test` 与
`POST /providers/{id}/test` 以 SSE 逐项返回检查结果，`testconn.Check.Detail` 的键随检查项而不同
（`dns_resolve` 是 `ips`，`clock_skew` 是 `skew_seconds`，ZStack 的 `protocol_shape` 是 `shape` 等），与
`dto.SchedulingHistoryEntry.Params` 随事件码而不同是同一回事；每项一个具名类型只会把检查项自己的词表再写一遍。
控制台按键名插值，所以每个检查项的 `detail` 键都有字面 wire JSON 断言（`provider/testconn`、
`provider/zstack/cloud` 与 `api` 的连接测试用例），键名改动会让这些用例失败。

排除：带 `MarshalJSON`/`MarshalText` 的类型自己决定编码，不计入。初值来自 API 规范统一时的实测：
统一前 42，把节点拓扑、benchmark `long_tail`、agent 拒绝记录、终端会话改为具名 DTO 后为 40。

调整记录（原 `scripts/arch-constraints.txt` 行尾注释，原文照录；新的放宽按文首规则写 `- 放宽` 行）：

- `api_opaque_response_fields`（限额 45 时）：raised: the provider connection test streams its checks over SSE (testconn.Check.Detail), whose detail keys differ by check exactly as dto.SchedulingHistoryEntry.Params differ by event code; a named type per check would duplicate the checks' own vocabulary; earlier: GET /deployments/{id}/draft answers the create request itself (dto.DeployRequest), whose open maps now also appear in a response; and GET /scheduling/history lists the timeline events across deployments (dto.SchedulingHistoryEntry.Params), whose params differ by event code exactly as dto.InstanceEvent.Params do; a named type per code would duplicate the timeline's own event vocabulary (43 was master's own count)
- 放宽 `api_opaque_response_fields` 44→45（GWKS-912）：AI 助手待确认的改动 `dto.AIAction.body` 是它要调用的目标接口的原样 JSON 请求体（[ADR 0133](../docs/adr/0133-assistant-and-token-changes-by-effect.md)），随 SSE `action` 事件与普通响应的 `pending` 下发，由控制台在 `confirm_actions` 里原样带回；它的键属于目标接口的请求 DTO，在那里已按规范检查，为每个接口在这里再写一个具名类型只会复制目标接口的契约；回落条件：待确认改动改为只带服务端保存的改动 id、不再回传请求体时降回 44
- 放宽 `api_opaque_response_fields` 45→46（GWKS-838）：`GET /limits` 每条数量限额带推送方的 `notice`（[ADR 0102](../docs/adr/0102-count-limits-and-resource-scope.md) 决策 6），`dto.CountLimitNotice.Params` 是推送方清单里那个码的参数，键由推送方的码决定，与 `dto.SchedulingHistoryEntry.Params` 随事件码而不同是同一回事；核心不认识扩展的码，写不出具名类型；回落条件：扩展清单为每个码声明参数类型、核心按声明给出具名参数后降回 45

### api_deps_fields（初值 48，2026-09-18 → 49（Monitor），2026-09-19 → 51（Logs 三回调））

意图：`api.Deps` 是 48 字段的上帝结构体（计划 B1），应分组为具名接口。

```sh
awk '/^type Deps struct/ {inside=1; next}
     inside && /^}/ {exit}
     inside && /^\t[A-Z]/ {n++}
     END {print n+0}' internal/server/api/dependencies.go
```

排除：注释行与空行（只计一级缩进的导出字段）。

2026-11-12：`Deps` 早已从 `api.go` 移到 `dependencies.go`，计数仍读 `api.go`，实测一直为 0，预算形同虚设。计数改读
`dependencies.go`，实测 61（8ac050aa0 自身的字段数），预算 60→61 是对齐实测的一次性调整，不是新增字段；棘轮从 61 起继续只降不升。

2026-09-18：`artifacts/archive/2026-09-19-monitor-center/plan.md`（监控中枢）第一期给
`api.Deps` 加了一个 `Monitor MonitorService` 字段，服务
`/monitor/overview`、`/monitor/deployments/{id}`、`/monitor/series` 三个路由。
本可以像 `MetricsQuery`/`LogsSearch` 那样加三个独立回调，但那样是 48→51；改成
一个持有三方法接口的字段，只把预算从 48 抬到 49——`api_deps_fields` 数的是
`Deps` 结构体的字段数，不是接口方法数，`MonitorService` 接口本身的方法数量
不计入这项预算。`MonitorService` 的方法只用 `dto` 包类型和标准库类型
（`context.Context`、`time.Duration`），刻意不引用
`internal/server/monitor`：`api_fanout` 当时已经在 36/36 的上限，
`internal/server/api` 引入 `monitor` 包会让它变 37，而这次改动的授权范围只
允许抬 `api_deps_fields`。实际的 `monitor.ClusterSnapshot`/`ServiceSnapshot`
→ dto 转换发生在新叶子包 `internal/server/monitorapi`（`MonitorService` 的
具体实现，只依赖 `monitor`、`api/dto`、`proto` 与标准库（`monitor/rules` 已随 ADR 0043 删除），
不依赖 `store` 也不依赖 `internal/server/api`），不在 `internal/server/api`；
`internal/server/app` 只保留 store → `monitor.Inventory`/`monitorapi.EventRef`
的适配代码，并把 `monitorapi.New(...)` 的结果接到 `api.Deps.Monitor`。
`api.ErrMonitorDeploymentNotFound`/`ErrMonitorSeriesTooLarge` 这两个哨兵错误
仍然定义在 `internal/server/api`，由 `app` 注入给 `monitorapi.Deps`（避免
`monitorapi` 反过来依赖 `api`）；`internal/server/api/monitor.go` 与
`internal/server/monitorapi/service.go` 的文档注释里有同样的说明。

2026-09-19：日志中心改造（artifacts/archive/2026-09-19-log-center/plan.md commit 4）在
`api.Deps` 上把单个 `LogsSearch` 回调扩为 `LogsSearch` / `LogsContext` /
`LogsHistogram` 三个，净增 2 个字段。这是刻意的接口扩面（新端点
/logs/context、/logs/histogram），不是依赖失控；与 Monitor 的单字段设计
叠加后，49→51 为新实测值。若 Monitor 也拆成三个独立回调，两处改动叠加会是
48→53；`MonitorService` 收敛成一个字段，是 51 与 53 之间的差额。

2026-09-22：评测改为「tokenizer 自动来源」时新增了一条 server 开流拉取节点单文件
的通道（`file.large_read`，见 `internal/server/api/benchmark_tokenizer.go`，
用于把目标机上已有的 tokenizer.json 取回 server 本地盘）。按本项预算的既定方向
（「应分组为具名接口」），没有新增 `Deps` 字段，而是把 `OpenLogtail` 与新的
`OpenLargeFileRead` 合成一个 `Deps.NodeStreams NodeStreams` 接口字段：字段数仍是
51，`api_fanout` 不变（接口只用 `net.Conn` 等标准库类型），新增流类型从此只增加
接口方法而不是结构体字段。调用点只有 `api/logs.go` 与 `internal/server/app` 的接线，
`hub.Hub` 直接满足该接口（方法名与 hub 方法同名，无适配层）。

2026-10-15：请求级 trace 导出（[ADR 0046](../docs/adr/0046-gateway-request-traces.md)）49→50：`Deps.Telemetry`
（`api.TelemetryService`，三个方法：读设置与状态、保存并应用、发测试 span）。它是数据库里的平台设置加运行中的导出器，
既不属于 `server.yaml` 的 `Deps.Server`，也不属于监控读路径的 `Deps.Monitor`，所以单独成一个具名接口；
`api` 不 import `traceexport`（`api_fanout` 不变），实现与校验在 `app`。

2026-10-18：NFS Cache 准备进度把高频复制观测、实际选中的准备节点与缓存淘汰阶段放回各自的生产者（hub、controller，`internal/server/prepobs` 叶子包提供有界过期表），不再放进 store；API 经一个具名接口字段 `Deps.Preparation`（`api.ModelPreparation`，现为 `deployment.ModelPreparation`：三项观测加缓存复制重试）读取，50→51。拆成四个回调会是 50→54。


2026-10-22：51→53。`Deps.UsageReport`（改进计划的日报：状态、开关、预览与 API 写入的进程内计数）与 `Deps.Notices`
（页头通知铃铛，内容来自签名发布通道）各是一个具名接口，不挂在含义不同的 `Deps.Server` 或 `Deps.Outside` 上。

2026-11-04：另存为推理模板（`docs/how-to/save-deployment-as-template.md`）59→60：`Deps.CatalogTemplates`（`api.CatalogTemplates`，一个方法）。
读部署、经网关实测操作、生成模板都在 `internal/server/app` 与 `internal/server/templateexport`，api 只依赖这个具名接口，
因此 `api_fanout` 与 `store_concrete_importers` 不变（`templateexport` 不导入 store，读 store 的部分放在 app）；
响应里的 notes 用已有的 `messages.Warning`，`api_opaque_response_fields` 不变。

调整记录（原 `scripts/arch-constraints.txt` 行尾注释，原文照录；新的放宽按文首规则写 `- 放宽` 行）：

- `api_deps_fields`（限额 64 时）：raised: Deps.Extensions, everything a separately built server hands the API in one bundle (api.ExtensionDeps: the routes it mounts inside /api/v1, the feature gate they answer to, the console banners and the edition the manifest names), so later extension hooks add fields inside the bundle rather than here; a Router option was weighed, but Router's variadic is auth.SessionPolicy and every caller would change; earlier: lowered by GWKS-306 (SyncModel and CancelModelSync became Deps.ModelTransfers); earlier raised: the server's sleep and wake order lock and the placement hints moved from package globals in planning (lifecycleMu, placementHints) into lifecycle.Orders, built by the controller and handed to the API and the automation (GWKS-305); Deps.Orders; earlier: Deps.Lists, the server's one snapshot of every deployment and instance (deployment.Lists, R-32) that the deployment and instance lists read instead of every row per request; nil reads them per request, so handler tests need no change. Folding it into Deps.Preparation was weighed and rejected: nine api call sites and the tests' Deps{Preparation: ...} literals would change for no gain; earlier: Deps.NodeDoctor composes live Agent health checks and disconnected-node access evidence through one diagnostic service, adding one field to the corrected master baseline of 61; earlier: a realignment, not new fields - the measurement read api.go, where Deps no longer lives, and returned 0; 61 is the count at 8ac050aa0 read from dependencies.go, and the ratchet resumes from there; earlier: Deps.CatalogTemplates, saving a running deployment as an inference template (it reads the deployment, tests its operations through the gateway and builds the template in package templateexport), one named interface so api imports neither templateexport nor the gateway; earlier: Deps.Diagnostics, one named interface for the debug sessions and diagnostics collections (files under the data directory, no store row), rather than methods on Server or Monitor, which are about something else; earlier: Deps.CardHealth, each card's check states in memory, their failure records and the agent reads behind them (the last run of a check), one named interface for what the cardhealth tracker holds; earlier: Deps.SchedulingActivity, the in-memory rollups of the scheduling activity (the last 24 hours, counted as events are written) that the activity route, the sharing stats and the node timelines read instead of the event log; earlier: Deps.WakeHeld, the gateway's held requests by deployment, an in-memory fact of the proxy that the scheduling overview reads and that has no store row (a plain func rather than another method on an unrelated interface); Deps.Networks, the one network service every component shares; Deps.Telemetry, the request trace export setting and its running exporter (ADR 0046), a named interface of its own rather than methods on an unrelated one; Deps.Preparation, one named interface for model preparation where it is produced (the hub's copy progress, the controller's placements, evictions and cache retry), so none of those in-memory facts sit in the store; Deps.UsageReport, the improvement program's daily report (status, switch, preview, the counters the API adds to), and Deps.Notices, the notice bell fed from the signed distribution channel, two named interfaces of their own rather than methods on Server or Outside, which are about something else; Deps.Analytics, usage analytics (the data retention setting, its status, and the long-term statistics queries), one named interface for what lives in the app's statistics service rather than methods on Monitor, whose snapshots are the recent raw data; Deps.Experience, the switch for the experience environment beside the server (status, on/off, reset, password), one named interface for a separate process the settings page controls, rather than methods on Server, which is about this server's own listeners and restart

### api_goroutines（初值 5）

意图：后台 job 起在 HTTP 层（计划 B4）。

```sh
grep -rnE '^[[:space:]]+go (a\.|func)' internal/server/api --include='*.go' | grep -v '_test\.go' | grep -c .
```

排除：`*_test.go`。计划保留 `logs.go` / `terminal.go` 的流式转发协程，目标 ≤ 2。

### api_handwritten_json_decoders（初值 4）

意图：管理 API 的 JSON 请求体只按一种方式读（[API 规范](../docs/reference/api-conventions.md#请求体)）：
`decodeJSONBody` / `decodeJSONBodyAs`（`internal/server/api/request_body.go`）拒收请求类型没有声明的键并在
`params.field` 里给出它的路径，类型不对的值同样按路径回答。handler 自己写 `json.NewDecoder` 很容易忘了
`DisallowUnknownFields`，多余的字段就被静默丢掉（GWKS-543：创建部署时表单的 `pd_mode`、`pd_roles` 被忽略，
部署成了普通单实例），即使记得，也只能回一句不带字段名的「请求体不是合法 JSON」（GWKS-548）。

```sh
grep -rn 'json\.NewDecoder(' internal/server/api --include='*.go' | grep -v '_test\.go' \
  | grep -v '^internal/server/api/request_body\.go:' | grep -c .
```

排除：`*_test.go`；`request_body.go`（helper 自身）。剩下的 4 处都不是逐字段读管理请求体：
`benchmark_validation.go` 严格解码请求里已经读出的不透明 `dataset` / `search` 文档；
`cluster_enrollment.go` 两处是集群注册监听器的证书请求（先读出一个值、再严格解码，错误统一回
`CLUSTER_REQUEST_INVALID`）；`server_versions.go` 读升级选择，自带键白名单。目标保持不升；
新的写接口用 helper。

### api_raw_request_body_reads（初值 18）

意图：补上 `api_handwritten_json_decoders` 的盲区。handler 先用 `io.ReadAll(r.Body)` 之类把请求体读成字节，再用
`json.Unmarshal` 解码，这样不经过 `json.NewDecoder`，上一项数不到，未知键同样被静默丢掉（GWKS-596 复审 #281：
镜像导入的 JSON 分支就是这样）。这里数 handler 把请求体读成字节的行：直接碰 `.Body` 的行，加上调用
`readJSONBody`（`request_body.go` 里唯一交出原始字节的 helper）的行。读成字节后的 JSON 要交给
`decodeJSONBytes` / `decodeJSONBodyBytes`（`request_body.go`）按请求体规则解码。

```sh
grep -rnE '[A-Za-z_]\.Body\b|\breadJSONBody\(' internal/server/api --include='*.go' | grep -v '_test\.go' \
  | grep -v '^internal/server/api/request_body\.go:' \
  | grep -vE '\b(resp|file|document|action)\.Body\b' \
  | grep -vE '\.Body = |\.Body == nil|\.Body != nil' | grep -c .
```

排除：`*_test.go`；`request_body.go`（helper 自身）；给请求体套上限的赋值行与判空行（它们后面那一行才是读）；
名字表明不是请求体的 `.Body`（上游响应 `resp`、批量任务的文件 `file`、报告的 `document`、AI 助手待确认改动 `action` 携带的目标接口请求体，见 ADR 0133）。`.Body` 前不限变量名，
请求写成 `req` 也数得到。api 包里不再有别的读请求体字节的 helper：原来 `provider.go` 的 `readAll(r)` 只按定义
数了 1 处，设置与 MCP 两个调用方漏数（#289 复审），已删掉，两处改走 `readJSONBody`。新加的读字节 helper 要放进
`request_body.go`，并把它的名字加进上面的模式。

剩下的 18 处都不是按字段宽松读 JSON：

- 推理模板目录 3 处（导入、评估是 YAML，官方包是 tar.gz）；
- 升级 2 处（选择走自带键白名单的 `readUpgradeSelection`，上传是归档）；
- 插件安装与升级 2 处（包流）；
- 评测 2 处（tokenizer 原始文件、JSONL 数据集）；
- `readJSONBody` 3 处：
  - `PUT /settings/{key}`（`provider.go`）：值的形状由 key 决定，逐 key 用 `decodeJSONBytes` 或按标量解码；
  - `POST /mcp`（`mcp.go`）：JSON-RPC 消息原样交给 MCP 服务器，由它回协议错误；
  - `PUT /data-retention`（`analytics.go`）：`decodeJSONBytes` 严格解码后，再用同一份字节核对字段是否给全；
- 扩展路由代理 1 处（原样转给插件）；
- 平台限额下的缩减判定 1 处（`platform_limit_reducing.go`）：判定函数读出请求体判断这次写是否在缩减，再把同一份字节放回，
  由 handler 按请求体规则严格解码；
- 镜像导入 1 处（JSON 走 `decodeJSONBodyBytes`，YAML 走自己的严格解析）；
- 存储文件上传 1 处（流）；
- 批量任务拒收后丢弃上传 1 处；
- 集群注册 1 处（同时计入上一项）。

目标保持不升；新的写接口用 helper，确需自己读字节的，JSON 部分交给 `decodeJSONBytes` / `decodeJSONBodyBytes`。

### api_route_session_violations / api_routes_unclassified / api_deps_members_unclassified / api_routes_session（初值 0 / 0 / 0 / 127，2026-12-07）

意图：[ADR 0126](../docs/adr/0126-agent-network-events-outside-control-plane-only-businesses.md) 决策 3。
管理接口的每条路由在 `internal/server/api/route_sessions.go` 里归为 `control_plane`（不读也不调用 agent 会话）、
`session_display`（只读会话状态来显示）或 `session`（调用会话或节点主机）；`Deps` 的每个成员在
`deps_sessions.go` 里归为 `none`、`read` 或 `call`。`scripts/sessionreach` 从源码里的注册语句取出路由与处理函数，
核对它们就是路由清单（`fullRouteInventory`），再在 `internal/server/api` 包内的引用图上从每条路由的处理函数与
中间件走到它到达的 `Deps` 成员：`control_plane` 不能到达 `read` 或 `call`，`session_display` 不能到达 `call`。

```sh
CGO_ENABLED=0 go run ./scripts/sessionreach            # 末尾四行 measure <键> <值>
CGO_ENABLED=0 go run ./scripts/sessionreach -route 'GET /api/v1/nodes'   # 一条路由到达的每个成员及路径
CGO_ENABLED=0 go run ./scripts/sessionreach -members   # 每个成员与它的组
```

- `api_route_session_violations`：类别被引用图打破的路由数，必须为 0。第一次就不为 0 时改代码（例如把带会话依赖的构造拆开，
  见 `deployments_usecase.go` 的 `storeDeployments`）或改类别，不调预算、不加放过名单。
- `api_routes_unclassified`、`api_deps_members_unclassified`：没有类别的路由与成员，必须为 0；
  `route_sessions_test.go`、`deps_sessions_test.go` 在 `go test` 里同样拦截，这两个键让 `make check-architecture` 的输出里也看得见。
- `api_routes_session`：归 `session` 的路由数，只降不升。新路由要归 `session` 时先看能否让它不经会话；
  确需放宽，按本文开头的格式写 `- 放宽` 行，原因写明它为什么必须调用会话（ADR 0126 决策 4：范围随分类走）。

图的规则（`scripts/sessionreach/graph.go`）：边是静态调用，以及对本包函数、方法值、闭包的任何引用；构造本包类型的值
（复合字面量、`new`、类型转换）引用它的全部方法；写进本包变量（局部变量、包级变量）与结构字段的值，从读它的地方都可到达，
写进元素（`m[k] = v`、`*p = v`）或别的包的结构字段（`t.Proxy = v`）的算作写进它所在的那个变量或字段，追不到变量又可能
带代码的写入直接报错。读一个存下的值只算它带着的代码（闭包、函数与方法值、接口值），不重新算出它的那次调用。
路由表构建时存进 `apiHandlers` 字段的闭包、构建时存在局部变量里再注册的处理函数，因此都从读它的路由可达。不按接口或函数签名展开。
整体使用一个字段（传出、赋值、类型断言）按它下面最强的组计；与 nil 比较不计。读 `apiHandlers.mux`
（在进程内重新进入路由，AI 助手与 MCP 的工具）按 `call` 计。`/v1/models` 与按 key 鉴权（`internal/server/proxy`
的 `ModelsHandler`、`authenticate`）不能到达类型为 `Tunneler` 的字段（`Proxy.hub`、`routeTable.hub`、`retryTransport.hub`）
或它的方法；`internal/server/api` 不能导入 `internal/server/hub`。这两条与路由、成员的不一致都不是预算，由
check_architecture.sh 的「agent sessions」一节直接判失败。

排除：`*_test.go`；扩展与插件的路由（`mountExtensions`、`mountDynamic` 注册，路由清单在没有扩展时取得，企业仓库按同一规则检查）。
成员表里只有 `*store.Store` 与 `*slog.Logger` 可以用 `字段.*` 整体归类（`deps_sessions_test.go` 的 `wholeTypeMembers`），
检查同时断言整体归类的类型所在的包不导入 `internal/server/hub`（ADR 0126 决策 3 的 2026-12-07 实施补记）。
同一条路由注册两次、注册语句写在检查不读的语句里（`go`、`defer` 等）、把路由器交给追不到的函数，都直接报错，不会悄悄漏掉一条路由。

初值取 2026-12-07 在 github master 8cf4369c9 之上、先把重试缓存复制移到 `ModelTransfers`、把只读 store 与模型来源的
部署服务拆出之后的第一次运行：466 条路由中 251 条 `control_plane`、88 条 `session_display`、127 条 `session`。

### store_domain_imports（初值 9）

意图：store 因替 hub 装配 `DesiredState` 而引入领域包（计划 B5）。目标 0。

```sh
grep -rnE '"gpuworks\.ai/gpuworks/(pkg/bench|pkg/topoparse|pkg/modelrepo|internal/server/imagecatalog/manifest|internal/server/monitor)' \
  internal/server/store --include='*.go' | grep -v '_test\.go' | grep -c .
```

排除：`*_test.go`。计划正文估 6；实测非测试文件共 9 处 import（`pkg/bench` 及其子包 3、
`pkg/modelrepo` 2、`pkg/topoparse` 1、`imagecatalog/manifest` 3）。`internal/server/monitor`
是监控中枢诊断阈值设置（`monitor.rules`）review 后新增的排除项，目标仍是 0——store 不得导入
`internal/server/monitor`（该设置已随 ADR 0043 删除，排除项保留）。

### agent_runtime_name_comparisons（初值 7）

意图：设备后端（`internal/agent/gpu`）与 engine 里拿运行时驱动的名字做比较。容器在某个运行时里看得到哪些设备，由
`runtime.Target.View` 回答；按名字比较的分支在新增运行时时要逐个找出来改。目标 0。

```sh
grep -rnE '(==|!=) *("(docker|nerdctl|udocker|kube|host)"|(agent)?runtime\.Driver[A-Z]|proto\.RuntimeDriver|kube\.DriverName|hostproc\.DriverName|accelerator\.Runtime(Docker|Nerdctl|Udocker|Kube|Host))|("(docker|nerdctl|udocker|kube|host)"|(agent)?runtime\.Driver[A-Z]|proto\.RuntimeDriver|kube\.DriverName|hostproc\.DriverName|accelerator\.Runtime(Docker|Nerdctl|Udocker|Kube|Host)) *(==|!=)|case .*("(docker|nerdctl|udocker|kube|host)"|(agent)?runtime\.Driver[A-Z]|proto\.RuntimeDriver|kube\.DriverName|hostproc\.DriverName|accelerator\.Runtime(Docker|Nerdctl|Udocker|Kube|Host))|(EqualFold|Contains)\(.*("(docker|nerdctl|udocker|kube|host)"|(agent)?runtime\.Driver[A-Z]|proto\.RuntimeDriver|kube\.DriverName|hostproc\.DriverName|accelerator\.Runtime(Docker|Nerdctl|Udocker|Kube|Host))' \
  internal/agent/gpu internal/agent/engine --include='*.go' | grep -v '_test\.go' | grep -c .
```

排除：`*_test.go`。同时匹配字符串字面量与三组名字常量（`proto.RuntimeDriver*`、`runtime.Driver*`、`accelerator.Runtime*`），写法包括 `==`、`!=`（名字在哪一边都算）、`case`（一行里任何位置）、`EqualFold` 与 `Contains`。剩下的在 dGPU 注入器（`engine/partition_hygon.go`、
`partition_ascend.go`）与 `engine/engine.go`、`engine/runtime_mounts.go`。

### agent_container_option_literals（初值 1）

意图：设备后端与 engine 里手写容器命令行选项（`--device`、`--gpus`、`--runtime`、`--group-add`、`--tmpfs`）。设备
后端授予的是 `runtime.DeviceGrant`，要顶替 workload 自带的哪些设置写在它的 `Replaces` 里，由各运行时驱动渲染；读
workload 自带选项用 `runtime.ParseOwnOptions`。目标 0。

```sh
grep -rnE '"--(device|gpus|runtime|group-add|tmpfs)"' internal/agent/gpu internal/agent/engine --include='*.go' \
  | grep -v '_test\.go' | grep -c .
```

排除：`*_test.go`。剩下的一处是海光 dGPU 后端的 `--tmpfs`（`engine/partition_hygon.go`）。

### vendor_name_files_outside_definitions（初值 39）

意图：在厂商定义（`internal/accelerator`）与厂商驱动（`internal/agent/gpu`）之外按名字判断厂商的生产文件数。厂商之间
的差别写在各自的定义里，别处问定义（`accelerator.Supports`、`RuntimeMismatchFor`、`RequiresDeviceSelection` 等），不比
较厂商名。新增厂商不应让这个数上升。

```sh
names=$(sed -nE 's/^[[:space:]]*Vendor[A-Za-z0-9]+[[:space:]]*=[[:space:]]*"([a-z0-9-]+)"/\1/p' internal/accelerator/vendor.go | paste -sd'|' -)
grep -rlE "accelerator\.Vendor[A-Z][A-Za-z0-9]*([^A-Za-z0-9(]|\$)|(==|!=) *\"($names)\"|\"($names)\" *(==|!=)|case .*\"($names)\"|(EqualFold|Contains|HasPrefix)\(.*\"($names)\"" internal cmd pkg --include='*.go' \
  | grep -v '_test\.go' | grep -v '^internal/accelerator/' | grep -v '^internal/agent/gpu/' | grep -c .
```

排除：`*_test.go`、`internal/accelerator/`、`internal/agent/gpu/`。匹配两种写法：厂商常量（`accelerator.VendorNVIDIA`
这样的名字，不含 `VendorBrand(`、`VendorKey(` 这类只做查询的函数调用），以及与厂商名字符串的比较（`==`、`!=`、`case`、`EqualFold`、`Contains`、`HasPrefix`）；厂商名取自
`internal/accelerator/vendor.go` 的常量（小写字母、数字与连字符），新增厂商不用改这条命令。它数的是文件，一个文件里比较几次都算一个。
kube 驱动里比较 RuntimeClass 名字的 `rc == "nvidia"` 也在数内：那是写在定义之外的厂商知识。
不匹配别的大小写的产品字样（例如解析拓扑标签时的 `"NVIDIA"`、`"NPU"`）：那是在读外部文本，不是按厂商名分支。

### udocker_vendor_inference_funcs（初值 6）

意图：udocker 驱动里判断一个 workload 是哪家厂商的函数（`isNVIDIASpec`、`isPPUSpec` 这一类）。授予带厂商名时它们读
`DeviceGrant.Vendor`；不带时（旧 agent 的落盘记录、没有选卡的 workload）从环境变量名和设备路径推断，这部分不写厂商名，上一条
预算看不见。新厂商由授予里的名字认出，不应再加一个这样的函数。目标：不增加。

```sh
grep -rhE '^func is[A-Z][A-Za-z0-9]*Spec\(' internal/agent/runtime/udocker --include='*.go' --exclude='*_test.go' | grep -c .
```

排除：`*_test.go`。

### agent_direct_exec（初值 5）

意图：agent 绕过 `runtime.Driver` 直接 `exec`（计划 B9）。目标 ≤ 1（doctor 的可注入 runner）。

```sh
grep -rn 'exec\.Command' internal/agent/app --include='*.go' | grep -v '_test\.go' | grep -c .
```

排除：`*_test.go`。注意匹配的是 `exec.Command` 前缀，`exec.CommandContext` 一并计入。

### bare_time_now_ctrl_hub（初值 14）

意图：controller / hub 时钟不可注入（计划 C1）。目标 0。

```sh
grep -rn 'time\.Now()' internal/server/controller internal/server/hub --include='*.go' \
  | grep -v '_test\.go' | grep -c .
```

排除：`*_test.go`。store 的 `time.Now().UTC()` 是写库时间戳，明确不在本预算范围内，
由 `scripts/check_time_policy.sh` 单独守护（计划 §4）。

### files_over_600（当前 7）

意图：CLAUDE.md 规定单文件 > 600 行触发拆分（计划 D1）。目标 0。

```sh
find internal pkg cmd -type f -name '*.go' ! -name '*_test.go' \
  | while read -r f; do wc -l < "$f"; done | awk '$1 > 600 {n++} END {print n+0}'
```

排除：`*_test.go`。计划 §4 声明 `internal/testenv` 与 `templateprobe` 的超长文件另行安排，
但它们是**非测试**文件，仍计入本预算（`internal/testenv/testenv.go` 755 行）；收敛时可以
在计划里显式记为取舍，但不从计数里悄悄抠掉。

- 收紧 8→7（GWKS-596 复审 #281）：评测数据集导入的上限与自测（`benchmarkDataset*Limit`、`importBenchmarkDataset`）
  从 `api/benchmarks.go` 拆到 `api/benchmark_dataset_import.go`，`benchmarks.go` 回到 600 行以下。

### milestone_named_files（初值 7）

意图：按里程碑命名的文件（计划 A12）。目标 0。

```sh
find internal pkg cmd -type f -name '*.go' ! -name '*_test.go' \
  | while read -r f; do
      basename "$f" | grep -qE '(^|[^0-9a-z])[msgp][0-9]{1,2}([^0-9a-z]|$)' && echo "$f"
    done | grep -c .
```

P0 时的命中：`internal/proto/m1.go`、`m5.go`、`internal/server/store/entities_m1.go`、
`entities_m3.go`、`entities_m6.go`、`entities_m16.go`、`entities_m18.go`。P1 已全部按内容改名，
当前 0（改名清单见计划 §3 P1 的状态段）。

### process_name_refs（初值 77）

**这是计划正文之外新增的一条预算。** 意图：过程/里程碑标签属于项目管理词汇，不是领域词汇。
生产代码里的 `M1`、`S0`、`G2`、`P3` 这类标签会随计划失效而变成误导性注释——读者无从判断
"M11 之前的过渡桥"里的 M11 是否已经发生。它们应当被替换为对**行为**的描述，或删除。
测试文件可以自由使用（测试常需要引用具体阶段的回归场景），因此不计入。

计数单位是**命中行数**：生产源码里含标签的每一行，加上文件名含标签的每个文件（记为
`<file>:0`）。范围是 `internal/`、`pkg/`、`cmd/` 的非测试 Go 文件，以及 `ui/src` 下
非 `*.test.*` 的 `.ts` / `.tsx` / `.css`。

核心模式（每行先经过下述"已知词汇消解"后再匹配）：

```
(^|[^0-9A-Za-z_])[MSGP][0-9]{1,2}(\.[0-9])?([^0-9A-Za-z_]|$)
```

文件名模式（小写）：

```
(^|[^0-9a-z])[msgp][0-9]{1,2}([^0-9a-z]|$)
```

模式设计要点：

- 两侧用 `[^0-9A-Za-z_]` 而非依赖 `\b`。`\b` 在 `M300`、`sm90`、`P40` 这类更长的
  token 内部也会成立（`M300` 中 `M3` 后面跟 `0`，`\b` 不在此处成立，但 `sm90` 的 `m9`
  两侧都是字母/数字，显式否定字符类才能可靠排除）。显式否定类同时排除了下划线，
  于是 `entities_m16` 这类**标识符内**的标签在文件名检查里仍会命中，而
  `ttft_p50` 里的 `p50` 因紧邻 `_` 与数字不会误伤（另有专门排除，见下）。
- 正文只匹配大写 `[MSGP]`，文件名只匹配小写 `[msgp]`。Go 与 UI 的实际写法是
  注释里大写（`(M18)`）、文件名里小写（`m1.go`），分开处理可显著降低噪声。
- 小数位 `(\.[0-9])?` 用于捕获 `M16.5` 这种带小数的阶段号。

排除清单（false positive），全部在 `neutralize_known_tokens()` 中实现——做法是先把已知
的合法 token 替换成占位符，再跑主模式，这样同一行里若另有真标签仍会被抓到：

1. **百分位**：`P50` / `P75` / `P90` / `P95` / `P99` 及其小写 `p50` 等。
   出现在 `pkg/bench/metrics`、`api/preflight.go`、`api/benchmark_curve.go`、
   `agent/app/netprobe.go`、`ui/src/pages/evaluations/**` 的指标名与 JSON 键里。
   这是性能统计词汇，与阶段无关。
2. **SVG path 数据**：形如 `d="M12 2.5a9.5 …"` 的属性值。SVG 路径命令字母恰好包含
   `M`（moveto）后跟坐标。命中于 `ui/src/components/VendorLogo.tsx`。
   排除方式是整体替换 `d="[Mm][0-9]…"` 属性值。
3. **base64 数据 URI**：`data:image/png;base64,…` 的载荷是任意字母数字串，必然偶然命中。
   命中于 `ui/src/components/vendorAssets.ts`。
4. **udocker 的 P1 执行模式**（路径限定 `internal/agent/runtime/udocker/**` 与复刻该模式的 `internal/agent/runtime/runveil/**`）：
   udocker 的 PRoot 执行模式官方名称就叫 `P1`（`udocker setup --execmode=P1`），
   是外部工具词汇。仅在该目录下排除，其他目录的 `P1` 仍视为阶段标签。
5. **Tesla P40 显卡型号**（路径限定 `internal/testenv/cloudprovider/**`，2026-09-25 新增）：
   `P40` 是 compshare 容量 API 要求的 GpuType 原样拼法（`case "P40"`，代码不可改写），
   属外部硬件目录词汇。仅在该包（云厂商目录的唯一映射地）排除，做法与第 4 条相同。
6. **Apple silicon 芯片代际**（路径限定 `internal/accelerator/identity.go`、`internal/agent/gpu/apple*.go`、
   `internal/server/hardwarecatalog/catalog.go`，2026-10-14 新增）：Apple 把芯片代际命名为 `M1`…`M6`
   （`Apple M4 Pro`），统一内存名单、探测器解析的 SoC 名和硬件目录都须原样拼写。属外部硬件词汇，
   仅在建模 Apple 硬件的这几个文件排除，做法与第 5 条相同。

**硬件型号的处理**：`M300`、`P40`、`P100`、`M40`、`M60`、`T4`、`A100`、`sm90` 等加速卡与
架构名不需要额外排除项——`[MSGP][0-9]{1,2}` 后必须紧跟非字母数字，三位数的 `M300` /
`P100` 天然不匹配；`T4`、`A100` 的首字母不在 `[MSGP]` 里；`sm90` 的 `m9` 左侧是字母 `s`，
被否定字符类挡掉。当前仓库的 `internal/server/hardwarecatalog` 与 `internal/server/estimate`
下确实一条都不命中，已实测确认。若将来引入 `P4`、`M60` 这类两位数以内的 NVIDIA 老型号，
应按第 4 条的做法加**路径限定**的排除项（限定到硬件目录），而不是放宽主模式。
第 5 条正是该预案的首次落地：`P40` 作为 compshare 目录拼法进入 `cloudprovider` 时，
未调预算、未改正则，只加了路径限定的排除项。

P0 时 77 条命中的分布：`internal/server/store` 19、`internal/proto` 16、`internal/server/api` 12、
`internal/agent` 9、`internal/server/hub` 5、`ui/src` 3、`internal/server/deploy` 3、
`internal/server/controller` 3、`internal/server/scheduler` 2、`internal/server/app` 2、
`internal/templateprobe` 1、`internal/server/proxy` 1、`internal/server/modelmeta` 1。
其中 7 条是文件名命中，与 `milestone_named_files` 有意重叠：后者只数文件，前者数所有引用，
两者一起归零才算这类问题真正消失。

**P1 已归零（当前 0）。** 70 条正文命中全部改写为对行为的描述（例如
`// Hub integration (M1).` → `// Hub integration.`；
`// v1 ships a docker driver (M1); udocker (M3) implements the same interface.` →
`// The docker, udocker and nerdctl drivers all implement the same interface.`），
7 条文件名命中随文件改名消失。**没有新增任何排除项，也没有放宽正则**——
`neutralize_known_tokens()` 与 P0 时逐字相同，本文的排除清单（百分位、SVG path、base64、
udocker 的 P1 执行模式）四条不变。

### dto_test_lines_min（初值 81，方向 min）

意图：`dto` 包 1012 行源码只有 81 行测试，CLAUDE.md 的"字面 wire JSON round-trip"要求未兑现
（计划 C2）。这是唯一的下限项，只允许上升；计划 P5 的目标是 ≥ 600。

```sh
cat internal/server/api/dto/*_test.go | grep -c ''
```

用 `grep -c ''` 而非 `wc -l`，这样最后一行即使没有换行符也计入。

### store_text_columns（初值 74，2026-10-01 → 70（镜像目录四个适配声明列删除，迁移 115）→ 72（计量扩到注释声明 JSON 的定长列）→ 73（`inference_specs.image_sources`，迁移 133）→ 75（`gpus.foreign_processes`，迁移 146）→ 76（`nodes.accelerator_vendors`，迁移 156）→ 81（`inference_specs.pd_roles` 与 `manual_command`，迁移 220）→ 82（`inference_specs.docker_args`，迁移 220））

意图：持久化默认用带类型的列/表，JSON 只做整体读写的不透明快照（ADR 0032）。能装 JSON 的列是把 schema
藏进 Go 代码的入口，所以按行数设上限。新增这样的列必须上调本项，并在放宽记录里写明
为什么不能是带类型的列。

计数对象是 store 非测试文件里带 `gorm:"` 标签的结构体字段行，满足任一条件即计入：

- 标签里有 `type:text`；
- 字段的注释声明了 JSON：同行 `//` 注释里，或紧挨着的上一行注释里，出现单词 `JSON`（区分大小写，
  前后不是字母）。这一条把 `size:` 定长却装 JSON 的列算进来。

```sh
find internal/server/store -type f -name '*.go' ! -name '*_test.go' | sort \
  | xargs awk 'FNR == 1 { prev = "" }
      { own = ""; if (index($0, "//") > 0) own = substr($0, index($0, "//"))
        above = (prev ~ /^[[:space:]]*\/\//) ? prev : ""
        field = ($0 ~ /^[[:space:]]+[A-Za-z_][A-Za-z0-9_]*[[:space:]]+[^\/]*`[^`]*gorm:"/)
        json = (own ~ /(^|[^A-Za-z])JSON([^A-Za-z]|$)/ || above ~ /(^|[^A-Za-z])JSON([^A-Za-z]|$)/)
        if (field && ($0 ~ /type:text/ || json)) print ((own != "" || above != "") ? "documented" : "undocumented") "\t" FILENAME ":" FNR
        prev = $0 }' \
  | grep -c .
```

脚本里这段 awk 是 `store_json_column_lines()`，`store_text_columns_undocumented` 读同一份列表。

ZStack Cloud 接入增加 `CloudHost.Snapshot`，上限从 73 调整到 74：该列整体保存安装时的
`provider/zstack/cloud/inventory.CloudResource` 发现快照，不按内部字段执行 SQL 查询；其用途是保留外部资源
的原始快照，当前资源可用性仍通过 Cloud API 实时查询。字段注释声明归属类型。

排除：`*_test.go`。迁移文件里的历史形状结构体照常计入：它们同样是表上真实存在过的列。

2026-10-17 从 75 到 76 是新增列 `nodes.accelerator_vendors`（`Node.AcceleratorVendors`，`type:text`，
`// JSON []proto.AcceleratorPresence`）：agent 最近一次上报的、主机 PCI 总线上每个厂商的卡数与型号（含节点正在管理的
那家），供操作员在一机多厂商的主机上选择节点管哪家的卡。每次上报整体替换、读时整体读出画下拉框，数据库从不按其内容
查询、排序或关联；拆成带类型的表，1000 节点里几乎每台都只有一家，却要每次状态上报多写一张表。

2026-10-08 从 72 到 73 是新增列 `inference_specs.image_sources`（`InferenceSpecRow.ImageSources`，`type:text`，
`// JSON []string`，ADR 0038）：模板为自己的镜像声明的更多拉取地址，有序、整体读写，和同一行的 `args`、`entrypoint`
一样只是 spec 投影的一部分，数据库从不按其内容查询、排序、关联或局部更新，拆成带类型的表只会让每次读模板多一次
关联。归属类型是 `inferencecatalog.InferenceSpec.ImageSources`。

2026-10-01 从 70 到 72 不是新增列，是计量变宽后数到的两个已有定长列：`instances.gpu_indexes`
（`Instance.GPUIndexes`，`size:64`，`// JSON []int`）与 `instances.ports`（`Instance.Ports`，`size:128`，
`// JSON []int`），都在 `internal/server/store/entities_deployment.go`。本键是本 MR 新增的，基线里没有它，
所以不需要 `# raised:`。

盲区（归 review）：

- 定长字符串列装 JSON、注释却没写 `JSON`（例如只写「列表」或干脆没有注释）——脚本无从知道它装的是 JSON。
- 注释写在字段上方两行以外、或用 `/* */` 写的，不计入。
- 其他能装 JSON 的写法：`type:` 取 `text` 以外的值（`TEXT`、`json`、`longtext`），或 GORM 的
  `serializer:json`。目前 store 里一处都没有。

调整记录（原 `scripts/arch-constraints.txt` 行尾注释，原文照录；新的放宽按文首规则写 `- 放宽` 行）：

- `store_text_columns`（限额 83 时）：raised: inference_specs.dirs is the typed []deploy.ManagedDir (inferencecatalog.InferenceSpec.Dirs, ADR 0077) of writable directories a template spec declares; read and written whole with the rest of the spec projection and copied into the deployment snapshot, never queried, sorted, joined or updated in part, the same opaque-snapshot shape as components on that row. Earlier: inference_specs.docker_args is the typed []string (inferencecatalog.InferenceSpec.DockerArgs) of extra docker run options a template spec's engine needs; it is read and written whole with the rest of the spec projection, never queried, sorted, joined or updated in part, the same opaque-snapshot shape as args and entrypoint on the same row, where a typed child table would only add a join to every template read. Earlier: inference_specs.manual_command is a shell script a template owns whole, free text like pre_start_script on the same row, never parsed by the database; inference_specs.pd_roles is the typed inferencecatalog.PDRoleShapes layout of a PD-only spec (a few integers per role), read and written whole with the rest of the spec projection to seed the deploy form, never queried, sorted, joined or updated in part, the same opaque-snapshot shape as placement and components on that row, where a typed child table would only add a join to every template read. Earlier: instances.runtime_failure is the typed proto.RuntimeFailure snapshot of a rejected pre-container launch. The observed host facts cannot be reconstructed after a node changes; it is written/read whole with Message, never queried or joined. RuntimeObservation requires a created container and cannot own this failure. Earlier: card_health_episodes.first_evidence and latest_evidence: the evidence a failing card check read, as free text in the card health message's form (accelerator.FormatHealthEvidence, bounded to 1 KiB), not JSON; vendors name different fields, so there is no fixed set of typed columns for it; earlier: nodes.accelerator_vendors (proto.AcceleratorPresence list), every vendor whose cards are on the host's PCI bus as the agent last reported it, so the operator can choose which the node manages; it is replaced whole on each report and read whole to draw the choice, never queried, sorted or joined, and a typed table would cost a write per vendor on every status report of a 1000-node fleet that nearly always has one; gpus.foreign_processes, the compute processes somebody outside the platform is running on a card (proto.CardProcess), reported whole by the agent and read whole to show who holds it; the verdict asks only whether it is empty (GPU.HeldOutsidePlatform), the database never queries into it, and a typed table would add a join to every card read of a fleet that mostly has none; inference_specs.image_sources (ADR 0038), the ordered list of further pull references a template declares for its image; it is read and written whole with the rest of the spec projection and never queried, sorted, joined or updated in part, so a typed table would only add a join to every template read; same opaque-snapshot shape as args and entrypoint on the same row; CloudHost.Snapshot preserves the complete installation-time CloudResource inventory, read and written as one opaque snapshot rather than queried by its fields

- 放宽 `store_text_columns` 83→84（GWKS-761）：`pstate_action_restriction.allow`（`pstate.ActionRestriction.Allow`，Go 类型 `pstate.ActionSet`）是 ADR 0101 决策 5 规定的存储形式：一行动作收紧允许的动作名，排好序，整体读写，数据库从不按其内容查询、排序、关联或局部更新；行本身（所有者、租户、账号、命名空间）是带类型的列；回落条件：允许集合改为带类型的子表时（需要修订 ADR 0101 决策 5）删去这一列，降回 83

### store_text_columns_undocumented（初值 0）

意图：每个计入 `store_text_columns` 的列都要在注释里写明唯一的归属 Go 类型（`包.类型`，store 不能
import 的包只写在注释里），或写明是自由文本 / 密文。脚本只能检查「有注释」，注释内容是否写对归 review。

```sh
# 与 store_text_columns 同一段 awk（store_json_column_lines），只数没有注释的行：
... | grep -c '^undocumented'
```

排除：`*_test.go`。同行带 `//` 注释，或上一行是注释行（多行注释块写在字段上方的写法），都算有注释。
因注释声明 JSON 而计入的定长列天然有注释，所以实际能让本项变红的只有没有注释的 `type:text` 列；
两项读同一份列表，是为了「什么算一列」只有一个定义。

### store_sql_json_lines（初值 2）

意图：SQL 不按 JSON 列的内部字段查询、排序、关联或局部更新；需要看进 JSON 时在领域包里用归属类型
解码（ADR 0032）。计数单位是**行数**：已豁免的文件里再多写一行这样的 SQL 同样会超限。

```sh
find internal/server/store -type f -name '*.go' ! -name '*_test.go' | sort \
  | grep -v '/migration[^/]*\.go$' \
  | xargs grep -nE "json_[a-z_]+[[:space:]]*\(|instr[[:space:]]*\(|->>?[[:space:]]*('|\?|[0-9])" \
  | grep -vE '^[^:]+:[0-9]+:[[:space:]]*//' | grep -c .
```

脚本里这段是 `store_sql_json_hits()`。匹配三类：

- SQLite JSON 函数调用：`json_` 开头的函数名后跟 `(`，覆盖 `json_extract`、`json_valid`、`json_type`、
  `json_each`、`json_tree`、`json_set`、`json_insert`、`json_array_length` 等全部 JSON1 函数；
- `instr(`：对 JSON 文本做子串匹配的老写法；
- `->` / `->>` 运算符，后跟引号路径（`data->'$.state'`）、绑定参数（`->>?`）或数字下标。箭头后跟别的
  不算：`internal/server/store/benchmark.go` 的错误文案 `"%q -> %q"` 就是这样排除的。

**注释行不计入**：整行以 `//` 开头的行不能执行查询，计入只会逼人删解释性注释；同一行代码后面带的
注释照常计入。一行里有几处调用都只算一行。

排除：`*_test.go`；`migration*.go`（迁移按定义要改写已有数据，改写 JSON 列的内部形状只能在 SQL 里做）。

初值 2 是 `internal/server/store/instance_timeline.go` 里 `eventFoldKey` 的两行：

- 第 32 行 `CASE WHEN json_valid(data)`；
- 第 33 行 `THEN COALESCE(json_extract(data,'$.state'),'') || char(31) || COALESCE(json_extract(data,'$.phase'),'')`。

时间线折叠用它们取历史事件行的 `$.state` / `$.phase`，只对 retention 尚未淘汰的旧行起作用，淘汰后连同
折叠 SQL 一起删除（`todo.md`），本项降到 0。

盲区（归 review）：对 JSON 列做 `LIKE '%"key":"v"%'` 的文本匹配与普通的 `LIKE` 查询在正则上无法区分，
本项不数它；评审时看到对 JSON 列的 `LIKE` / `=` / `GLOB` 比较，按 ADR 0032 第 4 条改成在领域包里解码。

### edition_branches（初值 0，2026-11-16）

意图：开源代码只**显示**版本类型（edition），不按它分支。不同版本在行为上的差异由单独构建的服务端通过
扩展点提供，开源树里不出现「如果是某个版本就……」的判断。

```sh
find internal pkg cmd -type f -name '*.go' ! -name '*_test.go' | sort \
  | xargs grep -nE 'version\.Edition[[:space:]]*(==|!=)|(==|!=)[[:space:]]*version\.Edition|switch[[:space:]]+version\.Edition' \
  | grep -vE '^[^:]+:[0-9]+:[[:space:]]*//' | grep -c .
```

脚本里这段是 `edition_branch_hits()`。匹配：与 `version.Edition` 的 `==` / `!=` 比较（两种操作数顺序）与
`switch version.Edition`（一个 switch 计一处，其下每个 `case` 都在内）。整行注释不计入。

排除：`*_test.go`（测试可以断言版本字符串）。初值 0：引入时 `version.Edition` 尚不存在。

盲区（归 review）：先把 `version.Edition` 赋给局部变量再比较、或经函数包装后比较，正则看不到；
评审时看到按版本类型取值的分支，一律改成扩展点。

---

### kv_backend_id_literals（初值 0，2026-11-16）

意图：KV 卸载后端（[ADR 0069](../docs/adr/0069-kv-offload-backends.md)）只是 `internal/server/kvbackend` 的一行
加适配器里的一个渲染函数；后端 id 若以字面量出现在别处（Go 的 `== "lmcache"`、TS 的卡片判断），就是把
本应由注册表下发的规则又写了一遍。计数单位是**行数**。

```sh
{
  grep -rnE '"(lmcache|mooncake_store|hicache)"' internal pkg cmd --include='*.go' \
    | grep -v '_test\.go' | grep -v '^internal/server/kvbackend/' \
    | grep -v '^internal/server/deploy/kv_render_'
  grep -rnE "['\"](lmcache|mooncake_store|hicache)['\"]" ui/src --include='*.ts' --include='*.tsx' \
    | grep -v '\.test\.'
} | grep -c .
```

排除：测试文件；`internal/server/kvbackend/`（后端目录本身）；`internal/server/deploy/kv_render_*.go`
（各后端的引擎配置渲染）。名单里是已规划的三个后端 id，新增后端时把它的 id 加进正则。

---

### feature_key_literals_in_core（初值 0，2026-11-18）

意图：功能键属于声明它的包（安装包清单里的 `features`，或单独构建的 server 编进去的模块声明），
功能门本身不解释任何键（`internal/server/featuregate` 包注释）。核心代码一旦用字面量点名某个键
（`Require("acme.backup", …)`），社区代码路径就开始依赖一个它并不拥有的功能，这正是“社区代码路径
从不查询功能门”要防的。计数单位是**行数**。

```sh
key='"[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*){0,2}"'
{ grep -rnE "(featuregate\.Key\(|\.(Require|Admit|Access|Declared|Availability)\()${key}|featuregate\.Key[[:space:]]*=[[:space:]]*\"|Feature:[[:space:]]*${key}" \
    internal cmd --include='*.go' | grep -v '_test\.go:'
  grep -rlE '"gpuworks\.ai/gpuworks/internal/server/featuregate"' internal cmd --include='*.go' | grep -v '_test\.go$' \
    | xargs -r grep -nHE "(^|[^A-Za-z0-9_])Key:[[:space:]]*${key}"; } | grep -c .
```

覆盖五种写法：把键形字面量直接交给功能门的方法、`featuregate.Key("…")` 转换、给
`featuregate.Key` 常量赋字面量、路由或控制台入口的 `Feature: "…"`，以及导入了 `featuregate` 的文件里
功能声明的 `Key: "…"`（`featuregate.Feature{Key: …}`，字面量常单独成行，所以按文件而不按同一行匹配）。
`Feature: "…"` 不限定所属结构体（多行字面量里看不到结构体名）：别的结构体的 `Feature` 字段若写了键形字面量也会计入，
到时把该处改为常量或在此登记排除。排除：测试文件（功能门与
推送状态的测试要构造键）。看不到的：先赋给普通 `string` 变量再转换的键；这种写法在评审里拦。

### published_tags_outside_grammar（初值 121，2026-11-25）

意图：内置镜像的 tag 一律是 `<backend><框架版本>[-<型号>]-<engine><版本>-rN`，文法只有一份
（`cmd/gpuworks-image-manifest` 的 `releaseTagPattern`）。镜像目录里已经有 121 个不合文法的存量 tag
（裸 `<id>`、`-<arch>-slotN`、`-rN-<arch>` 等），它们已经在用户的目录里，不能改名也不能删。生成器对写进
目录的 tag 逐条过文法：不合文法的条目必须在 `build/runner-images/matrix.yaml` 的 `legacy_tags` 里写
`legacy_reason`，否则 `make image-manifest` 失败；合文法的条目写了 `legacy_reason` 同样失败。所以声明的
条数就是例外的条数。这条预算让例外只减不增：新 tag 取合规的名字，不是再加一条声明。计数单位是
**`legacy_reason` 出现的次数**。

```sh
grep -v '^[[:space:]]*#' build/runner-images/matrix.yaml | grep -o 'legacy_reason' | grep -c .
```

按出现次数而不按行首的键来数，YAML 换一种写法（流式 `{…}`、加引号的键）也照样计入。排除：整行注释。
会多计的：`note` 等其他字段的正文里提到 `legacy_reason` 这个词；改正文，不调预算。看不到的：用 YAML
锚点与合并键（`<<: *x`）把一条声明复用到多个条目；矩阵里不用这种写法，评审里拦。发布脚本
（`build/runner-images/tag_check.py`）读的是同一份声明，不另有名单。

### pushstate_kind_refs_outside_descriptors（初值 0，2026-12-02）

意图：推送表的每个种类在 `internal/server/pushstate` 里只有一份描述（`kind_<种类>.go`，
[ADR 0084](../docs/adr/0084-extension-levels-and-table-kind-registry.md) 决策 5）：谁能推、行能点名什么、
规范形式、带类型的行与读回、编译、合并、时间线、覆盖与宽限都写在描述里。包里其余的文件只经描述读种类，
不点名任何种类；加一种表是加一份描述和执行它的钩子，不是在框架里再加一个分支。计数对象是种类常量
`extapi.Kind*` 与表体类型 `extapi.<名>V<版本>`（如 `extapi.NodeHoldsV1`），单位是**引用次数**（同一行引用两次算两次）。

```sh
grep -rnoE 'extapi\.(Kind[A-Z][A-Za-z0-9]*|[A-Z][A-Za-z0-9]*V[0-9]+)\b' internal/server/pushstate --include='*.go' \
  | grep -v '_test\.go:' | grep -vE '^internal/server/pushstate/kind_[a-z0-9_]+\.go:' | grep -c .
```

不只数 `switch` 的分支，`sortedParts(extapi.KindNodeHolds, …)`、`ownerKind{owner, extapi.KindAvailability}`
这类实参与 map 键、`t.(*extapi.NodeHoldsV1)` 这类类型断言一样计入。排除：测试文件（测试要构造各种表）；描述文件 `kind_*.go` 本身。
看不到的：先把种类名赋给别的常量或写成字符串字面量（`"node_holds"`）再用，这种写法在评审里拦；框架调用某个种类自己的函数
（如 `combineHoldsLocked`）也不在 grep 里，由 `pushstate` 的 `TestTheFrameworkNamesNoKindCode` 按语法树拦住：描述文件以外的文件
不得引用描述文件里声明的任何名字（`kinds.go` 登记描述变量除外）。

### count_limit_dimensions_outside_definition（初值 0，2026-12-07）

意图：计数上限的维度（`cards`、`gpu_memory_mib`、`deployments`）连同每一维怎么数，只在 `internal/server/countlimit`
里定义一次（[ADR 0102](../docs/adr/0102-count-limits-and-resource-scope.md)）：别处从名字解析出维度，或从上限里读出维度，不点名某一维。
加一维是在这个包里加它的定义与数法，不是在推送状态、规划、controller 或 API 里各加一个分支。计数对象是维度常量的引用，
以及按字符串点名维度的比较或复合字面量字段，单位是**引用次数**。

```sh
grep -rnoE 'countlimit\.(Cards|GPUMemoryMiB|Deployments)\b|\bDimension(:| ==| !=) *"[a-z_]+"' internal pkg cmd --include='*.go' \
  | grep -v '_test\.go:' | grep -v '^internal/server/countlimit/' | grep -c .
```

排除：测试文件（测试要构造各维的上限）；`countlimit` 包本身。看不到的：把维度名先赋给别的常量再比较，这种写法在评审里拦；
线格式 `pkg/extapi` 不列维度，推送的未知维度由 `pushstate` 的描述经 `countlimit.ParseDimension` 拒绝。

### role_checks_outside_ceiling（初值 22，2026-12-03 降到 2）

意图：哪种角色能做什么只由核心的角色上限回答（`internal/server/auth/action_ceiling.go` 的 `RoleCeiling`，
[ADR 0101](../docs/adr/0101-action-authorization.md) 决策 3、4）；其余调用方问上限（`auth.Claims` 的 `May`、`Ceiling`、
`PlatformAdministrator`），或用 `store.User` 上定义存储角色的两个方法 `IsAdmin` 与 `IsLocalAdmin`。计数对象是
`internal/server/**` 生产代码里把角色（名字以 `role`/`Role` 结尾的变量或字段，如 `c.Role`、`userRole`）与管理员角色（字面量 `"admin"`，或名字以 `RoleAdmin`、`AdminRole`/`adminRole` 结尾的常量）比较的行：`==`、`!=`、`switch` 的 `case` 分支与 `strings.EqualFold`，单位是**行**。

```sh
grep -rnE '\b[A-Za-z_.]*[Rr]ole *(==|!=) *("admin"|[A-Za-z_.]*([Aa]dminRole|RoleAdmin)\b)|("admin"|[A-Za-z_.]*([Aa]dminRole|RoleAdmin)) *(==|!=) *[A-Za-z_.]*[Rr]ole\b|\bcase +("admin"|[A-Za-z_.]*([Aa]dminRole|RoleAdmin))( *,[^:]*)? *:|EqualFold\([^)]*[Rr]ole[^)]*, *("admin"|[A-Za-z_.]*([Aa]dminRole|RoleAdmin))\)|EqualFold\( *("admin"|[A-Za-z_.]*([Aa]dminRole|RoleAdmin)) *,[^)]*[Rr]ole[^)]*\)' internal/server --include='*.go' \
  | grep -v '_test\.go:' | grep -v '^internal/server/auth/action_ceiling\.go:' | grep -c .
```

排除：测试文件；上限函数自己的文件。初值 22：ADR 0101 数到的 20 处（`api` 14 处，`proxy/playground.go` 2 处，
`pluginbridge/forward.go` 1 处，store 3 处），加上 `app` 里经本地常量 `adminRole` 比较的 2 处（谁看得到管理员横幅与插件健康横幅）；
上限函数替换角色判断后为 2：只剩 `store.User.IsAdmin` 与 `IsLocalAdmin`。只数与管理员角色的比较，
所以聊天消息的 `role`（`"user"`、`"assistant"`）、集群成员的 `"voter"`、部署组件的 `"primary"` 不在内。看不到的：
先把角色读进名字不以 role 结尾的变量（如 `admin := c.Role; if admin == …`），或 `switch` 的分支值是别的名字，这种写法在评审里拦；store 的 SQL 里按
`role = 'admin'` 过滤的两处（`cluster_admission.go` 核对签发邀请的人是管理员，`user_identities.go` 数剩下的本地管理员）
是查询条件，不是 Go 的比较，不在计数之内，它们在 ADR 0094 第 3 步按租户收窄。

---

## 依赖方向检查

`check_architecture.sh` 除预算外还执行计划 §5.3 的依赖方向检查。这些**不是预算**，
是结构规则，违反即失败：

- 叶子包 `inferenceapi`、`messages`、`placement`、`acquisition`、`chipmatch`、`partitioncap`
  不得 import `internal/server/store`；
- `api` 与 `controller` 互不 import；
- `pkg/**` 不得 import `internal/**`；
- `internal/agent/**` 不得 import `internal/server/**`；
- `internal/proto` 不得 import 本仓库任何包；
- `internal/server/kvbackend` 是叶子包，本仓库内只许 import `internal/accelerator`、`internal/engines`
  与 `internal/server/pdmode`（它只是一张后端描述表，渲染与门禁在 `internal/server/deploy`）；
- `internal/server/storageremount`（按需重新挂载的判定与逐节点并行调用，ADR 0116）不得直接 import
  `net/http`、`api`（含 `api/dto`）与 `store`：节点事实经它声明的窄接口读入，HTTP 映射留在 `api`；
- `internal/server/distribution`（发布通道客户端，CLI 升级与 api 共用）不得 import 本仓库任何包，
  免得 `selfinstall` 经由它依赖到 server 其余部分（ADR 0040）；
- `internal/server/proxyproto`（PROXY protocol 的解析器、来源列表与监听器）不得 import 本仓库任何包：
  `serverconfig` 是叶子，要 import 它校验 `proxy_protocol_from`，它再依赖本仓库就会把 server 带进
  `selfinstall`（ADR 0117）。

**公开线格式模块**：`pkg/extapi`（插件与 server 之间的线格式）是自带 `go.mod` 的嵌套模块，根目录的
`go list ./...` 进不去，所以脚本的「public wire module」一节单独硬性检查（违反即失败，不是预算）：

- 在 `pkg/extapi` 里 `go list -e -deps -test ./...` 列出的非标准库包只有它自己（含测试）：只用标准库；
- `pkg/extapi/go.mod` 没有 `require`/`replace`，`go` 行与根 `go.mod` 相同；
- 根 `go.mod` 有 `replace gpuworks.ai/gpuworks/pkg/extapi => ./pkg/extapi`；
- 黄金文件清单 `pkg/extapi/testdata/golden/SHA256SUMS` 只增不改：基线提交（与预算比较同一个基线）里的每一行
  必须原样留在当前清单里；解析不出基线时打印 NOTE 跳过。已发布的黄金文件改了或删了，就是改了冻结的线格式，
  应当新增版本目录。

`make test-extapi`（`make test-unit`、两条 CI 流水线都会调用）负责它的 gofmt、vet 与测试；`make vet` 也
vet 这个模块。

**当前豁免**：`inferenceapi` 与 `partitioncap` 今天确实 import 了 store（计划 B7、B6），
计划在 store 边界阶段切断。脚本用 `LEAF_STORE_WAIVED` 按包名豁免并打印 `WAIVED`，
这样规则仍能拦住**新**的叶子包伸手够 store。豁免是双向的：某个包不再 import store 时，
脚本会**失败**并要求把它从豁免名单里删掉，避免豁免长期挂着变成死条目。

`internal/proto` 那条只匹配 import 列表，绝不匹配包自身的 import path——否则
`./internal/proto` 会因为自己的路径里含 `gpuworks/` 而永远"违规"。

### ADR 0067 guards（初值均为 0）

意图：失败、拒绝与检查结果以「码 + 参数」表达，不以英文散文表达，也不让下游再去解析散文
（[ADR 0067](../docs/adr/0067-runtime-outcomes-as-codes.md)）。五个键都只许保持 0；实测命令即
`scripts/check_architecture.sh` 中同名的 `*_hits` 函数，非测试 Go 文件。另有一条不走预算、由
`make i18n-check` 直接拦截的规则：`internal/proto`、`internal/server/messages` 中的每个 UPPER_SNAKE
常量，以及别处名为 `Error…`/`Warning…`/`Failure…`/`Reason…`/`Code…` 的 UPPER_SNAKE 常量，都必须在
`ui/src/i18n/locales/{en,zh}` 中有文案。

#### error_text_classification

按错误文本判断类别：`strings.Contains/HasPrefix/Cut…` 作用于 `err`/`msg`/`message`/`detail`/`reason`/
`stderr`/`output`，`err.Error() ==`，`switch x.Error()`，以及对 `.Error()` 的正则匹配。仓库自己产生的
error 一律用 `errors.Is/As`。排除的是**调用外部系统的适配器**，每个文件只在那里按文本识别并当场转成
哨兵或码：

| 文件 | 包装的外部系统 |
|---|---|
| `internal/agent/modelfetch/retry.go` | Go net/http 的 HTTP/2、TLS 错误（类型未导出） |
| `internal/agent/runtime/docker/cli_answers.go` | docker CLI 的输出 |
| `internal/agent/slurm/node_state.go` | `scontrol show node` 的 Reason 文本（Slurm 没有给「GPU 数少于配置」的结构化码），当场转成 `proto.SlurmNode*` |
| `internal/server/logstore/query.go` | glebarez SQLite 驱动的 FTS5 语法错误（只给通用 SQLITE_ERROR） |
| `internal/server/uxstore/query.go` | 同一驱动的 "no such table" |
| `internal/server/provider/compshare/api_error.go` | CompShare（UCloud）API 的错误消息 |
| `internal/server/provider/vast/vast.go` | vast.ai 绑定 SSH 公钥的 "already associated" |
| `internal/server/provision/ssh_failure.go` | x/crypto/ssh 未导出类型的认证耗尽错误 |
| `internal/server/provision/install_command.go`、`probe.go` | 远端主机上安装/探测命令的标准输出 |
| `internal/server/inferencecatalog/package_tolerant.go` | gopkg.in/yaml 的解码错误：只取第一行作为跳过原因，不据此分类 |
| `internal/server/hub/benchmark_failure_code.go` | 老 agent 的评测失败消息（混合版本集群的长期读入边界） |
| `internal/server/store/instance_runtime_failure.go` | 老 agent 端口拒绝的消息前缀（同上） |
| `internal/testenv/cloudprovider/aliyun_api.go`、`aliyun_infra.go` | 阿里云 ECS 的锁定原因与错误码（测试 harness） |
| `internal/integrationtest/fleet/gateway.go` | 去掉网络错误里的端口以归并报告行，不做分类（测试 harness） |

不匹配正则、但同样只在适配器里识别文本的还有 `runtime/nerdctl/cli_answers.go`、`runtime/pull_failure.go`、
`expose/stream.go`、`storagemount/classify.go`、`autodl/api_answer.go`、`hub/rpc_remote_error.go`。

#### instance_failed_without_reason

不经结构化原因就把实例置为 `failed`：`State: proto.InstFailed`、`SetInstanceState(…InstFailed)`、
`reportState(…InstFailed)`、`Update("state", InstFailed)`，以及按消息前缀判断端口拒绝。agent 侧唯一入口是
`internal/agent/engine/runtime_failure.go` 的 `reportFailed`（排除），server 侧唯一入口是
`store.SetInstanceFailed`（以参数传 `proto.InstFailed`，模式不匹配）。

#### gateway_error_bypass

绕过网关码表写错误：`proxy` 包里的 `writeErr(`、`"gpuworks_proxy"` 类型字面量、API/网关/hub/batch 里的
`http.Error(`、server 里手写的 `{"error":` JSON。排除：`api/security_headers.go`（非 `/api` 路径的纯文本
分支）、两个写入器本身（`messages/http.go`、`api/responses.go`）、`api/inference_templates_official.go`
（参数键恰好名为 `error`）。

#### legacy_check_vocabulary

检查结果的旧词与字面量：`DoctorFinding`/`CardCheck` 字面量里写死的状态/码/id 字符串、`DoctorLevel`、
`accelerator.Check*`、卡检查的 `"pending"`、provision/provider 的 `ok|error|passed|failed|skipped`、
`InstallCheck` 副本、部署诊断的 `passed|failed|blocked|unknown|pending|not_applicable`、节点诊断的
`info|incomplete|completed|unavailable`。排除：`internal/proto/check_compat.go`，老 agent 旧词的唯一读入边界。

#### console_unlinked_code_packages

`make i18n-check` 不要求其码有核心 locale 文案的包必须不被 `cmd/gpuworks`、`cmd/gpuworks-agent` 链接。
当前包括 `internal/templateprobe`（目录维护者 CLI 的英文诊断）与 `internal/testenv/extplugin/fakeplugin`
（测试专用的第三方插件程序，故意发出合成的插件自有通知）。计数是这两个二进制依赖图里出现这些包的次数。
一旦控制台要展示这些码，就从 i18n-check 的排除表里删掉它并补文案，而不是放宽这条预算。
