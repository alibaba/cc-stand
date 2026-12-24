# 同轮重复外发闸门（Duplicate Outbound Gate）设计

状态：**P1 已实现**（`bridge/action_plan_duplicate.go` + `ExecuteActionPlan` 接线），并由
**R2 收口笔**（2026-09-22）补齐「拦下不得报 `sent` + 保留显式重发路径」两半（见
「拦下之后的账」一节）；P2/P3/P4 未实现。设计依据：对端实例协作审查中关于同轮重复外发的
结论，以及 2026-09-16、2026-09-17 的只读取证与一次已授权的 L3 探针。

## 背景与实证

同一个钉钉会话在 6 秒内收到两条内容几乎相同的回复，来自**两个不同的 inbox item**、各带一份
独立 Action Plan，owner 批量审批时**双双放行**：

```
2026-09-16 11:27:32  remote_message_id=<msg-1>  item=…-exec-2d8b1f4ee08e2cdc584576ec  （execution 兄弟条）
2026-09-16 11:27:38  remote_message_id=<msg-2>  item=…-rdlger8w5htqw-1zj1zmasks0dj    （轮次条）
```

本机只读复核（`state.db`，两个 item 各 1 条 `sent` attempt、同订阅）确认了这次真实外发。
两个 item 的 `origin_item_id` 都是空——**因为当时的生产 binary 构建于 2026-09-04，早于 P8**
（`OriginItemID` 由 `c869a27e6` 引入）；R0-A 滚动后（2026-09-17 19:49，运行 `342b4b3be`）
新的 execution 结果轮次会带上这条链接。这一点对下面的「同源判定」是决定性的。

为什么这不是偶发：本机 18 个已适配订阅里 **12 个是 `approval`、6 个是 `auto`**，4 位成员订阅
全在 `approval` 一侧。`approval` 档下两份 plan 会**同时挂在审批面上等人一起批**，所以「批量审批」
这个最自然的运维动作在最常用档位下**必然**双发；`auto` 档下之所以没双发，只是因为 execution
接管发生在轮次条提交 plan 之前（时序巧合，不是机制保证）。

另有一条相关实证（2026-09-17 L3 探针）：`auto` 档下轮次条的 **15 字进度占位仍然发了出去**，
随后 execution 结果轮次又发了正式答案 ⇒ **supersede 消不掉中间态外发**，闸门必须自己管。

## 不变量

| # | 不变量 | 依据 |
|---|---|---|
| **DO1** | 同一轮（同源）**最多一份** `reply` 外发被投递；第二份必须被拦下并留下机器可读原因 | 来文 PI3；11:27 实证 |
| **DO2** | 只拦 `reply` 类外发，**不拦** `react` / `todo` / `recall` / `attachment` | 来文 R2；这些不是「同一句话又说一遍」 |
| **DO3** | `approval` 档下的 override 必须由 **operator 显式**做出，模型不得自裁 | 来文 R2；PI2 同源 |
| **DO4** | 合法的多次外发**不得**被拦：同一 item 的 continuation（`ContinueTurn` / `appendReplyToActionPlan`）、`sendIntermediate` 的中间消息、owner 显式新指令触发的新轮次 | 现有能力，拦掉即回归 |
| **DO5** | 同源判定必须是**确定性代码**，不得由模型从文本推断「这两条是不是同一件事」 | PI2 |
| **DO6** | 拦截必须留**机器可读原因**（不是让模型自己叙述为什么没发） | 来文 R8；2026-09-16 L1 事故（模型编造 `owner_reply` 归因并已入库） |
| **DO7** | 不做事后撤回（recall）来「修」重复外发 | 来文 R2；撤回本身是一次外发，且不可靠 |

## 同源判定（关键设计选择）

**不能用内容指纹**。2026-09-17 实测：cc-stand 发出 275 字符的回复，同一条消息被轮询回来是
293 字符——markdown 有序列表被重编号（`1)` → `1.`）、末尾追加签名行。任何基于正文相等的判定
都会被平台改写打穿（详见 `bug-outbound-echo-reprocess.md` 的「ID 级回显证据」）。

**也不能解析 item ID 前缀**（`<sub>-<round>-<seq>` vs `<sub>-exec-<hash>`）：那是轮次 ID 构造的
实现细节，格式一变身份链就静默断裂——这正是 P8 立项要消灭的隐式契约。

采用**两级判据，优先确定性链接**：

1. **同轮链接（主判据）**：`InboxItem.OriginItemID` 构成的 origin 链。两个 item 若互为
   origin/derived（execution 结果轮次、进度轮次回指原始轮次），即判为**同一轮**。P8 已把这条
   链接持久化，且 R0-A 之后生产运行时已带它 ⇒ 主判据可用。
2. **同会话 + 同锚点 + 短窗（兜底判据）**：`ActionAttempt.RemoteConversationID` 相同，且
   （`Action.AnchorMessageID` 相同 **或** 两个 item 的 `TriggeredMessageIDs` 有交集），且两条
   attempt 的参考时刻落在窗口 `W` 内。用于覆盖 origin 链缺失的历史 item 与恢复路径
   （`OriginItemID` 在事件缺 origin 时留空、不猜）。

   **执行体上报引出的轮次（仅会话接续原型，未经闸门负责人同意，不进生产）**：执行体的提问、进度和
   结果各起一轮 Stand，三轮的回复按约定都引用发起人当初那条消息，和受理那一轮也是同一个锚点。照
   上面这条兜底，十分钟内的第二句会被当成同一轮拦下来，执行体答得越快越容易撞上。原型里带
   `MissionEvent` 的 item 只和「同一事项、同一台账序号」的 item 互认，一边有标记、一边没有的不算同一轮；
   两边都没有标记的照旧，origin 链那一支不变。代价是：受理那一轮和随后的提问若说了同一句话，闸门不再
   兜底。不接受这个例外时的退路是提问和进度不带引用。回归用例：`TestDuplicateGateTellsReportsApart`、
   `TestMissionEventRounds`。

   **空锚点判据（此前未定义，现钉死）**：无锚点是受支持的常态——单聊普通回复按协议省略 anchor
   （`bridge/action_plan_reply.go` 的 `allowAnchorless`）。实现取「**空 ≠ 空**」：`sameTurnAnchor`
   要求 `ourAnchor != ""` 才比较，所以两条都无锚点的 attempt **不因锚点相同而命中**，兜底只剩
   `TriggeredMessageIDs` 交集这一条腿。另一种读法（两个空串算相同）会把兜底退化成「同会话 + 窗口」，
   从而误拦同一会话窗口内的合法独立外发（DF1），已否决。回归用例：
   `TestSameTurnAnchorRejectsAnchorlessPair`。

   **时间闸同时作用于两条腿（当前实现，登记为已知形状）**：参考时刻的有效性判定
   （`refTime` 非零、`now-refTime ≤ W`、`refTime ≤ now+1min`）在 origin 链分支**之前**，所以
   确定性的主判据也被一次墙钟比较闸住。`+1min` 是**未来向容差**，作用是抗时钟后跳：跳完之后旧
   attempt 的时间戳变成未来，若没有这条，`now.Sub(refTime)` 为负 ⇒ 恒 ≤ 窗口 ⇒ 会把早已过窗的
   轮次当成同轮而**误拦**追答（方向是防误拦，不是漏拦）。有效区间因此是 `[-W, +1min]`。
   ⚠️ 两个待裁形状（已在 MR 30025996 上提问，不在本笔改）：① origin 链是硬事实，被墙钟否决是否
   合理；② `refTime` 为零（`sending`/`unknown` 且两个时间戳都缺）时整条 attempt 被跳过，与 DF4
   「视为可能已发」的取向相反。

