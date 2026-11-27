# Bug：proxy 回复被回显后重复处理（outbound echo reprocess）

## 现象

proxy agent 通过 DWS 发送回复后，该消息在下次 poll 时被当作新消息重新拉取并投递给 proxy 处理，导致：
- 重复响应：proxy 对自己的回复再次生成回复
- 无限循环：每次回复又产生新的回显，形成 echo → reply → echo 循环

## 根因分析

三层防线均失效：

### 1. `isSelf()` 对自订阅场景失效

`platform/dingtalkdws/dws.go` 的 `isSelf()` 判断逻辑：

```go
func (a *Adapter) isSelf(msg Message, selfInfo *SelfInfo) bool {
    return msg.SenderOpenID == selfInfo.OpenID
}
```

在自订阅场景（`source.Target == selfInfo.UserID`）中，`pollUser()` 的调用方式导致自己发出的消息被当作对方消息通过。

### 2. `pollGroup()` 无自消息过滤

群消息轮询完全没有过滤自己发出的消息的逻辑。

### 3. `EnqueueMessage` 不阻止普通触发范围入队

`EnqueueMessage` 中普通 `trigger_scope` 只控制是否重置批量窗口计时器，不影响消息入队：

```go
// 所有消息都进入上下文（供 agent 查看），但只有满足触发条件的消息
// 才会重置批量窗口计时器、唤醒 agent。
```

即使 `trigger_scope="others"` 过滤了自消息的触发，消息仍然入队。而自订阅场景使用 `trigger_scope="all"`，连触发过滤都没有。

`trigger_scope="none"` 是只读订阅例外：消息只同步到本地消息仓库和 Web 时间线，不进入 agent worker。

### 4. 为什么不在 `isSelfMessage()` 层修复

`engine.go` 的 `isSelfMessage()` 本身能正确识别自消息，但不能用它做过滤——用户配置了 `trigger_scope="all"` 或 `"me"` 就是希望自己的消息也能触发 agent。回显的问题在于**这条消息是 proxy 自动发出的回复**，不是用户手动发的消息。

多组织模式下 `isSelfMessage()` 必须先按 `message.profile` 选择该组织的 self identity。
额外组织身份未知时依赖身份的触发失败关闭，不能拿 primary 的 user/open id 比较后把本人
消息当成他人消息；这与下述“自动回复回显”内容指纹过滤是两层独立防线。

### 5. 消息 ID 无法用于去重

DWS 发送消息时返回的 `openTaskId` 与轮询拉取时的 `openMessageId` 是不同的 ID，无法通过 `MarkSeen` 预注册。

> **2026-09-17 补充（不推翻本条）**：`openTaskId` 仍不能用于去重，但**回执确认阶段拿到的
> `openMessageId` 可以**——`bindDeliveryFromReceipt` 在发送后同步把它写进
> `ActionAttempt.RemoteMessageID`，而轮询回来的同一条消息带的正是这个 `openMessageId`。
> 这是一条与内容无关的 ID 级证据，见下节「ID 级回显证据」。

### 6. `Contains` 会把用户消息误判为回显

早期实现为了兼容 `@发送对象` 前缀和声明后缀，使用
`strings.Contains(normalizedMsg, normalizedDraft)`。当最近回复很短时，这会把
包含同一个字词的用户新消息误判为回显。例如最近草稿是“在”，用户随后发送
“你在哪个分支”，消息会被 MarkSeen 并推进 cursor，但不会生成 inbox item。

这类误判在用户本人和 cc-stand 共用同一个钉钉账号时尤其明显，看起来像用户刚发完
消息后进入短时“疲劳”状态，实际是内容子串过滤吞掉了消息。

## 修复方案

在 `PollOnce()` 中，MarkSeen 之后、EnqueueMessage 之前，增加内容比对过滤。

### 核心思路

proxy 发送的每条消息都以 `InboxItem.ReplyDraft` 记录在 store 中（以 `SentAt != nil` 为准，不再依赖当前 `Status`；因为发送后又 execute 会把同一 item 改回 processing/superseded，但它确已真实发出）。拉取到新消息时，将其内容与最近已发送的 ReplyDraft 做归一化比对，如果匹配则判定为回显，跳过入队。

