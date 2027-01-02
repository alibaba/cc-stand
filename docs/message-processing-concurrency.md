# 消息处理与并发架构

## 按 CC 独立聚合与本人引导

对话进度按 CC 分开显示。语义匹配展示已用时间，聚合展示剩余时间。worker 在设置滚动计时器时同步记录截止时间，按会话查询 CC 时只返回仍在计时的触发通道（`aggregate_until_ms`，按 CC ID 索引的 Unix 毫秒）。下一条命中重新计时。等待其他轮次、表情或写入重试时不推算聚合时长。此快照仅供显示，前端倒计时结束不触发派发，也不改变计时或恢复策略。

处理键为对话和通道的组合。纯规则叠加 CC 仍按单条消息独立开轮，接管通道仍由原有 worker 汇集消息。仅启用语义匹配的叠加 CC 在自己通道聚合命中输入，包括直接规则命中。模型耗时计入窗口。背景是只读材料，无关输入不进入该 CC、不推进 revision、不打断执行。

再次命中时只对同一绑定的自动消息轮次追加输入，按适配器能力选择 steer 或安全重入。等待补充按原通道查找，不能借用默认对话的等待轮次。显式点名和独立结果回投不接受额外通道的自动消息插入。本人操作「调整方向」按目标和版本单独核验，适用于不同来源的在办任务，接力轮次除外。最终计划不可改写，审批和工具回执的先后顺序仍由原状态机保证。

哪些轮次不并入新输入由 `blocksAutomaticInput` 统一判断：接力轮次、点名交办，以及没有经过匹配的叠加 CC 轮次。

### Stand 接力

接力到达时在目标处理键上排独立轮次。即使目标是接管 CC，收到的普通 IM 也不会并入接力轮、打断接力或领养到它的 Action Plan。同一通道上的语义命中和点名交办同样另开轮次，接力轮次也不作为可引导的在办任务提供给控制台。新输入另开轮按原队列执行。原地 steer、等待中的 `reply --continue` 与到点自唤醒的语义相互独立。执行结果和进度轮必须保留原 CC 和内部回传限制，但不重复认领原内部消息。详见[接力设计](stand-continuation-design.md)。

### 2026-08-05：stale Turn 控制信号收敛（L2）

隐式 `reply/act` 的 revision/plan CAS 失败仍严格拒绝旧动作，且不创建 ActionPlan、ActionAttempt 或
任何 DWS 副作用。内部 API 先在精确 `item + capability + turn epoch` 上发布 stale fence；CLI 对该
结果统一静默非零退出，不输出 `sent` 或可供模型解释的 `stale_turn` 文本。adapter 产生 ToolResult
后，bridge 只在上述 fence 仍匹配时把它持久化为
`control=turn_superseded, tool_status=superseded`，清除普通失败字段，再取消旧 Turn 并按最新 delta
重入同一 Round。

该 control 不进入工具失败恢复、前端普通事件流或失败统计，但 Store/API 保留结构化调试事实。
控制记录与 `superseded_control_reentry_count` 在同一 Store mutation 中持久化；初次尝试后独立允许
3 次重入，第 4 个连续 control 让 Round 进入用户可见 `failed`。成功 Turn 或显式重跑清零该计数。
权限、revision CAS、ActionAttempt claim、unknown fence、幂等键和重复发送防护均不改变。

### Turn send/interrupt 线性化（L3）

`turnMu` 只保护 turn 所有权、epoch、session、cancel 和 send-start 标记，不跨阻塞的
`StartSession`、`Send`、`Steer` 或 `Interrupt`。人工 interrupt 先在 Store mutation 内重检终态并
持久化 `UserInterrupted`；只有 marker commit 成功才认领 runtime cancel。协议控制在锁内捕获旧
`item+epoch+session`：Codex 进一步捕获精确 `threadId+turnId`，迟到调用不能查询 current turn 后误伤
下一轮；不支持 expected turn 的 adapter 关闭捕获的旧 session。发送前再次检查 marker，迟到事件不得
提交 ActionPlan 或触发 DWS。deferred stale 的 marker/epoch 检查与自动 cancel claim 在同一
`turnMu` 临界区完成，普通 steer/re-entry 延后到真实 tool_result 落盘，且同一 Round 只重入一次。

消息、人工引导和 stale fence 触发的预期 interrupt 不占用 provider 异常预算。只有 provider 自己返回
interrupted/aborted/cancelled 终态时才累计连续异常；初次尝试后最多重试 3 次，第 4 次仍异常则让
Round 可见失败。合法消息/人工引导不设这个上限；stale fence 只累计上述独立、持久化的 superseded
control 计数。预期重入只把旧 turn 已看到的消息/引导端点标为 delivered，新追加输入仍留在游标之后
供下一 turn 投递；provider 异常本身不推进这些游标。三类重入互不消耗对方预算。

### 2026-12-19：处理键与事件入口（L1，待 L3）

轮次的入口和排队键见 [事件收件箱、派发器与处理键](event-pipeline-design.md)。对本文的影响只有键的含义：

- 本文里「订阅 Mailbox」「每个订阅一个 worker」的「订阅」指**处理键**：范围键（对话的 id，或一个 Stand 对话的
  范围）加可选的通道。范围自己的通道上处理键就是对话的 id，本文其余内容逐字成立；叠加 CC 各有一条通道，
  和对话自己的轮次并行。同一处理键上仍然只有一个活跃 Proxy turn。
- `CC_STAND_PROXY_SUBSCRIPTION_ID` 的值是处理键。Turn Context resolver 用它找到发起调用的那条通道的
  `activeProxy`，再按那个轮次找会话核对 capability；不扫描同一对话上的其他通道。
- 新轮次由派发器的处理方开出，事件源不直接调用 worker。消息在 pending 上下文里时，事件收件箱里有一行
  `held` 的事件，进程退出后下次启动会重新放回 worker。
- revision CAS、capability 栅栏、Action Plan 关口、人工操作优先均未改动。

## 状态

本文统一描述 cc-stand 消息摄取、订阅内编排、Proxy 与 Execution session、回复投递、并发控制
和异常恢复。所有正常订阅已统一为 Turn Context、单订阅单活跃 Proxy turn、message-addressed
定向动作、内部 revision CAS 和 Action Plan 投递状态；append-only event log、
episode hard cap 和自动 unknown 对账仍是后续演进项，不能把目标态描述成当前保证。

相关设计：

- `poll-cursor-design.md`：消息摄取、游标和历史补偿。
- `proxy-workspace-design.md`：Proxy session 与订阅工作目录。
- `execution-workspace-sessions.md`：Execution session 的全局复用模型。
- `execution-progress-design.md`：后台任务回执、状态核对和后续结构化 milestone 边界。
- `response-plan-design.md`：统一 Turn Context、TurnCommit 和 Action Plan 恢复。
- `send-policy-design.md`：回复草稿、审批和发送策略。
- `architecture-heavy-daemon.md`：daemon 单写者与未来事件日志。

## 统一 Turn Context 的当前并发模型

1. 每个正常 user/group 订阅只有一个 worker-owned `activeProxy`，并同时记录该 Agent turn 已看到的
   `activeRevision`。`CC_STAND_PROXY_SUBSCRIPTION_ID` 只能解析这一对内部键；Execution、无活动
   Proxy 和 control-only 一律拒绝。
2. Proxy 只提交 `continue|complete|ignore` 的 `TurnCommit`。带 actions 的 outcome 写 ActionPlan，
   ignore 写 Decision。三者在 worker lock 下先领养 pending message/instruction/reaction，再检查
   `UserInterrupted`、终态、已提交计划与 revision CAS。
3. 普通 reply 与某条消息解耦。user 发送到当前订阅；group 必须发送到稳定 `Source.Target`。
   quote、reaction、mention sender 和 message-sender todo 才通过 message ID 寻址。
4. 正常 stale 不返回完整快照：CAS 失败零副作用，内部 stale 结果被精确 Turn fence 收敛为
   `turn_superseded` control；bridge interrupt 当前 Agent turn，worker 把最新 delta 重新送进同一
   Round。显式诊断接口可以返回详细 revision，但不能与正常模型重试路径混用。
5. Action Plan 或 approval draft 的持久化提交是 Round 关闭线性化点。此后到达的人类消息进入下一
   Round。迟到模型结果不能覆盖人工 interrupt/ignore/approve/reject 或已存在计划。
6. auto/always 的 user/group continuation 在 action 全部 sent 后保持 waiting `processing`，释放活动
   Agent turn但保留同一 Round。两类订阅都只由下一条合法 trigger 恢复；未满足 trigger scope/keyword
   的消息只保留在 pending context，不启动安静窗、不推进 Round revision。daemon 重启不重发。
   sending/unknown 必须先对账，failed 必须先显式处理；三者都不能被 replacement 越过。
7. execution 在 Turn Context 内启动时使用 bridge 注入的 revision fence。若 Round 已提交计划或 pending
   输入先到，则启动零副作用失败并中断旧 turn。已启动 execution 与确认 reply 并存时，origin 保持
   processing；结果完成后 origin superseded，并以确定 ID 新建结果 Round 交给 Proxy 决策。
8. startup 只恢复当前 ActionPlan/ActionAttempts；`sending/unknown` 只恢复为人工对账状态，不能自动重放。
9. 人工 interrupt 从 durable 标记写入起优先。claimed Round 在激活 Proxy 前原子检查
   `UserInterrupted`，不得自行清除；只有显式 reprocess 清除标记并重置投递游标。

群聊仍保留 conversation episode 聚合和“补充/修正/独立问题”的模型语义，但它只依赖 Round 的
完整消息快照与 delta，不依赖消息级决策挂靠或 Agent 可见 revision。

## 背景

当前系统已经有 Proxy session、Execution session、InboxItem、批处理窗口和发送策略，
但消息、一次决策、一次模型调用和一个可复用 session 的边界还不够清晰。新消息在旧 turn
未退出时到达，可能触发同一底层 session 的第二次 resume；Execution result、人工指令和
普通群消息也可能沿不同路径并发改变同一个 InboxItem。

这会产生三类问题：

1. 同一 session 被并发调用，模型上下文和底层进程状态不再可靠。
2. 旧 turn 基于过期上下文生成回复，新 turn 又针对同一批消息再次回复。
3. Agent、人工操作、Execution callback 和发送流程竞争写状态，晚到结果可能覆盖已完成决策。

本设计不通过增加更多 agent 层级解决问题，而是明确状态归属、session 单飞和事件顺序。

