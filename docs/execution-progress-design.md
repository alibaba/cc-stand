# Execution 长任务对话与进度设计

> 状态：第二阶段已落地。工程侧保证快速持久受理、心跳租约、可中断/切换、结构化
> `milestone` / `input_required`、完成/失败/超时回投和重启恢复。简短承接与阶段事件是否对外可见
> 仍由 Proxy 决定，不把模型表现误写成 bridge 的确定性保证。

## 背景

`execute --detach` 让 Proxy 可以立即结束当前 turn，Execution 在后台继续运行。这个模型避免
Proxy 被长任务占住，但也带来一段用户可见的静默期：任务完成前，原始 streaming event 只进入
InboxItem event 和控制台；只有完成或失败 callback 会创建新的结果 Round 并再次唤醒 Proxy。

真实群聊暴露过两类问题：

1. Proxy 为了显得主动，可能把“后台进程已提交”说成“我会持续监控、卡住会自动发现”；当前
   runtime 没有对应 watchdog 或定时汇报能力，这属于无证据承诺。
2. 直接把 thinking、tool use 或日志推到群里虽然看似有进度，但它们没有稳定的用户语义、
   `exec_id` 归属、限频和终态栅栏，容易泄露内部轨迹、刷屏，或在任务已经完成后才发出过期进度。

可借鉴的体验节奏是“及时确认、关键里程碑、最终结果”，不能照搬“Execution/模型直接调用消息
工具”的实现。cc-stand 继续由 Proxy 决定是否回复、如何表达和 @谁，由 bridge 校验 Action Plan、
发送策略和 durable Outbound Action。

## 当前实现与对话契约

当前数据流：

```text
Proxy execute --detach
        |
        +-- bridge 同步持久化 run + exec_id，并先注册无 PID 启动登记 lease
        +-- 启动受控 child；child 在 Agent 启动前自登记 PID，并周期续租
        +-- 命令立即返回 accepted，Proxy 发送承接回复
        |
Execution streaming events --写入--> InboxItem.Events / Web 控制台
        |
        +-- milestone / input_required -> 独立 Progress Round -> Proxy
        |
        +-- completed / failed callback，或 bridge 管理 lease 丢失
                    |
                    v
             独立结果 Round -> Proxy -> TurnCommit -> Action Attempt
```

当前实现不新增 Execution 发送通道：

- 短任务由 Proxy 在当前 turn 直接得到结果时，不额外发送“收到”。
- 后台任务由 `execute --detach` 先完成本地持久受理，而不是等待底层 Agent 真正跑起来。返回
  `accepted + exec_id + session_id` 后，Proxy 必须立即发送简短承接，说明“收到、准备做
  什么、结果出来后同步”；不能声称任务健康或某一步已完成。
- `/execute/start` 本身失败时不启动 child，也不能发送承接；child 启动或运行失败则作为 failed result
  回投 Proxy。
- streaming thinking/tool/text 只作为内部运行轨迹和控制台可观察性，不是用户进度，也不能直接
  复制到群聊。
- 用户追问时，Proxy 先查询 `execution status/history`。`running` 只表示 registry 尚未记录终态，
  不证明进程健康、没有卡死或已经完成某个里程碑。
- 用户要求停止、任务卡住或需要换线时，Proxy 用 `execution interrupt <session_id>` 只终止指定
  Execution run。该动作不会把 origin inbox item 置为用户中断，也不会打断当前 Proxy turn 或同一
  item 下的其他 Execution。停止后干净重做用 `execute --new`；仅在旧 turn 已终止且确实需要继承其
  已持久化上下文时使用 `--fork`，不得直接 `--id` 续跑刚超时或状态不明的 session。
- 普通 run 没有默认总 deadline，旧 `options.timeout_mins` 忽略。未登记进程的启动 lease
  为 30 秒；登记后用可续租的心跳 lease。失联只产生一个 failed result，并有界关闭受控进程。
