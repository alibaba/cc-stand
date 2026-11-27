# Daemon 引擎优化：消息投递与上下文管理

## 背景

在 cc-stand 的 daemon 引擎中，proxy agent 通过消息触发机制处理用户输入。原有实现存在几个关键问题：

1. **消息重放（Message Replay）**：每次 proxy 重新运行时，会将 InboxItem 中的所有消息和引导作为新 prompt 发送给 Claude Code，导致已处理的消息被重复展示给 agent。

2. **回显循环（Echo Loop）**：agent 通过 `cc-stand reply` 发送回复后，钉钉会同步回显这条消息。回显进入 InboxItem 后再次触发 agent，形成循环。

3. **上下文丢失（Context Loss）**：Claude Code 的 session 有上下文压缩机制，长时间运行后会丢失早期对话细节。Agent 无法主动查询历史，也无法感知"刚才"或"之前"的上下文。

4. **引导不可见（Invisible Instructions）**：用户通过前端输入的引导（instruction）只以 toast 形式短暂显示，之后在时间线中不可见，用户无法确认引导是否生效。

## 解决方案

### 1. Delivered Cursor（投递游标）

**核心思想**：InboxItem 中的消息和引导只投递给 agent 一次，通过游标追踪已投递的内容。

**实现**：

```go
type InboxItem struct {
    // ... 其他字段
    DeliveredMsgCount        int `json:"delivered_msg_count,omitempty"`
    DeliveredInstrCount      int `json:"delivered_instr_count,omitempty"`
    DeliveredExecResultCount int `json:"delivered_exec_result_count,omitempty"`
}
```

**工作流程**：

1. 消息/引导进入 InboxItem 时，游标为 0（未投递）
2. `buildIncomingUserMessage` 用 delivered cursor 构建本次 delta；群聊还会附带完整的结构化
   `EPISODE_STATE` 权威快照，避免 steer/re-entry 只靠模型旧上下文恢复身份
3. `runAgentTurn` 完成后，调用 `advanceDeliveredCursors` 推进游标
4. 下次重入时，游标后的内容已被标记，不会重复投递

**效果**：
- 解决消息重放问题
- 解决回显循环问题（回显消息虽然进入 InboxItem，但游标已推进，不会触发 agent）
- Agent 的语义输入是增量，群聊身份与 revision 状态同时有完整结构化快照

### 2. Trigger/Context 分离

**核心思想**：触发条件（trigger）和上下文投递（context）是两个独立的概念。

**原有逻辑**：
- `trigger_scope` 为 `others` 时，owner 自己的消息会被过滤掉，不进入 InboxItem
- 导致 agent 看不到主人说过的话，上下文断裂

**优化后**：
- 所有消息都进入 InboxItem（context 层）
- `trigger_scope/trigger_keywords` 只决定是否重置 batch window（trigger 层）
- 未触发消息不唤醒或 steer agent，但会在下一次合法 trigger 时作为上下文投递

例外：`trigger_scope=none` 用于只读订阅，消息只进入本地消息仓库和 Web 时间线，
不进入 agent worker 上下文，也不会创建 InboxItem。

订阅暂停（`enabled=false`）位于更外层：后台轮询直接跳过该订阅，不主动拉取或同步消息，
也不推送桌面通知。用户主动打开暂停订阅时允许显式懒同步，便于只读查看最新时间线。

**实现**：

```go
func (e *Engine) EnqueueMessage(sub dingconfig.SubscriptionConfig, msg dingtalkdws.Message) {
    isSelf := e.isSelfMessage(msg)
    
    // 触发判断
    shouldTrigger := true
    switch sub.EffectiveTriggerScope() {
    case "none":
        return
    case "others":
        shouldTrigger = !isSelf
    case "me":
        shouldTrigger = isSelf
    }
    if shouldTrigger && sub.HasTriggerKeywords() && !e.matchesTriggerKeyword(sub, msg) {
        shouldTrigger = false
    }
    
    // 所有消息都入队
    w.pendingMsgs = append(w.pendingMsgs, msg)
    
    // 每次 Proxy 唤醒都要求合法 trigger；未触发消息只保留为 pending context
    if shouldTrigger {
        w.hasTrigger = true
        w.resetTimerLocked()
    }
}
```

