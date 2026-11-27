# 扩展发送设计：主动轮次与指定 @成员

> 状态：已采纳（2026-07-14）。

## 背景

cc-stand 原有 `reply --at-sender` 只能绑定当前消息发送者。定时任务和
`subs proactive` 虽然已经创建 durable InboxItem 并进入目标订阅 Proxy，但没有订阅级能力
开关来明确允许主动对外发送；群聊也不能通过正式 CLI 指定一个或多个其他成员 `@`。

底层 DWS adapter 已支持多个 `atOpenIDs`。本设计不新增直接发送链路，只把这两类扩展动作
纳入现有 Proxy → `reply` → bridge → `send_policy` 流程。

## 配置

```yaml
allow_extended_send: true
```

这是订阅级单一布尔开关，默认开启。旧配置缺少该字段时也按开启处理；用户显式配置
`false` 后，保存和重启必须继续保持关闭。开启代表用户接受以下两类能力：

1. schedule、`subs proactive` 等主动轮次可以调用 `reply` 对外发送。
2. 群聊回复可以通过重复 `--at-open-id` 指定一个或多个成员。

普通回复和 `--at-sender` 不依赖此开关。`@所有人` 不在本次范围内。

## 不变量

1. Proxy 是唯一对外回复决策者；ExecutionSession 只能返回内部结果。
2. 主动发送和显式 @ 都复用 `cc-stand reply`，不调用 `DirectSend`，不新增第二套发送 API。
3. Proxy 禁止直接调用 `dws chat message send`、`dws chat message reply` 或任何外部 CLI 向当前订阅会话以外的人或群发消息。所有对外钉钉消息必须经 `cc-stand reply` → bridge → `send_policy` 路径。需要联系订阅会话外的联系人时，统一用 `subs message` 交给目标订阅 Proxy；全局管理员也遵守这条入口规则。2026-08-26 事故：proxy agent 看到消息提及一个已删除的 AI 听记后，直接用 `dws chat message send` 向听记创建者连发 7 条消息，完全绕过 bridge，state.db 无任何记录。
4. bridge 是权限真相来源。prompt 只展示当前订阅可用的命令，不能替代后端校验。
5. 开关关闭时硬拒绝扩展动作，不静默降级为草稿；开启后再由 `send_policy` 决定草稿或直发。
6. `--at-sender` 与显式 `--at-open-id` 必须保留来源差异，避免用户关闭开关时破坏现有回复行为。
7. 显式 @ 只适用于群订阅；openDingTalkId 去空、去重后传给 DWS adapter。
8. 引用回复可以同时 @成员。`quote` 与 `--at-sender` / `--at-open-id` /
   `mention_sender_message_ids` / `additional_open_ids` 不再互斥：anchor 决定引用哪条消息，
   @ 列表决定通知谁，二者可以是不同成员。显式 @ 的其余约束不变——仍然只适用于群订阅，
   仍然受 `allow_extended_send` 开关约束，openDingTalkId 仍去空去重后传给 DWS adapter。
   `@所有人` 依然不在本次范围内。

## 数据流

```text
inbound message / schedule / subs proactive
                  |
                  v
             durable InboxItem
                  |
                  v
                Proxy
                  |
                  | reply [--at-sender] [--at-open-id ...]
                  v
        allow_extended_send gate
                  |
                  v
              send_policy
           /                  \
       draft                 send
                                 |
                                 v
                            DWS adapter
```

主动轮次沿用现有 `proactive-*` 内部消息标识。显式 @在 InboxItem 上记录
`reply_explicit_at=true`，审批发送时再次校验开关，避免开关关闭后旧草稿继续发送。

## Prompt 协议

- Proxy 禁止直接调用 `dws chat message send`、`dws chat message reply` 或任何外部 CLI 向当前订阅会话以外的人或群发消息。所有对外钉钉消息必须经 `cc-stand reply` → bridge → `send_policy` 路径。需要联系订阅会话外的联系人时，统一用 `subs message` 交给目标订阅 Proxy。
- 开关关闭：不展示 `reply -at-open-id`；主动轮次的当前任务提示明确禁止对外 `reply`。
- 开关开启：群订阅展示可重复的 `-at-open-id`，并要求先通过稳定的
  `openDingTalkId` 解析成员。
- 全局管理员的跨订阅消息权限不覆盖目标订阅的 `allow_extended_send` 和 `send_policy`；
  目标 Proxy 仍按自己的发送能力和策略处理。`subs proactive` 仅供本人控制。

## 失败模式

- 主动轮次关闭时调用 `reply`：返回包含 `allow_extended_send` 的错误，不写草稿、不发送。
- 显式 @关闭时调用 `reply -at-open-id`：同样硬拒绝；`reply --at-sender` 保持可用。
- 单聊使用显式 @：返回参数错误。
- DWS 发送失败：沿用 `send()` 失败状态和事件，不改变既有恢复语义。
- 定时任务成功只表示创建 proactive item；开关关闭导致的回复失败在对应 inbox item 查看。

## 取舍

没有拆成“主动发送”和“指定 @”两个开关，也没有增加发起者授权矩阵。用户显式开启单一
开关后即接受扩展发送风险。仍保留 `send_policy` 作为是否需要审批的正交控制面。
