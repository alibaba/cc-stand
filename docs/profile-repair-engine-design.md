# D1 profile 绑定修复引擎

状态：v2.4.2 已实现（`bridge/profile_repair.go`、`bridge/subscription_merge.go`）。
关联事故：#692955（primary 切换导致空 profile 订阅静默改路由）、
#692954（确定性 ID 碰撞）、#696057（路由身份唯一性）、
SVIP-5（同会话双订阅导致同一请求被答两遍）。

## 背景

legacy 空 profile 订阅（`source.profile == ""`）把路由身份绑在可变的
"当前 primary"上：`sourceTagForProfile` 把 primary corpId 映射成空 tag，
订阅跟随当前 primary 轮询。primary 一旦切换（登录顺序、当前组织变化），
订阅被静默改路由——读到错组织的空结果或跨组织权限错，且没有任何配置
变化可供排查。这是纯历史实现副作用，没有任何需求支持该动态语义。

终态：所有订阅带显式 profile（corpId selector）。本文档描述从存量空
订阅到终态的迁移引擎、不变量与失败模式。

## 组件与触发源

`Engine.RunProfileRepair(ctx, trigger)` 是唯一的全量扫描入口；
`Engine.RunProfileRepairEvidence` 是证据驱动的单订阅落盘入口。

| 触发源 | 入口 | 范围 |
| --- | --- | --- |
| `startup` | `newServer` → `resolveBlankProfileSubscriptions` → `RunProfileRepair(startup)` | 只探测单聊订阅；群订阅跳过（避免拖慢启动） |
| `manual` | `handleDWSFix` 尾部 → `Server.runSubscriptionProfileRepair` | 单聊 + 群全量探测；30s HTTP 预算，超时后台续跑；成功后顺带一次存量重复合并 |
| `collected_secondary_conversation` | 采集批次出现目标群会话 | 单订阅证据改绑 |
| `unique_profile_after_cross_org_denial` | 跨组织权限错后逐 profile 探测 | 单订阅证据改绑 |

启动触发必须跑在 `disableDuplicateRoutingSubscriptions` 和
`migrateSubscriptionIDs` 之前：绑定后的 profile 是路由身份（查重依据）
和 ID 派生输入。存量重复合并（SVIP-5，见下文）紧跟在启动解析之后、
`disableDuplicateRoutingSubscriptions` 之前运行：先合并，重复对被收敛成
一个订阅，后者才不会被路由查重简单禁用。

## 判定语义（零空订阅策略）

**v2.5.3 不变量：每条 dingtalkdws 订阅终局必须带显式 profile。空 profile
是待修状态，不是稳态——单组织环境也不例外。** 修复引擎与生成侧共同保证：
能判断就物化绑定，判断不了就显性上报（unresolved issue），绝不静默 skip。

逐 active 组织收集会话证据（单聊：`ProbeDirectChatEvidence` 轻量
list-direct；群：profile-pinned `Poll`，Poll 成功即可读）：

- 恰好 1 个候选 → 绑定该 profile（secondary 证据优先于 primary 推断）。
- 0 个候选且无不可判定错误 → 钉当前 primary（`selectors[0]`）。这是把
  legacy "跟随 primary" 语义显式固化：今后 primary 切换不再静默改路由。
- 单组织（selectors == 1）→ 直接物化绑定唯一组织：空 profile 无歧义，
  唯一可用组织即终局；不再保持 legacy 空值（旧版 skip 是 8430 徽标卡死
  的根因之一）。
- 多候选，或存在不可判定错误 → fail-closed：保持空 profile，生成
  `blank_profile_unresolved` issue（`DWSAvailabilityIssue`，带
  `subscription_id`）。文案是 v2.1 固定两行：第一行「现象（原因）」
  （歧义 → 最多列两个组织显示名「未绑定组织（X、Y都能读到）」，超过两个
  →「未绑定组织（多个组织都能读到）」；不可判定错误全部为跨组织拒绝 →
  「未绑定组织（会话属于其他组织）」；其余 →「未绑定组织（暂时判断不出
  归属）」），第二行统一引导顶部「刷新连接」（判断失败类以「重试」结尾）；
  `hint` 留空，细节归订阅设置页展开态。
- profile 发现不可用 / 读取失败 / 上下文取消 → unresolved issue（判断
  失败类），不猜绑。