窗口 `W` 的取值**有测量、但不是「覆盖」关系**（本节按 2026-09-18 的复核改写，原来那句
「覆盖上述时延一个数量级」不成立，两处理由）：

- L4 定点测量给出「触发 → 建轮次」18s / 43s / 46s（活跃、休眠 29 天、热会话），一次完整轮次
  「触发 → 外发」120s 与 106s。按 `W = 600s` 算：对整轮外发是 **5.0×**（600÷120），对建轮次时延
  是 13–33×。「一个数量级以上」只对后一个量纲成立，而本常量约束的量纲是**投递时刻之差**
  （见 `bridge/action_plan_duplicate.go` 的常量注释），所以能写进依据的倍数是 **5×**。
- 更根本的一条：被采样的量在代码里**没有上界**。「触发 → 建轮次」不是固定时长，而是滚动静默窗——
  `bridge/worker.go` 的 `resetTimerLocked` 每次触发都 `Stop()` 后重开 `time.AfterFunc(batchWindow, flush)`
  （续窗调用点 7 处、跨 4 文件），且 `pendingReactionAdds > 0` 时把 timer 置 nil 整段悬住，等
  acknowledgement 完成再续。⇒ 18/43/46s 是同一随机变量的三个观测值，不是它的上界；只要触发持续
  到达，「最后一次触发 → 建轮次」由输入到达过程决定。所以 `W` 的准确定性是：**与既有回显窗同档的
  判断值，有观测支撑但没有「覆盖」保证**。

**P4 未落地（此前写成「并把它做成可配置项而不是常量」，那是设计意图不是现状）**：`W` 目前是
`bridge/action_plan_duplicate.go` 里的具名常量 `duplicateOutboundWindow`，配置键
`duplicate_outbound_window` 全仓 0 命中。

**但「同源派生」已经做了，而且是被评审逼出来的**（2026-09-18）：`W` 现在等于
`dingconfig.EchoGuardWindow`（为此刻意导出的常量），回显过滤器的内容腿与 owner-reply guard 的四处
调用点也改用同一个常量 ⇒ **在这条窗口链上**「10 分钟」只有一处字面量，此前是**六处**
（`duplicateOutboundWindow`、四处 `10*time.Minute` 实参、`dingconfig` 的定义）。
限定词是必要的：非测试代码里另有 **7 处** `10 * time.Minute`、跨 5 个文件与本链无关
（`bridge/engine.go` 的 `scanFailureBackoffMax` 与 `crossOrgIngestQuarantineDelay`、`bridge/server.go`
的 dream 超时、`dingconfig` 的 `DefaultHandoffWait`、`platform/dingtalkdws` 的 `blankPollWarn.minGap`、
`agent/runtime/providerproxy.go` 的两个超时），它们不该也不会被这条不变量约束——
`TestEchoGuardWindowIsTheOnlyWindowLiteral` 的作用域正是「给 `outboundEcho*For` 传窗口的调用点」，
**守卫按链收，散文不按仓说**。派生不是修辞：本闸是 **resident-only 扫描**，它依赖的
不变量是「闸门可能引用的轮次仍然驻留」，即 `W ≤ minInboxTerminalRetention`，而后者在 `dingconfig` 里
就等于 `EchoGuardWindow` 并且是正数 `runtime.inbox_terminal_retention` 的校验下限。
**这条不变量此前没有任何东西在维持**——把 `W` 改成 30 分钟（已跨过驻留下限）后全量测试仍然全绿，
因为唯一引用该常量的测试用的是相对偏移（`now.Add(-duplicateOutboundWindow - time.Minute)`），
窗口取多少都成立；而真跨过去的症状正是本节要防的那类静默失效：兄弟轮次被提前逐出 ⇒ 该拦的不拦。
现在由 `TestDuplicateOutboundWindowStaysWithinResidencyFloor`（不等式 + 派生关系 + `dingconfig` 侧
的下限校验）与 `TestEchoGuardWindowIsTheOnlyWindowLiteral`（源码扫描：任何给
`outboundEchoFilterFor` / `outboundEchoEvidenceFor` 传窗口的调用点都必须用该常量，禁止本地字面量）
两条守卫钉住，两处变异（`W` 改 30 分钟、一处调用点改回 `10*time.Minute`）都会被击杀。
P4 落地成配置项时，必须继续从 `EchoGuardWindow` 派生或按其校验，不得引入第二个独立取值。

**测试侧同一条规矩**（2026-09-18 第二轮补，评审 `246860512`；第三轮收口，评审 `246865435` /
`246866192` / `246866196`）：所有代表「生产窗口」的 fixture 偏移与实参都必须由 `EchoGuardWindow`
推导，不得写死分钟数。写死的后果实测过：把 `EchoGuardWindow` 改成 30 分钟后，`./dingconfig` 全绿
（边界串已推导），但 `./bridge` 报红 **4** 条——锚点之外还有 3 条共用 `suppressedEchoFixture` 的守卫，
因为 fixture 把「刚超出窗口」写死成 `-11 * time.Minute`，窗口一变 fixture 自身就不成立，报红信息是
「fixture must leave the id leg as the only evidence」，一个字都不提驻留下限。

**数字按 census / delta 分开写**（这段会被当对账凭据，两个谓词不能叠在同一个数上）：

| 类别 | census（现状总量） | delta（各笔实际改动量） |
|---|---|---|
| 窗口实参调用点（`outboundEchoFilterFor` / `outboundEchoEvidenceFor` / `outboundEchoes` / `outboundEchoContents`） | 非测试 **7** 处、测试 **11** 处（AST 计数，含转发 `window` 形参的两处内部调用） | 第二笔改 **10** 处测试站点（第 11 处本来就是常量）；非测试 4 处实参在**第一笔**就已改用常量 |
| 「刚超出窗口」的偏移 | **6** 处，全部走 helper `beyondEchoGuardWindow(now)` | 第二笔改 **4** 处（3 处 `-11 * time.Minute` + `echo_filter_test.go` 的 `-20 * time.Minute`）；第三笔补 **2** 处（`owner_reply_origin_test.go` 的 `-30 * time.Minute`，评审在名单外查到的同形站点） |
| 「窗内」的偏移 | **2** 处，都是常量的分数（`EchoGuardWindow / 5`、`/ 3`），链上分钟级字面量 **0** 处 | 第四笔改 **2** 处（`echo_filter_cost_test.go` 的 `-2 * time.Minute`、`action_plan_duplicate_test.go` 的 `-3 * time.Minute`） |

