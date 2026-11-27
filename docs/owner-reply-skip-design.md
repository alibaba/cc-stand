# 发送前校验：本人已回复则跳过 AI 发送

> 状态：已采纳（2026-07-15）。本文档记录 `bridge` 在自动发送 AI 回复前，检测账号本人
> 是否已经手动回复，并据此自动跳过发送的运行时语义。

## 背景

cc-stand 辅助个人钉钉账号：cc-stand 和「用户本人」共用同一个钉钉身份。单聊里典型时序是

```text
对方发消息（触发消息）
  → proxy 决策、生成回复
  → bridge 按 send_policy 自动发送
```

但 agent 从决策到发送有真实时延（proxy 思考、execution）。这段时间里，如果用户本人已经
在钉钉客户端手动回复了对方，那么 AI 再自动发一条就是重复/冲突。用户诉求是：

> 单聊中，如果用户本人在触发消息之后进行了回复，AI 不要继续发送，发送前应做一次校验，
> 有本人回复就把当前生成的 AI 回复自动忽略掉。

该保护不能把账号本人对 Proxy 的显式指令本身误判为「本人已回复」。若本轮
`TriggeredMessageIDs` 精确命中本人消息，只从 pre-round 与发送前两层 owner-reply guard 的
候选集中排除这些指令消息，让 Proxy 正常介入；显式 trigger 之后若本人又手工回复对方，
后续普通本人消息仍按原规则抑制重复 AI 回复。

群聊里很难可靠判断「本人回复的是不是你要回复的那条消息」（除非是带引用的点击回复），
所以本期只做单聊，群聊留待后续。

## Pre-round 检查点（agent 启动前）

除发送前校验外，bridge 在 `launchClaimedRound` 中（`message_process_delay` 之后、
`runClaimedRound` 之前）新增了 pre-round owner-reply guard（`skipRoundIfOwnerReplied`）。

目的：如果 owner 在 agent 启动前已经回复，直接标记 ignored 并跳过整个 agent session，
避免消耗 token。发送前校验防止"白发"，pre-round 检查防止"白跑"。

与发送前校验的区别：

- pre-round 使用 **local-only** 检查（`ownerRepliedSinceTriggerLocal`），不做 DWS poll。
  daemon 每 `listen_interval`（~1s）轮询一次，owner 回复最迟 1s 已在本地 store，
  无需额外网络请求。这保证 pre-round 检查是微秒级的，不给正常消息增加延迟。
- 发送前校验仍保留完整 DWS poll（`ownerRepliedSinceTrigger`），作为兜底覆盖
  owner 在最后一个 poll 间隔内回复的极端情况。
- 受**独立**开关 `ShouldSkipPreRoundOwnerReplied()` 控制（见「配置开关」），仅作用于
  单聊，fail-open。

配合 `message_process_delay: 10s~15s` 使用效果最佳：delay 给 owner 留出回复窗口，
guard 在窗口结束后检查本地消息，命中则跳过 agent。

### 命中时留下证据

`ownerRepliedSinceTriggerLocal` 除了返回布尔结论，还返回 `ownerReplyEvidence`：命中
的 self 消息 id / open message id / 时间，或「控制台直发」标记。pre-round 把它拼进
`Decision.Reasoning`：

```text
pre-round: 本人已回复，跳过 agent session（证据: self 消息 <message_id> @ <RFC3339>）
```

稳定前缀 `preRoundSkipReasonBase` 不变（既有匹配不受影响），证据只是后缀。消息正文
**不进** reasoning，避免把私聊内容写进状态与日志。同一批字段也进 `slog`。

为什么必须有证据：现场排查中，19 条 `ignored` 的真实原因不是「人类本人回了」，而是
同账号的云端实例先回了。只有 `本人已回复` 这一行时，operator 无法区分这两种情况，
只能去读源码。

## 适用范围与不变量

1. 仅作用于单聊订阅（`sub.Source.Type == "user"`）。群聊不做此校验。
2. 仅作用于 AI 自动发送路径，即 `send_policy` 为 `auto`（普通 `reply`）或 `always`
   （`reply` 与 `reply --draft`）时的自动发送分支。
3. 不影响人工审批发送：`approval` 草稿、用户手动点「发送」/`Reply`、`DirectSend`
   都是人类的明确动作，不做此拦截。
4. 本人显式触发消息本身不做此拦截。判定依据是 `TriggeredMessageIDs` 与本轮本人消息 ID
   的精确交集；豁免只属于这些消息 ID，不扩大到整个 Round 或其后的普通本人回复。
5. 校验失败（如 DWS 拉取报错、本地无消息、身份缺失）时**放行发送**（fail-open）。
   静默吞掉合法 AI 回复比偶发重复更糟；本功能是尽力而为的去重，不是强一致门禁。
6. 发送策略、审批、回显过滤、execution 不发送等既有不变量不变。本功能只在
   `internalReply` 自动发送分支前面加一道跳过判断。

## 配置开关

### 两道闸是独立开关

owner-reply guard 有**两个**检查点，各自有独立开关：

| 闸 | 字段 | 作用 | 默认 |
|---|---|---|---|
| 发送时 | `skip_if_owner_replied` | 防止真人已接手后 AI 重复外发 | 开启 |
| pre-round | `skip_pre_round_if_owner_replied` | 省下一次 agent session 的 token | 继承发送时开关 |