- 零可用组织账号（未登录或账号列表为空）→ unresolved issue（组织归属
  为空），fail-closed 绝不猜绑。
- `discover_profiles = false`（显式钉住 profiles 清单）→ unresolved
  issue：该模式下没有隐式 primary，空 profile 本来就无法路由，引擎不猜
  组织，但必须显性上报。
- 启动触发不探测群订阅组织归属（避免拖慢启动），但空 profile 群订阅
  同样上报 issue（组织归属为空），终局由采集证据触发器或顶部「刷新连接」
  给出。

幂等：已绑定订阅直接 skip；重复运行结果不变。

## 落盘不变量

- 只走 `commitConfigIncrement` 窄增量：clone → mutate → ApplyDefaults →
  Validate → persist → publish。persist 先于 publish；保存失败时内存
  配置、游标、inbox 全部不动，修复报告不虚报（未落盘条目降级 skipped）。
- **routing-immutable 断言：只允许"空 → 非空"。** `applyProfileRepairs`
  对每条写入断言目标 profile 非空，并在 live 配置上重新判定：订阅仍
  存在、platform/类型未变、profile 仍为空、没有其他订阅已占用同一
  **路由身份**。并发保存写入的用户值永远优先。
- **冲突守卫的路由身份键（v2.5.5）：** 占用判定用
  `subscriptionRouteIdentity(source)`——优先 `conversation_id`，其次
  `target`，最后 `open_id`，各带前缀（`cid:`/`tgt:`/`oid:`）避免跨字段误撞；
  三者皆空返回 `""`，**空身份绝不互相判等**。旧实现以裸 `target` 作键：
  自动发现的私聊常只有 cid/open_id 而 `target` 为空，单组织下所有空 target
  订阅会被判成同一路由互相拦死（`org_bound=0`，反复刷新永不收敛——刘新顺
  真实实例 56 条空白单聊不收敛的实锤根因）。改用路由身份后，同 cid 的真实
  重复路由仍被拦下，不同 cid/open_id 的空白订阅各自独立改绑。
- 保 legacy 订阅 ID：不改写 `sub.ID`。`preservesPreProfileSubscriptionID`
  让带显式 profile 但 ID 等于空 profile 派生 ID 的订阅跳过 ID 迁移，
  从而保住其 inbox、消息、memory 与 agent session。
- 每次全量修复最多一次配置落盘（批量 commit），避免逐订阅多次写文件。

## 匹配层归一（R1）

消息轮询 tag 保持 legacy 形态（primary 组织 = 空 tag），保住既有游标与
订阅 ID；匹配层通过 `Adapter.CanonicalProfileTag` 把显式 primary corpId
归一回空 tag，保证显式 primary 订阅与 primary 轮询批次正确匹配
（`shouldPollProfile` 等）。显式化过程中消息 tag ↔ 订阅匹配不错位。

## 生成侧显式化（不再产生新空订阅）

- `applyDefaultSubscriptionConversationsWithIngest`：自动订阅创建前把空
  legacy tag 物化成显式 profile（`explicitProfileSelector`）；同时把存量
  空 profile 订阅的显式 primary ID 预登记进 existing 索引，防止迁移窗口
  内为同一会话创建镜像订阅。
- owner 群订阅命令（`processGroupSubscriptionCommands`）同样经过
  `explicitProfileSelector`。
- 「我自己」自订阅（`EnsureSelfSubscription`）创建即带显式 profile；查找
  既有自订阅时空 profile 与等于 self profile 的显式值都算命中，不同显式
  组织视为他人同工号订阅，不复用。
  新建前检查派生 ID 是否已被占用；主组织发现暂不可用时，已显式绑定但
  保留 legacy 空 profile ID 的订阅不能被认定为主组织，也不能再创建同 ID
  条目。冲突时暂缓创建，内存和磁盘配置均保持不动，恢复发现后仍按显式
  主组织匹配；不改 ID、不猜组织、不以重命名绕过校验。
- 存量重复合并（`findDuplicateSubscriptionPair`）：按 conversation_id
  合并双空 profile 对时，单组织环境物化绑定唯一组织，不再产出空 profile
  合并结果。
- v2.5.3 不变量：发现到至少一个组织就物化（单组织绑定唯一组织，多组织
  钉当前 primary）。仅 discovery 不可用、被禁用或零组织时 fail-soft 保持
  空值，由修复引擎兜底显性上报（unresolved issue），不静默。