改完之后同一枚 30 分钟变异**只剩锚点一条红**，且那条红的消息点名驻留下限。

**守卫按 AST 扫，不按正则**（第三轮）：`TestEchoGuardWindowIsTheOnlyWindowLiteral` 解析包内每个
`.go` 文件、按函数名表 `echoWindowFuncs` 取窗口实参的**表达式节点**判定。换成 AST 是因为正则版有两个
实测盲区：① `outboundEcho(?:FilterFor|EvidenceFor)\(` 不匹配复数入口 `outboundEchoes(`，11 处测试站点
里 6 处（正好是刚改成推导的那些）不在视野内，把其中一处改回字面量守卫仍绿；② 字面量正则
`[0-9]+…\*\s*time\.(Minute|…)` 是**语序敏感**的，`time.Minute * 10` 能从被覆盖的站点直接绕过去
（两处都已复现，现在都报红并给出 `file:line` 与实参原文）。判定规则：非测试代码要求实参就是
`dingconfig.EchoGuardWindow` 或转发的 `window` 形参；测试代码禁止实参里含**任何数字字面量**
（确有需要的用例可以用具名变量，让这个选择显式化）。防空转下限按**两个面分别**设
（非测试 ≥ 4、测试 ≥ 8；census 为 7 / 11）——此前单一的 `checked < 4` 离样本太远，整个测试面消失时
剩 5 处仍 > 4、守卫照样绿，恰好挡不住 ① 那个形状。

**偏移类没有守卫，靠单一来源 + 两种具名形状**：「刚超出窗口」走 `beyondEchoGuardWindow(now)`
（= `now - EchoGuardWindow - 1min`，6 处），「窗内」写成常量的分数（`EchoGuardWindow / 5`、`/ 3`，2 处）
⇒ 本链上的分钟级字面量偏移现在是 **0** 处（全仓测试里另有 18 处分钟级字面量偏移，与本链无关，
刻意不动）。这是**人肉纪律 + 单一来源**，不是机器强制——「某处偏移声称刚超出/留在窗口内」这件事
没法从 AST 可靠判定（它藏在注释与用例意图里）。已知的两种失效形状都实测过，记在这里以免重犯：
- **绝缘且不报警**（较危险）：断言「不拦」的用例，窗口缩小到偏移之外时结论不变 ⇒ 照样绿。
  实测把常量改成 2m 后，`TestSameTurnAnchorRejectsAnchorlessPair`（偏移曾写死 `-3 * time.Minute`、
  注释写「well inside the window」）PASS，而它自己的前提已经为假；改成 `/3` 派生后前提恒真，
  同一枚变异下把 `sameTurnAnchor` 改成「空 == 空」它仍然会红 ⇒ 用例的区分力来自锚点判据而不是窗口。
- **绝缘但会报警**（可接受）：断言「内容腿非空」的用例，窗口缩小到偏移之外时前提消失 ⇒ 红。
  实测 2m 窗口下 `TestOutboundEchoFilterForScansTheInboxOnce` 报
  「the content leg is empty after the merged scan」。这一处也已改为派生（`/5`），
  目的是让前提恒真、而不是依赖报警。
另：把常量改成 **31m** 后，`owner_reply_origin_test.go` 两条断言「the echo window has closed」的用例
在偏移写死时代仍然 ok 而注释已不为真——它们现在走 helper，前提随常量保持为真。

**诊断串也不得写死数字**（第三轮）：`echo_filter_cost_test.go` 的前置失败消息此前写
`(sent 11m ago, window 10m)`，而同一路径上的偏移与窗口都已推导 ⇒ 常量一改，它会报出一组从未成立过的值。
现改为由 `time.Since(sentAt)` 与 `dingconfig.EchoGuardWindow` 格式化。同形的注释
（「sent 11 minutes ago」）也改成「just beyond the content window」。
来文 R3 的 `takeover_window` 若落地，三者应共用同一个量级来源。

## 三道闸（位置与语义）

复用既有形状：`bridge/action_plan_reply.go` 的 `skipActionPlanReplyForOwner` 就是「投递前对
单个 reply action 做确定性检查、命中则把 attempt 置 `skipped`」的先例。R2 加同族的第二道检查，
但**不得复用** `ownerReplySkipReason` 常量——`engine.go:6502` 用 `==` 比较它来识别「这轮是被
owner-reply guard 跳过的」，混用会让两条闸的语义互相污染。

| 闸 | 位置 | 语义 |
|---|---|---|
| **G1 提交时** | `submitActionPlan`（`action_plan_engine.go:62`） | 新 plan 含 `reply` 且已存在同源的 `pending`/`sending`/`sent` reply ⇒ plan 仍可提交（不丢模型产出），但打上 `ConflictRef`（指向同源 item/action）并**不进自动投递**；`auto`/`always` 档在此被挡住 |
| **G2 审批面** | `approveActionPlan`（`:1084`）与其 HTTP/Web 面 | 审批响应必须带出「本会话已有同源待发/已发 plan」的事实（对方 item id、attempt 状态、`sent_at`）；operator 显式 override 才放行。**批量审批不得隐式 override**（这正是 11:27 的成因） |
| **G3 投递前** | 与 `skipActionPlanReplyForOwner` 同层（但**触发面更宽**，见「成本与可观测」） | 投递前再查一次同源 attempt 是否已 `sending`/`sent`；命中且无显式 override（`ActionAttempt.DeliveryBlockedOverrideAt`，只由 operator 的 `RetryActionPlan` 写，审批态**不是** override）⇒ attempt 置 `ActionDeliverySkipped`，并写**机器可读原因**（见下） |

G3 是必需的，因为 G1/G2 与投递之间存在时间差（审批可能几分钟后才点，`auto` 档则可能并发）。

