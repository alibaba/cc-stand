# 外部 Execution Session 发现、接管与 ACP 设计

> 状态：已采纳。本文扩展 `docs/execution-workspace-sessions.md`，约束 cc-stand
> 如何在 Runtime/Web/TUI 中展示由 Codex App、Codex TUI 或 Qoder TUI
> 创建的 provider-native session，并在用户明确要求后把它接管成普通 Managed
> Execution。消息并发、结果 Round、用户终局和恢复规则继续以
> `docs/message-processing-concurrency.md` 为准。
>
> 研究依据与版本快照见
> `docs/external-sources/acp/acp-sdk-deep-research.md` 和同目录的
> `report-source.md`。
> 新增 Agent 或主传输的 ACP-first 选择规范见
> `docs/agent-adapter-integration.md`；本文不重复定义 adapter 准入规则。
> 全局多 Agent 列表、分叉和新建的后续规则见
> [`global-execution-session-actions.md`](global-execution-session-actions.md)；两文冲突时以后者为准。

从原 Agent App 主动向联系人发起消息、随后将回复临时回流到同一个 App 聊天的需求，见
[Agent App 主动会话与临时消息回流](agent-initiated-conversation-design.md)。该能力首版已实现，真实 App 链路仍待联调。它区分“绑定一个仍 active 的来源”与“现在接管并执行一个 session”，不改变本文现有
External Execution 的 running 禁止接管、原 writer 保护与 origin Proxy 回投规则。

## 背景与目标

cc-stand 原有 Execution 列表只读取 `.cc-stand-execution.json`。因此同一个代码目录里，
用户从 Codex App/TUI 或 Qoder TUI 发起的任务虽然也是可恢复 session，却无法在 cc-stand
的 Runtime 中看到、判断是否仍在执行，也不能由任一现有 trigger 进入对应 Proxy 后继续。

本设计只解决以下产品需求：

1. Runtime/Web/TUI 能列出当前配置所对应代码目录里的 Managed Execution 和可恢复的
   外部 provider session。
2. 列表展示 session 在做什么、最近活动时间、已知运行状态和是否允许继续。
3. 用户从任意 trigger（钉钉、Web Console、TUI Console）明确选择外部 session 后，
   cc-stand 原子地把它接管成普通 Managed Execution，再复用现有单飞、deadline、事件、
   result round 和 Proxy 决策链路。
4. Execution 完成或失败后，触发该次 run 的 Proxy/subscription 能收到现有
   `CompleteExternalExecute` 结果 Round；Execution adapter 仍不能直接发送钉钉消息。
5. Qoder 使用原生 ACP stdio，而不是继续依赖会丢失 system prompt/resume 语义的
   `stream-json` 一轮一进程模式。

本文不把 cc-stand 扩成通用多平台 session gateway，也不引入第二套 task/event/approval
状态机。

钉钉、Web Console 和 TUI Console 只是 Proxy 的不同 trigger。继续按钮或命令只创建一次
Console-origin Proxy round；Proxy 再使用统一 `execute` 工具启动 Execution。Execution 完成后
结果回到本次 run 的 origin Proxy，由 Proxy 决定回复、草稿、忽略或其他 Action Plan；回复消息
仍只是受 bridge 审批与发送策略约束的工具调用。

## 名词与边界

Runtime 中只有三类会话：

- **Proxy**：按 subscription 隔离的决策 session。它只出现在 Runtime 的 Proxy 分组，
  不出现在 `cc-stand execution list` 或 Execution 分组。
- **Managed Execution**：已经进入 cc-stand Execution registry 的 session。cc-stand
  是其 run owner，状态以 registry 为准。
- **Discovered External**：provider 在同一绝对 cwd 下报告、但尚未进入 Execution
  registry 的可恢复 session。列表只是只读快照；cc-stand 尚不是 writer。

“外部 session 对应的 Proxy”不是永久绑定关系。某次 run 的对应 Proxy 是显式触发该次
run 的 subscription Proxy；结果按该 run 落盘时保存的 immutable origin 回投。后续另一个
subscription 可以在配置兼容时继续同一 Managed Execution，并获得它自己触发 run 的结果。

## 不做的设计

第一版明确不新增：

- 通用 Trigger API 或 trigger registry；Web/TUI/钉钉仍是现有 Proxy 输入的不同来源；
- 独立 task table、Execution event bus、SessionDriver v2 或 provider plugin registry；
- 外部 session 的常驻轮询器、后台 owner daemon、跨进程抢占协议；
- 把 Proxy session 混入 Execution catalog；
- 绕过 Proxy 直接把 Execution 结果发到钉钉；
- 对原 provider TUI/App 的 UI 控制、输入注入或热进程抢占。
- Claude ACP/Node sidecar。Claude Code 外部发现现由原生 CLI 的本地 JSONL 只读列表承担，
  仅纳入 transcript 中 cwd 与当前目录精确匹配的会话，不改变主传输。

外部 session 的“继续”不控制原先的 UI 或终端窗口。owner 已释放时，它恢复持久化上下文并启动
一个新的受控 provider 连接；Codex Desktop owner 仍存活时，cc-stand 作为 follower 通过 Desktop
协调 IPC 请求原 owner 启动下一 turn。两种路径都必须追加到同一个 provider thread，不能隐式 fork。

