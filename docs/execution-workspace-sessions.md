# Execution Workspace / Session 设计

> 状态：已采纳。本文约束 cc-stand 的 execution workspace、session、run
> 以及 proxy 选择 execution session 的协议。
>
> Proxy/Execution 的统一消息流、session 单飞、回调路由和恢复规则见
> `docs/message-processing-concurrency.md`。
> 后台任务的用户回执、状态核对和结构化 milestone 演进见
> `docs/execution-progress-design.md`。
> 同 cwd 的 Codex/Qoder 外部 session 发现、接管、Proxy 排除和 ACP adapter 见
> `docs/external-execution-sessions.md`。

## 背景

旧实现把 execution workspace 和 agent session 混在一起：

- 默认 execution workdir 是 `execution-workspaces/<subscription>/<date>`；
- execution session key 直接由 workdir 推导；
- 每个订阅只有一个 worker `execItem` 槽位；
- proxy 只能发起 execution，不能选择已有 execution session，也缺少查询某个
  session 正在做什么、之前做过什么的稳定协议。

这导致两个问题：

1. 日期切换会隐式切换 session，看起来像 session id 一直变。
2. workspace 和 session 不可分，无法支持同一个 workspace 下多条任务线。

## 核心模型

Execution 有两个目录概念：

- **agent work dir / cwd**：执行 agent 进程运行的代码仓库目录。配置来源是
  `subscription.execution.work_dir` 或 agent 配置中的 `work_dir`；用户可把它指向任意代码仓库。
- **execution state workspace**：cc-stand 自己保存 session registry、run 记录和
  execution memory 的目录。它必须在 `runtime.data_dir` 下，不能污染代码仓库。

Execution state workspace 对应可复用任务线的 cc-stand 状态目录。

```text
execution state workspace
  ├── <session-id-a>
  ├── <session-id-b>
  └── .cc-stand-execution.json
```

state workspace 选择规则：

- 订阅未配置 `execution.work_dir` 时：
  `~/.cc-stand/execution-workspaces/<YYYY-MM-DD>`
- 配置了 `execution.work_dir` 时：将该 agent cwd 规范化后生成稳定目录名，
  存到 `${runtime.data_dir}/execution-workspaces/<repo-name>-<hash>`。

session 目录直接位于 workspace 下，不再额外增加 `sessions/` 层。

```text
~/.cc-stand/execution-workspaces/2026-06-29/login-timeout-b7k2
~/.cc-stand/execution-workspaces/higress-a1b2c3d4/url-39f1ad
```

## 身份与状态

execution session identity 是：

```text
workspace + session_id
```

不包含 subscription。subscription/proxy 是调用方，不拥有 execution workspace。
session record 会记录 origin/last-used subscription 和 item，供审计和 UI 展示。
session record 也会记录 `agent_work_dir` 和 `agent_type`。恢复命令必须使用创建该
session 的 agent 类型，例如 Claude Code session 用 `claude --resume`，Codex session
用 `codex resume`，并在 `agent_work_dir` 下执行。

Codex execution session 默认保留 exec 来源，不自动加入 Codex App 的任务列表；
可以通过 Codex Agent 的 `options.expose_in_codex_app: true` 显式开启。
`agent_work_dir` 仍是显式打开或恢复 thread 时使用的本地项目目录；多个 execution
session 即使共享该目录，默认也不会由 cc-stand 改写 transcript 元数据来注册到 App。
未配置 `subscription.execution.work_dir` 时，agent cwd 会回退到 session state dir。
开启 Codex App 可见性后，thread 展示名称必须使用 `ExecutionSessionRecord.Name`，不能把完整
execution prompt 或冷启动上下文当标题。新建、自动命名、fork 和恢复都沿用 registry 中的稳定
session 名称；命名失败不改变 registry 状态或 execution 成败。

每个 session 同一时间只允许一个 run。`--id` 指向 running session 时不排队，
直接报错并提示等待、fork 或新建 session。