## /api/dws/fix 入口

连接修复（安装/登录态/cache refresh/daemon 重启/身份复检）全部通过后，
尾部追加一次 manual 修复：

- `profileRepairHTTPTimeout = 30s`。超时或客户端断开 → 修复转入后台
  续跑（`profileRepairBackgroundTimeout = 5min` 上限），响应立即返回
  `profile_repair.status = "background"`，不返回未核实的部分结果；
  后台完成后 issue 经 `/api/dws/status` 可见。
- 并发手动修复只跑第一个（`repairRunning` 守卫），其余返回
  `already_running`。
- 响应 `profile_repair` 携带 `repaired/unresolved/skipped/merged` 统计与条目。
- `/api/dws/status.subscription_issues` 优先采用最近一次 manual 扫描
  结果（晚于且覆盖启动解析），manual 未运行时回退启动解析结果。

前端：toast 追加"· N 个订阅重新绑定 · M 个订阅需处理"；订阅行显示
**组织名徽标**（经 `/api/dws/active-profiles` 把 profile 解析成组织名，
解析不出则不显示徽标，绝不暴露原始 profile id）与 unresolved 警示
（按 `subscription_id` 归属）。

## 存量重复订阅合并（SVIP-5）

背景：8/25 实锤——订阅去重与覆盖判定都用全量身份（target+profile），
同一 conversation_id 但 target 表示不同（同一人的两种 ID 格式：staffId
`0001A91…` vs userId `228720`）+ profile 不同（空 vs 显式）→ 被判为可并
存 → 双启用 → 同一条请求被答两遍。`deriveSubscriptionID` 含 profile 又让
两者派生出不同 ID，#692954 的同 ID 路由查重同样看不见；D1 修复引擎的
`applyProfileRepairs` 冲突守卫还在显式路由已被占用时放弃给空订阅改绑——
于是重复对长期共存。

`Engine.MergeDuplicateConversationSubscriptions(ctx, trigger)` 补检测+合并：

- **判定键**（conversation_id 是权威会话身份）：
  - conversation_id 相同 → 同一订阅。target 表示差异与 profile 空/显式
    差异都不构成区别，直接合并；keeper 仍为空 profile 时借对方的显式
    profile 显式化（只走空→非空）。无需 profile 发现。
  - legacy 无 conversation_id（只有 target+open_id）→ 需要 profile 证据：
    双方显式 profile 相同；或一方为空且 profile 发现可用、其隐式 primary
    （`selectors[0]`）恰为另一方的显式 profile。发现不可用时 fail-closed
    不合并。两个不同显式 profile 路由到不同组织，不是重复。
  - cid 不匹配的孪生（v2.5.4，刘新顺 84 条空白单聊不收敛根因）：一方是
    legacy 空白、无 conversation_id（按 target+open_id 归组），另一方被
    auto-discovery 学到 cid（按 cid 归组）→ 旧逻辑落到不同组永不相遇，
    合并清不掉；而 `applyProfileRepairs` 冲突守卫只比 target+profile，看
    得见这对、永远放弃给空白改绑 → 空白永久 skip（计数 90~92 不降、订阅
    257→260 只增）。修复：带 cid 的单聊额外登记到 person 键
    （target+open_id），两条在 person 组相遇；无共享 cid → 落到上面的
    legacy profile 证据分支（空白方隐式 primary == 显式方 profile 才折叠，
    跨组织 fail-closed 不合并），空白在冲突守卫触发前即被合并消灭。
  - **v2.5.5 更正：v2.5.4 孪生合并在真实实例上无效。** 刘新顺 sandbox
    实测 0 对孪生——空白单聊都是 auto-discovery 学到 cid、`target` 为空的
    独立会话，根本不构成"同人两种 ID 表示"的孪生对，合并分支从不触发，
    56 条空白照旧不收敛。真正根因不在合并层，而在 `applyProfileRepairs`
    冲突守卫以裸 `target` 作键：空 target 的自动发现私聊在单组织下全部塌成
    同一个空键、彼此判为"路由已占用"互相拦死（`org_bound=0`，预览正确列出
    56 条却一条都绑不上）。修复见「落盘不变量 · 冲突守卫的路由身份键」：
    改用 `subscriptionRouteIdentity`（cid>target>open_id，空身份不判等）。
    确定性复现+回归 harness：`bridge/profile_repair_route_conflict_test.go`
    （单组织 56 条空 target 空白单聊 RED→GREEN 收敛到 0；同 cid 重复仍拦）。