`skip_pre_round_if_owner_replied` 为 `nil` 时继承 `skip_if_owner_replied`，因此存量
配置行为完全不变；显式写 `true`/`false` 后两者解耦。

为什么必须拆开：两个开关合成一个时只能全有或全无。同一钉钉账号被多个消费方共用
（典型：云端数字员工实例 ~2s 内先回，本机 cc-stand 30s 轮询）时，另一个实例发出的
self 消息与本人手动回复在 DWS 层**不可区分**，pre-round 闸会让本机实例对所有单聊
静默失效——不报错、不告警，Inbox 里只有一行 `ignored`。而想关掉它就同时失去了发送时
的防重复安全网。拆开之后可以选择「不跳过处理、但发送前再判一次」。

### 共同规则

- 使用 `*bool`：`nil`（旧配置未写）按继承/开启处理，显式 `false` 关闭。
- 语义上「不发送」是更保守的方向，且这是用户明确期望的默认行为，因此默认开启。
- 访问统一走 `ShouldSkipOwnerReplied()`（发送时）与
  `ShouldSkipPreRoundOwnerReplied()`（pre-round）。
- Web 控制台高级配置里两个开关并排展示；前端用 `?? true` 呈现默认开启，pre-round
  开关的有效值按 `skip_pre_round_if_owner_replied ?? skip_if_owner_replied ?? true`
  呈现。
- CLI：`cc-stand subs edit <id> -skip-if-owner-replied true|false`、
  `-skip-pre-round-if-owner-replied true|false|inherit`。`inherit` 把字段清回 `nil`，
  恢复继承语义。
- 群聊订阅两个开关都无实际效果（校验只在单聊生效），UI 只在单聊订阅展示。

## 判定算法

`Engine.ownerRepliedSinceTrigger(ctx, sub, item)`：

```text
若 sub 非单聊 → false

ownerTriggers = TriggeredMessageIDs 与本轮本人消息 ID 的精确交集
latestOwnerTriggerTs = ownerTriggers 中最新消息时间
  // 后续候选扫描只排除这些 Proxy 指令消息，不提前结束整轮判定

triggerTs, peerIDs, hasPeer = triggerBoundary(item)
  = 遍历本轮消息，取其中**非本人（对方）消息**的最大 CreateTimeUnixMilli 为 triggerTs，
    并记下这些对方消息的 id（peerIDs）。这才是 AI 正在回复的“触发边界”。
若 hasPeer=false 或 triggerTs<=0 → false

guardBoundaryTs = max(triggerTs, latestOwnerTriggerTs)
  // 显式 trigger 是更新的介入指令：它之前的本人回复被新指令覆盖，之后的本人回复仍表示真人接手

// 本地 DirectSend 快速命中：控制台直发只 Upsert 一个 Direct=true 的 InboxItem
// （SentAt 置位），不 AppendMessages，因此在 DWS 回显落地前对下方 candidate 扫描
// 不可见。若同订阅存在 SentAt >= item.CreatedAt 的 Direct item → 视为本人已回复 → true
// （边界用 item.CreatedAt 而非 triggerTs：SentAt 与 CreatedAt 同为本地壁钟，
//   避免与钉钉服务端 triggerTs 跨时钟比较在时钟漂移下误抑制合法发送）
if ownerDirectSendSinceTrigger(sub.ID, item.CreatedAt) → true

candidates = item 本轮全部消息  ∪  messagesAfter(sub, guardBoundaryTs-1)
  messagesAfter = 本地仓库 LoadMessages(after=guardBoundaryTs-1)
                  ∪ 一次**短超时（ownerReplyGuardPollTimeout=8s）**只读 DWS Poll
                  按 message id 去重；Poll 报错/超时/调用方取消只用本地仓库并记日志（fail-open）

recentEchoes = outboundEchoes(sub, dingconfig.EchoGuardWindow)   # 旧名 recentOutboundEchoes，已于 2026-09-18 删除
roundEchoes = 当前 Round 的 ActionPlan + ActionPlanHistory 中全部已 sent reply attempt
  = remote_message_id 精确集合 + outbound_content_hash 精确集合
  // 不设时间窗，只限当前 Round；ActionAttempt 持久化，daemon 重启后仍可恢复

对每条 candidate：
  若 id 在 peerIDs 中 → 跳过（这是触发消息本身）
  若 id 在 ownerTriggers 中 → 跳过（这是本人给 Proxy 的明确指令）
  若 CreateTimeUnixMilli < guardBoundaryTs → 跳过（只看最新有效介入边界**及之后**，>= 兼容同毫秒）
  若非本人消息（isSelfMessage=false）→ 跳过
  若命中 roundEchoes → 跳过（本 Round 已确认发出的 continuation/final reply）
  若命中 recentEchoes → 跳过（cc-stand 近期其他回复/中间消息）
  origin = classifyOutboundOrigin(msg, isLocalOutbound=false)   // 出站归属三态，见下
    msg.AgentSent = yes → peer_instance（同账号的另一个 AI 消费方）→ **跳过，不算本人回复**
    msg.AgentSent = no  → owner_human（平台明确是真人手打）→ 返回 true
    msg.AgentSent 未知  → unattributed → 按 unknownAgentSentOrigin 裁决
                          （当前 = owner_human → 返回 true，即保留 R1 之前的行为）
  否则 → 存在本人手动回复 → 返回 true

否则 → false
```

