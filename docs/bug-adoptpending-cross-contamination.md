# adoptPending 跨 InboxItem 消息污染 Bug 分析

## 问题现象

proxy session 用 `--resume` 恢复后，发了新的告警消息，但 claude 回复了旧问题的分析结果。

具体场景：
1. 用户在钉钉群发 OSS 告警，要求 cc-stand 用 a2a loopat 排查
2. cc-stand 回复了「之前已经用 loopat 排查过了」的旧结论
3. 用户说「你再看看」后才得到正确结果

## 根因

`adoptPending` 是 **worker 级别的全量 drain**——它不区分 pending 消息属于哪个 InboxItem。

正常情况下（用户打断 → re-enter）没问题，因为只有一个 item 在跑。但当 **execution result reprocess** 触发时，worker 的 pending 队列里可能有另一个 item 的残留消息，被错误地偷走并合并到错误的 item。

## 设计意图与模型张力

有怀在单聊中描述的设计意图：

> 有个全局的对话框呗
> 现在跨对话的一些任务搞不定
> 后面 proxy 甚至可以互相对话 & 发配任务到不同的 execution
> 我的想法是可以在这里当一个 agent window
> 区别是，不显示全部聊天记录，只显示 agent 的过程，滑动窗口

### 用形象的方式理解

想象你坐在一个**工位**（agent window）前面，面前有一条**传送带**（钉钉消息流）。

- 传送带上不断送来各种东西：有怀的问题、小陟的请求、墨陌的指令、告警通知……
- 你的工位上有一个**工作台**（proxy session），你一次只能处理一件事
- 你拿起一个任务放到工作台上做，做完后把结果从另一边送出去
- 传送带不会停——你做的过程中，新的东西继续堆在传送带末尾的**等待区**（pendingMsgs）
- 做完手头的事，你会去等待区拿下一个任务

这就是有怀说的「全局的对话框」——**一个窗口、一条流水线、一个 agent 在处理**。

### 但管理层把这件事切成了 round

为了让系统能追踪"这条回复是回哪条消息的"、"这个执行结果是哪个任务产出的"，管理层引入了 **item/round** 模型：

```
实际（线性）:     消息 ──→ 消息 ──→ 消息 ──→ 消息 ──→ 消息
                ↓
工位（proxy）:   [处理 A] [处理 B] [处理 C] [处理 D] [处理 E]
                ↓
管理（round）:   [Item A] [Item B] [Item C] [Item D] [Item E]
```

每个 item 是一个**管理上的快照**——把几条消息打包，跟踪它的状态（processing → draft → sent）。但工位上的 agent 完全不知道这些，它只看到一条连续的对话。

### 张力在这里

**线性 vs 切片**：proxy 是一条线性的对话流，但 item 管理把它切成了离散的 round。正常路径下切片没问题——flush 把 pending 打包成新 round，adoptPending 在打断后补充遗漏的消息。但一旦引入并发（execution 异步回调），切片管理就漏了：

```
正常（单 round 在跑）:
  Item A 在跑 → 打断 → re-enter → adoptPending → pending 都是给 A 的 ✅

异常（execution 异步回调）:
  Item A yield（等 execution）
  Item B 创建并开始跑
  Item B 被打断 → pending 里有 B 的消息
  Item A 的 execution 完成 → re-enter → adoptPending
  → 把 B 的消息偷到 A 的 prompt 里 ❌
```

**根因就是**：proxy 的消息处理是线性的，但 item 管理把这件事切成了 round，而切分的隔离边界在并发场景下被打破了。`adoptPending` 假设"pending 里的消息是给当前 round 的"，但异步回调让另一个 round 也来 adopt 了。

## 完整事件时序

```
Item A = rdjh3ss2egeew (有怀/小陟的讨论 + proposal issue)
Item B = rdjh3uocsvhg0 (告警排查 + loopat)
```

### 阶段 1：Item A 处理中 [15:24~15:33]

- 收到有怀的 DWS @测试消息、小陟的提问
- proxy 回复了 OSS 告警分析（基于自身推理，非 loopat 实际结果）
- proxy 回复了 reply 归属限制的解释
- proxy 调 `execute --detach` 查 issue #672300 → 后台执行中
- proxy turn yield，等待 execution 结果
- `w.activeProxy = "rdjh3ss2egeew"`

