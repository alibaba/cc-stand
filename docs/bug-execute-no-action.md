# Bug：proxy agent 完成工作后 engine 误报「未执行任何操作」

## 现象

proxy agent 处理完消息后，额外出现错误：

> agent 未执行任何操作（reply/execute/ignore），请检查 system prompt 或 AGENTS.md

具体表现：
- proxy agent 实际已完成工作（调了 reply 发送消息、或做了大量工具调用后输出 `NO_REPLY`），但 engine 检测不到
- 已成功发送的消息与 agent 气泡在 UI 上被分离
- 所有失败的 agent 框沉底显示

## 错误位置

`bridge/engine.go` — `ProcessRound` 函数：

```go
item = e.store.Item(itemID)
if item != nil && !isTerminalStatus(item.Status) && item.Status == StatusProcessing {
    return e.fail(itemID, fmt.Errorf("agent 未执行任何操作（reply/execute/ignore），请检查 system prompt 或 AGENTS.md"))
}
```

`runAgentTurn` 正常返回后，engine 检查 item 状态是否仍为 `StatusProcessing`，如果是则认为 agent 没有行动。

## 根因

### 根因 1：`InternalExecute` 不转移状态

`InternalExecute`（engine.go）执行完 execution agent 后 status 仍为 `StatusProcessing`。

三个 CLI 工具的状态转移对比（修复前）：

| 工具 | 状态转移 | 能通过检查？ |
|------|---------|------------|
| `reply` (auto send) | Processing → **Sent** (terminal) | YES |
| `reply --draft` | Processing → **Draft** | YES（非 Processing） |
| `ignore` | Processing → **Ignored** (terminal) | YES |
| **`execute`** | Processing → **Processing**（没变） | **NO** |

### 根因 2：agent 输出 `NO_REPLY` 文本代替调用 CLI 工具

从实际运行日志观察到：proxy agent 完成大量工具调用（如 Spectrum 排查）后，输出 `NO_REPLY` 文本结束 turn，而不是调用 `cc-stand ignore`。engine 只检查 item status，不读 agent 文本输出（`runAgentTurn` 的返回值被丢弃），所以无法识别 agent 的「无需回复」意图。

实际日志示例：
```
22:29:52  proxy  text      NO_REPLY
22:29:53  proxy  result    NO_REPLY
→ agent 未执行任何操作（reply/execute/ignore），请检查 system prompt 或 AGENTS.md
```

### 根因 3：`Done=true` 曾被误当成业务完成

proxy 可能在命令或其他工具完成后直接以空 `EventResult{Done:true}` 结束，也可能在不需要补充说明时
结束而不输出文本。`Done=true` 只证明 provider turn 已关闭，不能证明用户请求已有业务终态。若同时
没有 reply、act、ignore、execute 或其他更高优先级状态动作，就没有可展示或可发送的成功结果；旧
实现却生成空 `pending_reply`，让 Web 以“已完成”掩盖协议缺失。

### 根因 4：ToolResult failure 被提升成 Round failure

旧收尾逻辑在 Agent 空结束后扫描本轮事件。只要发现失败的 `EventToolResult`，就调用 `fail` 把
整个 item 置为 `failed`。但 ToolResult 只描述一次工具调用：Agent 可能已经在同一 turn 看到错误并
重试，也可能需要下一次同 session continuation 才能改参数或解释原因。把工具失败直接提升为
Round failure，会绕过 Agent 的恢复路径；一次非零 exit code 就足以终止整个任务。

## 时序分析

### 场景 A：execute 后未调 reply

```
ProcessRound                    Proxy Agent (Claude Code)         HTTP Server
    |                               |                               |
    |-- runAgentTurn -------------->|                               |
    |                              |-- Bash: cc-stand execute ------->|
    |                              |                               |-- InternalExecute
    |                              |                               |   status 仍 Processing
    |                              |                               |   runExecution...
    |                              |                               |   存储 result, 不改 status
    |                              |<- tool result (执行结果) ------|
    |                              |
    |                              | 系统 prompt 说「恰好一个指令」
    |                              | agent 认为 execute 已是那一个
    |                              | → 输出文本，结束 turn
    |<-- EventResult --------------|
    |
    | 检查: status == Processing? → YES → 报错!
```

