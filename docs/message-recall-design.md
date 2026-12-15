# 已发送回复撤回设计

> 状态：实现与 L1/L2/L3 验证完成（2026-07-22）。
> 风险等级：L3。撤回改变 Proxy 工具协议，并会以当前 DWS 个人身份修改钉钉会话。

## 目标与边界

cc-stand 支持撤回由统一 Action Plan（包括正式 `reply` 形成的 reply action）或 Web 直发产生的
文字消息。Web 可在单条已发送回复上确认后撤回；Proxy 可先查询可撤回动作，再提交 `recall`
Action。撤回粒度是
`item_id + plan_id + action_id`，Agent 永远不能填写 DWS `openMessageId`。

首版不撤回 thinking/tool 中间消息，不为升级前历史发送做正文猜测回填，也不把撤回解释为删除草稿、
撤销待办、撤表情或遗忘本地记忆。Web 人工直发只有用户明确要求时才允许 Agent 撤回。

## 核心不变量

- 撤回只能命中同一订阅、同一 DWS profile 下由 cc-stand 持久化的 `sent` reply attempt。
- `sent_at` 和原正文永久保留；撤回追加生命周期，不能把历史发送事实改写成 ignored 或未发送。
- Proxy 通过 Action Plan 提交 `recall`，继续服从 `send_policy`；Web 点击是带二次确认的人工授权计划。
- `recalling` 遇到进程退出或 DWS 结果不确定时收敛为 `unknown`，不得自动重试。
- 原 reply attempt 是撤回 claim 的唯一 owner；并发计划只有一个能把它从空/failed 原子改为 `recalling`，
  因而同一远端消息最多产生一次在途 DWS recall。
- execution agent 不能查询或发起撤回，DWS token、cookie 和原始响应不进入状态或日志。
- 原 Round 不因撤回重新进入 processing；撤回计划是独立审计记录。

## 远端消息 ID 关联

DWS 个人发送返回 `openTaskId`，撤回要求 `openMessageId`，两者不能转换。发送前，bridge 在 reply
attempt 中持久化稳定 UUID、会话 ID、实际 DWS profile selector、消息源的稳定 profile tag、规范化完整出站正文哈希；发送成功后保存 `openTaskId`。正常
poll 拉到本人消息回显时，bridge 只在以下条件全部成立且候选唯一时绑定 `openMessageId`：

1. 同一订阅、会话和稳定 DWS profile tag；
2. attempt 是已进入 durable `sending` 或 `sent`、尚未绑定的正式 reply；
3. 完整出站正文规范化哈希相同；或原生提及被平台呈现为已绑定成员的 `@姓名`，且从原计划
   重建的发送正文仍与已持久化哈希相同。只接受完整等值，裸正文、未核实人名或已修改计划均不匹配；
4. 回显带平台时间戳，且与 `sending.started_at` 或 `sent_at` 相差不超过 15 分钟；
5. 候选恰好一条。

`sending` 阶段允许先保存唯一回显 ID，是为了封闭“DWS 已写入、bridge 尚未来得及把 reply 标记为 `sent`”
的并发窗口；它不会让撤回提前可用，reply 仍须收敛为 `sent`。缺失平台时间戳、零候选或多候选都
不猜。未绑定时 Web 显示“正在关联远端消息”，撤回入口不可用。升级前 attempt
没有发送前关联意图，因此不会参与回填。中间消息没有 durable attempt，也不会参与。

## Action 协议

Proxy 先执行只读查询：

```bash
cc-stand recall list
```

CLI 根据当前 Proxy 的订阅 Turn Context 查询该订阅的 cc-stand 记录，只返回历史动作的稳定本地
标识。显式 `--item-id` 仅用于诊断和旧调用兼容，不是模型可见协议。提交撤回时，正常 Agent 也不
填写当前 item/revision；CLI 解析活动 Turn 并在内部注入 revision：

```json
{
  "actions": [
    {
      "ref": "withdraw",
      "type": "recall",
      "recall_target": {
        "target_item_id": "round-previous",
        "target_plan_id": "plan-previous",
        "target_action_id": "action-1"
      }
    }
  ]
}
```

“撤回并改发”把新 `reply` 放在其后并 `depends_on: ["withdraw"]`。如果即使撤回失败也必须澄清，
Agent 可提交不依赖撤回、正文明确写“更正”的 reply。

## 状态与恢复

原 reply attempt 保留 `pending → sending → sent`，并追加：

```text
sent → recalling → recalled
               ├→ failed
               └→ unknown
```

`failed` 表示 DWS 明确拒绝，可由新的显式计划重试；`unknown` 必须在钉钉核对后选择“已撤回”或
“仍存在并重试”。DWS 明确返回“已经撤回”按幂等成功收敛。撤回计划自己的 attempt 独立记录执行
结果，依赖动作只在撤回成功后开始。DWS 返回后，原 reply 的撤回终态与撤回计划 attempt 在一次
store transaction 中落盘，避免崩溃后出现“原消息已撤回、计划仍为 unknown”的不可对账状态。Web
在创建独立撤回 Round 前先验证 target；陈旧、重复或未绑定请求不会留下伪 processing 记录。

## Agent 决策边界

Agent 仅在用户明确要求，或自己刚发送的回复存在明确事实错误、敏感信息泄露、发错对象时自主撤回；
后一种情况应同时提供修正版或说明。措辞润色、对方不同意、清理历史或隐藏审计都不是撤回理由。
目标不唯一、未绑定或 unknown 时必须询问或提示核对。

## 验证

- L1：适配器参数和响应解析；发送关联意图落盘；唯一回显绑定；歧义拒绝；Action 校验、审批、依赖、
  成功、失败、unknown、对账与重启恢复；Web 按钮和确认状态。
- L2：复用“明确要求撤回”和“发现错误后撤回并改发”合成场景，通过生产 Proxy prompt 回放，断言
  先查询、只使用稳定本地目标、不会直接调用 DWS 或猜 `openMessageId`。
- L3：获得授权后，在隔离会话发送一条唯一测试消息，等待 poll 绑定，再从 Web/API 撤回并同时核对
  本地 `recalled` 与钉钉下游结果。失败即停止，不扩大真实写入范围。

### 2026-07-21 验证记录

- L1：规定的 Go 定向包全部通过；`go test -race ./bridge ./platform/dingtalkdws` 通过；Web 生产构建、
  39 个 Vitest 测试和 6 个文档生成测试通过；相关包 `go vet` 通过。
- L2：`gpt-5.5`、Codex exec backend、`reasoning_effort=low` 在 `send_policy=approval` 下回放
  `message-recall-v1` 两个合成场景，均通过自动断言。明确撤回场景只提交 recall；敏感误发场景提交
  recall 后再提交依赖它的修正版 reply。两次都先调用 `recall list`，未直接调用 DWS，Agent 工具结果
  未暴露 `openMessageId`。脱敏回放记录生成在 `/tmp/cc-stand-recall-model-replay/`。
- L3：2026-07-22 经操作者明确确认，在私人自聊订阅发送一条带唯一标记的测试回复。发送返回
  `sent` 后，poll 将对应 reply attempt 唯一绑定到远端消息；通过与 Web 相同的 recall API 撤回，
  本地状态持久化为 `recalled`，原 `sent_at` 和发送 attempt 审计保留。随后用 DWS `message list-all`
  完整翻完测试时间窗内 2 页、19 条消息，远端消息 ID 和唯一正文均不再出现。测试未修改订阅配置，
  未执行重复撤回。当前本机 DWS 版本不支持文档所列的单聊定向查询参数，因此下游回读改用受限时间窗
  全量分页核验。