除了持久化的 InboxItem，内容腿（`outboundEchoes`，旧名 `recentOutboundEchoes`）还并入一个**进程内存环 `recentSends`**：`send()` 与 `sendIntermediate()` 真实发送成功后都 `recordOutboundEcho`。因此 `sendIntermediate()` 的中间消息（不写 ReplyDraft/SentAt）也能被识别为回显。

比对对象不是裸 ReplyDraft，而是按 `send()` 的同一套规则重建的**完整出站内容**：

- 普通回复按需追加文本声明。
- 群回复由钉钉适配器按已解析的提醒对象补齐 `<@openDingTalkId>` 原生占位符，
  与发送参数中的账号列表成对出现；不会用普通 `@姓名` 作为发送编码。
- Action Plan 同时保留发送侧 `<@openID>` 指纹，并在本地消息能解析
  `openID → senderName` 时追加 DWS 历史呈现的 `@senderName` 指纹。DWS 发送参数和历史
  消息使用不同的 mention 表示，两种指纹都做归一化精确匹配。
- 指纹重建不区分 `quote`。引用回复同样可以携带 mention（见
  [`quote-reply-design.md`](./quote-reply-design.md)），anchor 只决定 `--ref-msg-id` /
  `--ref-sender`，不参与指纹计算；`actionPlanReplyEchoes` 也不读 `action.Quote`。
  因此「引用 A 的消息 + @B」产生 `<@B的ID> 正文` 与 `@B 正文` 两种指纹；裸正文不会命中。
  历史目标使用计划保存的 `message_targets`，不会因为目标没进入当前轮次或历史已裁剪而丢失。
- 直发消息当前不追加文本声明，直接使用 ReplyDraft。

重建后的完整出站内容作为临时指纹，只在本轮 `PollOnce` / `syncMessages` 内存中使用，
不增加持久化字段。

### 归一化策略

DWS 在消息往返过程中会做空白折叠（`\n\n` → `\n`），发送时还会添加 `@senderName` 前缀和声明后缀。归一化函数将所有连续空白压成单个空格：

```go
var reNormalizeWS = regexp.MustCompile(`\s+`)

func normalizeContent(s string) string {
    return reNormalizeWS.ReplaceAllString(strings.TrimSpace(s), " ")
}
```

比对时使用归一化后的精确相等。`@发送对象` 和声明后缀已经包含在完整出站指纹中，
不再通过任意子串匹配来容忍包装。这样仍允许 DWS 折叠空白，同时避免短草稿命中用户
新消息中的普通字词。

### 数据流

```
PollOnce
  ├── 对每个订阅，计算 outboundEchoEvidenceFor(sub, EchoGuardWindow)  # 一次扫描出内容腿+ID腿
  │     ├── 从 store.ListInbox() 过滤 SentAt != nil + 时间窗内 + 同订阅
  │     │   的 item（不再依赖当前 Status），按发送规则重建并归一化
  │     └── 并入进程内 recentSends 环（send()/sendIntermediate() 记录），
  │         补上 InboxItem 快照识别不到的中间消息
  │
  └── 对每条消息：
        ├── 跳过空 ID
        ├── 跳过已 Seen
        ├── MarkSeen（无论是否回显，防止重复拉取）
        ├── isOutboundEcho? → 是 → skip（不入队）
        └── 否 → EnqueueMessage
```

### 关键设计决策