**效果**：
- Agent 能看到完整的对话上下文（包括主人说过的话）
- Owner/未命中关键词的消息不会触发 agent 响应（避免自问自答和无关群消息插入 active turn）

#### 2.0.1 群聊 conversation episode

群聊把多人消息保留在一个连续 conversation episode：B 可能补充或纠正 A，不能简单按发送者拆
Round。所有正常群订阅都使用统一 Turn Context，不再由配置开关选择协议；完整协议见
`message-processing-concurrency.md`：

- 触发规则约束每次唤醒；未触发消息只保留在 pending context，直到后续合法 trigger 将其一起
  追加并 steer；
- 每条消息保留不可变 message/sender identity，prompt 提供完整 `EPISODE_STATE` 和本次 delta；
- Proxy 一次提交 TurnCommit/Action Plan，可生成一条共同回复或多条独立回复；
- 普通回复无 anchor 并固定发往订阅 target；quote、reaction、mention 等定向动作才引用 message ID，
  bridge 解析身份，不依赖 `Messages[0]` 或最近消息。

群聊 system prompt 不暴露内部 item/revision；bridge 通过严格 plan schema、message ID 解析、内部
revision CAS 和 ActionAttempt 状态保证身份与副作用安全。

#### 2.1 命中触发后的确认表情

订阅可通过 `reaction_emoji` 配置一个钉钉默认表情名，保留值 `random` 表示每次触发时
从同一份钉钉默认表情列表中随机选择，空值表示关闭。配置加载和 Web 保存时由
`dingconfig.Config.Validate` 校验，其他值会直接拒绝，避免把无效配置留到运行时。
群聊还可通过 `reaction_scope=mentions` 把自动表情收窄到 @ 当前账号的触发消息；空值或
`triggered` 保持原有的所有触发消息语义。单聊不接受 `mentions`。

自动表情属于触发层，不属于上下文层：

```text
消息进入 EnqueueMessage
-> trigger_scope / self identity / trigger_keywords 判定
-> 消息同步进入 pendingMsgs；命中表情条件时登记精确消息级 in-flight owner，异步调用 DWS AddEmoji
-> AddEmoji 完成：成功时把消息引用和实际 emoji 记入 worker pending，失败只记录警告
-> 对应订阅的 reaction 完成后重置 batch window；静默窗口结束后随 InboxItem 持久化，启动 Agent round
-> 该 round 的钉钉回复实际发送成功：逐条调用 DWS RemoveEmoji 并持久化结果
```

不变量：

- 只有真正命中触发条件的消息才贴表情；仅作为后续上下文的消息不贴。
- `reaction_scope` 空值等价于 `triggered`，保持旧订阅的所有触发消息行为。
- `reaction_scope=mentions` 只收窄群聊表情，不改变消息触发、上下文摄取或 Agent round。
  @ 由 DWS verified mention 或现有 `{me}` 文本规则识别；两者都不可用时不贴表情。
- 低频 mention discovery 到达时，如果消息已经进入或完成 InboxItem，现有去重规则不会重新处理
  消息或补贴表情；bridge 也不会为了等待结构化 @ 而延迟正常消息处理。
- `trigger_scope=none` 不贴表情，也不创建 Agent round。
- `reaction_emoji=random` 在每条命中消息上独立选取，允许连续两次碰巧选到同一表情。
- `AddEmoji` 在启动该消息对应的 Agent round 前完成，作为“已接收”的即时反馈。
- reaction 不是消息处理事务的一部分。DWS 超时、权限或消息 ID 错误只写结构化警告日志，
  消息仍进入 pending，Agent 仍按原流程处理。
