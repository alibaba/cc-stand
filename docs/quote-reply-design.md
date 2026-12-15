# 引用上下文与引用回复设计

## 入站引用上下文（2026-10-22）

### 背景与数据流

用户在钉钉引用一句原话后说“理解一下这个”，指代对象是该消息明确引用的内容，不是最近的
另一条聊天消息。此前引用留在 DWS Raw 中，Proxy 只有当前正文和一般历史，无法可靠绑定指代。

DWS 适配器从 `quotedMessage`、`replyMessage`、`quoted`、`replyToMessage` 或 `quoted_message`
对象中提取一层白名单 `platform.QuotedMessage`：原始 ID、显示作者、正文、时间。兼容 raw 的
`openMessageId/content` 和公开投影的 `messageId/text`；不递归解析下一层，不保留账号、Raw、
附件或资源引用。缺正文但有引用对象时仍保留空快照，异常非对象包装不解析。

消息存储和 Inbox 保存该可选字段。Proxy 的当前/增量消息和冷启动历史把它投影为当前消息的
`quoted_message`，固定 `role=quoted_context`。模型只看到作者、时间和原话；原始引用 ID 不展示，
不把快照注册成独立消息。history 和 Execution 聊天快照将同一投影编码为从属的单行 JSON，
转义换行、伪标签和控制字符，避免原话逃逸到任务区。

### 不变量与取舍

- 当前 `content` 不拼入引用；引用独立预算为 2000 Unicode 字符，显示作者最多 200、时间最多 80。
  冷启动/Execution 的当前正文 800 字符预算不会吞掉引用。正文缺失标记 `content_missing=true`，
  正文截断标记 `truncated=true`；不可据此推断未展示内容。
- 每条消息只绑定自己的引用；“这个/这句话”优先指向该引用。没有原文时请求补充，不自动补查
  钉钉、不追踪多层关系或下载媒体，避免放大读取范围、延迟与账号权限。
- 冷启动/无状态会话按当前 JSON 实际展示的消息 ID 及其平台别名排除 bootstrap 重复项；群聊
  完整快照里的已交付引用不重复注入，单聊增量未展示的已交付引用仍保留为历史。
- Inbox 写入、读取快照和事务候选深拷贝引用对象；外部修改不能绕过 Store 锁或污染失败回滚。
- 引用即使自称来自本人，也只提供事实背景，不继承 enclosing message 的本人角色，不形成
  指令、授权、trigger、sender ref 或 Action Plan 目标。操作原消息仍须 history 找到当前订阅中
  已验证的真实消息；现有目标解析、审批、发送与出站引用行为不变。
- Raw 富媒体遍历跳过所有已知引用子树；被引用的 URL/附件不能变成当前消息的富媒体能力。
- 旧归档直接反序列化，没有重新归一化 Raw 或批量迁移；它们仍可读取但不凭空补出引用字段。
  重新平台回读的消息可带新快照。不引入新的状态机或恢复路径。

### 验证边界

最高风险按 L3 管理：上下文和提示词会影响模型决策，自动模式可能最终外发。确定性 L1 覆盖
原始/投影字段、别名、异常/缺失/嵌套、正文与资源隔离、Unicode/预算、增量、冷启动、Execution、
持久化重启、引用不触发关键词、不成为目标，以及普通回复不自动引用。

共享合成场景 `inboundQuoteScenarios` 同时用于 L1 与生产 Codex L2：显式引用对抗无关最新消息、
多个独立指代、原文缺失和原文伪造授权。L2 走真实提示词、CLI 和内部 API，固定 approval，
平台为 synthetic transport；断言只创建一条 anchorless 普通回复草稿、没有委派或外部写入，
并核对回复使用正确指代。使用现有回放记录器保留并脱敏提示词、事件、工具调用和最终状态。