| 决策 | 选择 | 理由 |
|------|------|------|
| 比对数据来源 | `SentAt != nil` 的持久化 InboxItem ∪ 进程内 `recentSends` 环 | 覆盖“已发送后转 processing/superseded”和“不写 ReplyDraft 的中间消息”两类快照识别不到的回显 |
| 比对方式 | 完整出站内容重建 + 归一化精确相等 | 容忍 DWS 空白折叠，同时不让短草稿误伤用户新消息 |
| 时间窗口 | 独立 10 分钟窗口 | 回显判断和新消息拉取 cursor 是不同语义；详见 `poll-cursor-design.md` |
| MarkSeen 时机 | 在回显判定前 | 回显消息也要标记已见，否则下次轮询重复拉取 |
| 计算方式 | 持久化 item 每次 PollOnce 临时重建 + 进程内 `recentSends` 环（`echoMu` 保护，15m 裁剪） | 持久化部分无需额外存储；`recentSends` 是有意引入的进程内状态，用于补齐中间消息回显，取舍是**进程重启即丢**（重启后仅由持久化 item 兜底，短暂窗口内中间消息可能漏判） |

### 与 PollOnce cursor 的关系

`PollOnce` 新消息拉取窗口已经改为 `poll_cursor.timestamp - overlap` 到
`now`，不再使用固定 `max(2 * listen_interval, 10m)` lookback。回显过滤保留
独立 10 分钟窗口，因为它解决的是“刚发送的回复被 DWS 拉回后不要再次触发
proxy”，不是决定下一轮从哪里继续拉取新消息。

### ID 级回显证据（2026-09-17）

**实测触发**：2026-09-17 一次已授权的 R5′ L3 探针（自聊轮次
`sub_6c14aefc…-rdlhk7svc956g-…`）暴露出内容指纹的一个系统性失效面：cc-stand 发出的回复
正文 **275** 字符，同一条消息被轮询回来时是 **293** 字符，差异是两类**平台侧改写**：

1. markdown 有序列表标记被重编号：`1)` → `1.`（`normalizeContent` 只折叠空白，救不了它）；
2. 末尾追加了签名行 `来自小数（power by 秦粤）`。

后果：`outbound_content_hash` 对不上 ⇒ 回显过滤放过 ⇒ **我们自己发出的回复被当成新的入站
消息**，建了一个新轮次（19:39:35）、花掉一次 proxy turn，最后靠**模型自己判断**「自聊回显
消息…按参与门槛 ignore」才停下。这违反「归属判定必须是确定性代码」这条铁律，并且是 R5′
弱回执通道形成回声循环的直接入口。

而同一条消息上，发送回执绑定下来的 `ActionAttempt.RemoteMessageID` 与轮询回来的
`open_message_id` **逐字相同**（实测 `msgrF12WKw81Iekh`）⇒ ID 级证据能精确兜住内容腿兜不住的
情况。

**修法**：新增 `outboundEchoFilter{contents, remoteIDs}`，`matches()` = ID 腿（
`matchesRecordedOutboundID`）**或** 内容腿（`isOutboundEcho`），两条摄取路径
（`syncMessages` 与 profile ingest）统一改用 `outboundEchoFilterFor(...)`；ID 集合复用
owner-reply guard 的 `subscriptionOutboundMessageIDs`（**任何投递状态**、内存驻留轮次）。
`empty()` 同时看两条腿，避免「只有 ID 证据」的订阅被 `syncMessages` 的跳过分支绕过过滤。

**ID 从哪来（决定生效条件——⚠️ 本节两次修正：初版的时序断言被实测推翻，第二版的机制归因又被代码推翻，以下是按 ref 核过的版本）**：

结论没变（回显到达时 ID 腿没有输入），但**原因不是「绑定不在发送路径上」**：

1. `bindDeliveryFromReceipt` **就在发送路径上被同步调用**——`bridge/action_plan_reply.go` 的
   `sendReplyAction` 里 `if result.State == platformapi.DeliveryConfirmed && result.MessageID != "" { … }`。
2. 那一支对 DWS 恒为死分支，原因在平台侧：`platform/dingtalkdws/plugin.go` 的 `Deliver` 只返回
   `DeliveryAccepted`（含 RepeatedUUIDRejection 分支）/ `DeliveryRejected` / 零值，**永不返回
   `Confirmed`、永不带 `MessageID`**。非测试代码里 `DeliveryConfirmed` 的唯一生产者是
   `NormalizeDeliveryStatus`，而它只经 `ObserveDelivery` / `QuerySendStatus` 可达（消息 id 取自
   查询结果的 `OpenMessageID`）。