- 只有 `AddEmoji` 成功的自动 trigger reaction 才进入 `InboxItem.TriggerReactions`。记录保存
  message/open-message/conversation 引用、实际 emoji、添加时间、移除时间、尝试次数和最后错误；
  因此 `random` 不依赖重算，审批跨进程后也能撤回当时实际选中的 emoji。
- 同一 round 合并多条触发消息时，每条成功添加的 reaction 独立记录和清理；后续只作为上下文
  的消息没有记录，也不会被误撤。
- 自动 `AddEmoji` 使用带引用计数的精确消息级 reaction lock，不得在 DWS 调用期间持有 Engine、
  PollOnce 或 subscription worker mutex；同一消息的重复摄取会串行去重，不同消息绝不因哈希碰撞
  共享网络锁。慢调用只推迟对应订阅的 Agent round，不阻塞其他订阅的摄取和 cursor 推进。
- worker 把 reaction 从 pending 交给 Store 时，先在 worker 锁内转移到私有 in-flight 集合并清空
  pending，再释放锁执行持久化。持久化成功后清除 in-flight，失败则原子放回 pending；任一时刻
  reaction 只能由 pending、in-flight 或 durable InboxItem 之一持有。
- 消息 handoff 有独立的 in-flight 集合，覆盖未配置表情、`mentions` 未命中和 `AddEmoji` 失败的
  消息；late mention 在 Store 提交前后都不能穿过空窗重新进入 worker。TurnCommit、手动回复和
  Execute 使用同一个 wait-and-lock 门，在 reaction add 归零时保持 worker 锁再快照、领养和校验
  revision，不能把“正在等待 reaction”解释成“没有 pending 输入”。
- 活跃 Proxy 通过 `adoptPending` / `steerPending` 领养新消息时，必须把对应 reaction 与消息一起
  移入当前 `InboxItem`；`Store.MutateItem` 在副本上修改，写盘成功才提交内存指针。持久化失败时
  item 保持原样，消息、reaction、引导和执行结果一起放回 pending，不能同时存在于两处或遗留给下一轮。
- 首次创建 round 的 `UpsertItem` 失败时，Store 回滚未落盘的内存 item，worker 把消息、reaction、
  引导、执行结果和 `hasTrigger` 一起放回 pending 并重新挂 batch timer；不能留下无法恢复的孤儿表情。
- bridge 是 lifecycle owner。普通 `send()` 在 DWS 回复成功且 round 完成 `StatusSent` 后进入
  cleanup；round 进入 `StatusIgnored` 时同样清理，因为确认表情只表示 Agent 正在处理。创建
  approval 草稿、发送失败和 execute-only 不清理。
- detached execution 的 reaction 仍归原始 trigger round。execution-result round 真正发送回复时，
  bridge 通过持久化的 `ExecResults.ItemID` lineage 回溯并清理原 round；单纯执行完成不会清理。
- `cc-stand react --message-id <message_id>` / `unreact --message-id <message_id>` 是显式手动动作，
  bridge 只接受当前 InboxItem 中的 message ID，并解析到该条消息的 DWS 引用；单消息旧 item 可省略
  flag，多消息 episode 省略时直接拒绝，绝不默认选择首条或最新一条。手动动作不创建自动 lifecycle
  记录。若手动 react 与已有
  自动 reaction 的消息和 emoji 相同，该记录转为 `manual_override`，后续回复不得撤回；手动
  unreact 则把该记录标记为已显式移除。bridge 使用精确消息级 reaction lock 串行化同一消息的
  Add/Remove 与手动 react/unreact；不同消息不共享一把全局网络锁，避免慢 DWS 调用阻塞所有订阅。
- 显式 `react` / `react-text` 在 DWS 成功后记录本轮 `reaction_sent_at`；它不立即终止 Proxy turn，
  后续 reply/act/execute/ignore 仍可覆盖。turn 正常结束且没有后续终态动作或模型错误时，
  reaction-only 收敛为 `StatusSent`。显式 `unreact` 不记录该 marker，也不能单独完成 Round。