### 阶段 2：Item B 创建并处理 [15:33~15:35]

- 15:33:48 小陟发图片消息 + 15:33:52 墨陌发图片 → flush 创建 Item B
- Item B 的 proxy 开始处理
- 15:35:20 墨陌发 `@mobai 上面的告警使用a2a loopat排查` → 进入 Item B pendingMsgs
- proxy 尝试 `execute` 告警排查 → **失败**：`multiple active proxy rounds for execute`
  （因为 Item A 的 activeProxy 还在）
- proxy 试图补 `--item` 重试 → 被用户中断
- `w.activeProxy = "rdjh3uocsvhg0"`

这里暴露了一个独立的后续问题：`execute` 省略 `--item` 时曾扫描所有订阅的
`activeProxy`，而不同订阅本来允许并行。只要任意两个订阅同时有活跃 Proxy turn，调用方就会
收到 `multiple active proxy rounds for execute`，即使它所在订阅内只有唯一 active Round。

2026-07-20 的修复改为在 Proxy runtime 中注入稳定的订阅 ID，CLI 将其带给 internal API，
engine 只在该订阅 worker 内解析 `activeProxy`。没有把可变 item ID 固化进长期 session；显式
`--item` 仍优先，旧客户端的全局解析只作为兼容路径保留。Proxy adapter 若不能注入 session
环境则在 runtime 创建时明确失败；Execution agent 的子进程环境会移除这份 Proxy 订阅绑定，
避免嵌套执行错误复用原 Round。

### 阶段 3：关键消息进入 pendingMsgs [15:35:43]

- 墨陌发 `(现在不是a2a结束即时回调，所以我还做了引导`
- 这条消息进入 worker 的 `pendingMsgs`（属于 Item B 上下文）
- Item B 的 turn 被打断 → yield

### 阶段 4：Item A 的 execution 完成 [~15:35]

- issue #672300 查询结果返回
- `CompleteExternalExecute("rdjh3ss2egeew")` 写入 `ExecutionResult`
- `scheduleProxyReprocess(A)` 触发 Item A 重入

### 阶段 5：❌ Bug 触发 [~15:35]

Item A re-enter → `adoptPending("rdjh3ss2egeew")` **全量 drain pendingMsgs**：

```go
// bridge/worker.go:160
func (w *subWorker) adoptPending(itemID string) {
    // ...
    w.mu.Lock()
    msgs := w.pendingMsgs       // ← 把所有 pending 都取走了
    instr := w.pendingInstr
    w.pendingMsgs, w.pendingInstr = nil, nil
    // ...
    // 合并到 itemID 的 Messages 和 Instructions 里
}
```

被偷走的消息（本应属于 Item B）：
- `(现在不是a2a结束即时回调...`
- 之前残留的 `@mobai 上面的告警使用a2a loopat排查`

### 阶段 6：错误回复

Item A 的 `buildIncomingUserMessage` 拼出：
- 墨陌自己的消息 + issue #672300 结果（ExecutionResult）

proxy 看到两个东西：
1. issue #672300 结果 → **正确**回复 proposal 到 `rdjh3ss2egeew`
2. loopat 排查指令 → **错误地**用 `rdjh3uocsvhg0` 执行了告警排查

结果：proposal 回复发到了 Item A，告警任务混进了 Item B。

### 阶段 7：Item B 空转

- Item B re-enter → `adoptPending("rdjh3uocsvhg0")` → 没有新消息
- `buildIncomingUserMessage` 返回空 → "No response requested"
- 告警排查指令实际被 Item A 的 proxy 执行了，但关联到了错误的 item

### 阶段 8：后续告警重发时的错误回复

- 用户再次发告警 → 新 item
- proxy 在 resume 的历史上下文里看到之前 Item A 已经"分析过告警"
- → 回复"这个告警之前已经用 a2a loopat 排查过了"
- → 用户说"你再看看" → proxy 调 a2a（非 execute） → 返回了正确结果但已造成困惑

## 关键代码路径

### adoptPending（bug 所在）