外部 App 临时对话还拥有源单聊的路由 lease，见
[主动会话设计](agent-initiated-conversation-design.md)。旧 Inbox 的状态和历史会保留，但在
lease 生效期间不能从它们新启动 Execution 或重跑 Proxy。准入按 `pollMu → worker → Store`
边界重新检查所有权，拒绝前不得生成 running registry 或启动进程。准备 session 所需配置
使用同一快照；interrupt/recovery 等持有 registry 锁的路径也先取配置，不能反向取得配置锁。

registry 的 running claim 早于 Inbox 的 `AsyncExec/ActiveExecIDs` 写入，崩溃可能只保留前者。
临时对话不能仅凭 Inbox 没有执行引用推断源空闲；仍有该源的 running claim 或 registry 读取
失败时拒绝接管，保留原审计，直到现有恢复/对账流程明确其结果。

## Agent 配置解析

订阅上的 `proxy_agent` / `execution_agent` 字段优先按顶层 `agents` 配置名解析。
Web 控制台也允许直接保存已注册 agent 类型，例如 `codex`、`claudecode`、`qoder`。
当字段值不是顶层配置名、但正好是已注册 agent 类型时，bridge 使用对应角色的默认
模板作为基础配置：

- `proxy_agent: codex` 继承顶层 `agents.subscription_proxy` 的非类型字段，并把
  `type` 覆盖为 `codex`；
- `execution_agent: codex` 继承顶层 `agents.execution` 的非类型字段，并把
  `type` 覆盖为 `codex`。

如果字段值既不是顶层配置名，也不是已注册 agent 类型，则仍然报
`agent config "<name>" not found`。这个错误属于配置错误；启动阶段不得创建
`running` session，也必须通过执行失败回调通知用户。

订阅还可以对选中的 agent 模板做部分覆盖：

- `subscription.proxy.model` 覆盖当前订阅 proxy agent 的模型；
- `subscription.proxy.work_dir` 覆盖当前订阅 proxy agent 的真实 cwd；它只改变
  proxy 启动目录和目录级 `AGENTS.md` 生效范围，不改变 proxy session 仍按订阅隔离的身份；
- `subscription.execution.model` 覆盖当前订阅 execution agent 的模型；
- `subscription.execution.work_dir` 覆盖 execution agent 的真实代码 cwd；
- 其他非空 `AgentConfig` 字段（如 `permission_mode`、`options`）同理。
  `system_prompt` 对 proxy 不作为用户配置面暴露；proxy 的最终 system prompt 是
  cc-stand 内置协议 prompt，详见 `docs/proxy-workspace-design.md`。

覆盖是“选中模板 + 订阅字段叠加”，不要求订阅级 `proxy` / `execution` 重复写
`type`。例如 `execution_agent: codex` 加 `execution.model: gpt-5.5` 会使用顶层
`agents.execution` 的默认权限和提示词，把 type 切成 `codex`，再把模型改成
`gpt-5.5`。

Proxy workspace 的 AGENTS.md、Subscription memory snapshot、cwd 校验和 session 重置
规则由 `docs/proxy-workspace-design.md` 约束。Execution workspace 的 session registry
规则仍以本文为准。

## CLI 协议

```bash
# 新建保存 session；name 必填，id 由系统生成
cc-stand execute --new --name "排查登录超时" "task"
cc-stand execute --new --agent codex_project --name "另一条任务线" "task"

# 复用已有 idle session；不存在时报错；running 时报错并提示 fork
cc-stand execute --id login-timeout-b7k2 "task"

# 从已有 session fork 新 session；source 可以 idle/running；name 必填
cc-stand execute --fork login-timeout-b7k2 --name "验证另一条修复路径" "task"
cc-stand execute --fork 'external:codex:/path/to/repo:provider-id' --name "外部分叉" "task"

# 一次性执行；不进入可复用 session registry
cc-stand execute --ephemeral "task"

# 兼容兜底：自动 new，name 从 task 截断生成
cc-stand execute "task"
```

互斥关系：`--id`、`--external`、`--new`、`--fork`、`--ephemeral` 五选一。
`--agent` 只用于新建，可指定配置名或唯一 Agent 类型。裸调用等价于自动
`--new`。