## Catalog 数据模型

`GET /api/execution-sessions` 和 `cc-stand execution list` 返回统一的
`ExecutionSessionInfo`。核心字段如下：

```text
key                     UI/API 稳定键；Managed 为 workspace/session-id，External 为 provider identity
kind                    managed | external
session_id              cc-stand local id；External 接管前为空
name                    稳定显示名；Managed 以 registry 名称为准，External 使用 provider/transcript 短标题
agent_type              codex | qoder | ...
agent_session_id        provider-native id
agent_work_dir          provider session 的绝对 cwd
status                  running | idle | failed | unknown
status_source           registry | provider
current_task            当前/最近任务摘要
can_continue            当前是否允许发起 run
blocked_reason          不允许时的可操作说明
subscriptions           当前配置可安全接管该 session 的 subscription ids
last_event_at           provider 或 registry 的最近活动时间
provider_source         provider 报告的来源，例如 cli/vscode/appServer
provider_transport      adapter 私有、bridge 只透传的续接路由；不作为 UI 身份或业务分支
```

`unknown` 是一等状态，不能伪装成 `idle`。Managed Execution 的 registry 状态具有权威性；
provider 状态只用于 Discovered External。当 provider 只提供持久化 session 而不能证明是否有
另一个 live writer 时，列表显示 `unknown`。

用户通过带明确 external id 的继续动作主动接管 `unknown` session 时，provider 的 resume/load
结果是最终冲突探测：成功后 cc-stand 获得本次进程连接的 writer ownership；失败则不留下
`running` registry 记录。`running` external session 默认禁止接管，避免与 Codex App/TUI 中仍
活跃的 turn 并发写入。

## 发现流程

发现是短时、只读、按需执行的查询：

1. bridge 对全部已配置 Agent 和启用 subscription 的 effective execution agent 配置按
   `(agent_type, agent_work_dir, runtime fingerprint)` 去重。
2. 每组创建临时 Agent，调用现有 `Agent.ListSessions(ctx)`；每个 provider 调用有独立短超时。
3. 只保留 `cwd == effective agent_work_dir` 的 session。
4. 从全局 state 读取当前 Proxy 的 `(agent_type, provider session id)`；同时使用 bridge 在启动加载
   Inbox SQLite 归档时建立、并在成功落盘后增量维护的历史 Proxy provider-id 投影。adapter 能读到
   provider transcript 时还可补充精确 provenance。三者共同排除当前与已轮转的历史 Proxy session。
   只允许 `EventRecord.role=proxy` 或 cc-stand 版本化 Turn Input envelope 作为证据，不能用标题关键词
   做模糊过滤。历史 EventRecord 未保存 agent type，因此其 opaque provider id 作为 fail-closed 负面
   身份跨 provider 排除；这比让曾经的 Proxy 被误接管成 Execution 更安全。
5. 从全部 Execution registry 读取 `(agent_type, canonical cwd, provider session id)`，把相同
   provider session 合并到 Managed row，不重复展示 External row。
6. 多个配置使用相同 provider type/cwd 时合并成一行，并填充当前所有允许 Execution 的
   `subscriptions`，由本次明确选择的 Proxy 接收结果。runtime fingerprint 只用于去重完全相同的发现进程，不再引入一套持久化
   compatibility registry。
7. 某个 provider 发现失败不会让 Managed 列表消失；该 provider 的 External rows 本轮缺席，
   失败写入脱敏 debug 日志。第一版不为此扩展 API envelope 或新增 warning 状态机。

发现不会创建 session、改写 transcript、patch Codex source、刷新 last-used、写 registry 或获得
run lease。

### Provider identity

去重和接管使用以下 identity：

```text
agent_type + canonical(agent_work_dir) + provider_session_id
```

不能只用 provider session id，也不能只用 cwd。cc-stand local `session_id` 在接管时生成，
以后仍以 `workspace + session_id` 作为 Managed Execution 身份。

## Codex 发现与 owner 路由

Codex catalog 的基础数据仍来自官方 App Server `thread/list`：

- 通过配置的 App Server transport 初始化短连接；默认是 `codex app-server` stdio；
- 请求参数使用真实路径归一化后的绝对 cwd，遍历 `nextCursor`，只查询非 archived 的
  `cli/vscode/exec/appServer/unknown` 顶层来源；明确排除各种 sub-agent 来源；
- 映射 `Thread.id/name/preview/cwd/updatedAt/status/source`，提供 id、短标题、cwd 与最近活动时间；官方
  `preview` 通常只是第一条用户消息，不能单独冒充当前任务；
- `active` 映射 `running`，`idle` 映射 `idle`，`systemError` 映射 `failed`；
- `notLoaded` 只表示“这个临时 App Server 没有加载 thread”，不能直接推导为 idle；
- App Server 不可用时可回退到只读 transcript 扫描，但回退记录的状态必须是 `unknown`；
- `ListSessions` 不得调用 `patchSessionSource`，因为发现必须无副作用。

