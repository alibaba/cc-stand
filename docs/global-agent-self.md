# 全局助手会话角色实现说明

> 状态：已实现并扩展；2026-09-10 收敛到统一内部消息入口。关联 issue：676635、678371。

本文记录「我自己」和受信任群聊作为全局 Agent 入口时的职责边界、CLI 能力和发送策略约束。

## 背景

cc-stand 原有订阅模型面向某个钉钉单聊或群聊：proxy agent 读取该会话的新消息，决定
`reply`、`execute` 或 `ignore`。用户还需要一个「我自己」入口，用自然语言操作
cc-stand 本身，例如：

- 找人或找群并创建订阅。
- 向已有订阅发送内部通知、询问或交办持续事项。
- 查看 daemon、DWS、inbox、execution 状态。
- 中断正在跑的 execution session。
- 发现 cc-stand 自身 bug 时提交反馈 issue。

全局角色不新增独立状态机，也不改变 Web 审批或发送语义。订阅通过
`dingconfig.SubscriptionConfig.AgentRole` 显式选择 `standard` 或 `global`；旧配置中
带 `owner_name` 的「我自己」订阅继续等价于 `global`，无需迁移即可工作。

`owner_name` 只表达当前 DWS 登录用户的身份，不再同时作为通用的会话权限字段。
群订阅要成为全局入口必须显式设置 `agent_role: global`。
为降低误配置风险，只有名称包含 `cc-stand`（大小写不敏感）的群订阅可以开启该角色；
群名只是显式意图标记；真正的授权边界是用户明确选择并确认的受信任群，以及该订阅的
`trigger_scope`、触发关键词和发送策略。

## 设计原则

1. 「我自己」全局助手只负责操作 cc-stand；全局群同时保留普通群订阅的消息代理能力。
2. 给别人或群发消息时，必须找到或创建目标订阅，再用目标订阅的 proxy 流程处理。
3. 目标订阅的 `allow_extended_send` 必须处于开启状态才能从主动轮次对外回复；随后由目标订阅
   自己的 `send_policy` 裁决草稿或发送，全局助手不新增额外审批层。
4. 工程排查、代码修改、测试、部署等工作仍交给 execution agent；全局助手不直接跑工程命令。
5. 管理员请求与普通订阅请求复用同一消息、Inbox 和 worker。Bridge 持久化必要的管理员授权
   事实供回传和恢复校验，不新增协调状态机；详见 `cross-subscription-mission-design.md`。

## Prompt 行为

`bridge/prompts.go` 在构建 proxy system prompt 时调用：

```go
isGlobalAgent := sub.IsGlobalAgent()
```

当 `isGlobalAgent` 为真时，prompt 会把授权消息解释为“用户本人给 cc-stand 的指令”，
而不是外部聊天请求。「我自己」入口和全局群入口使用相同 CLI 能力，但保留不同的会话说明。

## 全局群权限不变量

全局群既是普通订阅，也是把 cc-stand 全局能力授予受信任群成员的控制入口：

- 只有群订阅可以显式开启全局角色，且订阅保存的群名称必须包含 `cc-stand`；关闭角色不受名称限制。
- 全局群仍按 `trigger_scope`、触发关键词和批处理窗口接收、聚合和处理消息，与普通订阅一致。
- 所有被触发并进入全局群 Agent 上下文的消息都可以请求操作全局配置；因此只应对成员可信的群开启，并在开启前二次确认。
- `trigger_scope=none` 仍可完全停止触发；`others`、`all`、`me` 的语义不因全局角色改变。
- Web 控制台发起的 proactive 指令仍视为所有者授权操作。

关键约束：

- `reply` 只向当前订阅汇报，来源身份和当前 Turn 由 harness 绑定。
- 操作联系人或群时，先用 `search`、`subs list`、`subs show` 找稳定目标字段。
- 只有没有匹配的目标订阅时才创建；需要复用已有订阅设置或 Proxy 记忆时用 `subs fork`，
  从零创建时才用 `subs add`。
- 全局/self 与普通订阅统一使用 `subs message`。简单通知和单次问答不创建 Mission；持续跟进
  时关联 Mission。开启全局管理即具备主动协调资格，目标仅需启用，不修改目标配置。
- 所有已启用订阅均可沿原消息 `--in-reply-to` 或已参与的 Mission 向发起方回传；
  回传授权不扩展到第三方。权限绑定角色事实、参与者和组织/路由，提交及执行前都会重查。