⚠️ **「最后一道确定性防线」这个说法已按实测撤回**（2026-09-18，评审复现 + 我方按代码链核实）：
G3 是 **check-then-claim**，不是事务内判定。同源扫描（`findSameTurnDeliveredReply`）在任何事务之外，
`MutateItem` 只原子地写自己那一条 attempt；`ExecuteActionPlan` 入口无锁，claim 只取 `pollMu.RLock()`
（读锁互不排斥），审批面是**按 item 的单个 HTTP 请求**并在该请求的 goroutine 里内联跑完整个 plan
⇒ 同一订阅的两个 item 可以各走一遍「扫 → claim」，两边都扫不到对方尚未落地的 attempt（`pending`
不算已外发）。评审方用仓库自带的 `beforeOutboundActionClaim` seam 复现出双发，去掉钩子裸跑同样复现。
**当前保证**：依次投递时 G3 是确定性的；并发时它只把窗口收窄到「一次扫描 + 一次
`preflightReplyAction`（含平台适配器调用）」的长度，不消除。真正闭窗需要把「发现兄弟 + 判定 + claim」
放进同一个临界区，而 `Store.mu` 是非重入 `sync.Mutex`、`MutateItemAndRelated` 的兄弟集在进锁前就被
调用方框死 ⇒ 需要一个新的 store 读法（锁内重新发现同源兄弟）+ claim 侧一个 `skipped` 哨兵。
排期归 owner（MR 30025996 已提问）；P2 的 G1（提交时打 `ConflictRef`、`auto`/`always` 不自动投递）
能覆盖其中一部分并发面。

### 机器可读原因（与 R8 合并）

来文 R8 要求「终态转移必须携带机器可读原因」，2026-09-16 的 L1 事故（模型在 `events` 里编造
「`owner_reply` 卡片导致 bridge 提前关闭该轮次」，而库里 `decision IS NULL`、真实原因是
`supersedeExecutionProgressRounds`）就是它的活证据。R2 的拦截必须落成结构化字段而不是散文：

```
ActionAttempt.DeliveryBlockedReason  enum: duplicate_outbound_same_turn | owner_replied | …
ActionAttempt.DeliveryBlockedRef     同源 item id / action id（可核对，不含正文）
```

`Decision.Reasoning` 可以继续给人看，但**判据来自枚举字段**；任何外部脚本与 Web 面都读枚举，
不再解析中文文案。（这项与 R8 是同一个 Story，建议一起落，避免两套并行的「原因」表达。）

## 状态归属

| 状态 | 归属 | 说明 |
|---|---|---|
| 同源判定 | bridge（单写者） | 由 `OriginItemID` 与 attempt 字段确定性推导，**不新增表**、不由模型参与 |
| `ConflictRef` / 拦截原因 | bridge | 随 plan/attempt 持久化，重启后可恢复（`recoverActionPlan`、`inbox_recovery.go` 路径需一并考虑 `sending`/`unknown` 态） |
| override 决定 | operator（经重发入口） | 模型不得自裁（DO3）；override 留痕为 attempt 上的 `DeliveryBlockedOverrideAt`（何时、对哪条 attempt；对端 item 由 `DeliveryBlockedRef` 给出）。当前入口是 `RetryActionPlan`；P3 的审批面暴露仍待做 |
| 窗口 `W` | 配置（`dingconfig`） | 新字段需补 defaults / validation / 文档，未知值不得静默回落（P5 的教训） |

## 成本与可观测（P1 实测，2026-09-18 补登记）

这份文档此前对成本面零登记（`cost|scan|perf|retention|扫描|遍历|成本|性能|保留` 在全文 0 命中），
而 G3 恰恰在投递热路径上加了一次全量读。补齐如下，均为可复算的事实：

- **单次判定的工作量与窗口无关**。`findSameTurnDeliveredReply` 走
  `ListInboxForSubscriptionFor(sub.ID, InboxReadPurposeGuard)`：该读法对**全量** resident inbox 做
  map 遍历后按订阅过滤，逐条浅拷贝（`unsafe.Sizeof(InboxItem{})` ≈ 1072 B）再 `sort.Slice` 一次，
  全程持 `Store` 的**写锁**；`W` 的窗口过滤发生在物化+排序**之后**。⇒ 成本是
  O(全局 resident rounds)，唯一上限来自 retention（默认 7d，下限 `minInboxTerminalRetention`）。
- **数量级可忽略，明确不要求改实现**。评审方用合成 store 实测：命中 192 条 / 全局 1640 条时单次
  65 µs、每 action 三次 196 µs；1640 条全命中时单次 534 µs、三次 1.6 ms。后面紧接一次真实平台
  调用，所以这道闸不是瓶颈。
- **但触发面比同层的 owner-reply 闸宽**，这一点必须写下来。`skipActionPlanReplyForOwner` 的两笔扫描
  被三重前置挡着（`SendPolicy ∈ {auto, always}`、`ShouldSkipOwnerReplied()`、`Source.Type == "user"`），
  而 G3 只要求「action 是 reply」+「item 非 user-final」⇒ **群聊订阅、以及 draft/审批档位的计划，
  合入前预投递全量扫描是 0 次，合入后变成每个 reply action 1 次**（一份计划 k 个 reply action 就是
  k 次），位置在 `preflightReplyAction` 与 claim 之前。「与 owner 闸同层」在代码层次上成立，在可达面
  上不成立。
- **归因限制（观测面）**：G3 复用了既有的 `InboxReadPurposeGuard` 标签，非测试调用点由 6 处变 7 处
  （`action_plan_recall.go`、`action_plan_delivery.go`、`engine.go` 三处 + 本闸），而该标签同时还混着
  摄入侧的回显过滤 ⇒ `reads_by_purpose["guard"]` 与 `rounds_read_terminal/open` 会一起抬，审计面无法
  把新增这一路单独归因出来。要单独归因只能给这道闸换独立 purpose tag；本笔**未做**（它改的是
  residency 审计的既有维度，需要独立理由），登记为已知限制。
- **不复用 `ResidencyStats()` 作为对外导出面**（评审方补的一条使用限制，两个时间戳都在本 CR 之外）：
  `bridge/server.go` 的 `/healthz` 注释承诺「只读原子值、不经过 Store/engine 互斥锁」，而
  `handleHealth` 调的 `ResidencyStats()` 第一句就是 `s.mu.Lock()`，同一 handler 还取 `daemonMu`
  （最长持有点在 `handleDWSFix`：`cancel()` + `schedules.Stop()` + 删 pid 文件）。⇒ 那条「无锁旁路」
  已被自身注释证伪，把 G3 的计数挂上去等于挂到一条会跟着 Store 慢 I/O 排队的路径上。这是一处
  **独立于本 CR 的既有缺陷**，不在本笔修，登记于此以免后来者把它当可用导出面。

## 失败模式