- `RemoveEmoji` 是终态提交后的 best-effort 副作用。失败只结构化告警并更新该 reaction 的
  `remove_attempts` / `last_error`，绝不把已发送回复或 ignored 状态改判失败；服务启动恢复会按
  `SentAt` 或 `StatusIgnored` 重试尚未移除、且未被手动接管的自动 reaction。`SentAt` 路径包括后来
  被 execution 改成 processing/draft/superseded 的 item 及 execution lineage。
- cleanup 继承回复或启动恢复的 `context.Context`，并为单次 DWS 调用追加 15 秒上限；调用取消后
  不再开始新的撤回。已经进入 DWS 的尝试若被取消，仍记录失败状态供后续恢复重试。
- 自动 AddEmoji 的 15 秒预算覆盖精确锁等待和 DWS 调用全程。异步任务归 daemon reaction
  lifecycle 所有：daemon stop 会取消并 join；取消完成只释放 owner、不重挂 timer，后续 daemon
  start 再恢复仍在 pending 的 worker，避免 stop 后启动 Agent round 或留下后台 goroutine。
- reaction cleanup 不改变 `poll_cursor`、审批裁决或发送策略；`StatusSent` / `StatusIgnored` 仍是
  Round 终态的权威状态，reaction 子状态只负责诊断和重试。

### 3. Session 上下文管理

**问题**：Claude Code 的 session 有上下文压缩，长时间运行后会丢失早期对话。Agent 无法主动查询历史。

**解决方案**：

#### 3.1 `cc-stand history` 工具

新增 CLI 命令，让 agent 可以按需查询历史消息：

```bash
# 查询最近 20 条
cc-stand history <subscription_id> --limit 20

# 查询指定时间范围
cc-stand history <subscription_id> --after 1717500000 --before 1717600000
```

**实现**：
- HTTP API: `POST /api/internal/history`
- 后端调用 `Store.LoadMessages(subID, beforeMilli, afterMilli, limit)`
- 输出格式化的纯文本，方便 agent 解析

**系统提示更新**：
```
遇到对方提到"刚才"、"之前"等引用时，使用 cc-stand history 查询上下文。
```

#### 3.2 Session Summary 自动写入

每次 agent turn 完成并完成 action/status 归一化后，自动写入会话摘要到
`memory/session-summary.md`：

```go
func (e *Engine) appendSessionSummary(subID, itemID string) {
    item := e.store.ItemSnapshot(itemID) // canonical post-turn state
    summaryPath := filepath.Join(proxyDir, "memory", "session-summary.md")
    // 写入实际发送内容/草稿、execution 结果、错误和最终状态；不记录模型内部自述
    writeTextAtomic(summaryPath, boundSessionSummary(existing+summary))
}
```

**效果**：
- 新 session 启动时可以读取摘要，快速恢复上下文
- 即使 Claude Code 压缩了早期对话，摘要仍保留关键信息
- bridge 是该文件的唯一逻辑写者；proxy 和 memory agent 不直接维护它
- 审批发送、Ignore、Dismiss、直发等 turn 外状态变化也会刷新最新快照
- 文件按 UTF-8 rune 保留最近约 32K 内容并尽量从完整条目开始，避免长期订阅每轮读取
  一个无限增长的 summary；完整历史仍由 archive/store 保存

### 4. 前端：Instruction Bar（引导可视化）

**问题**：用户输入的引导只以 toast 形式短暂显示，之后不可见。

**解决方案**：在时间线中插入琥珀色的引导条（InstructionBar），与消息气泡并列显示。

**设计**：
- 不是气泡，而是横条（类似日期分隔符）
- 琥珀色 + 虚线边框，视觉上区分于对话气泡
- 显示引导内容预览（前 40 字符）
- 点击可展开完整内容

**实现**：
- `Entry` 类型新增 `kind: "instruction"`
- 从 `InboxItem.instructions` 提取引导，按时间排序插入时间线
- `InstructionBar` 组件渲染引导条

