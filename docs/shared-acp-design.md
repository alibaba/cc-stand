# 共用 ACP 会话与订阅上下文

状态：已实现，四个 provider 已通过 L2；OpenClaw 另完成一次本人钉钉 L3 验证。Hermes、OpenCode、OpenClaw 和 Qoder 各保留一个 AgentType，
角色继续由 bridge 配置。生产主路径分别是 `hermes acp`、`opencode acp`、`openclaw acp`、
`qodercli --acp`，共用现有 acp-go-sdk，不引入通用 gateway。

千问办公 `qwenwork` 已评估 CN 内置 ACP，但实测 job/device token 无法完成 ACP 会话认证，
因此当前使用原生 stream-json。具体缺口、凭据刷新和重新评估条件见
[千问办公 adapter](qwenwork-provider-design.md)，不向共享 ACP transport 引入该产品的认证状态。
原四个 provider 的历史 L2 证据不覆盖新增 adapter，新增验证见其独立记录。

## 所有权与边界

流式展示与持久化的背压由 [turn 消费设计](agent-stream-backpressure-design.md) 治理：
bridge 有界合并纯文本，工具、权限和终态保持顺序并先提交前序输出；SDK 和 adapter 队列
容量不变。SDK logger 只转发固定的 `notification_queue_overflow` 原因及整数 capacity/queued，
不转发原始消息、异常 payload 或附加日志上下文。其他安全错误分类沿用原机制；不能把
所有 `connection closed` 都归因于溢出，也不据此重放已执行任务。

initialize 的一次重试与 bridge 的 prompt 500 原会话恢复见
[ACP 有界重试设计](acp-bounded-retry-design.md)。前者限于握手，后者由 Round 持久额度、
当前 turn 身份和业务动作状态约束；transport 不重放已投递的任务。

`agent/acpsession` 从现有 Qoder 抽取进程、握手、new/resume/load、事件、权限、取消、关闭和分页。
provider adapter 只提供启动命令、环境、模型/模式、提示词承载和必要的会话 metadata。
Qoder 原生注入 system prompt；其他 provider 由共享会话在连接的首次 prompt 前置 bridge 原文。
bridge 继续拥有订阅、Proxy/Execution、执行租约、Action Plan 和发送策略。

new/resume/load/fork 各自只使用本次响应的模型配置目录，不能把其他会话的目录混入配置。
恢复时优先使用 provider 宣告的 session/resume，否则使用 session/load；这延续 Qoder 原来的选择。
同一会话只允许一个 prompt；load 历史重放不能成为新轮次输出。空 ID、null 恢复响应或能力缺失都报错，
不静默 session/new。resume/load 已返回成功、但后续 set_model、set_config_option 或 set_mode 失败，或 prompt 以
`stop_reason=refusal` 结束且没有任何 agent 文本、思考或工具时，请求的 session 并未绑定；
该失败带阶段名，并走既有 missing-resume 的一次新会话重试。无论恢复准备在 StartSession
还是惰性 Send 中失败，bridge 都先清除持久化恢复 ID，再有界启动新会话；已投递后的审计失败、
人工中断和已消费 ACP prompt 恢复额度的 Round 不进入惰性 Send 的清 ID 路径。详见
[未绑定的 ACP 恢复](acp-unrestored-session.md)。Prompt 发送后断连不得自动重放。
取消优先等待 ACP prompt 返回 cancelled；不响应取消时关闭该连接后再重建，避免尾部事件串入后继轮。
初始化、会话准备和进程回收必须有界，放弃回收沿用 core leak registry。
事件背压不持有取消控制锁：`sendMu` 串行化 Send 与终态交接，`turnMu` 只保护当前轮次身份和
cancel 写入。client 的更新锁继续保证工具配对、文本与终态顺序；等待它或等待消费者时不能持有
`turnMu`。无消费者或断连时，Interrupt 仍能走已有 3 秒超时关闭路径，以 session context 取消唤醒
阻塞生产者。终态入队并清理轮次之前不接受后继 Send，捕获的旧取消不能影响新轮。