### Codex Desktop 协调 IPC

当前 macOS Codex Desktop 每个用户有一个稳定协调 socket：`$CODEX_HOME/ipc/ipc.sock`（默认
`~/.codex/ipc/ipc.sock`）。它不是 Desktop 每次启动都会变化的 `codex-browser-use/*.sock`，也不是
公开的 App Server stdio/WebSocket transport。cc-stand 只在确认它是当前用户拥有的 Unix socket 后
连接，并使用 Desktop 当前内部协调协议：

1. 以 4-byte little-endian 长度前缀 + JSON frame 完成 client initialize；
2. `thread-owner-discovery` 查找某个 local thread 的现有 owner；
3. `thread-stream-following-changed` 请求 owner 返回 conversation snapshot；
4. snapshot 的 `threadRuntimeStatus` 提供精确 `active`/`idle`，并补充 Desktop 当前标题；按 UUIDv7 turn id
   从 snapshot turn history 选择最新非空 canonical turn 输入，作为有界、best-effort 的 `current_task`，
   跳过 compaction/continuation 等空输入 turn；同一个 active turn 内尚未形成独立 canonical input 的
   steering 消息不保证可见；
5. 对空闲 thread 使用 `thread-follower-start-turn`，携带 `inheritThreadSettings=true` 请求原 owner
   启动下一 turn；
6. 记录返回的精确 turn id，持续请求新 snapshot，直到该 turn completed/failed/cancelled/interrupted，
   再把最终 assistant message 转成现有 Execution result event；
7. cc-stand 始终以 follower 身份响应 client discovery，不能宣称自己是 thread owner；关闭时取消 follow。

通过该路径启动的 turn 追加到原 Desktop thread 和原 transcript，不创建 fork，也不启动竞争 writer。
adapter 在 catalog 行写入 opaque `provider_transport=codex-desktop-ipc`；bridge 把它持久化到 Managed
record，并在本次及后续 continue 时原样交回 Codex adapter。带 owner transport 的 Managed session
不能 fork，因为 fork 会丢失 owner 路由并重新引入 writer 冲突。

Desktop snapshot 报 `active` 时 catalog 显示 running 且禁止继续。接管 commit 前和真正 start-turn 前
都会重新读取 snapshot；状态变为 active/unknown/failed 时均 fail closed。IPC owner 消失、协议版本不兼容、
socket 不可访问或 snapshot 超时时，必须再检查真实 writer lock：锁仍被占用或无法检查时禁止继续；只有锁已
明确释放，才可通过 adapter 默认 App Server/CLI resume 继续同一个 thread。不能把 IPC 失败直接回退成
“假 idle”。这套 IPC 是当前安装版本的 Desktop 内部协议，没有公开兼容承诺；失败时只能安全降级到基础
catalog 与 writer-lock 判断，而不能 patch Desktop/Codex。

### 默认 TUI 与 writer lock

默认本地 `codex` TUI 使用自己的进程内 App Server，并持有
`$CODEX_HOME/thread-writer-locks/<thread-id>.lock` 的 OS advisory writer lock；当前实测它不注册到
Desktop 协调 IPC。`.lock` 文件可能短暂或异常残留，所以不能只判断文件是否存在：cc-stand 以非阻塞
exclusive lock probe 检查真实锁占用，探针成功后立即释放，不删除或改写 provider lock file。

因此 standalone App Server 返回 `notLoaded` 时：

- writer lock 未占用：映射 idle，可用既有 `thread/resume` + `turn/start` 继续同一个已关闭的
  Desktop/TUI thread；
- writer lock 被占用，但 Desktop IPC 能找到 owner：以 owner snapshot 覆盖为 running/idle，空闲时走
  follower start-turn；
- writer lock 被占用，且没有可路由的 Desktop owner（典型是仍打开的默认 TUI）：映射 unknown、
  `can_continue=false`。它仍在列表中显示标题/cwd/首条 preview；没有 owner route 时不能可靠读取实时任务
  文本。必须先在原 TUI 完成或退出，writer 释放后刷新即可正常恢复；
- writer lock 无法安全检查：同样映射 unknown、禁止继续。

第一版不向默认 TUI 注入按键，不抢占 writer，也不把“打开但当前 turn 也许空闲”猜成可接管。若以后让
Desktop/TUI 都显式连接官方 shared App Server daemon，可新增公开 owner route；在此之前，live TUI
热接管不属于已实现能力。

## Qoder ACP adapter

Qoder 通过 `qodercli --acp` 启动 ACP v1 stdio server。adapter 使用 Apache-2.0 的
`github.com/coder/acp-go-sdk` 作为类型化 transport；ACP 只是 agent transport，Execution registry、
run lease、deadline、origin、结果回投和恢复仍由 bridge 拥有。

### 连接初始化

每个 Qoder AgentSession 拥有一个 ACP child process 和一个 client-side connection：

1. 持久 Proxy/Execution child 在 canonical `agent_work_dir` 启动
   `qodercli --acp --cwd <agent_work_dir>`；只有不执行 prompt 的只读 discovery child 使用私有
   临时目录；