- PID 登记后同时进入短 heartbeat lease；child 周期续租，连续失败退出后 bridge 也会在 lease 到期时
  收敛为 failed，不依赖最长总 deadline。前台 CLI 同样登记并续租。
- 没有 completion、failure、timeout、milestone 或其他可验证证据时，Proxy 如实说明只能确认仍在运行；不得
  承诺定时汇报、阶段级卡死判断或持续监控。
- 完成、失败和超时都创建独立结果 Round，由 Proxy 基于证据给最终结论。
- Execution 可以用 `cc-stand progress` 提交结构化事实。普通 `milestone` 只用于新的已验证阶段结论；
  `input_required` 只用于缺少信息或必须由用户决策、无法安全继续的阻塞点。两者都只创建内部
  Progress Round，不能直接调用 DWS 或形成外部消息。
- `input_required` 被 bridge 接受后，Execution 必须立即停止当前 run；terminal callback 不创建结果
  Round，而是把原 session 置为 `waiting_input`。Proxy 询问用户，用户补充后用同一个 `session_id`
  启动新 run，底层 agent resume 原 session。CLI 对 accepted、幂等 duplicate 和已等待状态统一返回
  `control=stop`，避免重试使 Execution 继续执行；不得为了恢复输入另开 session。
- ephemeral Execution 没有可恢复的 session registry，因此不能提交 `input_required`；bridge 返回
  `status=unsupported + control=stop`，不创建 Progress Round。需要等待用户输入的任务必须使用具名
  或自动创建的持久 session。

### Execution 提示词分层

Execution 的稳定角色、发送边界、结构化 progress 协议、工作目录、memory 目录和最终
`execution_rules` 属于 system prompt。对明确支持该注入方式的 `claudecode`、`codex`、`hermes`、`opencode`、`openclaw` 和 `qoder`
适配器，逐轮 user prompt 先给出一段有界辅助上下文和从属 history hint，最后**直接以本次 task 的纯文本
收尾**，不再包装成 `{"task": ...}` JSON，也不添加任务标签：

- 最近聊天快照：从本地 subscription message store 读取最近消息，再补入尚未落到 message store 的
  当前 Round，按稳定消息 ID 去重后最多保留 10 条；每条正文最多 800 个 rune。所有模式都显示每条消息的
  发送人；缺失时明确显示“未知发送人”。每条正文逐行放在 Markdown 引用块中，不能用正文中的标题或列表
  伪装成 prompt 的新 task/约束段。背景与授权边界保留在 Execution system prompt，不在 user prompt 的
  最近聊天段重复解释。
- 按需历史提示：不再使用与 task/最近聊天同级的标题，只在 prompt 末尾用 Markdown hint 给出可复制的
  `cc-stand history <subscription_id> --limit 20` 只读命令。hint 明确说明这是 cc-stand 的哪个订阅，订阅
  名称来自当前配置，命令中的 ID 来自运行时 `sub.ID`。命令只读本地 store，不在 prompt 构造阶段发起
  DWS 查询。

快照为空时省略快照段，但仍在 task 前保留 history hint，避免用“上次”“当前事项”等关键词启发式猜测
是否需要上下文。这样模型先读背景和按需入口，最后得到保持原样、不会被 JSON 转义的权威 task。

这次变更同时更新了 Claude 的 Execution system/user prompt。inline Execution 由已有完整 system-prompt
fingerprint 自动轮换；具名 Execution 的独立 prompt contract 从 `v1` 升级到 `v2`。已有 `v1` 命名
session 下次使用时保留 cc-stand session 记录，但不恢复旧的 provider context，而是按 `v2` fresh start；
`v1` source 也不能直接 fork。旧 `v1` provider session ID 仍可只读解码用于状态展示，但不会被当作
`v2` resume ID。Claude Proxy 的 adapter prompt-delivery contract 未变，不因本次 Execution-only 改动轮换。