**效果**：
- 引导有持久的视觉落点，用户可以确认引导是否生效
- 引导在时间线中的位置清晰可见（位于触发消息之后、agent 回复之前）

### 5. System Prompt 版本标记

**问题**：修改 system prompt 后，旧的 Claude Code session 仍在使用旧版本，导致行为不一致。

**解决方案**：在 system prompt 开头加入版本标记，prompt hash 变化时自动废弃旧 session。单聊
兼容协议仍是 v2；开启灰度的群聊 episode 使用 v4，并明确完整 snapshot 与 delta 的职责：

```go
sb.WriteString("你运行在 cc-stand 群聊 episode 协议 v4。\n")
sb.WriteString("每次 user message 都包含 bridge 生成的 EPISODE_STATE 完整快照和本次新增消息 ID。\n")
```

**效果**：
- 部署新代码后，下一个 turn 会自动创建新 session
- 无需手动清理旧 session

### 6. 引导路由逻辑（routeInstruction）

**问题**：引导注入到已完成的旧 item 时，会导致旧 Agent 气泡重新激活，时间线错位。

**解决方案**：`AddInstruction` 使用 `routeInstruction()` 决定引导去向：

```go
func (e *Engine) routeInstruction(w *subWorker, requestedItemID string) (string, bool) {
    // 1. proxy 在跑 → 注入到 activeProxy，打断重入
    if w.activeProxy != "" {
        return w.activeProxy, false
    }
    // 2. execution 在跑 → 注入到 execItem，打断后回 proxy
    if w.execItem != "" {
        return w.execItem, false
    }
    // 3. 原始 item 在 running 中且未完成 → 注入到它
    if w.running[requestedItemID] {
        item := e.store.Item(requestedItemID)
        if item != nil && !isTerminalStatus(item.Status) {
            return requestedItemID, false
        }
    }
    // 4. 否则 → 开新轮次
    return "", true
}
```

**效果**：
- 新的引导创建新的 Agent 气泡，不再堆积在旧的待审批气泡下方
- 历史待审批气泡留在原来的位置，不受新引导影响
- 时间线排序和 Agent 看到的上下文对齐

### 7. 用户动作上下文可见性（User Action Context）

**问题**：用户在控制台里审批、编辑发送、直发、拒绝或批量忽略后，store 中的
`InboxItem` 状态会更新，但正在运行或后续运行的 proxy session 不一定能看到这些用户动作。
典型失败模式是：上一轮草稿已经被用户改成最终内容并发送，但下一轮 agent 的 session
记忆里仍保留"草稿已创建、等审批"，于是误判为"草稿还没审批"。

**不变量**：

- 用户动作是事实上下文，优先级高于 agent 旧 session 里的推理和摘要。
- 已发送内容必须明确标注为"已经发到聊天中"，不能被 agent 理解成待审批草稿。
- 拒绝/忽略也是用户动作，后续 agent 必须知道该轮次已经被用户否掉。
- agent 自己通过 `InternalIgnore()` 做出的 ignore 不反向注入为用户动作，避免 agent
  把自己的决策当成用户新指令。

**实现**：

1. 每次构建增量 prompt 时，`runClaimedRound()` 调用
   `recentOutbound(sub.ID, 5)`，把最近已发送内容传给 `buildIncomingUserMessage()`。
2. `buildIncomingUserMessage()` 在新消息前追加"最近已发送给对方的内容"区块，并明确说明：
   这些内容已经发送到钉钉聊天中，不是待审批草稿。
3. `DirectSend()`、`send()` 成功后调用 `injectUserActionContext()`：
   - 直发：`[订阅者已亲自直发给对方] ...`
   - 审批/发送：`[订阅者已审批/发送给对方] ...`
4. `Ignore()` 和 `DismissAll()` 也调用 `injectUserActionContext()`：
   - 单条拒绝：`[订阅者已拒绝/忽略此轮次] ...`
   - 批量拒绝：`[订阅者已批量拒绝/忽略 N 个待处理轮次]`
