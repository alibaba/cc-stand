# cc-stand OpenCode Agent

本文记录 cc-stand 中使用 OpenCode CLI 作为 proxy 或 execution agent 的运行约束。

## 启用方式

`cmd/cc-stand` 会注册 `opencode` agent。配置里把目标 agent 的 `type` 改成 `opencode` 即可：

```yaml
agents:
  subscription_proxy:
    type: opencode
    permission_mode: yolo
    model: anthropic/claude-sonnet-4-20250514
  execution:
    type: opencode
    permission_mode: yolo
```

`subscription_proxy` 是唯一回复决策与发送入口；`execution` agent 只能返回内部结果，
不能绕过 bridge 直接发送钉钉消息。Proxy 是否亲自执行由订阅的 `execution_policy`
决定：`required` 只路由工程任务，`auto` 可直接执行或按需委派，`disabled` 禁止委派。

全局 `agents` 只作为 runtime 模板。Proxy / execution 的实际启动目录属于订阅级
配置，不应写在全局模板里。订阅可以只覆盖当前订阅的 OpenCode 模型和工作目录：

```yaml
subscriptions:
  - id: demo
    proxy_agent: opencode
    execution_agent: opencode
    execution_policy: auto
    proxy:
      model: anthropic/claude-sonnet-4-20250514
      work_dir: /path/to/proxy-workspace
    execution:
      model: anthropic/claude-sonnet-4-20250514
      work_dir: /path/to/code-workspace
```

`proxy.work_dir` 是 proxy agent 的 cwd。该目录及父级的 `OPENCODE.md`（对应
`ProjectMemoryFile`）以及 `~/.opencode/OPENCODE.md`（对应 `GlobalMemoryFile`）
按 OpenCode 目录级规则生效；cc-stand 内置的 reply/execute/ignore 协议 prompt 仍然生效。
未配置 `proxy.work_dir` 时，proxy 继续使用 cc-stand 的订阅状态目录。

底层调用形式为 `opencode run --format json`，cc-stand 通过 stdout 上的 NDJSON
事件流驱动多轮对话。可选传入的 flags：

- `--session <id>`：resume 一个已有会话，chatID 为空时创建新会话并从 event 里回读
- `--agent <name>`：调用 OpenCode 插件里定义的具名 agent（#1210）
- `--model <name>`：显式模型；不传时由 OpenCode 使用其配置的默认模型
- `--dir <workDir>`：工作目录
- `--thinking`：始终开启思考块
- `--auto`：仅在 `permission_mode: yolo` 下追加，auto-approve OpenCode 侧未 explicit deny 的 permission
- `--file <path>`：附加图片 / 文件（图片会先在 `<workDir>/.cc-stand/opencode-images/`
  按 MIME 类型落盘为 `.png/.jpg/.webp` 再传入）

## 运行依赖

OpenCode adapter 会通过 `PATH` 查找 `opencode` CLI。交互式终端能执行
`opencode --version` 不代表 launchd 服务也能找到它，因为 launchd 默认环境很小。

macOS 常驻服务应在能找到 `opencode` 的终端中执行：

```bash
make restart
```

部署脚本会把当前完整 `PATH` 写入 LaunchAgent。若报
`opencode: "opencode" CLI not found in PATH`，先检查：

```bash
which opencode
make status
tail -f ~/Library/Logs/cc-stand.log
```

session/message 计数依赖 `sqlite3` CLI 读取 OpenCode 本地库
（`$XDG_DATA_HOME/opencode/opencode.db` 或 `~/.local/share/opencode/opencode.db`）。
`sqlite3` 缺失时 `ListSessions` 仍能返回会话列表，只是 message count 会归零，
不影响回复或执行链路。

## Permission Mode

OpenCode adapter 的模式定义在 `PermissionModes()`，只有两档，配置值会归一：

| 配置值 | OpenCode 行为 |
|---|---|
| `default` | 标准模式，tool 调用需要 permission approval |
| `yolo` | 追加 `--auto`，auto-approve 所有 OpenCode 侧未 explicit deny 的 permission |
| `auto` / `force` / `bypassPermissions` | 兼容别名，归一为 `yolo` |
| 其他 | 归一为 `default` |

cc-stand 默认全局配置里 `permission_mode` 是 `bypassPermissions`（`dingconfig` 里
subscription_proxy / execution 两处默认），OpenCode adapter `normalizeMode` 归一为 `yolo`，
因此不显式配置就是 yolo。