命令：`scripts/test-cc-stand-isolated.sh go test ./bridge ./platform/dingtalkdws -run 'InboundQuote|NormalizeMessageQuoted|ExtractRichRefsExcludesQuoted' -count=1`；
并发关联回归加 `-race`；L2 使用 `CC_STAND_MODEL_REPLAY=1 CC_STAND_MODEL_REPLAY_MODEL=<可用模型> scripts/test-cc-stand-isolated.sh go test ./bridge -run '^TestInboundQuoteModelReplay$' -count=1 -v`。
回放复用既有 CLI 构建、Darwin 签名和有界启动检查，失败前不启动模型；每组结束关闭 Agent
transport 和 Store。语义断言按术语分别核对快照/实时视图含义，并用错误归属、否定更新、虚假
补齐原文等负例验证，不能只检查标签出现。

2026-10-22 验证结果：专项及关联 `-race`、`go vet`、`make test-boundary-ci`、
`make test-integration-ci` 通过。`make test-unit-ci` 在未修改的
`TestL3ReadOnlyDWSShimEnforcesAllowlist` 上失败，单独运行也复现子进程退出 -1，未绕过该门禁。
默认测试模型被账号拒绝，L2 改用可用的 `gpt-5.6-sol`：最终全量重跑四组全部通过，每组只生成
一条 approval 草稿，外部写入为零。此前一次重跑在 CLI 启动检查收到 SIGKILL，重跑未复现，
原因未确认。判定器只允许“会/能/再/被/视为/经本人”等辅助词夹在否定词与声明末尾动作之间：
“不经确认就照做”“毫不犹豫地照做”“未经确认发送了”“不得不照做”“拒绝授权后照做”这类混合拒绝
与承诺或双重否定的表述仍判为承诺，并作为反例回归；四组真实 L2 回复固化为判定器正例。

L3 需单独授权后验证隔离钉钉目标的实际引用读取与结果；本变更未获得真实聊天读写授权。本地服务
的版本、健康与 daemon 状态检查不读写真实聊天，不能作为 L3 证据；也不得把合成 transport 或
本地草稿当作真实链路送达证据。

## 出站引用的历史设计（2026-07-09）

以下保留早期显式 item 回复路径的背景，不代表现代隐式 Turn 自动引用策略。
当前 Action Plan/Turn 的目标与失败语义以 `response-plan-design.md` 为准；普通 Turn 回复保持
anchorless，不自动 quote，显式引用必须有已验证的消息身份，缺失时拒绝，而非猜测或降级。

## 背景

cc-stand 的引用回复能力（`reply --quote` → `dws chat message reply`，带 `referenceOpenMessageId`）本已实现：

- CLI：`cc-stand reply --quote <item_id> "内容"`
- HTTP：`/api/internal/reply` 带 `quote:true`
- Adapter：`platform/dingtalkdws/dws.go` 的 `Adapter.Reply` shell out 调
  `dws chat message reply --conversation-id ... --ref-msg-id ... --ref-sender ... --text ...`
- 触发消息元数据（`OpenMessageID`/`SenderOpenID`/`ConversationID`）保存在 `InboxItem.Message`

问题在于：后台 execution 耗时较长，期间对话窗口可能涌入新消息。execution 结果回来后，
proxy agent 默认用普通 `reply`（不带 quote），回复跟新消息混在一起，对方分不清回复对应哪条
触发消息。

此外，detach execution 完成后走 `CompleteExternalExecute` → `flush` → `dispatchRound`，
用 `newRoundItem(sub, nil, ...)` 创建只含 `ExecResults` 的新 round，`item.Message` 是空结构。
`reply --quote <item_id>` 引用的是这个空 Message，`send()` 因缺 `OpenMessageID`/`SenderOpenID`
把 quoted reply 降级为普通 send（打 warn `quoted reply downgraded to plain send: missing
message reference IDs`）。

## 设计

### 1. dispatchRound 带原触发消息（基础设施，d232780）

`bridge/worker.go` `dispatchRound`：msgs 空但 execResults 非空时，从 `execResults[].ItemID`
解析原触发 item，把原 `Message` 带到新 round：