2. 发送 `initialize(protocolVersion=1)`，声明 filesystem/terminal client capabilities；
3. 新 session 调 `session/new(cwd=agent_work_dir)`；恢复 session 优先
   `session/resume(cwd=agent_work_dir)`，如果 agent 只声明 `loadSession` 则使用
   `session/load(cwd=agent_work_dir)`；
4. `Send` 调 `session/prompt`，而不是重启进程；同一 adapter session 只允许一个 prompt；
5. `Close` 对已创建/恢复的 session 调 `session/close`，随后有界终止 ACP child；
6. `Interrupt` 发 `session/cancel`，等待 prompt 返回 stop reason，再由 bridge 决定 run 终态。
7. `session/prompt` 返回后，adapter 只取得并清空序号仍匹配的 turn cancel ownership，解锁后调用
   `CancelFunc` 释放该轮 child context；迟到的旧 turn completion 不能取消较新的 turn，且它与
   `Interrupt`/`Close` 的并发取消保持幂等。

`initialize` 是 session 创建/恢复之前唯一允许自动重试的阶段。Qoder 冷启动、账号状态检查或
provider 网络偶发超过旧的 20 秒预算时，ACP SDK 会把本地 context deadline 也包装成
`-32603 Internal error`；只看 JSON-RPC 外形无法区分它与远端同形错误。adapter 因此以实际
initialize context 状态判定超时，单次预算为 45 秒，并在 caller context 仍有效时最多重启
ACP child 一次。第一次失败的 child 必须先有界关闭，重试前尚未调用 `session/new`、
`session/resume`、`session/load` 或 `session/prompt`，所以不会重复 provider session 或用户任务。
认证错误、协议错误、caller 取消和 discovery 自身的短超时均不重试。

ACP request 中的 `session/new|resume|load.cwd` 只描述 provider session 归属，不会替调用该
session 的 Qoder 内置 shell/tool 改变进程工作目录。真实回放已经复现：若持久 child 在
`cc-stand-qoder-acp-*` 中启动，即使 request 声明真实仓库，`pwd` 仍返回每次变化的空临时目录。
因此持久 child 的 OS cwd、CLI `--cwd` 和 ACP session cwd 必须是同一个 canonical workspace；
目录不可进入时应在 prompt 投递前明确失败，不能静默到空目录执行任务。只读 discovery 不执行
prompt或工具，仍可在中性目录 initialize，再用 `session/list(cwd=<workspace>)` 做有界查询。

只读 `session/list` discovery 只携带 `--acp --cwd <temp>`，不继承 execution 的 `--model`、
system prompt、名称或 bypass mode。列举持久 session 与执行模型无关；携带 `--model ultimate`
会让本可约 1 秒完成的 discovery 进入执行模型初始化并撞上 catalog deadline。普通 provider 的
短预算仍是 8 秒；Qoder 1.1.28 在 launchd 冷启动现场可超过 8 秒，因此只给 Qoder discovery
15 秒预算。这里省略 execution-only flags 既不修改 session，也避免引入缓存或后台轮询状态机。

ACP wire 没有独立 system prompt 字段；cc-stand 在启动持久 ACP child 时使用 Qoder CLI 的
`--append-system-prompt` 启动参数一次性注入 role/protocol instructions，而不是在每个
`session/prompt` 中重复拼接。由于连接和 provider session 真正持续存在，后续 prompt 保留该上下文。
接管旧外部 session 时，新 ACP child 同样携带当前 system prompt；registry 保存对应
`prompt_contract`，不兼容时拒绝以后恢复。

### `session/list`

`Agent.ListSessions` 创建只读短连接，initialize 后按绝对 cwd 调 `session/list` 并遍历 cursor。
provider 返回的数据还要在 adapter 内再次 canonicalize 并精确匹配配置 cwd，不能只信任
`session/list` 的过滤。它先映射 ACP `SessionInfo.sessionId/title/cwd/updatedAt`，再对同一
session id、同一 canonical cwd 的本地 Qoder transcript 做只读、best-effort 元数据补全：Qoder
1.1.28 返回空标题或 `Empty conversation` 时，以首条 human input 生成最多 80 rune 的单行标题，
以最近 human input 生成最多 240 rune 的任务摘要；读取失败则保留 ACP 行，不让元数据失败影响发现。
transcript 路径、内部 session id 和 cwd 必须三者一致，正文不得写日志。launchd/受保护目录可能允许
Qoder 列举 session 却不允许 cc-stand 读取 transcript；这种 `operation not permitted` 只让外部元数据
降级到 ACP 返回值，不得让 session 行消失，也不能作为历史 Proxy 排除的唯一数据源。canonical
transcript 明确返回 permission denied 时必须立即停止该 session 的路径别名搜索；只有文件不存在或
已读文件的 session/cwd identity 不匹配时才尝试其他 provider-owned 目录拼写，避免在后台权限不足时
把一次失败放大成 `session 数 × Qoder project 数` 的受限文件扫描并拖过 catalog deadline。macOS
受保护文件的单次 `open` 本身也可能在返回 permission denied 前阻塞数十秒，因此 discovery 对第一次
需要 transcript 的 session 只等待 500ms；超时或权限拒绝后，本次 list 的其余 session 全部跳过
transcript enrichment。最多一个被 OS 阻塞的只读 goroutine 会在 `open` 返回后观察取消并停止，不能
继续别名扫描或阻塞 catalog。