`--id` 只接受已存在的 session id，不按 name 匹配，也不自动创建。这样 proxy 的
误解会暴露为错误，而不是悄悄创建错误任务线。

## Proxy 可见性

proxy 不猜目录，必须通过工具查询：

```bash
cc-stand execution list
cc-stand execution status --id <session-id>
cc-stand execution history --id <session-id>
```

返回内容包含 session id、name、workspace、status、current_task、最近结果摘要和
run history。完整工具事件仍挂在 inbox item 上，session registry 只保存面向选择
session 的结构化摘要。

## Registry

每个 workspace 内有一个 cc-stand registry：

```text
<workspace>/.cc-stand-execution.json
```

该文件记录：

- session id/name；
- agent type 和 agent work dir；
- 底层 agent session id（如 Claude session UUID）；
- status/current_task/summary；
- origin/last-used subscription 和 item；
- runs。

普通 run 不设默认总时限，旧 `options.timeout_mins` 不再生效；新 run 的 `deadline_at` 为空。
保留该字段以兼容明确截止时间的协议响应。启动阶段用 30 秒进程登记 lease，登记后依靠
独立心跳续租检查管理关系，不按累计运行时长终止任务。前台与 detached CLI 均登记并续租。

它不取代全局 `state.json`。`state.json` 继续保存 daemon、poll、inbox、proxy
session 等 bridge 全局状态。

## Summary 策略

第一版 summary 由 bridge 规则生成，不要求 execution agent 输出结构化 JSON：

```text
summary = "最近任务：" + task + "\n结果：" + truncate(result, N)
last_result_summary = truncate(result, N)
```

后续可以让 execution prompt 输出结构化 footer，或单独跑 summary agent，但不作为
当前核心路径依赖。

## 失败处理

`cc-stand execute --detach` 的子进程必须把启动阶段和运行阶段错误回调给 bridge，
不能只写入 detached log。典型错误包括：订阅引用了不存在的 agent config、
agent CLI 启动失败、`StartSession` / `Send` 失败，以及 agent 事件流异常关闭。

失败处理的不变量：

- `execute --detach` 在返回前必须先让 bridge 持久化 run、`exec_id` 和 deadline；返回
  `accepted` 只表示 cc-stand 已受理并启动受控 child，不表示底层 Agent 健康或已有阶段结果。
- `/api/internal/execute/start` 只有在 agent 配置已成功解析后，才把可复用 session
  写入 `.cc-stand-execution.json`。因此 `agent config "codex" not found` 这类配置错误
  不得留下永久 `running` 的 session record。
- start 成功后的运行失败必须调用 `/api/internal/execute/result`，由
  `CompleteExternalExecute` 将 saved session 标记为 `failed`，记录 run error，并把
  错误作为 execution result 投递回 proxy 决策。
- execution 完成或失败都会产生浏览器通知：成功走 `execution_done`，失败走 `failed`。
  这只是通知和状态更新，不绕过 reply / approval 策略，也不直接发送钉钉消息。
- ephemeral run 仍不进入 session registry；但失败同样要回调 bridge 并通知用户。
- detached execution 的 PID/watchdog 按 `exec_id` 登记在当前 server 进程内存中，同一 item 的多个
  run 互不覆盖。Web 的 inbox 级中断会终止该 item 的 Proxy 和全部 Execution，并把 item 标为
  `user_interrupted`；`execution interrupt <session_id>` 则只终止该 session 当前的 exec，不改写
  item 的用户终局状态，其他 Execution 可以继续。bridge 先发软中断，宽限期后进程仍存活则强制
  终止。PID 不写入 state/registry；detached child 在启动 Agent 前自登记 PID，并周期续租。server
  重启后 stale round 先收敛持久状态，旧 child 续租收到 `already_finished` 后取消自身 Agent session
  并触发进程级退出栅栏；即使 backend 忽略 context，也不会成为无人管理的后台任务。短暂续租错误
  允许连续重试，避免一次网络抖动误杀健康任务。
