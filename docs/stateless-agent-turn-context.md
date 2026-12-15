# 无状态 Agent 的每轮上下文注入

> 状态：已实现。本文约束 `runAgentTurn` 对 **每轮独立上下文** 的 agent session
> 如何重建跨轮上下文，覆盖 opt-in 契约、状态归属、预算代价与失败模式。
> 相关：`docs/session-context-cap.md`（相反方向的问题：session 太长要 rotate）；
> hermes 子进程环境边界见 `agent/hermes/env.go` 与
> `docs/user-guide/configuration.md` 的 `env_allowlist` 小节。

## 当前状态（2026-09-08）

Hermes 已迁移到 `hermes acp`，不再实现 `agentruntime.StatelessTurnSession`；同一连接多轮 prompt 和关闭后
load 都使用 native conversation。旧 one-shot provider ID 在 prompt contract 切换时失效，订阅的
消息历史和 memory 保留。共享实现、真实恢复验证与 provider 配置限制见
[共用 ACP 会话与订阅上下文](shared-acp-design.md)。

本接口与 bridge 的每轮 bootstrap 行为继续保留，供确实无状态的 adapter 显式使用。
下面 8 月的记录描述当时的 one-shot 路径，不代表当前 Hermes adapter，也不能作为 ACP 连续性证据。

## 历史背景

bridge 的 proxy session 默认是**长驻且有状态**的：`Engine.runAgentTurn` 跨轮复用
`rt.session`，agent CLI 侧用 `--resume` / `resume <thread_id>` 把每轮 user message
追加到同一条 thread。因此「冷启动上下文」（`proxySessionStartMessage`：恢复入口 +
memory snapshot + 最近 20 条消息）只在 **创建 session 那一轮** 注入一次——之后
transcript 本身就是记忆。

hermes 曾经是这个前提的反例：它被驱动的 one-shot 入口 `hermes -z <prompt>`
当时没有实现续接，`--resume` / `--continue` 会被顶层 parser 解析后在这条路径上
静默丢弃，于是：

- 每轮都是一个全新模型上下文，上一轮的对话不存在；
- 跨轮唯一存活的是 adapter 每轮前置的 system prompt；
- 更早的事实只剩两条**非确定性**回收路径：
  1. 模型自己决定去调 `cc-stand history`；
  2. 模型上一轮恰好把事实写进了 memory 文件。

2026-08-17 的 L2 回放（`bridge/hermes_model_replay_test.go` 的
`TestHermesModelReplayCrossTurnContinuity`）实测：`/api/internal/history` 调用数为
**0**，nonce 是靠模型自发写入 proxy workspace memory 才恢复的。也就是说，只要某轮
模型没维护 memory，上下文就丢——协议承诺的连续性实际依赖模型自觉。

**2026-08-19 状态更新**：hermes v0.18.2 的 `-z --resume` 实测可用（三跳链式跨进程
召回），adapter 已把每轮用 `--resume` 串成 fork 链（每轮 resume 铸新 session id，
从 usage JSON 回读续链，见 `agent/hermes/session.go` 的 `buildArgs`）。但 `StatelessTurns()`
声明**保留**：续链会静默断裂，而且三条断裂路径都不报错——

1. 失效/被删的 session id 让 hermes **静默开新会话**（不是报错）；
2. 被中断的轮次没有 usage 报告可回读，替代轮无 id 可续；
3. 失败的轮次按契约**不进链**（见下），下一轮回到上一条已完成的 session，
   失败轮里发生过的事对模型不可见。

第 3 条是刻意的：hermes 的失败 usage 也会写、也可能带 session_id，但那条 fork
未必落库，而按第 1 条它会被静默开成新会话——采用失败 id 等于把「丢一轮」升级成
「静默丢整条链」，还会被 bridge 持久化成 daemon 重启后的链条种子。因此
`agent/hermes/session.go` 的 `waitTurn` 只在本轮交付结果后推进续链目标
（回归 `TestSend_FailedTurnDoesNotAdvanceChain`）。

声明保留后，harness 每轮重建 bootstrap 成为上述三种断裂的共同兜底，代价是续链在场
时 bootstrap 与转录重复、多花 prompt 预算。只有当断链变得可检测或不可能时，才应
移除该声明。

**2026-08-26 更正**（证据与判定方法见 `docs/agent-interaction-verification.md` 顶部
2026-08-26 条目）：