5. 如果同订阅下有其他 active proxy，注入动作上下文并 interrupt 当前 turn，让 agent
   用新的事实上下文重入；如果动作发生在同一个 source item 上，不重复打断自己。

**状态归属**：

- `StatusSent`、`StatusIgnored` 仍然是 store 中的权威状态。
- `recentOutbound` 只记录已发送内容，不记录拒绝；拒绝通过 instruction 注入表达。
- 用户动作注入只影响 proxy 上下文，不改变 DWS 消息归档和 poll cursor。

**效果**：

- 后续 agent 能看到"用户已经说过什么"，不会把已发送回复当成未审批草稿。
- 正在运行的 proxy 能被用户动作及时打断并重入，避免继续基于过期上下文生成草稿。
- 批量忽略不会产生大量 instruction 噪声，而是按订阅聚合为一条用户动作事实。

### 8. 前端排序（updated_at 定位 open item）

**问题**：Agent 气泡的 `at` 字段基于消息时间（`lastAt + 1`），不考虑后续注入的引导，导致新消息排在旧待审批气泡下方。

**解决方案**：未完成 item 用 `updated_at` 排序，已发送 item 用 `sent_at`：

```tsx
const at =
    item.status === "sent"
        ? toMillis(item.sent_at || item.updated_at) || lastAt + 1
        : toMillis(item.updated_at) || lastAt + 1
```

**效果**：
- 已发送的 item 用 sent_at 锚定在发送位置，保持历史稳定
- 未完成的 item 用 updated_at，反映最新交互时间（含新引导注入）
- 新消息和新引导按时间正常排列，旧的待审批气泡跟随其最后活动时间

## 效果验证

### 消息重放问题

**Before**：
```
[Agent Turn 1]
Prompt: [消息A, 消息B]
Agent: 回复X

[Agent Turn 2 - 新消息C到来]
Prompt: [消息A, 消息B, 消息C]  ← A、B 重复出现
Agent: 困惑，再次处理A、B
```

**After**：
```
[Agent Turn 1]
Prompt: [消息A, 消息B]
DeliveredCount: 0 → 2
Agent: 回复X

[Agent Turn 2 - 新消息C到来]
Prompt: EPISODE_STATE[A,B,C] + delta[C]
DeliveredCount: 2 → 3
Agent: 用完整身份快照理解关系，只把 C 当成本次新增事实
```

### 回显循环问题

**Before**：
```
① 用户发消息 → agent 回复
② 钉钉同步回显 → 进入 InboxItem
③ buildIncomingUserMessage 全量重放 → agent 看到"自己刚说的话"
④ agent 误以为对方又说了一遍 → 再次回复
⑤ 循环...
```

**After**：
```
① 用户发消息 → agent 回复
② 钉钉同步回显 → 进入 InboxItem
③ DeliveredCursor 已推进 → 回显消息不会触发 agent
④ 无循环
```

### 引导可视化

**Before**：
```
[Toast: "引导已注入"] → 3秒后消失
用户：引导去哪了？生效了吗？
```

**After**：
```
[消息气泡: 用户消息]
[引导条: 📌 引导：请简短回复]  ← 琥珀色横条，持久显示
[Agent 气泡: agent 回复]
```

## 技术细节

### 游标推进时机

游标在 `runAgentTurn` 返回后按载荷类型推进：

```go
deliveredMsgs := len(item.AllMessages()) - item.DeliveredMsgCount
deliveredInstrs := len(item.Instructions) - item.DeliveredInstrCount
deliveredExecResults := len(item.ExecResults) - item.DeliveredExecResultCount

w.setActiveProxy(itemID)
agentText, err := e.runAgentTurn(ctx, sub, itemID, "proxy", prompt)
w.clearActiveProxy(itemID)

// 消息/引导进入持久 session 后即推进；中断时不提交 execution callback。
if !errors.Is(err, errNotDelivered) {
    if errors.Is(err, errTurnInterrupted) {
        deliveredExecResults = 0
    }
    e.advanceDeliveredCursors(itemID, deliveredMsgs, deliveredInstrs, deliveredExecResults, false)
}
```

