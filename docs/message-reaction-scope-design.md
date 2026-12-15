# 群聊自动表情仅 @ 范围设计

## 背景

订阅当前通过 `reaction_emoji` 配置触发消息的自动确认表情。只要消息命中
`trigger_scope`、发送者身份和 `trigger_keywords`，bridge 就会在 Agent 启动前贴表情。
群聊订阅可能希望继续处理所有触发消息，但只在当前账号被 @ 时给出这类公开反馈。

## 目标与非目标

目标：

- 为群聊订阅增加可配置的自动表情范围。
- 保持现有配置和运行行为向后兼容。
- “仅 @”只收窄贴表情的范围，不改变 Agent 触发规则。
- 同时兼容 DWS 的结构化 @ 结果和正文中的 `@当前账号名`。

非目标：

- 不改变自动表情的添加、持久化、撤回和恢复生命周期。
- 不给单聊增加 @ 语义。
- 不改变 `trigger_scope`、`trigger_keywords` 或 `{me}` 的触发语义。
- 不新增真实发送或模型决策能力。

## 配置契约

在 `dingconfig.SubscriptionConfig` 增加：

```yaml
reaction_emoji: random
reaction_scope: mentions
```

`reaction_scope` 支持两个值：

- `triggered`：所有命中既有触发条件的消息都贴表情。
- `mentions`：只有命中既有触发条件且 @ 当前账号的群消息贴表情。

字段为空时等价于 `triggered`，保证旧 YAML、旧 Web 请求和已有订阅行为不变。
`mentions` 仅允许 `source.type: group`；单聊配置该值时由
`dingconfig.Config.Validate` 返回带订阅 ID 和字段名的错误。未知值同样拒绝。

## 运行时判断

`Engine.enqueueMessage` 继续先计算 `shouldTrigger`。只有 `shouldTrigger=true` 时才考虑
自动表情，因此 `reaction_scope` 不会唤醒 Agent，也不会绕过触发范围或关键词。

bridge 在调用 `addTriggerReaction` 前计算 `shouldReact`：

```text
shouldReact = shouldTrigger && (
  effective reaction_scope == triggered ||
  message mentions current account
)
```

“message mentions current account”满足以下任一条件即可：

1. 当前摄取事件带有 DWS `verifiedMention` 权威标记；
2. 消息正文匹配现有 `{me}` 展开规则，即包含 `@` 加当前 DWS profile 的账号名称。

权威标记覆盖卡片等正文不含 `@姓名` 的结构化 @；正文匹配让普通文本 @ 在未等到
低频 mention discovery 时仍能立即贴表情。无法取得当前 profile 的账号名称且没有
权威标记时，按未 @ 处理，避免无依据地公开反馈。

DWS 的低频结构化 @ 结果可能在消息已进入或完成一个 round 后才到达。现有去重规则不会为了
补贴表情重新处理已进入 InboxItem 的消息；本功能不改变这一约束，也不延迟正常消息处理。
只要目标 profile 存在已启用且配置了自动表情的 `mentions` 群订阅，低频结构化 @ 采集就独立
运行；`runtime.default_subscriptions.group_mentions` 只控制是否从结果自动创建订阅，不控制已有
订阅获取 `verifiedMention`。

## 状态归属与数据流

- `dingconfig` 拥有 `reaction_scope` 的枚举、默认值和跨字段校验。
- `bridge` 在既有 `shouldTrigger` 判定后决定是否进入 `AddEmoji` 生命周期。
- Web 控制台只编辑配置，不复制 @ 判断或触发决策。
- DWS adapter 继续负责执行表情 API，不感知订阅范围策略。

范围判断发生在 `AddEmoji` 前。被范围过滤的消息不调用 DWS，也不创建
`TriggerReaction`，但仍按原触发流程进入 worker。进入 `addTriggerReaction` 后的 DWS 超时、
权限错误、持久化、发送后撤回和恢复行为完全沿用现有设计。

`PollOnce` 只同步登记消息和 reaction owner，不等待 DWS 网络调用；`AddEmoji` 在对应 worker 中
异步完成，且完成前该消息不能被 flush/adopt/steer 到 Agent round。去重在 worker 锁内同时检查
pending、in-flight 和 durable InboxItem，关闭低频 verified mention 通过前置检查后遇到 durable
handoff 的窗口。相同消息共享精确锁，不同消息不共享哈希分片锁。
消息 handoff 另有独立 marker，因此没有 reaction 的消息也受同一 durable 去重边界保护。
TurnCommit、手动回复和 Execute 通过原子 wait-and-lock 门等待 reaction 完成后再领养；daemon
拥有异步 AddEmoji 的取消和 join，15 秒总预算同时覆盖等锁与 DWS，stop 后不得重挂 Agent timer。

## Web 控制台

订阅类型定义增加 `reaction_scope`。群聊订阅的“触发表情”设置旁增加“表情范围”选择：

- 所有触发消息（`triggered`）
- 仅 @ 我的触发消息（`mentions`）

单聊不展示范围选择，并继续按现有行为处理自动表情。保存默认选项时可以省略字段，后端按
`triggered` 解释。范围选择不改变表情关闭、指定表情或随机表情的选择。

## 失败模式与取舍

- 配置错误在加载或 Web 保存时拒绝，不允许无效值进入运行时。
- 运行时缺少 self profile 名称不是错误；没有 DWS 权威 @ 标记时保守地不贴表情。
- 晚到的结构化 @ 不触发补贴，避免破坏 InboxItem 去重和消息处理时序。
- 表情 API 失败继续按现有降级策略处理，不影响 Agent 执行。

## 验证

该变更属于模型不可见的确定性消息路由分支，风险等级为 L1：

- `dingconfig`：覆盖 YAML/JSON round-trip、空值默认、合法值，以及单聊/未知值拒绝。
- `bridge`：覆盖 `mentions` 下普通群消息不贴表情、文本 @ 和 `verifiedMention` 会贴表情，
  并证明未 @ 消息仍触发 Agent。
- `bridge`：保留 `triggered` 默认行为测试，证明兼容旧配置。
- `web`：覆盖群聊配置控件的可见性、默认值和保存行为，并运行 TypeScript/Vite 构建。

不进行 L2 模型回放，因为模型可见上下文、提示词和工具契约均未改变。不进行 L3 真实链路验证，
因为确定性适配器测试足以验证该分支，且无需为此产生真实钉钉副作用。