- `subs proactive`、`subs send` 和控制台直接指令接口仅供本人操作；CLI 与 API 均拒绝全局
  和普通 Proxy 通过这些入口交办。订阅管理、审批和调度管理仍按管理员角色授权。

## 新增 CLI

### 搜索

```bash
cc-stand search person <query> [--json]
cc-stand search group <query> [--json]
cc-stand search top [--limit N] [--exclude-muted] [--json]
```

实现文件：`cmd/cc-stand/search_cmd.go`。

这些命令直接调用现有 API：

- `/api/search/person`
- `/api/search/group`
- `/api/conversations/top`

`person` 和 `group` 使用手写 flag 扫描，支持 `cc-stand search person 张三 --json`
这种 query 后置 flag 形式，避免把 `--json` 拼进搜索词。

### 订阅管理

```bash
cc-stand subs add --type user|group --target <id> --name <name> [--target-open-id <id>] [--send-policy approval|auto|always]
cc-stand subs fork <source-id> --target <id> --name <联系人或群名> [--type group|user] [--target-open-id <id>]
cc-stand subs edit <id> [--name ...] [--send-policy ...] [--mode ...] [--rules ...]
cc-stand subs set-policy <id> <approval|auto|always>
cc-stand subs set-role --confirm <id> global
cc-stand subs set-role <id> standard
cc-stand subs enable <id>
cc-stand subs disable <id>
```

实现文件：`cmd/cc-stand/subscriptions_cmd.go`。

`subs fork` 默认目标类型为群聊；目标为单聊时传 `--type user`，并使用搜索结果中的稳定
`userId`/`openDingTalkId`。它通过 `/api/subscriptions/:source-id/fork` 复用来源设置、work dir
和长期 Proxy 记忆，同时为目标创建独立 state dir/session；全局订阅不能作为来源。

`subs add` 和 `subs edit` 同时支持 `--agent-role standard|global`。CLI 开启全局角色时必须
显式传入 `--confirm`，切回 `standard` 不需要确认。这些命令通过
`/api/subscriptions` 读取和更新完整订阅配置。默认值和校验仍由后端
`dingconfig.ApplyDefaults`、`Validate` 负责。

已有命令继续保留：

```bash
cc-stand subs list
cc-stand subs show <id>
cc-stand subs rm <id>
cc-stand subs message --to <id> --stdin
cc-stand subs message --to <id> --mission <mission_id> --stdin
cc-stand subs dismiss-all <id>
```

`subs proactive <id> <text...>` 和 `subs send <id> <text...>` 保留给本人 CLI、Web/TUI 控制，
全局助手不调用它们。收敛不改变系统 scheduler 创建主动轮次的实现。

### Execution 中断

```bash
cc-stand execution interrupt <session_id>
```

实现文件：`cmd/cc-stand/action.go`、`bridge/execution_sessions.go`。

流程：

1. 调用 `/api/internal/execution/interrupt` 并提交 `session_id`。
2. bridge 在 session registry 中解析它当前的 running `exec_id`。
3. 只中断该 exec 对应的受控进程，并通过终态 CAS 将 run 标记为 failed。
4. 失败事实回投 Proxy，由 Proxy 决定是否说明、重试或用 `execute --new` 切换任务线。

它与 Web 的 inbox interrupt 不同：不会把整个 inbox item 标为 `user_interrupted`，也不会打断
当前 Proxy turn 或同一 item 下的其他 Execution。

### 定时任务

```bash
cc-stand schedule add --sub <subscription_id> --cron "0 9 * * *" --prompt "..."
cc-stand schedule add --self --cron "0 18 * * *" --prompt "..."
cc-stand schedule add --sub <subscription_id> --once "2026-07-16T09:00:00+08:00" --prompt "..."
cc-stand schedule add --self --once "2026-07-16 18:00" --prompt "..."
cc-stand schedule list
cc-stand schedule show <schedule_id>
cc-stand schedule run <schedule_id>
cc-stand schedule runs <schedule_id>
cc-stand schedule enable <schedule_id>
cc-stand schedule disable <schedule_id>
cc-stand schedule pause
cc-stand schedule resume
cc-stand schedule status
```