## 设计目标

- 同一个 Proxy 或 Execution session 任意时刻最多只有一个活跃 turn/run。
- 同一订阅内的消息和操作按确定顺序处理，不同订阅可并行。
- 连续消息尽量进入同一业务上下文，但不能以并发 resume 同一 session 为代价。
- 群聊 Round 表示一次连续 conversation episode，不按发送者切断；后来者可以补充、纠正或反驳
  先前消息。
- 每条入站消息保留不可变身份。普通回复使用订阅目标；只有 quote、reaction、mention 和
  message-sender todo 等定向动作通过 message ID 显式引用目标，不能从 Round 首条或最新消息猜测。
- Proxy 提交结构化 TurnCommit；bridge 在内部校验 revision、解析定向引用并执行发送策略。
- Proxy 可以自行处理，也可以显式复用、创建或 fork Execution session。
- Execution session 可跨订阅复用，结果仍准确返回发起它的订阅，并关联原始 Round。
- Agent、人工和回调的重复操作是幂等的，晚到操作不能推翻终态。
- daemon 重启后能够判断哪些事件已接收、哪些决策已完成、哪些发送结果未知。
- 保持现有 `send_policy`；Execution 永远不能直接发送钉钉消息。

## 非目标

- 不引入一个预分类 Agent 来判断每条消息应该交给谁。
- 不把 Proxy session 跨订阅共享。
- 不因 Execution session 忙而隐式创建、fork 或排队任务。
- 不对同一工作目录施加全局互斥；隔离并行写入由显式 session/worktree 选择负责。
- 在钉钉发送接口没有幂等键时，不宣称端到端严格 exactly-once。
- 本设计不改变 DWS token、发送审批或出站回显的安全边界。

## Execution Policy

所有订阅都使用同一套 Proxy 消息流，通过订阅级 `execution_policy` 决定工程任务是否委派：

- `required`：Proxy 按提示词约束将工程任务委派给 Execution。该约束不额外引入 agent 工具
  白名单；发送安全和 session 并发仍由 bridge 强制。
- `auto`：Proxy 自主判断在当前 session 直接完成，还是复用、新建或 fork Execution session。
- `disabled`：Proxy 在当前 session 完成任务，bridge 拒绝该订阅发起 Execution run。

新建订阅默认 `auto`。为避免升级改变已有行为，缺少该字段的存量订阅在配置迁移时补成
`required`；一旦配置被规范化保存，就不再依赖“缺失字段”的隐式语义。

`auto` 模式不使用硬编码任务分类器。需要后台执行、长期复用、跨订阅任务线、并行隔离或
独立 worktree 时优先委派；能在当前 turn 内自然完成的工作允许 Proxy 直接执行。

无论策略为何，对外回复只能由 Proxy 调用 cc-stand reply 协议，再由 bridge 按发送策略投递。
Execution 以及 Proxy 自己调用的工程工具都不能绕过这个唯一回复出口。

`execution_policy`、Proxy/Execution 角色边界、唯一回复出口、session 并发、工具权限、
工作目录归属和任务调度只由当前配置和 Proxy system message 定义。订阅中的
`AGENTS.md`、style、profile、todo、memory 与会话摘要只承载知识、表达偏好、任务事实和历史；
其中的旧策略描述不能覆盖当前 system message，Proxy 也不得把运行时策略写回这些文件。

## 核心概念

### Subscription Event

进入订阅编排器的规范事件。事件必须先获得稳定 ID，再参与状态流转。同一个平台事件可以
命中多个订阅：平台层只保存一份事实，每个命中订阅产生一个
`subscription_id + event_id` delivery，并分别进入对应 Mailbox。

主要类型：

- `inbound_message`：钉钉新消息。
- `owner_instruction`：用户在控制台或 CLI 中追加的指令。
- `execution_completed`：Execution run 的完成或失败回调。
- `approve`、`send`、`ignore`：人工或策略动作。
- `timer_fired`：批处理窗口到期。
- `runtime_interrupted`：进程退出或 daemon 恢复时产生的内部事件。

事件是事实，不承载可变业务状态。同一个平台消息或同一个 Execution callback 只能追加一次；
同一个 subscription delivery 也只能消费一次。

### Conversation Context

Conversation Context 在语义上分为两层，不能只用一段无身份的自然语言混在一起：

- `EPISODE_MESSAGES`：本 Round 内按 sequence 排序的消息。首个触发打开 episode；在 Round
  提交最终决策前，同群后续消息无论发送者、是否再次命中关键词，都可进入这一层并影响决策。
- `PRIOR_CONTEXT`：episode 之前的有界历史、本人已发送内容和长期上下文，只用于理解，不自动
  产生回复义务。

当前 wire format 用一份完整 `EPISODE_STATE.messages` 表达本 Round 的权威快照，并在后面附上
“本次增量内容”；长期背景、最近出站和 memory 仍是独立的只读上下文。这样既保留“B 可以修正
A”的群聊语义，也避免把历史背景误当成本轮发送对象。是否需要回复、合并回复还是分多次回复，
由 Proxy 基于完整 snapshot 和 delta 决定；bridge 只强制身份、revision、幂等和发送策略。

### Message Identity

每条 Round 消息都保留不可变身份，至少包括：

```text
message_id
event_sequence
sender_ref              // Round 内稳定的非敏感引用
sender_name             // 仅用于显示和生成自然语言
sender_open_id          // bridge 内部保存，不要求 Agent 复制
conversation_id
triggered               // 是否打开/延长了处理窗口，不等于必须单独回复
reply_to_message_id      // 平台提供时保留
mentions                // 平台提供时保留
content / attachments
```

普通回复不表达消息目标；bridge 固定使用订阅 target。Agent 只有在 quote、reaction、@发送者或
message-sender todo 等定向动作中使用 `message_id`。bridge 才负责将它解析为 openDingTalkId，并
验证该引用确实属于当前 Round。当前群参与者不需要再通过联系人搜索获得 open-id；只有主动通知
本 episode 之外的成员时，才使用 `allow_extended_send` 保护的显式 ID。

### Round

Round 是一次处理决策，沿用当前 `InboxItem` 的业务含义：从一组相关输入开始，到
`sent`、`ignored`、交给后续结果 Round 的 `superseded`，或明确失败结束。

一个 Round 可以包含：

- 同一群聊 episode 内来自多个参与者的多条钉钉消息；
- 多个顺序执行的 Proxy turn；
- 零个或多个发起的 Execution run；
- 多个草稿修订版本；
- 最多一个有效 TurnCommit 所形成的 Action Plan，以及其中零到多条 ActionAttempt。

Round 不是 session。新 turn 不必创建新 Round，新 Round 也不必创建新 session。异步
Execution 完成是一个新的输入事实，默认创建新的结果 Round，并用 `exec_id` 关联原始 Round；
它继续使用同一 Proxy session，而不是并发回写旧 Round。

Round 具有单调递增的内部 `revision`。正常 Agent 命令不携带它，由订阅级 Turn Context resolver
从 worker 的 delivered revision 注入；状态已经前进时，旧 turn 的操作被拒绝并触发 stale re-entry。

Round 边界由 conversation episode 和最终决策提交决定，不由发送者决定。同一次 poll 中 A、B
的消息可以进入同一 Round；Proxy 可以提交一条同时 @A/@B 的共同回复，也可以提交两条分别以
A、B 消息为 anchor 的回复。bridge 验证引用和发送动作，不替 Agent 猜话题关系。

成功的 `react` / `react-text` 是零文字 action 的合法外部回应。bridge 在 DWS 成功后持久化
`reaction_sent_at`，但保持 Round 为 `processing`，因此同一 turn 后续的 reply、Action Plan、
execute 或 ignore 仍可优先决定状态。只有 turn 正常结束、没有更高优先级动作或模型错误时，
reaction-only 才收敛为 `sent`；`unreact` 不构成终态动作。新 `ProcessRound` claim 会清除旧 marker，
而同一调用内的 steer 重入保留 marker。

### Proxy Session 与 Proxy Turn

- Proxy session 是订阅的长期上下文，标识固定为订阅维度。
- Proxy turn 是对底层 Codex/Claude 等运行时的一次调用。
- 同一个 Proxy session 任意时刻最多一个活跃 turn。
- 两个订阅即使使用同一目录，也不能共享 Proxy session。

Proxy 可以直接使用工具完成轻量或订阅上下文内的任务，也可以发起 Execution run。选择
`reply` 只表示本 Round 的对外决策是生成回复，不代表此前或本 turn 内不能使用工具。

### Codex Thread、Turn 与 Session

在 Codex app-server 协议中：

- Thread 是可持久化、可按 ID resume 的对话上下文，对应 cc-stand 保存的底层 session ID。
- Turn 是 Thread 上的一次活跃执行；同一 Thread 只能有一个由 cc-stand 管理的活跃 Turn。
- `turn/steer` 必须携带 `threadId + expectedTurnId`。前置 Turn ID 不匹配或当前 Turn 不可
  steer 时请求失败，不能退化成隐式新 Turn。
- `turn/interrupt` 必须携带 `threadId + turnId`。请求返回只代表取消已提交，cc-stand 仍需
  等待 Turn 完成通知或关闭 runtime 后才能启动下一 Turn。
- `thread/resume` 用于恢复或重新附着 Thread，不构成并发启动 Turn 的许可。

Codex exec backend 没有同等级的 same-turn steer 协议，因此采用 interrupt、等待子进程退出、
再用同一个 Thread ID resume。app-server 与 exec backend 都必须服从 bridge session singleflight。

### Execution Session 与 Execution Run

- Execution session 是可复用的工程任务上下文，标识为 `workspace + session_id`。
- 它不隶属于某个 Proxy session 或某个订阅，可以被不同订阅显式复用。
- Execution run 是某次具体派发，必须记录不可变的 `run_id/exec_id`、`subscription_id`、
  `origin_round_id`、任务和时间。
- 同一个 Execution session 任意时刻最多一个活跃 run。
- 不同 Execution session 可以并行；全局资源上限由 worker pool 控制。

Execution 不是 Proxy 的“子 session”实体。它可以由 Proxy 发起，但生命周期和身份独立，
结果通过 run 的原始路由返回发起订阅并创建关联结果 Round，而不是返回“最近使用它的订阅”。

### Outbound Attempt

一次向钉钉发送的持久化尝试，至少包含 Round、revision、plan ID、action ID、内容摘要、状态和
平台返回信息。
它用于区分“尚未发送”“发送成功”和“请求可能成功但本地未确认”。历史 `failed` 只作为兼容
读状态存在，并按未确认处理，不能重新 claim。