3. 于是 `RemoteMessageID` 的三个写入点（`action_plan_recall.go` 的摄取侧内容腿、
   `action_plan_delivery.go` 的回执腿与历史回捞腿）在「正文被平台改写」这个前提下全部不可用：
   内容腿要求 `OutboundContentHash` 全等，而 `normalizeContent` 只做 TrimSpace + 空白折叠，
   既不改列表标记也不剥签名行；历史回捞腿同样按内容哈希全等；回执腿则被 `age > 15min` 的
   迟到确认门挡在外面。

⇒ 可判的表述（替代此前那句「不覆盖『刚发出、尚未对账』这个窗口」）：**在正文被改写的前提下，
ID 腿在发送后 15 分钟内不存在任何可能的输入源**。它实际只覆盖两种情形：(i) 15 分钟之后才被回捞到的
回声；(ii) 正文未被改写——而这种情况下内容腿本来就能命中，ID 腿是冗余的。也就是说本节 e2e 复现出的
那次失败不是「窗口没赶上」，是 `3bbfa2a69` 这笔根本没在修它。

**一条证据要撤**：「本次运行日志里没有任何 receipt 绑定记录」不区分任何假设。唯一的打印点是
`confirmDeliveryFromReceipt` 的 confirmed 分支，而 `receiptInconclusive` 的四个返回口（querier 为 nil /
查询出错 / SUCCESS 但 id 为空 / 未识别的 sendStatus）全部静默，且 `RemoteTaskID == ""` 或
`age <= 15min` 时整段被跳过 ⇒ 那一刻日志必然为空，对「同步绑定是否存在」零信息量。支撑结论的是上面
1–3 的代码事实。顺带钉一条防误用：`Deliver` 返回 `Delivery{State: Confirmed, MessageID: …}` 的唯一
生产者是测试假件（`bridge/platform_plugins_test.go` 的 `syntheticPlatform`），所以「发送即有 ID」这类
断言只有在假件上才成立；要钉的应当是门本身。

**实测反证（2026-09-17 22:28–22:32，修复已上生产 `636c8f008` 后）**：向自聊发一条
`/cc-stand` 命令 ⇒ 22:29:44 建命令轮次、22:30:07 回复发出（plan 正文 **123** 字、含 `1)`）；
22:32:10 **仍然建了一个回显轮次**（入库消息 `is_self=true`、`messageAiSendFlag=DWS`、
**142** 字、以 `1.` 开头 ⇒ 同一类改写：`1)`→`1.` + 19 字签名），而该 attempt 的
`remote_message_id` 为 **None**、本次运行日志里**没有**任何 receipt 绑定记录。
⇒ **ID 腿在回显到达时没有输入**，内容腿又必然失配，所以这一类回显仍会建轮次，
仍靠模型自己判「自聊回显消息」才停下（PI2 违反仍然存在）。

因此本修复的定位必须说准：**它是必要的、但不充分**。它覆盖的是「ID 已绑定」的情形
（对账/重启之后、以及 `bindOutboundMessage` 能按内容哈希绑上的情形），不覆盖
「刚发出、尚未对账」这个最关键的窗口——而那正是回显到达的窗口。

**两个补完方向：owner 选定 A+B，均已实现**