```go
// bridge/worker.go:158
func (w *subWorker) adoptPending(itemID string) {
    item := w.engine.store.Item(itemID)
    if item == nil || isTerminalStatus(item.Status) {
        return
    }
    w.mu.Lock()
    msgs := w.pendingMsgs        // 全量取走，不区分来源 item
    instr := w.pendingInstr
    w.pendingMsgs, w.pendingInstr = nil, nil
    // ...
    // 把 msgs 合并到 itemID 的 Messages 里
}
```

### runClaimedRound 调用 adoptPending

```go
// bridge/engine.go:804
for {
    w.adoptPending(itemID)       // ← 每次 re-enter 都全量 drain
    item := e.store.Item(itemID)
    // ...
}
```

### scheduleProxyReprocess 触发重入

```go
// bridge/engine.go:1512
func (e *Engine) scheduleProxyReprocess(sub dingconfig.SubscriptionConfig, itemID string) {
    go func() {
        ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
        defer cancel()
        if err := e.ProcessRound(ctx, sub, itemID); err != nil {
            // ...
        }
    }()
}
```

## 可选修复方案

### ~~方案 A：reprocess 时跳过 adoptPending~~（已弃用）

在 `runClaimedRound` 的 re-entry loop 里，当 item 有未投递的 `ExecutionResult` 时，跳过 `adoptPending`。

**已弃用原因**：只修了表面问题，没有解决根因。execution 回调回到旧 round 的设计本身就是反线性的。

### ~~方案 B：pending 消息关联 item ID~~（已弃用）

改动较大，且仍保留了 execution 回调回旧 round 的设计。

### ~~方案 C：reprocess 不并发，走 interrupt + 注入~~（已弃用）

改动中等，仍需处理多种边界情况。

### ✅ 已实施方案：Execution 回调走新轮次 + Execution ID 关联

**核心思路**：execution 完成后的结果不再回到旧 round，而是作为新事件进入 worker 的 pending 队列，由 flush 创建独立的新 round 处理。

**具体改动**：

1. **新增 `ExecResultEvent` 类型**（`bridge/types.go`）
   - 包含 `ExecID`（类似 tool call ID）、`ItemID`（发起时的 item）、`Result`、`Error`

2. **`BeginExternalExecute` 生成 Execution ID**（`bridge/engine.go`）
   - 格式 `exec-xxxxxxxx`，用 crypto/rand 生成
   - 通过 `ExternalExecuteStart.ExecID` 返回给 CLI

3. **`CompleteExternalExecute` 改为注入事件**（`bridge/engine.go`）
   - 不再在 item 上设置 `ExecutionResult` / `DeliveredExecutionResult`
   - 不再调用 `scheduleProxyReprocess`
   - 改为将 `ExecResultEvent` 注入 `worker.pendingExecResults`
   - 启动 flush timer
   - 原始 item 从 `processing` 落为 `superseded`，表示已被结果轮次接管；
     不能落为无草稿 `draft`，否则 Web 会误报待审批/中断

4. **`flush` 分离消息和执行结果**（`bridge/worker.go`）
   - 消息和引导 → 一个 round
   - 每个执行结果 → 各自独立的 round
   - 避免 B 的消息和 A 的执行结果混在同一个 round

5. **`adoptPending` 也合并 `pendingExecResults`**（`bridge/worker.go`）
   - 正常打断→re-enter 路径下，exec results 也会被合并到当前 round

6. **`buildIncomingUserMessage` 格式化 ExecResults**（`bridge/prompts.go`）
   - `── 执行完成 [exec-xxxxxxxx] ──` 格式，带执行 ID
   - 保留旧 `ExecutionResult` 的兼容（InternalExecute 路径）

7. **删除 `scheduleProxyReprocess` 和 `canProxyReprocess`**

8. **CLI 侧传 execution ID**（`cmd/cc-stand/action.go`、`bridge/server.go`）
   - `executeForeground` 从 start 响应取 exec_id，传给 result 回调

9. **`InternalExecute` 也走新路径**
   - 当 proxy agent 可用时，执行结果也注入为 `pendingExecResults`
   - 当 proxy agent 不可用时，fallback 到旧的 `ExecutionResult` 字段

**优势**：
- 彻底消除 adoptPending 跨 item 偷消息的可能
- 尊重 proxy 的线性模型——execution 结果作为新事件处理
- UI 也更自然——execution 回来 = 新气泡
- proxy agent 的 `--resume` 历史里已有 execute 调用记录，自然关联