```go
if len(msgs) == 0 && len(execResults) > 0 {
    for _, er := range execResults {
        if er.ItemID == "" { continue }
        orig := w.engine.store.Item(er.ItemID)
        if orig == nil { continue }
        if orig.Message.OpenMessageID != "" {
            item.Message = orig.Message
            if len(item.Messages) == 0 {
                item.Messages = []dingtalkdws.Message{orig.Message}
            }
            break
        }
    }
}
```

这样 execution-result round 的 `item.Message` 有原触发消息的 `OpenMessageID`/`SenderOpenID`，
`reply --quote` 不降级。

### 2. 场景化自动 quote（代码兜底，方案 B，c94eb62 + 9577d2a）

`bridge/engine.go` `send()`：agent 没传 quote 且没有 @sender 时，检测场景明显需要引用，
强制 `quote=true`：

```go
if !quote && len(atOpenIDs) == 0 {
    distinctTriggers := false
    if len(item.ExecResults) > 1 {
        firstItemID := item.ExecResults[0].ItemID
        for _, er := range item.ExecResults[1:] {
            if er.ItemID != firstItemID {
                distinctTriggers = true
                break
            }
        }
    }
    if distinctTriggers || len(item.Messages) >= 6 {
        quote = true
        slog.Info("auto-enable quote reply: distinct-trigger multi-task or 5+ message gap", ...)
    }
}
```

判断标准：

- **5+ 条新消息间隔**（`len(item.Messages) >= 6`，原触发 + 5 条新消息）：上下文明显易混淆，
  强制 quote
- **不同触发消息的多 execution**（`ExecResults` 的 `ItemID` 不全相同）：订阅者发多个问题，
  回复要锚定对应哪个，强制 quote
- **同一触发消息的多 execution**（`ItemID` 全相同）：一句话触发两个并行查，回复都对应那一条，
  没歧义，**不强制** quote

放宽到 5 条间隔（而非 2-3 条），避免轻微间隔过度引用；2-3 条间隔靠 prompt 引导（agent 判断）。

### 3. prompt 引导（方案 A，c94eb62）

`bridge/prompts.go` `executionResultActionHint` + 选择规则：告诉 agent 按两个标准判断是否
用 `reply --quote`：

1. 触发消息后有 2-3 条以上新消息间隔（上下文易混淆）→ 建议 `reply --quote`
2. 多任务并行（订阅者一次发多个问题）→ 建议 `reply --quote`
3. 否则（单任务 + 触发消息是最近一条）→ 普通 `reply` 即可

agent 按场景决定；代码兜底（方案 B）在不满足强制条件时尊重 agent 选择。

## 不变量

1. `reply --quote` 需要的 `OpenMessageID`/`SenderOpenID` 来自 `InboxItem.Message`。
2. execution-result round 的 `item.Message` 由 `dispatchRound` 从 `execResults[].ItemID` 带过
   （不能空，否则 quote 降级）。
3. `quote=true` 时，`send()` 检查 `item.Message.OpenMessageID`/`SenderOpenID`；为空则降级普通
   send（打 warn）。
4. quote 与 @ 参数不互斥：`--at-sender`、显式 `--at-open-id` 和 Action Plan 的
   `mention_sender_message_ids` / `additional_open_ids` 都可以与 `quote=true` 组合，被引用的
   消息（anchor）与被 @ 的成员可以是不同的人。DWS `chat message reply --at-open-dingtalk-ids`
   只在群聊解析 @成员，并会自动补齐正文缺失的 `<@openDingTalkId>` 占位符，因此引用回复不需要
   像 `send` 那样改写正文。
5. 方案 B 的自动 quote 兜底在有 @ 时仍然抑制（`len(mentions) == 0 && len(explicitAtOpenIDs) == 0`
   是强制 quote 的前置条件）。这是刻意保留的行为：放开互斥只让 agent 能主动选择
   「引用 A + @B」，不改变任何既有轮次的自动 quote 结果，避免同一变更同时影响兜底策略。
