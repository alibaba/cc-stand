# Agent 接入现状与 ACP-first 规范

> 状态：已采纳。本文是新增 Agent、为现有 Agent 增加主传输，以及把 provider-native
> session 暴露到 Runtime 时的工程约束。产品入口仍以 `cmd/cc-stand/main.go` 的实际
> imports 为准；交互验证等级以 `docs/agent-interaction-verification.md` 为准；外部
> session 的发现、接管和结果回投状态机以 `docs/external-execution-sessions.md` 为准。

## 目标

cc-stand 需要接入不同 Agent，但不应为每个 CLI 重复发明一套初始化、会话恢复、事件、
取消和权限协议。ACP 已经覆盖这些通用交互时，应先使用 ACP，把 provider 差异收敛在窄
adapter 内；ACP 没有覆盖的产品状态仍由 cc-stand 自己拥有。

这条原则不把 cc-stand 扩成通用 Agent gateway，也不要求为了“协议统一”立即重写已经稳定
运行的 adapter。它约束的是后续新增接入和现有接入的重大传输改造。

## ACP-first 接入规则

新增 Agent，或为现有 Agent 新增/替换生产主传输时，必须先完成 ACP 可行性检查：

1. 确认 provider 是否提供稳定、可自动化启动的 ACP endpoint，并记录协议版本、启动命令、
   官方支持状态和可用 SDK。
2. 用真实 provider 验证下文的运行契约，不能仅因为存在 `--acp`、`initialize` 成功或 SDK
   能编译，就认定 ACP 可用。
3. ACP 能满足必需契约时，生产主路径必须优先采用 ACP；不得仅因已有 CLI 文本解析代码或
   团队更熟悉私有协议而选择另一套主传输。
4. 只有 ACP endpoint 不存在/不稳定，或缺失 cc-stand 必需语义且 provider 的原生接口能
   提供这些语义时，才允许使用原生 CLI、HTTP/SSE、JSON-RPC 或私有 IPC。CR 必须记录缺口、
   复现证据、选择原生路径的影响和重新评估条件。
5. 已有原生 adapter 不因本文自动迁移；但新增第二条长期生产路径、重写会话生命周期或升级到
   provider 新主协议时，必须重新执行 ACP 可行性检查。

ACP 只是 Agent transport，不接管以下 cc-stand 状态：

- `bridge` 仍拥有 Proxy/Execution 角色、origin Proxy、run lease、结果回投和发送策略。
- Execution 仍只能返回工程结果，不能借 ACP tool call 绕过 Action Plan 或直接发送钉钉消息。
- provider `session/list` 只提供发现线索，不是 cc-stand 的运行状态真相；Managed Execution
  的状态继续以 registry 为准。
- ACP 不会自动获得 External Execution 资格。adapter 只有在能证明精确 cwd、身份、状态和
  可续接语义后，才可显式实现 `agentruntime.ExternalSessionDiscoverer`。

## ACP 运行契约验收

ACP 路径至少要验证以下契约；不适用项要在设计和 CR 中说明，而不是静默省略：

| 维度 | 验收要求 |
| --- | --- |
| 启动与 cwd | 真正承载 Prompt 的子进程 `cmd.Dir`、provider 启动参数 cwd 和 ACP `session/new`/resume cwd 使用同一个 canonical 绝对路径。只读 discovery 可在私有临时目录初始化，但不得执行 Prompt，`session/list` 仍须按目标 canonical cwd 精确过滤，也不得把临时目录带入接管后的 session。 |
| Prompt 所有权 | `bridge` 提供的 system prompt、角色和工具协议必须完整进入 provider session；adapter 不得追加第二套回复/发送协议。 |
| 会话身份 | `session/new` 返回的 ID 可持久化；resume/load 后仍是同一逻辑 session。必须用 nonce 或 transcript 增长验证连续性，不能只验证参数被接受。 |
| Turn 事件 | 文本、思考、工具调用/结果、权限请求、错误、usage 和终态正确映射为 `agentruntime.Event`；每轮只产生一次权威终态。 |
| 并发与取消 | 同一 session 不并发启动两个 turn；interrupt/cancel 绑定当前 turn，迟到回调不能取消后继 turn。 |
| 权限 | provider 权限请求必须映射到现有 bridge policy；bypass 模式的能力和风险需要显式记录。 |
| 附件 | 文本、图片和文件按 provider 实际支持能力映射；不支持时必须给出可观测、经测试的降级或错误，不得假称已经投递。 |
| 生命周期 | 初始化、prompt、close 都有界；父 context 取消时回收整个子进程树，不留下孤儿进程或未关闭 channel。 |
| 列表与续接 | 若启用 external discovery，分页、exact-cwd 过滤、title/summary、更新时间、status 和 resumable 必须逐项验证。未知状态保留 `unknown`；当前 catalog 允许已声明可恢复且未报告 running 的会话继续，不能把 unknown 写成 idle，也不能假定 ACP 自带跨客户端互斥。 |
| 可选能力 | session rename、steer、output-only、context usage 等只通过对应 capability 暴露；不能用 prompt 假装 adapter 已经强制实现。 |

