# Proxy / Execution Session Context Cap

历史 session summary 清洗覆盖 normal `-r`、DirectSend `-d`、execution `-exec` 和 progress `-progress`
bridge-owned ID。迁移先写入不含原文的 SHA-256/长度/版本审计承诺；承诺文件完成后不可读，成功后才
ClearSession 并原子重写，失败保持 session 与 summary 原样。精确 metadata heading 才会被移除，普通
短词、括号正文和非数字 revision 值保持不变。

> 状态：已实现。本文约束 `runAgentTurn` 在 Send 之前对 agent session 做的
> context-usage 自动 rotate 策略，覆盖前提、阈值、状态转移与失败模式。

## 背景

cc-stand 的 proxy / execution agent 在同一订阅内是**长驻**的：`Engine.runAgentTurn`
会跨轮次复用 `rt.session`，通过 `codex exec resume <thread_id>`（或 Claude Code
`--resume`）把每一轮 user message 追加到同一条 thread 上。这个假设对小群或
低频订阅工作得很好——OpenAI / Anthropic 后端会自然做 KV cache reuse，thread 的
prefix 命中率越高越省 token。

但对**高频 / 长群**订阅（例如 `Deep Thinking` 这样的大群，`translate_private` 模式
下每条消息都要触发 proxy），一个 session 的 thread 会**单调增长**：

- 每轮 user message：拼装最新 batch 的钉钉消息（`buildIncomingUserMessage`）；
- 每轮 agent 输出：reasoning + tool call + tool result；
- 上游 API 侧：为了续 thread，把**所有历史 turn** 塞进下一轮 request。

线上观察到的真实事件（2026-07-01 起 3 天，Deep Thinking 订阅）：

| 指标 | 值 |
|---|---|
| model_context_window | 124,518 |
| 累计已完成 turn 数 | 50 |
| 累计 total tokens | 1,756,696 |
| 最后一轮 input tokens | 144,053 |
| 最后一轮 input / window | **115.7 %** |
| upstream 报错样本 | `<400> InternalError.Algo.InvalidParameter: When using \`tool_choice\`, \`tools\` must be set.` × 9 |
| upstream 报错样本 | `codex_core::shell_snapshot: Snapshot command exited with status exit status: 2` × 8 |

一旦 input 越过 window，下一轮 payload 会被 codex CLI 内部裁掉一部分工具定义
（保留 `tool_choice` 但把 `tools` 拿掉），upstream 直接拒收。整个订阅**永久停摆**，
只有人手动点 "new-session" 才能恢复。

## 目标

在 `runAgentTurn` 起下一轮前**主动预判**当前 session 是否已经临近 context
window，如果是就 rotate：Close 当前 session、清掉持久化的 session id，让紧跟的
nil-session 分支拉起一个全新 thread。