- **A：发送后尽快取得 `openMessageId`**（`bridge/action_plan_delivery.go`）。
  `chat message send` 的返回体仍然只有 `openTaskId`，没有消息 id。`SendReceipt.OpenMessageID`
  只在返回体自己带了 `openMessageId` 时才有值，任务 id 和请求 uuid 不会被写进去。因此生产路径
  仍必须额外查一次投递状态。实现上**不在发送路径上同步查**（不给外发加延时），而是在
  既有的每轮询对账（`reconcileUnconfirmedDeliveries` ← `engine.go` 的 poll cycle）里加一道
  **及时绑定 pass**：`needsPromptReceiptBinding` = `sent` 且 `RemoteMessageID` 为空且
  有 `RemoteTaskID` 且 `age <= promptReceiptBindingWindow`（**3 分钟**，实测回显在 ~2 分钟内到达），
  命中则调已有的 `confirmDeliveryFromReceipt` 绑定。成本有界：每个未绑定 attempt 每轮询最多
  一次查询，上界是 `窗口 ÷ (listen_interval + 该 cycle 自身耗时)`（poll 定时器在 cycle 跑完后才
  重开，所以步进不只是 interval）——**不写绝对次数**：1s 默认档的理想上界约 180 次、实际远低，
  而 `listen_interval >= 3min` 的部署一次都不会跑（原有的迟到确认 pass 仍然只在 15 分钟后跑，
  两者不重叠）。
  ⚠️ **A 有一个同轮次顺序前提**：对账在 poll cycle 的采集/摄取循环**之后**才跑
  （`engine.go` 只在 `successfulCollectors > 0` 时调 `reconcileUnconfirmedDeliveries`），所以 A 生效
  要求回执至少在回显被拉回**之前一个 cycle** 已可查；若回执与回显落在同一个 cycle，回显先入队、
  当轮 ID 腿仍是空的，兜底只剩 B。而 B 的真达面只有 `trigger_scope: all`（见下）。
  好处不只是回显：R1 的 ID 级归属与 F3 正向信号也因此在第一时间可用。
- **B：AI 标识的 self 消息不触发轮次**（`bridge/worker.go` 的 `enqueueMessage`）。
  规则：`isSelf && msg.AgentSent == AgentSentYes && scope != "me"` ⇒ `shouldTrigger = false`，
  并记一条 Info（只带 id / 时间戳 / trigger_scope，不带正文）。**消息仍然入库进上下文**，
  符合本文 §3 「所有消息进上下文、只有触发条件重置批量窗」的既有分层。
  它不依赖任何绑定，因此不受 A 的时序影响；语义上与 R1/PI1 一致（对等实例的出站不是
  「本人在说话」，自己的回声更不是），且把「回显不建轮次」从**模型判断**变成**确定性代码**。
  例外与边界：① `scope == "me"` 是 owner 对自发消息触发的**显式选择**，保留今天的行为
  （包括 F4 残余风险：本人用第三方 AI 工具代发）；② 非 self 消息不受影响（对方的数字员工/
  机器人通知仍是正常触发源）；③ 身份不可用时 `classifySelfMessage` 返回 false，规则自然不生效
  （即 L7 降级时回到旧行为，不会误拦）；④ 影响面主要是 `trigger_scope: all` 的订阅
  （默认 `others` 本就不由 self 消息触发；本机 33 个订阅条目里显式 `all` 只有 2 个、其余 31 个未设
  即默认 `others` ⇒ 这条规则在本机的实际改动面是 2/33。`none` 档在规则之前就早返回，`me` 档被规则
  自己排除，所以**唯一真达面是 `all`**，已由 `TestAgentSentSelfRuleReachabilityByScope` 按档位钉住：
  在规则不可达的档位上，AI 标识与真人手打必须给出相同结论）。
  注意 `/cc-stand` 命令路径不受影响：它在 `enqueueMessage` **之前**就被命令分支接走。

**测试**（除下面 echo filter 的三个外）：

- `bridge/action_plan_delivery_test.go`：`TestPromptReceiptBindingBindsFreshReply`——一个
  **30 秒前**发出、有 `RemoteTaskID`、无 `RemoteMessageID` 的 attempt 经一次对账即被绑定，
  并接着断言绑定后的 `outboundEchoFilter` 能认出一条**被平台改写过的**回显（先断言内容腿
  确实失配，否则这条断言证不到 ID 腿）；`TestPromptReceiptBindingStaysBounded` 四个子用例钉成本：
  超出 3 分钟窗口、已绑定、无 `RemoteTaskID` 均 **0 次查询**，只有「新鲜且未绑定」查 1 次。