ACP v1 的 `session/new` 没有标准 `title` 参数。cc-stand 会继续把 Proxy 的订阅名或 Managed
Execution 的任务名通过 Qoder CLI 扩展 `--name` best-effort 传入，但 Qoder 1.1.28 的真实 ACP
session 并不保证在 `session/list.title` 中持久返回该值。因此 cc-stand 的 Managed 显示名以
Execution registry 为权威；不能把 provider title 当作恢复身份或路由键。外部 Qoder 行才使用
上述 provider/transcript 短标题兜底。ACP 的 `session_info_update` RFD 解决的是 agent 主动向 client
推送动态标题；RFD 仍把“client 请求重命名”列为潜在未来方法，所以它不能替代当前的 Qoder
`--name` 厂商扩展，也不能提供 Codex `thread/name/set` 等价保证。

Qoder transcript 的首条 human input 若严格匹配 `cc-stand/turn-input-v2` JSON envelope，或历史
`cc-stand/turn-input-v1` XML envelope，adapter 只返回不含正文的 `cc-stand-proxy` provenance。
这是元数据补强，不是唯一安全来源：bridge 以自身持久化的 `EventRecord.role=proxy + session_id`
建立单调、去重的 provider-id 负面集合，启动时随既有逐行归档加载重建，后续只在 Inbox commit 成功
后追加。因此 catalog 请求不全量解码归档、不增加 schema/table，也能排除已经轮转出当前 state slot
且 transcript 对 launchd 不可读的历史 Proxy；普通 Execution-role event 不进入该集合。

ACP v1 的稳定 `SessionInfo` 不保证 live status，因此 Qoder external row 默认
`status=unknown`、`status_source=provider`；明确继续动作由 resume/load 的真实响应确认可用性。

创建、恢复和发现必须使用同一个 canonical cwd。尤其在 macOS 上，`/var/...` 和
`/private/var/...` 可能指向同一目录，而 Qoder 会按 `session/list.cwd` 字符串精确过滤；如果只在
发现端归一化，刚创建且可恢复的 session 会被错误漏掉。

macOS launchd 默认软文件描述符上限只有 256，Qoder 扫描较多 transcript 时可能把后续失败误报成
`Unknown Error`、`Cannot change directory` 或 initialize deadline。源码 launchd wrapper 会把上限提升到
65536，并禁用 provider 自更新；这只修复资源/启动确定性，不授予目录权限。若 workspace 位于
Documents、Desktop 等受保护目录，launchd child 仍可能没有交互式 Terminal/Codex App 已获的
Files and Folders 权限。此时 provider discovery 失败隔离在该 spec，Managed registry 仍返回；用户需
给实际运行的 `cc-stand`/`qodercli` 授予该目录访问权，或使用能请求相应权限的 Desktop/前台运行方式。

### 文件系统与终端

Qoder 官方 ACP 集成通过 client capabilities 使用 IDE 文件和终端能力。cc-stand client 实现：

- `fs/read_text_file`：只允许绝对路径，按协议支持 line/limit；
- `fs/write_text_file`：只允许绝对路径，父目录按需创建，写入错误原样返回；
- `terminal/create`：在请求 cwd 启动受控进程，保存随机 terminal id；
- `terminal/output`：返回有界累计输出和 exit status；
- `terminal/wait_for_exit`：支持 context cancel；
- `terminal/kill`：终止整个进程组；
- `terminal/release`：释放完成进程，活跃进程先终止。

路径必须落在 session cwd 内；第一版不声明 additional directories。即使配置了 yolo，adapter
也不能借 ACP client capability 扩大 filesystem scope。terminal cwd 使用相同边界。
输出有固定字节上限并标记 truncation，避免无界内存增长。Close 必须有界清理全部 terminal。

### 权限与事件映射

`session/request_permission` 映射成 `core.EventPermissionRequest`，保存 ACP request id 和 option
ids。`RespondPermission` 把 bridge/user 的 allow/deny 选择映射回 ACP selected/cancelled outcome；
未知或超时请求默认 deny。Qoder `yolo` 模式仍由启动参数/ACP mode 控制，不能在 adapter 中对
任意请求静默 allow。

`session/update` 映射：

- agent message chunk → `EventText`；
- agent thought chunk → `EventThinking`；
- tool call / tool call update → `EventToolUse` / `EventToolResult`；
- plan update → `EventThinking`；
- prompt response → 恰好一个 `EventResult`，带 provider session id；
- transport/process/prompt 错误 → `EventError`。

事件通道关闭前必须保证 terminal event 最多一次，不能因为 stdout EOF 再补第二个 failure。

## 接管与继续流程

### CLI / Proxy 协议

新增显式模式：

```bash
cc-stand execute --external <provider-session-id> "task"
```

`--external` 与 `--id/--new/--fork/--ephemeral` 互斥，只按原生 id 精确匹配。Proxy 先用
`cc-stand execution list` 选择；不能按标题模糊接管。