要点：

- **本人显式 trigger 仅豁免自身消息 ID**：`explicitOwnerTriggers` 只接受
  `TriggeredMessageIDs` 与 `item.AllMessages()` 中本人消息 ID 的精确交集，不根据关键词文本猜测。
  最新显式 trigger 同时成为新的时间边界：它之前的普通本人回复被这条新指令覆盖，Proxy 可以介入；
  它之后的普通本人回复只要自身没有真正触发本轮，仍会被 guard 识别并抑制重复回复。
- **触发边界取对方消息，不是全部消息的 max**。否则会漏判两类：①本人回复落在对方
  消息的聚合窗内、被并入同一 Round，此时 max 就是本人回复自身，会被自己排除；
  ②与触发消息同毫秒发出的本人消息（严格 `>` 会漏）。排除 peerIDs 后用 `>= triggerTs` 解决。
- **候选集含本轮消息**，可以捕获被并入同一 Round 的本人回复；另外叠加新拉取的消息。
- **出站归属三态（R1）**：一条 self 消息可能来自三种主体——真人本人、本实例、同账号的
  **对等实例**（云端数字员工、另一台机器上的 cc-stand）。平台不报「哪个实例」，但报
  「是否 AI 发送」：`platformapi.Message.AgentSent` 三态（`yes` / `no` / 未知），由
  `platform/dingtalkdws` 的 `normalizeMessage` 从 `messageAiSendFlag` 映射（钉钉对真人手打
  **不带该字段**，所以在该平台上「缺失」是肯定的 no 而不是未知；未知只出现在存量归档消息
  与没有该信号的平台）。「是不是本实例发的」仍由既有出站绑定回答（`roundEchoes` /
  `outboundEchoes`（旧名 `recentOutboundEchoes`）/ `bindOutboundMessage`），因此三态是**确定性代码**推导，不需要模型
  从文本猜（PI2）。判据收窄为「`IsSelf` 且非本地出站且非 AI 发送」才触发 guard。
- **未归属（`AgentSent` 未知）的 fail 方向是一个具名常量**：`unknownAgentSentOrigin`
  （`bridge/engine.go`）当前 = `originOwnerHuman`，即保留 R1 之前的行为。选这个方向的理由：
  guard 多触发一次只是**抑制**一轮，结果以 `ignored` + 可读证据留在 Inbox，operator 能看见并
  撤销；guard 少触发一次是**多发一条对外消息**，撤不回。对端来文曾主张相反方向（fail 向对等
  实例、本机照常补答，理由是其 §2.1「错答案比晚答案更伤」），**已于 2026-09-16 撤回**
  （`docs/reviews/2026-09-16-peer-instance-coordination-followup.md` §1 W1）：一是代价不对称的
  论证未把「不可撤销」计入权重，二是下面的适配器事实使其依据失效。若日后要翻这个方向，
  必须同时改常量、本节与 `TestUnknownAgentSentOriginIsResolvable`。
- **这个分支到底什么时候会走到**（很重要，别误读）：钉钉适配器对**真人手打回 `no`**（缺字段
  就是肯定的 no）、对 AI 发送回 `yes`，所以**钉钉实时链路上 `unknown` 永不出现**；它只剩两种
  来源：① R1 之前归档的存量消息（`AgentSent` 为零值），② 未来不报该标识的其他平台。
  因此 `unknown → owner_human` 的实际语义是「**存量归档消息一律视为本人已回复**」（provenance
  不可知时保守抑制），而**不是**钉钉实时链路的常态路径；来文 §2.1 那个现场拓扑是被确定性
  三态修好的，与 fail 方向无关。
- **归属判定用正向证据，不用排除法；且证据分两档**：`matchesLocalOutbound` 返回的不是 bool
  而是 `localOutboundMatch` 三值，因为两种命中的证据强度不同，混为一谈就是「把观测写成断言」：
  - **ID 级确证**（`localOutboundByID`）：命中本实例从投递回执记录的 `RemoteMessageID`
    （**任何投递状态**，因此对账把 attempt 降级出 `sent` 之后仍然认得），或本轮已发 reply
    attempt 的 remote id。这条消息**就是**我们发的那条。
  - **内容级或然**（`localOutboundByContent`）：只命中内容指纹（本轮回执的 content hash 或
    订阅级 10 分钟回显）。它回答的是「正文与本站某条出站相同」，**不回答「谁发的」**：
    共用同一份披露模板的对等实例会发出同形正文，本人也可能在窗口内引用/转发我们自己
    的回复。
  两档对 **guard 结论** 等价（`self_instance` 与 `peer_instance` 都不触发），差别只在观测面：
  `outboundProvenanceConflict` **只接受 ID 级**，日志带 `local_outbound_evidence` 字段点名是哪一档，
  内容级命中另有一条 Info 明说「仅内容指纹、非 ID 级」。本实例出站能逃出内容指纹的三条口子
  （对账降级、echo 窗 10 分钟与 `replyBindingWindow` 15 分钟的间隙、发出与回读之间改过披露
  文案/@ 目标）由 ID 级那条腿覆盖，不再被归因成对等实例。