不改上游 API 请求、不引入配置项、不影响自带原生压缩的 agent（例如 Claude Code
CLI 在 `--resume` 模式下会自动触发内部 `/compact`，emit `type:"result"
subtype:"compact"|"compaction"` 事件；见 [cc-connect issue #481][cc481]）——
我们把 rotate scope 限死在**没有原生压缩**的 agent（判据是 agent 是否实现
`agentruntime.ContextCompressor` 且返回非空 `CompressCommand`）。同时把上游对 Claude
Code 压缩事件的识别也 port 了下来，`claudeSession.handleResult` 检测到 compaction
子类型后发出 `EventResult{Done:false}`，`bridge.runAgentTurn` 相应地在
`!evt.Done` 时 `continue` 而不是提前返回，保证 Claude Code 长会话不会被
mid-turn 压缩事件截断。

[cc481]: https://github.com/chenhg5/cc-connect/issues/481

## 触发条件

```
每次 runAgentTurn 起下一轮前调用 helper：

// (1) 基本资格检查
若 runtime.session_rotate.enabled == false → return
若 rt.session == nil / 已死          → return
若 rt.agent 未实现 SessionRotatable
   或 RotateOnContextPressure() != true → return
若 session 不实现 ContextUsageReporter → return
若 ContextWindow <= 0 或 InputTokens <= 0 → return

// (2) 硬 pre-gate：70% 之前一律不看 agent 建议、不写日志
若 InputTokens < ContextWindow * 70 / 100 → return

// (3) 到点了才问 agent，且 harness 保留硬底 70
threshold = 70
若 agent.RotateThresholdPct() > 70 → threshold = agent 值
若 InputTokens < ContextWindow * threshold / 100 → return

// (4) rotate
rt.session.Close(); rt.session = nil
store.ClearSession(sKey)
broadcast "session_rotated"
```

阈值机制是**两段式**的:

- **Pre-gate = 70 %**（`proxySessionRotateMinPct`，`bridge/engine.go`）:
  这个百分比之前 harness 一律 return，不问 agent、不写日志、不产生事件。
  目的是保护 upstream KV cache 前缀——低负载时 rotate 会白白丢掉可复用的
  cache 命中，upstream token 反而变贵。同时这也是"harness 硬底":agent 建议
  比 70 更激进(比如 65)都会被 clamp 到 70，harness 严禁在 70 % 前 rotate 任何人。
- **Agent 建议**：过了 70 % 之后才问 `SessionRotatable.RotateThresholdPct()`。
  agent 建议 > 70 时用 agent 的（codex 声明 `75`，基于 Deep Thinking 长群
  实测：50 turns 后 input≈115 % window 全部撞 `InvalidParameter`；25 % 余量
  覆盖 tracking 滞后 ≈10–15 pp + 本轮新 prompt + agent 生成）；agent 建议
  <= 70 或未提供（返 0 / 负值）时立即 rotate。

事件负载与 slog 里都带 `threshold_source: "agent"|"harness_default"` 字段，
便于运维判断这一次 rotate 用了哪一级。

### 为什么用显式 SessionRotatable 接口而不是从别的信号推导

多个 agent 都在 session 层实现了 `agentruntime.ContextUsageReporter`——不止 codex。
早期的实现曾经用 `agentruntime.ContextCompressor.CompressCommand()` 是否为空来判定
"该不该 rotate"（非空 → 有原生压缩 → 不 rotate）。这个 signal **在此刻语义
上恰好对齐**，但把 harness 侧的 rotate 决策委托给了 agent 侧一个为别的用途
设计的字段：

- CompressCommand 的原始契约是"要不要给这个 agent 转发 `/compact` 类 slash
  命令"，服务于 已删除的旧 chat Engine，不是为外部 rotate 设计的。
- 如果哪一天 upstream 修复了 codex 在 `exec/resume` 模式下的 `/compact` 支持
  （[cc-connect issue #378][cc378]），codex agent 会把 `CompressCommand()`
  从 `""` 改成 `/compact`——bridge 会**顺带**关掉 rotate，即使 harness 侧还
  没实现"送 `/compact` 到 codex session"这条路径，形成两头都没兜底的空档。

所以现在把 rotate 生效判据抽成一个**为 harness rotate 专门设计**的 opt-in
接口 `agentruntime.SessionRotatable`。契约方向反过来了：**agent 主动声明自己接受
harness 外部 rotate，bridge 才动它**。默认不实现该接口 → 不 rotate；实现
了但返回 false → 也不 rotate。

[cc378]: https://github.com/chenhg5/cc-connect/issues/378

当前 agent 矩阵：

| Agent | 实现 `SessionRotatable` | `RotateOnContextPressure()` | rotate 生效 |
|---|---|---|---|
| codex (`session.go` + `appserver_session.go`) | ✅ | `true` | ✅ |
| claudecode | ❌ | — | ❌ (走 `/compact` mid-turn 事件流) |
| qoder / opencode / iflow | ❌ | — | ❌ (agent CLI 自管) |
| hermes | ❌ | — | ❌ (`--resume` 续链跨轮累积，已知风险接受，见下) |
| copilot / gemini / antigravity / cursor / kimi | ❌ | — | ❌ 默认安全 |

**hermes 目前不实现 `SessionRotatable`——但这是显式的风险接受，不再是"死代码"论证**。

历史背景：2026-08 早期版本的 `hermes -z` one-shot 入口不支持会话续接，`--resume` /
`--continue` 被顶层 parser 收下后在该路径静默丢弃，实测连续 6 轮 prefix 恒为
23,943 tokens 不增长、`hermes sessions list` 里是 6 条独立会话、禁用工具后追问上一轮
nonce 得到 `NOT-IN-CONTEXT`。当时结论是「上下文不跨轮累积，rotate 无对象可转，实现
`SessionRotatable` 只会得到死代码」。

**2026-08-19 这个前提已被推翻**：v0.18.2 实测 `-z --resume` 确实携带上一轮转录
（三跳链式独立进程回忆验证），adapter 现在每轮从 usage JSON 回读 session_id 并在下一轮
追加 `--resume`（`agent/hermes/session.go` buildArgs）。fork 语义下每轮铸新 id，但
**上一轮的转录会随 fork 进入本轮上下文——扩展规则条件 (1)「session 会跨轮次累积上下文」
现在对 hermes 为真**。也就是说本改动引入了一个以前不可能发生的新失败模式：长 execution
会话持续续链时上下文线性增长，而 hermes 撞 context window 时没有 rotation 路径。

> **2026-08-27 更正（本节现行口径，与上方两段冲突时以本框为准）**：
> ① 08-19 的前提本身已在 2026-08-26 被双重证伪——v0.20.0 的 `-z` oneshot 分发路径对
> `--resume` 静默丢弃（源码坐标 + 带/不带 `--resume` prefix 恒等的实测，见
> `docs/agent-interaction-verification.md` 2026-08-26 条目），**续链在任何角色下都从未接通**，
> 「长会话沿 resume 链线性增长」失败模式在当前部署版本不存在；跨轮连续性 100% 由每轮重建的
> `StatelessTurns()` bootstrap 承担。② hermes 的 proxy 封禁已于 2026-08-27 解除
> （`specs/epic-fixed-hermes-proxy.md` P2 门禁：`correction_while_proxy_running` +
> `simple_ack_while_proxy_running` 各干净 3/3 + codex 基线），但 hermes proxy 轮同样是每轮 `-z`
> 全新上下文，**不因解禁重新引入跨轮累积**。③ 因此「不实现 rotate」的风险接受现在仅建立在：
> 执行会话短寿命（原 (b)）、bootstrap 安全兜底（原 (c)）、以及「无续接 ⇒ 无累积」三点上；
> 退出条件不变（出现任一角色撞 context window 的实测证据即实现）。上游若将来接通 `-z` 续接
> （且按 `specs/epic-fixed-hermes-proxy.md` 附录 B 测法证实承载），必须重评本节并优先考虑实现
> `SessionRotatable`。

**为什么仍不实现 rotate（风险接受；原论证的历史形态，现行口径见上方更正框）**：(a) 续链只对 `execution` 角色生效——`subscription_proxy`
仍被配置层封禁（`dingconfig/proxy_role.go`；2026-08-19 解禁 L2 未达 3/3），长寿命的
proxy 会话被挡在门外；(b) execution 会话普遍短寿命、任务粒度收敛，实践中尚未观察到
context-window 命中；(c) hermes 声明 `StatelessTurns()=true`，harness 每轮重建 durable
bootstrap，续链静默断裂（失效 id、killed 轮无 usage）时不退化成普通聊天，本身是安全兜底。
**退出条件**：一旦出现 execution 会话撞 context window 的实测证据，就实现
`SessionRotatable`——由于 `StatelessTurns()=true` 已负责每轮 bootstrap，hermes 的 rotate
可以简单地"丢弃当前 resume id、开新 fork 链"，代价低；届时同步更新本行与本节。

注意别被表面现象骗过：hermes 有读历史 session transcript 的工具，所以**不禁用工具时
它常常能"回忆"出上一轮内容**。判定续接是否真的工作，必须看上报 prefix 是否随轮次增长，
或在禁用工具的前提下追问一个模型无法推断的 nonce。

`runtime.session_rotate.enabled` 是三条 session 轮转路径的统一总开关。显式配置为
`false` 时，上下文压力检查、JSONL 大小检查和 API body-size fallback 都不轮转。
这适用于已经确认当前 Codex CLI 会在 `exec/resume` thread 内自动产生
`context_compacted` 事件、希望完全依赖原生压缩维持同一 thread 的实例。

**扩展规则**：新增 agent 时，如果 (1) session 会跨轮次累积上下文、且 (2) 没
有可靠的原生压缩机制、且 (3) 需要 bridge 兜底 → 显式实现 `SessionRotatable`
并返回 `true`；否则不实现（默认安全，不被 rotate）。

**为什么用 `InputTokens` 而不是 `UsedTokens` / `TotalTokens`？**

`InputTokens` 直接对应 “下一轮 upstream request 里 prefix + history 的规模”。
`TotalTokens` 是 input + output + reasoning 累计，虽然更大，但下一轮的 input 大
致就是上一轮的 total，用哪个都会在稳定态趋同；选 `InputTokens` 是因为它就是
上一轮实际送到 upstream 的 payload 大小，最贴近 “会不会撞破 window” 的判断。

**为什么 75 %？**

- 观察到失败点约在 115 % window，说明 codex 上报的 InputTokens 追不上真实
  payload 至少 10–15 pct。留 25 % 余量吸收 (a) 追踪滞后 (b) 当轮新增 user
  prompt (c) 当轮 agent 输出中会被 append 到 thread 的 reasoning。
- 阈值过低会引起频繁 rotate，浪费 KV cache（每 rotate 一次，下一轮从 0 冷起）；
  阈值过高会漏预警，回到线上原状。75 % 是一个折中；未来若线上分布不同，再改。

## 状态转移

```
rt.session (alive, reports usage)
        │
        │ maybeRotateForContextLoad
        │
        ├── usage 未上报 / ContextWindow == 0  → no-op
        ├── usage.InputTokens < threshold      → no-op
        │
        └── usage.InputTokens >= threshold
                │
                ├── 写 session-handoff.md          ← 记录旧 session ID / agent / 原因
                ├── rt.session.Close()             ← 停掉底层进程
                ├── rt.session = nil               ← 触发下面 StartSession
                ├── e.store.ClearSession(sKey)     ← 事务写盘；失败则本轮显式失败
                │                                     thread_id，会开新 thread
                └── e.emit("session_rotated", …)   ← UI / SSE 侧知晓
```

随后同一次 `runAgentTurn` 会进入 fresh-session 分支。旧 thread ID 会写入
`memory/session-handoff.md` 作为只读审计和恢复标识，但旧 thread 不作为权威交接来源，也不能
与新 Proxy 并行运行：
上一轮成功结束时已经把 canonical action、实际回复和最终状态写入
`memory/session-summary.md`，新 session 按 adapter 项目记忆规则恢复 cwd，再显式读取订阅
`AGENTS.md`、`todo.md`、summary、最新 `session-handoff.md` 和近期 daily memory；fresh
首轮还带一份 user-level bounded snapshot 兜住读取工具失败，再接收最近 20 条渠道聊天与本轮新增
任务。因为 context-pressure 检查发生在新一轮 Send 之前，本轮消息尚未进入旧 thread，
不存在“关闭时丢掉半轮输入”的窗口。

session summary 只记录消息摘要、动作事实和终态，不记录内部 item ID 或 revision。fresh restart、
人工 reset 和 context-pressure rotate 在把旧 summary 注入模型前，还会清洗 pre-MR 1 的
`(item: ...)` 标题及 `item_id/current_revision/revision` 元数据行，避免历史格式重新泄露内部 Turn 键。
清洗不是全局字符串替换：只识别 bridge 写出的精确时间标题、严格的生成式 item ID，以及该块内匹配
identity 的 item_id 或纯数字 revision 行。普通正文（包括 `(item: 的)`、`revision: API-v2`、短字符和
常用词）保持原样。

检查范围同时包含 bridge state 目录和配置给 Agent 的实际 cwd。任何 `agentruntime.CreateAgent`、
`StartSession`、resume、reset 或 rotate 前，若模型可读文件仍含旧 metadata，bridge 先清除持久 session
identity，再用同目录临时文件原子替换 summary；原文不在 Agent 可读目录保留副本。崩溃最多留下待
下次重试的旧文件，不会留下已经摄取旧 ID 且仍可 resume 的 session。

进入 helper 时 `rt.mu` 已被 `runAgentTurn` 持有。清理持久化 session id 时还通过
`e.mu` 校验 runtime 指针并与 reset/rotation 排序，旧 runtime 的迟到事件不能覆盖新
session；持久化错误不会被吞掉，Store 会回滚内存态。每个 runtime key 的生命周期锁只
串行化 session 创建/替换窗口。

## 不变量

- **不允许 rotate 一个 nil 或 dead 的 session**：`Close()` 已在 stub / codex
  两个实现里都做了幂等（`sync.Once` / `atomic.CompareAndSwap`），但 rotate 逻辑
  仍显式先检查 `Alive()`，避免把 Close 的错误处理提升到 helper 层。
- **rotate 不能把 stored session id 留下**：否则下次 StartSession 会拿它做
  `--resume`，直接续到那条已经撑爆的 thread 上，rotate 等于没做。所以
  `ClearSession(sKey)` 是硬要求，测试里显式断言。
- **rotate 必须把旧 session ID 交给新 session**：清理 metadata 前先写入
  `memory/session-handoff.md`；fresh session 通过 bounded snapshot 获得该标识、切换原因和已完成
  的 canonical 状态。handoff 写盘失败时本轮显式失败，不能静默丢失交接后继续换 session。
- **未 opt-in `SessionRotatable` 的 agent 保持原语义**：Claude Code / qoder /
  opencode / iflow 都不实现该接口，即使它们的 session 同时实现了
  `ContextUsageReporter`，rotate helper 依然 no-op。Claude Code 的 mid-turn
  压缩事件（`type:"result" subtype:"compact"|"compaction"`）在
  `claudeSession.handleResult` 里用 `isCompactionResult` 识别并发出
  `EventResult{Done:false}`；`bridge.runAgentTurn` 相应在 `!evt.Done` 时
  `continue`，不把 checkpoint 当轮次结束——这条链路是 port 自 cc-connect
  [issue #481][cc481] 的修复，让 cc-stand 侧长会话也能靠 CLI 内部压缩自愈。
- **显式关闭 rotation 时不碰任何 session**：`runtime.session_rotate.enabled=false`
  优先于 agent opt-in 和上下文使用率。即使 Codex 上报已越过 75%，bridge 也保留
  当前 thread，由 Codex 自身的自动 compaction 负责收缩上下文。
- **不认识 ContextUsage 的 agent 保持原语义**：session 上没有
  `GetContextUsage`，helper 无判据，静默 no-op。

## 失败模式

| 失败 | 表现 | 处理 |
|---|---|---|
| session.Close 返回 err | rotate 已经把 rt.session=nil，session 进程可能仍在跑一小段 | Close 忽略 err：下一次 StartSession 会启动新进程，旧进程被 orphaned 后自然退出。runtimes map 里没有旧 session 引用，不会重复干扰。 |
| ClearSession 返回 err | 下一次 StartSession 可能仍拿到旧 sid 做 resume | 忽略 err 并落 slog 已经足够——最坏情况下，下一轮 resume 到旧 thread，会立刻再次撞阈值触发 rotate；实际线上没观察到过 ClearSession 失败。 |
| broadcast panic / 阻塞 | rotate 完成但 event 没发出 | `emit` 已在旧路径里保护 nil broadcast，broadcast 阻塞是 broadcast 实现的问题，rotate 不兜底。 |
| rotate 后 StartSession 又失败 | 走 `errNotDelivered` 兜底，本轮不推进游标，用户点重跑 | 与 rotate 前的失败路径一致，没有额外分支。 |

## 变更点索引

- `bridge/engine.go`：
    - `proxySessionRotateThresholdPct` 常量、
      `maybeRotateForContextLoad` 方法、`runAgentTurn` 调用点。
    - `runAgentTurn` EventResult 分支加 `!evt.Done` 短路，保证 mid-turn
      checkpoint 事件（Claude Code 压缩事件）不当轮次结束。
- `agent/claudecode/session.go`：port cc-connect [#481][cc481]，
  `isCompactionResult` / `resultSubtype` 两个 helper +
  `handleResult` 把 `Done` 设成 `!isCompaction`。
- `agent/runtime/interfaces.go`：`SessionRotatable` 接口两个方法——
  `RotateOnContextPressure() bool` (是否 opt-in)
  + `RotateThresholdPct() int` (agent 建议的触发百分比,返回 0 让 harness 用默认)。
- `agent/codex/codex.go`：`Agent` 显式实现 `RotateOnContextPressure() bool { return true }`
  与 `RotateThresholdPct() int { return 75 }`，与 `CompressCommand()` 并列
  而不是从后者推导。
- `bridge/engine_session_rotate_test.go`：`ctxUsageSession` fixture 与三个
  假 agent (`rotatableAgent{thresholdPct}` / `nonRotatableAgent` /
  `optedOutAgent`)，九条单测覆盖：
    1. 阈值以下不 rotate（opt-in agent + 低负载）
    2. 阈值以上 rotate 并广播 `session_rotated`（opt-in agent + 高负载）
    3. **未 opt-in `SessionRotatable` 的 agent 即使 session 上报也不 rotate**
       （防回退：Claude Code / qoder / etc. 都靠这一点保命）
    4. **实现接口但 `RotateOnContextPressure()` 返回 false 的 agent 也不 rotate**
       （防"存在即 opt-in"的推导错误）
    5. session 不实现 `ContextUsageReporter` 时 no-op（缺判据不做假设）
    6. `ContextWindow == 0` 时 no-op（防 divide-by-zero / 冷启动误触发）
    7. **Agent 建议 threshold=90 时不 rotate 85%** — RotateThresholdPct 生效
       优先于 harness 默认
    8. **Agent 返回 threshold=0 时 fall back 到 harness 兜底 70%**，事件
       payload 里 `threshold_source == "harness_default"`
    9. **Pre-gate 硬底 (`TestMaybeRotateForContextLoad_PreGateBlocksLowLoad`)**:
       agent 建议 65（比 70 更激进）+ session 也在 65% → 仍不 rotate,
       harness 硬底 clamp 到 70,保证 upstream KV cache 前缀不被过早丢弃
    10. **配置显式关闭时不 rotate**：高上下文使用率下 session 和持久化 thread id
        都保持不变，也不广播 `session_rotated`
- `bridge/engine_round_test.go`：`stubBehavior.midTurnCheckpoint` 字段 +
  `TestRoundContinuesPastMidTurnResultCheckpoint`，端到端验证
  `Done=false` 的 EventResult 不会提前结束轮次。
- `agent/claudecode/session_compaction_test.go`：
  `TestHandleResultCompactionSubtypeIsNotTerminal`（`compact` / `compaction`
  两种子类型 subtest）、`TestHandleResultNonCompactionSubtypeIsTerminal`
  （防负样本）、`TestIsCompactionResult`（helper table test）。

## 未来工作

- Web / TUI 侧接入 `session_rotated` 事件，在时间线里插一条
  "上下文已重置" 的分隔，避免用户困惑为什么 agent 忽然忘了先前内容。
- 让 `proxySessionRotateThresholdPct` 变成订阅级 / agent 级配置，允许长程
  推理型 subscription 用更高阈值。目前的 75 % 硬编码是 MVP。

## Summary 审计与 Proxy workspace 隔离

旧 session summary 清洗前只写不含原文的 hash/长度/版本承诺，归档失败则原 summary 和持久 session
均不改变；承诺完成后不可读。因为 Proxy 是 tool-capable，同 UID 的 `0600` 和“兄弟 cwd”都不是安全
边界，MR 1 不再归档模型不可见原文。配置加载和 runtime 构造两处 canonicalize realpath，拒绝
`proxy.work_dir` 与 audit 的祖先、相同或后代关系；解析失败 fail closed，symlink 不能绕过 Agent
factory 前栅栏。归档路径/hash 不得写入 Prompt 或 replay evidence。