`loopat` 和未知自定义适配器当前不能保证 system prompt 生效，因此继续在 user prompt
中携带完整角色边界、progress 协议、路径和 `execution_rules` 作为失败关闭的兼容层；该兼容层也使用
纯文本 Markdown，不再引入第二套 JSON task envelope。新增或修改 agent 的 system prompt 能力时，
必须同时更新这条分流并按 L2 回放验证；不能仅凭配置存在 `system_prompt` 字段就删除 user prompt 兜底。

## 结构化进度协议

Execution 只能提交结构化事实事件，不能发送消息。模型可见的调用面只包含事件类型和事实内容：

```bash
cc-stand progress --kind milestone --summary "已复现问题，确认重复发送发生在远端成功但本地未记账的窗口"
cc-stand progress --kind input_required --summary "请确认目标环境是预发还是正式"
```

默认由 Execution harness 注入 `item_id`、`exec_id` 和 `session_id` 环境。已有 OpenClaw Gateway 的
工具进程不能继承新 ACP child 的环境，因此每次执行返回的 prompt 还包含完整 CLI 路径、
`CC_STAND_CONFIG`、实际 `CC_STAND_ADDR` 以及业务 `progress --session-id <session_id>` 调用示例。
完整环境仍走原入口；无执行身份环境时，bridge 从已有 `executionProcesses` 中唯一定位这个业务
session 的活动 lease，再执行原来的终态、sequence 和幂等校验。包含尚未登记 PID 的 lease 与
ephemeral 执行；不新增表。无匹配或多个匹配都报错；部分 item/exec 环境和显式过期身份不能通过
session ID 获得新租约。新进程不继承 Proxy 身份或 owner-control token，也不读取 Proxy context file。

三个新 ACP adapter 使用独立 `acp-bridge-prompt/v1` contract；旧具名记录保留业务 session ID，
下次执行 fresh start provider context。跨 provider 和旧 Hermes one-shot 的 ID 不拿来 load。

`sequence` 由 bridge 在持久化临界区内原子分配；`occurred_at` 使用 bridge 接收时间。模型只使用
已经给出的业务 session ID，不查找内部 item/exec ID，也不维护计数器。bridge 最终
持久化的事件 envelope 为：

```json
{
  "exec_id": "exec-example",
  "item_id": "round-example",
  "session_id": "execution-session-example",
  "sequence": 4,
  "kind": "milestone",
  "summary": "已复现问题，确认重复发送发生在远端成功但本地未记账的窗口",
  "occurred_at": "2026-07-16T22:30:00+08:00"
}
```

第一版 `kind` 只有：

- `milestone`：出现了新的、已验证的阶段结论；
- `input_required`：Execution 无法继续，需要用户补充或确认；
- `completed` / `failed` / `cancelled` 不复用 progress envelope，继续走现有 result callback 终态语义。

`heartbeat` 是内部存活/取消信号，不进入 Proxy 群聊进度。任务接收确认由 bridge 的启动状态产生，
不要求 Execution 自报 `accepted`。

为兼容已启动的旧 Execution turn，内部 API 仍接受显式正 `sequence`；新提示词和标准 CLI 调用不再
要求该参数。未提供 `sequence` 时，相同 `kind + summary` 的紧邻重试返回 `duplicate`，不会分配新序号
或产生新副作用；内容变化时才分配下一个序号。

## 处理链路

```text
Execution
  -> 提交结构化 progress event
  -> bridge 校验 exec identity / terminal state，并原子分配 durable sequence
  -> 同 exec 的普通 milestone 限频；尚在 queued 时窗口内 latest-wins
  -> 创建独立 Progress Round，不 steer 到正在处理其他输入的 Proxy turn
  -> Proxy 结合 origin snapshot 与当前群聊上下文决定 ignore 或 Action Plan
  -> bridge 在 plan commit 时再次检查 progress 仍为最新且 execution 未终态
  -> send_policy / durable Outbound Action / DWS
```