**理由**：普通消息和引导在 `Send` 成功后已进入同一持久 session，中断重入时重放
会增加重复回复风险。Execution callback 则是回调 round 的唯一可操作载荷；只要 proxy turn
被中断、还未完成动作，就不推进 `DeliveredExecResultCount` / `DeliveredExecutionResult`。重入会再次
带上该结果，成功完成 turn 后才提交游标。这避免了回调先被标记“已投递”，重入随后落入
“没有待处理的新消息”的丢结果故障。`errNotDelivered` 表示连 `Send` 都没有成功，因此所有
游标都保留；其他送达后失败仍落 `failed`，人工重跑通过 `ResetDeliveryCursors` 显式重放。

### 空 Prompt 优化

当所有消息和引导都已投递时，`buildIncomingUserMessage` 返回空字符串，`runClaimedRound` 直接退出：

```go
prompt := buildIncomingUserMessage(item)
if prompt == "" {
    return nil  // 无需触发 agent
}
```

**效果**：避免无意义的 agent 调用，节省 token。

## 兼容性

### 旧数据迁移

游标字段使用 `omitempty`，旧数据的游标默认为 0。首次读取时，所有消息会被视为未投递，触发一次完整投递。这是一次性行为，之后游标正常工作。

### API 变更

`Store.LoadMessages` 签名变更：

```go
// Before
func (s *Store) LoadMessages(subID string, before int64, limit int) []Message

// After
func (s *Store) LoadMessages(subID string, before, after int64, limit int) []Message
```

现有调用处已更新（传入 `0` 作为 `after` 参数）。

## 总结

本次优化通过引入 Delivered Cursor 机制，从根本上解决了消息重放和回显循环问题。Trigger/Context 分离让 agent 能看到完整上下文，同时避免自问自答；可选的 `reaction_emoji` 在触发命中后、Agent 启动前给出确认反馈，且 reaction 失败不影响处理。`cc-stand history` 和 Session Summary 让 agent 具备长期记忆能力。Instruction Bar 提升了用户体验，让引导的注入过程可视化。用户动作上下文保证审批发送、直发、拒绝和批量忽略这些控制台动作也会成为 agent 可见的事实，避免旧 session 记忆覆盖真实状态。

## FAQ

### Q：Agent 自己发送的消息（通过钉钉回显）会被投递给 Agent 吗？

**A：当前实现会，但不会触发 Agent 响应。**

回显消息进入 pendingMsgs 后，会被 adoptPending 合入 InboxItem。由于游标已推进，回显消息落在 `DeliveredCount` 之后，属于"未投递"区域。但因为没有新的触发消息来重置 batch window，所以不会开新 turn——回显消息就安静地待在上下文里。

当后续有对方的新消息触发新 turn 时，agent 会看到自己之前发的回显消息作为上下文的一部分。这意味着：

- **Agent 能自然地知道自己之前说过什么**，不用靠 memory 文件来回忆
- **不会形成循环**，因为回显不会触发 batch window 重置
- **上下文完整**，agent 看到的是完整的对话流（对方说的 + 自己说的 + 对方再说 + ...）

```
Turn 1:
  ① 用户消息 A 进入 InboxItem {Messages: [A], DeliveredCount: 0}
  ② agent 看到 A → 回复 X
  ③ advanceDeliveredCursors → DeliveredCount = 1

Turn 2 (回显到来，无触发):
  ④ 钉钉回显 X → adoptPending → InboxItem {Messages: [A, X], DeliveredCount: 1}
  ⑤ X 在游标之后，但没有新触发消息 → 不开新 turn
  ⑥ X 安静地待在上下文里

Turn 3 (对方新消息 B 到来):
  ⑦ B 进入 → 触发 batch window → buildIncomingUserMessage → prompt = [X, B]
  ⑧ agent 看到 X（自己之前说的）和 B（对方新说的）→ 自然衔接回复
```

