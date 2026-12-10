# cc-stand Codex Agent

本文记录 cc-stand 中使用 OpenAI Codex CLI 作为 proxy 或 execution agent 的运行约束。

## 启用方式

`cmd/cc-stand` 会注册 `codex` agent。配置里把目标 agent 的 `type` 改成 `codex` 即可：

```yaml
agents:
  subscription_proxy:
    type: codex
    permission_mode: suggest
    model: gpt-5.5
  execution:
    type: codex
    permission_mode: auto-edit
```

Codex adapter 会把 `model: default` 或配置页传入的 `Default` 归一为 `gpt-5.5`。
这是 cc-stand 对 Codex CLI 的兼容层：ChatGPT 账号模式下 Codex CLI 不接受
`--model default`，必须传明确模型名。

`subscription_proxy` 是唯一回复决策与发送入口；`execution` agent 只能返回内部结果，
不能绕过 bridge 直接发送钉钉消息。Proxy 是否亲自执行由订阅的 `execution_policy`
决定：`required` 只路由工程任务，`auto` 可直接执行或按需委派，`disabled` 禁止委派。

全局 `agents` 只作为 runtime 模板。Proxy / execution 的实际启动目录属于订阅级
配置，不应写在全局模板里。订阅可以只覆盖当前订阅的 Codex 模型和工作目录，不必
新增顶层 agent：

```yaml
subscriptions:
  - id: demo
    proxy_agent: codex
    execution_agent: codex
    execution_policy: auto
    proxy:
      model: gpt-5.5
      work_dir: /path/to/proxy-workspace
    execution:
      model: gpt-5.5
      work_dir: /path/to/code-workspace
```

`proxy.work_dir` 是 proxy agent 的 cwd。该目录及父级的 `AGENTS.md` 按 Codex
目录级规则生效；cc-stand 内置的 reply/execute/ignore 协议 prompt 仍然生效。
未配置 `proxy.work_dir` 时，proxy 继续使用 cc-stand 的订阅状态目录。

bridge 传入的 `system_prompt` 会映射为 Codex 配置项 `developer_instructions`：

- exec backend：每次 `codex exec` / `codex exec resume` 都追加
  `-c developer_instructions=...`；
- app-server backend：启动 `codex app-server` 时追加同一配置。

因此 cc-stand 协议与 memory Read Protocol 和 Codex 自己按 cwd 加载的
`AGENTS.md` 同时生效。`system_prompt` 不能只参与 session hash 而不实际传给 Codex。
该映射只承载静态协议；订阅 memory、todo、handoff 和最近聊天只在 fresh session 的
首条 user message 中作为低权限历史参考注入。

## 运行依赖

Codex adapter 会通过 `PATH` 查找 `codex` CLI。交互式终端能执行 `codex --version` 不代表 launchd 服务也能找到它，因为 launchd 默认环境很小。

macOS 常驻服务应在能找到 `codex` 的终端中执行：

```bash
make restart
```

部署脚本会把当前完整 `PATH` 写入 LaunchAgent。若仍报 `codex CLI not found in PATH`，先检查：

```bash
which codex
make status
tail -f ~/Library/Logs/cc-stand.log
```

## Permission Mode

Codex adapter 支持的模式与 Claude Code 不完全相同：

| 配置值 | Codex 行为 |
|---|---|
| `suggest` | 默认安全模式 |
| `auto-edit` | 自动编辑，仍保留沙箱保护 |
| `full-auto` / `auto` | Codex full-auto |
| `yolo` | 绕过审批和沙箱，仅用于受控环境 |
| `bypassPermissions` | 兼容 cc-stand / Claude Code 现有配置，等同于 `yolo` |

如果配置了 Claude Code 风格的 `plan`，Codex 会回退到 `suggest`。

## Session 恢复

Codex app-server 的会话分两层：thread 是可持续恢复的上下文，turn 是 thread 内的一次
执行。同一 thread 同时只能有一个 active turn；cc-stand 不会并发调用 `turn/start`。
新消息到达 active turn 时，app-server backend 使用 `turn/steer`，并把当前 turn ID
作为 `expectedTurnId` 原子前置条件。turn 已结束或不支持 steering 时，bridge 退化为
interrupt 当前 turn，等待其退出后再 resume 同一 thread。`turn/interrupt` 同时要求
thread ID 和 turn ID；`thread/resume` 只恢复上下文，不代表允许并行启动新 turn。

exec backend 没有等价的 steer 协议，因此使用 interrupt、等待旧进程退出、再 resume
同一 thread 的路径。无论 backend 如何选择，同一 session 始终保持 singleflight。

Codex runtime 的 `options.expose_in_codex_app` 控制 exec backend 是否把 transcript
加入 Codex App 或交互式 Codex 会话列表。未显式配置时，proxy 默认为 `true`，
execution 默认为 `false`。可以在顶层 Agent 模板设置用户级默认值，也可以在订阅的
`proxy.options` / `execution.options` 中覆盖。关闭时 transcript 保留 Codex 原始的
`source=exec` 和 `originator=codex_exec`；cc-stand 仍通过自己的 execution registry
保存底层 thread ID，并支持显式 resume。

可见的 Codex thread 建立后，cc-stand 通过 app-server `thread/name/set` 写入简短名称：
Proxy 直接使用订阅名称（缺失时回退 subscription ID），Execution 使用 execution session 的
名称（裸 `execute` 默认从任务正文压缩生成，`--new/--fork --name` 使用显式名称）。app-server
backend 直接在当前连接命名；exec backend 在 `thread.started` 返回 thread ID 后启动短生命周期
app-server 客户端命名。命名失败只记录告警，不影响 turn、thread ID、execution result 或恢复。
实现不得直接修改 Codex SQLite；兼容性以 Codex 官方命名协议为边界。

Web 控制台展示 Codex session 恢复命令时使用：

```bash
cd <work_dir> && codex exec resume <session_id>
```

读取 rollout 做 handoff 时，adapter 跳过 AGENTS/environment 等独立注入上下文；bridge
再把 fresh user message 的 cold-start wrapper 归一化为其中的 `本轮新增任务`。JSONL
scanner 支持最大 32MB 单行并显式返回扫描错误，避免大段 developer instructions 出现在
真实消息之前时把后续历史静默截断。

## 已知失败模式

- `unknown agent "codex"`：运行的 `cc-stand` 二进制没有导入 `agent/codex`，需要使用包含 Codex 注册的本地构建并重启服务。
- `The 'default' model is not supported when using Codex with a ChatGPT account`：旧版本会把 `default` 原样传给 Codex CLI。更新后 cc-stand 会把它归一为 `gpt-5.5`；手动配置时也可以直接写 `model: gpt-5.5`。
- `codexSession: start: context canceled`：本轮消息投递前上下文已被取消，通常是用户中断、服务重启或 worker turn 被替换导致。消息不会被投递给 agent，cursor 会保留给后续重试或人工处理。
- UI 中出现原始 `{"action":"ignore"...}`：这是 proxy 输出结构化 ignore 决策但未调用 CLI 工具的 fallback 展示问题。bridge 应只把 `reasoning` 作为 ignore 原因，没有 `reasoning` 时保持为空。