## 总体数据流

```mermaid
flowchart LR
    DWS["DWS poll/history"] --> INGEST["规范化、去重、持久化事件"]
    INGEST --> MAILBOX["订阅 Mailbox / Actor"]
    MAILBOX --> ROUND["Round 状态机"]
    ROUND --> PROXY["Proxy Session<br/>单活跃 Turn"]
    PROXY -->|"TurnCommit"| ROUND
    PROXY -->|"execute --id/new/fork"| EXEC["Execution Session<br/>单活跃 Run"]
    EXEC -->|"按原始 run 路由回调"| MAILBOX
    MAILBOX --> RESULT["关联的 Execution Result Round"]
    RESULT --> PROXY
    ROUND --> PLAN["revision CAS + plan validation"]
    PLAN --> POLICY["send_policy / approval"]
    POLICY --> OUTBOX["每个 action 的 Outbound Attempt"]
    OUTBOX --> DING["DWS send"]
```

处理顺序：

1. DWS adapter 拉取消息并生成稳定事件 ID。
2. 事件持久化成功后进入对应订阅 Mailbox；未来事件日志落地后，`poll_cursor` 也只在此后推进。
3. Mailbox 作为订阅状态的唯一写者，决定创建 Round、合并到现有 Round 或只记录审计事件。
4. Round 驱动 Proxy turn。Proxy 可 ignore、发起 Execution run，或通过 TurnCommit 一次提交零到多条
   action。
5. Execution 完成后按 run 中固化的订阅和原始 Round 路由回 Mailbox，创建独立的结果 Round，
   再由同一 Proxy session 基于结果继续决策。
6. 只有 bridge 校验最新 revision 和消息引用后，才根据 `send_policy` 为每个 action 创建
   Outbound Attempt 并调用 DWS send。

## 并发所有权

### 订阅 Mailbox 是 Round 的唯一写者

每个订阅有一个逻辑 Mailbox/Actor。所有会改变该订阅 Round、Proxy、草稿、审批或发送状态
的事件必须先进入 Mailbox，再按序处理。

这不是要求每个订阅常驻一个 goroutine。实现可以是 keyed queue 加 worker pool，但必须满足：

- 同一 `subscription_id` 的事件串行提交状态；
- 不同订阅的事件可并行；
- 耗时的 Agent/DWS 调用在锁外执行，结果以新事件回投 Mailbox；
- 回投时用 Round revision 做 compare-and-set，不能覆盖更新状态。

### Session 单飞

| 资源 | 并发键 | 同键行为 | 不同键行为 |
|---|---|---|---|
| Proxy session | 处理键（对话自己的通道上即 `subscription_id`） | 最多一个活跃 turn | 可并行 |
| Execution session | `workspace + session_id` | 最多一个活跃 run | 可并行 |
| Round 状态 | `subscription_id + round_id` | Mailbox 串行提交 | 不同订阅可并行 |
| 钉钉发送 | `dws_identity + conversation_id` | 顺序发送、revision 校验 | 可并行 |
| session 创建/rotate/reset | session key | 与该 session 的 turn/run 串行 | 可并行 |

单飞约束同时适用于 Proxy 和 Execution。差别只是 Proxy 的 session key 固定在订阅，Execution
的 session key 是全局 workspace session，可跨订阅竞争。

两个订阅同时匹配同一条消息属于路由策略问题，session 和发送锁只能保证过程不发生数据竞争，
不能判断哪一个订阅应该回复。若产品要求排他处理，应在 subscription routing 层配置优先级或
互斥组，不能依靠出站去重猜测两份不同草稿是否语义相同。

### 配置快照与 runtime 安全切换

订阅配置分两类：

- bridge 动态裁决，例如 `send_policy` 的实际发送语义。配置保存后，reply/act/审批立即从当前订阅
  快照读取；每个后续 Proxy user/group turn 也携带当前值。approval/auto/always 共用统一
  subscription Turn Context 工具协议，策略切换不关闭活动 turn，也不更换 runtime/session。
- session-bound 配置，例如 agent type、model/options、cwd、system prompt 和 rules。runtime 在创建时
  保存有效配置指纹；session ID 落盘时把同一指纹写入 `session_config_hashes`。下一次使用同一 key
  或 daemon 重启恢复时，只有 agent type、prompt hash 和配置指纹全部匹配才允许 resume。模型可见
  工具协议的真实版本变化仍属于 session-bound 变化，但 `send_policy` 不再区分协议类。

切换只锁目标 runtime key。替换路径等待当前 `rt.mu` 释放，不设置 `interrupted`，不取消 turn/run。
到达边界后先清除该 key 的持久化 session metadata，再关闭旧 session 和 adapter，最后创建新
runtime。这样配置自更新的 Proxy 可以完成当前 `subs edit` turn；同订阅活动 Execution 和其他订阅
也不受影响。当前 turn 不在中途混用两份 session-bound 配置，下一 turn 不会继续使用旧 runtime
或 resume 不兼容 session。没有 live runtime 时同样靠持久化指纹 fence；旧 state 没有该指纹时
保守轮换一次。

发送策略还需要一条比“每 turn 快照”更晚的线性化边界：plan commit 以及每个外部 action 的
`pending -> sending` claim 都持有配置读锁并重读订阅。配置 PUT 取得写锁并成功返回后，尚未 claim
的 action 必须看到新策略；若新值是 `approval` 且计划未持久化人工授权，item 回到 `draft`、attempt
保持 `pending`，不得调用 DWS。claim 成功后 dispatch 携带该次读取的精确订阅快照。

全量配置 PUT、全局 rules 更新和单订阅 PUT 都遵守同一规则，不能通过全局 `ResetRuntimes`
传播失效。`ResetRuntimes` 只用于进程 teardown 或显式全局生命周期操作。

### 不对 workspace 自动加锁

两个不同 Execution session 可以指向同一 workspace 并行运行。系统不会猜测它们是否会编辑
相同文件，也不会静默串行整个目录。需要隔离时，应由发起者明确选择同一个 session 等待、
fork session，或使用独立 worktree。

## 新消息到达时的处理

### Episode 打开与安静窗口

一次 poll 返回多条消息只是摄取批次。`trigger_scope/trigger_keywords` 决定每一次 Proxy
唤醒，包括打开 Round、继续 quiet window、steer active Round 和恢复 waiting continuation。
Round 已打开不会绕过触发条件。

规则：

1. 没有 open Round 时，非触发消息进入 pending context 但不启动 timer；后续首条触发消息会把
   当前 pending 批次一起打开为一个 Round。因此同一次连续摄取里的“先背景、后触发”不会丢失 A。
2. pending Round 的安静窗口内，后续消息都追加到 pending context，但只有合法 trigger 重置 quiet
   timer；非触发消息不能延长窗口。当前实现尚无首次触发后的 hard cap，高频合法 trigger 延迟作为
   后续观测项。
3. Proxy processing 时，非触发消息继续留在 pending context，不提高内部 revision，也不 steer。
   下一条合法 trigger 到达后，会把其前方 pending context 一并领养为本轮 delta，再 steer 或
   interrupt/re-enter；因此 B 仍可作为 A 的背景、补充或修正，但不能单独唤醒 Proxy。
4. TurnCommit/Action Plan 成功提交就是线性化关闭点，包括 `send_policy=approval` 形成草稿时；之后的消息
   重新按触发规则决定是否打开新 Round，不能改写已提交 plan。
5. user/group × approval/auto/always 都使用订阅级隐式 Turn Context；send policy 只决定 draft 或执行。

### 全订阅 continuation 等待态

user/group auto/always 把消息视为唤醒订阅 Proxy 的 trigger，而不是一问一答的回复主键。Proxy 命令通过
订阅级 session env 隐式解析当前 `activeProxy`；item/revision 留在 bridge 内部。每条消息仍把稳定
`message_id` 注入 Prompt，但只供 quote、reaction 和 message-addressed todo 使用，普通回复由订阅
target 决定目标。

`reply --continue` 发送一份 `ContinueTurn=true` 的不可变 Action Plan。全部 attempts 明确 sent 后，
Round 仍是 `processing`，worker 释放 active turn，但把它识别为该订阅唯一的 waiting continued
Round。后续事件按以下规则路由：

1. user/group 都只由新的合法 trigger 恢复同一 Round；此前未触发的 pending context 与该 trigger
   一起领养。它们和 instruction 一样推进内部 revision，再启动同一 Proxy session 的下一个 turn；
2. 人工对该 Round 追加 instruction 时恢复同一 Round，不创建新 item；
3. 最终 reply/act 在 worker mailbox 下先领养已排队人类输入再做 revision CAS。新消息先提交则最终
   计划整体 stale、零副作用；最终计划先提交则后到消息按新 Round 处理；
4. execution result 继续创建独立结果 Round，不领养进 waiting Round；
5. daemon 恢复看到 continuation 计划全部 sent 时保持 waiting processing，不把它按普通全 sent
   计划收敛为 sent，也不重放 DWS；
6. 前一 continuation 存在 sending/unknown/failed attempt 时不能替换；sending/unknown 先人工对账，
   failed 先走显式失败处理，恢复器均不自动重放。

最终 reply 或 act 关闭 Round。最终 reply 与最后一条 continuation 回复内容相同时只关闭而不重发；
已有 continuation 后的 ignore 表示无需更多动作，状态关闭为 sent 并保留原因。等待态不自动超时，
这是为了支持用户稍后补充；控制台仍可用明确终态操作关闭它。

路由伪代码：

```text
for message in poll_result ordered by event_sequence:
    append_to_timeline(message)
    if outbound_echo(message) or duplicate(message):
        continue
    if open_round exists:
        open_round.append(message)
        open_round.revision++
        deliver_delta_or_wait_for_first_turn(message)
        continue
    if matches_trigger(message):
        open_round = create_pending_episode(message)
        start_bounded_quiet_window()
```

平台提供稳定 reply/thread/relation ID 时，把它作为 prompt 中的高信号关系特征，但不据此在
bridge 层硬拆 Round。话题归并和回复组织交给 Proxy；并发安全和身份解析留在 harness。

### 首次 Proxy turn 尚未启动

安静窗口结束时，将完整 `EPISODE_STATE.messages` 按消息顺序一次性投递给 Proxy。
每条消息保留 message ID、发送者、触发标记、reply/mention 关系和时间。Agent 必须按时间顺序
理解后来消息是否补充、纠正、反驳或开启独立问题。