L1 至少使用 fake ACP server 固定 handshake、分页、事件映射、取消、超时和异常响应；涉及模型
约定、真实 session 连续性或 Proxy 行为时还要按规范完成 L2 真实 adapter 回放。除非变更会触发
真实钉钉写入且用户另行授权，L3 不适用，DWS 写入必须保持 0。

## 当前产品接入清单

当前 `cmd/cc-stand` 直接注册十六个 Agent。配置层没有禁止其中任何一个承担
`subscription_proxy`；execution 也对全部已注册 adapter 开放。具体 transport 和 session
语义并不相同：

| Agent | 当前生产 transport | cc-stand 驱动的 session 语义 | External Execution catalog | ACP 结论 |
| --- | --- | --- | --- | --- |
| Antigravity (`antigravity`) | 官方 `agy acp`，ACP v1 stdio，使用共享 `acpsession.Descriptor` | 同一进程多轮使用同一 ID，重建连接后按能力调用 `session/resume` 或 `session/load` | 否 | CLI 1.5.27 已通过会话、Proxy、权限与中断、Execution 四项[真实模型回放](agent-interaction-verification.md#antigravity-acp)。模型选择与旧会话迁移见[共享 ACP 设计](shared-acp-design.md#antigravity)。 |
| Claude Code (`claudecode`) | Claude CLI 双向 `stream-json` stdio，配合 stdio permission tool | 一个 CLI 子进程承载多轮；已知 ID 用 `--resume`，原生 `--fork-session` 产生独立会话 | 是；只读 JSONL 且 transcript cwd 精确匹配 | 当前不是 ACP。未来新增主传输时先评估稳定 ACP endpoint，并保留现有 prompt/permission/interrupt 语义。 |
| Codex (`codex`) | Codex App Server JSON-RPC stdio；Desktop-owned thread 使用本机 IPC 续接 | App Server 保持连接并复用 thread ID；Desktop IPC 把输入交给原 owner，避免第二 writer | 是；App Server `thread/list` + transcript fallback，并用 Desktop IPC/OS writer lock 补强状态与 owner transport | 当前不是 ACP，属于已有原生接入；现有 provider-specific thread/status/owner 能力继续保留，重大改造时重新评估 ACP。 |
| Cursor (`cursor`) | `cursor-agent acp`，共享 ACP v1 stdio | 持久 child；跨轮复用 native session，关闭后 load；yolo 只批准 allow_once。`session/set_model` 只有在 initialize 声明 `clientCapabilities._meta.parameterizedModelPicker` 后才可用，adapter 经 acpsession `ClientMeta` 固定携带 | 否；实现 ACP ListSessions，未新增 external opt-in | ACP 主路径。CLI v2026.09.28 探针验证 initialize/prompt/list/load/set_model 与 permission 流；`acp` 子命令无参数，模型选择只能走 `session/set_model`，且只接受 `session/new` configOptions 公布的基础 ID（`--list-models` 的参数化别名会被拒绝，模型目录经 acpsession `ListModelOptions` 从 ACP 读取）；无 session delete 命令，未实现 SessionDeleter；未接入 `cursor/list_available_models` 扩展方法。 |
| DeepSeek Harness (`deepseek`) | 官方 `dsh --profile acp`，共享 ACP v1 stdio | 持久 child；同连接多轮，关闭后按 capability resume/load；模型用 configOptions 的 `model` 与 `session/set_config_option` | 否；基础 ListSessions 不等于接管授权 | ACP 主路径，developer preview。0.1.5-rc.1 的隔离元数据探针验证 new/resume/list/close 和 opaque 模型目录；未发送模型 prompt，真实 Proxy/Execution、连续性、权限和取消的 L2 未执行，不作为完整验收。 |
| Hermes (`hermes`) | `hermes acp`，共享 ACP v1 stdio | 持久 child；跨轮复用 native session，关闭后 load；不再声明 StatelessTurnSession。yolo 只批准 allow_once | 是；ACP ListSessions + exact-cwd guard | ACP 主路径。`session/fork` 仅在 provider 宣告能力后调用；命名 custom provider 恢复凭据存在上游缺陷，见共享设计的验证记录。 |
| Kimi CLI (`kimi`) | `kimi [-m <model>] acp`，共享 ACP v1 stdio（`acpsession.Descriptor`） | 持久 child；跨轮复用 native session，关闭后按 `session/load` / `session/resume` 恢复 | 否；基础 ListSessions 未开放 external opt-in | ACP 主路径。`kimi` 2.5.3 实测 L2 双轮跨进程 resume 连续性通过。 |
| OpenCode (`opencode`) | `opencode acp --cwd`，共享 ACP v1 stdio | 持久 child；同一 session 多轮 prompt，load 恢复，模型/模式使用 ACP 设置 | 是；ACP ListSessions + exact-cwd guard | ACP 主路径；`session/fork` 仅在 provider 宣告能力后调用。 |
| OpenClaw (`openclaw`) | `openclaw acp` 连接已有 Gateway；共享 ACP v1 stdio | Gateway 持有 native session。sessions.create 设置真实 cwd；稳定 Gateway key 与连接内 ACP ID 分开；prompt deliver=false | 是；Gateway `sessions.list` 的 key + exact-cwd guard | CLI 与 Gateway 均需正式版 2026.9.2+；目前无原生 fork。只关闭自己创建的 ACP child；Gateway 工具使用 context file 取得订阅绑定。 |
| Pi (`pi`) | 官方 Pi CLI 双向 JSONL RPC stdio；无 Node SDK 中转 | Execution 复用原生进程；Proxy 终态关闭并按原 ID 恢复；Dream 使用无工具临时会话 | 否；不扫描或接管用户既有 Pi store | 原生 RPC 例外；私有 cwd 分区、启动后故障闭环、精确中断与有界回收见 [Pi 接入设计](pi-agent-integration-design.md)。 |
| Qoder (`qoder`) | `qodercli --acp` ACP v1 stdio，`github.com/coder/acp-go-sdk` v0.13.5 | 每个 cc-stand session 懒启动一个持久 child，后续 turn 复用同一 ACP 连接和 provider session；支持 cancel，名称 best-effort | 是；ACP `session/list` + exact-cwd guard，resume/load 能力决定是否可续接，transcript 只做 best-effort 元数据补全 | 当前 ACP-first 参考实现。ACP 标准 title 缺口、冷启动和 cwd 三层一致性均由 Qoder adapter 明确处理。 |
| Qoder CN (`qoderclicn`) | `qoderclicn --acp` ACP v1 stdio（复用 `agent/qoder`） | 与 Qoder 共享持久 ACP 连接、cancel、resume/load 与 transcript 补全，仅 CLI 名与 `~/.qoderclicn` 区分 | 是；ACP `session/list` + exact-cwd guard | ACP 主路径，复用 `agent/qoder` 参考实现。 |
| Qwen Code (`qwen`) | `qwen --output-format stream-json` 单轮子进程（stdin 异步投递 prompt），共享 `internal/oneshotcli` | 每轮一个 child，已知 ID 用 `--resume <id>` 恢复，bypass 模式映射 `--yolo` | 否 | 原生 `stream-json` 例外；待官方提供稳定无交互 ACP 再复评。 |
| 千问办公 (`qwenwork`) | CN 内置 `qoderclicn` 双向 stream-json；ACP 身份缺口例外 | 每轮一个 child，终态关闭；原 session ID resume；共享 deviceToken 认证和提前刷新 | 否；列表和外部会话发现暂不开放 | ACP 携集团 job token 创建会话实测 -32000；认证与生命周期见[设计](qwenwork-provider-design.md)。 |
| Trae CLI (`traecli`) | `traecli acp serve`，共享 ACP v1 stdio（`acpsession.Descriptor`） | 持久 child；跨轮复用 native session，模型经 `session/set_model` 设置，yolo 模式禁用 `EnterPlanMode`/`ExitPlanMode` | 否；基础 ListSessions 未开放 external opt-in | ACP 主路径。 |

这里必须区分 `agentruntime.Agent.ListSessions` 和 `agentruntime.ExternalSessionDiscoverer`：前者是历史 Agent
接口，可能只为旧 UI、删除或恢复 managed session 服务；后者才表示这些结果可以安全进入
Execution catalog。当前 Claude Code、Codex、Hermes、OpenCode、OpenClaw 与 Qoder 实现后者；
Cursor 与 DeepSeek 尚未加入外部发现；千问办公未开放列表。
Proxy provider session 仍通过当前和历史 provenance 排除，不能仅靠标题猜测。

## 共享实现边界

`agent/acpsession` 从 Qoder 抽取连接生命周期、初始化、内容块与事件映射、分页、cancel 和错误
归一化。Antigravity、Cursor、DeepSeek、Hermes、Kimi、OpenCode、OpenClaw、Qoder（含 CN）和 Trae CLI 复用这层实现。
provider 启动参数、cwd 修正、标题补全、模型/权限模式和能力缺口留在各自 adapter。
依赖继续使用 `github.com/coder/acp-go-sdk` v0.13.5。协议边界、迁移、环境传递与逐项验证结果见
[共用 ACP 会话与订阅上下文](shared-acp-design.md)。

不得从上游一次性恢复已删除的通用 ACP gateway 或未选 Agent。任何共享包都必须由
`cmd/cc-stand` 的真实接入需要驱动，并同步更新 package boundary allowlist。

## 新增 Agent 检查清单

接入用量统计时另须遵守 [Agent 用量接入规范](agent-usage-integration-spec.md)，提交
原生字段/身份/计数模式映射、兼容与资源评估、真实 provider 到账本/API/页面的对照证据。
已有 Agent adapter 或 ACP usage 字段不等于已满足本地计量契约。

1. 在设计/CR 记录 ACP endpoint、协议版本、SDK、真实能力探针和最终 transport 选择；走原生
   transport 时写明例外与复评条件。
2. 在 `agent/<name>` 内实现最窄 adapter；只有产品决策明确后才加入 `cmd/cc-stand` imports、
   Web 选择器、配置默认值和 boundary allowlist。
3. 逐项满足 `agentruntime.AgentSession`，需要时显式实现 optional capability；不要根据方法名或 provider
   宣传推断能力。
4. 分别验证 Proxy 和 Execution。External discovery 是第三项独立能力，需要 exact-cwd、
   status/resumable、Proxy 排除和接管竞态测试。
5. 新依赖先核对许可证并更新 `THIRD_PARTY_NOTICES.md`；不得记录 token、cookie、认证输出或
   私有 transcript。
6. 更新用户配置/排障文档，并按 `docs/agent-interaction-verification.md` 提交 L1/L2/L3 证据。

## 失败模式与回滚

- **ACP 只握手成功但语义不完整**：保持新 Agent 未注册或回滚到 CR 中有证据的原生 transport；
  不用 prompt 补丁伪造 resume、权限或 output-only 强制能力。
- **cwd 漂移**：拒绝启动/发现该 session；不把配置 cwd、订阅目录或随机临时目录互相替代。
- **外部 session 状态不可信**：保留 `unknown`；只有已 opt-in、cwd/身份匹配并可恢复的行才能走现有继续入口。provider 返回错误就明确失败，不添加进程扫描、抢占或自动重放。
- **双 transport 行为分叉**：只保留一个默认生产 transport；迁移期的 fallback 必须有明确边界、
  遥测和删除条件。
- **回滚 adapter**：只回滚 Agent transport 和对应 capability，不改变 bridge 的 Action Plan、
  send policy、origin Proxy 或 Execution 结果回投语义。

## 2026-09-16：Codex 默认 App Server（L2）

普通 Proxy/Execution 统一使用已有的原生 App Server adapter，默认
`app_server_url: stdio://`，每个 session 独立子进程，不争用固定 TCP 端口。
旧 `options.backend` 不再选择 transport（包括 exec），无需修改存量 YAML。显式 URL 保留；初始化/恢复失败直接报错，不自动切换 transport 重放任务。
Dream/output-only 继续使用隔离的 ephemeral、read-only exec runner，不改变无工具契约。

原生协议选择：本机 Codex CLI 0.154.0-alpha.6.2 的 help 提供 app-server，没有内置 ACP
子命令。第三方 ACP wrapper 不等于 provider 原生稳定 endpoint；本次按用户明确选择将已有
App Server 提升为默认，不新增 wrapper 或依赖。若官方提供稳定 ACP 并验证 thread 身份、
owner 路由、权限、取消及恢复契约，再评估迁移。App Server CLI 仍标 experimental，回滚需回退应用版本。不能将该默认切换描述为全部 ACP 能力已完成评估或适配。

bridge 继续持有角色、权限、持久化 ID、配置指纹及发送策略；adapter 持有 RPC 连接与进程。
Execution 同一连接使用 turn/start；重建使用 thread/resume。启动绑定权限的 Proxy 在终态
保存后立即关闭，下轮刷新环境再恢复会话。父死亡、精确身份核查与可证明归属的孤儿回收见
[进程所有权设计](agent-process-ownership-design.md)；脱离进程组的工具不在保证范围。
整组回收、失败登记及事件关闭保护见 [有界 Close](bounded-close-leak-registry.md)。
旧 exec thread 的跨 transport 恢复需通过真实连续性验证；已有配置指纹不兼容时仍走原恢复规则。

## 2026-09-22：Codex 恢复与大工具展示数据（L1）

`thread/resume` 默认可能把历史 turns/items 一次性编码为一条 JSON 响应。历史工具结果中
的截图等数据即使每条都较小，累计后也可能超过旧 adapter 的 10 MiB 单条消息读取上限，导致
原会话恢复失败，新 prompt 尚未投递；对同一会话直接重跑会重复撞到该上限。

恢复请求固定传 `excludeTurns: true`。Codex 仍拥有和恢复原会话上下文，adapter 只接收
thread ID、模型、工作目录等元信息及恢复状态，不消费历史 `thread.turns`。此参数不作为
YAML 配置暴露；不替换会话、删除历史、重新注入 prompt 或关闭新一轮的事件流。

实时读取改为流式消费整条 JSON，对 `params.item` 中明确的工具展示字段保留最多 64 KiB
原始 JSON；超出后继续校验并读完该字段，展示前缀和省略提示。工具 ID、状态、退出码、
最终回复、完成通知以及审批等控制参数保持完整。展示截断不报任务失败，也不新建会话或
重放工具。恢复参数若被 provider 拒绝，按现有路径上抛，不回退全量历史。
字段范围、内存边界与坏行处理见 [Codex 展示数据读取设计](codex-display-payload-design.md)。

风险为 L1：只改变模型不可见的响应负载，不改变模型输入、会话 ID、权限或发送策略。
合成回归使用累计超过 12 MiB 的工具历史，经生产 stdio reader 恢复同一 thread，再断言
新工具事件、回复和终态正常到达；13 MiB 实时工具结果之后也必须收到正常回复和终态，
另覆盖失败工具的错误首行与状态、完整控制数据、转义、坏行恢复、取消和 I/O 错误。

2026-09-22 验证：上述大历史场景在修改前复现 `bufio.Scanner: token too long`，修改后通过；
首轮恢复修复的定向 race、边界与全仓单元门禁通过，用户指南生成/搜索检查 7/7 通过。本机 Codex
`0.155.0-alpha.9.2` 在隔离状态目录内创建空会话，关闭子进程后通过真实 `thread/resume`
携带此参数恢复，返回原 thread ID、原 canonical cwd 和空 `turns`（响应 2015 bytes）。
该原生探针没有调用 `turn/start`，只证明参数接受与恢复身份，不作为模型记忆连续性的 L2
或原故障会话端到端修复证据。进程集成门禁中的 fake DWS `poll-once` 子进程遭
`signal: killed`，默认路径不能记为通过；后续对隔离测试二进制重新签名后，同一进程集成
门禁通过。流式读取的 fuzz、内存分配与完整验证记录见上述读取设计；未执行生产任务重跑或 DWS 写入。