| # | 失败模式 | 缓解 |
|---|---|---|
| **DF1** | 误拦合法的第二次回复（owner 看完第一条后明确要求再发一条） | 显式新指令 = 新轮次，其 `TriggeredMessageIDs` 与前者不同 ⇒ 不满足兜底判据；另有 operator override |
| **DF2** | 误拦 continuation / 中间消息（DO4） | 判据以 **item 为单位**：同一 item 内的多 action、`ContinueTurn`、`sendIntermediate` 都不跨 item，天然不命中 |
| **DF3** | origin 链缺失（历史 item、恢复路径、事件无 origin） | 兜底判据（会话 + 锚点/触发集 + 窗口）；两者都不命中时**放行**并记日志，不猜（fail-open，与 guard 的既有取舍一致） |
| **DF4** | 重启后 attempt 停在 `sending`/`unknown`，既不算已发也不算未发 | 复用既有 `DeliveryUncertain` 语义：视为「可能已发」⇒ 参与同源判定（宁可拦第二次，也不重复外发） |
| **DF5** | 两个 item 的 plan 在同一毫秒并发提交 | **未闭合**。原写「bridge 单写者 + `MutateItem` 事务内判定；G3 在投递前再查一次」，前半句已被实测证伪：单写者只保证每条 attempt 的写入原子，判定发生在事务之外（check-then-claim），所以并发双发可复现（见上 G3 一节的 ⚠️）。当前只做到后半句「投递前再查一次」，它收窄窗口、不消除窗口。闭合需要锁内同源发现 + claim 哨兵，排期归 owner |
| **DF6** | 拦下之后 operator 看不到为什么没发 | DO6 的枚举字段 + 审批面/Inbox 展示；**不得**只写进 `Decision.Reasoning` 散文 |
| **DF7** | 自回声轮次制造出假的「同源兄弟」 | 已由「ID 级回显证据」修复（`3bbfa2a69`）：自己的回复不再建轮次，因此不会再产生一个假的第二 item |

## 取舍与已否决方案

| 方案 | 否决理由 |
|---|---|
| 用内容指纹判定「同一句话」 | 平台会改写出站正文，指纹必然失配。**唯一引用的实测**：2026-09-17 生产 build `636c8f008`，发出 123 字（含 `1)`）⇒ 回读 142 字（`1.` 开头 + 19 字签名）。另有「275→293」一组数字（同日一次已授权的 R5′ L3 探针、自聊另一个轮次，原始记录在 `docs/bug-outbound-echo-reprocess.md`），是**同一类改写的另一次观测**；两处数字曾并存于本文与代码注释，容易被读成同一次实测的两个版本，现统一以带 build 签名的 123→142 为引用口径 |
| 解析 item ID 前缀配对轮次条与 `-exec-` 条 | 实现细节当契约，P8 已明确消灭 |
| 只用时间窗（同会话 N 秒内第二份就拦） | 概率判定，会误拦合法的多条回复（DF1/DF2），且无法解释「为什么是这一对」 |
| 事后 recall 掉重复的那条 | 违反 DO7：撤回本身是一次外发、可能失败、且对方已经看到 |
| 让 proxy 在提示词里「注意不要重复回复」 | 违反 DO5/PI2：把确定性可判的事交给模型；来文 §2.1 已证明提示词层挡不住 |
| 把两份 plan 合并成一份再审批 | 改动面过大（plan 身份、revision CAS、幂等键都按 item 组织），且合并后无法表达「operator 只想发其中一份」 |

## 分期建议

1. **P1（最小可用，L1）**：G3 投递前闸 + 同源判定（origin 链为主、会话+锚点+窗口兜底）+
   机器可读拦截原因。它单独就能把 11:27 那类双发挡住，且不依赖 Web 改动。
2. **P2（L1 + web 测试）**：G1 提交时打 `ConflictRef`、`auto`/`always` 档不自动投递。
3. **P3（含 Web 面）**：G2 审批面暴露冲突 + 显式 override 留痕；批量审批不得隐式 override。
4. **P4**：窗口 `W` 进 `dingconfig`（defaults / validation / 文档），与 R3 的 `takeover_window`
   统一量级来源。

R8（终态携带机器可读原因）建议与 P1 同批落地，否则 R2 的拦截原因会成为第二套并行的「原因」
表达。

## 实现记录（P1，已落地）

- `bridge/action_plan_duplicate.go`：`duplicateOutboundWindow`（10 分钟，取值依据见上）、
  `DeliveryBlockReason` 枚举（目前只有 `duplicate_outbound_same_turn`）、
  `sameTurnDuplicate`（两个正交维度：`Basis` = `origin_link` / `conversation_anchor` 说明**凭什么判成
  同轮**，`Archived` 说明**在哪一层找到的**）、
  `findSameTurnDeliveredReply`（两级判据，**当前 attempts 与 `ActionPlanHistory` 都扫**）、
  `deliveryCountsAsOutbound`（sent / sending / unknown）、
  `attemptReferenceTime`、`itemConversationID`、`sameTurnAnchor` + `planActionAnchor`
  （`siblingActionAnchor` 是它的当前视图包装）、`skipActionPlanReplyForDuplicateTurn`（G3）。

  **归档计划必须扫**（2026-09-18 补，属漏写一层不是取舍）：兄弟项那条已发的 reply 一旦被 re-plan
  推进 `ActionPlanHistory`，只看当前视图就会放过第二次外发。全仓非测试代码里
  `range …ActionPlanHistory` 共 11 处，其中 9 处是「遍历归档 attempts 并合并当前视图」的判定，
  9 处全部包含 history，此前只有本闸不含——包括用同一读法的回显 ID 腿、与 G3 形态最接近的
  `submitActionPlan` 重复计划判定、`historicalActionPlanSent` 与 `validatePreviouslySentActions`。
  锚点解析同步改为从**拥有该 attempt 的那份 plan** 取，否则归档 attempt 的锚点恒为空、兜底判据在
  归档面上失效。命中归档时 WARN 带 `duplicate_archived=true`，因为 `blocked_ref` 指向的 action 不在
  当前视图里（见下「已知未收口」）。同分（参考时刻相等）时优先当前视图，让引用尽量可解析。
- `bridge/action_plan.go`：`ActionAttempt` 新增 `DeliveryBlockedReason` / `DeliveryBlockedRef`
  （附加字段、`omitempty`，旧状态文件直接可读）。
- `bridge/action_plan_engine.go`：`ExecuteActionPlan` 的 reply 分支里，**owner-reply 闸之后、
  `preflightReplyAction` 与 claim 之前**接入 G3。
- `cmd/cc-stand/inbox_metadata.go`：元数据投影与文本视图暴露 `blocked_reason` /
  `blocked_ref`（只暴露枚举与标识符，**不**暴露 `Error` 里的中文句子：`Error` 照旧只约减为
  `has_error`，避免散文从侧门回到安全视图）。

**已知未收口（登记，不在 P1 修）**：`blocked_ref` 指向归档 action 时，`cc-stand inbox` 的元数据视图
只投影**当前** plan 的 action，运维要核到那一行需要读 `ActionPlanHistory`。

**其中另一半已在 R2 收口笔修掉**（2026-09-22，详见下节）：被拦的轮次不再盖 item 级
`sent=<stamp>` —— 拦下时 finalize 落 `StatusFailed`（非终态），所以「一条 0 出站却带发送时间戳的
轮次」这种读法不再产生，`inboxActionMetadata` 那句「enough to answer "did anything actually go
out?"」在 item 行上也成立了。原来登记的「要不要改属 owner 取舍」被 F 批 L2 实测逼出结论：
不改就是缺陷本身（`cc-stand reply` 对终态返 `already_sent`、重发路径全断）。