- **keeper 选择**：send policy 更强一方优先（always > auto > approval，
  合并后不降级用户已放开的发送策略）；其次带历史/游标一方（poll cursor、
  sync cursor、inbox 条数计分）；仍同分保留显式 profile 一方；再同分保留
  配置顺序在前者。
- **清理安全前置闸**：`Store.MergeSubscriptionState` 持锁后、任何归档复水、
  内存发布或资源移动前，检查 loser/keeper 双方的 identity-bound 标记、清理
  cutoff，以及 `subscription_cleanup_item:*` 的 value 归属。任一证据存在
  则返回可用 `errors.Is` 识别的清理保护拒绝，两边的状态、元数据和文件不动。
  Todo/通知去重 hash 包含原订阅 ID，正文删除后无法从不可逆 hash 重算；当前
  Merge 也没有迁移清理水位、已删除 item 归属和独立消息 ID 去重行，因此宁可
  暂缓合并、保留重复订阅，也不以交换 keeper/loser 或重建身份绕过去重。
  这比单 ID 迁移更保守，不收紧 `MigrateSubscriptionID` 的 messages-only 兼容。
- **状态合并**（无清理保护时）：inbox/missions 重键到
  keeper；seen 游标、verified mentions 取并集；poll/scan 游标取更新者；
  session 元数据冲突时 keeper 优先，保留已有活跃会话。归档按[平台对话](message-archive-design.md)
  共享原文，合并同步进度和受理证据，撤销旧路由证明。双方存在独立序号或初始化断点冲突时
  拒绝合并。工作目录只在 keeper 没有时接管，双方都有时保留双方数据。
- **落盘顺序**：先 `MergeSubscriptionState`（store 原子落盘），再
  `commitConfigIncrement` 窄增量删 loser、把空 profile 的 keeper 显式化
  （仍只走空→非空）。配置未删时重复对仍在，崩溃后重跑幂等重做。
- **幂等**：合并后同一会话只剩一个订阅，重复运行无操作、不落盘。

触发源：启动（`newServer`，解析之后、路由查重之前）与 manual（修复成功后
顺带）。合并数计入修复报告 `merged` 并经 `/api/dws/fix` 响应暴露。

失败模式：

- 确定性清理保护拒绝 → 告警并加入本次调用的无序 pair 排除集，不计入 `merged`、
  不写配置；继续同组其他 pair 和后续组。不能只 `continue` 重选同一对，也不能
  跳过整组。排除集不跨调用保存，后续修复仍重新检查持久证据。
- 数据库关闭、清理元数据读取失败或状态合并落盘失败 → 整次合并中止并返回
  原因，配置不动；未知存储失败不得伪装为可跳过的清理保护拒绝。
- 并发保存删掉其中一方 → 窄增量判定 ID 缺失，放弃本次合并
  （`errConfigIncrementUnchanged`），不产生悬挂状态。

清理保护修复按 **L1** 验证，不改变模型提示词、工具协议或发送策略。合成回归覆盖
Todo/通知 × keeper/loser × 重开、拒绝前后逻辑 SQLite/内存/配置/文件不变、原去重
复用与冲突、messages-only 与独立元数据、存储错误传播，以及同组/跨组继续合并和
重复调用收敛；使用隔离脚本及定向 race，不以 fake 数据声称真实 DWS 链路验收。

## 失败模式

- 探测超时/网络错 → 记为不可判定，该订阅 fail-closed 上报，不误绑。
- 跨组织权限拒绝不是反向证据也不是不可判定：只说明该组织读不到。
- 落盘失败 → 整批放弃，报告与 live 配置核对后降级 skipped。
- primary 切换发生在修复中途 → 下一次触发（手动/证据）按新 primary
  收敛；落盘的显式 profile 不再跟随切换。
- 启动解析预算 30s（`blankProfileResolutionBudget`）耗尽 → 未解析订阅
  保持空并记 issue，不阻塞启动。

## 范围边界

本期只做"空 → 显式"。"非空但绑错"检测证据不足且触碰 routing-immutable
语义，不在本期。存量清零后空 selector 的 fail-closed 与空 tag 简写
概念的删除属于后续收尾。