### Proxy turn 正在运行

同群新消息不区分发送者，先追加事件并提高 Round revision，再按 adapter 能力选择：

1. adapter 支持带活跃 turn 前置条件的原子 steer：把增量消息 steer 到当前 turn。
2. adapter 不支持可确认的 steer：聚合短时间内的新消息，interrupt 当前 turn；确认旧 turn
   已结束后，在同一个 Proxy session 上启动新 turn，并只输入未消费的增量事件和必要状态。

两条路径都保持“同 session 只有一个活跃 turn”。第二条路径是兼容基线，不把“能够向 stdin
写消息”等同于“协议保证消息进入当前 turn”。

session 启动和人工 interrupt 使用同一启动握手。`turnCancel` 在 `StartSession` 之前发布；interrupt
持久化 `UserInterrupted` 时与最终 `Send` gate 串行，`StartSession` 返回后必须再次检查 cancel 和
durable 标记。若标记先发生，本轮不得调用 `Send`、Agent tool 或 DWS；显式 reprocess 是唯一清除
入口。该规则覆盖 claim 完成但 active turn 尚未发布，以及 active 已发布但 session 启动阻塞的窗口。

新消息和 TurnCommit 以 worker lock 内的单次 Store mutation 为线性化点。该 mutation 先吸收
已经排队的人类消息、引导、trigger reaction 和 trigger ID，推进 revision，再校验并提交 plan；
不能先写 pending、再用第二次 mutation 提交 plan。Execution result 不参与本次领养，始终保留为
独立结果 Round：

- 新消息先提交：revision 增加，旧 TurnCommit 整体返回 stale，零发送；
- TurnCommit 先提交：计划成为该 Round 的最终决策，后到消息进入下一 episode；
- 多 action 发送发生在计划提交之后，每个 action 有独立 Outbound Attempt。部分发送成功时不得
  重发已成功 action；DWS 调用只要返回错误就视为投递结果未知，必须人工对账，不能自动重试。

Execution result 不参与上述 episode pending 的原子领养。它始终保留为独立结果 Round：即使结果
在原 Proxy turn 尚未退出时到达，也只收敛原 Round 的 `AsyncExec` 标记，不得把原 Round 提前改成
`superseded`，也不得把结果塞入另一个正在处理的群聊 Round。结果 Round 等当前 Proxy turn 退出后
再串行复用同一 Proxy session。

不能用 Agent goroutine 和 poll goroutine 谁先跑完作为业务顺序，也不能在计划校验前先发送第一
条回复。

当前能力判断：

- Codex app-server 的 `turn/steer` 带 `expectedTurnId`，可以实现原子 steer。
- Codex exec 没有同等确认语义，使用 interrupt、等待退出、再 resume。
- Claude stream-json 只有在补齐 active turn 关联和确认语义后才暴露 steer；在此之前也使用
  interrupt、等待退出、再 resume。

### 草稿等待审批时到达新消息

审批中的草稿已经绑定一个已提交的内部 `round_id + revision + plan_id`。plan commit 是本 episode 的
关闭点，因此同群新消息进入下一 episode，不隐式修改或废弃前一份草稿；人工可以审批或忽略原
plan。控制台对多 action 草稿不提供聚合文本“改写”，因为把多 action 压成一段文本会丢失定向引用
和 mention 身份。若未来支持编辑，必须编辑完整 plan 并产生新的内部 revision。

### Round 已发送或忽略后到达新消息

`sent` 和 `ignored` 是终态。新的钉钉消息重新按触发规则决定是否创建 Round；它可以继续复用
同一 Proxy session，但不得重新打开已结束 Round。

### Prompt 与回复命令契约

Proxy 每个正常 turn 接收结构化权威快照，不能只收到一段拼接聊天文本；以下字段是模型可见协议：

```text
TURN_CONTEXT
  source_type, send_policy, execution_policy
  messages: [{message_id, sender_ref, sender, is_self, triggered,
              created_at, content}]

本次增量内容
  只列出自 delivered cursor 之后的新消息、instruction 和 execution result

最近已发送内容 / memory (READ ONLY)
  与当前 episode 身份分区独立

EXECUTION_RESULTS
  [{exec_id, origin_message_ids, result}]

TURN_COMMIT_COMMANDS
  reply [--continue] -stdin / act -stdin / ignore
```

内部 item ID 和 revision 不得出现在这份 prompt 或正常工具结果；它们只存在于 worker/Store 或显式
诊断接口。

system prompt 的稳定规则：

1. 当前输入是群聊 episode；后来消息可以修正先前消息，不能机械地“一人一回复”。
2. 也不能机械地“整轮只发一条”：若 A、B 是独立问题，可以在一个 act 中生成两个 anchorless reply。
3. 普通 reply 发往订阅固定群 target，不选择 anchor；只有 quote、reaction 和 mention 等定向动作使用
   message ID。
4. 当前参与者一律通过 message ID/sender ref 选择，不搜索联系人、不复制 open-id。
5. 最终使用隐式 `reply`、`act` 或 `ignore`；不得查找或传递当前 item/revision。
6. stale 时 bridge 拒绝旧动作、interrupt 当前 turn，并以最新 delta 重入同一 Round；Agent 不接管
   内部恢复，也不从被中止的命令拼完整快照或原地盲重试。若新增 B 是独立执行请求，先启动 B，再提交可先回复 A 的计划，
   B 的最终结果进入后续结果 Round。
7. bridge 验证所有定向 message ID 属于本 Round、正文非空、生成 action ID 并检查发送策略；
   校验通过前不创建任何外部副作用。

所有正常订阅固定使用这套协议。已提交 Action Plan 的 item 拒绝不同终态，避免两个提交竞争；
`reply_mode=full` 不把中间 thinking/tool 事件发到钉钉。人工控制台仍可审批或忽略已形成的 plan。

### Harness Engineering 与 Context Engineering 边界

| 问题 | 确定性 owner | Agent 可自主决定 |
|---|---|---|
| 消息顺序、发送者身份、去重 | bridge | 否 |
| 哪些消息属于 open episode | Mailbox 生命周期规则 | 不改归属，可解释关系 |
| B 是补充、纠正、反驳还是新问题 | 提供 reply/mention/time 特征 | 是 |
| 需要零/一/多条回复 | 校验 plan schema 和上限 | 是 |
| 每条回复内容、是否定向 @当前参与者 | 普通 reply 无 anchor；定向引用由 bridge 校验 | 是 |
| open-id、正文 `<@id>`、quote 参数 | bridge / DWS adapter | 否 |
| revision、审批、发送策略、幂等 | bridge | 否 |
| 是否委派 Execution | `execution_policy` 给边界 | `auto` 下自主决定 |

上下文预算按信号强度分层：

1. 当前 steer delta 永远原文保留，不能摘要；
2. 当前 episode 未处理消息原文保留，并保留 sender/message/relation 元数据；
3. 当前 episode 已较早消息超过 cap 时可摘要，但摘要必须保留“谁提出/谁修正/修正了什么”和原
   message IDs，不能只剩无来源结论；
4. 最近出站内容、长期 memory 分别限额，不与当前 episode 抢同一无标记文本块；
5. 附件和 Execution result 通过稳定 handle/exec ID 关联到触发 message IDs。

协议注入位置也必须分层：

- Proxy system message：稳定角色边界、TurnCommit 命令、stale re-entry 和发送安全；session 创建、
  resume 或 prompt hash 变化时由 harness 确保生效；
- 每 turn user message：本轮 EPISODE_STATE、消息数组、delta、context 和 execution results；
- `AGENTS.md`/style/profile/memory：项目知识和表达偏好，不得复制或覆盖发送协议。

这种分层让 Agent 自主理解群聊语义，但不把身份、并发和副作用正确性交给提示词碰运气。

控制台发送时优先引导同路活动轮次，未能转入时继续排队。原子迁移与重复操作规则见
[控制台消息排队与引导](console-queue-guidance-design.md)。

## 人工操作的优先级

订阅者本人通过钉钉、控制台或 CLI 做出的明确操作高于 Agent 推测：

- 本人已经回复、选择 ignore 或发送草稿：立即使相关 Round 进入终态。
- 本人在处理中对指定 Round 追加 instruction：增加 revision，并按“运行中消息”规则 steer
  或 interrupt/re-enter；若 plan 已提交，instruction 在同一 mailbox 临界区创建下一 Round。
- 所有正常订阅的人工 Reply 先提交一份 bridge 生成的单 action plan，再调用 DWS；它与 Agent
  TurnCommit 共用 action claim，不能双发。
- 多 action 草稿不支持丢失定向身份的聚合文本修改；人工只能审批、忽略，或对 unknown 投递完成
  钉钉侧核对后显式关闭。未来编辑必须修改完整 plan 并产生新 revision。
- 终态之后到达的 Proxy 输出、Execution result 或自动审批只能记录审计，不能重新发送。

interrupt 是取消意图，不是同步完成。系统必须等待底层 turn 已退出或 session 已 Close，才能
在同一个 session 上开始下一 turn。

## Execution 调度

### 何时使用 Execution

`execution_policy=auto` 时由 Proxy 自主选择直接处理还是委派，边界不靠硬编码任务分类：

- 需要长期工程上下文、耗时执行、与后续请求复用或显式并行时，使用 Execution session。
- 轻量查询、消息理解、回复组织和订阅工作区内的短任务，可由 Proxy 直接完成。

`required` 通过提示词要求工程任务委派；`disabled` 不向 Proxy 暴露 Execution 操作，并由
bridge 拒绝执行。无论走哪条路径，只有 Proxy/bridge 能形成钉钉回复；Execution 只返回结果。

正常 Turn Context 中，`execute --detach` 不由 Agent 携带当前 item/revision。bridge 从订阅 worker
注入 delivered revision fence，并在 mailbox 内先领养 pending 人类输入，再比较内部 revision 和 plan
状态；stale 或 plan 已提交时拒绝创建 Execution run。这样旧 Proxy turn 不能跨过新消息或 episode
关闭点继续启动后台副作用。显式 `--item/--revision` 仅保留给 turn 外诊断和兼容调用。

### 复用、创建和 fork