- **两个已知边界（登记，不隐藏）**：
  1. **驻留面**：`subscriptionOutboundMessageIDs` 只扫 `ListInboxForSubscriptionFor`，即**内存驻留**
     轮次；已逐出到 SQLite 归档的终态轮次不在里面。因此进程重启或逐出之后，早期轮次的 remote id
     会悄悄退出集合，那部分消息回到「内容指纹 + AI 标识」路径。影响的是**观测面**（F3 冲突信号
     少报），不是判定正确性；改用带归档的合并视图会把整表读放到每轮 guard 路径上，不值得。
  2. **方向**：ID 腿接进来后，它对 guard 的作用只能是「**去掉**触发」（命中即 `self_instance` ⇒
     `firesOwnerReplyGuard()` false）。改动前这条腿不存在，误绑一个 id 至多无害；改动后若
     绑定逻辑把某个不是我们出站的 id 写进 `RemoteMessageID`，就会静默压掉一次本该触发的本人回复。
     这条腿依赖的是消息上的 **`message.IsSelf` 字段**而不是 `isSelfMessage()` 方法：该字段由
     cc-stand 自己覆写（`markSelfMessage` / `enqueueMessage`），适配器只读不写，因此身份退化时
     它恒为 false（见 §10.3 那条链）。
     **已核的无污染路径**（写下来作为后续改绑定逻辑的论证义务，不是「已证明安全」的结论）：
     `bindOutboundMessage`（`bridge/action_plan_recall.go:75`）有四道闸——`OpenMessageID` /
     `ConversationID` 非空且 `message.IsSelf`、`OutboundContentHash` + `RemoteConversationID` +
     `RemoteProfileTag` 全部相等、参考时刻在 `replyBindingWindow`（15 分钟）内、以及
     **`len(candidates) != 1` 直接 return**（不猜）；回执绑定只登记 receipt 里的 id。
     这四道是**摘要**：同一批 `if` 里另有 4 个**同向收紧**的 conjunct（`CreateTimeUnixMilli != 0`、
     `attempt.Type == ActionTypeReply`、`Status ∈ {sending, sent}`、`RemoteMessageID == ""` 即未绑过），
     以及变更事务内的第五道保险（写入前再查一次 `RemoteMessageID == ""`）；它们只会让绑定
     **更难**发生，所以这份摘要低报了安全性、没有高报。
- **命中要能被看见**：`ownerReplyEvidence.Origin` 进 pre-round 忽略理由，未归属时文案是
  「未见 AI 发送标识，按保守方向视为本人」而不是「本人手打」。日志同样只记消息 id 与时间戳，
  **不记正文**。
  ⚠️ 这条证据**只覆盖存量归档消息与不报该标识的平台**：钉钉适配器把「字段缺失/改名」
  映射为肯定的 `no`，所以钉钉侧的 F3 走的是 `originOwnerHuman` 分支、与真人手打完全同形
  （无 Warn、无差异标签）。钉钉侧 F3 的检测面是另一条：`outboundProvenanceConflict`——一条
  **能正向归属到本实例**（命中我们记录的 remote id / echo）却被平台报成「非 AI 发送」的
  消息，就是标识已移动的确证，`resolveOutboundOrigin` 会为它打 `slog.Warn`。
- **本人识别**统一用 `Engine.isSelfMessage`（基于持久化 `self_info`），不依赖存量
  `is_self` 字段，DWS 现拉的未标记消息同样可判定。
- **排除自身回显** `outboundEchoes(sub, window, includeDirectSends=false)`：cc-stand 发出的 AI 回复也是“本人消息”，
  必须排除。（**2026-09-17**：摄取侧现在走 `outboundEchoFilter`，在内容指纹之外并上
  **ID 级证据**（回执绑定的 `RemoteMessageID`），因为实测发现平台会改写出站正文
  （markdown 列表 `1)` → `1.`、追加签名行）使指纹必然失配；guard 侧则由
  `matchesLocalOutbound` 的 ID 腿覆盖同一类情况。详见
  [`bug-outbound-echo-reprocess.md`](./bug-outbound-echo-reprocess.md) 的「ID 级回显证据」。）回显指纹来自两处并集：① InboxItem 中 **`SentAt != nil`**（而非 `Status==Sent`）的
  item——因为发送后又 execute 会把同一 item 改回 processing/superseded，但它确实已发出；
  ②进程内存 `recentSends` 环——`send()` 和 `sendIntermediate()` 发送成功后都写入，
  因此 full reply_mode 的中间消息（不写 ReplyDraft/SentAt）也能被识别为回显。
  **用户控制台 DirectSend（`Direct=true`）不算 AI 回显**：它是本人手动直发，属于“本人已回复”，
  guard 的回显集用 `includeDirectSends=false` 把它排除（否则用户直发时会被当成回显、guard 失效、
  AI 仍重复发）；PollOnce/syncMessages 仍用 `includeDirectSends=true`，避免直发回显重新触发 proxy。
  又因 DirectSend 只写 InboxItem、不 AppendMessages，回显落地前 candidate 扫描看不到它，
  故上方额外用 `ownerDirectSendSinceTrigger`（同订阅 `Direct && SentAt >= item.CreatedAt` 的本地 item）
  直接命中，覆盖“刚直发、DWS 未回显 / Poll 失败或超时”时 guard 仍重复发送的缺口。
  边界用本轮 item 的本地 `CreatedAt`（而非对方消息的服务端 `triggerTs`）：`SentAt` 与
  `CreatedAt` 同为本地壁钟，避免跨时钟比较；代价是 ingest 延迟的极窄窗口内直发可能漏判，
  而漏判的方向是“照常发送”（fail-open）而非误抑制。DirectSend 定义上就是本人动作，
  故不受 `selfInfo` 缺失影响（与消息扫描路径的 fail-open 略有不同，属故意）。
  反方向的边缘：`CreatedAt` 边界会把「本轮 item 创建后的**任何**本人直发」都算作已回复，
  即便那条直发回的是更早的消息而非当前触发；这是「本人正在亲自处理该会话」的合理启发式，
  多消息聚合轮里可能偏保守地过度抑制一次 AI 发送，属可接受取舍。