- 撤销上节「`-z --resume` 实测可用（三跳链式跨进程召回）」。对本机 hermes v0.20.0 的
  源码+实测核实：oneshot 分发路径丢弃 `--resume`（`hermes_cli/main.py` `if getattr(args,
  "oneshot", None)` 只转发 prompt/model/provider/toolsets/usage_file；`run_oneshot` 五参无
  resume），`-z` **没有任何续接通道**。v0.18.2 结论降级为疑似 `session_search` 归因假阳性，
  未复测不下定论。
- 三条断裂路径合并为一条：不存在「续链在场但断裂」，续链从未接通。`StatelessTurns()`
  每轮重建的 bootstrap 因此不是兜底，而是跨轮连续性的**唯一通道**；声明语义从「保守兜底」
  更正为「字面真实」。
- 「`sessionID` 也是下一轮 `--resume` 的续链目标」更正：sessionID 用于控制台展示、
  handoff trail、rotation 记账与 `hermes --tui --resume <id>` 人工回看（那是 chat 路径，确实可续接），
  **不是** `-z` 轮次的续链目标。adapter 仍传 `--resume` argv（wiring，成本≈0，上游接线即生效）。
- `TestHermesModelReplayCrossTurnContinuity` 的 L2 门禁表述改为「测 argv wiring（adapter 传了什
  么），不测续链效力（hermes 接受了什么）」；其「hermes 是否接受 resume 目标」保留意见已由 2026-08-26 核
  实坐实为「v0.20.0 不接受」（历次回放 nonce 归因均为 `nonce_in_bootstrap=true`，与该结论一致）。
- 移除 `StatelessTurns()` 声明的前提更正为：上游接上 `-z` 续接通道**且**续接承载变得可检测（按 2026-08-26 条目的前
  缀增量/工具禁用 nonce 方法验证）。下次升级 hermes 必须按该方法重验。

## 设计

契约上移到 harness：**bridge 负责提供上下文，模型不负责记得去找。**

### opt-in 契约

`agentruntime.StatelessTurnSession`（`agent/runtime/interfaces.go`）：

```go
type StatelessTurnSession interface {
    StatelessTurns() bool
}
```

- 由 **session**（不是 agent）实现：同一个 adapter 未来可能既有 one-shot session
  又有 TUI/长驻 session。
- 缺省语义是「有状态」：没实现接口、或返回 false，harness 一律按长驻处理。
- 刻意不从别的接口推断（例如 `SystemPromptSupporter`）：每轮重注入要花 prompt
  预算，必须显式索取，不能作为别的能力声明的副作用被打开。

当前选入产品的 Hermes ACP session 不实现此接口。历史 one-shot 实现曾返回 true；确定性 stub 继续覆盖 opt-in 契约。

### harness 行为

`bridge/engine.go` `runAgentTurnOnce`：

```go
if role == "proxy" && (freshSession || sessionHasStatelessTurns(rt.session)) {
    prompt = e.proxySessionStartMessage(sub.ID, itemID, prompt)
}
```

即无状态 session 的**每一轮**都走 `proxySessionStartMessage`，拿到与冷启动同构的
typed JSON v2 `session_bootstrap` 字段：恢复入口 + memory snapshot + 最近消息（当前 prompt 里已可见
的消息会被去重过滤，见 `proxySessionStartMessage`）。

### 状态归属

- session 生命周期不变：仍然跨轮复用同一个 `rt.session`，不会退化成「每轮重启
  session」。回归测试断言 `StartSession` 只发生一次。
- 当前 ACP session ID 属于 provider 的持久对话；one-shot usage ID 的旧解释已随该路径退役。
- 消息仓库（`store.LoadMessages`）是唯一事实源，bootstrap 只读不写。

## 代价与边界

- **prompt 预算**：每轮多注入「最近 ≤20 条消息（每条 ≤800 runes）+ memory
  snapshot + 恢复入口」。对 one-shot agent 本来就要每轮重发 system prompt，这是同
  一类固定成本；对有状态 agent 则是纯浪费，所以必须 opt-in。
- **覆盖范围**：只作用于 `role == "proxy"`。execution 轮次由
  `cmd/cc-stand/action.go` 每次执行新建 session、执行完即关，没有「上一轮」可丢。
- **窗口有界**：bootstrap 是最近 N 条的滑动窗口，不是完整历史。更早的事实仍要靠
  memory 文件或 `cc-stand history` 主动查询——差别是现在「最近上下文」不再依赖模型
  自觉，而 `cc-stand history` 退回它本来的角色：**按需深挖**，不是唯一生命线。

## 失败模式