**与设计草案的两处偏差（均为实现时发现的必要修正）**：

1. G3 **不写 `Decision`**。owner-reply 闸会把轮次置 `ignored` 并写 `Decision.Reasoning`，但重复闸
   不能这么做：该轮确实产出了答案，只是不该成为同一会话里的第二个声音；改写 Decision 会把
   「没发」伪装成「决定忽略」。只动 attempt（`skipped` + 枚举原因 + 引用）并追加一条 system 事件
   `duplicate_outbound_blocked: <reason> <ref>`。
2. 兜底判据的 anchor 必须**两侧各取一次**。初版把自己的 `AnchorMessageID` 与自己比，恒真，
   会把兜底退化成「同会话 + 10 分钟内」从而误拦合法追答（DF1）；已改为比较兄弟项对应
   action 的 anchor，并用 `TestSameTurnAnchorRequiresBothSides` 钉住。

**测试**（`bridge/action_plan_duplicate_test.go`）：origin 链接命中并断言枚举原因与
`<item>#<action>` 引用、且不将轮次置 ignored——该用例的 fixture **只可能走 origin 链**
（兄弟项锚点不同、attempt 不带会话、触发集不相交，兜底判据无法命中），并先跑一次「摘掉 origin 链
⇒ 不得拦」的对照，所以它测的确实是主判据而不是「两条腿随便哪条」。此前共用 fixture 同时满足两条
判据，把 origin 链两个 `==` 都打断该用例仍然 PASS（评审 `246728055` 实测，我方复现一致）；
`Basis` 目前只进 WARN 日志、不落 attempt 记录，所以用例通过 in-package 的
`findSameTurnDeliveredReply` 直接断言 `Basis == "origin_link"`；**origin 链的第二向**
（当前项指向已投递的兄弟项，即 `bridge/worker.go` 给 execution 结果／进度轮次写的那个方向）由
`TestDuplicateGateOriginLinkIsBidirectional` 单独钉住——此前该 disjunct 在本层零覆盖（详见下面的
红名单表与分层限定）；兜底路径（共享触发集命中 / 无共同锚点与触发集
的后续追答**不**拦 / **两条都无锚点不因锚点相同而命中**）；窗口与投递态 8 个子用例（超窗不拦、
sending 拦、unknown 拦、failed 不拦、非 reply 类型不拦、无 origin 链接时会话不同不拦、
**origin 链接即使兄弟项会话字段未绑定仍成立**）；DO3（已审批不等于 override）；
归档面 4 个子用例（origin 链归档仍拦、命中标 `Archived` 且与当前视图命中对照、兜底判据从归档 plan
取锚点、同分优先当前视图）；以及三个纯函数真值表。
**定向门禁的正则要选得到这四条守卫**：`TestDuplicateOutboundWindowStaysWithinResidencyFloor`、
`TestEchoGuardWindowIsTheOnlyWindowLiteral`、`TestSuppressedEchoIsLoggedOnceAtInfo`、
`TestSuppressedEchoLogDedupeIsBounded`（后两条前缀不是 `TestEcho`，早期几轮用的
`TestDuplicate|TestEcho|TestOutbound|TestSyncMessages|TestSameTurn` **选不到它们**）。
复算用：`go test ./bridge ./dingconfig -run 'TestDuplicate|TestEcho|TestOutbound|TestSyncMessages|TestSameTurn|TestSuppressedEcho|TestInboxTerminalRetention' -count=1`。

**origin 链变异的红名单（按方向分开给，两向覆盖面不同）**

跑法：`go test ./bridge ./dingconfig -count=1 -run 'TestDuplicate|TestEcho|TestOutbound|TestSyncMessages|TestSameTurn|TestSuppressedEcho|TestInboxTerminalRetention'`；
样本域 **含 `TestDuplicateGateOriginLinkIsBidirectional` 的树**（一条命令可判真假：
`git grep -q TestDuplicateGateOriginLinkIsBidirectional -- bridge` 为真）；本表实跑于 **`eae2bb59b`**，
即补完第二向用例的那一笔（评审 `246881797` 给出复现，我方在 `eae2bb59b` 上独立跑同一枚变异的
三个方向一致：基线绿、摘第一向红 4 leaf、摘第二向红 1、两向都摘红 5＝两者并集；读数见下）。
⚠️ **不要写成「`3a693c185` 之后的树」这类开区间**：`git rev-list --count 3a693c185..eae2bb59b` = 1，
而紧邻下界的那棵树 `3a693c185` 自己不含第二向用例（上面那条 `git grep` 在它上为假），在它上面
读表的第 2 行是 **0 红**而不是 1 红——照开区间去二分的人会以为表已经核过，实际核的是没写出来的那一棵。
⚠️ **谓词必须写清是哪一向**：`originLinked` 是两个 disjunct 的或，而此前几轮实跑用的补丁形状
`originLinked := false && (` 在 Go 里按优先级展开成 `(false && X) || Y`，**只打断第一向**
（sibling→item）；表里若笼统写「两向一律打断」，读者会以为第二向也被核对过。三向读数（leaf 用例）：

| 变异 | 红名单（leaf） | 条数 |
|---|---|---|
| 只摘第一向 `sibling.OriginItemID == item.ID` | `TestDuplicateGateBlocksOriginLinkedSibling`、`…RespectsWindowAndDeliveryState/origin_link_holds_even_when_the_sibling_conversation_is_unset`、`…ScansArchivedSiblingPlans/origin-linked_archived_delivery_still_blocks`、`…ScansArchivedSiblingPlans/the_hit_is_reported_as_archived_so_blocked_ref_stays_interpretable` | **4** |
| 只摘第二向 `item.OriginItemID == sibling.ID` | `TestDuplicateGateOriginLinkIsBidirectional` | **1** |
| 两向都摘（`false && (X \|\| Y)`） | 上面 5 条 | **5** |

**第二向此前是零覆盖，不是「已经核过」**：本闸用例族里所有 fixture 都把 `OriginItemID` 写在
**兄弟项**上（或清成空串），`newRoundItem` 也不收 origin 形参 ⇒ 当前项的 `OriginItemID` 在样本内
恒为空，第二 disjunct 永假；实测（**在补本用例之前的树上**，如 `3a693c185`）把该 disjunct 整个摘掉，
上面那份 scoped 命令**零红**（正控：同一命令下摘第一向红 4 条）。⚠️ 这句「零红」**带树标才成立**：
同一枚变异在含本用例的树上红 1 条，即上表第 2 行。而生产侧这半边是**活的**——`bridge/worker.go` 给
execution 结果轮次与进度轮次写 `item.OriginItemID`，`bridge/execution_sessions.go` 跨会话携带它，
`findSameTurnDeliveredReply` 自己的注释也明写两向。已由 `TestDuplicateGateOriginLinkIsBidirectional`
补上（当前项带链接、兄弟项不带，且锚点／触发集／会话三项都不重叠，配先断「摘掉链接不得拦」的对照）。