- **长 Round 不扩大全局窗口**：普通 `PollOnce` / `syncMessages` 和 guard 的订阅级近期回显仍保留
  10 分钟窗口。guard 另外读取**当前 Round** 的 `ActionPlan` 与 `ActionPlanHistory`，只接受
  `ActionDeliverySent` 的 reply attempt，不受时间窗限制。优先用已经绑定的 `RemoteMessageID`
  精确匹配候选消息；尚未绑定远端消息 ID 时，使用发送前持久化的 `OutboundContentHash` 匹配实际
  wire content。`DeliveryUUID`、DWS receipt 和上述 binding 同属持久化 ActionAttempt；DWS 历史消息
  当前不返回 delivery UUID/task ID，因此后两者不能直接与候选关联。这样 20 分钟前的
  `reply --continue` 回显不会被当作人工回复，且 daemon 重启后仍成立；证据范围只覆盖本 Round，
  不会把同订阅任意旧 AI 回复永久加入排除集。内容与远端 ID 都不同的本人消息仍按人工回复处理。
- **只读拉取**：`adapter.Poll`（单聊走 `list-direct`）不做 `MarkSeen`，与常规轮询链路
  无副作用；且用独立 8s 超时（`ownerReplyGuardPollTimeout`，注入为 Engine 依赖而非包级全局变量），
  与调用方（可能 15 分钟）的 context 解耦，list-direct 卡住不会阻塞合法发送。Poll 在
  goroutine 中执行，`select` 同时监听 `pollCtx.Done()`（超时**或**调用方提前取消都立即返回，
  不再干等满 8s）；命令执行层（`platform/dingtalkdws`）设置 `Cmd.WaitDelay`，即便孙进程
  仍持有 stdout 管道，`cmd.Output()` 也会在 ctx 取消后短暂延迟内返回，不会永久阻塞或泄漏。

## 命中后的处理

在 `internalReply` 的 auto/always 自动发送分支：先把 AI 拟发送内容写入
`ReplyDraft`（便于时间线/审计展示「AI 拟回复但被跳过」），再判定；命中则用**原子
`MutateItem`** 提交决策：

```text
MutateItem(itemID)：
  若已是终态 → 不改（committed=false）
  否则 → StatusIgnored + Decision{ignore, "默认本人回复后不再自动回复"}（committed=true）

committed=true  → 追加系统 Event + emit inbox_ignored + 返回 "skipped_owner_replied"
committed=false → 返回 "already_<当前终态>"（尊重人工已有终态）
```

为什么要原子提交：guard 判定期间会跑一次有耗时的 DWS Poll，其间人工
`Reply/Ignore/Approve` 可能把 item 推进到终态。若照旧实现无条件 emit ignored / 返回
skipped，会让 API 状态/事件与实际 item 相反。未命中时同理：`send()` 会尊重终态不覆盖，
因此 send 后会重新读取 item，若未真正进入 `StatusSent` 则返回 `already_<终态>` 而不谎报 sent。

命中不调用 `send()`，不进入 `StatusSent`，不产生浏览器「已发送」通知。

Mission-linked 必需回复是例外：它仍然不调用 `send()`，但不能把唯一恢复句柄置为
`Skipped/StatusIgnored`。Bridge 在 Inbox+Mission 联合事务中保留 `StatusDraft`、原
ActionAttempt `pending` 和 durable `owner_replied` blocker。账号本人明确审批会清除 blocker，
并因 `ActionPlanApproved=true` 绕过本 guard 执行一次；启动恢复排除带 hold 的 pending plan，
不能重新运行易失的本人回复检测后 fail-open 发送。

## 失败模式