Web/TUI 的“继续”仍先创建 ConsoleOrigin Proxy item，向 Proxy 提供精确 local/external id 和用户
指令。Proxy 根据现有协议调用 `execute --detach --id ...` 或
`execute --detach --external ...`。Web handler 不得直接调用 execution AgentSession，因为直接调用
会绕过 registry lease、deadline、result round、审批和 Proxy 决策。

### 原子接管

接管复用现有 provider revalidation、registry commit 和 durable run lease：

1. 在不持有 subscription worker mutex/registry file lock 时，以短连接重新查询精确 external id，
   验证 provider type、canonical cwd、当前 status 和 resumable capability；
2. 进入 registry 临界区，再检查该 provider identity 是否已经被另一个接管并映射到 Managed
   record；若是，复用该 local record 并执行正常单飞检查；
3. 若仍为 external，创建普通 `ExecutionSessionRecord`，保存 local id、name、agent type/cwd、
   provider id、provider source、opaque provider transport、prompt contract、origin 和首个 run；
4. commit 后启动既有 detached CLI；adapter 在这里执行真正的 resume/load。启动、resume 或 prompt
   失败都通过既有 completion callback 把 run 收敛为 `failed` 并回投 origin Proxy，不能遗留
   永久 `running` lease；
5. 用户已明确选择“继续”，因此 commit 后即成为 Managed Execution。失败记录仍保留 provider id
   和失败摘要，便于用户看见发生了什么并选择重试或新建，不做易竞态的 registry 回滚。

同一 provider identity 的两个并发接管请求在 registry 临界区竞争；只有一个能创建 running run，
另一个得到明确 “session is running” 错误，不能生成两个 local records。

## Phase 0：现有 Managed Execution 修正

外部 session 上线前先修正当前路径：

1. `/api/execution-sessions/{key}/command` 按 catalog `key` 精确解析 session，不再把
   `workspace/session-id` 与 subscription workspace key 比较；
2. handler 只创建 Proxy ConsoleOrigin item，不直接调用 `runAgentTurn(role=execution)`；
3. `EventRecord` 增加 bridge-owned `execution_session_id` 与 `exec_id`；detached child 上报时由
   `RecordExternalExecuteEvent` 从已验证的 callback 参数写入，不能信任模型内容；
4. Web/TUI 事件流按这两个字段精确过滤。旧记录只有在候选唯一时才允许 subscription fallback；
5. `CompleteExternalExecute` 继续拥有结果回投，完成/失败只产生一个 immutable result round。

## 状态与失败模式

- **provider list timeout**：保留 Managed rows，本轮省略该 provider 的 External rows并记录 debug；
  不把外部状态猜成 idle。
- **provider title 缺失/过长**：Qoder transcript 补全失败时保留 ACP identity；所有外部标题/摘要
  都有 rune 上限，不把完整 Prompt/Turn Input 直接渲染到 Web/TUI。
- **历史 Proxy provenance**：当前 state id、bridge Inbox 的 Proxy-role provider-id 投影和精确
  transcript envelope 共同排除；三者均无证据的行保持可见，不用宽泛关键词猜测并隐藏用户 session。
- **external active**：禁止接管，提示在原客户端完成/取消后刷新。
- **Codex Desktop owner active**：IPC snapshot 显示 running，禁止接管；owner 空闲后刷新再继续。
- **Codex Desktop IPC 失效**：保留 App Server catalog；若 writer 仍被占用则显示 unknown 并禁止继续，
  不回退到竞争 `thread/resume`；若 writer 已明确释放，则允许默认 transport 恢复同一 thread。
- **默认 Codex TUI 仍打开**：真实 writer lock 被占用且没有 Desktop owner route，显示 unknown 并禁止
  继续；退出 TUI、释放 writer 后刷新即可恢复原 thread。
- **resume/load not found**：显式接管 run 收敛 failed并回投 Proxy，不留下 running lease。
- **并发 registry commit 竞争失败**：返回已被接管/运行中；不会启动第二个 provider writer。
- **ACP child crash**：Session 发单一 `EventError`，detached result callback 将 run 标为 failed并回投
  Proxy。
- **permission timeout**：deny；run 是否继续由 agent决定。
- **terminal child leak**：先软终止进程组，宽限期后强杀；adapter Close 有总时限。
- **server restart**：Managed run 继续按现有 restart recovery 收敛 failed；Discovered External 无
  cc-stand 持久状态，不参与恢复。
- **service SIGINT/SIGTERM**：HTTP 先停止接收新请求，daemon 生命周期被取消并有界 join，随后
  `Server.Close` 关闭所有 live runtime/ACP child；持久 provider session id 保留供下次 resume。
  强制 SIGKILL、宿主崩溃和超出清理预算仍可能留下进程，不能把本路径描述成 crash-safe reaping。
- **late callback**：沿用 origin active exec id 与 terminal claim 校验，不能覆盖新 run。
- **用户已 sent/ignored**：只收敛 registry，不创建新 Proxy round，不发送消息。

## 并发不变量

