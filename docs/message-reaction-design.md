# 消息表情回应设计

## 背景

cc-stand 原有 `react` 只支持钉钉默认 emoji。钉钉同时提供“文字表情”能力，可以把
“这是秘密🤭”这类短文字 + emoji 直接展示在原消息下方。Proxy 不能绕过 bridge 直接调用
DWS，否则会丢失订阅、消息和多 profile 路由边界。

## 不变量

- Proxy 只传 Inbox `item_id` 和文字表情内容，不自行拼接会话 ID、消息 ID 或 profile。
- bridge 从 item 解析 subscription、原消息和来源 profile，再调用 `platform/dingtalkdws`。
- DWS 写操作始终固定到消息所属的单一 profile，不对多 profile 批量写入。
- `react` / `react-text` 成功后记录持久化的 `reaction_sent_at`，但不立即结束 turn；同一轮后续
  `reply` / `act` / `execute` / `ignore` 仍决定最终状态。
- turn 正常结束且没有更高优先级动作或模型错误时，成功的 reaction-only 回应收敛为
  `StatusSent`，并令 `SentAt = ReactionSentAt`；不伪造 `ReplyDraft` 或文字回复事件。
- `unreact` 只是撤回副作用，不记录 `reaction_sent_at`，因此 unreact-only 仍按无终态动作处理。
- 运行时通用事件只记录 item ID，不复制文字表情正文，避免在诊断事件中扩散会话内容。

## 调用链

```text
cc-stand react-text <item_id> <text>
  -> POST /api/internal/react-text
  -> Engine.InternalReactText
  -> dingtalkdws.Adapter.AddTextEmotion
  -> dws chat message create-text-emotion
  -> dws chat message add-text-emotion --profile <message profile>
```

DWS 创建文字表情后返回 `emotionId` 和 `backgroundId`。adapter 必须校验两者都存在，再将
同一 `emotionName`、文字内容和返回标识传给 `add-text-emotion`。创建成功但添加失败时返回错误，
不得伪报已回应；已创建但未使用的模板不影响消息状态。

普通表情和文字表情只有在 DWS 写入明确成功后才记录 `reaction_sent_at`。该标记以一次被
`ProcessRound` claim 的调用为边界：新调用开始时清除，turn 内部因 steer/interrupt 的重入保留。
这样旧失败轮次的表情不会让一次新的重跑误收敛为 `sent`。

reaction-only 进入 `StatusSent` 后，bridge best-effort 清理自动 trigger reaction；手动表情本身
不被清理，也不生成文字回复。清理失败不会回滚终态，沿用 trigger reaction 的持久化重试机制。
daemon 启动若发现 `processing/queued + reaction_sent_at`，仅在没有更晚的 execution/draft 状态时
恢复为 `sent`、清除旧错误，并重试自动 trigger reaction cleanup，绝不再次写入表情。已落盘的
execution result（包括失败结果）恢复为草稿；若 `AsyncExec` 表示更新的 execution 仍在运行，则优先
于历史 execution result 恢复为中断失败，不能被较早的表情遮蔽；已经提交的 `ReplyDraft` 是更晚的
终态决定，仍优先恢复为草稿。
reaction-only 恢复的状态写入失败时不计为已恢复，也不启动终态 cleanup，保留原在途状态供下次恢复。

DWS 的 `im/create_text_emotion` 对长文本会返回 `400519`，但当前公开命令帮助未声明长度上限。
cc-stand 因此使用已验证可用的保守上限：最多 9 个 Unicode 字符（包含末尾 emoji）。超过上限时
优先保留最后一个短分句，否则截短并保留末尾 emoji。遇到明确的 `RATE_LIMIT_ERROR` 时等待 20 秒
并只重试一次；其他错误不自动重试。

## 失败模式

- item、subscription、会话 ID 或消息 ID 缺失：bridge/adapter 失败关闭，不猜测目标。
- profile 解析失败：停止写入，不能退回 DWS 当前 profile。
- DWS 创建响应缺少标识：停止，不调用添加接口。
- DWS 创建返回 `400519`：调用前的 9 字符保护应避免该错误；若服务端约束再次变化则失败关闭。
- DWS 返回 `RATE_LIMIT_ERROR`：单次退避重试仍失败后向 Proxy 返回错误，不循环重试。
- DWS 添加失败：向 Proxy 返回错误，由订阅规则决定记录并关闭，不降级为普通文字消息。
- 表情成功后模型 turn 自身失败：模型错误优先，Round 保持 `failed` 供人工检查，不用表情掩盖
  agent/runtime 故障；重跑的新 `ProcessRound` 会先清除旧 marker。
- `reaction_sent_at` 已落盘且之后没有 execution/draft 时进程退出：启动恢复为 `sent`，`SentAt` 使用
  原成功时间，不重放 DWS 写入；更晚的 execution/draft 状态优先恢复。