- `bridge/echo_filter_cost_test.go`：`TestSyncMessagesDropsEchoOnIDEvidenceAlone` 是 ID 腿在
  **`syncMessages` 这个 call site** 上唯一的用例，构造的正是「内容腿空 ∧ ID 腿非空」这个
  **上次出站超过窗口之后的常态**（种一条 `SentAt = beyondEchoGuardWindow(now)`——即刚超出
  `dingconfig.EchoGuardWindow`——且已绑 `RemoteMessageID` 的
  reply attempt，前置断言内容腿为空 / ID 腿有一条 / filter 不报空），再让假 dws 回一条同 ID、
  正文被改写的消息，断言 `appended = 0`、消息未入库、未新建轮次。补它的原因：此前守卫为真才进得去的
  整个过滤块**块级覆盖为 0**（全仓只有两条测试路线进 `syncMessages`，一条假 dws 返回空消息列表、
  一条走 `EnsureSync` 但全程无出站记录），所以「把守卫改回只看内容腿」这类变异全包跑绿。
  反向验证：守卫改回 `len(contents) > 0`、以及过滤改回只看内容腿，两处变异都被这条用例击杀。
  另有 `TestOutboundEchoFilterNamesTheLegThatMatched`（五例，含两腿同命中时 ID 优先，并断言
  `matches` 与 `matchLeg` 恒一致）与上面那条扫描计数用例。
- `bridge/worker_agent_sent_trigger_test.go`：`TestAgentSentSelfMessageDoesNotTrigger` 六个子用例
  （all/others 下的自发 AI 消息不触发、`me` 下仍触发、真人手打在 me/all 下仍触发），且每个用例都
  断言**上下文仍然保留**（pending 计数 = 1）；`TestAgentSentPeerMessageStillTriggers` 钉反方向
  （对方的 AI 消息仍是正常触发源）；`TestAgentSentSelfTriggerRuleNeedsIdentity` 钉身份退化时的行为
  （规则不生效、触发结果与以前一致）。写这条测试时发现一个易错点：`SetSelfInfo(nil)` 是
  **空操作**（`saveSelfInfo` 对 nil 直接返回），所以「无身份」必须用「从未设置」来构造。

**测试**：`bridge/echo_filter_test.go` 的
`TestOutboundEchoFilterMatchesRewrittenSelfReply` 直接复现 275→293 的改写形状（并先断言内容腿
**确实**匹配不上，避免测试因错误理由通过）、`TestMatchesRecordedOutboundID` 钉 ID 腿本身、
`TestOutboundEchoFilterEmptyCoversBothLegs` 钉 `empty()` 的两条腿。反向验证：把 `matches()`
改回只用内容腿，第一个测试即 FAIL。

### 已知局限

- `sendIntermediate()` 的内容虽不写 ReplyDraft，但现已通过进程内存 `recentSends` 环（`recordOutboundEcho`）记录，因此回显能被识别。不足：`recentSends` 是进程内存，重启即丢（持久化回显仍由 `SentAt != nil` 的 InboxItem 补齐，但重启后短时内的中间消息回显可能漏过）。
- 如果用户恰好发送了与 proxy 回复内容完全相同的消息，会被误判为回显而跳过。这在实际场景中极少发生。
- 如果发送后 10 分钟内修改了订阅的文本声明配置，旧 item 重建出的完整内容可能与实际
  已发送内容不一致，导致该条回显未被过滤。该失败模式会产生一次重复处理，但不会吞掉
  内容不同的用户消息。（ID 级证据不受此影响：它不依赖内容。见上节。）
- **平台会改写出站正文**（实测：markdown 有序列表 `1)` → `1.`、追加签名行），任何基于内容
  指纹的判定都会被它打穿；ID 级证据覆盖「回执确认过」的那部分，其余见上节残余缺口。