Progress Round 沿用 Execution Result Round 的 origin message identity 和订阅内串行机制，但必须
显式区分 `progress` 与 `final`。不能把 progress 填进普通 `Result` 后假装“执行完成”。

Progress Round 的 currentness 检查、Action Plan 持久化和 `auto` / `always` 自动发送与
execution completion 共用同一把终态栅栏锁。若 completion 或用户终局先发生，plan commit 必须把
尚未终态的 Progress Round 收敛为 `superseded`，返回 `already_superseded`，且不得留下
`ReplyDraft`、`ActionPlan` 或 pending `ActionAttempt`。若 plan 先取得栅栏，则完成本次提交及自动
发送后才允许 completion 继续收敛 origin；不能先持久化 plan、再因 stale 发送失败而回落成待审批。
审批模式只在 plan commit 时持有栅栏；后续 approval 会再次取得同一栅栏并检查 currentness。

## 状态归属与不变量

| 状态或决策 | Owner |
| --- | --- |
| raw thinking/tool/text event | agent adapter / bridge event store |
| `exec_id`、origin、管理 lease、可选显式 deadline、运行终态 | bridge |
| 哪个阶段事实值得上报 | Execution 通过结构化事件提议 |
| 是否对群可见、内容、anchor、@对象 | Proxy |
| revision、stale/terminal fence、限频和合并 | bridge |
| 审批、发送和 unknown 对账 | Action Plan / Action Attempt |

必须持续满足：

1. Execution 永远不能调用 DWS、`reply`、`act` 或 `notify` 形成外部消息。
2. 进度唯一键至少是 `(exec_id, sequence)`；bridge 在同一持久化临界区内为每个 exec 分配单调递增
   sequence。相同事实的紧邻重试以及兼容请求中的重复或倒退 sequence 都无新副作用。
3. 同一 exec 终态后，任何迟到 progress 都被丢弃；completion/failure/cancelled 高于普通 milestone。
4. completion、timeout、interrupt 和 restart recovery 必须对 `exec_id` 做一次性终态 CAS；只能有一个
   路径创建结果 Round。
5. 同一 origin 的多个 execution 按 `exec_id` 分别登记 PID/watchdog；完成一个不能清除另一个。
6. 普通 milestone 最多每分钟形成一个已开始处理的可见轮次；尚在 queued 时新 sequence 原子
   supersede 旧轮次并 latest-wins，已经 processing 时新事件只推进 durable sequence 而不再唤醒
   Proxy。`input_required` 绕过普通节流；一旦 accepted，后续 progress 返回 `waiting_input`。
7. 原始 Round 已被用户终局关闭或 execution 已中断时，progress 只保留审计，不创建 Proxy Round。
8. Progress Round 不打断或 steer 正在处理其他输入的 Proxy turn，按订阅 mailbox 排队。
9. Progress Action Plan 提交时再次验证 event 仍是该 exec 的最新可见进度；过期计划零发送。
10. raw thinking、工具输入、完整日志和 secret 不得进入 progress summary。
11. 用户可见进度仍使用 Action Plan 和 durable Action Attempt；DWS 结果未知时不盲目重试。

## 为什么不直接复用 raw event 发群

- `EventThinking` 是模型内部过程，不保证是已验证事实。
- `EventToolUse` 只说明调用开始，不说明成功；工具输入还可能包含路径、参数或敏感信息。
- 当前 execute event callback 没有把 `exec_id` 写入 `EventRecord`，同一 origin 多 execution 时无法
  稳定归属。
- Web 控制台按运行轨迹展示事件是合理的，群聊需要的是经过事实筛选和身份校验的对话动作。

因此 raw event 继续服务调试和控制台，结构化 milestone 另行进入 Progress Round；两者不能互换。

## 失败模式与取舍

- **很快完成**：回执可能紧挨最终结果。当前依靠 Proxy 对短任务不拆 Execution；后续可以在
  bridge 对 accepted 回执做短 debounce，但不能让最终结果等待回执。