### 场景 B：agent 输出 NO_REPLY 代替调 CLI

```
ProcessRound                    Proxy Agent (Claude Code)
    |                               |
    |-- runAgentTurn -------------->|
    |                              |-- Bash: 各种排查工具...
    |                              |-- Bash: 更多排查工具...
    |                              | 判断：这是自己发的消息回显，无需回复
    |                              | → 输出 "NO_REPLY"（没调 cc-stand ignore）
    |<-- EventResult "NO_REPLY" ---|
    |
    | agentText = "NO_REPLY"（修复前被丢弃: _ = runAgentTurn(...)）
    | 检查: status == Processing? → YES → 报错!
```

## 当前实现

### 1. execution 结果重新进入 proxy round（engine.go）

当前 `cc-stand execute --detach` 走 `BeginExternalExecute` / `CompleteExternalExecute`。
execution 完成后，原 item 从 `StatusProcessing` 转为 `StatusSuperseded`，结果进入 worker 的
`pendingExecResults`，再由 `flush` 创建一个新 round 交给 proxy 判断 reply、后续 execute 或
ignore。`approval` 下如果 proxy 已生成尚未发送的 `ReplyDraft`，原 item 保持
`StatusDraft`；完成回调清除 `AsyncExec` 后仍把结果注入新 round。这样执行结果不会被直接
当成回复草稿，也不会让原草稿失去审批入口。

`InternalExecute` 只保留给旧 internal API。能解析 proxy runtime 时，它也把原 item 标为
`superseded` 并把结果注入新 round；只有没有 proxy runtime 的兼容路径才在原 item 上保存
`ExecutionResult` 并转为 `StatusDraft`，且不会自动填充 `ReplyDraft`。
这条旧路径不具备 Proxy Round 的重投游标：用户主动停止仍保留 Draft 语义；provider 报告
interrupted/aborted/cancelled 则明确进入 Failed、清除 `AsyncExec` 并记录错误，不能制造空 Draft。

### 2. `ProcessRound` 增加 `ExecutionResult` 兜底（engine.go）

如果 execution 结果已经投递，但 proxy 没调用 `reply`、`act` 或 `ignore`，`ProcessRound`
只追加一次不含原任务和结果正文的 `terminal_plan_missing` 提示，要求在同一 session 里补交终态，
不得重复已完成副作用。提示后仍无终态则明确 Failed；不会把原始执行结果复制成对外
`ReplyDraft`，也不会生成空 Draft。

```go
if hasExecOutput {
    if e.claimTerminalPlanMissingReminder(itemID) {
        terminalPlanReminderPending = true
        return true, nil
    }
    return false, e.fail(itemID, errors.New("terminal_plan_missing"))
}
```

adapter 将 provider 的 interrupted/aborted/cancelled 终态规范化为可识别的 `EventError`。
同一 claimed round 最多自动重试三次；连续第四次中断会可见失败，避免热循环到外层超时。

### 3. `looksLikeNoReply` 识别旧文本协议并归入“对你说”（engine.go）

`ProcessRound` 不再丢弃 `runAgentTurn` 返回值，但 `NO_REPLY` / “无需回复”不再是
合法行动协议。正常 proxy 必须通过 Bash 调 `cc-stand ignore "原因"` 才能真正忽略；
如果只输出文本，后端把它归入 `pending_reply`，仅用户可见：

```go
agentText, err := e.runAgentTurn(ctx, sub, itemID, "proxy", prompt)
// ...
if looksLikeNoReply(agentText) {
    e.markPendingReply(itemID, agentText)
    return nil
}
```

匹配模式：`NO_REPLY`、`NO REPLY`、`NOREPLY`、`无需回复`、`不需要回复`。

当前正常路径是 proxy agent 调用隐式 Turn 命令 `cc-stand ignore "原因"`；`--item` 只保留给
外部调试。下面的 JSON 处理不是当前模型协议，只服务旧 session 输出与回归测试：它们可能直接输出旧版决策 JSON
（例如 `{"action":"ignore","item_id":"..."}`）。遇到这种旧协议输出时，
`ignoreReasonFromAgentText` 只提取其中的 `reasoning` 字段；没有 `reasoning` 时忽略原因保持为空。
这样 UI 不会把旧协议 JSON 当作「无需回复」原因展示。