- **ID 腿的时效性与内容腿不对称（两侧都要登记）**：内容腿受 10 分钟窗约束，ID 腿**不受任何时间窗**
  约束——`subscriptionOutboundMessageIDs` 只要求 `Type == reply` 且 id 非空，遍历当前 attempts 与
  `ActionPlanHistory`。⇒ 内存驻留期内 id 永不过期（**变宽**方向），重启/逐出后早期轮次的 id 退出集合
  （**变窄**方向，上一条已记）。变宽对自家出站是无害方向（id 精确匹配、没有误报形状，迟到回读的回显
  仍然可判），但它意味着 `outboundEchoFilterFor(sub, window, …)` 的 `window` 参数**只对一半证据成立**，
  签名上的时间窗不是两条腿的共同约束。这是刻意取舍：给 ID 腿收窗会让「停机/积压追赶后迟到回读的
  回显」重新建轮次，而那正是这条腿要防的事。
- **两条腿的成本合到一次扫描（2026-09-18）**：`outboundEchoFilterFor` 此前每调用一次做**两次**
  `ListInboxForSubscriptionFor`（内容腿一次、ID 腿一次），而它在两条摄取路径上是每 tick 每订阅调用；
  该读法持 `Store` 写锁并逐条浅拷贝 + 排序。现在 `outboundEchoEvidenceFor` 一次扫描喂两腿
  （owner-reply guard 的两处同样受益），单腿入口 `outboundEchoes` / `subscriptionOutboundMessageIDs`
  保持原签名。由 `TestOutboundEchoFilterForScansTheInboxOnce` 用 residency 观测面
  （`reads_by_purpose["guard"]`）钉住「恰好一次」，并附两条单腿入口各一次的对照，防止为了少读而丢腿。
- **被丢弃的消息现在有归因，而且在生产环境真的会输出（2026-09-18，两次修正）**：ID 腿命中即整条
  丢弃，此前 `syncMessages` 那条路径**零日志**、profile ingest 那条只有不含依据的 Debug。失败模式的
  性质因此比内容腿时代更硬：从「多建一个回显轮次、花一次 proxy turn」变成「一条消息既不落库也不
  建轮次」。现在两条路径共用 `logSuppressedEcho`，记
  `slog.Info("skipping outbound echo", …, "evidence", <remote_id|content>, "path", <sync|profile_ingest>)`，
  只有标识符与证据腿、不含正文；`outboundEchoFilter.matchLeg` 在两条腿同时命中时报 ID 腿
  （精确证据优先，报弱的那条会低估确定性）。
  **级别为什么是 Info 而不是 Debug**：非测试代码里 `slog.SetDefault` 0 处、也没有任何 level 开关
  （`LevelVar` / `ParseLevel` 均无命中），默认 handler 是 Info ⇒ Debug 行在线上永不输出，
  「唯一痕迹」就只有测试能看见；同一批改动里 `enqueueMessage` 对「AI 标识的 self 消息不触发轮次」
  这种同样静默丢弃、事后要查的场景用的就是 Info。
  **为什么还要去重**：`syncMessages` 只在**真的写入了消息**时推进 `sync_cursor`
  （`docs/poll-cursor-design.md`：该游标语义是「已成功写入本地消息仓库的最新消息时间」），
  所以一条被丢弃、又恰好是最新的回显会在**每个 tick 被重新拉回并重新丢弃**（实测：连调三次、
  三次都丢、游标仍为 0）。直接升 Info 会变成每 tick 每订阅一行。现在按
  `(subscription, msg_id, leg)` 去重，集合上限 512 条、满了整体重置（代价是每条消息最多多一行，
  而不是无界增长）。两条都由 `TestSuppressedEchoIsLoggedOnceAtInfo` 钉住：捕获 handler 刻意设在
  **Info**，所以退回 Debug 会红；连调三次只允许一行。
  ⚠️ 顺带登记一个**既有形状**（不是本笔引入、也未修）：上面那个「被丢弃的最新消息让 `sync_cursor`
  停在原地」意味着同一区间会被反复拉取（单次上限 500 条）。按游标契约这是**合规**的（没有写入就不
  推进），但对「最新消息长期是自家回显」的订阅（自聊是典型）是一笔每 tick 的重复读取。要不要让
  丢弃也推进 `sync_cursor`（对齐 profile ingest 路径的 `lastHandled` 行为）属
  `docs/poll-cursor-design.md` 的改动面，需单独评估，已挂到 MR 上由 owner 裁。
  **顺带更正一处对端来文的机制归因**（结论对、前提错，与本节上面那次更正同形）：
  `docs/reviews/2026-09-16-peer-instance-coordination.md` §R6 写「`syncMessages` 用
  `recentOutboundEchoes(sub, 10*time.Minute)` + `isOutboundEcho` 主动过滤本实例出站回声……
  **且 `sync_cursor` 会推进到发送时刻** ⇒ 该消息永久不会进入本地 store」。后半句的结论
  （永久不进 store）成立，但机制不是「游标推进到发送时刻」——游标**不推进**（只在真的写入消息时
  推进），消息是被每个 tick 重新拉回、重新丢弃。差别有实际后果：按原机制读，这段区间只被读一次；
  按真实机制，它会被反复读取。来文是带日期的对端快照，按既定纪律**不就地改写**
  （`docs/reviews/` 下对端来文保持逐字节不变，修订与回投归 owner，见 MR 30025996 的 F-6 线程），
  更正登记在本文件；该行另两处符号漂移（`recentOutboundEchoes` 已改名/删除、窗口现已收成
  `dingconfig.EchoGuardWindow`）同此处理。