回显仍会保存在订阅时间线，并以明确的 self/outbound 类型进入受控上下文；它不能成为 Response
Plan action 的隐式 anchor，也不能绕过回显去重重新打开 episode。

### Q：Owner 消息（trigger_scope=others 时）会触发 Agent 响应吗？

**A：不会触发响应，但会进入上下文。**

当前实现中的 Trigger/Context 分离是：
- **触发层**：`trigger_scope=others` 时，owner 的消息不重置 batch window，不触发 agent
- **上下文层**：owner 的消息照样进入 pendingMsgs，下次对方消息触发时一起投递给 agent

效果：agent 能看到主人说过的所有话，但不会自问自答。

当前实现保持这个产品效果：无论 episode 是否已经打开，owner/非触发消息都只留在 pending
context，不会重置 timer、steer 或恢复 waiting continuation；后续合法 trigger 到来时，它们才与
该 trigger 一起作为 delta 进入完整 `EPISODE_STATE`。只有 quote、reaction、mention 等定向动作
引用 message ID，不能由消息位置隐式决定。

### Q：trigger_scope=none 会发生什么？

`none` 用于“只展示消息”的订阅。PollOnce 仍会同步这些会话的消息到本地消息仓库，
Web 时间线可以查看；但不会创建 inbox round、不会启动 proxy/execution agent，
也不会参与自动 dream。

### Q：Session 被 Claude Code 压缩或新建后，历史上下文会丢失吗？

**A：不会。有四层保障：**

1. **Delivered Cursor**：保证消息不会重复投递，即使新 session 也能从正确的增量开始
2. **Durable State**：`todo.md`、canonical session summary、session handoff 和 daily memory 保存未闭环任务与结论
3. **Fresh Bootstrap**：只在新 session 首轮注入当前 bounded snapshot 和最近 20 条渠道聊天
4. **cc-stand history**：agent 可以按需查询完整消息历史，补充细节

### Q：引导注入后，时间线里能看到吗？

**A：可以。引导以琥珀色横条的形式显示在时间线中。**

引导不是气泡，而是和日期分隔符同级的系统条。显示内容预览（前 40 字符），位于触发消息之后、agent 回复之前。用户可以清楚地看到引导注入的时间点和内容。

### Q：修改了代码后，旧的 Claude Code session 会自动废弃吗？

**A：会。System prompt 版本标记机制自动处理。**

system prompt 开头包含协议版本信息，其 SHA256 hash 存入 `state.json` 的 `prompt_hashes`。代码变更导致 prompt 内容变化时，hash 不匹配，Claude Code 会自动创建新 session，不 resume 旧的。

### Q：新引导注入时，会堆积在旧的待审批气泡下方吗？

**A：不会。引导路由逻辑确保新引导创建新轮次。**

当没有活跃的 proxy/execution turn 时，新引导会创建一个新的 InboxItem，而不是往旧的 draft item 里塞。这样时间线上：

```
[消息]  → [引导A]  → [Agent气泡1]  → [消息]  → [引导B]  → [Agent气泡2]
  ↑                    ↑                  ↑                   ↑
 03:16              03:53              04:00              04:15
```

而不是：

```
[消息]  → [Agent气泡1(堆积了引导A+B+C)]  → [消息]  → [Agent气泡2]
  ↑                    ↑                    ↑
 03:16              03:53                04:00
```

### Q：未完成轮次的 Agent 气泡在时间线中的位置如何排列？

**A：未完成 item 用 updated_at 定位，反映最新交互时间。**

前端排序逻辑：
- 已发送的 item：用 `sent_at` 锚定在发送位置，保持历史稳定
- 未完成的 item（draft/processing/queued）：用 `updated_at`，每次注入引导都会更新

这样新消息按时间正常排列，旧的待审批气泡跟随其最后活动时间位置，时间线和 Agent 看到的上下文顺序对齐。