### 4. 系统 prompt 要求行动命令并允许后续执行（prompts.go）

```go
sb.WriteString("如果本轮需要对外回复、执行任务或无需回复，必须通过 reply/execute/ignore 完成，不能只输出文本就结束。\n")
sb.WriteString("耗时任务用『先回执后执行』两步：先 reply 简短回执，再 execute --detach；拿到结果后再 reply 结论。\n")
```

`reply` 本身是合法行动，所以这条规则只能防止“完全没有工具行动”，不能识别回复文本里的
未兑现承诺。后续 prompt 还要求：如果 reply 承诺“我部署一下 / 我来修改 / 我去发布”等
具体工程动作，对应任务尚未启动时，同一轮必须实际发起 `execute --detach`；已有对应
execution 正在运行时只能如实回复状态，不能重复执行。ExecutionSession 结果里的建议、计划
或内部备注不能被直接改写成新的对外承诺。

### 5. 空输出与失败 ToolResult 显式收尾（engine.go）

`runAgentTurn` 收到 `Done=true` 且没有错误后，如果已有 reply、ignore、execute、reaction、
Action Plan 或 execution result 状态，仍按这些更高优先级状态收尾。只有非空 Agent 最终文本可以
转为 `pending_reply` 并写入 `ReplyDraft`。item 仍处于 `processing`、最终文本为空且没有更高优先级
状态时进入 `failed`；Web 展示原始错误和既有显式重跑入口，不生成可编辑、可发送到钉钉的虚假正文，
也不自动重试。

失败 ToolResult 的依据包括 `ToolSuccess=false`、非零退出码、`failed/error/canceled` 状态或事件
`Error`。bridge 把信号归一化到既有事件 `Error` 字段，不新增 API 字段；这条事件保留在审计里，
但不单独改变 Round 状态。`core.IsNoiseEvent` 即使看到空 tool output，也必须保留带 status、exit
code、success flag 或 error 的结构化 ToolResult。生产 `claudecode` adapter 也必须把 Claude Code
的 `tool_result.is_error=true` 转成失败 ToolResult，不能只写 debug 日志。事件 `Error` 只写固定失败
摘要，不把 stderr 复制进去；`ToolResult` 正文继续服从 adapter 既有的脱敏和长度限制，不能把 token、
cookie、凭据或私密内容带入 state、API 和 UI。

adapter 在一次 tool call 失败后仍可继续发送同一 turn 的事件。若它直接以 `Done=true` 空结束，
bridge 在同一 session 追加一次恢复提示，要求 Agent 改参数、换方案或说明无法继续。这个恢复仍属于
当前 Round，不走 auto-rotation；恢复期间产生的 reply、ignore、execute、Action Plan/Turn 决策或文本
优先于早先 ToolResult。若恢复再次以失败 ToolResult 空结束，bridge 停止重入并把 item 置为
`failed`，同时把该 ToolResult 事件中已经归一化、脱敏的原始错误保留到 `InboxItem.Error`。恢复
上限固定为一次，避免 adapter 持续空结束形成循环；再次执行只通过用户显式重跑入口触发。

安全类别 `implicit_turn_delivery_unknown` 是通用恢复的例外：它表示 internal command 对外投递后
结果不确定，重复 Agent turn 可能再次发送。Agent 空终态时 bridge 在提交本轮 delivery cursor 前识别
该类别，直接置为 `failed`，不追加恢复提示、不推进消息/引导/execution cursor、不创建
ActionAttempt；`InboxItem.Error` 保留安全类别，事件中的原始 ToolResult 保留给用户核实。其他工具
失败类别仍保持一次有界恢复。

session event channel 关闭、进程退出、Start/Send/resume 错误、超时、非受控 cancel、`EventError`、
provider 错误文本以及根本没有可投递输入仍走失败路径。这些错误表示 turn/session 无法继续，
与 Agent 已观察到的 ToolResult 不同。

## 修复后状态转移