- `additional_open_ids` 如果无法从当前 item 或计划保存的消息目标解析出 sender name，只保留
  `<@openID>` 指纹；DWS 若将它渲染为未知人名，仍可能漏判一次，但不会退回子串匹配吞掉
  内容不同的用户消息。引用回复携带的 mention 同理；无论能否解析显示名，发送侧都保留
  全部原生占位符，不再把裸正文当成包含 mention 的发送结果。

> 注：订阅级近期回显指纹（`SentAt != nil` InboxItem ∪ `recentSends` 环）还被单聊“本人回复后不再自动回复”的发送前 guard 复用，只是 guard 额外排除用户 DirectSend（`Direct=true`）。guard 还只针对当前 Round 并入 `ActionPlan` / `ActionPlanHistory` 中全部已确认 sent reply 的持久化 `RemoteMessageID` / `OutboundContentHash`，不受 10 分钟窗口限制；这不是扩大全局 `PollOnce` / `syncMessages` 窗口。详见 [`owner-reply-skip-design.md`](./owner-reply-skip-design.md)。

### 两条路径都需要过滤

消息有两条进入前端的路径：

1. **PollOnce → EnqueueMessage → inbox** — 触发 proxy 处理。回显过滤在 MarkSeen 之后、EnqueueMessage 之前。
2. **syncMessages → adapter.History → AppendMessages → 本地消息存储** — 前端时间线从此读取。需要在 AppendMessages 之前同样过滤回显。

遗漏第 2 条路径会导致：回显虽然不触发 proxy，但仍出现在前端消息列表中。

`syncMessages` 在持久化非回显消息前还必须调用 bridge 的 `markSelfMessages`。消息归一化层只负责
保留 DWS sender IDs，不拥有当前账号身份；`bridge` 才能用持久化的 `self_info` 生成权威
`is_self`。订阅消息 API 会在返回本地历史和 pending round 时再次标记，以便身份 override 后
旧消息也能立即按新身份展示。Web 时间线不得根据 subscription target 复制身份推断，只按
`is_self` 选择左侧对方气泡或右侧 `MyBubble`。

## 涉及文件

- `bridge/engine.go` — `normalizeContent()`、`formatOutboundContent()`、`outboundEchoes()`（旧名 `recentOutboundEchoes()`，已删）/ `outboundEchoEvidenceFor()`、`isOutboundEcho()`、`matchesRecordedOutboundID()`、`logSuppressedEcho()`，以及 `PollOnce()` / `syncMessages()` 的过滤和 `is_self` 标记集成
- `bridge/echo_filter_test.go` — 内容指纹、短草稿误判和最近出站消息重建的回归测试