- child 与 bridge 使用同一管理 lease；只有兼容调用方明确提供 deadline 时才执行总时限。正常完成、失联、用户中断和 restart recovery
  对 `exec_id` 竞争一次性终态；只有胜出路径可以回投一个结果 Round。timeout 先回投 failed result，
  再由 Proxy 按 Turn Decision/发送策略给用户结论。
- PID 登记后 bridge 还维护短 heartbeat lease；child 周期续租。连续续租失败导致 child 退出时，bridge
  会在 lease 到期后收敛 failed，不依赖任务最长运行时间。
- `/execute/start` 完成 origin/run 持久化时就登记无 PID 启动登记 lease；即使 detached parent 在
  child 启动后、PID 回报前退出，watchdog 仍会按启动登记 lease 收敛。PID 迟于 terminal callback 到达时
  返回 `already_finished`，detached parent 把它视为已受理终态，child 则停止运行；不会把已完成 run
  重新登记为 running。parent 自身的 PID 注册失败时会等待软中断并在宽限期后强杀 child。
- server 重启时，origin item 的 `active_exec_ids` 会被清空，registry 中对应的 running run 会标记
  failed 并释放 session lease，同时失败事实进入独立结果 Round；已发送的承接 plan 保持 sent，不能
  被恢复逻辑改写成未发送。
- 用户终局动作优先于 late execution callback：如果原始 inbox item 已经是 `sent` 或
  `ignored`，后续 execution result 只用于收敛 session run 状态和发出内部完成事件，
  不能再注入 worker pending 队列、不能创建新的待审批 round，也不能把已发送回复改回
  draft。`superseded` 不属于用户终局动作；多个 execution 并发完成时，后续结果仍可继续
  合并到承接结果的新 round。
- result callback 接管原始 item 必须是一次 store 原子决策：确认没有被用户终局动作截断后，
  在同一次 state commit 中将 origin 收敛并插入确定 ID 的结果 Round；不能先完成 origin、再把结果
  暂存在 worker 内存。`sent`/`ignored`
  后到达的 streaming event callback 同样忽略，不再 append execution events 或广播
  `agent_event`。
- child 选定 terminal payload 后，HTTP/落盘失败只能在 run deadline 加投递宽限期内重试同一
  payload；不能再用“回调失败”构造第二份 execution failure。非终态 event 上报使用短 deadline，
  不能卡住 terminal callback；terminal 持久化确认前继续 heartbeat 续租。watchdog 按 lease generation
  校验，已失效的旧 timer 不能误杀新 lease。内存 terminal claim 不会让续租提前返回
  `already_finished`；只有 origin active exec 已持久移除或结果 Round 已落盘后才能关闭 child lease。
  确定 ID 的 queued 结果 Round 若在 worker activation 前遇到重启，会在 server 可服务后自动恢复到
  Proxy 队列。

## Fork

cc-stand 的 `--fork` 使用来源 Agent 的原生能力，语义如下：

- source session 必须存在；
- 新 session 必须有 `--name`，id 由系统生成；
- source running/idle 都允许 fork；
- fork 后新 session 的 runs/events/summary 独立记录；
- 保留来源 `agent_type`、配置名（有记录时）、provider session ID 和工作目录；
- 不创建 Git worktree，provider 必须返回不同的 session ID；
- claudecode 使用 `--resume <source-agent-session-id> --fork-session`，Codex 使用
  `thread/fork`；共享 ACP adapter 仅在 provider 宣告 `session/fork` 时使用该方法。

旧记录没有配置名时按来源类型和工作目录选择当前配置，不能把订阅当前默认配置的模型、
权限或 provider 选项跨 Agent 携带。adapter 无法分叉时通过 Execution 失败回调告知
发起本轮的 Proxy。

如果 source 尚未产生可 resume 的底层 agent session id，则 fork 失败，提示稍后重试。

设置页的原生终端续聊入口与限制见 [会话终端恢复设计](session-terminal-resume-design.md)。