| 场景 | 状态转移 | 结果 |
|------|---------|------|
| `reply` (auto send) | Processing → **Sent** | 正常 |
| `reply --draft` | Processing → **Draft** | 正常 |
| `ignore` | Processing → **Ignored** | 正常 |
| `execute --detach` 完成（auto/always 或无未发草稿） | 原 item Processing → **Superseded**；结果进入新 round | 正常 |
| `execute --detach` 完成（approval 且有未发草稿） | 原 item 保持 **Draft**、清除 AsyncExec；结果进入新 round | 保留审批入口 |
| 新 round 中 `reply` | Processing → **Sent/Draft**（按 send_policy） | 正常 |
| 新 round 中继续已授权步骤（auto/always） | reply 回执 → `execute --detach` → Processing | 正常 |
| 新 round 中继续已授权步骤（approval） | reply 草稿 → `execute --detach`；item 保持 Draft | 可审批且执行继续 |
| 旧 InternalExecute 成功且无 proxy runtime | Processing → **Draft**，保留 ExecutionResult | 兼容兜底 |
| 旧 InternalExecute 被用户主动停止 | Processing → **Draft** | 等待用户操作 |
| 旧 InternalExecute 收到 provider interrupted/aborted/cancelled | Processing → **Failed**，清除 AsyncExec 并记录错误 | 无空草稿 |
| 有执行结果但 proxy 未调终态协议 | 唯一一次 terminal reminder；仍缺失则 **Failed** | 无空草稿、无重复副作用 |
| 无 CLI + 输出 NO_REPLY | Processing → **PendingReply**（对你说） | 协议收紧 ✅ |
| 正常结束 + 无最终文本 | Processing → **Failed**（空 ReplyDraft） | 展示错误，可显式重跑 |
| ToolResult 失败后产生动作或文本 | 由后续动作决定；失败事件保留 | 不提升 Round failure |
| ToolResult 失败后空结束 | 同 session 恢复一次；耗尽后 **Failed** | 保留原始工具错误，可显式重跑 |
| ToolResult 为 `implicit_turn_delivery_unknown` 且空结束 | Processing → **Failed** | 不自动恢复、不推进 cursor，先人工核实 |
| provider interrupted/aborted/cancelled 连续超过三次 | Processing → **Failed** | 有界恢复，保留真实错误 |
| 其他 session/process/Event/provider 硬错误 | Processing → **Failed** | 保留真实错误 |

## 验证等级

ToolResult 与 Round failure 的状态分离属于 **L1 工程机制**；Tool failure 与
`terminal_plan_missing` 的同 session 恢复提示改变了模型可见上下文和会话语义，因此整项变更按
`docs/agent-interaction-verification.md` 归为 **L2 模型约定**。

本次只把普通空结束和既有恢复提示耗尽后的状态从空 `pending_reply` 收紧为 `failed`，不修改提示、
工具协议或恢复次数，因此该增量按 **L1 工程机制** 验证。

L1 合成测试覆盖：同一 turn 在工具失败后成功收尾、Agent 空结束后的同 session 恢复、恢复成功、
恢复耗尽、后续文本覆盖、`ToolSuccess=false`、非零 exit code、失败 status，以及恢复期间
`EventError`。测试断言失败 ToolResult 保留事件审计，普通空收尾和恢复耗尽均进入 failed，空收尾
不生成可发送正文，也不调用外部 DWS；非空文本仍进入 `pending_reply`。delivery unknown 场景还要
断言 Agent turn 恰好一次、所有 delivery cursor 不推进、ActionPlan/ActionAttempt 为零、安全类别和
原始 ToolResult 均保留。

P2 集成验收的等价用例在基线稳定超时等待 fail-closed；修复后该用例、普通恢复/恢复耗尽/空终态
矩阵及同矩阵 race 通过，仓库建议的 cc-stand Go 包集合和 `go vet ./bridge ./cmd/cc-stand` 通过。
测试使用合成 Agent，真实 DWS 写入为 0。该增量不改变 ToolResult、Prompt 或工具协议，按 **L1**
确定性安全门禁验证。

L2 应使用生产 Proxy adapter 和实际 system/user prompt 回放“命令失败后改参数成功”和“无法恢复后
解释原因”两类合成输入，检查模型是否理解恢复提示且不会重复调用同一错误命令。L3 不需要：该验证
使用本地 recorder 和 approval 策略，不发送钉钉消息。未执行 L2 时，交付报告必须列出未验证的
adapter/model 差异，不能用 L1 通过代替模型回放。