1. 每个 Managed Execution 同时最多一个 run。
2. 每个 provider identity 同时最多一个 cc-stand Managed record。
3. 发现不持有 writer lease；接管才持有。
4. provider 网络/进程 I/O 不在 subscription worker mutex 或 registry file lock 内等待。
5. 外部发现失败不影响当前 Managed registry 的可用性。
6. 结果永远按 run origin 路由，不按 session 的 last-used subscription 路由。
7. Proxy 与 Execution catalog 分组互斥，Proxy provider id 必须被排除。
8. adapter-owned `provider_transport` 只能原样持久化和回传；bridge 不解释、不合成，且不能把带 owner
   transport 的 session fork 成失去路由的新 writer。

## API 与 UI

Runtime 左栏按 workspace 统一展示 thread，并用 `Proxy`、`Managed`、`External` badge 明确区分。
Proxy 可以与同一 cwd 的 Execution 出现在同一个 workspace 分组，便于看清上下游关系；但
`GET /api/execution-sessions`、`cc-stand execution list` 和 TUI 的 Execution catalog 只包含
Managed/External，绝不能把 Proxy 当成可接管 Execution。Execution 行展示：

- `Managed` / `External` badge；
- provider、标题、cwd、最近任务；
- `running/idle/failed/unknown` 明确状态；
- `unknown` 的解释与接管风险；
- eligible subscription 选择；
- `running` external 禁用继续；managed running 仍可看事件但不能启动第二 run。

右侧事件流只能显示当前 local session id/exec id 的事件，不再把同 subscription 的全部
Execution 事件混在一起。Proxy 流保持按 subscription 展示。

TUI Runtime 使用同一 API model与过滤逻辑；不单独复制发现或状态决策。

## 验证等级与验收矩阵

本变更按 `docs/agent-interaction-verification.md` 归类为 **L2**：它改变模型可见工具协议、
session resume语义、事件路由和 provider adapter transport，但不需要真实写入钉钉。

### L1 确定性门禁

- catalog 合并、Proxy 排除、managed/external 去重、cwd/config 去重；
- external active/unknown/idle 状态与 `can_continue`；
- 两个并发接管只有一个 local record/run；
- Web command 创建 ConsoleOrigin Proxy item，不直接启动 execution；
- EventRecord 的 session/exec id 持久化、SSE和 Web/TUI 精确过滤；
- Qoder ACP initialize/list/new/resume/load/prompt/cancel/permission/EOF 的 fake-server tests；
- ACP filesystem path scope、terminal lifecycle、output cap和 Close race tests；
- Codex thread/list pagination/status mapping、真实 advisory writer-lock probe 和 transcript fallback tests；
- Desktop IPC framing、initialize、owner discovery、snapshot overlay、follower start-turn、精确 turn terminal、
  active/wrong-cwd 拒绝，以及 opaque transport 持久化/回传 tests；
- execution result round、late callback、user terminal、restart recovery回归；
- `go test -race` 覆盖 registry、ACP prompt/permission/terminal和 event attribution。

### L2 真实 adapter 回放

- 本机 Codex App Server：同 cwd 创建/列出 thread，验证 title/status/id映射，恢复一个隔离
  thread并完成只读 prompt；
- 本机 Codex Desktop：读取同 cwd 的真实 Desktop owner snapshot；选择空闲隔离 thread，通过生产
  `codex-desktop-ipc` adapter 追加固定无工具 prompt，验证同一 thread id/transcript、精确 turn id、
  idle→active→idle 和最终结果回收；
- 本机默认 Codex TUI：在隔离 cwd 创建无工具 thread，验证进程持有 advisory writer lock 且未注册
  Desktop IPC；TUI 打开期间 catalog 必须 unknown/blocked，退出释放 writer 后才允许 App Server resume；
- 本机 Qoder ACP：initialize + session/list；创建隔离 session，prompt执行只读任务；close后通过
  list发现，resume同一 session再执行一轮。cancel与 permission round-trip使用确定性 fake ACP
  覆盖，避免为了触发权限而让真实集成测试执行不确定的高风险工具；
- 全链路使用 fake platform/store或真实 server internal endpoints，验证完成结果创建对应 Proxy
  result round；DWS send次数必须为 0；
- 保存关键 request/response/event片段和版本号，禁止记录 token、cookie或私有消息正文。

L2 若因本机未登录 provider而无法完成，必须明确标记为未验证，不能用单元测试替代并宣称通过。

## 2026-09-02 Codex Desktop IPC 与默认 TUI 实际验证记录

本轮使用 Codex CLI `0.152.1` 与 macOS Codex Desktop `152.0.7977.64`。真实 prompt 均明确要求不调用
工具、不修改文件，只返回固定文本；未调用 cc-stand/DWS 发送、审批或钉钉接口，真实 DWS 写入为 0。

- Desktop 只读：生产 adapter 通过 `~/.codex/ipc/ipc.sock` 发现当前 worktree 的真实 Desktop task，
  owner snapshot 返回现有标题、精确 cwd 与 `threadRuntimeStatus=active`；catalog 映射 running、
  `can_continue=false`。