| 场景 | 行为 |
|---|---|
| session 未实现接口 | 按有状态处理，仅冷启动注入一次（原行为） |
| `StatelessTurns()` 返回 false | 同上，接口存在不等于生效 |
| 消息仓库为空 | bootstrap 段为空，本轮只有当前任务；不报错 |
| memory 文件不存在 | `MemorySnapshot` 为空；连续性不依赖它（回归测试刻意不写 memory） |
| 当前轮消息已在 prompt 中 | 从 bootstrap 历史里过滤，避免同一条消息重复出现 |

## 回归

- `bridge/stateless_turn_context_test.go`
  - `TestStatelessProxySessionRebuildsContextEveryTurn`：**不写任何 memory 文件**，
    第二轮 prompt 仍必须带上第一轮的事实，且 session 只 start 一次。
  - `TestStatefulProxySessionStillSkipsRepeatedBootstrap`：控制组，有状态 agent 第二
    轮不得重复 bootstrap。
- 当前 Hermes 的 ACP 能力测试断言不再声明无状态；真实 native 连续性由
  `TestACPModelReplay/native_history_and_cwd` 验证：不允许工具检索，第二轮和关闭/load 后必须召回随机 nonce。
- 历史 L2（已退役）：`TestHermesModelReplayCrossTurnContinuity` 曾记录 `resume_wired`、`history_api`
  与 `memory_files` 三条通道的实际使用情况，其中 resume argv wiring 是独立必过门禁
  （2026-08-19 第三轮 CR），history/memory 仅作归因诊断，用于观察模型行为是否随之变化。
  注意：每轮重建 bootstrap 会把 round 1 的消息合法地回放进 round 2 prompt，
  跨轮恢复证明的 nonce guard 因此先解析 typed JSON v2，再按 `session_bootstrap` 字段区分归因（见
  `locatePromptNonce`），bootstrap 内的 nonce 不取消证明资格，仅 turn body 内取消。
  后果（第四轮 CR 收窄、第五轮再收窄）：nonce 在 bootstrap 里时，该回放只能证明
  resume argv wiring + 唯一 invocation↔result 归属 + bootstrap 组合连续性，不能证明
  resume 转录承载了 nonce；bootstrap 通道的跨轮恢复由上方确定性回归覆盖。
  round-2 取证按 inbox item 归属捕获且 fail-closed：prompt 必须恰好一条
  （`round2PromptNonceEvidence`），round 2 窗口必须恰好一次 hermes 调用且其
  argv 携带 round 1 session id（无效 resume id 静默开新会话在本侧不可观测，
  正是本 bootstrap 兜底的失败模式）。

## 被中断轮的投递游标回退（2026-08-26，T2）

### 当前状态（2026-09-08）

Hermes 已迁移到 `hermes acp`，不再实现 `agentruntime.StatelessTurnSession`；同一连接多轮 prompt 和关闭后
load 都使用 native conversation。旧 one-shot provider ID 在 prompt contract 切换时失效，订阅的
消息历史和 memory 保留。共享实现、真实恢复验证与 provider 配置限制见
[共用 ACP 会话与订阅上下文](shared-acp-design.md)。

本接口与 bridge 的每轮 bootstrap 行为继续保留，供确实无状态的 adapter 显式使用。
下面 8 月的记录描述当时的 one-shot 路径，不代表当前 Hermes adapter，也不能作为 ACP 连续性证据。

## 历史背景与 owner

delivered 游标（`DeliveredMsgCount` 等）的原始语义是「Send 成功即视为已进入持久
session，中断重入时不重复投递」。这对有状态 agent 成立（转录还在，被中断轮已投递的输入不会丢），
但对「被杀即失忆」的 session 不成立：`-z` 没有任何续接通道（见 2026-08-26 更正），被杀轮的输入随进程消失；
若游标照常推进，替代轮会把被杀轮未答的请求标成 `new:false` 的已处理历史，并被两条 directive（turn_boundary/「不要重新处理历史消息」）压制不处理——期望的
reply 需要模型违抗 prompt，这正是 `chatter_while_proxy_running` 翻转的根因（见 `specs/epic-fixed-hermes-proxy.md` 根因记录）。

修复（`bridge/engine.go` `runClaimedRound` 中断分支）：当被杀轮的上下文对替代轮**不可达**时，跳过
`markDeliveredInputThrough` 的游标推进，让被中断轮的未答输入以 `new:true` 重投，替代轮恢复到与全新轮同形的信息量。owner 是 bridge（单 owner）：只动游标推进分支，不改任何
prompt 构造逻辑。

### 判据语义与实现细节

判据是 `agentRuntime.killedTurnContextUnreachable()`，回答的是「**被杀轮上下文对替代轮是否可达**」，不是「agent
是否无状态」：