## 为什么只有一个 proxy 却会 confuse？

系统只有一个 proxy，confuse 的原因不是 proxy 本身有歧义，而是 **喂给 proxy 的 prompt 数据错了**——把别的 item 的消息塞进去了。

### 过程

```
worker.pendingMsgs = [
    墨陌: "(现在不是a2a结束即时回调...",                    ← 属于 Item B
    墨陌: "@mobai 上面的告警使用a2a loopat排查"              ← 属于 Item B
]

Item A 的 execution 完成 → scheduleProxyReprocess(A)
→ ProcessRound(A) → adoptPending(A)
→ 把 worker.pendingMsgs 全量合并到 Item A.Messages

→ buildIncomingUserMessage(A) 拼出的 prompt:

    "── 订阅者自己在钉钉中回复了 ──
     墨陌MoBAi: (现在不是a2a结束即时回调...     ← Item B 的消息
     墨陌MoBAi: @mobai 上面的告警使用a2a loopat排查  ← Item B 的消息
     
     ── ExecutionSession 已完成 ──
     Issue #672300 查询结果..."                 ← Item A 的结果
```

proxy 收到的 prompt 里**既有 Item A 的 execution 结果，又有 Item B 的消息**，但它只知道自己当前处理的 item_id 是 `rdjh3ss2egeew`（Item A）。

所以 proxy 做了两件事：
1. 回复 proposal（正确，用 Item A 的 item_id）
2. 执行 loopat 排查（错误，用了 Item B 的 item_id `rdjh3uocsvhg0`）

## 设计意图与引入时间线

### adoptPending 的设计意图（6月10日）

邓鑫怀在 `9cdb96a` 引入，属于「单一对话框交互模型 + round 批次与 interrupt 引擎」。设计意图：用户打断 → re-enter 时，把聚合窗里的新消息合并进来，保证上下文完整。当时只有一个 item 在跑，全量 drain 没有问题。

### CompleteExternalExecute → scheduleProxyReprocess 的设计意图（6月24日）

邓鑫怀在 `fc6fdb5`（今天上午 11:30）引入。

**没有 scheduleProxyReprocess 之前（6月18日 `8c61bc7`）：**

```
proxy 调 execute --detach
  → BeginExternalExecute 启动后台进程
  → proxy turn yield（AsyncExec && ExecutionResult == ""）
  → 后台进程跑完 → CompleteExternalExecute 写入 ExecutionResult
  → ❌ 没人通知 proxy 结果到了
  → ExecutionResult 永远卡着，proxy 不会主动来读它
```

**加入 scheduleProxyReprocess 后：**

```
execution 完成
  → CompleteExternalExecute 写入 ExecutionResult
  → scheduleProxyReprocess 调 ProcessRound
  → proxy 重新进入 → buildIncomingUserMessage 看到 ExecutionResult
  → proxy 决定 reply / draft / ignore ✅
```

**问题出在哪：**

实现选了直接调 `ProcessRound`，绕过了 worker 的消息队列机制（`flush` → 新 round）。而 `ProcessRound` 一进去就调 `adoptPending`，把 worker 里所有 pending 消息全偷走了——包括其他 item 的消息。

### 完整引入时间线

| 时间 | 提交 | 作者 | 内容 |
|------|------|------|------|
| 6月10日 | `9cdb96a` | 邓鑫怀 | 引入 `adoptPending` 全量 drain 设计（当时只有一个 item 在跑，没问题） |
| 6月18日 | `8c61bc7` | 邓鑫怀 | 引入 `CompleteExternalExecute`，但 execution 还在跑时直接 `return nil`，不触发 reprocess |
| **6月24日** | `fc6fdb5` | 邓鑫怀 | **加入 `scheduleProxyReprocess`**，execution 完成后调 `ProcessRound` 重入 proxy ← **Bug 诞生点** |

## 相关文件

- `bridge/engine.go` — `runClaimedRound`, `CompleteExternalExecute`, `scheduleProxyReprocess`
- `bridge/worker.go` — `adoptPending`, `flush`, `endRound`
- `bridge/prompts.go` — `buildIncomingUserMessage`
- `bridge/types.go` — `InboxItem` 结构体
