# ADR 0135：账号有显示名；连接器可以只为已链接的身份完成登录

日期：2026-12-07 · 状态：提议中（补充 [ADR 0085](0085-external-identity-connectors.md) 决策 4、5、6；租户规则按 [ADR 0094](0094-tenant-as-ownership-scope.md) 决策 9；账号写入的记录与 [ADR 0104](0104-audit-events.md) 分工）

## 背景

账号只有用户名。用户名是登录名，在租户内唯一（ADR 0094 决策 3），控制台也只用它称呼一个人。经[身份连接器](../dev/extensions.md#身份连接器)建的账号因此要在两种用户名之间选：

- 用身份源里的姓名：读得懂，但会重名，第二个同名的人登录时被 `IDENTITY_USERNAME_TAKEN` 拒绝；
- 用身份源里不变的 id（例如 `<来源>-<userId>`）：不重名，但控制台里谁也认不出是谁。

`accounts.Profile` 从 ADR 0085 起就带着 `DisplayName`，核心校验它，然后丢掉。

另一处缺口在登录的结尾。连接器校验完一个人之后，只能以 `Host.CompleteSignIn` 结尾：没有链接时，是否建账号由站点策略 `auth.external.provision` 决定（ADR 0085 决策 5）。可是一个连接器的可用性可以是只读：读照常，写被拒绝。建账号是一次写入，已链接的人照常登录则不写账号。连接器没有办法在这时只让已链接的人登录、不建新账号。`auth.external.provision: existing` 做不到这一点：它对整台服务端的所有连接器生效，改它还要改 `server.yaml` 并重启。

## 决策

1. **显示名是账号上一个可选的、给人看的名字。**
   - 新列 `users.display_name`：文本，`NOT NULL`，默认空串，空就是没有。这是无法从现有数据推导的新事实：用户名是登录名，subject 是身份源的不透明 id。
   - 它不唯一，不建索引。登录、查找账号、链接外部身份、权限与任何身份判断都不读它；这些只认账号 id、用户名与 `(来源, 主体)`。它随 `users` 行属于账号的租户，不加任何唯一键（ADR 0094 决策 9.2）。
   - 显示名可以与别人的相同，也可以与别人的用户名相同，所以控制台在称呼一个账号时，也让人看得到用户名。

2. **一条规则，三条写入路径都经过它。**
   - 先去掉首尾的空白（Unicode 空白字符），之后的值须是有效的 UTF-8，不超过 128 个字符，不含控制字符。零宽连接符、方向标记这类格式字符照常接受：组合 emoji 与一些文字的正常写法要用到它们（同 ADR 0085 对 profile 显示名的规则）。
   - 去掉空白后为空，就是清除。
   - 规则只写一份，在叶子包 `internal/server/displayname`；store 的每条写入都经它。库里另有 `CHECK (length(display_name) <= 128)` 兜底。
   - 不合规则时，管理员与本人的路由回 `DISPLAY_NAME_INVALID{max}`（400）；连接器得到 `EXTERNAL_IDENTITY_INVALID`，与 profile 其余字段不合规时相同。

3. **谁来写。**
   - **管理员**：`PUT /api/v1/users/{id}/display-name`，请求体 `{"display_name": "…"}`，动作 `users.manage`，只用登录会话。账号在调用方的租户里找；别的租户的 id 回 404 `USER_NOT_FOUND`。任何账号都可以改，包括管理员和链接了外部身份的账号。后者的显示名下次目录同步时会被连接器写过。
   - **身份连接器**：经 `accounts.Profile.DisplayName`。
     - 核心建账号时写入：`SignIn` 与 `CompleteSignIn` 按 `provision: auto` 建号时，以及 `Upsert` 建号时。
     - `Upsert` 对已链接的账号，在显示名与当前值不同时写入；profile 里为空就清除。目录是这个人显示名的来源，与用户名一样。
     - 连接器不能改变管理员在控制台里的称呼（ADR 0085 决策 4）：`Upsert` 遇到管理员时保留他的显示名，不写也不报错，答复里是现存的值；改用户名仍以 `IDENTITY_PROTECTED_USER` 拒绝。不报错是因为升级后每个账号的显示名都是空的，目录给管理员带显示名的连接器不能因此每次同步都失败。存储层的写入在写入的事务里读角色，对管理员仍返回 `IDENTITY_PROTECTED_USER`，挡住读到角色之后才变成管理员的账号。
     - 登录从不改已有账号的用户名与显示名。
   - **本人**：`PUT /api/v1/auth/display-name`，请求体同上，只用登录会话，答复与 `GET /api/v1/auth/me` 相同。
     - 只对没有链接任何外部身份的账号（本地账号）开放。链接了外部身份的账号，显示名由身份源定，本人改了也会被下次同步写过，所以以 `DISPLAY_NAME_SET_BY_IDENTITY_SOURCE`（403）拒绝。这项检查在写入的事务里读链接。
     - 能不能改由 server 算出，经 `/auth/me` 的 `can_set_display_name` 下发；控制台只按它显示入口。

4. **带显示名的 DTO。**
   - `dto.User`（`GET /api/v1/users`，以及答复一个账号的写入：停用、启用、锁定、解锁、撤销 API key、设置显示名）：`display_name`，没有时为 `""`。
   - `GET /api/v1/auth/me` 与 `PUT /api/v1/auth/display-name`：`display_name` 与 `can_set_display_name`。
   - 连接器读到的 `accounts.Account`（`List` 与 `Upsert` 的答复）：`DisplayName`。
   - 不带：
     - `dto.ExternalIdentity`：它是链接，不是账号；
     - 终端会话记录的 `username`：它是开会话那一刻的登录名快照；
     - API key、批处理与基准测试的 `user_id`：控制台不在那里称呼人；
     - 用量分析的 `user_name`：改成同时给出显示名是第 3 步。
   - 控制台页头的账号菜单以显示名称呼当前用户，没有时用用户名；菜单里同时显示用户名。本人可以改时，菜单里有「显示名」一项。

5. **改动怎样记下来。**
   - 今天账号改动写 `account changed` 日志行。改显示名时 `action` 为 `display_name`：
     - 管理员与本人的改动带 `actor_user_id` 与 `target_user_id`，本人的改动两者相同；
     - 连接器的改动带 `actor_module`、`source` 与 `target_user_id`。
   - 日志行不带显示名的新值与旧值，与不记 subject 的理由相同：它是对一个人的称呼，账号已经由 id 指明。
   - ADR 0104 的审计事件实施后，三条写入各在写入的事务里追加一条事件，规则与同类账号写入相同：
     - 管理员的路由是路由事件，动作 `users.manage`；
     - 本人的改动是账号自己的事件，同 `auth.password`；
     - 连接器的改动是 `actor_kind` 为 `extension` 的事件，同 `Upsert` 的改名。
   - 事件指明账号（id 与用户名），也不带新值与旧值：账号行上就是当前值，而只追加、不能改写的链不该另存一份个人称呼的历史。本 ADR 不依赖审计的实施。

6. **只为已链接的身份完成登录。**
   - 结果与写响应分开：`Accounts().OutcomeWithoutProvisioning(source, subject, profile, handle)` 算出登录结果（`accounts.SignInOutcome`）而不写响应，编译模块的连接器以 `Host.FinishSignIn(w, r, source, outcome)` 结尾，由它写票据跳转或拒绝。不经浏览器的场合用 `Accounts().SignInWithoutProvisioning(source, subject, profile, handle)`。
   - `CompleteSignIn` 不变，它把浏览器送到以 `Accounts().Outcome(…)` 的结果调用 `FinishSignIn` 会送到的地方。不为每种登录方式各加一个 `Host.Complete…`：ADR 0094 第 3 步给 `Accounts` 加上租户（`Accounts().In(tenant)`）后，同一个 `FinishSignIn` 适用于每个租户的每种结果，不必再给每个变体配一个租户版本。
   - `FinishSignIn` 只写核心算出的结果：`accounts.SignInOutcome` 只能由 `accounts` 包造出，模块造不出票据，也造不出拒绝；结果不属于本模块认领的这个来源时（另一个来源的结果、零值结果、模块没有认领的来源），记一条错误日志，显示为不带参数的 `SERVICE_UNAVAILABLE`。
   - 不建号的结果与 `Outcome` 只差一处：`(source, subject)` 没有链接时，一律以 `IDENTITY_NOT_PROVISIONED{source}` 拒绝，不看 `auth.external.provision`。已链接的账号照常：停用与锁定照常拒绝（`USER_DISABLED`、`ACCOUNT_LOCKED`），管理员照常能登录。
   - 除了签发票据，它什么也不写：不建账号，不改用户名，不改显示名。
   - 拒绝走同一条路：拒绝 Cookie，再到登录页。`IDENTITY_NOT_PROVISIONED` 本来就在登录页能显示的封闭集合里（ADR 0085 决策 6）。它的文案改成不说「此服务器不建账号」，因为两条路都会给出它。
   - 用途：连接器的可用性为只读时，用不建号的结果，已链接的人照常登录，没有链接的人不会因此得到账号。连接器按自己读到的可用性选择用哪一个结果，核心不替它判断。
   - 插件包的连接器（ADR 0085 第 3 步）实施 `host.accounts` 的 `sign_in` 时提供同一个选择。

7. **租户。** 两个机制都在一个租户里，与账号一样：
   - 显示名的两条路由在调用方的租户里读写；
   - 连接器的写入与没有链接时的查找，在 `Host.Accounts` 绑定的租户里进行：今天是默认租户，ADR 0094 第 3 步之后是连接器的租户；
   - 没有跨租户的读，也没有新的唯一键。

## 扩展等级

- 显示名是核心账号上的 L1 事实；连接器经已有的 `host.accounts` profile 写它，契约只增不改（ADR 0085 的契约成本一条）。
- 只为已链接的身份完成登录，是 `accounts.Accounts` 上新增的结果方法加 `app.Host` 上新增的 `FinishSignIn`；`CompleteSignIn` 不变。
- 对没有安装连接器、也没有人设置显示名的 server，答复只多一个空的 `display_name` 与 `can_set_display_name`，登录行为不变。

## 取舍

- **另加显示名 vs 让用户名兼作称呼**：用户名必须唯一，人的姓名不唯一，一列做不了两件事。
- **同时存邮箱 vs 只存显示名**：今天没有任何判断或显示需要邮箱，按「只存确实需要的事实」不存。
- **登录时刷新显示名 vs 只在建号与目录同步时写**：登录时刷新会让每次登录可能多一次写入，也会让只读时的完成登录不再是只读。没有目录同步的连接器可以在完成登录之前自己调用 `Upsert`。
- **核心按回调路由的功能可用性自动不建号 vs 连接器显式选择**：一个连接器可以有几个功能，核心不知道哪一个的哪种可用性意味着「不建新账号」。显式的方法容易测试，而一直调用 `CompleteSignIn` 的连接器行为完全不变。
- **每种登录方式一个 `Host.Complete…` vs 结果方法加一个 `FinishSignIn`**：前者每加一种方式都要给 ADR 0094 第 3 步配一个租户版本；后者只需 `Accounts` 带上租户，写响应的路径只有一条。
- **本人能改链接了外部身份的账号 vs 拒绝**：下次目录同步会悄悄写过本人的改动；拒绝并说明原因，比改了又消失好。

## 实施状态

第 1、2 步已实施，第 3 步未实施。顺序：

1. （已实施）显示名：迁移 295 的 `users.display_name`，规则包 `displayname`，三条写入路径，`dto.User` 与 `/auth/me`，`accounts.Account`，控制台账号菜单，契约测试 `TestAConnectorSetsTheDisplayName`。
2. （已实施）只为已链接的身份完成登录：`Accounts().OutcomeWithoutProvisioning`、`Accounts().SignInWithoutProvisioning` 与 `Host.FinishSignIn`，契约测试 `TestFinishSignInKeepsTheCoresChecks` 与 `TestASignInWithoutProvisioningRefusesAnUnlinkedIdentity`。
3. （未实施）用量分析的行同时给出账号的显示名。