schedule 只负责定时触发目标订阅或「我自己」全局助手的 proactive round。
对外发送仍进入目标订阅 proxy，并按目标订阅自己的 `send_policy` 裁决。
`--cron` 和 `--once` 严格二选一；`--once` 接受 RFC3339 或本地时间
`YYYY-MM-DD HH:mm`。一次性任务自动尝试后会保留 job 和 history，并持久化为 disabled；
手动 `schedule run` 不会消耗未来的一次性触发，daemon 停止期间错过的触发不会补跑。

### 本机诊断和反馈

```bash
cc-stand doctor [--json]
cc-stand daemon status|start|stop [--json]
cc-stand logs [--lines N] [--source auto|data|launchd] [--grep text] [--json]
cc-stand issue create --title <title> [--actual ... --expected ... --steps ... --impact ...]
```

实现文件：

- `cmd/cc-stand/main.go`
- `cmd/cc-stand/daemon_control_cmd.go`
- `cmd/cc-stand/logs_cmd.go`
- `cmd/cc-stand/issue_cmd.go`

这些命令让「我自己」入口能完成常见本机排障：

- `doctor --json` 汇总 server、daemon、DWS 和依赖状态。
- `daemon status/start/stop` 通过 server API 管理 in-process daemon。
- `logs` 读取 data-dir 和 launchd 日志尾部，供用户或全局助手定位问题。
- `issue create` 默认生成 cc-stand issue 模板，并在可用时通过内部 Code issue 接口提交；不可用时输出可手动粘贴的报告。

## 发送策略不变量

全局助手没有自己的对外发送策略。它只负责把用户指令路由到目标订阅。

```text
用户 -> 「我自己」订阅
  |
  | search/subs list/subs fork|add
  v
目标订阅
  |
  | subs message
  v
目标订阅 proxy agent
  |
  | allow_extended_send=true 时 reply / reply --draft；或 execute / ignore
  v
bridge 按目标订阅 send_policy 裁决
```

这意味着：

- `allow_extended_send=false` 的目标订阅不能从 proactive item 对外回复。
- `approval` 订阅仍先生成草稿。
- `auto` 订阅普通 `reply` 直接发送，`reply --draft` 仍审批。
- `always` 订阅 `reply` 和 `reply --draft` 都直接发送。

全局助手不能绕过目标订阅直接调用 DWS send。

## 测试覆盖

主要测试位于：

- `bridge/prompts_test.go`
- `cmd/cc-stand/action_test.go`

覆盖点：

- 普通订阅 prompt 保持原行为。
- `owner_name` 订阅 prompt 包含全局助手边界和 CLI 指引。
- `agent_role=global` 群订阅同时包含普通订阅行为和全局 CLI 能力。
- 全局群保留普通订阅能力，按 `trigger_scope` 处理群成员消息，同时允许被触发的消息请求全局操作。
- Web 和 CLI 都能在 `standard`、`global` 之间切换订阅角色。
- prompt 不引导 `subs send`、直发或绕过目标订阅 proxy。
- `search person/group/top` 使用正确 API path，`--json` 不进入 query。
- `subs fork/add/edit/set-policy/enable/disable` 使用正确 API 和字段。
- `execution interrupt` 按 `session_id` 只终止该 session 当前的 Execution run，不会把同一 inbox item 的 Proxy turn 或其他 Execution 一起中断。
- `daemon status/start/stop`、`doctor --json`、`logs --json`、`issue create` 的基础命令路径。

定向验证命令：

```bash
go test ./cmd/cc-stand ./bridge ./dingconfig ./platform/dingtalkdws ./agent/claudecode ./core
```

## 本地部署验证

本地部署通过 `make restart` 或等价安装流程更新 `~/.cc-stand/bin/cc-stand` 后，可用：

```bash
cc-stand status --json
```

确认：

- `status.commit` 是包含本功能的提交。
- `daemon.running` 为 `true`。
- `dws.installed`、`dws.authenticated`、`dws.self_ok` 为 `true`。

2026-07-08 本机验证时，运行版本为提交 `8502f57`，daemon 正常运行，DWS v1.0.47 已登录。

## 已知限制

- `cc-stand logs` 的脱敏是辅助能力，不应作为安全边界。提交外部 issue 前仍应避免贴入私密消息正文或凭证。
- `cc-stand issue create` 依赖内部 issue 提交能力；依赖不可用时会输出报告供用户手动粘贴。
- DWS 当前没有“标记会话已读”的写接口，因此全局助手不能通过 CLI 清除钉钉红点。