- **同账号多实例（R1 前的已知语义边界，2026-09-16 已收窄）**：guard 原判据是「trigger 之后
  出现 self 消息」。cc-stand 只能排除**本实例**记录过的出站回显（`outboundEchoes`（旧名 `recentOutboundEchoes`）
  与当前 Round 的 sent attempts），无法把「真人在钉钉客户端手动回复」与「同账号的
  另一个消费方（云端数字员工、另一台机器上的 cc-stand）回复」区分开——DWS 历史消息
  不带发送来源实例标识（**2026-09-16 勘误：这句只对一半，归属判据实际可得，见
  下节「勘误」**）。后果是本机实例对单聊静默失效。**R1 已把判据收窄为「非 AI 发送」**
  （见「判定算法」的出站归属三态），对等实例的出站不再触发 guard；剩下的残余风险是
  下面两条。原缓解手段按优先级保留：
  ① 关掉 `skip_pre_round_if_owner_replied`、保留发送时闸，轮次仍会进 Inbox 并留下
  真实 decision（R1 后不再是必需，18 个订阅的豁免可以逐个收回）；② 用 reasoning 里的证据
  消息 id/时间确认到底是谁先回的（R1 后证据直接带 origin 三态，不再需要推断）；
  ③ 若两个实例都不该重复回复，保留两道闸并接受「谁先回谁赢」（**2026-09-16 降级：
  已知有害**，仅在两实例真值域完全重合时可接受，理由见下节）。
- **F3 平台 AI 发送标识移动或消失**：钉钉侧**不会**退化为 `unknown`——`agentSentFromRaw` 把
  「键改名」与「键在但值为空」都映射为肯定的 `no`，于是直接落到 `originOwnerHuman`，与真人
  手打完全同形：**既无 Warn 也无差异标签**，R1 之前那种过度抑制会带着最可信的标签回来。
  检测面因此是正向的那条：`outboundProvenanceConflict`（一条已能归属本实例的出站却被报成
  「非 AI 发送」⇒ 标识已移动），命中即 `slog.Warn`；人工排查入口是 `platform/dingtalkdws` 的
  `aiSendFlagKeys`。`unknownAgentSentOrigin` 的回落只覆盖存量归档消息与不报该标识的平台。
- **F4 本人用第三方 AI 工具代发**：那条消息带 AI 标识 ⇒ 判为对等实例 ⇒ guard 不触发，
  本机可能在本人已经回过之后再补一条。这是 R1 选定方向下的残余风险（登记，不消除）；
  `send_policy: approval` 是它的实际兜底，对端来文 R3 的域表可进一步收窄影响面。
- **DWS Poll 失败/超时**：只用本地仓库 + 本轮消息判定；日志记录，不阻断发送（fail-open）。
  Poll 用独立 8s 超时，不会因调用方 15 分钟 context 而长时阻塞发送；`select` 监听
  `pollCtx.Done()`，调用方提前取消也立即返回，不干等满超时；dws 命令层 `Cmd.WaitDelay`
  保证孙进程持有管道时 `Output()` 仍在 ctx 取消后返回，不泄漏进程/goroutine。
  但**本地已录得的 DirectSend**不受 Poll 结果影响：`ownerDirectSendSinceTrigger` 先于 Poll 命中，
  Poll 失败也不会丢掉已落地的手动直发。
- **本地仓库与 DWS 都无本人新消息**：不跳过，正常发送。
- **跨时钟比较（DirectSend）**：`ownerDirectSendSinceTrigger` 用本地 `item.CreatedAt` 与本地
  `SentAt` 比较（同壁钟），不再与服务端 `triggerTs` 跨时钟比较，故时钟漂移不会误把
  旧直发当成本轮回复。正常消息扫描路径内全部用服务端 `CreateTimeUnixMilli` 自洽。
- **身份缺失（selfInfo 为 nil / degraded）**：`isSelfMessage` 全部返回 false，判不出
  本人消息，放行发送。
- **判定期间人工将 item 推进终态**：原子 `MutateItem` + send 后重查保证返回状态与实际一致
  （命中返回 skipped 仅当确实由本 guard 转为 ignored；否则返回 already_<终态>）。
- **本人手动回复与 AI 拟发送内容恰好完全相同**：会被 `isOutboundEcho` 误判为回显而
  不跳过，从而正常发送——退化为「可能重复一次」，与既有回显过滤的已知局限一致。
- **持久 attempt 不完整**：正常 reply 在 DWS 调用前先持久化 `DeliveryUUID` 和
  `OutboundContentHash`，明确成功后才进入 `sent`，所以当前 schema 的已确认 continuation 总有
  可跨重启使用的内容证据。若状态被外部破坏或来自缺少这些 binding 的非当前 schema，且远端消息 ID
  也未绑定，guard 不猜 delivery UUID 与 DWS message ID 的关系，只退回既有 10 分钟近期回显规则。
- **本人在 `send()` 真正投递中才回复**：校验在 send 前完成，这个极窄竞态不覆盖；
  下轮由正常流程承接，不会形成循环。
- **本人显式触发后又继续人工回复**：仅显式 trigger 消息被排除；后续人工回复仍命中 guard，
  防止真人已经接手后 Proxy 重复发送。若订阅明确配置 `skip_if_owner_replied: false`，则整个
  owner-reply guard 关闭，后续本人消息也不会拦截 Proxy。

## 勘误（2026-09-16）：同账号多实例的归属判据是可得的

上一节「DWS 历史消息不带发送来源实例标识」**只对了一半**，而这一半被当成了不可逾越的
边界。实测（对端 hermes-team-metrics 现场 + 本机只读复核）：DWS 历史消息确实不带「哪个
实例」，但**带「是否 AI 发送」**——`messageAiSendFlag: "DWS"`，AI 发出的消息有、真人在
客户端手打的没有。该字段已被 `normalizeMessage` 原样保留在 `platform.Message.Raw` 里
（末尾 `Raw: mm`），而全仓 Go 代码对它**零消费**（`grep -in "aisend|ai_send|sendflag"
--include=*.go` → 0 命中）。