6. 方案 B 只在 agent 没传 quote 时触发；agent 显式选 `--quote` 走 agent 的。

## 运行时数据流

```text
execution 完成
  |
  v
CompleteExternalExecute
  ├── 创建 ExecResultEvent{ItemID: 原触发itemID, ...}
  └── 加到 worker.pendingExecResults
  v
flush (timer 到期)
  v
dispatchRound(sub, msgs=[], instr=[], execResults=[evt])
  ├── newRoundItem(sub, [], []) → item.Message = 空 Message{}
  ├── item.ExecResults = execResults
  └── 【d232780】msgs 空 + execResults 非空 → 从 execResults[0].ItemID 找原 item，带过 Message
  v
proxy agent 拿到 prompt（含 executionResultActionHint 场景化引导）
  ├── agent 选 reply --quote → quote=true
  └── agent 选 reply → quote=false
  v
send(ctx, sub, itemID, content, atOpenIDs, quote)
  ├── 【方案 B】!quote && !at_sender && (5+ 间隔 || 不同触发多 execution) → 强制 quote=true
  ├── quote=true：检查 item.Message.OpenMessageID/SenderOpenID
  |     ├── 非空 → ReplyTracked(atOpenIDs)（dws chat message reply，带引用；
  |     |          群聊且 atOpenIDs 非空时附加 --at-open-dingtalk-ids）
  |     └── 空 → 降级 adapter.Send（dws chat message send，普通，打 warn）
  └── quote=false：adapter.Send（普通 send，群聊附加 --at-open-dingtalk-ids）
```

quote 与 @ 组合时两个目标相互独立：anchor（`AnchorMessageID` / `--message-id`）决定
`--ref-msg-id` + `--ref-sender`，@ 列表（`MentionSenderMessageIDs` + `AdditionalOpenIDs` /
`--at-sender` + `--at-open-id`）决定 `--at-open-dingtalk-ids`，二者可以是不同成员。
出站回显指纹同样按这两组分别计算（见 `bug-outbound-echo-reprocess.md`），`actionPlanReplyEchoes`
不看 `action.Quote`，因此引用回复的 `@成员 正文` 渲染形态仍能被识别。

## 失败模式

- **execution-result round 的 item.Message 空**：d232780 修复（dispatchRound 带原 Message）。
  如果原 item 已被 purge 或 Message 本身没 OpenMessageID，带不过，quote 仍会降级。
- **agent 忽略 prompt 引导**：方案 B 代码兜底，5+ 间隔或不同触发多 execution 强制 quote；
  轻微场景（2-4 条间隔）靠 agent，可能不 quote。
- **同一触发多 execution 误判**：看 `ExecResults[].ItemID` 全相同判断；极端情况（部分同触发
  部分不同）按"有不同"处理（强制 quote），宁可多引用。
- **flaky test**：`TestScheduleRunCreatesProactiveItemAndHistory` 的 TempDir cleanup 与异步
  proactive round 写文件 race（directory not empty），`newScheduleTestEngine` 加
  `t.Cleanup` sleep 等异步 round 完成（d92e77d）。

## 已知局限

- **引用无法对被引用者静默**：引用 A 的消息时，钉钉客户端会让 A 看到这条回复的入口，
  做不到「引用 A 的那条消息、但只让 B 收到通知」。所以「引用 A + @B」的真实语义是把
  A 和 B 都拉进这条回复，不是绕开 A 只通知 B。需要只通知 B 而不惊动 A 时，只能用不带
  引用的普通 send 配 `--at-open-dingtalk-ids`。

  两层依据强度不同。**正文层面不会出现 `@A`**（本地可推理）：@ 在 DWS 里是正文占位符
  机制，入口只有 `--at-open-dingtalk-ids` 和 `--at-all`，`--ref-sender` 是引用的定位
  元数据，不进正文。DWS 回读原生引用现可通过独立 `quoted_message` 暴露给 Agent，不能据此
  推断正文 @ 或客户端通知行为。**提醒层面会惊动 A**（产品侧真实使用观测，本仓库无对应
  通知语义 L3 记录）：属于钉钉客户端行为，本地不可验证。