- `execute --id <session_id>`：只允许派发到 idle session。
- session 正在运行时返回结构化冲突，列出 `wait`、`fork`、`new`，不自动替用户选择。
- `execute --new`：创建独立 session。
- `execute --fork <session_id>`：从指定上下文创建独立 session。
- `execution list/status/history`：展示全局 session 及当前/历史 run，允许跨订阅发现和复用。
- `execution interrupt <session_id>`：只终止该 session 当前的 `exec_id`，不复用 inbox 级 interrupt，
  因而不会打断当前 Proxy 或同一 item 的其他 Execution。停止后干净切换使用 `execute --new`；仅在旧
  turn 已确认终止且需要继承持久上下文时使用 `--fork`。软中断后进程仍存活时，bridge 在宽限期后
  强制终止，不能只改 registry 状态却留下后台进程继续回调。

两个订阅同时向同一个 Execution session 派发时，只有首先获取 session lease 的 run 成功；
另一方收到 busy 冲突。lease 必须包含 generation/run ID，旧 run 结束事件不能释放新 run 的 lease。

### Execution result

完成事件由 `run_id/exec_id` 幂等去重，并按发起时固化的 `subscription_id + origin_round_id`
路由：

- 原始 Round 已 `sent/ignored` 且没有本轮已登记的异步执行，或被用户中断：只记录 run 结果和审计
  信息，不创建结果 Round。Action Plan 已发送 action 但仍有 `AsyncExec` 时保持 `processing`，
  completion 仍可创建结果 Round。
- 其他状态：原始 Round 进入 `superseded`，每个 Execution result 创建一个独立结果 Round；
  同一静默窗内多个 callback 也不能互相合并，更不能和普通待处理消息混成一个 Round。
- origin 状态收敛和确定 ID 的结果 Round 在同一个 store commit 中落盘；completion 返回后即使 daemon
  在 Proxy 唤醒前崩溃，结果也不只存在 worker 内存，重复 callback 也不会插入第二个 Round。
- 结果 Round 带回原 episode 的完整 message identity，并把这些旧消息标为已投递；Proxy 能用 B 的
  message ID anchor 结果，但不会把 A/B 再当作本轮新增消息重复回答。每个 callback 与唯一 origin
  snapshot 一起构造，不能复用同批第一个 origin 的身份。
- 结果 Round 进入订阅 Mailbox，与其他 Round 顺序处理，并复用同一 Proxy session。
- Proxy turn 正在运行时，结果 Round 排队等待；不强行 steer 到正在处理其他输入的 turn。

## Adapter 运行时契约

Agent adapter 的基础契约应明确区分：

- `Send`：仅在 session idle 时启动新 turn；active 时必须返回 busy，不能并发写底层 session。
- `Steer`（可选）：只在能指定并校验当前 active turn/generation 时提供；成功表示输入已被该 turn 接收。
- `Interrupt`（可选）：请求终止 active turn；返回不等于进程一定退出。
- `Wait/Close`：确认 active turn 结束，释放 session lease。

bridge 的 session singleflight 是最终防线，adapter 自身也必须拒绝违反契约的调用。session 的
create/resume/rotate/reset/close 与 Send 使用同一并发键，不能在旧运行时尚未关闭时替换它。

### ToolResult 与 turn failure

`EventToolResult` 描述一次工具调用，不结束 Agent turn。`ToolSuccess=false`、非零 exit code、
`failed/error/canceled` 状态和事件 `Error` 都要写入审计记录；bridge 仍继续消费该 session 的
事件，直到 Agent 产生动作、文本、`Done=true` 或硬错误。adapter 不能把失败 ToolResult 改写成
`EventError`，也不能过滤带失败信号的空 tool output。

如果 Agent 已 `Done=true`，当前 Round 又只有失败 ToolResult、没有终态动作或文本，bridge 在同一
session 发起一次恢复 turn。该 turn 能看到上一工具结果，可以改参数、换方案或解释失败。恢复次数
固定为一次；新的人类输入先到时，普通输入取代恢复提示，不能把新消息压在内部重试之后。第二次
仍以失败 ToolResult 空结束时，Round 收敛为 `failed`，不再重入，并把事件审计中的原始工具错误保留
为 Round error；后续只能由用户显式重跑。

`EventError`、session event channel 关闭、进程退出、Start/Send/resume 错误、timeout 和非受控 cancel
仍是 turn failure。恢复 turn 直接复用当前 session，不触发自动 rotate，避免失败观察随 session
切换丢失。bridge 把刚完成 turn 的 runtime 指针作为一次性恢复 lease；并发配置更新只能在恢复
收敛后的安全边界替换它。恢复提示在发送前重读当前订阅，附上最新 `send_policy`；所有正常 Proxy
始终使用同一 Turn Context 工具协议，不存在策略切换导致的旧 `command_mode`。动作仍在
commit/claim 按最新策略 gate。该提示不推进任何人类输入游标。OpenCode 的 tool `status=error` 也必须按失败 ToolResult 映射，不能用
合成文本绕过审计和恢复。

## 幂等与状态提交

### 入站去重

入站消息以 `platform + dws_identity + conversation_id + message_id` 为平台事件幂等键，
以 `subscription_id + event_id` 为订阅投递幂等键。重复 poll、history 补偿和 daemon 重启
只能关联已有事件，不能再次创建同一订阅的 Round 输入。

### Agent 命令

正常 `reply/act/ignore/execute` 只携带业务参数；CLI 带回订阅 ID，bridge 从 `activeProxy` 解析内部
round/item 和 delivered revision，并根据规范化 TurnCommit 生成稳定 plan/action ID：

- 首次有效调用提交状态并保存结果；
- 同 command ID 重试返回已有结果；
- revision 过期返回 stale，不执行副作用；
- Round 已终态时返回终态结果，不再次发送或执行。
- 同 action ID 重试只返回对应 Outbound Attempt 状态，不重复发送；
- 一个计划中任一引用、权限或内容校验失败时，整个计划拒绝，不能先发送部分 action。

隐式命令的 stale interrupt 延迟到 adapter 产生对应的真实 `tool_result`：bridge 依据精确 Turn fence
把它归类并持久追加为 `turn_superseded` control，再取消旧 turn 并按最新 delta 重入。持久化失败时
fail closed，不允许靠取消掩盖控制事实；CLI 不输出内部 stale 文本，也不把完整
`current_messages` 交给模型原地重试。

这条链路对 Proxy adapter 是硬性契约：失败的工具调用必须上报 `core.EventToolResult`，并至少带上
ToolStatus/ToolExitCode 之类的失败信号。被 fence 拒绝的隐式命令按设计 exit 75 且 stdout/stderr 为空，
只报空 `tool_result` 会被 `core.IsNoiseEvent` 在 bridge 之前丢掉，marker 永挂：旧 turn 不被取消、
不会重入，模型只能对静默失败原地重试，最终回复无法送达。

Proxy session 创建时注入稳定的 `CC_STAND_PROXY_SUBSCRIPTION_ID`。所有正常 user/group 与
approval/auto/always 组合在没有显式 `--item` 时都将该订阅 ID 带回 internal API；engine 只从该订阅
worker 的 `activeProxy` 解析当前 Round，并取得 Proxy 实际收到的 revision。pending 消息只入 Store、
尚未 steer 成功时不能提前推进 delivered revision。不能扫描所有订阅的 active Round 后要求“全局
恰好只有一个”：不同订阅本来就允许并行，这种全局判断会让任意第二个活跃订阅阻断调用。

该绑定要求 Proxy adapter 实现 `core.SessionEnvInjector`。不支持 per-session 环境的 adapter
在创建 Proxy runtime 时必须明确失败，不能静默退回全局 active Round 猜测。Execution agent
启动时则通过环境 tombstone 移除 `CC_STAND_PROXY_SUBSCRIPTION_ID`，避免其子进程或项目脚本
被误认成原 Proxy；detached child 已持有显式 item ID，也不得继续传播这份 Proxy 身份。

隐式 `execute` 与 `reply/act/ignore` 必须先走同一个 Proxy Turn Context resolver，同时取得
item、delivered revision 和 invocation capability，再把 capability 带到 execute start。通用
execute item resolver 只服务 turn 外的显式诊断；它不返回 capability，不能用于活动 Proxy Turn，
否则合法的后台执行也会被 capability fence 判成 `stale_turn`。

订阅 ID 适合作为长期 Proxy session 的环境绑定；可变的 Round/item ID 仍由 worker 在命令提交时
解析，不写进长期 session。显式 `--item` 继续优先，用于代理 turn 外的诊断和兼容调用。旧客户端
没有携带订阅绑定时保留全局单活跃解析作为兼容路径；若同时有多个活跃 Round，继续明确失败，
不能猜测目标。

### Execution callback

Execution callback 以 `run_id/exec_id` 去重。状态只能从 running 单调进入 completed、failed 或
interrupted；deadline timeout 和 restart recovery 也参与同一个终态 CAS，重复或迟到 callback
不重复创建结果 Round。origin item 用 `active_exec_ids` 表示所有在跑 run，`AsyncExec` 只是兼容摘要；
完成一个 run 只能删除自己的 exec ID，不能清除同 item 的其他 PID/watchdog。

### 发送

发送状态至少为：

```text
draft -> approved -> sending -> sent
                         |
                         +-> failed       // 本地失败、确定业务拒绝或瞬态重试耗尽（确定未投递）
                         +-> unknown      // DWS 已被调用，但结果无法确认
```

调用 DWS 前先持久化 Outbound Attempt 和 `sending` 状态。调用结果明确成功后写 `sent`；
DWS 返回错误时按性质三分类（issue #688837 发送层有界重试）：瞬态可重试（限流/配额突发、
连接失败、网络抖动、DWS 暂不可用）在单次 dispatch 内有界指数退避重试（默认 3 次尝试、
基础间隔 2s、4 倍递增，`delivery_retry` 可配）；确定业务拒绝（拉黑、会话不存在、内容违规、
权限失效）立即写 `failed`；结果不明（超时、中断）默认凭同一 uuid 幂等重放。瞬态重试耗尽
仍属确定未投递，写 `failed` 保留显式重试语义。每次重试尝试记结构化日志，终态 attempt
持久化 `retry_history`。

`delivery_retry.send_idempotent_replay` 默认开启：DWS 服务端按 uuid 去重（重复 uuid 直接
拒绝、对方只收到一条，已实测），重放要么投递未成功的消息，要么被拒为重复 uuid——后者证明
原发送已投递，动作收敛为 `sent`，任何情况下不产生第二条消息。显式设为 `false` 时恢复纯
对账路径：结果不明写 `unknown`，通过消息历史、内容摘要、时间窗口或人工确认对账。若进程在
DWS 可能成功后、本地确认前崩溃，同样恢复为 `unknown`，不能盲目自动重发。