- Desktop 续接：选择另一个空闲 Desktop task，生产 adapter 的 follower start-turn 返回精确 turn id；
  owner snapshot 状态为 idle→active→idle，最终文本为预设固定响应。原 thread id 与 transcript 文件均未
  改变，新增内容写入原 transcript，未出现新 thread/fork。
- Go 真实集成：`TestIntegrationCodexDesktopIPCList` 约 1.3 秒通过；
  `TestIntegrationCodexDesktopIPCContinue` 约 5.2 秒通过。两项均由显式环境变量提供 cwd/thread id，
  默认测试不会触碰用户 session。
- 默认 TUI 负面边界：在临时 git cwd 启动 `codex`，创建固定输出 thread。`lsof` 显示 TUI 进程直接持有
  `thread-writer-locks/<id>.lock` 与原 rollout JSONL，但没有连接 Desktop IPC socket；turn 完成后 TUI
  仍持有 writer，退出 TUI 后 lock 立即释放。因此当前版本不能对 live default TUI 做 owner-routed
  continuation；catalog 必须 fail closed 为 unknown/blocked。探针 session 测试后已删除，临时仓库移入
  Trash，不污染 Runtime catalog。
- 确定性 fake router 覆盖 Desktop status overlay、原 thread continuation/final result、active 拒绝、
  cwd 拒绝；真实 advisory lock test 同时覆盖“残留 lock 文件但未持锁”仍可继续，以及另一个 descriptor
  实际持锁时必须 blocked。Windows lock probe 交叉编译通过；Desktop IPC 本阶段只在 Unix socket 可用时启用。

该结果证明的是当前 Desktop 内部协调协议的版本快照，不把它升级为公开 Codex API 承诺。协议变化会导致
IPC probe 失败并安全降级，不得以 transcript 猜测或竞争 resume 替代 owner status。

## 2026-08-31 实际验证记录

本轮实现的可复现实测结果如下。所有真实 provider 测试都使用临时 git cwd，没有调用 DWS；
DWS 发送次数为 0。

- Codex CLI `0.151.0-alpha.7.2`：真实 App Server 完成
  `thread/start → turn/start → thread/list → thread/resume → turn/start`，恢复前后 thread id
  相同；同时验证 macOS `/var` 与 `/private/var` 的 cwd 归一化。通过，约 37 秒。
- Qoder CLI `1.1.28` + `acp-go-sdk v0.13.5`：真实 ACP 完成
  `initialize → session/new → prompt → session/list → session/close → session/list →
  session/resume → prompt → session/close`，恢复前后 session id 相同。通过，约 16 秒。
  该回放曾精确发现“创建使用 `/var`、list 使用 `/private/var` 导致返回 0 行”的问题；统一
  canonical cwd 后复测通过。
- L1：Codex/Qoder/bridge/TUI 定向单测通过；`bridge` 全量单测通过（约 248 秒）；Web 在
  15 秒单测时限下 20 个文件、94 个测试全部通过，TypeScript typecheck 和 Vite production build
  通过。
- race：外部 catalog 合并、Proxy 排除、并发接管、精确事件归因，以及 Codex/Qoder/TUI
  adapter 的相关 `go test -race` 全部通过。
- 仓库门禁：boundary、`go vet`、build、真实进程/API integration、`go mod tidy -diff`、
  `go mod verify` 通过；Qoder Windows amd64 测试二进制交叉编译通过。
- App 浏览器验收：隔离 mock API 下同时展示 Proxy、External、Managed；External unknown row
  可选择两个 origin Proxy 并继续输入，Managed running row 禁止第二次继续且显示阻断原因；
  浏览器 console error/warning 为 0。
- 当前机器的默认 Web 5 秒测试时限仍会让 4 个既有 Tooltip/键盘测试在约 5.3–8 秒处超时；
  放宽到 15 秒后 94/94 通过，本变更相关 session 测试在默认时限下也通过。
- `make test-unit-ci` 除未修改的 `agent/claudecode` 自启动 helper 用例外全部通过；该用例在本机
  安全层下拒绝“测试二进制再次启动自身”，单独运行仍被 `SIGKILL`。本阶段没有 Claude Code
  环境，也没有把 `claudecode` 加入外部发现，因此 Claude ACP Phase 3 标记为 **NOT RUN**，不能
  由 Codex/Qoder 的结果替代。

## 兼容与迁移

- registry version保持向后兼容；新增字段使用 `omitempty`/安全零值；
- 旧 Managed records没有 provider identity时仍正常展示，产生下一次 event后补齐精确归属；
- `AgentSessionInfo` 新字段为可选；未升级 provider返回 `status=unknown`；
- 旧 Managed records 没有 `provider_transport` 时继续使用 adapter 默认 resume；只有 discovery 明确返回
  opaque transport 的外部 session 才走 owner route。transport 不兼容且 writer 仍被占用时显式失败；只有
  writer 已明确释放才允许回到默认 resume，不能静默创建竞争 writer；
- 旧 Qoder stream-json tests在 ACP adapter通过 L1/L2后由等价 ACP fake-server tests替换；发布面
  只保留 ACP execution路径，避免双 transport语义漂移；
- 不自动接管历史外部 session，不批量写入 registry。