- **status=running 但无事件**：只能如实报告“尚无终态”；静默诊断不终止任务，心跳正常也不等于业务有进展。
- **child 崩溃或 callback 丢失**：bridge 在管理 lease 过期后关闭进程并回投失联结果；正常
  callback 与 watchdog 竞争时由 `exec_id` CAS 保证恰一个终态。child 对已选定的成功或失败 terminal
  payload 原样在终态投递预算内重试，不能把“成功结果回调暂时失败”改写成“任务执行失败”。
  terminal 持久化确认前继续 heartbeat 续租；非终态 event 上报使用短 deadline，不能反向卡住 Agent
  事件消费和 terminal callback。内存中的 terminal claim 不等于完成，只有 origin active exec 已持久移除
  或结果 Round 已落盘后，续租才返回 `already_finished`。watchdog 按 lease generation 校验，已失效的
  旧 timer 不能误杀新 lease。
- **Proxy 主动切换 session**：先按 session 对 active `exec_id` 做终态 CAS 并中断对应 PID，再把
  cancelled failure 回投 Proxy；软中断后仍存活的进程在宽限期后强制终止。随后用 `--new` 启动干净
  session，只有旧 turn 已终止且确实需要继承上下文时才用 `--fork`。并行 run 以各自 `exec_id`
  隔离，不复用 inbox 级 interrupt。
- **daemon 重启**：恢复阶段清除 origin 的 active exec、把 registry running run 置 failed，并创建
  独立失败结果 Round；已有承接 plan 的 sent 状态不被改写。旧 child 的下一次 PID 续租会得到
  `already_finished`，先取消 Agent session，再触发 child 进程级退出栅栏；即使 backend 忽略
  context，也不能继续占住旧 session 或写回旧结果。短暂续租失败允许连续重试，避免一次网络抖动
  误杀健康任务。
- **进度到达时 Proxy 正忙**：排队，不把 progress steer 进不相关 episode；同一 exec 的 queued
  milestone 由最新 sequence 替换。completion 与 Progress Action Plan 发送共用终态栅栏：谁先取得
  发送线性化点谁生效，终态先到时未发送进度变为 superseded、零外部副作用。
- **过期进度计划误入待审批**：`auto` / `always` 下不能在 currentness 检查前持久化草稿。若 progress
  已因 completion、用户终局或更新轮次失效，提交直接返回 `already_superseded`；通用的
  “有 ReplyDraft 且未发送则保留 draft”兜底不得复活该轮次。
- **input_required 后重启**：origin 上的 progress cursor、等待状态和确定 ID 的 Progress Round 已持久化；
  恢复阶段把对应 registry run 收敛为 `waiting_input`，不误造 failed Result Round，并在 HTTP server
  可接收内部命令后重新激活 queued Progress Round。
- **input_required 后恢复同一 session**：新 run 的受理与旧问题轮次的失效共用 progress fence；bridge
  在同一次持久化提交中清除旧 `waiting_input` 并 supersede 尚未发送的旧问题。恢复后再审批旧草稿
  必须得到 stale/terminal 结果，不能形成外部发送。
- **completion 后、Proxy 唤醒前重启**：origin 终态和确定 ID 的结果 Round 在同一次 state commit 中
  落盘；进程不能观察到“origin 已完成但结果仍只在 worker 内存”的状态。尚未开始 Proxy turn 的
  queued result Round 会在 HTTP server 已可接收内部工具调用后自动重新入队；已经 processing 的
  不确定轮次仍按保守恢复处理，避免重放未知副作用。queued Progress Round 同样从持久状态恢复，
  不依赖 worker 内存队列。
- **平台不能更新消息**：先接受少量新消息；由 bridge 限频和 Proxy 合并控制噪声，不假设存在状态卡
  更新 API。

## 验证等级与场景