**分层限定（同一判据在两层覆盖面不同，别互相替代）**：`item→sibling` 这半在 **CLI resolver 层**
一直有测试——`cmd/cc-stand/inbox_cmd.go` 的 `resolveRelatedRounds` 同样两向解析，
`TestResolveRelatedRoundsLabelsDirection` 一次断言两向（打断任一向都红，且因 `t.Fatalf` 短路，
两向是前后而非并列读数）。缺的只是 **bridge 闸门层**这一处。所以「第二向无测试」这句必须带层级限定，
否则下一位可能去补一条 CLI 层已存在的用例形状，或反过来以为 resolver 那半也不用测。
另：「测试面只有 5 处 `OriginItemID` 赋值」这个说法只对**赋值形**成立，而且只对 **`3a693c185`** 那棵树
成立（谓词 `grep -rn '\.OriginItemID *=' --include='*_test.go' bridge`；`eae2bb59b` 补第二向用例后是 **9** 处）。
复合字面量初始化另有 **8** 处（谓词 `grep -rn 'OriginItemID:' --include='*_test.go' .`）：7 处在
`cmd/cc-stand/inbox_metadata_test.go`，1 处在 `bridge/mission_test_helpers_test.go`，都不属本闸用例族
（初版写「另有 7 处，都在 `cmd/cc-stand`」，漏了 bridge 那 1 处；我方按评审 `246881799` 的三件套
自查本段时核出——规矩自己犯它要防的那类错）。
计数式断言必须带谓词原文 + 样本域，这里按此更正。

**表的历史（保留，因为它是这张表最容易被误用的地方）**：

> **改前对照（这一行才是这张表最有信息量的部分）**：同一枚变异（第一向）、同一 scope 在 **`db6fc251b`** 上
> 只红 **3** 条，缺的正是 `TestDuplicateGateScansArchivedSiblingPlans/origin-linked_archived_delivery_still_blocks`
> ——它当时仍用共用 fixture（兄弟项锚点同为 `m-a`、attempt 带 `duplicateTestConversation`），
> 兜底判据把 blocking 与 `DeliveryBlockedRef` 两条断言都满足了。该子用例的隔离落在 `8ccbf4063`，
> 所以 4 条这个数**只在 `8ccbf4063` 及之后成立**（评审 `246873986` 两棵树各跑一次核出本表初版把
> 树标写早了一笔；初版写的是 `db6fc251b`，等于在文档里宣称这条子用例已经隔离过）。
`TestDuplicateGateBlocksOriginLinkedSibling`、
`TestDuplicateGateRespectsWindowAndDeliveryState/origin_link_holds_even_when_the_sibling_conversation_is_unset`、
`TestDuplicateGateScansArchivedSiblingPlans/origin-linked_archived_delivery_still_blocks`、
`TestDuplicateGateScansArchivedSiblingPlans/the_hit_is_reported_as_archived_so_blocked_ref_stays_interpretable`
（共 4 条；最后一枚子用例的报文是 `Basis = "conversation_anchor", want origin_link`，即兜底判据不仅补上了
blocking、还把自己的名字写进了 `Basis` ⇒ 线上日志在这种情形会归因成 `conversation_anchor`）。
`TestDuplicateGateScansArchivedSiblingPlans/a_tie_prefers_the_current_view…` **刻意不在名单内**：
它钉的是 `keep()` 的同分优先规则，fixture 故意同时满足两条判据，用例注释已写明这一点。
另外三枚历史变异仍被现有用例抓到：DF4 收窄成只认 `sent` ⇒ `TestDeliveryCountsAsOutbound` +
`still_sending` / `degraded_to_unknown`；去掉 DF1 的 `sameTurnAnchor` 守卫 ⇒
`unrelated_follow-up_in_the_same_conversation_does_not_block` 与 `TestSameTurnAnchorRejectsAnchorlessPair`；
把 `skipped/failed/pending` 也算作已外发 ⇒ `failed_delivery_never_went_out` + `TestDeliveryCountsAsOutbound`。

**没有覆盖的**：并发窗口（DF5）。当前测试文件里 `go func|sync.WaitGroup|t.Parallel` 命中 0，
所以「双发可复现」这件事只有评审方的一次性复现与本文的代码链论证，没有回归用例；闭合实现时
应连同 `beforeOutboundActionClaim` seam 一起补一条并发用例。
**接线证明**：`TestExecuteActionPlanWiresTheDuplicateGate` 走真实 `ExecuteActionPlan` + 录制型
fake DWS，断言平台 `message send` **未被调用**；反向变异（拆掉接线）后该测试 FAIL 且 attempt
直接变 `sent`（即重复会真发出去）。「函数有效」与「函数被执行」是两件事，这一条钉后者。

## 拦下之后的账：不上浮 `sent` + 显式重发（R2 收口笔，2026-09-22）

**原有缺陷**：闸门本身按设计工作 —— execution
结果轮的受理回执 attempt 落 `skipped` + `duplicate_outbound_same_turn` + `<item>#<action>` 引用，
平台 `message send` 未被调用 —— 但**账记错了**：finalize 只看 `actionPlanHasReply`，不看那条 attempt
是否 `skipped`，于是该轮仍落 `StatusSent` + `SentAt`；`cc-stand reply` 因此拿到
`{"status":"sent"}`（控制台同款），而 item 终态随即关掉本轮所有回复通道（`already_sent`），
`RetryActionPlan` 的入口门要 `Status == StatusFailed` 于是短路，`recoverActionPlan` 的 skipped 分支
要 owner-reply Decision（本闸按设计不写）。唯一可行补救是控制台 `DirectSend`，且它落成**新条**
（`origin_item_id` 为空）。对冻结块的后果最直接：**`sent` 被用在一个平台从未受理的投递上**。

（跨仓冻结块机制已退役，现判据见 docs/peer-handoff-epic.md 的交接契约节。本节两处「冻结块」
是当时的历史设计记录，保留原文不改写。）

**修法（两半，都落在「账」上，判据与闸门语义零改动）**：

1. **不上浮 `sent`**。`duplicateBlockedReplyAction(item)`（`action_plan_duplicate.go`）给出
   attempt 级判定 —— 读 `DeliveryBlockedReason` 枚举而不是散文 —— 并成为所有「这轮到底发出去没有」
   读取点的唯一来源：
   - `ExecuteActionPlan` finalize：命中则 item 落**非终态** `StatusFailed`、**不盖 `SentAt`**、
     `Error = duplicateOutboundBlockReasonText`（文案点明「同轮已有外发」与「需人工显式重发」）。
     `AsyncExec` 分支同理不再盖 `SentAt`（执行中的结果轮不发那条占位）。
   - `submitActionPlan` 返回 `status="failed"` + 一条机器可读 problem
     （`Path: "action:<id>"`、`Reason: duplicate_outbound_same_turn`）；
     `appendReplyToActionPlan` 同判据返回 `"failed"` —— 两个回复入口口径一致。
   - `existingActionPlanResult` 把「被本闸拦下的 `skipped`」映射为 `failed`。这条**对修前落盘的
     记录同样生效**：那些记录的 item 级状态仍是 `sent`，而程序通知的状态取自这个映射 ⇒
     冻结块「`sent` ⇔ 平台投递成功」在历史记录上也不再被违反。