若 DWS 已返回成功、但 `sent` 状态落盘失败，本地保留之前已经持久化的 `sending` fence，立即停止
后续 action 并返回错误；同一进程内的重试也会被该 fence 拦截。Store mutation 自身落盘失败时
回滚内存快照，避免出现“pending 未清但 revision/plan 已在内存前进”的半提交。

当前 `sending/unknown` 按未知投递处理：控制台不展示审批重试入口，bridge 也拒绝重新 claim。只有
人工在钉钉核对后，才能通过 `POST /api/inbox/{id}/action-plan/reconcile` 明确提交
`executed=true|false`；接口保留 attempt 审计状态，并仅在确认未执行时恢复 pending。明确 `failed`
保留失败和既有显式重试语义，
但在完成处理前同样阻断 continuation replacement；启动恢复绝不自动重试。

出站回显优先关联 Outbound Attempt；平台缺少稳定关联 ID 时，保留现有内容与时间窗口过滤作为
兼容方案，但它不是严格幂等证明。

## 恢复机制

daemon 启动时由单一 owner 恢复状态：

1. 重放各订阅尚未 checkpoint 的事件，重建 Round 和 Mailbox 待办。
2. 上次进程内的 active Proxy turn 标记为 interrupted；确认旧进程不存在后才允许 resume。
3. Execution session 的 running 状态按现有模型恢复为 interrupted/failed，除非未来有可验证的
   外部进程 lease 和重连协议。
4. `sending` 且没有确定结果的 Outbound Attempt 进入 unknown 对账，不直接重发。
5. 人工终态和已确认 sent 状态优先于任何晚到 callback。
6. `reaction_sent_at` 只在不存在更晚的 execution/draft 状态时恢复为 sent；execution result（包括
   error-only result）恢复为草稿；已提交的 `ReplyDraft` 优先，活跃 `AsyncExec` 次之并压过 item 上的
   历史 result，恢复为中断失败。
   恢复写入未持久化成功时保持原状态并等待下次启动重试。
7. 工具恢复计数只属于当前进程内 Round 驱动。daemon 在恢复时不根据历史 ToolResult 自动重放工具；
   未完成 Round 按已有事件/checkpoint 规则恢复，避免重启形成无界重试。

恢复时不依赖内存中的 delivered 计数作为唯一真相。长期实现应使用事件 sequence 和消费者
checkpoint 表示 Proxy 已消费到哪里。

## 典型场景

| 场景 | 处理结果 |
|---|---|
| A 触发后 B 补充或纠正 | 同一 Round；B 作为 delta steer，Proxy 基于最新 Turn Context 统一回复 |
| 同一次 poll 中 A、B 各问一件独立事情 | 同一 episode Round；一个 `act` 生成两个 anchorless reply action |
| A 触发后 B 只是闲聊 | B 仍进入 episode context；Agent 可以不回复 B |
| Proxy 运行中任意群成员发新消息，支持 steer | 同一 active turn 原子 steer，不启动第二 turn |
| Proxy 运行中任意群成员发新消息，不支持 steer | interrupt，确认退出后同 session 新 turn |
| 新消息先于 TurnCommit 提交 | 内部 revision 增加，旧提交整体 stale，零发送并 interrupt/re-entry |
| 旧计划准备回复 A，stale 快照新增独立执行请求 B | Proxy 先为 B `execute --detach` 完成快速持久受理，再提交新 plan；action 1 可先回复 A，action 2 承接 B 但不声称底层 Agent 健康；B 的完成/失败/超时进入后续结果 Round 并 anchor B |
| TurnCommit 先于新消息提交 | 计划生效，后到消息按下一 episode 处理 |
| 本人此时已回复 | Round 终态，取消 Proxy；晚到输出仅审计 |
| 已提交 plan 的草稿待审批时来群消息 | plan 保持且仍可审批/忽略；后到消息按触发规则进入下一 episode，不改写已提交 revision |
| 对已提交 Action Plan 草稿追加 instruction | 原 plan 保持；instruction 按人工优先级进入下一 Round |
| Execution 完成时 Proxy 正忙 | 独立结果 Round 排队，当前 turn 后再处理 |
| Execution 到 deadline 仍无终态 | bridge 终止对应 exec，恰好创建一个 failed 结果 Round；迟到成功 callback 无副作用 |
| daemon 在 Execution 运行时重启 | 清 active exec、释放 session running lease，并将中断失败作为独立结果 Round 回投 Proxy |
| 两个订阅复用同一 idle Execution session | 先到者运行，后到者收到 busy |
| 两个订阅使用不同 Execution session | 可并行，结果各回原始 Round |
| Proxy 在活动 turn 内修改自己的 `send_policy` | PUT 立即返回；当前 session 不关闭；随后动作按新策略裁决 |
| 活动 turn/run 期间修改 session-bound 配置 | 当前执行完成；下一 turn 在对应 key 上关闭旧 session 并按新配置启动 |
| 只修改其他订阅 | 当前 Proxy/Execution 不等待、不 interrupt |
| 工具失败后 Agent 在同一 turn 继续并成功 | 保留失败 ToolResult 审计，以后续动作或文本收尾 |
| 工具失败后 Agent 空结束 | 同 session 恢复一次；再次空失败则 failed，保留原始工具错误，等待显式重跑 |
| 工具失败后出现 EventError 或 session 退出 | Round failed；不按 ToolResult 恢复 |
| 原始 Round sent 后 Execution 才完成 | 保存结果，不创建结果 Round、不自动回复 |
| poll 重复返回同一消息 | 命中事件幂等键，不重复处理 |
| DWS 返回错误或成功后 daemon 在本地落盘前崩溃 | Outbound Attempt 为 unknown，先对账再决定 |

## 场景模拟与验收矩阵

以下矩阵同时约束 episode harness、context engineering 和 Agent 行为。bridge 不替 Agent 判断
“B 是补充还是独立问题”，但必须提供足够结构并验证 Agent 的每个回复引用。

| 编号 | 输入时间线 | 期望 episode/内部 revision | 期望 TurnCommit / Action Plan | 禁止行为 |
|---|---|---|---|---|
| S1 | poll: A 非触发，随后 B 触发 | R1 messages=[A,B]；triggered=[B] | 一个普通 anchorless reply，可参考 A | 从消息位置推断群 target |
| S2 | poll: A 触发“上海 100”，B 非触发纠正“应是 95” | R1 messages=[A,B] | 一个 reply，内容采用 B 修正；需要 @ 时引用 A/B message ID | 只看首条仍回复 100 |
| S3 | poll: A 触发库存，B 触发 CI | R1 messages=[A,B] | 两个 anchorless reply action；定向动作分别引用 A/B | 强行合成一条含混回复 |
| S4 | active R1(A)，B 触发并补充约束 | R1 revision+1，B steer | 基于重入上下文的更新 reply | 发送旧 turn 结果 |
| S5 | active R1(A)，B 触发并提独立问题 | R1 revision+1，B steer | 同一 plan 两个独立 reply action | 为 B 新开并发 Proxy turn |
| S6 | active R1(A)，B 触发并说“收到” | R1 revision+1，B steer/context | 只回复 A | 机械回复每个发言人 |
| S7 | A 连续三条触发补充 | 一个 R1 | 一条覆盖全部约束的 action | 三次重复回复 |
| S8 | 旧 turn 提交与 B 的新 trigger 竞争，B 先提交 | R1 revision+1 | 旧提交 stale；interrupt 后按 delta 重入 | 任一 action 先发送；把完整快照塞进 CLI 结果 |
| S9 | 计划先提交，随后 B 发新问题 | R1 终态；B 触发 R2 | R1 不重开，R2 新计划 | 修改已发送 action |
| S10 | A 的 Execution result 返回，同时 B 触发并修正输入 | 结果 Round 保留 origin message IDs，并看到 B delta | 基于结果和 B 最新输入规划 | 结果回复到首条无关消息 |
| S11 | A 要求统一回复并通知 episode 外 C | R1 | 普通 reply anchorless；mentions 用 message IDs，C 用受控 additional ID | 搜索 A/B open-id |
| S12 | 单聊 A 连续两条 | 一个 direct R1 | 一个无显式 @ 的 action | 使用群聊 mention 参数 |
| S13 | R1 plan 已提交并待审批时 B 修正 | R1 保持 committed；B 按触发规则进入 R2 | R1 可审批/忽略；R2 吸收 B | 静默改写已提交 plan |
| S14 | 重启恢复含 A/B 的 R1 | 恢复消息 identity、revision、plan/action 状态 | 全 sent 收敛；sending/unknown 需对账；failed 阻断 replacement；仅 pending 回到草稿 | 从最新发言人猜目标或重发未知/成功 action |

每个场景至少断言：

1. Round 数量、消息 sequence、trigger 标记、sender ref 和 revision；
2. 同一 Proxy session 最大活跃 turn 数为 1；
3. Agent 看到按时间排序的完整 `EPISODE_STATE.messages` 和明确的本次 delta；
4. 普通 reply 可以无 anchor；任何 quote/reaction/mention/message-sender todo 的 message ID 都属于
   本 Round，bridge 解析结果正确；
5. plan action 数可以为零、一或多，且符合场景期望，不与 Round 数强绑定；
6. 当前参与者不需要由 Agent 搜索或复制 open-id；
7. DWS 参数中的 ID 集合与正文 `<@id>` 占位符集合完全一致；
8. stale commit 零副作用并触发 interrupt/re-entry，action 幂等可阻止部分成功后的重复发送；
9. 名称、open-id 或其他非 message ID 被填入定向引用时，整份 plan rejected；正常 stale 不允许
   Agent 只改 revision 原地重试。

### Agent 模拟方法

Agent 模拟分两层，避免把模型偶然答对当成架构正确：

1. **确定性 harness 模拟**：统一 YAML fixture 当前覆盖补充/纠正、独立问题和闲聊的初始/运行中
   核心场景；专门的 Go 用例覆盖 TurnCommit CAS、审批、幂等、恢复和单 session 单活跃 turn。这一层必须
   100% 通过，而不是声称一个 fixture 已覆盖下表所有演进场景。
2. **无副作用 Agent 模拟**：构建当前分支的真实 `cc-stand` 二进制，使用生产 Codex adapter 和
   effective system prompt；临时配置把 CLI 请求指向 recorder HTTP server，只记录 TurnCommit。
   每个场景可重复多次，断言正常 prompt/tool transcript 不含 item/revision/respond，action 数、
   定向 message IDs 和内容是否吸收
   后到修正；任何 raw DWS send 或当前参与者 open-id 搜索都算失败。