该能力属于 L2 模型约定与副作用路由变更，提交前同时执行 L1 确定性测试和 L2 production-adapter replay；
只有明确授权真实群发送时才执行 L3。

基础生命周期与承接至少验证：

- prompt 明确“先执行后回执”、短任务不单发 ack、无 watchdog/定时汇报能力；
- Execution prompt 明确禁止外部进度发送；
- 真实模型回放中，`execute --detach` 返回 accepted 后立即生成简短承接，不声称已完成或健康运行；
- 用户追问 `running` 任务时，只陈述可验证状态。
- 兼容调用方显式指定 deadline 时，fake 长任务到期恰好产生一个失败结果；迟到 completion 不产生第二条结果。
- child 尚未登记 PID 就退出或卡住时，无 PID 启动登记 lease 仍能收敛；超时结果落盘失败会退避重试。
- detached child 在启动 Agent 前先自登记 PID；续租发现 server 已恢复并关闭该 exec 时会触发进程级
  退出栅栏；单次续租失败不会误杀健康任务。
- session interrupt 只停止选定 run；进程忽略软中断时会在宽限期后强制终止，其他 run 不受影响。
- completion 返回前，origin active 状态与确定 ID 的结果 Round 已原子落盘；故障重试不产生重复 Round。
- terminal callback 暂时失败时只重试同一 payload，成功结果不会降级成 failure；queued 结果 Round
  在 activation 前重启后仍会自动进入 Proxy mailbox。
- 同一 item 两个 exec 的 PID、active state 和 completion 互不干扰。
- 重启恢复同时收敛 item、session registry 和 Proxy failure result。

结构化 progress 覆盖：

- 连续和并发 milestone 的 sequence 原子分配、相同事实重试，以及兼容请求中的重复/倒序 sequence；
- 同窗口 queued milestone latest-wins、processing milestone 限频；
- progress 排队期间先到 completion；
- progress plan 提交与 completion/new message 竞争；
- cancelled/sent/ignored 后迟到 progress；
- daemon 重启恢复；
- input_required 后禁止继续 progress、session 进入 waiting_input、同 session 恢复；
- L3 测试群只出现受限的可见进度和一个最终结论，且本地 plan/action 状态与群内结果一致。

L2 使用 `TestExecutionProgressModelReplay` 作为可重复的 production-adapter gate：真实 Codex
Execution 通过编译出的 `cc-stand progress` 提交 `input_required`，bridge 持久化等待状态并生成
Progress Round，随后真实 Codex Proxy 基于生产提示词生成 Action Plan。测试固定使用
`send_policy=approval`，因此不会触发真实钉钉发送，并自动断言：Execution 收到 `control=stop` 后停止、
session 进入 `waiting_input`、Proxy 只引用 origin message ID、询问缺失信息且不泄露内部标识。

```bash
CC_STAND_MODEL_REPLAY=1 \
CC_STAND_MODEL_REPLAY_OUT=/path/to/redacted-artifacts \
go test ./bridge -run '^TestExecutionProgressModelReplay$' -count=1 -v
```

回放记录包含合成输入、结构化 progress、durable session/round 状态、Proxy Action Plan 和工具事件；
不得写入真实聊天、员工 open-id、凭据或本机业务配置。

## 代码索引

- `bridge/prompts.go`：Proxy/Execution 对话契约与 Progress Round 模型上下文。
- `bridge/execution_progress.go`：progress 校验、sequence、限频、等待状态和终态检查。
- `cmd/cc-stand/action.go`：detached Execution runner 和 event/result callback。
- `bridge/engine.go`：Execution event 持久化与 completion 路由。
- `bridge/worker.go`：Execution Result Round 与订阅内 Proxy 串行。
- `bridge/action_plan_engine.go`：最终回复的 revision、action 和 durable send fence。
- `bridge/execution_progress_model_replay_test.go`：真实 Execution/Proxy 适配器的 L2 协议回放。
- `web/`：raw execution event 的控制台展示。