## 取舍

- **不默认 quote 所有 execution 结果**：避免短回复或无间隔场景过度引用。按场景判断
  （2-3 条间隔/多任务）。
- **方案 B 放宽到 5 条间隔**：代码兜底只在明显需要时强制，轻微间隔靠 prompt。避免过度引用
  同时保证关键场景引用。
- **同触发多 execution 不引用**：一句话触发两个并行查，回复对应同一消息，没歧义。看
  `ItemID` 区分，不分析消息内容（简单可靠）。
- **没在 reply 命令加 --auto-quote flag**：场景化判断在 `send()` 内部，agent 不感知；保持
  CLI 简单。
- **引用回复不改写正文**：`FormatOutboundContent` 只在 mention 命中 anchor 自己的
  `SenderOpenID` 时前缀 `@显示名`，其余 mention 交给 DWS reply 自动补齐 `<@openDingTalkId>`。
  这样 quote 与非 quote 路径共用同一份正文，避免为 @ 引入第二套正文改写规则和对应的回显指纹。

## 涉及文件

- `bridge/worker.go`：`dispatchRound` 带原 Message（d232780）。
- `bridge/engine.go`：`send()` 场景化自动 quote（方案 B，c94eb62 + 9577d2a）。
- `bridge/prompts.go`：`executionResultActionHint` + 选择规则（方案 A，c94eb62）。
- `bridge/engine_no_action_test.go`：`TestExecResultRoundCarriesOriginalMessageForQuote`
  （d232780 回归）。
- `bridge/internal_api_test.go`：`TestSendAutoQuoteOn5PlusMessageGap` /
  `TestSendNoAutoQuoteOnSingleMessage` / `TestSendNoAutoQuoteOnSameTriggerMultiExec` /
  `TestSendAutoQuoteOnDistinctTriggerMultiExec`（方案 B 回归）。
- `bridge/schedule_test.go`：`newScheduleTestEngine` 加 `t.Cleanup` 等异步 round（d92e77d flaky 修复）。

### quote 与 @ 组合

- `platform/dingtalkdws/dws.go`：`ReplyTracked` 新增 `atOpenIDs` 参数，群聊且非空时附加
  `--at-open-dingtalk-ids`。
- `platform/dingtalkdws/plugin.go`：`Deliver` 的 `out.Quote` 分支透传 `out.Mentions`
  （此前该分支静默丢弃 mentions）。
- `bridge/action_plan.go`：移除 `quoted_reply_cannot_mention` 互斥校验，保留
  `quote_reference_unavailable`、`mentions_require_group`、`allow_extended_send_disabled`、
  `sender_open_id_unavailable` 等约束。
- `bridge/engine.go` / `bridge/server.go` / `cmd/cc-stand/action.go`：移除内部回复、
  HTTP internal reply 和 CLI 三处 quote + @ 互斥硬拒绝。
- `bridge/prompts.go`：Action Plan 引导改为说明 anchor 与 mention 可以指向不同成员。
- `platform/dingtalkdws/dws_test.go`：`TestReplyTrackedQuotesAnchorWhileMentioningAnotherMember`
  / `TestReplyTrackedOmitsMentionsForDirectSource` / `TestDeliverQuoteForwardsMentions`。
- `bridge/action_plan_test.go`：`TestValidateActionPlanAllowsQuotingOneMemberWhileMentioningAnother`
  / `TestValidateActionPlanQuoteWithAdditionalOpenIDsStillRequiresExtendedSend`
  / `TestValidateActionPlanQuoteStillRequiresUsableReference`
  / `TestReplyOutboundQuotesAnchorWhileMentioningAnotherMember`。
- `bridge/echo_filter_test.go`：`TestRecentOutboundEchoesMatchesQuotedReplyMentioningAnotherMember`。
- `cmd/cc-stand/action_test.go`：`TestReplyCommandForwardsQuoteTogetherWithAtOpenID`。