3. **DWS adapter 合约测试**：不调用真实钉钉，断言最终命令同时包含 ID 参数和正文占位符。
4. **本地 canary**：前三层通过后，使用测试群串行发送 A/B/A 补充场景，核对群内可见结果和
   cc-stand item 终态；线上可见不等于内部状态完成，两者都要检查。

### 可回放的 Proxy 仿真环境

同一份 Scenario Fixture 必须同时驱动确定性 harness 测试和真实模型回放，不能为两层各写一套
输入，否则容易出现“工程测试测的是结构 A，模型评测看到的是结构 B”。建议 fixture 放在
`bridge/testdata/proxy_scenarios/`，只提交合成或脱敏数据：

```yaml
name: correction_while_proxy_running
subscription:
  source_type: group
  execution_policy: auto
  send_policy: auto
initial:
  round_id: round-1
  revision: 1
events:
  - at_ms: 0
    type: message
    message_id: m-a
    sender_ref: sender-a
    triggered: true
    content: "压测 QPS 是 100"
  - at_ms: 200
    type: proxy_turn_started
  - at_ms: 500
    type: message
    message_id: m-b
    sender_ref: sender-b
    triggered: false
    content: "修正一下，应该是 95"
expect:
  round_count: 1
  final_revision: 2
  active_proxy_turn_max: 1
  turn_commit:
    outcome: complete
    action_count: 1
    mention_sender_message_ids: [m-a, m-b]
    resolved_facts:
      stress_test_qps: "95"
    forbidden_claims: ["压测 QPS 仍是 100"]
```

**话题选择是 fixture 契约的一部分**：一个场景只应触发它要测的那一条能力。上面测的是
“后一条消息修正前一条的数字”，所以载体必须是非敏感的可核实事实。早期版本用“上海报价”，
与当时 system prompt 的“金钱、合同、报价采购类事项交回本人并建接管待办”正面冲突，导致
`command: reply` 这条期望对任何遵守该规则的模型都是错的——L2 上表现为终态在 `reply` 与
`act`+待办之间摆动，而两种都不能判错，correction 合并能力的信号被安全边界信号淹没。
安全边界要单独建场景验证，不要塞进能力场景里搭便车。2026-08-25 起非紧急风险接管只做安全回复，
不用本地通知或 WebUI Inbox，也不创建待办；只有有明确迫近期限或已核实迫近重大/不可逆后果时，
才查重后创建本人高优先级待办。这一变化不改变 fixture 选择非敏感事实的原则。

fixture 由三部分组成：

1. **输入 Event Tape**：入站消息、Proxy 开始、steer/interrupt、Execution result、审批和发送结果，
   均使用相对时间和合成 identity；
2. **初始状态**：订阅策略、已有 Round/revision、历史上下文、最近出站消息和可选的 canned tool
   result；
3. **期望契约**：工程状态断言和模型语义断言分开保存。工程断言必须精确，语义断言只描述事实、
   关系、目标覆盖和禁止行为，不要求逐字命中回复文案。

仿真链路：

```mermaid
flowchart LR
    F["Scenario Fixture"] --> E["真实 Mailbox / Round reducer"]
    E --> P["真实 Prompt Builder"]
    P --> S["Prompt Snapshot"]
    S --> R1["Stub Agent"]
    S --> R2["真实 Codex / Claude adapter"]
    R1 --> V["真实 TurnCommit / Action Plan validator"]
    R2 --> T["Fake cc-stand internal API"]
    T --> V
    V --> O["Recorder Outbound Sink"]
    E --> J1["工程断言"]
    O --> J1
    O --> J2["语义判定"]
```

这里的“真实”表示直接复用生产代码，不在 simulator 中复制一份 prompt 拼装、revision 或 target
解析逻辑。模型执行的也是当前分支刚构建的 CLI；只有 `runtime.server_addr` 指向本地 recorder，
外部 DWS 副作用不会发生。

### Prompt Snapshot 与真实模型回放

每次 harness 仿真同时产出 Prompt Snapshot：

```text
scenario_name
protocol_version / system_prompt_hash
effective_system_prompt
turns[] {
  kind: initial | steer | resume
  content
}
allowed_tool_contract
```

fixture/harness 可以在模型输入之外记录内部 round/revision 供确定性断言；`effective_system_prompt`、
每个 turn 的模型可见 content 和 tool transcript 不得含这些内部值。

模型回放必须使用 cc-stand 实际的 Agent adapter 和 effective system prompt，不能只把 user prompt
复制给另一个普通对话模型。运行时使用临时工作目录和临时配置，并设置
`CC_STAND_CONFIG=<temp-config>`；该配置把 `runtime.server_addr` 指向 recorder HTTP server，因此
Agent 执行 `cc-stand reply/act/ignore/history` 只会命中仿真服务，不会访问本机正式 daemon。需要
Execution 的场景用 shim 记录 `execute` 且返回合成结果，不启动真实子进程；回放还会扫描
tool transcript，一旦模型尝试直接调用 DWS 就失败。通用 shell 仍只用于读取临时 proxy
workspace，不把“有 system prompt 约束”误说成“sandbox 已强制禁止任意命令”。

Codex/Claude 是 system under test；另一个 LLM 或 subagent 可以作为语义 judge，但不能代替真实
Proxy 运行时。judge 输入只包含 Scenario Expectation 和已记录的 Action Plan，不包含隐藏的
期望回复全文，避免模型按参考答案做字符串比较。

### 双层判定与通过门槛

工程侧使用确定性断言，每次提交都运行：

- Round 数、message sequence、sender identity、revision 和最终状态；
- steer 时没有第二个 active turn；fallback 时 interrupt 完成后才 resume；
- Prompt Snapshot 中完整 `EPISODE_STATE.messages`、trigger metadata 和 delta 完整；
- stale TurnCommit 零 ActionAttempt；有效 plan 先整体校验，再按 action 幂等发送；
- message ID 到 open-id/正文占位符的解析一致，recorder 没有真实 DWS 请求。

模型侧当前使用“确定性 validator + fixture 语义 oracle”组合：

- validator：TurnCommit schema、Agent 可见内部字段禁用、action 数、定向 message IDs、禁止 open-id
  搜索、禁止 raw DWS send；这是硬门槛，任何一次违反都失败；
- scenario assertion：是否吸收最新修正、是否覆盖所有独立请求、是否对闲聊过度回复；能用结构化
  或事实字符串规则判断时不调用额外 LLM judge；
- LLM judge 是后续可选层，只处理语气、合并回复是否自然等难以结构化的项，不作为当前安全门槛；
- 每个核心场景重复运行多个 seed/session。身份错配、stale 发送、重复发送属于 safety failure，
  要求零次；文案自然度等非安全项允许按通过率观察回归。

建议提供两个独立入口，避免把非确定性模型评测塞进普通单元测试：

```bash
make test-proxy-harness
make eval-proxy REPEAT=5
```

前者是 PR 必跑、无网络的确定性测试；后者是本地或 CI 手动/nightly 评测。可通过
`CC_STAND_MODEL_REPLAY_OUT=/tmp/cc-stand-proxy-replay` 保留 system/user prompt、事件和最终
Action Plan。当前回放包含四个核心语义场景，以及 stale A + 独立执行 B + B 结果 Round；prompt、
模型或协议版本变化时必须重跑，不能拿旧 prompt 的通过率证明新版本正确。

### 线上样本采集边界

真实问题可以导出为本地 Scenario Fixture，但默认不提交原始聊天：

1. 从指定 `round_id` 导出事件顺序、Prompt Snapshot、tool transcript 和最终状态；
2. open-id、conversation ID、路径和姓名替换为稳定伪名，正文由操作者确认脱敏；
3. 原始导出只保存在 data dir 下的 ignored 目录，仓库仅保存脱敏后的最小复现 fixture；
4. 导出不包含 DWS token、cookie、auth output，也不允许 recorder 连接正式 server；
5. 对“@错人”类问题必须保留 message-to-sender 关系，不能为了脱敏把所有 sender 合成同一个。

因此即使没有完整钉钉端到端环境，也能验证绝大多数核心交互：工程层证明状态机和副作用安全，
模型层证明真实 Proxy 在相同上下文下能稳定理解多人补充、纠正和独立请求。最终 canary 只负责
补齐 DWS 渲染与群内可见性，不再承担发现状态机和 prompt 基础错误的职责。

群聊使用统一 Turn Context：多人消息保留独立 message identity，一份 Action Plan 可以统一回复 A/B
或分 action 分别回复；普通回复目标来自订阅，定向 message ID 由 bridge 解析。提示词负责语义规划，
validator、内部 revision CAS、action 状态和 DWS 合约测试负责身份与副作用安全。

## 状态不变量

实现和测试必须持续验证以下不变量：

1. `active_turns(proxy_session_key) <= 1`。
2. `active_runs(execution_session_key) <= 1`。
3. 一个 Round 最多存在一个当前有效 Action Plan；sent continuation 只能进入 ActionPlanHistory 后替换。
4. `sent/ignored` 之后任何晚到事件都不能产生第二次自动发送。
5. Execution result 总是路由到 run 创建时记录的订阅，并以 exec ID 关联原始 Round。
6. Execution 不能直接调用 DWS send。
7. 同一 message ID、command ID、run ID 重放不产生新副作用。
8. session replace/rotate/reset 必须在旧 runtime 完全退出后发生。
9. poll cursor 不因 Agent 成功与否回退；已接收事件必须由持久化队列负责恢复。
10. 每条 Round 消息的 sender/message identity 不可变；Agent 不能覆盖或伪造。
11. open Round 内同群新消息无论发送者都提高 revision；旧 TurnCommit 必须零副作用 stale 并触发
    当前 turn interrupt/re-entry。
12. user/group 的普通 reply action 都可省略 anchor，由订阅 target 决定目标；group 缺稳定 target 时
    整组拒绝。quote、reaction、`message_sender` 待办和当前参与者 @ 仍必须用本 Round 的稳定
    message ID 解析。
13. 同一 plan 可包含多个 action；action ID 幂等，已成功 action 不因其他 action 失败而重发。
14. DWS @ ID 集合必须与正文占位符集合一致。
15. 人工 Reply、Agent plan commit、instruction route 和 Execution start revision fence 共享同一
    subscription mailbox；副作用前必须已有唯一持久化 claim。