本机存量消息的只读分布（**2026-09-16 快照**，作者部署机、31 个订阅消息文件、1225 条消息，
只计数不取正文；`self` = 存储的 `is_self`，「带标识」= 三种拼写之一在 raw payload 里非空。
这是一个**会随 store 增长漂移**的切片，不是平台规格：同一台机器 2026-09-18 复测为
33 文件 / 1513 条 / 154 self / 112 带 / 42 不带；另一台部署（不同账号与历史）实测方向相反，
57 带 / 965 不带。取值域两次都只有 `DWS`）：

| | 带 AI 标识 | 不带 |
|---|---|---|
| `IsSelf`（本账号发出） | 62 | 20 |
| 非 self | 14 | 1129 |

于是「真人本人 / 本实例 / 对等实例」的三方歧义降为**确定性三态**（缺的「哪个 AI 实例」
由本地 attempt 绑定补齐，不需要模型从文本推断）：

| 消息特征 | 归属 | guard 应有行为 |
|---|---|---|
| `IsSelf` 且 `Raw["messageAiSendFlag"] != "DWS"` | 真人本人手打 | **命中**（正是本 guard 的设计意图） |
| `IsSelf` 且有标识且能 bind 到本地 attempt | 本实例 | 自身出站回声，不命中 |
| `IsSelf` 且有标识但 bind 不上 | 对等实例（云端数字员工 / 另一台 cc-stand） | **不得命中** |

第二行的 bind 能力**已存在**：`bridge/action_plan_recall.go` 的 `bindOutboundMessage`
（`outboundContentHash` + `RemoteConversationID` + `RemoteProfileTag` + `replyBindingWindow`，
`len(candidates) != 1` 时不绑）与 `currentRoundReplyEchoEvidence`。所以这不是新基础设施，
只是把「非 AI 发送」这一位加进判据。

**状态：已实现（R1）**。`platformapi.Message.AgentSent` 三态 + `platform/dingtalkdws` 的
`messageAiSendFlag` 映射 + `bridge` 的 `classifyOutboundOrigin` / `resolveOutboundOrigin`，
两道闸（pre-round 与发送时）均已收窄为「非 AI 发送」才触发；`ownerReplyEvidence` 已新增
`Origin` 字段并进忽略理由。**遗留项**：

1. ~~**fail 方向待 owner 追认**~~ → **已结案（2026-09-16）**：对端在追加件 v2 §1（W1）中
   **撤回**了「fail 向对等实例」的建议，接受 `unknownAgentSentOrigin = originOwnerHuman`；
   理由与「该分支实际只在存量归档与非钉钉平台生效」的说明见上方「要点」节。方向不再待裁，
   但仍是**显式常量 + 守卫测试**，日后翻案必须同时改常量、本文与
   `TestUnknownAgentSentOriginIsResolvable`。
2. **验证等级（已校正：之前把它归 L2 是过度保守）**：
   - 判定与证据文本由确定性单测覆盖（L1：三态真值表、对等实例不触发、真人仍触发、
     未归属回落带标签、适配器映射、ID/内容两档区分）。
   - **模型可见面为零**，因此不需要 L2 回放：`preRoundSkipReasonBase`（稳定前缀常量；实际写入的
     `preRoundSkipReason` 是每次调用由 `preRoundSkipReasonWithEvidence(evidence)` 生成的局部变量，
     值里带「（证据: …）」后缀，因此它比另一个常量**更富信息**）与常量 `ownerReplySkipReason`
     只写进 `Decision.Reasoning`、`ActionAttempt.Error` 与 system `EventRecord.Content`；而
     `bridge/turn_input.go` 消费的 item 字段里**既没有 `Events`、也没有 `Decision.Reasoning`**
     （其 `ExecutionEvents` 由 `ExecResults` / `ExecutionProgress` / `ExecutionResult` 构造），
     `bridge/prompts.go` 对 `Reasoning` **0 命中** ⇒ 这些文本不会回到任何后续 turn 的模型输入。
   - 真正变的是 **bridge 侧路由**（哪些轮次会起 proxy session），那是确定性状态机变更，
     证据形式就是 L1（模型输入未变 ⇒ 模型行为不可能漂移）。
   - 仍保留的未验证项：**真实多实例拓扑**上的端到端行为（两个实例同时在场、云端抢答后本机
     补答）未在真实链路上跑过；本机 L2 回放工装（`make eval-proxy` → `TestProxyModelReplay`）
     **已试跑并失败**：600s 超时、子进程永不返回，与 `make test-integration-ci` 同一族
     （MDM 对临时目录 ad-hoc 二进制的策略），所以本机拿不到回放证据，以 CI / 授权环境为准。

**缓解手段修订**：

- ①（关 pre-round 闸、保留发送时闸）仍是当前有效兜底，但它是**减法**——少一道省 token 的
  闸，同时不解决误判；R1 落地后可恢复默认。
- ②（读 reasoning 证据人工确认）在 R1 落地后应由证据直接携带 origin 三态，operator 不再
  需要推断。