`default` 模式下 headless 运行遇到 permission prompt 会被 CLI 自动拒绝，
tool_use 事件里会带 rejection reason，session 会尽快退出。cc-stand 目前没有
交互 approval 链路，所以 `default` 只在你自己在 OpenCode 侧（`~/.opencode/config.json`
等）配好 permission 白名单时才可用；一般 headless 场景建议保留 `yolo`。

如需在 yolo 下仍然拦住某些 tool，请在 OpenCode 自己的 permission 配置里
显式 deny —— `--auto` 只跳过未 explicit deny 的项目，deny list 仍然生效。

## Provider 与 API Key

OpenCode adapter 实现了 `core.ProviderSwitcher`：

- `SetProviders` 注入 provider 列表，`SetActiveProvider(name)` 切换 active。
- 命中 provider 时启动子进程的 env 会追加：
  - `ANTHROPIC_API_KEY=<APIKey>`（当 `provider.APIKey` 非空）
  - `provider.Env` 中的任意 `k=v`
- provider 的 `Model` 非空时覆盖 agent 上配置的 `model`。

模型发现走 `opencode models`，结果按 provider signature + workDir 缓存到
`<CC_DATA_DIR>/projects/<project-slug>-<sha256-8B>.opencode-models.json`：

- 缓存命中时立刻返回，并异步 refresh
- 未命中时同步跑一次 `opencode models`（10s 超时），失败落到配置中显式声明的模型，
  再兜底到 `anthropic/claude-sonnet-4-20250514` / `claude-opus-4-20250514` / `gpt-4o` / `o3`

`StartInitialModelRefresh` 允许 bridge 在服务启动时主动预热缓存。

## Session 恢复

OpenCode 的 session 是 CLI 侧的持久化上下文。每次 `Send` 都会 fork 一个
`opencode run --format json ...` 子进程，通过 `--session <id>` 恢复或创建。
如果收到 `Session not found` 类的 stderr，adapter 会清空本地 stale session ID，
下一轮 `Send` 会作为新会话启动。

同一 session 保持 singleflight，Send 之间不并发；`opencode run` 每次是一次性
运行到 result 事件即结束，之后由 bridge 决定是否再次 `Send` 继续对话。

Web 控制台展示 OpenCode session 恢复命令时使用：

```bash
cd <work_dir> && opencode --session <session_id>
```

这是 TUI 模式，方便人工手动接管。cc-stand 自身在 bridge 侧不会调这条命令，
只是给用户展示。

## 图片与附件

OpenCode 目前通过 `--file` 传附件。cc-stand 会在 session workDir 下的
`.cc-stand/opencode-images/` 目录里按 MIME 类型（`image/png` / `image/jpeg` /
`image/webp` / 默认 `.png`）落盘图片，再把落盘路径追加到 `--file`。文件附件
沿用相同参数，不做二次落盘。

## 内存文件

- Project memory：`<abs(workDir)>/OPENCODE.md`
- Global memory：`~/.opencode/OPENCODE.md`

`OPENCODE.md` 归 OpenCode CLI 自己按目录规则加载；cc-stand 只在编辑器 UI 里
把这两个路径暴露给用户，不主动改写。

## 已知失败模式

- `opencode: "opencode" CLI not found in PATH`：运行的 `cc-stand` 二进制没有找到
  `opencode`，需要先按 https://github.com/opencode-ai/opencode 安装并把 CLI 放进
  launchd 能看到的 PATH（一般走 `make restart`）。
- `unknown agent "opencode"`：运行的 `cc-stand` 二进制没有导入 `agent/opencode`，
  需要使用包含 OpenCode 注册的本地构建并重启服务。
- stderr 含 `Session not found`：本地 session ID 已在 OpenCode 侧被清理，adapter
  会自动清空 stale ID，下一次 `Send` 作为新会话启动，不需要人工干预。
- `default` 模式下 tool_use 被自动拒绝：cc-stand 未提供交互 approval，headless
  运行遇到 permission prompt 会被 CLI 自动拒绝。默认全局是 `yolo`，只有显式配
  `permission_mode: default` 才会走到这条路径。修复方式：改回 `yolo`（推荐，
  与全局默认一致），或在 OpenCode 侧显式配好 permission 白名单。
- session/message 计数缺失：`sqlite3` CLI 未安装或 OpenCode DB 路径缺失。业务链路
  不受影响，只是 Web 控制台展示的 message count 会归零。