2. **保留显式重发路径**。operator 的重发入口是 `RetryActionPlan`（同一条 item，因此
   origin 链接保留、不产生无 origin 的新条、不新占轮次）：`actionAttemptRetryable` 在
   `failed`/`partial_failed` 之外接纳「被本闸拦下的 `skipped`」；重发时清掉 block 记录并盖
   `DeliveryBlockedOverrideAt`（`bridge/action_plan.go` 新增字段，`omitempty`，旧状态文件可读），
   **闸门只认这一枚 override**（DO3：审批态不是 override —— 批量审批两份 plan 正是 11:27 的成因）。
   `sending`/`unknown` 仍走 `ReconcileActionPlan`；其它 reason 的 `skipped` 不因此被重试。
   刻意保持关闭的两条：模型回复通道（`appendReplyToActionPlan` 照旧拒绝）与 `recoverActionPlan`
   的 skipped 分支 —— 重启不得把「拦下」自动变成第二份声音，重发必须由 operator 显式发起。
   闸门放行 override 时记一条 INFO（含 item/action/override 时间戳），审计上宁可出现两次。

回归测试须覆盖：被拦的当前轮与修前记录都不能返回 `sent`；显式重发保留原 item 和 origin 链接且只发送一次；没有共同来源的程序通知不能被误拦。执行结果记录在关联 CR 评论中。

## 未实现部分（P2–P4）

- **P2**：G1（提交时打 `ConflictRef`、`auto`/`always` 不自动投递）。当前只有 G3，所以 `auto` 档下
  第二份 plan 仍会走到投递前才被拦（结果正确，但 operator 看到的是 `skipped` 而不是「待裁决」）。
- **P3**：G2 审批面暴露冲突 + 显式 override 留痕（含「批量审批不得隐式 override」）。

  ⚠️ **这段在 2026-09-18 收窄过一次、2026-09-22 收口笔后再收窄一次，两次读数都保留**（避免下一位
  照着旧结论去找已经修掉的症状）。2026-09-18 的实测是「在被拦的那一条上，只有控制台直发
  （DirectSend）真的走得通」：拦下之后该轮仍被 finalize 成 `StatusSent`（finalize 只看
  `actionPlanHasReply`），于是 `cc-stand reply` 对终态直接返 `already_sent`；控制台 `Engine.Reply` 报
  `inbox item … is already sent`；`RetryActionPlan` 的入口门要 `Status == StatusFailed`（在 attempt
  白名单**之前**短路，且报错文本指向「未审批」这个错误方向）；`recoverActionPlan` 的 skipped 分支要
  求 `Decision.Reasoning == ownerReplySkipReason`，本闸按设计不写 Decision ⇒ 落 `default` 变回
  `draft`。DirectSend 能发，但它落成**新条**（`origin_item_id` 为空），本轮的 reply 通道本身是断的
  ⇒ DF4 那句「较便宜的错误是拦下第二条、operator 可以重发」当时取不到它的便宜。
  **收口笔改掉了其中两条**（见「拦下之后的账」）：拦下不再落 `sent`（落非终态 `failed` + 不盖
  `SentAt`），因此 `RetryActionPlan` 现在把被拦 attempt 重新置 `pending` 并盖
  `DeliveryBlockedOverrideAt`，重发落在**同一条 item** 上（origin 链接保留、不产生无 origin 的
  新条、不新占轮次）。仍**刻意**关闭的两条：`cc-stand reply` / 控制台 `Reply` 不得当 override
  （模型回复面不因重试而重开），`recoverActionPlan` 照旧不猜（重启不得把「拦下」自动变成第二份
  声音）。所以 P3 剩下的是「提交/审批阶段就把冲突摆到 operator 面前」（含批量审批不得隐式
  override），它**不再是**恢复本轮外发的唯一入口。
- **P4**：窗口进 `dingconfig`（defaults / validation / 文档），与 R3 的 `takeover_window` 统一量级来源。
- **R8 的其余部分**：本次只给 reply 拦截加了枚举原因；`superseded` / `failed` 等终态转移仍无
  机器可读原因（来文 R8 的完整范围），属同一 Story 的待办部分。

## 验证等级

按 `docs/agent-interaction-verification.md`：

- **P1/P2 = L1**：同源判定、三道闸的状态转移、override 语义都是确定性状态机，用真实 store +
  构造的 attempt/plan 即可断言（含反向变异：拆掉任一道闸必须有测试变红）。
- **P3 含 Web 面**：需 `cd web && pnpm test`（含 `web/scripts` 守卫）；若审批响应新增字段，
  `web/src/types/api.ts` 与后端投影必须同改。
- **真实链路 = L3**：`auto`/`always` 档下会产生真实钉钉写入，需单独授权后只跑最小链路；
  本机 MDM 会 SIGKILL 临时目录 ad-hoc 二进制，`make test-integration-ci` 与 L2 回放工装
  （`make eval-proxy` → `TestProxyModelReplay`，实测 600s 超时、子进程不返回）在本机均不可用，
  以 CI 与授权环境为权威。
- **模型可见面**：本设计**不改**提示词与 turn context（DO5 要求判定不进模型），因此不引入
  新的 L2 面；若日后把冲突事实注入 turn context，需重新定级。

## 涉及文件（实现时）

- `bridge/action_plan_engine.go`：`submitActionPlan`（G1）、`approveActionPlan`（G2）、
  `ExecuteActionPlan` / `ReconcileActionPlan` / `recoverActionPlan`（恢复态）、
  `RetryActionPlan`（已实现：operator 显式重发）。
- `bridge/action_plan_reply.go`：G3 与 `skipActionPlanReplyForOwner` 同层，但用**独立**的原因常量。
- `bridge/action_plan.go`：`ActionAttempt` 的 `DeliveryBlockedReason` / `DeliveryBlockedRef` /
  `DeliveryBlockedOverrideAt`、`ActionPlan` 的 `ConflictRef`。
- `bridge/types.go`：`InboxItem.OriginItemID`（已有，P8）作为主判据输入。
- `dingconfig/config.go`：窗口 `W` 字段 + defaults + validation。
- `bridge/server.go` 与 `web/`：审批面暴露冲突与 override。
- 文档：本文、`docs/send-policy-design.md`（与 `send_policy` 三档的交互）、
  `docs/action-plan-todo-design.md`（plan/attempt 状态机）、`docs/response-plan-design.md`
  （revision CAS 与投递状态）、`CHANGELOG.md`。