- ③（接受「谁先回谁赢」）**降级为已知有害**：2026-09-16 的实测结果不是「谁先回谁赢」，
  而是「先回的错答案赢，正确答案 40 分钟后自相矛盾地补一刀」（对端来文 §2.1：云端实例
  秒级抢答 4 条、4 条结论全错，本机因订阅已设 `skip_if_owner_replied: false` 才没被静默
  跳过，owner 批量审批后 11:27 才发出正确答案）。在两实例真值域不同的拓扑下，③ 会让错误
  答案稳定获胜。

**覆盖缺口（现实风险，不是理论风险）**：本机 26 个 `source.type: user` 订阅中，18 个已用
「显式 `skip_if_owner_replied: false` + 参与门槛散文」代偿（两组完全重合，18/18）；剩余
8 个未适配的里，4 个是助手/机器人账号与 owner 自己的控制台订阅，另 **4 个是真人单聊**：
他们若提问本人真值域的问题，会完整复现上述事故且**无人会发现**。这是 R1 优先级最高的
现实理由。（注意 `source.type: user` 不等于「真人」：直接按类型做差会得到 8 而不是 4，
对端来文的只读脚本就漏了这一步排除。）

来源：`docs/reviews/2026-09-16-peer-instance-coordination.md` §4（对端现场实测）与
`docs/reviews/2026-09-16-peer-instance-coordination-response.md`（本机逐条只读复核）。
本节所有数字均为计数，不含私聊正文、姓名、工号与订阅 id 明文。

## 涉及文件

- `dingconfig/config.go`：`SkipIfOwnerReplied`（发送时闸）与
  `SkipPreRoundIfOwnerReplied`（pre-round 闸）字段，以及
  `ShouldSkipOwnerReplied()` / `ShouldSkipPreRoundOwnerReplied()`。
- `bridge/engine.go`：
  - `skipRoundIfOwnerReplied`（pre-round 闸，受独立开关控制）与
    `ownerReplyEvidence` / `preRoundSkipReasonWithEvidence`（命中证据）。
  - `explicitOwnerTriggers`（本人合法 trigger 的精确消息 ID 集合与最新时间边界）。
  - `triggerBoundary`（对方触发边界 + peerIDs）、`messageKey`。
  - `ownerDirectSendSinceTrigger`（委托 `store.HasDirectSendSince`，同订阅
    `Direct && SentAt >= item.CreatedAt` 的本地 DirectSend item）。
  - `messagesAfter`（本地仓库 ∪ 一次 8s 超时只读 DWS Poll；`ownerReplyGuardPollTimeout` 为
    Engine 注入字段，默认 `defaultOwnerReplyGuardPollTimeout`）。
  - `ownerRepliedSinceTriggerLocal`（返回证据的 local-only 判定）、
    `ownerRepliedSinceTrigger`、`internalReply` auto/always 分支前置判定与原子提交。
  - `recordOutboundEcho` / `recentSentEchoes` / `recentSends` 环、`outboundEchoes`（旧名
    `recentOutboundEchoes`，改用 `SentAt != nil`；生产路径现经 `outboundEchoEvidenceFor` 一次扫描出两腿）；`send()` 与 `sendIntermediate()` 发送后记录出站回显指纹。
  - `currentRoundReplyEchoEvidence`：从当前 Round 的持久化 sent reply attempts 收集
    `RemoteMessageID` / `OutboundContentHash`，覆盖长 continuation 与 daemon 重启。
- `platform/types.go`：`AgentSentState`（`yes` / `no` / 未知三态）与 `Message.AgentSent`
  （附加字段、`omitempty`，存量归档加载后为未知，无需迁移）。
- `platform/dingtalkdws/dws.go`：`aiSendFlagKeys` + `agentSentFromRaw`（`normalizeMessage` 将
  `messageAiSendFlag` 映射为三态；钉钉对真人手打不带该字段，故缺失映射为肯定的 `no`）；
  另：`run`/`runCapture` 设置 `Cmd.WaitDelay`（`commandWaitDelay`），保证 ctx 取消后命令不因
  孙进程持有管道而永久阻塞。
- `bridge/engine.go`（R1 归属判定）：`outboundOrigin` 四值常量（`AgentSent` 才是三态）、`unknownAgentSentOrigin`
  （fail 方向的具名常量）、`classifyOutboundOrigin`、`subscriptionOutboundMessageIDs`（任意投递
  状态的已记录 remote id）、`matchesLocalOutbound`（正向本地归属判定）、
  `outboundProvenanceConflict`（钉钉侧 F3 的正向信号）、`resolveOutboundOrigin`（带日志，只记
  id/时间戳）、`outboundOrigin.label()` 与 `ownerReplyEvidence.Origin`。
- `bridge/owner_reply_origin_test.go`：三态真值表、fail 方向常量守卫、两道闸的对等实例/
  真人/未归属用例。
- `bridge/store.go`：`HasDirectSendSince`（锁内扫描、不拷贝不排序、首个命中即返回）。
- `bridge/server.go` / `web/`：订阅配置读写与两个高级配置开关。
- `cmd/cc-stand/subscriptions_cmd.go`：`subs edit` 的
  `-skip-if-owner-replied` / `-skip-pre-round-if-owner-replied`（`parseTriStateFlag`）。
- `docs/send-policy-design.md`：数据流中的 owner-reply guard 分支与链接。
- `docs/user-guide/configuration.md`：面向用户的开关说明。