1. **`sessionTainted`（主判据）**：被中断的 session 未实现 `agentruntime.TurnInterruptCapturer`，被作为协议兜底关闭（`claimRuntimeInterrupt` 置位）——在途上下文确定消失。即使未来某 adapter 接上了轮内续接但被杀轮转录仍不可达，主判据仍然成立（评审核实的主要风险是假阴性侧：续接修好但转录不可达时本机制不能停摆）。
2. **`lastTurnSessionStateless`（次要代理指标）**：被杀轮的 session 声明了 `StatelessTurns()`，即上下文由本机制的 bootstrap 承担，已投递未处理的输入不重投即丢。
   该字段在 `claimRuntimeInterrupt` 时记录、`beginTurn` 重置：**实现偏差留痕**——原计划直接读 `turnRuntime.session`，但中断轮的事件循环在返回 `errTurnInterrupted` 前就调 `closeRuntimeSession` 把 `rt.session` 置 nil（bridge/engine.go `case <-turnCtx.Done()` 分支），中断分支直接读只会恒得 nil；改为 claim 时刻快照。未发生 claim 的中断形状（如 `errTurnSuperseded` 控制重入）字段保持 false，沿用历史游标语义。

### 硬约束（不可协商）

只跳过游标推进，**不改** `buildIncomingUserMessageWithMission` 与 `proxySessionStartMessage` 的任何构造逻辑。原因：`DeliveredMsgCount` 同时是
prompt 增量（`bridge/turn_input.go` `msgs[item.DeliveredMsgCount:]`）与 Mission 证据闸门（`missionCurrentTurnEvidenceMessages`；消费点在 `bridge/mission_engine.go` 的 evidence 校验与 `bridge/mission_store.go` 的观察提交校验）的唯一游标——若「推进游标但另传更宽区间给 prompt」，模型引用重投消息作证据时会被 `invalid_report: evidence message ... is not part of the current Turn` / `ErrMissionStaleTurn` 拒收，形成「模型没错但 bridge 拒收」的隐性故障。
`markDeliveredInputThrough` 的 revision fence（`i.UserInterrupted || CurrentRevision() <= startRevision`）是防丢输入守卫，跳过整个调用 = 让守卫恒走 reject 分支，不破坏任何不变量；与 `ResetDeliveryCursors`（owner 主动重跑路径）互不污染：本机制只影响 `errTurnInterrupted && !errNotDelivered && activeDeliveryOK` 分支。
只回退到**本 Round 内**被杀 turn 的投递区间（游标停在上一轮完成值），不动跨 Round 历史，防止模型重答更早已提交轮次的消息。

### 失败模式与取舍

| 场景 | 行为 |
|---|---|
| 有状态且未 taint 的 agent 被中断 | 游标照常推进（控制组，保护既有语义；重复上下文比丢输入风险高） |
| 被杀轮已提交过引用重投消息的 Mission 观察 | 回退本身不产生重复（证据窗口是 AllMessages 后缀切片，结构上无重复）；同 intent 重提由观察层 intent 去重吸收为 replay（既有防线，`Store.observeMission`） |
| prompt 预算 | 每次中断重投该 Round 已投递消息，上界 = 该 Round 的消息数 |
| bootstrap 重复 | `proxySessionStartMessage` 的去重过滤器按当前 prompt 可见消息过滤，重投消息不会再出现在 recent_messages |
| 未发生 claim 的中断（如控制重入） | `lastTurnSessionStateless` 保持 false，游标语义不变 |
| 续场标志 | 不引入跨轮持久化新字段；续场信息只来自「原请求重新是 `new:true`」这一事实（C1 标注是备用杠杆，见 epic T4） |

### L1 清单（`bridge/interrupted_redelivery_test.go`，均确定性）

- `TestInterruptedStatelessRedeliversKilledTurnInputAsNew`：无状态/被 taint 的 session 被中断 → 替代轮 prompt 里原请求以 `new:true` 重新出现。
- `TestInterruptedStatefulKeepsDeliveredCursor`：有状态且未 taint → 不回退游标（控制组）。
- `TestInterruptedCursorMatchesMissionEvidenceWindow`：重入轮 prompt 的 `new:true` 集合 == 证据窗口集合（钉死硬约束）。
- `TestInterruptedMissionEvidenceWindowHasNoDuplicatesAfterRollback`：回退后证据窗口每条消息恰好一次 + 同 intent 观察重提被吸收为 replay。
- `TestInterruptedBootstrapExcludesRedeliveredMessages`：bootstrap 不含被重投的消息（钉住去重过滤器）。