Hermes 自动权限只选择单次允许；不实现尚未可靠验证的 steer。

Hermes 旧 one-shot session 不续接，使用新 ACP 会话，bridge 的订阅记忆和消息历史保留。
外部会话列表只接纳 exact-cwd；未知运行状态保持 unknown，不添加进程扫描或抢占，
也不假定 ACP 会拒绝另一客户端尚未退出的会话。
ACP session/list 不提供消息总数，OpenCode 列表不再另查本地 SQLite 补数；共用类型的 MessageCount
保持默认值（计数不可用），不能把它解释为远端空会话。
子进程 Env 的 nil 表示继承，显式空切片表示空环境；client 保留独立快照，terminal 使用同一基础环境。
OpenCode 原生删除命令使用与 ACP 相同的配置快照和环境，避免删除时误落入默认 profile。

## Antigravity

使用 [官方 `agy acp`](https://antigravity.google/docs/cli/acp/) 的 ACP v1 stdio 接口，复用
`acp-go-sdk` 和 `agent/acpsession`。CLI 负责登录、原生会话和工具执行。适配器在切换目录前
解析 `options.agy_bin`，不拼接 shell 参数。进程和 session 使用相同的绝对工作目录。连接首轮
前置 bridge 原始提示词。Execution 复用连接，Proxy 每轮按新环境启动，再用保存的 ID 恢复。
按原生能力优先 resume、其次 load。失败沿用共享恢复策略，不切换到文本模式重发任务。

显式模型通过 `configOptions` 的 `model` 目录校验，调用 `session/set_config_option` 并核对返回值。
留空不改模型。图片按 provider 能力发送，文件通过共享层暂存并附路径。会话列表按 canonical cwd
过滤。未验证外部会话的身份、占用与并发控制，因此不启用外部接管，也不声明 fork 或终端续接。

权限设置只影响 CLI 提交给 ACP 的请求。原生策略可直接允许工作区内操作。后台 bridge 会自动回应
工具请求，显式 bypass 模式只批准单次操作。客户端不传全局跳过权限的启动参数。
共享层将 `stopReason=cancelled` 映射为可识别的取消错误，保留本轮终态和后续轮次的隔离。

[L2 验证记录](agent-interaction-verification.md#antigravity-acpl2)。用模拟 ACP 检查启动参数、环境快照、提示词、模型选择、拒绝和中断。
真实回放使用合成任务、隔离目录及拦截写入的 DWS 替身。检查跨轮随机标记、重启恢复、两个工作目录、
Proxy 忽略、Execution 进度和取消后续轮。未改变消息审批或投递路径。回滚前先将使用该类型的实例
切回其他已安装 Agent，避免旧版本读到未知类型。

## DeepSeek Harness 与模型配置

DeepSeek 使用官方 `dsh --profile acp`，复用共享 ACP v1 transport，不新增 SDK 或认证层。
`ModelConfigID` 是 adapter 显式选择的模型设置路径；空值保留其他 provider 的 `session/set_model`。
DeepSeek 指定 `model`，只接受本次 new/resume/load 返回的唯一 select 中公布的原始 value，
通过 `session/set_config_option` 设置，并核对非 null 响应完整目录中的目标 `currentValue`。
模型留空不发送设置，保留原生默认值或恢复后的选择。选项缺失、值不匹配、拒绝、超时或未应用
均在 prompt 前失败；恢复后的设置失败保留 `ErrSessionNotRestored`，不回退 legacy 方法。

adapter 只提供固定 argv、canonical cwd、模型、原文 bridge prompt 和启动绑定环境快照。
`options.dsh_home` 覆盖子进程 `DSH_HOME`；凭据仍由 dsh 管理，不读取或复制 managed credentials。
默认 client 把权限请求交给 bridge；普通后台 Proxy/Execution 自动回应允许，缺少 `allow_once` 时
共享 client 可能选择 `allow_always`。已知 bypass/yolo 模式仅自动选择 `allow_once`，不调用 session mode。
基础 ListSessions 保留 exact-cwd 过滤和 unknown 状态；不声明 External Execution、原生终端、
fork、steer、rename、强制无工具、context rotate 或本地用量计量能力。

2026-11-05 隔离元数据探针使用 `@deepseek-ai/dsh 0.1.5-rc.1`、Node 24.18.0，11 次有界请求
完成 initialize/new/list/close 和新进程 resume；模型目录为分组 opaque JSON 字符串。
关闭后的列表只有 sessionId/cwd，无 title、更新时间或运行状态；打开的会话未列出，输入图片能力为 false。
探针未发送模型 prompt，不能证明记忆连续性、工具环境继承、权限或取消。当前没有可继承的
`DEEPSEEK_API_KEY`，DeepSeek 的生产 adapter L2 未执行；原四 provider 的历史通过项不覆盖它。
真实 DWS 写入为 0，L3 不适用。上游仍为 developer preview，升级可能破坏兼容，须重新验收。

## OpenClaw

复用现有 Gateway，不拥有其生命周期。CLI 与 Gateway 最低版本为 2026.9.2。
通过官方 `sessions.create` 设置订阅 cwd、模型和独立 Gateway session key，然后 ACP 绑定它。
Gateway key 用作恢复身份，连接内 ACP session ID 只用于协议请求。目录拒绝、会话丢失必须明确失败。
所有 prompt 设置 `deliver=false`，执行结果交回 bridge。
原生 sessions.create 使用一次性随机 key，不传 principal-scoped idempotencyKey：本地 token 登录的
Gateway 不一定有 principal/device identity，而且 adapter 不重试 create。
Gateway 工具进程不继承 ACP client 的新环境；不假设 `_meta.env` 会被上游处理。

## ACP 环境变量边界（2026-09-08 核对）

公开的 [ACP v1 schema](https://agentclientprotocol.com/protocol/v1/schema#newsessionrequest) 与
[尚未发布 GitHub release 的 v2 schema](https://agentclientprotocol.com/protocol/v2/schema#newsessionrequest)
都没有通用的 session env 注入参数。
[Rust SDK AcpAgentConfig.env/envs](https://docs.rs/agent-client-protocol/latest/agent_client_protocol/struct.AcpAgentConfig.html)
配置的是启动 Agent 子进程的环境；terminal/create.env 和 mcpServers.env 分别作用于具体 terminal
或 MCP 子进程，不能据此推断已有 Agent/Gateway 的会话环境会更新。
因此继续由宿主进程设置 child Env，已有 Gateway 使用下面的文件入口；不升级 SDK 来伪造会话级 env。

## 工具上下文

保留完整环境绑定入口，新增可选 `cc-stand --context-file <path> <command>`。
命令示例默认使用已注入的订阅身份环境，不带该参数。只有已确认工具环境无法继承身份的
OpenClaw Gateway 路径才在 Prompt 中附加订阅文件；由 bridge 解析后的 Agent 类型决定，
不根据配置别名猜测，也不让模型自行探测环境。控制台 Prompt 预览采用相同选择。
普通 Agent 的命令示例变化会改变 prompt hash，旧示例随正常会话兼容检查失效。
文件固定在订阅状态目录，不随工作目录或轮次变化；bridge 原子发布当前调用快照，结束后撤销权限。
CLI 完整环境优先，没有身份环境时才读文件；部分环境或过期环境不得回退获得新权限。
一次 CLI 调用只读一次快照，仍走已有 context resolver、capability 和 revision 校验。
应用前先验证全部环境值，含 NUL 的快照整体拒绝，不能留下半套绑定；错误只标识字段，不输出快照值。
内部权限不进入提示词或正常工具输出。

固定文件绑定的是 CLI 首次读取时订阅的当前上下文。已读取旧快照的调用会被拒绝；
尚未读取的迟到后台命令不额外建立来源识别机制。Execution 不读取 Proxy 文件；
无环境的 progress 用业务 session ID 从已有活动执行表唯一定位。
文件位于 `${data_dir}/subscriptions/<subscription_id>/tool-context.json`，包含版本、配置路径、
实际监听地址、订阅 ID 和当前轮次 capability；不保存 item/revision，也不含 provider 或 DWS 凭据。
关闭一个环境绑定的 ACP child 后可以按 native ID 恢复；Gateway 路径不需要为了更换 env 重启 Gateway。

主干的 Mission 记录与 `subs message` 继续使用同一订阅身份入口。命令生成时，二进制路径与
`--context-file` 参数分别传给 shell helper；不能将已拼接的整条命令作为二进制再次加引号，否则
Gateway 无身份环境时会把整条前缀当成可执行文件。合并主干时保留记录的 `goal/context` 格式、
当前 Turn Input v3 和已移除 coordinator 的所有权边界；引擎启动仍撤销旧上下文文件权限。

## 验证

L1 覆盖共享 fake ACP 的生命周期、权限、事件配对、取消、异常、cwd、恢复及 context 文件解析。
L2 使用生产 adapter 验证跨轮 nonce（排除工具检索）、关闭恢复、实际 cwd、Proxy 工具与 Execution。
OpenClaw 在一个隔离 Gateway 上验证两个独立 cwd；不修改用户现有 Gateway。
上述 L2 回放的真实 DWS 写入为 0。验证结果逐项记录，不以握手或模拟协议通过代替真实模型连续性。

## 2026-09-08 回放结果与限制

使用生产 adapter、隔离 native profile、合成消息与 fake DWS。Hermes/OpenCode/OpenClaw 使用同一
本地 inference endpoint；Qoder 使用其原生默认模型选择。没有修改用户的 Agent profile 或 Gateway。

| Provider / 实测版本 | 无工具 nonce 跨轮及关闭恢复 | 两个 cwd、关闭互不影响 | Proxy ignore | Execution milestone |
| --- | --- | --- | --- | --- |
| Hermes 0.20.0，单一 custom endpoint | 通过 | 通过 | 通过；原生 CLI 退出 0、resolver/ignore HTTP 与持久状态共同核对 | 通过，事实为实际 pwd |
| OpenCode 1.18.18 | 通过 | 通过 | 通过，工具调用/结果与 HTTP 状态核对 | 通过，事实为实际 pwd |
| OpenClaw CLI/Gateway 2026.9.2 | 通过 | 通过，共用一个已有隔离 Gateway | 通过，无 CC_STAND 环境，使用固定文件 | 通过，无执行身份环境，使用活动 session lease |
| Qoder 1.1.41 | 通过 | 通过 | 通过 | 通过，事实为实际 pwd |

失败记录保留并归因，不计入通过项：

- Hermes 命名 custom provider 的 inline credential 恢复失败，上游
  [issue #101130](https://github.com/NousResearch/hermes-agent/issues/101130) 描述了相同问题。
  安装版 0.20.0 实测命中；另查阅 2026.9.7 / 0.21.1 源码，其持久化/恢复路径仍存在相同结构，
  未运行该新版，不能宣称升级即可修复。cc-stand 不读取用户 key 来修补上游恢复逻辑。
  隔离原生单一 custom endpoint 配置通过，真实用户命名配置是否受影响仍须在部署时核对。
- Qoder 同时支持 resume/load 时，误优先 load 导致历史尾部文本进入新结果，随机 token 返回两遍。
  共享层恢复原有 resume 优先规则后，完整回放通过；没有文本去重或 provider 重放补丁。
- 早期 macOS 回放有新编译 CLI 被 signal 9 终止的情况，系统日志记录签名验证失败。
  未修改系统安全设置；后续实际 CLI 回放成功。预检现在会在模型运行前暴露 CLI 启动失败。
- Hermes ACP 工具事件不提供 rawInput，不能用完整命令事件做假设。回放以只记录子命令与退出码的
  CLI 包装器补证，不记录 argv 正文或 env；生产事件保留 provider 实际提供的标题和结果。

正式 Proxy 回放扫描每次捕获的 transient capability，先查模型可见泄漏，再对失败证据脱敏落盘。
完整环境/无环境、旧快照拒绝、跨订阅隔离、取消/异常/回收由 L1 与 race 回归共同覆盖。
Native 外部 session catalog 的新增 opt-in、远程 Gateway 文件共享和 Windows 真实模型回放未包含在
本次验收中；已有 Codex/Qoder external 行规则保留。

复现入口：`bridge/acp_model_replay_test.go` 的 TestACPModelReplay。设置
`CC_STAND_MODEL_REPLAY=1`、`CC_STAND_ACP_REPLAY_PROVIDER` 和隔离 `CC_STAND_ACP_REPLAY_OPTIONS`
JSON 路径，使用 `CC_STAND_MODEL_REPLAY_OUT` 指定脱敏证据目录。Hermes 使用已有隔离环境 fixture；
`CC_STAND_HERMES_REPLAY_PROVIDER_LAYOUT=custom` 只修改测试 profile 的配置形态。

## 2026-09-08：OpenClaw 本人钉钉 L3

在用户明确授权升级及发送一条本人自聊测试消息后，将本机 OpenClaw core 从 2026.7.1-2 升级到
[2026.9.2](https://github.com/openclaw/openclaw/releases/tag/v2026.9.2)，通过原生备份命令验证备份，
保留旧安装。CLI 与实际运行 Gateway 均核对为 2026.9.2。用户随后在原生配置中切换到
`Qwen3.8-Max-DogFooding`；测试清除模型覆盖，Proxy 和 Execution 的原生历史均确认使用此默认模型。

使用当前源码构建的隔离 cc-stand server、审批模式及本人自聊目标，验证链路为：
控制台主动轮次 → Proxy `execute --detach` → OpenClaw Execution 实际运行 `pwd` 与 `257*13` →
milestone 持久化 → Execution Result 回调 → Proxy `reply` 草稿 → 一次 bridge 审批 → DWS 发送与回读。
Proxy 的两次业务命令使用订阅固定 `--context-file`；Execution 的 progress 通过业务 session ID
解析活动租约，不依赖 ACP child 环境传播到既有 Gateway。

断言实际 cwd 等于配置执行目录、结果为 3341、milestone sequence 为 1，且仅有一个单纯文本
reply Action Plan。被完成回调取代的 Progress Round 没有留下可发送动作。审批前远端标识数为 0；
审批后及恢复配置后回读均为 1，正文逐字匹配。本地为一个 `sent` attempt，零重试、非 unknown，
outbound SHA256 与正文一致。此次发送没有持久化 `remote_message_id`，回读也不返回本地 delivery
UUID，因此以唯一标识、正文和发送前后数量关联，不能声称 ID 对账或端到端 exactly-once。

生产本人订阅临时由 auto 切为 approval，拦住测试回显产生的一条草稿；确认该轮只有测试消息后
忽略草稿，再按最新配置仅恢复 send_policy，并回读确认 auto。其余订阅没有改动。隔离测试 server
在取证后关闭，生产 cc-stand 未部署当前开发二进制；升级后的 Gateway 和用户新选模型保留。

失败记录一并保留：原生旧模型报告已下架，旧别名同样未产出有效结果；临时尝试的 OpenAI 模型缺少
原生 Codex harness，未激活该插件。首次新模型运行中，测试配置误将主动轮次所需的
`allow_extended_send` 设为 false，reply 被现有策略拒绝，后续模型请求还出现 `tpm_limit_exceeded`。
修正隔离订阅配置并停止失败轮次后重跑，最后一次完整链路通过。前四次均未审批、未发送；
这些失败不计为通过，也没有通过手工直发补齐模型链路。

脱敏输入、原生模型历史、工具事件、审批、真实回读和配置恢复证据位于
`tmp/openclaw-l3-20260908/`（不入 Git）。本次为一条授权消息的最小 L3，入口是控制台主动任务，
没有验证真实 DWS 入站轮询，也不扩大为其他 provider 的 L3 或稳定性结论。