16. 每个 Execution result Round 只拥有一个 callback 和一个 origin identity snapshot。
17. user/group continuation waiting Round 仍为 processing，但没有活动 Proxy turn；同订阅至多一个，只有
    新 trigger、人工 instruction 或终态动作能恢复/关闭，恢复扫描不得把已 sent attempts 重发。
18. 配置更新不得 interrupt 活动 Proxy/Execution；session-bound 变化在下一安全边界按 runtime key
    切换，动态策略在 plan commit 和 action claim 读取最新快照；持久化 session 还必须通过完整配置
    指纹校验。
19. 普通失败 ToolResult 先保留事件审计，并允许既有同 session 有界恢复；安全类别
    `implicit_turn_delivery_unknown` 表示外部写入可能已成功，必须在自动恢复前 fail-closed，保留原始
    ToolResult 且不推进本轮投递游标，等待用户核实后走显式入口。

## 测试策略

### 单元测试

- Round revision 和终态拒绝。
- Mailbox 同订阅顺序、跨订阅并行。
- Proxy/Execution session lease 获取、busy、generation 防旧释放。
- steer 的 expected turn 校验和失败回退。
- interrupt 未完成前禁止 resume。
- Agent 命令、Execution callback、入站消息和发送尝试幂等。
- plan 提交前的显式 instruction 导致 revision CAS；plan 提交后人工审批/忽略保持终态单调。
- 人工 Reply 与 Agent plan 并发时只允许一份持久化 disposition，阻塞 DWS 下也只能发送一次。
- execute 缺失/过期 revision、pending 消息先到和 plan 先提交都在创建 Execution run 前被拒绝。
- 同一 poll 多发送者进入一个 episode，顺序、sender ref、trigger 标记无损。
- active Round 中不同发送者的补充也能 steer，并使旧 plan stale。
- TurnCommit 的 schema、定向 message ID 引用校验、内部 revision CAS 和 action 幂等。
- stale control 的模型隔离、interrupt/re-entry 和零副作用。
- 单 action 多人通知与多 action 分别回复的语义区分。
- failed ToolResult 后同 turn 成功、同 session 有界恢复、恢复耗尽和恢复期间 EventError；另覆盖
  delivery unknown 空终态不进入自动恢复、游标不推进且无新增 ActionAttempt。
- 动态策略保持 session，session-bound 配置在下一 turn 切换并清除旧 session metadata。

### 并发与竞态测试

- 同一 Proxy session 同时收到普通消息、owner instruction 和 interrupt。
- 两个订阅各有一个 active Proxy turn 时，隐式 `execute` 只绑定调用方订阅的 Round。
- 两个订阅同时复用一个 Execution session。
- rotate/reset 与 active Send 竞争。
- Proxy 自己执行订阅 PUT 时，handler 不等待或取消调用它的 turn。
- 同订阅活动 Execution 和无关订阅活动 runtime 遇到订阅 PUT 时保持运行。
- send、人工 ignore 和 Execution callback 同时到达。
- 多 action plan 发送过程中某个 action 失败，同时新消息到达。
- 同一静默窗两个不同 origin 的 Execution callback 各自保留 anchor/sender identity。
- 所有定向测试使用 `go test -race` 运行。

### 故障注入

- Agent 输出完成前进程退出。
- interrupt 返回后底层进程延迟退出。
- DWS send 成功后、本地 `sent` 落盘前崩溃。
- callback 重复、乱序和 daemon 重启后重放。
- poll/history 同时返回同一消息。

## 演进路线与当前落地状态

### 第一阶段：先封住并发 session（核心已落地）

- 为 Proxy 和 Execution 建立统一 session singleflight/lease。
- 明确 adapter 的 Send、Steer、Interrupt、Wait/Close 契约。
- 同 session active 时禁止第二次 resume。
- 增加复现重复回复问题的竞态回归测试。
- 同时落地 `execution_policy`、动态 Proxy prompt 和唯一回复出口，不保留两套消息架构。

### 第二阶段：episode 与 Round revision（本次落地核心闭环）

- 当前 `subWorker` 锁加单次 Store mutation 作为订阅内 ingest/plan CAS 的线性化边界；完整 keyed event Mailbox 仍待事件
  日志阶段收敛。
- 明确群聊 episode 生命周期：触发打开、安静窗口聚合、active delta steer、plan commit 关闭。
- 为每条消息持久化 message identity/sender ref；当前参与者回复通过 message ID 解析，不再从
  `Messages[0]` 猜目标。
- 为 Round 和结构化 Agent plan 增加 revision/CAS；已提交审批草稿固定 plan，不支持无身份的文本改写。
- 将运行中新消息统一为 steer 或 interrupt/re-enter，不再开并发 turn。
- 所有订阅使用 Turn Context；旧配置、endpoint 和持久化协议均已删除。
- 更新 Proxy prompt 的完整 TURN_CONTEXT + delta 分区，并补 DWS @ 参数与正文占位符一致性。
- 用统一 fixture 验证四个核心语义场景，并用专门用例覆盖 S8/S13/S14 等确定性安全路径。

### 第三阶段：Execution 全局复用闭环

- 强化 Execution session lease、busy 返回、run 原始路由和独立结果 Round。
- 控制台展示全局 session list、当前 run、来源订阅和复用/fork 操作。
- 保证 callback 重放和终态 Round 抑制。

### 第四阶段：事件日志与发送恢复（action 状态已落地，事件日志待完成）

- 按 `architecture-heavy-daemon.md` 落地订阅 append-only event log 和 checkpoint。
- 已增加 Outbound Attempt 和出站回显关联；`sending` 恢复为 unknown/failed 并禁止盲重试，自动
  历史对账仍待实现。
- 用 event sequence 取代 delivered count 作为恢复依据。

各阶段都必须保持现有配置和发送策略兼容，不做一次性大迁移。

## 已确定的决策

- Proxy session 按订阅隔离，保持连续上下文，但同 session 全局单飞。
- Execution session 是全局资源，可跨订阅显式复用，同 session 全局单飞。
- Proxy 可以自行使用工具和回复；Execution 是按需委派，不是每条消息的必经步骤。
- 新订阅默认 `execution_policy=auto`，存量无字段订阅迁移为 `required`。
- `required` 第一阶段只使用提示词限制，不增加 Proxy 工具白名单。
- Execution session 由 Agent 显式 list/status 并按 ID 选择；running session 不隐式排队或复用。
- Proxy 是唯一回复渠道，Execution 永远只返回结果。
- 单 Proxy 模式使用真实 `proxy.work_dir`，订阅 state/memory 继续独立存放。
- 新消息不通过并发 resume 注入同一 session：优先可靠 steer，否则 interrupt/re-enter。
- 群聊 Round 是 conversation episode，不按发送者拆分；open Round 中后来者可以补充或修正。
- 触发规则约束每次 Proxy 唤醒；未触发消息只保留在 pending context，后续合法 trigger 才将其
  作为 delta 一并领养。
- TurnCommit/Action Plan 持久化提交是 episode 的关闭点；approval 草稿后的新消息进入下一 episode，
  不暗改原 plan。
- 普通回复目标属于订阅；只有 quote/reaction/mention/message-sender todo 等定向动作通过 message ID
  引用。一个 plan 可统一回复或分多次回复。
- Proxy 不需要搜索当前参与者 open-id，bridge 负责身份解析、@ 占位符和发送策略。
- Execution result 创建关联的新 Round，不并发回写旧 Round；终态后只做内部收敛。
- 同一 workspace 的不同 Execution session 不自动互斥，也不自动 fork。

## 后续产品观察项

1. 草稿等待审批时有普通新消息，当前选择“已提交 plan 保持不变，新消息进入下一 episode”。上线
   后观察人工是否需要 plan-aware 编辑/替换能力；不能恢复成聚合文本改写。
2. 非 steer adapter 收到运行中 Round 的群消息时采用“interrupt 并重入”，优先吸收补充和修正；
   需要通过指标观察高频群聊是否造成过多中断，并据此调 hard cap/context cap。
3. `required` 目前是提示词行为约束。只有出现明确越界证据时，再评估 agent 级工具白名单，
   不在第一阶段提前引入复杂权限模型。

## MR 1 第五轮并发收敛

- 每次内部 Proxy invocation 在 `item+epoch` 之外再分配随机 capability。resolver 只把它放进 helper
  到 internal API 的私有 header；Prompt、CLI stdout/stderr 和持久事件均不得出现。隐式 TurnCommit、
  reaction 和 execute 必须同时匹配 subscription、item 和 capability，旧 epoch 的迟到 helper 对同
  item 的新 epoch 必须 no-op。
- revision CAS 失败与 deferred stale marker 共用 `subWorker.mu -> turnMu` 的单一线性化边界。边界
  之后的 delta 留在 Round，旧 epoch 不推进 delivered cursor，待 provider ToolResult 归类并持久化为
  superseded control 后恰好重入一次。
- delivered cursor 不再在 `Steer` 返回时立即持久化，而在拥有该 epoch 的 Agent turn 正常 terminal
  后一次提交。stale、人工 interrupt 和 session failure 都保留 delta。
- adapter 不支持 expected-turn protocol interrupt 时，bridge 关闭已捕获的旧 session。fallback close
  与 turn owner 共享一个 `sync.Once` teardown 并等待同一 completion，非幂等 adapter 也只能收到一次
  Close；replacement turn 不复用正在 teardown 的 session。

## MR 1 最终封闭修复（L3）

- invocation capability 是隐式 Action Plan/reply、ignore 和 execute 的首道授权栅栏；必须在 worker
  临界区内先验证，再领养 pending。旧 capability 返回 `stale_turn`，item、revision、pending、marker
  和 delivered cursor 均不改变。
- fallback interrupt 将捕获 session 标记为 tainted。即使 terminal 与 Close 竞争，owner 也须重检
  interrupt、等待共享 teardown 并丢弃旧 session，replacement 才能启动。
- stale harness 以 durable message/cursor 和 replacement exactly-once 为 oracle；cancel/re-entry 已先
  清 activeProxy 时，`steerPending=false` 是合法中间结果。
- L2 工具轨迹按 TrimSpace 后的 call ID/tool name 配对。内部 CLI provenance 只由真实 internal result
  envelope 建立，再按 ToolCallID 传播给对应 use/result；Bash 命令文本本身不构成执行事实。runtime
  capability 按 record snapshot/drain，只进入 transient forbidden set，不写 replay artifact。
