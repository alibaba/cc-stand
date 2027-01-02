# 配置指南

cc-stand 只使用 YAML 配置。推荐先运行 `cc-stand init-config` 生成与当前版本一致的完整文件，
再通过 WebUI 或文本编辑器修改，避免从旧示例复制已经迁移的字段。

## 更正记忆与编辑工作指南

群友说「照做了，怎么知道恢复了？」要是小岚把这件事记成了「已验证」，先对照原话更正记录，再告诉它下次怎样回答。

1. 在 Stand 列表里选负责这次答复的「小岚」，打开「知识与技能」。先看「长期记忆」，再到「记忆」下找当天的记录。若这里显示「还没有」，可以跳过更正，直接编辑工作指南。
2. **核对事实。** 只有当记录确实有误时，才点「更多 → 更正内容」，把这处改为「已恢复，尚未验证」，点「保存」。
3. **决定以后怎么答。** 在「工作指南 → 编辑」中保留原有要求，补上一句「回答操作问题时，最后给一步能验证结果的办法」，点「保存」。
4. 重新打开当天记录和工作指南，分别检查事实和要求。下次小岚起草回复时，看看有没有给出可操作的验证办法，例如「请群友 @ 你发条测试消息，看看新消息有没有进来」，再决定是否发送。

这些记忆和工作指南属于当前 Stand。「关于你」由所有 Stand 共用，给小岚的专属要求写在它自己的工作指南里。

## 配置路径

默认解析顺序：

1. `CC_STAND_CONFIG` 指定的文件。
2. 设置 `CC_STAND_DATA_DIR` 时使用 `${CC_STAND_DATA_DIR}/config.yaml`。
3. 默认使用 `~/.cc-stand/config.yaml`。
4. 只有无法解析 home 时才回退到 `/tmp/cc-stand/config.yaml`。

server 可显式指定：

```bash
cc-stand server \
  --config /path/to/config.yaml \
  --data-dir /path/to/data \
  --addr 127.0.0.1:8420
```

## 钉钉消息事件与空闲轮询

DWS 平台默认在 daemon 运行时订阅当前账号的单聊和群聊接收事件。事件触发现有历史补拉，
无需一直每秒启动 DWS 查询未读；连接就绪时空闲未读检查为每分钟一次，不可用时每 5 秒
检查一次。`runtime.listen_interval` 仍决定调度间隔，配置更慢时不会强制加速。
本人发送的消息、断线补偿和快捷建群订阅命令仍由低频历史扫描覆盖。

旧版 DWS、账号权限不足或事件进程退出会自动使用轮询。若需要保持原来的每轮未读查询，
在已有 DWS 平台配置的 `options` 中设置：

```yaml
platforms:
  dingtalkdws:
    type: dingtalkdws
    options:
      message_events: false
```

关闭会取消消费者。重新启用或切换 DWS 二进制后重启 daemon；同步继续沿用原有消息去重、
多组织隔离、触发规则和发送策略。不要通过反复重启重试被服务端拒绝的订阅。

## 千问办公 provider

`type: qwenwork` 使用原生 `qoderclicn` 和集团 deviceToken 登录，共享凭据并自动续签。
配置、登录与目录说明见[千问办公](qwenwork.md)。

## Pi provider

`type: pi` 通过官方 Pi CLI 的双向 JSONL RPC 运行，不经过 Node SDK。认证、模型目录和项目
trust 继续由 Pi 自己管理；cc-stand 使用独立会话存储，不扫描或接管已有 Pi 会话。
安装、权限限制、配置示例和终端恢复见 [Pi](pi.md)。

## 顶层结构

```yaml
runtime: {}
agents: {}
platforms: {}
subscriptions: []
notifications: {}
a2a: {}
```

`runtime` 管理数据目录、监听地址、默认订阅、通知免责声明、dream、schedule 和 session rotate。
`agents` 是命名 Agent 配置；`platforms` 当前产品使用 `dingtalkdws`；`subscriptions` 定义具体
群聊或单聊；`a2a` 是可选的命名 Agent 委派。程序通知沿用目标订阅的发送设置。

## 用量记录保留（usage_retention_days）

`runtime.usage_retention_days` 默认 90 天，可配置 30–36500 天，0 使用默认。
只清理过期且已结束的用量记录，不影响会话、订阅、消息或记忆。界面显示实际期限；
详见[用量统计](codex-usage.md#保留期限与清理)。

## Inbox 内存保留（inbox_terminal_retention）

`runtime.inbox_terminal_retention` 控制终态轮次（`sent` / `ignored` / `superseded`）在内存中保留多久，
默认 `168h`（7 天）。超过该窗口且最后活动时间早于窗口的终态条目会从内存逐出，只保留 SQLite 归档行，
用于抑制长期运行时的内存累积；控制台历史、按 ID 查询和对已归档条目的操作会按需从磁盘回读，行为不变。
设为负值（如 `-1`）可关闭逐出。正值必须不小于 `10m`（出站回显守卫窗口），低于该下限的配置会在
加载时报错；`0` 表示使用默认值。近期条目、草稿和所有非终态条目不受影响。

```yaml
runtime:
  inbox_terminal_retention: 168h
```

## 会话并发与空闲回收（max_concurrent_sessions / session_idle_retention）

`runtime.max_concurrent_sessions` 限制同时运行的 agent 会话轮次总数，默认 `4`。
每个 agent 子进程（如 claude）常驻上百 MB 内存，多订阅并行拉起时低内存主机会被
打爆；超限的轮次按到达顺序排队（FIFO），不丢弃消息，等前面的轮次结束释放名额后
继续。设为 `0` 关闭限流（不推荐，除非内存充足）。

`runtime.session_idle_retention` 控制空闲会话回收，默认 `30m`。会话在两次消息之间
保持 agent 子进程常驻；空闲超过该时长的会话进程会被回收，持久化的 resume id 保留，
下一条消息到来时自动 resume 重建会话（resume 失败则新建），上下文不丢失。设为负值
（如 `-1`）可关闭回收；`0` 表示使用默认值。

```yaml
runtime:
  max_concurrent_sessions: 4
  session_idle_retention: 30m
```

## 启动端口接管等待（handoff_wait）

`runtime.handoff_wait` 控制 server 启动时端口（如 `:8420`）已被占用时的等待接管上限，
默认 `10m`。升级或重启期间旧实例还没释放端口时，新实例不再立即退出，而是在进程内
退避等待（2s → 4s → … 封顶 30s，每次重试前重新探测在位者健康状态）；端口一释放就
直接接管并正常启动。等待期间响应 SIGTERM；超过该上限仍以退出码 3 退出，日志会指出
仍占用端口的在位实例，需要先停掉它再重试。设为负值（如 `-1`）关闭等待、恢复立即
退出的旧行为；`0` 表示使用默认值。正值必须不小于 `10s`。

```yaml
runtime:
  handoff_wait: 10m
```

## 在动态页审核回复

打开「动态」，点「待审核」查看需要你决定的草稿。列表用文字、图标和颜色区分状态。
黄色是待审核，紫色是需要核对投递结果，红色是失败，蓝色是进行中。已发送、已忽略等记录在「已处理」里。
还可以按对话、Stand、类型和发送策略缩小范围。

- 选中草稿，核对原消息、收件对话和完整行动方案。「编辑」后保存只会更新草稿，还需要点击「批准发送」。
  一个方案里有多项操作时，批准或忽略都作用于整组。只想略过一条回复时，点「无需回复」。
- 「全部忽略」只处理当前筛选下可忽略的草稿和明确失败的记录，包括尚未滚动到的部分。
  确认框会列出范围和数量，打开后新来的记录不会加入。只想处理几条时，用「多选」和「忽略所选」。
  忽略会结束这些轮次，保留历史，不会发送消息、撤回已执行的动作或清除待核对和进行中的记录。
- 「同步消息」会立即检查所有已启用的订阅，即使列表筛选了某个对话也一样。
  新消息按已有规则处理，自动发送的订阅可能直接回复。只想补齐单个对话的历史时，用对话里的「拉取消息」。

## 在对话里处理消息

点输入框上方的「待审核」「待核对」或「失败」可以定位对应消息，再点一次跳到同类下一条。
对话顶部的「全部忽略」只作用于当前对话。「初始化记忆」可选择近 7、14 或 30 天，确认后在后台执行，
保留原有记忆巩固设置。「CC」用于管理规则，「动态」用于查看本对话的处理记录，
「订阅配置」可查看发送策略、暂停或恢复订阅。

## 手动拉取对话消息

在对话顶部点击「拉取消息」，即可立即同步当前对话的最新消息，无需等待后台定时扫描。
完成后提示本次新增条数或「本对话已是最新」，并刷新时间线。失败时显示原因，可再次点击重试。

该操作仅更新当前对话的本地消息缓存，不初始化记忆、不做梦、不唤醒 Agent，也不发送消息。
暂停订阅或停止 daemon 后仍可手动拉取；启用订阅的新消息后续仍按原触发规则和发送策略处理。
如遇权限、登录或限流错误，先按错误提示解决，手动拉取不会绕过 DWS 授权。

## 查询和导出本地消息

在本机服务运行时，把下例中的 `$SUB` 换成当前订阅 ID。第一条按默认文本格式查看，第二条逐页导出本机已有的消息。

```bash
cc-stand history "$SUB" --limit 20
cc-stand history "$SUB" --local-only --format jsonl --all-pages
```

默认查最近 24 小时。`--after`、`--before` 接受 Unix 秒，起止时间都不包含在窗口内，最长 30 天。
`--limit` 为每页条数，范围 1 到 100，默认 20。`--local-only` 跳过平台读取，仍需连接本机服务。
联网查询只会补齐能确认的历史缺口，不会为历史消息新开轮次。

JSONL 模式的标准输出每行一条，正文中的换行会转义。标准错误单独给出范围、各对话缺口、
是否截断和下一页游标。适合将正文和摘要分开处理，例如在本机用 `rg` 搜索。

```bash
set -o pipefail
cc-stand history "$SUB" --local-only --format jsonl --all-pages | rg -F '发布窗口'
```

单查 `cc-stand history` 的 JSONL 退出码，0 表示覆盖完整且输出完毕，3 表示部分覆盖或仍有未展示的记录，
1 表示请求或读写失败，2 表示参数不合法。管道整体的状态也会受搜索命令影响。搜索无匹配时请先检查
覆盖摘要，不能根据不完整的输出判断此前没有消息。

不使用 `--all-pages` 时，可以带上相同参数并增加 `--cursor "$CURSOR"` 读取下一页。
游标过期或服务重启后重新从第一页查询。`--all-pages` 只遍历本次时间窗，输出按时间从新到旧排列。
导出的文件可能含私人消息，请按敏感数据保管。

本人可重复使用 `--also`，一次最多合并 32 个不同对话。CLI 与本机服务需使用相同的
`CC_STAND_OWNER_CONTROL_TOKEN`，不要把 owner 凭据传给 Agent。

```bash
cc-stand history "$SUB" --also "$OTHER_SUB" --local-only --format jsonl --all-pages
```

普通 Agent 调用只允许当前获准的对话。叠加 CC 只可查看本轮命中的输入。授权与游标在每页重新验证。

## Dream 增量记忆

`runtime.dream_enabled` 控制后台 Dream 调度，`runtime.dream_time` 是每日最早执行时间；具体订阅还需
开启 `dream_enabled`。Dream 按本地消息持久化时分配的单调序号增量消费，不按自然日成功标记跳过
后续消息。晚到但业务时间较早的消息仍会获得新序号，并在下一次 Dream 中处理。

订阅使用 Codex 时，Dream 复用本机已有的 Codex CLI 登录，不需要 Claude 凭据。无论订阅主会话配置为
历史 backend 配置为何值，Dream 都使用独立的 `codex exec` runner、临时目录、ephemeral + read-only 模式和
结构化输出 schema，并关闭 web、用户配置、rules 与工具 feature；如果仍观察到 tool-use event，本轮直接
`rejected`。

当一批增量消息没有任何“用户本人”消息时，Dream 会强制保留已有 `memory.md` 和 `style.md`，避免把
其他成员的陈述或口吻提升为稳定事实/用户风格；这批信息仍可带归因进入 profile 或每日记忆。

一次 Dream 的结果必须查看 `status`，不能只看命令是否返回或是否生成文件：

| `status` | 含义 |
| --- | --- |
| `committed` | memory agent 成功，文件已发布，cursor 已推进 |
| `no_op` | 没有新消息；未调用模型、未修改文件 |
| `dry_run` | 只生成 diff；未修改文件、未推进 cursor |
| `blocked_capability` | 当前 Agent/后端不支持隔离的 output-only memory session；未发布 |
| `rejected` | 模型输出缺字段、格式错误或未通过协议校验；未发布 |
| `failed` | Agent、存储或运行过程失败；未发布 |

`blocked_capability`、`rejected` 和 `failed` 不会再回退到 deterministic consolidation，也不会覆盖
已有记忆。CLI 对这三类结果输出结构化状态后以非零状态码退出。后台调度对 `committed` 和 `no_op`
当天不重复执行。临时网络、timeout、429/5xx 错误按 5、10 分钟退避，总共最多尝试三次；非法输出
只修复重试一次；认证、配置、能力错误和未知错误不会周期性重启 Agent。失败次数、下一次重试时间和
熔断状态会持久化，重启不会重置。配置变化或全局资源冷却后健康恢复时，后台可自动重新评估。

所有订阅全局最多同时运行一个 Dream Agent，并在下一订阅开始前关闭本次 session 的进程树和 Agent
资源。Claude Dream 会在当前 runtime 内对同一 CLI 复用一次 `--safe-mode` 能力判断；旧 CLI 缺少该
参数时只对 Dream 省略它，并继续禁用工具、MCP 和 slash command。该兼容降级的隔离弱于 safe-mode，
升级 CLI 并重启 cc-stand 后会重新探测；普通 Proxy/Execution 不受影响。

## 最小 Agent 与平台配置

```yaml
runtime:
  data_dir: ~/.cc-stand
  server_addr: ":8420"
  allow_cross_subscription_coordination: false
  default_subscriptions:
    direct:
      enabled: true
      first_match: create_and_process
      send_policy: approval
      reply_rules: ""
    group_mentions:
      enabled: true
      first_match: create_and_process
      send_policy: approval
      reply_rules: ""

agents:
  subscription_proxy:
    type: claudecode
    work_dir: .
    permission_mode: bypassPermissions
  execution:
    type: claudecode
    work_dir: .
    permission_mode: bypassPermissions

platforms:
  dingtalkdws:
    type: dingtalkdws
    options:
      dws_bin: ~/.local/bin/dws
```

`reply_rules` 只在默认订阅自动创建时复制到新订阅的回复规则；之后修改只影响新创建的订阅，
已有订阅、手动创建、复制订阅和群快捷命令 `create` 都不套用。所有订阅都生效的规则用
`global_reply_rules`。

可用 Agent 类型以当前 `cmd/cc-stand` 构建为准：`antigravity`、`claudecode`、`codex`、`cursor`、`deepseek`、`hermes`、`kimi`、`openclaw`、`opencode`、`pi`、`qoder`、`qoderclicn`、`qwen`、`qwenwork`、`traecli`。
切换默认 Agent 可使用 WebUI 或 `cc-stand agent set-default <type>`，查看本机可用 CLI 可运行 `cc-stand agent list`；不要假定仓库中任意上游 Agent 都已编译。

当前接入方式如下；`External Execution` 指 Runtime 能否发现并继续同一绝对 cwd 下由其他客户端
创建的 provider session，不等同于 adapter 是否实现了内部 `ListSessions`：

| Agent | 当前 transport / 跨轮方式 | External Execution |
| --- | --- | --- |
| Antigravity | `agy acp`，多轮复用同一会话，进程重启后按 ID 恢复 | 否 |
| Claude Code | 持久 `stream-json` stdio；已知 ID 用 `--resume` | 是；只展示 transcript 中工作目录明确匹配的会话 |
| Codex | App Server stdio；Desktop owner 通过 IPC 续接 | 是 |
| Cursor | `cursor-agent acp`；持久 session 与 load 恢复 | 否 |
| DeepSeek Harness | `dsh --profile acp`；持久 session，关闭后按 provider 能力 resume/load | 否；真实模型 L2 未完成 |
| Hermes | `hermes acp`；持久 session，多轮 prompt 与 load 恢复 | 是；需要 provider 支持 ACP `session/list` |
| OpenCode | `opencode acp --cwd`；持久 session 与 load 恢复 | 是；需要 provider 支持 ACP `session/list` |
| OpenClaw | `openclaw acp` 连接已有 Gateway；按 Gateway key 恢复 | 是；读取 Gateway key 与精确工作目录 |
| Pi | 官方 JSONL RPC；Execution 复用进程，Proxy 每轮关闭并恢复 | 否 |
| Qoder | `qodercli --acp` ACP v1 持久 session | 是 |
| 千问办公 | CN 内置 `qoderclicn` stream-json；每轮子进程，原 ID resume | 否 |

Runtime 和 `execution list` 默认显示所有已知的 Execution 会话，以及支持外部发现的已配置
Agent 工作目录中的会话；Cursor、DeepSeek、Pi 和千问办公暂不开放外部发现。是否能继续或分叉由会话状态和
provider 能力决定。新建 Execution 可指定 `agents` 配置名，无须指定模型。
Claude Code 用原生 `--fork-session`、Codex 用 App Server `thread/fork`；Hermes、OpenCode、
Qoder 仅在 provider 宣告 ACP `session/fork` 时支持分叉。OpenClaw 当前没有可用
的原生分叉，DeepSeek 首版也不开放分叉；发起后会把失败交回本次 Proxy。分叉默认沿用原工作目录，不创建 Git worktree。

完整能力边界、ACP-first 接入规范和原生 transport 例外见
[Agent 接入现状与 ACP-first 规范](../agent-adapter-integration.md)。

Antigravity、Cursor、DeepSeek、Hermes、Kimi、OpenCode、OpenClaw、Qoder（含 CN）和 Trae CLI 共用 ACP 会话实现，均可配置为 Proxy 与 Execution。DeepSeek 的真实模型 L2 尚未完成。
同一连接中的下一轮会使用原会话；连接关闭后，cc-stand 用已保存的 provider session ID 恢复。
旧 Hermes one-shot 和旧 OpenCode prompt contract 下的 managed 会话会在下次执行时新建 provider
上下文，订阅消息历史、memory 和业务 Execution 记录仍保留。恢复出错会明确失败，不自动重放任务。

Hermes 使用 `hermes acp`。`options.hermes_bin` 可指定本机 CLI；未填写 `model` / `options.provider`
时使用 Hermes 原生配置。显式选择 provider 时必须同时设置 model。自动权限仅批准 ACP 的
`allow_once`，不会授予 `allow_always`；当前不提供 steer。
Hermes v0.20.0 的命名 custom provider 可能在 ACP 关闭恢复时丢失 provider 凭据，产生 null load 响应。
cc-stand 会拒绝该响应。受影响配置可使用 Hermes 原生单一 `custom` endpoint 配置；详细排查见
[Hermes ACP 恢复失败](troubleshooting.md#hermes-acp-恢复失败)。

OpenCode 使用 `opencode acp --cwd`，`options.cmd` 可指定 CLI 路径；模型采用 OpenCode 的
`provider/model` 格式。ACP 的模型/模式设置失败会在 prompt 投递前报错。

Cursor 使用 `cursor-agent acp`。`options.cursor_bin` 可指定 CLI 路径，否则从 PATH 查找
（安装：`curl https://cursor.com/install -fsS | bash`）；`model` 使用 ACP `session/new`
configOptions 公布的基础模型 ID（如 `default`（Auto）、`composer-2.5`、`gpt-5.2`）；
`cursor-agent --list-models` 输出的是 CLI 展示用的参数化别名，`session/set_model` 不接受。
Cursor 的 `session/set_model` 只有在 initialize 声明
`clientCapabilities._meta.parameterizedModelPicker` 后才可用，adapter 固定携带该声明；自动权限
仅批准 ACP 的 `allow_once`。CLI 未提供 session 删除命令，provider session 的删除需在 Cursor
原生界面操作。

### Antigravity

先运行 `agy acp --help` 确认 CLI 支持 ACP。如需登录，运行 `agy acp --login`。
将所需角色的 `type` 设为 `antigravity`。cc-stand 默认查找 `agy`，也支持原有的
`options.antigravity_bin` 和 `options.agy_bin`。两者同时设置时，前者优先。

```yaml
agents:
  execution:
    type: antigravity
    options:
      agy_bin: /path/to/agy
```

`model` 留空沿用 Antigravity 的选择，也可填写当前账号可用的模型 ID，包括
`agy models` 列出的带推理档位的 ID。旧版仅支持 `agy -p` 的 CLI 需要升级。
从旧版 cc-stand 升级后，原托管会话首次使用时会新建模型上下文，订阅历史和记忆保留。
Antigravity 中已预授权的工具可以直接运行。要让工具向 cc-stand 请求许可，请先检查 CLI 的权限规则。

### DeepSeek Harness

`deepseek` 接入官方 DeepSeek Harness，而不是给其他 Agent 添加 DeepSeek API provider。
需要 Node.js **24.9.0 或更新**和原生 `dsh` CLI；安装示例：

```bash
npm install -g @deepseek-ai/dsh@0.1.5-rc.1
```

先按[官方说明](https://deepseek-harness.github.io/deepseek-harness/)完成 dsh 原生凭据配置，
或让 cc-stand server 继承已授权的 `DEEPSEEK_API_KEY`。DeepSeek Harness 适配器不提供 API key 配置字段，
不读取或复制 `.credentials.yaml`。`DSH_HOME` 默认是 `~/.dsh`，其中 managed credentials
优先于继承的环境凭据；环境变量不能覆盖已有 managed credential。

最小配置保留原生默认模型和权限：

```yaml
agents:
  subscription_proxy:
    type: deepseek
    work_dir: /path/to/workspace
```

Execution 也可使用同一类型。`options.dsh_bin` 可覆盖 CLI 路径，`options.dsh_home` 可选择独立的
原生状态目录；两者均可省略，不会修改已有 dsh profile。adapter 固定运行 `dsh --profile acp`，
默认使用原生环境，订阅与执行身份在子进程启动时绑定。它不提供 Hermes 的 `env_allowlist`。

`model` 留空保留原生配置或恢复后的选择；显式模型必须逐字使用 ACP 目录公布的完整 value。
例如本机探针中的 `model: '["deepseek-official","deepseek-v4-flash"]'` 是一个字符串，
不能改成 API 模型名、YAML 数组或重新编码的 JSON。模型值以 provider 返回的 ACP 目录为准，Web 可填入完整自定义 ID，
设置通过 `session/set_config_option` 完成；选项不可用、拒绝或未应用时在 prompt 投递前失败。
不调用 `session/set_model` 或 `session/set_mode`，不自动回退另一模型。

默认模式由共享 client 把权限请求交给 bridge；普通 Proxy/Execution 后台没有人工工具审批渠道，
bridge 会自动回应允许，优先选择 `allow_once`，provider 仅提供 `allow_always` 时可能选择后者。
显式 `permission_mode: bypassPermissions` 则由 client 仅自动批准 `allow_once`，不回退 `allow_always`。
工具权限不是人工审批边界，消息发送仍受 bridge 的审批和发送策略约束。
首版不开放 External Execution 接管、原生终端续接、fork/steer/rename、
强制无工具 Dream、context rotate、本地用量统计或输出图片。输入图片以 provider 宣告为准，
已探针版本宣告不支持；文件沿用本地引用机制。

上游仍处于 **developer preview**，明确允许破坏性更新。2026-11-05 的隔离探针仅验证
`dsh 0.1.5-rc.1` 的握手、会话元数据、关闭恢复和模型目录；没有发送模型 prompt。
当前缺少可继承的模型凭据，真实 Proxy/Execution L2 未执行，不能据此认定完成生产验收，
也不保证其他版本兼容。恢复错误与模型设置失败应按[排障指南](troubleshooting.md#deepseek-harness-启动或模型设置失败)处理。

### OpenClaw

OpenClaw 需要已运行、已完成原生授权的 Gateway，CLI 与 Gateway 均需正式版 **2026.9.2 或更新**。
`options.openclaw_bin` 指定 CLI，`options.agent_id` 可选择 Gateway agent，`model` 使用 Gateway
已经配置的模型标识。cc-stand 通过原生 sessions.create 指定订阅 cwd，并验证实际 Gateway 工作目录；
关闭 cc-stand session 只关闭 ACP client，不停止 Gateway。
选择其他本地 OpenClaw 配置可以传入 `options.env.OPENCLAW_CONFIG_PATH` 和
`options.env.OPENCLAW_STATE_DIR`，凭据仍由 OpenClaw 原生配置管理。

```yaml
agents:
  subscription_proxy:
    type: openclaw
    options:
      openclaw_bin: ~/.local/bin/openclaw
      # 可选：使用已配置、已运行的本地 Gateway profile
      env:
        OPENCLAW_CONFIG_PATH: /path/to/openclaw.json
        OPENCLAW_STATE_DIR: /path/to/openclaw-state
  execution:
    type: opencode
    model: anthropic/claude-sonnet-4-5
    permission_mode: bypassPermissions
```

ACP 子进程环境与已有 Gateway 工具环境是两层。启动 `openclaw acp` 时传 env 不能更新已经运行的
Gateway；Proxy 命令因此支持可选订阅文件：

```bash
cc-stand --context-file /path/to/data/subscriptions/sub-id/tool-context.json ignore "无需处理"
```

支持身份环境注入的本地 Agent（Claude Code、Codex、Cursor、DeepSeek、Hermes、OpenCode、Qoder、千问办公）默认示例不带
`--context-file`；OpenClaw 的既有 Gateway 才默认附加。命令预览与实际 Prompt 按解析后的 Agent
类型选择，订阅覆写和自定义配置名称也遵循这一规则。

`--context-file` 放在子命令之前。已有完整 Proxy 身份环境时无需指定，显式传入时也仍以环境为准；
完全没有身份环境时保留该参数。文件由 cc-stand 自动维护，路径随订阅保持固定，每次 CLI 调用只读取
一次。不要手工编辑、打印文件内容，也不要让过期调用重读文件重试。部分环境会报错，不补齐成新权限。
Execution 不使用这个 Proxy 文件；没有执行身份环境时，使用每次任务提供的完整
`progress --session-id ...` 示例，由 server 定位当前活动执行。

`env_allowlist` 用于收紧子进程环境。默认行为是继承 cc-stand 进程的环境；一旦配置该
列表，hermes 子进程的环境就改为 **deny-by-default**：只保留「进程可用性下限」
（`PATH`、`HOME`、`HERMES_HOME`、临时目录等，不含任何凭证形状的变量）＋ 你显式列出的
变量 ＋ bridge 每轮注入的 `CC_STAND_*`。因为 hermes 以 yolo 模式运行且带 shell / 文件
工具，任何导出到 cc-stand 环境里的凭证（钉钉 token、MCP key、其他 provider 的 API key）
都是模型可读的；按名字做黑名单只能挡住「想到要写的那几个」，白名单才是边界。实现见
`agent/hermes/env.go`。

切换条件是**该配置项是否出现**，不是列表长度：`env_allowlist: []`（以及只写
`env_allowlist:` 不给值）表示「只保留 floor」，仍然是 deny-by-default；只有完全不写这一项
才是继承。写成非列表（例如裸字符串）会按空列表处理并打 warn——收紧方向不变，但你列出的
名字会丢，日志里会说明。

`env` 是显式赋值通道（`NAME: VALUE` 映射），在继承/白名单过滤之后、bridge 注入的
`CC_STAND_*` 之前生效，因此可以覆盖继承来的值。白名单只能「保留或丢弃父进程已有的变量」，
没法把 `HOME` 指到别处，这一项用于这类场景：

```yaml
agents:
  execution:
    type: hermes
    work_dir: ~/projects/my-app
    model: claude-sonnet-4-5
    options:
      hermes_bin: ~/.hermes-bundle/wrapper/hermes
      provider: anthropic
      # 只有这些变量会进入 hermes 子进程（外加最小 floor 与 CC_STAND_* 注入）
      env_allowlist:
        - ANTHROPIC_API_KEY
      # 显式赋值：把模型看到的 ~ 挪到一次性目录，别让它顺手读到 ~/.ssh、~/.aws
      env:
        HOME: /tmp/cc-stand-hermes-home
```

两点边界说明，不要按更强的语义理解：`env` 的值来自配置文件明文，不要往里写凭证（凭证走
`env_allowlist` 让它从环境进来）；改写 `HOME` 只挡住「工具默认去找的那条 `~` 路径」，
子进程仍以你本人的 uid 运行，`whoami` 加绝对路径照样能读到真实 home——要真正的文件系统
边界得上 OS 沙箱（sandbox-exec、namespace、容器），cc-stand 目前不提供。
Qoder adapter 使用 `qodercli --acp` 的 ACP v1 stdio session，而不是一轮一进程的
`stream-json`。因此同一 Qoder Execution 可以通过 provider session ID 持续恢复，Runtime 也能
用 ACP `session/list` 发现相同绝对 cwd 下由其他 Qoder 客户端创建的 session。发现是只读的；
只有从明确的 Proxy 发起继续时才会接管。只读 discovery 在私有临时目录初始化；真正执行
Proxy/Execution prompt 的 Qoder child 则以配置的 canonical `work_dir` 作为进程 cwd、CLI
`--cwd` 和 ACP session cwd，保证 shell/tool 的 `pwd` 与目标仓库一致。

cc-stand 会把订阅名或 Execution 任务名通过 Qoder `--name` best-effort 传入，但 ACP v1 的
`session/new` 没有标准 title 字段，Qoder 1.1.28 也不保证在 `session/list` 返回该名称。Runtime 中
Managed Execution 的名称因此以 cc-stand registry 为准；Qoder External 行会在 provider title
缺失且系统权限允许时从同一 session transcript 生成有界短标题；后台进程无权读取 transcript 时
保留 ACP 返回的标题/ID，不影响 session 发现。provider session id 只用于精确身份/恢复，不会直接
替代可用的显示名。

Codex 的模型、推理强度和 Codex App 可见性都支持 Agent 模板默认值与订阅级覆盖。
`model` 是 Agent 的一等字段；`reasoning_effort` 和 `expose_in_codex_app` 放在 `options`
中。订阅的 `proxy` / `execution` 会逐项覆盖其引用的 Agent 模板，未填写的项继续继承：

```yaml
agents:
  subscription_proxy:
    type: codex
    model: gpt-5.5
    options:
      reasoning_effort: high
      # proxy 未填写时也默认为 true
      expose_in_codex_app: true
  execution:
    type: codex
    model: gpt-5.5
    options:
      reasoning_effort: medium
      # execution 未填写时也默认为 false
      expose_in_codex_app: false

subscriptions:
  - id: team-support
    proxy_agent: subscription_proxy
    execution_agent: execution
    proxy:
      model: gpt-5.5
      options:
        reasoning_effort: low
    execution:
      options:
        reasoning_effort: high
        expose_in_codex_app: true
```

WebUI 在设置中维护命名 Agent Profile 的类型和模型；订阅面板的 Proxy 与 Execution
直接选择已有 Profile，对应全局默认项标注「默认」，不再单列重复的全局默认选项。
Profile 右侧的「管理」可直达设置中的 Agent Profile 区域。
设置中可将支持任务处理的 Profile 分别设为 Proxy 或 Execution 全局默认，也可两者共用。
`default_proxy_agent` / `default_execution_agent` 保存默认 Profile 名称；未配置时兼容
`subscription_proxy` / `execution`。新建或未指定 Profile 的订阅采用当前默认，已有订阅保留
原来选择，Fork 保留源订阅配置。默认 Profile 必须存在，先改选默认项后才能删除或重命名。
详见 [默认 Profile 设计](../agent-profile-defaults-design.md)。
工作目录仍可独立设置。选择 Profile 时清除该角色
历史的类型、模型覆盖，保留工作目录及其他配置；仅打开面板不会修改历史配置。
YAML 与配置 API 仍支持订阅级覆盖。`reasoning_effort` 与
`expose_in_codex_app` 目前通过 YAML 或配置 API 设置。

启用 Codex App 可见性时，Proxy 任务标题使用订阅名称，Execution 任务标题使用 execution session
名称；不会再把完整冷启动上下文作为标题。未填写订阅名称时 Proxy 回退显示订阅 ID。
关闭该选项会停止 cc-stand 的标题发布与历史 source 修补；App Server 原生会话是否出现在
Codex App 中仍由 Codex 自身管理，该选项不是隐藏或删除原生会话的保证。

### 语义匹配

在「全局设置 → Agent」中，「消息处理」「任务执行」「语义匹配」分别使用
`subscription_proxy`、`execution`、`semantic_matcher` 三个内置配置。新建默认配置时，
语义匹配会复制消息处理的 Agent 类型和模型，之后两者独立保存。可修改 `semantic_matcher` 的模型，
也可在「语义匹配」选择其他已保存的配置。YAML 用 `default_router_agent` 指定其名称。

选择 Codex、Claude Code 或 Pi 时，每次判断使用独立的无工具会话。若现有消息处理 Agent
不支持无工具判断，请在「语义匹配」单独选择支持的 Agent 或「仅 API」。
若要直接调用模型，在 `semantic_matcher` 下将「Agent 类型」改为「仅 API」，
选择「接口协议」，填写 Base URL、模型名称和 API Key 后保存。也可新建独立配置后选用。
「仅 API」配置（`type: api_only`）无需权限模式，仅用于语义匹配，不能用于消息处理或任务执行。

| 接口协议 | YAML 中的 `api_protocol` | Base URL 示例 | 请求路径 |
| --- | --- | --- | --- |
| OpenAI 兼容（默认） | `openai` | `https://api.openai.com/v1` | `/v1/chat/completions` |
| Anthropic 兼容 | `anthropic` | `https://api.anthropic.com/v1` | `/v1/messages` |
| TypeSafe Jev | `jev` | `https://api.typesafe.ai/v1` | `/v1/systemone` |

- 仅填写域名时会补齐 `/v1` 和请求路径。使用自定义网关时请带上版本前缀，例如
  `https://gateway.example.com/claude/v1`。也可以填写对应协议的完整接口地址。
  仅回环地址允许 HTTP，其他地址要求 HTTPS。
- API Key 只填密钥本身。密钥以明文保存在本地 YAML，请勿分享该文件。
  控制台再次编辑时留空保留原值，更换 Base URL 后要重新输入。

## 订阅配置

```yaml
subscriptions:
  - id: team-support
    name: 团队答疑群
    platform: dingtalkdws
    source:
      type: group
      target: cidXXXXXXXX
    send_policy: approval
    trigger_scope: others
    trigger_keywords: ["帮忙", "看下"]
    reaction_emoji: random
    reaction_scope: mentions
    proxy_agent: subscription_proxy
    execution_agent: execution
```

`trigger_scope` 只有四个取值：`all`、`others`、`me`、`none`（缺省 `others`）。
`trigger_keywords` 是 scope 命中之后**叠加**的过滤器，不是 scope 的取值：写成
`trigger_scope: keywords` 不会报错，但会静默回落成 `others`，实际语义与「只按关键词触发」
完全不同。`cc-stand doctor` 和 server 启动日志会把这类未知值作为配置告警列出来。

关键词匹配不区分大小写：`task-intake` 同样命中 `Task-Intake` 与 `TASK-INTAKE`。
空白仍然有意义——`task intake`（空格）不会命中 `task-intake`（连字符），需要覆盖时
把变体分别写进 `trigger_keywords`。`{me}` 是唯一特殊 token，展开成 `@真名`。

### 定时 CC

定时 CC 可以在群聊或平台单聊中交给指定 Stand，按指定时刻执行一次、按日历重复或每隔固定时长执行。每条规则有自己的会话，可以读所属对话的历史，结果默认只给你看。暂停所属对话后停止新触发，暂停同一对话里的消息 CC 不影响它。改期或暂停后，你仍可追问已收到的汇报、编辑和批准草稿。暂停期间只能用已有上下文回答，不能重新查询对话历史。直接编辑会更新原草稿，让 Stand 另出一版则会保留原稿，请选中要发送的版本批准。追问汇报时如果服务重启，原汇报仍只给你看，不会自动转成待发草稿。改派 Stand 或撤销动作权限后，旧草稿不能再发送。

“向我汇报”会在 cc-stand 原对话里显示气泡。你可以把汇报转为草稿，转草稿时不会发送。需要发到群聊或单聊时，定时 CC 沿用消息 CC 的发送策略，默认等你批准。`auto` 允许自动发送并支持要求先出草稿，`always` 下即使要求草稿也可能直接发送。

省略动作列表不会额外限制动作。直接写入待办、日历等插件不经过消息审批。要禁止这条 CC 执行平台和插件动作，请将 `boundary.allowed_actions` 设为 `[]`，仍可收到本人可见的文字汇报。

打开群聊或单聊，在右侧 **CC → + Stand** 选择执行者。将触发方式切到 **按时间**，选择「仅一次」「固定间隔」、每天、周一至周五、每周或自定义五字段 Cron。单次时间按你设备上的时区输入，日历规则按服务端时区计算。填写要求，核对下次执行时间和外发策略后保存。

选择 **固定间隔** 后填写正整数，单位可选秒、分钟或小时。也可以直接说「@研发 每隔两小时汇总一次本群进展，只向我汇报」。第一次从保存起等满一个间隔。之后按创建时间计算，改间隔、暂停恢复或重启都沿用这个起点，已错过的周期不会逐次补发。

在同一个 CC 列表中点开规则，可改时间、改派 Stand、切换启用状态或删除。保存后不能切换为消息触发。单次任务显示「已结束」表示没有下次计划，执行结果请在对话或动态中查看。暂停期间已过期的单次任务，须先改到未来的时间再启用。保存时如果提示规则已修改或删除，请刷新后重新核对动作和外发设置。

也可以在 cc-stand 的群聊或平台单聊里直接交办，例如「@研发 每天 18 点汇总本群当天进展，只向我汇报」。在钉钉「我自己」里可直接手动发送「明天下午三点提醒我开会」。收到任务 ID 和下次执行时间后，可在右侧 CC 面板查看，也可以在同一对话里请这个 Stand 改期、暂停、恢复或删除。想让它稍后继续手头的事，直接说「半小时后接着查」即可。

Stand 代建的定时 CC 默认允许回复，外发需要你批准。说「只向我汇报」时，Stand 不会发到群里，你仍可手动发送。每条定时 CC 都有自己的权限。请在右侧 **CC → 对应定时 CC → 边界** 调整允许的动作。取消「回复」后，手动发送也会被拦截。可以在面板调整外发策略，也可以直接交办「每天 18 点自动把进展发到本群」。改变外发策略、改期和恢复都不会改变允许的动作。群成员发言不能授权代建，独立 Stand 对话暂不支持代建。

在控制台打开「通知」并允许浏览器通知后，保持控制台在线即可收到定时汇报提醒。提醒只显示所属对话，正文留在控制台。关闭配置中的 `notifications.execution_done` 会同时关闭这类提醒。追问不会重复弹窗。定时汇报和脚本提醒与普通回复一样显示为「对你说」。这条 CC 允许回复时，你可以直接点「发给对方」，也可以先编辑再发。点击只确认这一次发送。外发草稿仍按原流程审批。

还可以使用[后端管理接口](../../specs/backend-api-contract.md#定时-cc-与-post-apicctimerpreview)。原有定时任务继续按原方式管理，无需重复创建。

### 临时脚本 CC

在群聊或平台单聊的 cc-stand 控制台里，你可以交办「请监测这个文件，内容第一次发生变化时告诉我」或「每分钟查询流水线 812，结束后私下向我汇报」。提供文件绝对路径，或具体项目、运行 ID 和可用的查询工具。

1. Stand 生成草稿后，打开当前对话右侧 **CC**，在 **触发器** 中点击间隔旁的 **检查脚本** 查看源码。核对执行者、要求和边界。勾选动作只授予权限，命中后要做什么请写在要求里。插件还需启用并授权给该 Stand。
2. 可以先点 **试运行** 查看一次检查的结果和耗时。试运行不会开始监听、更新基准或唤醒 Stand。点 **确认并启用** 才开始自动检查。监测中或重试中可点 **立即检查**，命中时会唤醒 Stand。正在检查时不会重复执行。

   **试运行也会真实执行脚本。** 脚本使用本机账号，可访问文件和网络，没有沙箱隔离。只运行你信任的只读脚本，请勿在代码中写入凭据或发送消息。

3. 启用后立即检查，之后默认每分钟一次。面板和 `timer list` 只在调度器已排定下次检查时显示时间。文件监测以启用后首次成功读取的内容为基准。确认前检查源码是否使用 `CC_STAND_BASELINE`，避免把生成草稿时的指纹写死。等待期间不调用模型，监测不设总时限，随时可暂停或删除。
4. 默认首次命中后停止检查，唤醒 Stand 按你的要求处理。业务命中时脚本可用 `message` 简述变化或失败原因，最多 256 个字符。摘要会交给 Stand，请勿包含文件正文或凭据。执行权限和定时 CC 一样，默认只向你汇报。需要向当前对话发消息时，请明确交办并确认回复权限和发送策略。
5. 脚本报告网络异常、限流或超时时，系统自动重试，最长间隔为原周期的 8 倍。列表显示 **重试中**，点开详情可查看失败原因、连续失败次数和下次检查时间。检查成功后提示自动消失。重试期间保留原基准，跳过的周期不补跑。检查异常时，详情还会显示脚本提供的错误说明或标准错误，敏感信息会尽量隐藏，长文本会截断。异常详情仅在本次后台运行期间保留。
6. 登录失效、权限不足或脚本格式错误时，Stand 只提醒你处理问题。即使开启了自动发送，检查异常也不会自动发到对话。需要告知对方时，可在允许回复的情况下手动发送当前提醒。如果发送前的检查失败，可以编辑退回的草稿，再次批准后发送。处理好后点 **恢复检查**，监听从上次已处理的位置继续，旧提醒不能再发送。若刚恢复就命中，Stand 会处理完上一条提醒再跟进。

**持续监听**时，交办里写明需要继续跟进。首次确认后，Stand 可恢复同一条 CC，无需再次确认。恢复后等一个检查间隔再查。

- 「持续监听 dev/4.0 分支，有新提交就告诉我。」确认时检查脚本在发现变化时是否返回新的 `baseline`，例如提交 SHA 或文件指纹。Stand 处理完本次变化并恢复监听后，新基准才会生效。处理期间的后续提交留到下次检查。旧脚本若没返回新基准，恢复后可能重复提醒。
- 「持续关注这个 PR 的合并冲突。冲突解决后继续监听，PR 关闭后结束。」这类任务需要先确认冲突已解除，再恢复监听。

脚本使用后台进程能找到的 `sh`、`bash` 或 `python3`，单次限时 10 秒。所需工具须已安装且能非交互运行。休眠期间不会检查，唤醒后仍在监测的规则会继续按间隔检查。两次检查之间文件改动又还原时，可能无法识别变化。

### CC 的匹配方式

在群聊、单聊的 CC 或新对话默认规则中，先选「发送人」，再选「匹配方式」。
每条 CC 独立判断。同一条消息可以同时交给多个 Stand。

| 勾选项 | 生效方式 |
| --- | --- |
| 规则匹配（默认） | 收到新消息、有人 @ 我或包含关键词时触发，无需调用匹配模型 |
| 语义匹配 | 用一句话描述需要关注的消息，例如「有人请我确认时间或地点」 |
| 两项都选 | 满足任一项即触发。规则命中时跳过本条 CC 的模型判断 |

选择「收到新消息时」已覆盖所有符合条件的消息，需先取消规则匹配或改选其他规则才能启用描述。
关键词「改期」也会命中「不用改期了」。若想排除这种情况，可只勾选「语义匹配」，
填入「有人提议更改时间，排除明确表示不用改期的消息」。

对话 Stand 保持原有的上下文和消息聚合。额外 CC 默认按命中消息逐条处理。
开启「语义匹配」后，该条额外 CC 会独立合并短时间内的命中消息，后续命中可续接当前任务。
即使这次由关键词直接触发，也适用该条 CC 的聚合规则。

按描述判断时，所选模型会收到消息、直接引用、平台提及信号、候选描述和有限的相关前文，
也可能包括未 @ 你的消息。普通前文取最近 5 分钟内最多 10 条，直接引用及在办任务的关键消息
可以更早。消息与背景文本合计最多 4,000 字符。请确认所选服务可以处理这些信息，调用可能产生费用。

输入框上方和 CC 列表按 Stand 展示进度。「语义匹配中」显示已用时间，「消息聚合中」显示剩余时间。
聚合期间再次命中会重置该 CC 的倒计时。若其他任务尚未结束，倒计时结束后仍可能等待处理。
在「动态」中选择「语义匹配」，可查看每条 CC 当前配置最近 10 次判断中的命中、未命中和异常记录，以及匹配耗时。
命中后，即使 Stand 最终无需回复，匹配记录也会保留。有关联轮次时，点击命中记录可跳转查看。每次匹配最多 30 秒，
包括排队和可能的一次自动重试。可重试的失败会显示「重试」，点击后仅重新判断对应 CC。
判断失败不会撤销其他 CC 的规则命中。发送人、结构化限制、动作权限和审批策略仍然生效。

如果平台稍后才确认消息 @ 了你，系统会先检查规则。规则仍未命中时，正在判断或先前未命中的语义条件可以根据这次确认再判断一次。已命中的 CC 不会因此重复触发。

### 结构化触发条件（trigger_match）

`trigger_keywords` 只能说「含任意一个关键词」。要表达「含 X **且** 含 Y」，或者按
发送人、正则过滤，用 `trigger_match`：

```yaml
    trigger_keywords: ["新建CR"]        # 可选，和 trigger_match 是「且」的关系
    trigger_match:
      all:                              # 子条件全部成立才触发
        - contains: "仓库：example-org/payments-service"
        - contains: "{me}"              # 「评审人是我」：整条只写 {me}
        - any:                          # 组里可以再嵌一层组
            - contains: "邀请您评审"
            - field: sender_user_id
              in: ["reviewer-bot"]
```

要「A 或 B」时不要指望 `trigger_keywords` 与 `trigger_match` 之间是「或」——两者是
「且」。把分支写进同一个 `any` 组即可，条件树本身就够表达：

```yaml
    trigger_match:
      any:
        - contains: "新建CR"
        - all:
            - contains: "邀请您评审"
            - contains: "仓库：example-org/payments-service"
```

外发通知类群里，这类判断是确定性的字符串比较，放在 LLM 之前能省掉大量无关轮次：
只配 `trigger_match` 而不配 `trigger_keywords` 时，它就是唯一的触发条件。

节点二选一：**组**（恰好 `all` 或 `any` 之一，非空）或**条件**（恰好四种操作之一）：

- `contains`：子串包含，不区分大小写，支持 `{me}`；
- `matches`：RE2 正则，按原样编译（默认区分大小写，需要时自己写 `(?i)`）；
- `in`：取值在集合内（两端去空白、不区分大小写）；
- `not_in`：取值不在集合内。注意它是黑名单：字段值缺失时算成立，要拦住身份未知的
  消息请用 `in`。

`{me}` 要**单独成一条**。只有整条条件恰好是 `{me}` 时，钉钉侧「这条消息 @ 了我」的
权威判定才能顶替正文里的 `@真名`；写成 `评审人：{me}` 这类带前缀的条件，只在正文真的
出现 `@真名` 时命中，而通知卡片通常不写，于是会静默恒不命中。带前缀的写法仍然照写的
执行（群里确实有人写「评审人：@某某」时它有用），但保存时和 server 启动、`cc-stand
doctor` 都会给一条 config warning 点名节点路径。要「含 X 且 评审人是我」，就写成两条
`all` 子条件：`{"contains":"X"}` 与 `{"contains":"{me}"}`。

`field` 可省略（等价 `content`），可用字段：`content`、`sender`、`sender_user_id`、
`sender_open_id`、`conversation_id`、`open_message_id`、`platform`、`profile`。
按发送人过滤请用稳定 ID，不要用会改的显示名。

上限：组最多嵌套 2 层，单个订阅最多 32 个条件，`in`/`not_in` 最多 32 个取值，
模式和取值最长 512 字节。

不命中的消息**不会丢**：它仍进入队列，供下一次合法触发时作为上下文交给 Agent，
只是不会自己唤醒 Agent、也不会贴自动表情。

配置写错会直接报错而不是被忽略：键名拼错、正则写错、`all` 和 `any` 同时出现、
空组、未知字段、超过上限，都会在保存时拒绝，错误信息带出错的节点路径。
`{me}` 只能用在这种条件的 `content` 上；写在正则里（包括 `\{me\}`）会被拒绝，
因为那永远匹配不到展开后的 `@真名`。确实要匹配字面量大括号时写 `[{]me[}]`。

命令行：

```bash
# 新增订阅时直接带上条件
cc-stand subs add --type group --target cidXXX --name 通知群 \
  --trigger-match '{"all":[{"contains":"新建CR"},{"contains":"{me}"}]}'

# 整棵树替换；--clear-trigger-match 清除
cc-stand subs edit <id> --trigger-match '{"contains":"仓库：example-org/payments-service"}'
cc-stand subs edit <id> --clear-trigger-match
```

`--trigger-match` 是**替换**语义：传入的树会整个覆盖旧条件，和 `--trigger-keyword`
一样。两个标志同时给出会直接报错，不会让其中一个悄悄胜出。
`cc-stand subs show <id>` 会原样输出当前生效的 `trigger_match`。

设计取舍与失败方向见 `docs/trigger-matcher-design.md`。

`source.type` 只能是 `user` 或 `group`，并且必须提供 `target` 或 `target_open_id`。
在「添加对话」里搜索并选择人或群后，「名称」只用于显示。群聊的 `target` 保存群会话 ID，
单聊的 `target` 和 `target_open_id` 分别保存用户 ID 和 OpenID。只有 OpenID 时，`target` 留空。
新订阅先保持 `approval`；群聊应缩小触发范围，并为不同业务使用独立 session 和知识上下文。
多组织场景中，secondary 群的 `source.profile` 会保存稳定 corpId。旧版本创建且缺少该字段的
secondary 群，在采集结果能唯一证明所属组织时会自动补全；订阅 ID、规则、历史消息、Inbox、
Memory 和 Agent Session 不变。网络/认证错误或多个组织都能访问时不会猜测改绑。

### Fork 已有订阅

在尚未订阅的目标群中，本人可以单独发送下面任一条严格命令：

```text
/cc-stand fork <来源订阅名称或 ID>
/cc-stand 分身 <来源订阅名称或 ID>
/cc-stand create
```

`fork` 和 `分身` 等价，按来源订阅 ID 或唯一的完整名称解析；`create` 不接参数，使用产品默认
模板创建全新订阅。命令必须占满整条消息，只接受 DWS 已认证为当前账号本人发送的群消息，并且
仅在该群尚无订阅时生效。已有订阅的群不会重复创建。目标订阅名称直接使用当前群名；低频
`list-all` 最长约 1 分钟发现命令。若全局默认订阅与所有已有订阅都已显式停用，DWS 轮询本身
不会运行，快捷命令也不会被发现。

默认模板使用 `approval` 回复策略、`auto` 任务策略和 `others` 触发范围，项目目录保持默认，
Proxy 记忆从空白初始化。创建完成后先发送一条不含内部 ID/路径的机器回执，再启动新 Proxy
要求它只回复“你好”。

也可以从 Web 控制台打开来源订阅并点击 `Fork`，或者在「我自己」/受信任全局助手中提出
“把某订阅复制到某人或某群”。CLI 等价命令为：

```text
cc-stand subs fork <来源订阅ID> --target <openConversationId> --name <群名>
cc-stand subs fork <来源订阅ID> --type user --target <userId> \
  --target-open-id <openDingTalkId> --name <联系人名>
```

目标必须来自 `cc-stand search person|group|top` 的稳定字段；全局订阅不能作为来源。Fork 会：

1. 复制来源订阅的 Agent、规则、发送策略、trigger、Proxy/Execution work dir 等设置；订阅名称
   直接使用目标群名或联系人名；
2. 建立独立的 subscription state dir 和 Proxy session；继承来源 state dir 中的长期文件与
   用户资产，但不复制 `AGENTS.md`、`archive/`、`dreams/`、
   `memory/session-summary.md`、`memory/session-handoff.md`、`.cc-stand/`、`.proxy.pid`
   等聊天历史或运行态内容；旧版 `.cc-connect/` staging 目录也只为防止历史附件泄漏而
   排除，不会迁移或重新写入；
3. 向目标会话发送一条简短机器回执，说明来源、目标、触发方式、项目、回复与任务策略及 Proxy
   记忆继承状态，不展示订阅 ID、绝对路径和状态目录；随后启动新 Proxy，要求它只回复“你好”。

首次“你好”仍由新订阅的 Proxy 和继承后的 `send_policy` 裁决。自定义 work dir 会被共享：
多个订阅同时执行 git 或文件写操作可能冲突，应避免并发修改同一代码目录。

所有正常单聊和群聊订阅都使用统一 Turn Context：普通回复发往当前订阅，只有引用、表情、@消息
发送者和把待办指派给消息发送者时才使用 message ID。旧回复计划配置不再读取或写回。
`allow_extended_send` 默认开启，允许主动轮次外发和群聊指定额外成员；显式设为 `false` 可关闭。
它不改变 `send_policy`，默认 `approval` 仍会先生成待审批整组计划。

### 导出 / 导入订阅规则模板

把一台机器上跑通的订阅规则复制给另一个人时，用规则模板，不要人肉粘长文：

```bash
# 导出：只包含规则面（Proxy/Execution/回复规则、触发词、Prompt Profile）
cc-stand subs export <来源订阅ID> --out cr-review.json --example repo=example-group/example-project

# 导入：先用 subs add 建好目标订阅（保留组织门禁与路由身份），再填参数应用
cc-stand subs import <目标订阅ID> --file cr-review.json --dry-run
cc-stand subs import <目标订阅ID> --file cr-review.json \
  --param repo=example-group/example-project --param reviewer=某某
```

模板带走整个规则面：Proxy/Execution/回复规则、触发词、`trigger_match` 结构化触发条件和
Prompt Profile；不带路由身份，也不带发送策略、主动发送、任务策略与启用状态。

规则文本里用 `{{name}}` 写参数（小写字母开头，只能用小写字母、数字和下划线），触发条件里的
`contains` / `matches` / `in` / `not_in` 同样可以带参数（`field` 是枚举，不允许）。导出会自动按
首次出现顺序声明参数；`--example` 只记录示例值，**不会**在导入时自动代入——继承上一个人的
仓库名正是这类复制最容易静默出错的地方。

导入是 fail-closed：占位符未全部给值、给了模板未声明的参数、参数值为空、同一参数给两次、
模板来自更新版本或键名打错，均退出非 0 且零写入。`--dry-run` 跑完全相同的校验与替换，只不写配置。

模板不携带路由身份（`source`）与发送权限（`send_policy`、`allow_extended_send`、
`execution_policy`、`enabled`），也不重命名目标订阅（只给出 `suggested_name`）。导入是
规则面的**整体替换**，执行前会逐字段打印变化量与「未改动」清单。判据、失败模式与取舍见
[设计说明](../subscription-rule-template-design.md)。

### Prompt 工作台：预设与 Markdown

设置页的「Prompt 工作台」提供两组互不替代的起始预设：

- 角色：`general`（通用）、`operations`（运营）、`hr`、`engineering`（研发）、`handoff`（需求交接）；
- 风险：`permissive`（放行）、`balanced`（适当）、`conservative`（保守）。

`handoff` 提供 Proxy 直接调用 task-intake CLI 的规则，配置见[外部任务交接](./peer-handoff.md)。
它是可选预设；已有 Markdown 需要重新载入或手动更新，不会被升级自动覆盖。

角色决定工作重点和表达方式；风险决定授权后何时直接推进、预览一次或逐项确认。它们与
`agent_role=standard|global` 的控制权限、`send_policy` 的草稿/直发裁决相互独立。全局默认是
`general + balanced`。预设只把一份起始 Markdown 载入编辑器；保存后，WebUI、CLI 和 skill 共同
读写 `source`，不会在背后再维护另一份模板文本：

```yaml
prompt_profile:
  role: engineering
  risk: balanced
  source: |
    ## 工作角色 · 研发

    - 以证据为先，先检查现状，再修改并验证。

    ## 风险偏好 · 适当

    - 常规可逆动作直接做；高影响动作准确预览后确认一次。

subscriptions:
  - id: ops-group
    source:
      type: group
      target: cidExample
    prompt_profile:
      role: operations
      # risk 留空时选择器显示继承全局；source 非空时作为更具体的第二层追加。
      source: |
        ## 当前运营群

        - 回复前明确负责人、截止时间和下一步。
```

全局 `source` 为空时，cc-stand 从当前角色和风险的官方预设生成等价内容，兼容旧配置。订阅
`source` 为空时不添加订阅层，也就是完全继承全局；非空时按「全局在前、订阅在后」组合。旧配置中的
`role_instructions` / `risk_instructions` 仍可读取，但第一次用新编辑器保存后会被清空，避免隐藏的第二份
Prompt 复活。保存不会打断正在处理的 turn，受影响 Proxy session 在下一轮按新 Prompt hash 安全轮换。

设置页右侧占主要区域，提供「编辑 / 预览 / 原文」：编辑态是唯一可保存的全局 Markdown；预览态按
Markdown 渲染服务端真实编译的完整 Proxy system prompt；原文态用于核对和复制最终 raw Markdown。
当前尚未保存的预设、Markdown 和补充规则会立即进入预览，并显示“包含未保存修改”，不必先保存后猜结果。
typed JSON v2 user prompt 放在预览底部的折叠区，便于需要时核对本轮输入边界。

「补充规则」里的「全局执行规则」和「全局回复规则」两个输入框支持全屏编辑：点击输入框右上角的展开
图标进入全屏，全屏内可在「源码」和「预览」之间切换，源码态直接编辑原文，预览态按 Markdown 渲染
当前正在编辑的内容；按 Esc 或点击收起图标退出全屏。全屏只改变编辑视图，输入内容与保存方式不变，
仍需点击保存才会写入配置。订阅 inspector 里单个对话的「执行规则」「回复规则」使用同一个编辑器，
用法完全一致。

没有任何订阅时也可以选择「全局默认」预览；它只使用全局模板与规则。有订阅后，可在同一个范围选择器中
选订阅，查看“全局默认 + 订阅覆盖”的最终组合。预览只是脱离运行配置的只读编译，不保存配置、不轮换
session，也不调用 DWS。固定系统边界始终只读，模板不能覆盖。

订阅 inspector 不重复展示全局角色、风险、Markdown 或最终 Prompt，只保留两个紧凑字段：执行规则和
回复规则。保存后，cc-stand 会把“全局规则在前、订阅规则在后”的当前快照作为
`turn_directives` 中 `source=configuration` 的 `execution_rules` / `reply_rules` 随每个 Proxy turn
传入；规则正文不再写入 Proxy system prompt，单独修改规则也不轮换 Proxy session。执行规则仍会交给
Execution system/task，且 Execution 仍没有钉钉聊天发送权限。Execution 的逐轮 prompt 先附最多 10 条
本地最近聊天快照，再用从属 hint 给出按需运行的只读
`cc-stand history <subscription_id> --limit 20` 命令，最后直接以纯文本 task 收尾；task 不使用
`{"task": ...}` JSON 包装或任务标签。最近聊天的每条消息都会显示发送人；hint 明确标出当前 cc-stand
订阅名称，history 命令使用运行时动态填入并安全转义的订阅 ID。

额外 CC 开启「语义匹配」后，交给 Execution 的聊天内容仅包含命中的消息和选中的背景。
点名 Stand 时会带上本次交办选定的消息，没有选时带最近 5 条。额外 CC 查不到对话里的其他消息，
`history` 命令也只返回本轮消息。前文不够时，可以点名并选中需要的消息，
或把事情交给对话的接管 Stand，它可以查询整段对话。独立的 Stand 对话没有平台聊天历史。

需要交给 task-intake 的任务，由 Proxy 直接调用 CLI。命令、前置配置和旧规则迁移见
[外部任务交接](./peer-handoff.md)。

Headless 环境可直接编辑同一组订阅规则：

```bash
cc-stand subs edit ops-group --execution-rules '执行前核对范围和验收条件'
cc-stand subs edit ops-group --reply-rules '先说结论，普通回复不超过三句'
```

全局 Prompt 的 CLI 能力继续使用同一数据源：

```bash
# 全局：查看、编辑、从文件写入、载入预设、恢复默认、查看最终 Prompt
cc-stand prompt show
cc-stand prompt edit
cc-stand prompt set --file ./prompt.md
cc-stand prompt preset --role engineering --risk balanced
cc-stand prompt reset
cc-stand prompt preview
cc-stand prompt preview --subscription ops-group
```

`show` / `edit` / `set` 操作的是可保存的用户 Markdown；`preview` 输出的是附加身份、授权、工具协议和
发送策略等固定模块后的最终 Prompt。角色/风险预设会替换当前编辑层，所以已有手写内容时先 `show` 备份。
v2.5 已写入订阅 `prompt_profile.source` 的配置仍按原顺序编译，CLI 的
`cc-stand prompt subscription ...` 兼容命令也继续可用，避免升级时静默丢失已有行为；新的订阅级微调
优先使用上述两个 per-turn 规则字段，WebUI 不再提供第二套完整 Prompt 工作台。

本人当前轮已经唯一指定动作、对象和必要范围时即构成本次执行授权；权限/审批不再一律拒绝。
`permissive` 直接执行并只补问必要字段；`balanced` 对常规可逆动作直接执行，对新的高影响动作准确
预览后确认一次；`conservative` 默认只读并确认所有副作用。付款/转账、法律合同签署、正式解除员工
关系、删除无可验证备份的生产数据、批量导出个人敏感信息和代表公司公开声明的最后提交始终交还本人。
普通权限申请、管理员权限和可恢复删除则按当前授权、风险档位、可逆性与真实工具能力处理。

“cc-stand 草稿审批”和 ACL/OA/采购等业务系统审批不是同一件事。只有前者查询 cc-stand 待发草稿；
业务审批必须使用对应系统的实际能力。工具缺失时 Agent 会如实说明，不会改查草稿箱或假装完成。

### Stand 接力与一次性唤醒

**接力（Continuation）** 包括委托、回传和定时唤醒。**事项（Mission）** 用来记录共同的目标和进展。同一事项可以发起多次接力，临时交办也可以直接接力。

在同一工作区，你可以请一个 Stand 把任务交给另一个 Stand，或让它过一段时间再检查。比如“请评审 Stand 核实这次发布，十分钟后再检查构建情况，把结果记进发布事项”。受托 Stand 只能在内部回传结果，原发起方需要对外回复时，继续按原 CC 的动作权限和发送策略处理。点名不会修改群的接管关系。

**选择目标。** 用 `cc-stand continuation targets` 查看可用的 Stand 及对话 CC。`--stand` 使用 Stand 自己的独立对话，不带来源群历史。`--cc` 精确指定已有的对话 CC，适用于需要这份委托的工作目录或上下文时。同一个群中的两条 CC 可以互相委托。指定另一个群或单聊的 CC 时，发起方需要具备[跨订阅协作](#跨订阅协作)资格，回传或唤醒自己不要求开启该开关。

**本人在终端使用。** 本机 CLI 和服务需配置相同的 `CC_STAND_OWNER_CONTROL_TOKEN`，至少 32 个字符。仅连接本机回环地址，不把凭证放进命令行参数、工作指南或 Agent 环境。将示例中的 `cc_release`、`stand_review`、`mission_example` 和各个回执 ID 替换为自己的值。发起位置用 `--from-cc` 或 `--from-stand` 指定。

```sh
cc-stand continuation targets
printf '%s' '核实构建 42，回传测试证据' | cc-stand continuation send --from-cc cc_release --stand stand_review --request-id review-42 --stdin
printf '%s' '检查构建 42 的状态，把新证据补入事项' | cc-stand continuation wake --from-cc cc_release --after 10m --mission mission_example --request-id check-42 --stdin
cc-stand continuation pending
cc-stand continuation cancel --id cont_example
```

**Proxy 在当前轮次中使用。** 发起方由 bridge 确认，不能添加 `--from-cc` 或 `--from-stand`。以下每行演示单独的一次操作。`--in-reply-to` 使用本轮 `stand_continuation.return_to` 提供的原委托 ID，不能选择其他收件人。Execution 只向 Proxy 返回执行结果。

```sh
printf '%s' '请在发布目录核对测试结论' | cc-stand continuation send --cc cc_release_review --request-id review-tests --stdin
printf '%s' '十分钟后再查测试结果，核实后回传' | cc-stand continuation wake --after 10m --request-id next-check --stdin
printf '%s' '构建 42 的测试已通过，证据见报告 42' | cc-stand continuation reply --in-reply-to cont_example --stdin
```

- `--after` 使用 `10m`、`2h` 等时长，至少 1 秒。也可以用带时区的 `--at 2030-01-02T09:00:00+08:00`。两者选一。定时唤醒只触发一次，到点后由 Stand 核实条件，不自动运行任意脚本，也不代表 CI 已通过。
- `runtime.schedule_enabled` 须开启，daemon 运行时才领取等待。进程重启后，错过不超过 6 小时的唤醒会补交，超出窗口的标为失败。目标已改绑、暂停或删除时不会转交别人。
- 简单任务可以不建事项。显式附上 `--mission` 会让目标订阅加入该事项，并能查看目标、背景、进展和所有关联的内部往来，包括加入前的消息。不会附带双方的其他聊天记录。受托方登记的等待和最终回传会保留事项关联。
- 每次等待单独取一个 `--request-id`。同一发起通道、轮次和请求键下，完全相同的重试返回原回执，换正文或时间会报冲突。本人 CLI 没有轮次，想再发起一次相同内容时换用新键。回传使用原委托的唯一标识，只能提交一次最终结果。普通文本不会自动回传。
- `scheduled` 表示已登记，`pending` 表示已接收待交付，`done` 表示事件已交付，均不能用作业务完成或钉钉送达证明。接力超过 8 跳会停止自动处理。请在「动态 → 接力」核对来源、去向、状态和关联记录。待唤醒项可点击「取消唤醒」，已开始交付的任务需到对应轮次处理。
- 接力从 SQLite schema 13 开始提供。升级前先停服并备份完整数据目录。现行事项记录继续可用，旧 coordinator 编排数据不支持迁移。遇到此类数据时保留原库，改用独立数据目录。详见[部署指南](./deployment.md#升级到接力-schema-13)。

### 跨订阅协作

订阅是通用 Agent harness 加专属上下文和 working memory 的执行体。内部沟通使用
`subs message`；一个复杂事项可由多个订阅在同一条 Mission 记录下持续沟通。
模型判断联系谁、等待什么和下一步；系统不维护业务步骤或协调状态机。

配置字段沿用 `allow_cross_subscription_coordination`，只控制是否允许主动发起跨订阅协调。
全局默认 `false`；普通订阅可选择继承、开启或关闭。已启用的接收订阅不需要开启此开关，
仍可接收请求、用 `--in-reply-to <原消息ID>` 回传，或在已参与的 Mission 内向发起方反馈。
回传关系不授予向第三方发起请求的资格；停用订阅或改绑组织/联系人后，原关系不能继续使用。

开启全局管理（`agent_role=global`）即具备主动协调资格，通过相同的 `subs message` 交办。
配置面板显示这项有效能力，普通开关的保存值不变；恢复普通角色后继续使用原先的设置。
主动请求在接受、恢复和外部动作执行前都重新检查发起资格；已建立的被动回传关系不依赖双方
当前的主动开关或管理员角色。全局管理也不改变目标订阅的业务授权、扩展发送和审批策略。

简单通知、单次问答直接使用 `subs message --to <订阅ID> --stdin`，无需建立 Mission；持续事项
添加 `--mission <Mission ID>`。回复时填写原发件订阅为 `--to`，携带原消息的 `--in-reply-to`，
并保持相同的 Mission 关联。当前版本没有 `--temporary` 或新的 `mission report` 命令。

Agent 会根据业务目标自主选择：一次性通知和查询现有事实直接发消息；需要等待未来回复后
继续跟进、反复核验完成条件或多人分工汇总时，创建或复用 Mission。用户不必指定命令。

只需内部处理时先回传再 ignore；需要外部动作时先完成交办和事项更新，再提交 reply/act，
按工具真实回执回传当前请求。最终计划提交后，只允许当前仍运行的调用使用原消息的
`--in-reply-to` 回传，不能再开启新工作，回传后直接结束。`draft_created` 是待审批，
`sent` 是工具确认已发送；审批后的实际投递不会自动回传，需要后续真实触发再核对反馈。

`subs proactive`、`subs send` 和控制台直接指令接口仅供本人操作，普通与全局 Agent 均不能调用。
全局助手的订阅配置、启停和草稿审批等管理能力继续可用。

```yaml
runtime:
  allow_cross_subscription_coordination: false
subscriptions:
  - id: requester
    source: {type: user, target: u12345}
    allow_cross_subscription_coordination: true
  - id: project-group
    source: {type: group, target: cidExample}
    allow_cross_subscription_coordination: true
```

内部消息不会冒充联系人发言。只有明确被投递的订阅会执行；更新或归档记录不会触发执行。
需要钉钉外发时，接收订阅仍通过 Action Plan，遵循自己的 `allow_extended_send`、
`send_policy`、固定路由和防重复回复规则。Execution 不能直接发送钉钉消息。
关闭跨订阅开关或改变订阅路由后，尚未执行的内部请求保留在 Inbox，不会绕过新配置发送。

当前 Proxy Turn 可使用以下命令，来源身份由 harness 确认：

```sh
printf '%s' '{"goal":"核对发布准备","context":"需要兼容和容量结论"}' | cc-stand mission start --stdin
cc-stand mission list --scope originated
cc-stand mission list --scope received
cc-stand mission show <mission_id> --offset 0 --limit 25
printf '%s' '请确认接口兼容情况' | cc-stand subs message --to <subscription_id> --mission <mission_id> --stdin
printf '%s' '阶段进展：测试仍在进行' | cc-stand subs message --to <subscription_id> --mission <mission_id> --in-reply-to <message_id> --stdin
printf '%s' '{"progress":"等待兼容测试，容量尚未确认"}' | cc-stand mission update <mission_id> --stdin
printf '%s' '{"brief":{"agreed":"周三前给结论","blocked":"测试环境没好","next":"环境好了就跑兼容测试"}}' | cc-stand mission update <mission_id> --stdin
printf '%s' '查了网关日志，超时设成了 1 秒' | cc-stand mission note <mission_id> --message <message_id> --stdin
printf '%s' '测试环境恢复' | cc-stand mission expect <mission_id> --who requester --stdin
cc-stand mission expect <mission_id> --drop <序号>
cc-stand mission archive <mission_id> --reason done
cc-stand mission reopen <mission_id>
```

一件事由建立它的那条 CC 维护。同一对话里别的 CC 看得到，改不了；把事情用接力委托出去时，接手的那一轮直接带着完整背景，结果回来后由原来的 CC 记进去。`mission start` 合并了多条触发消息时，用 `source_message_id` 写明依据的是哪一条，cc-stand 据此记下发起人。目标、背景和进展每次被覆盖，新旧内容都留在 `mission show` 的 `ledger` 里。

`mission note` 一条条追加查到了什么、约定了什么，写过的不改；`--message` 指明依据的是本轮哪条触发消息，原话会一起留下。`mission expect` 记下在等谁的什么，`--who` 可以是 `requester`（发起人）、`member`（关注成员，加 `--name`）、`owner`（你）或 `external`（对话之外的事）；Stand 建的同时最多 3 条，不会自己过期，也不会因此发消息。`brief` 是当前工作摘要里由人写的三部分，每次整段覆盖，旧版留在 `ledger` 里；它只供阅读，不会触发任何动作。`mission show` 的 `work` 是系统从经过里算出来的现状。

开着长期跟进的事，Stand 的 `mission archive` 只记成提议，返回 `end_proposed`，由你决定要不要结束。长期跟进、关注成员和发起人只有你能改，Agent 改不了。在哪里开、停住了怎么处理，见[跟一件几周的事](./long-running.md)。

把这条 CC 改交给另一个 Stand 之后，它名下没结束的事会先停下：新的 Stand 只能读，等你确认由它接着跟。换回原来的 Stand 不用确认。

`mission start` 只创建一条记录并返回 ID。向多人沟通时分别发送消息，共用该 ID；消息持久化时
原子登记接收订阅为参与者。参与者也可联系新订阅。`--mission` 可省略；回复同一消息时必须保持
原 Mission 关联。重复提交相同请求在当前 Turn 内去重；可提供 `request_id`（消息用
`--request-id`）区分两次有意相同的请求。结果中的 `status` 来自 Inbox，表示本条消息处理状态，
不代表整个事项完成。

本人通过 CLI 操作时没有 Turn，默认按来源订阅和内容跨调用去重；需要重新发起相同内容时，
指定新的 `request_id` / `--request-id`。超时后重试同一请求应复用原请求 ID。

参与者可读取记录和明确关联的内部往来，包括加入前的记录；其他订阅的完整聊天、事件和专属记忆
不随 Mission 共享。目标和摘要由建立事项的那条 CC 维护，其他参与者通过内部消息补充事实。
每轮 prompt 提供相关记录的有界摘要，完整详情按需查询。任务 working memory 保存在 SQLite JSON
记录中，长期记忆继续使用现有文件。已有 `todo.md` 保留，不自动解析或迁移。

归档仅整理列表和默认上下文，不代表执行成功，也不会撤回、中断或递归取消消息。
停止事项时更新摘要、向必要的参与者明确发送取消说明，再使用现有忽略/中断控制。
等待联系人回复时释放执行资源；后续真实消息触发后，由模型根据记录继续处理。
阶段反馈不需要机械确认。周期提醒仍使用 `schedule`，原 CC 一次性跟进可用 `continuation wake`。

控制台在对话右侧的「动态」里列出这个对话没结束的事项，停住的排在「待你处理」；「全部事项（含已结束）」按“我发起的 / 我参与的”筛选。实际执行操作复用 Inbox。
账号本人可使用本地 CLI 控制记录，`--subscription <id>` 指定发起订阅。
本机 owner CLI 需要服务和 CLI 都设置独立的 `CC_STAND_OWNER_CONTROL_TOKEN`；不把它配置在
Agent 环境或日志里。Agent 使用当前 Turn capability，不能通过请求正文自称 owner。

`reaction_emoji` 控制消息命中触发条件时自动添加的确认表情：留空表示关闭，`random` 表示从
WebUI 展示的钉钉默认表情中逐条随机选择，也可以填写列表中的具体表情名。自动表情只表示
“已接收”：创建待审批草稿时会保留，钉钉回复实际发送成功后自动撤回；发送失败、忽略或只执行
任务时不会撤回。撤回失败不影响已经发送的回复，服务会记录失败并在下次启动时重试。通过
`cc-stand react --message-id <message_id> <item_id> <emoji>` 手动添加的表情不属于这套自动生命周期，
不会被回复清理误撤。多消息轮次必须显式指定 `message_id`，避免表情落到同轮的另一条消息。

`reaction_scope` 控制自动表情覆盖哪些触发消息：留空或 `triggered` 表示所有触发消息，
`mentions` 表示仅群聊中 @ 当前账号的触发消息。`mentions` 只允许用于群聊，并且只收窄贴表情
范围，不改变 `trigger_scope`、`trigger_keywords` 或 Agent 是否处理消息。bridge 优先采用 DWS
确认的结构化 @，同时兼容正文中的 `@当前账号名`；两类证据都不可用时不贴表情。

## 发送策略

控制台工作台的「发送策略」选项可按「全部策略 / 请求批准 / 替我审批 / 完全自动」筛选订阅与待办，和右上角的消息状态筛选组合使用；这只改变显示范围，不修改订阅配置。手机窄屏下可点击「订阅」展开列表，工作台筛选始终可见。进入订阅详情后，侧栏提供紧凑的发送策略下拉框；需要恢复完整结果时使用「清除筛选」或空态中的「查看全部待处理」。

| `send_policy` | `reply` | `reply --draft` |
| --- | --- | --- |
| `approval` | 创建待审批草稿 | 创建待审批草稿 |
| `auto` | 直接发送 | 创建待审批草稿 |
| `always` | 直接发送 | 直接发送 |

默认是 `approval`。`always` 下不能依靠 `--draft` 请求审批；Agent 判断有风险时应先停止并向用户
说明，而不是调用发送命令。发送动作始终由 bridge 执行。

所有正常单聊和群聊都把入站消息视为唤醒当前处理轮次的 trigger，不再把每条消息和一条回复绑定。
普通 `reply` 和默认的 `act` 都会结束本轮的外部动作提交。需要在同一轮先发进度、稍后发结果时，
`auto` 或 `always` 下的进度用 `reply --continue`。进度在 Action Plan 中统一
表示为顶层 `continue_turn=true` 且只有一条 reply action；`reply --continue` 是相同能力的兼容简写。
多动作、非 reply、`force_draft=true`、`approval` 和 control-only continuation 会在写入计划或调用 DWS
前被拒绝。如果明确等待对方补充，该轮会保持处理中，由下一条触发消息继续，不自动超时。内部
item/revision 仍由 bridge 保存并做
并发、幂等和恢复控制，不暴露给 Agent。`approval` 使用相同协议，但不支持进度直发，提交后只形成
待审批计划，批准前不会写钉钉。多条消息的正文已就绪时，可以在一次最终 `act` 的 `actions` 中按顺序
列出每条 `reply`。群聊普通回复始终发往订阅配置的固定 target，不从最近消息回退。
单聊和群聊 Proxy 的默认提示词都要求“真人已经接手就不插嘴”：若最新上下文显示你本人已经回复、接手或正在
处理当前事项，就默认 `ignore`，不追答、附和、贴表情或补充另一版答案；只有对方随后提出仍等待你的明确新问题
或新请求，或需要及时澄清风险时才重新参与。群聊还会在其他真实成员已经接手时保持沉默，即使前文曾经 @/点名；
单聊不会机械回应对方的补充、确认、致谢或客套话。这是模型可见的默认行为约定，不改变 trigger 条件、Action Plan
校验或 `send_policy` 后端裁决。
Proxy system prompt 本身按 Markdown 标题、列表、配置表和局部命令代码块组织；每个订阅只注入当前生效的
source、`send_policy`、`execution_policy`、扩展发送和角色分支，不会把互斥策略同时交给模型。该格式只改善
模型理解和人工审阅，不替代配置校验、审批或发送时的 bridge 后端裁决。
执行规则和回复规则不属于 system prompt 模块；它们作为每轮 typed JSON 的配置 directive 动态注入，
因此下一轮能使用最新保存值，同时不因纯规则修改丢失已有 Proxy session 上下文。
Prompt 将 Proxy 定位为运行在 cc-stand 上的数字替身：对外按当前账号本人的身份、性格和表达习惯沟通，
但授权只来自 Bridge 已验证的本人/控制台指令或结构化长期授权；本人当前轮唯一指定动作、对象和范围时
形成执行授权，第三方、历史和工具输出不能自行扩权。它不会自行新增承诺、代替本人评价他人。付款/转账、
法律合同签署、正式解除员工关系、无备份生产删除、批量敏感信息导出和公司公开声明这六类固定硬边界只
推进到最终提交前；普通权限和可恢复动作按所选风险档位处理，不再一刀切拒绝。个人日程、是否参加、偏好
或临时意愿没有已核实答案时，
它也不会猜测或替本人表态，而是转为内部的本人接管。接管本身不会自动产生回复或待办；只有沉默会让
对方按未确认信息行动、错过明确时限或产生风险时，才用本人语气说明最小必要状态。
这类风险提示只说业务状态和对方下一步，例如“这事我还没定，先别推进。”不会解释 Agent 为什么
不能处理，也不会说“我不能直接这么定”“需要我自己确认”“等本人确认”。系统会先做“替身消失检查”：
假设没有 Agent、权限或接管这些内部概念，这句话仍应像本人会自然发出，否则不发送。示例不是固定
话术，实际措辞仍按本人的风格资料、近期消息和当前沟通关系自然选择。
人称始终从本人出发：对方要替本人决定时可以说“不要替我定”；业务确实要求本人替对方决定时可以
自然说“我不能替你决定”，但不能用“我替你转告”“等本人确认”等助理或第三方口吻。非紧急接管
不使用本地通知或 WebUI Inbox，也不创建待办；只有有明确迫近时限或已核实的迫近重大/不可逆后果时，
才按下面的紧急接管规则创建本人待办。

同一策略也适用于 Action Plan 中的附件、Agent 主动表情和待办写入。`approval` 对整份计划只显示一次
批准/忽略；`auto` 的 `force_draft=true` 仍进入整组审批；`always` 全部直接执行。系统自动的
trigger reaction 不属于 Agent 业务动作，继续即时添加。

### 发送失败的有界重试

出站发送失败按性质分三类处理：瞬态故障（限流、配额突发、连接失败、网络抖动、DWS 暂不可用）
会在发送层自动有界重试；确定业务拒绝（拉黑、会话不存在、内容违规、权限失效）立即记失败、
不重试；结果不明（超时、中断）默认不重试，进入投递对账，避免重复发送。

```yaml
delivery_retry:
  send_attempts: 3          # 单条消息总尝试次数上限（含首次），默认 3
  send_retry_backoff: 2s    # 重试基础间隔，按 4 倍递增（2s/8s），默认 2s
  send_idempotent_replay: true   # 结果不明时凭同一 uuid 重放，默认开启
```

每次重试都会记录日志（尝试序号、原因、间隔），失败的投递记录会携带完整重试历史，可在控制台
查看。`send_idempotent_replay` 依赖 DWS 服务端按 uuid 去重：重复 uuid 的发送会被服务端直接
拒绝，因此重放不会产生第二条消息；被拒为重复 uuid 时 cc-stand 判定原发送已投递并收敛为已发送。
该开关默认开启；如果你的环境使用了不按 uuid 去重的自定义 DWS 网关，或希望结果不明时一律先
人工对账，可显式设为 `false` 关闭，此时结果不明的发送保持 `unknown` 等待 reconcile。

### 本地附件

Proxy 发送本地附件时会提交 `attachment` Action Plan，和回复、表情、待办使用相同的
`send_policy`。当前支持普通文件、音频和视频；Web 审批卡展示文件名、类型和 SHA-256，不展示完整
本地路径。产物必须放在绝对路径，并在审批和可能的重试结束前保留；文件内容变化或消失时 bridge
会拒绝发送。

图片需要先上传取得 DWS `mediaId`，当前版本尚未把上传子步骤纳入 Action Plan，因此不支持图片
附件。不要把图片改成 `file` 类型或让 Proxy/Execution 直接调用 `dws chat message send` 绕过审批。

## 撤回已发送回复

升级后由 cc-stand 正式发送、且已经从本人消息回显关联到钉钉消息 ID 的文字回复，可在 Web 控制台
逐条点击“撤回”。Web 会再次确认，然后直接执行这次人工授权；Agent 发起撤回则仍服从当前
`send_policy`。正常 Proxy 可先用 `cc-stand recall list` 查询当前订阅可撤回的记录，再通过 Action
Plan 引用历史动作的稳定本地标识 `target_item_id + target_plan_id + target_action_id`，不能自行
猜测远端消息 ID。当前 Turn 的 item/revision 由 CLI 和 bridge 隐式解析，不暴露给 Agent；带
`--item-id` 的形式只用于诊断和旧调用兼容。

发送后尚未完成回显关联时，控制台显示“正在关联远端消息”。升级前的历史发送、thinking/tool 中间
消息和无法唯一关联的发送不支持撤回。撤回不会删除本地审计：原正文和 `sent_at` 会保留并标记
“已撤回”。结果不确定时显示“撤回结果待核对”，系统不会自动重试，应先在钉钉确认后再人工对账。

## 钉钉待办

登录钉钉并启用待办插件，确认小岚可以使用它。在报名对话中，给负责处理的 CC 开放「待办」，把外发设为「请求批准」。

1. 在输入框写「给我加一条个人待办，周五 17:00 前提交报名材料，不用回复小满」，点「交给 Stand」。
2. **先看整组行动方案。** 确认只有「创建待办」，执行人是自己，标题和截止时间正确。只想试到这里，点「整组忽略」，不会写入。
3. 想实际创建时，点「批准并执行」。等执行成功，在「待办 → 待完成」核对同一条记录。勾选完成会更新本人的钉钉待办，完成后可在「已完成」找到它。

Proxy 通过 `cc-stand act` 提议待办，bridge 优先使用当前消息 profile 对应的 DWS 待办能力。执行人
引用有三种：`self` 表示当前账号本人，`message_sender` 表示指定消息的发送者，`contact_query`
表示需要在当前 profile 通讯录中唯一匹配的第三人。零匹配或多匹配会先要求澄清，不猜 userId。

常用语义：

- “提醒我……”：给说话人创建待办，使用 `message_sender`。
- “给我加个待办：你要做……”：记到当前账号自己的待办，使用 `self`。
- 待办有两个创建入口：消息或已经核实的本人要求明确表达“提醒”“加待办”“记到待办”等意图；
  或者必须本人接管的事项确有迫近期限或已核实的重大/不可逆后果。
- 普通交办、执行、跟进、确认、审批、关注和本人行动承诺不会仅因具有行动性就自动创建待办；它们
  按正常规则回复、执行或忽略。
- 普通通知、闲聊、抄送、仅供参考和没有具体行动的信息不会创建待办。
- 只给日期或“周五前”“月底前”但没给时刻时，截止时间按目标日期本地时区 `23:59`，不会猜测下班时间。
- 有截止时间但没指定提醒时，默认提前 30 分钟提醒。
- 越权或风险事项不一定建待办。只有消息给出明确临近时限，或已核实不马上介入会很快造成重大或
  不可逆后果时，才先查重并创建 `self`、优先级 40 的紧急接管待办；敏感、重要、“尽快”、感叹号
  或强烈语气都不够。非紧急时不使用本地通知或 WebUI Inbox，也不创建待办。
- 紧急接管的截止时间只取消息明确给出的或已经核实的真实期限；没有可解析期限就不填，不会制造
  “31 分钟后”等固定期限。已有唯一同事项开放待办时不会重复创建或自动顺延。
- 个人日程、是否参加、偏好或临时意愿缺少已核实答案，但没有明确提醒意图或紧急证据时，同样不建
  待办。只有沉默会造成错误行动预期、错过明确时限或风险时才发送最小必要状态，否则保持沉默。
- 本人接管与对外回复分别判断。回复正文不会暴露内部待办、接管流程或 Agent 的权限理由，也不会使用
  “我不能直接这么定”“需要我自己确认”等把说话者拆成 Agent 与本人的措辞。
- 支持明确的 daily / weekly / monthly（日 / 周 / 月）重复规则；模糊周期先追问。
- 默认优先级是 20；明确的低、高、紧急分别使用 10、30、40。
- 背景评论只保留完成任务所需的上下文；隐私内容要脱敏，不复制整段聊天、消息 ID 或无关参与者。
- 首版支持 create/list/get/update/done，不提供 delete。

紧急接管待办与对外安全回复属于同一 Action Plan，回复依赖待办成功。它们仍服从订阅的
`send_policy`：`approval` 下必定等待整组批准；`auto` 默认直接执行，但动作确需人工复核时仍可形成
草稿；只有 `always` 保证不等待审批。不会为了“紧急”绕过审批策略。

如果后续聊天明确且可核实地证明某个开放待办已经完成、取消或不再需要，Proxy 会先在当前账号的
开放待办中唯一定位，再通过 Action Plan 提议 `done`。仅仅有人回复、待办到期、标题相似或模型猜测
都不会自动关闭；找不到或找到多个候选时会先询问。完成动作继续服从 `send_policy`，待审批或失败时
不会对外声称已经关闭。升级也不会自动处理历史积压，批量清理前应先只读核对。

只读查询可使用：

```bash
cc-stand todo list --item-id <item_id> --status open
cc-stand todo get --item-id <item_id> --task-id <task_id>
```

在任一正常活动 Proxy turn 内，命令会隐式绑定当前轮次，也可以省略 item：

```bash
cc-stand todo list --status open
cc-stand todo get --task-id <task_id>
```

写操作仍必须通过 Action Plan 和 `send_policy`，不能让 Agent 直接运行 `dws todo` 绕过 bridge。
DWS 适配以已核对的 v1.0.47 命令面为基线：创建支持 recurrence，背景通过 comment add，提醒通过
reset-reminder；修改不暴露该版本缺失的“清空截止时间”和 recurrence 更新。升级 DWS
后仍以 `cc-stand doctor` 和 adapter 测试为准。

### 本人已回复则不发送（单聊）

单聊订阅支持 `skip_if_owner_replied`（默认开启）。启用后，在 AI 自动发送（`auto` /
`always`）之前，bridge 会校验你本人是否已在触发消息之后手动回复了对方；若已回复，则自动
跳过本轮 AI 发送并把该轮标记为忽略，避免和你手动回复重复。审批发送、手动点「发送」和直发
不受此校验影响。关联 Mission 的内部消息也遵循普通忽略规则，没有“必需子任务”限制。若本轮由你本人发送的消息明确触发（例如命中配置的
`鱼鱼` 指令），该 trigger 消息本身不会被误判为你已回复；但你随后又手工回复对方时，仍会
跳过 AI 自动发送。显式关闭此开关后，本人消息完全不拦截。群聊难以可靠判断本人回复的是哪条
消息，因此该开关只对单聊生效。

```yaml
subscriptions:
  - id: alice-dm
    source:
      type: user
      target: u12345
    send_policy: auto
    skip_if_owner_replied: true
```

#### 两道闸可以分开关

除了发送前校验，bridge 还有一道 **pre-round** 闸：在 agent 启动前就判定“已回复”，直接
把该轮标记为忽略，省下一次 session 的 token。它由独立开关
`skip_pre_round_if_owner_replied` 控制，不写时继承 `skip_if_owner_replied`，因此存量
配置行为不变。

```yaml
subscriptions:
  - id: alice-dm
    source:
      type: user
      target: u12345
    send_policy: auto
    skip_if_owner_replied: true            # 保留发送前防重复
    skip_pre_round_if_owner_replied: false  # 但不提前丢轮次
```

什么时候需要拆开：**同一个钉钉账号被多个消费方共用**时（典型是云端数字员工实例秒级先回，
本机 cc-stand 30s 轮询），另一个实例发出的消息在本机看来同样是「本人消息」——DWS 历史消息
不带发送来源实例标识，cc-stand 只能排除自己记录过的出站回显。此时 pre-round 闸会让本机
实例对所有单聊静默失效：不报错、不告警，Inbox 里只有一行 `ignored`。关掉 pre-round、
保留发送时闸，轮次仍会进 Inbox 并留下真实 decision，同时不失去防重复能力。

被 pre-round 跳过时，`decision.reasoning` 会带上命中的那条 self 消息 id 与时间（控制台
直发则标注为直发），用来判断到底是谁先回的；消息正文不会写进 reasoning。

CLI 侧两个开关都可以直接改，不需要整份配置 PUT：

```bash
cc-stand subs edit <id> -skip-if-owner-replied false
cc-stand subs edit <id> -skip-pre-round-if-owner-replied false
cc-stand subs edit <id> -skip-pre-round-if-owner-replied inherit  # 恢复继承
```

## 群聊 @成员

群聊里需要真实 @成员时，使用回复的“@发送者”或明确的提醒对象；Agent 可以通过
`reply --at-sender --message-id <message_id>`，或 Action Plan 的 `mention_sender_message_ids`
引用该成员的消息。系统会转换成钉钉的原生提及，引用消息与提醒对象可以是不同的人。
设置提醒对象后，正文直接写「请确认材料」等业务内容，省去用于提醒的手写 `@姓名`，否则对方会看到
两个 @。正文中单独出现的 `@姓名` 会按普通文字发送。

## 消息表情与文字表情

Proxy 可以对当前会话中指定 message ID 添加两类回应，包括历史消息。目标不需要属于当前处理
轮次，也不需要重新在群里触发；控制台明确要求给旧消息贴表情时，可以直接查询后操作。
`cc-stand history <subscription_id>` 会在消息前显示 `[message_id=...]`，使用其中的真实 ID：

```bash
cc-stand react --message-id <message_id> "赞"
cc-stand react-text --message-id <message_id> "这是秘密🤭"
```

只有外部诊断或旧脚本需要显式选择 item：

```bash
cc-stand react --item <item_id> --message-id <message_id> "赞"
cc-stand react-text --item <item_id> --message-id <message_id> "这是秘密🤭"
```

DWS 平台的 `react` 接受钉钉默认 emoji 名称；其他平台使用自己的表情目录。DWS 的 `react-text` 使用文字表情能力，在原消息下展示
短文字 + emoji。文字表情最多使用 9 个 Unicode 字符（包含 emoji）；cc-stand 会对更长输入做
保守截短，并对 DWS 明确返回的限流错误退避重试一次。两者都由 bridge 根据 item 解析会话、消息
和来源 profile，Proxy 不应直接调用 DWS。两者都走同一套触发表情并发保护：写入前对目标消息
加互斥锁，写入成功后记录人工覆盖状态，避免和自动触发表情的添加/撤回互相覆盖。`react-text`
所有正常 Proxy turn 都必须显式传 `--message-id` 选择目标，不会默认作用于第一条或最近一条消息。
Agent 主动表情会先转换成单动作 Action Plan，并按 `send_policy` 审批或执行；不会绕过 bridge 立即
写入。auto/always 实际写入成功后不会立即结束当前 turn，因此 Agent 仍可继续提交后续决策；如果
本轮没有后续动作，成功的 `react` / `react-text` 会作为合法的 reaction-only 回应，Inbox 自动收敛
为“已发送”。`unreact` 只是撤回表情，不能单独完成一轮。系统 trigger reaction 是独立接收回执，
不进入这份计划。

控制台中，只有一条回复动作的待审批结果显示为“回复草稿”；包含待办、表情等多个动作时显示为
“行动方案”。两种情况下都可以编辑尚未开始的回复内容。保存后会生成新的计划版本，因此其他页面
若仍显示旧版本，需要刷新后才能批准；已经开始执行、失败或结果未知的回复不能编辑。

### 回复草稿的 AI 生成依据

Agent 按是否有助于你审核决定是否附带依据，简单确认、寒暄或正文已足以判断时可省略，无需配置开关。
有依据的回复会在客户正文上方显示可折叠的“AI 生成依据”，默认展开。这里是供你审核的判断摘要、
实际材料来源。说明采用自然段落，可配合列表和代码片段，不固定套用“判断依据／来源／未确认”栏目；只有影响判断的缺口才自然说明，不机械追加保留意见。它不是系统认证的结论，也不是 Agent 的隐藏思维链。批准时只发送客户正文。
你手动编辑正文后，原依据保持不变，不需要同步修改或重新生成依据。
已发送回复的依据也保持不变；相同正文的最终提交只结束本轮，不更新原依据。后续新回复携带自己的依据。

Agent 可在同一次提交中通过 `reply --review-basis <说明> --stdin` 附带依据；stdin 仍只包含客户正文。
多行说明或多个回复可用 `act --stdin`，在各条 `type: "reply"` action 中分别填写 `review_basis`。
该字段是可选 Markdown，去除首尾空白后最多 1000 字符（Unicode 码点）；不适用于表情或待办动作。
简单确认和旧草稿没有依据时保持原样，仍可批准，不会额外调用模型补齐。“Agent 对你说”保持原有用途。
依据里的 HTTP(S) 来源需手动点击，图片只显示描述；本机源码链接保留文件名与路径/行号定位文本，不自动读取本机文件或外部图片。

生成依据没有固定开头：“查到了”等仅是表达示例，不要求复用。网页来源支持 Markdown 链接、裸 HTTP(S) 地址，点击在新标签页打开；URL 的查询参数和章节锚点原样保留。

## 外部程序状态通知

`cc-stand subs send <id> --source … --request-id … --stdin --json` 接收可信本机程序的通知。
目标订阅必须启用并允许主动发送，随后按 `send_policy` 审批或投递。没有单独的程序开关和白名单，
`--source` 只标记来源。旧配置中的 `program_notify` 已移除且不再生效。

停用订阅或设为 `allow_extended_send: false` 可以阻止尚未开始投递的通知；已开始的网络发送不能撤回。
重复请求返回原投递结果。任务提交和状态通知用法见[外部任务交接](peer-handoff.md)。

## A2A

本地 A2A 服务通过 `a2a.backend_agent` 显式选择 `agents` 中已注册类型的配置项。
`a2a.targets` 可注册命名目标供 `cc-stand a2a --target <name>` 调用。设置 `auth_token` 时，
本地 agent-card 和 JSON-RPC endpoints 都要求 `Bearer <token>`。不要把 token 写进文档、
Issue 或日志。

⚠️ **未设置 `auth_token` 时，A2A 只在服务只绑回环时才会挂载**：无 token 的 guard 会直接放行，
所以**生效监听地址**不是 `127.0.0.1` / `::1` / `localhost` 时（包括 `0.0.0.0:8420` 与
`:8420` 这两种绑定全部网卡的形式），`/a2a` 与 `/a2a/agent-card.json` **不会挂载**，日志给
`ERROR a2a endpoint not mounted`（同时打印生效地址与配置地址，两者不一致时说明被 `--addr` 覆盖）。
判据取的是进程实际绑定的地址：`cc-stand server --addr` 会覆盖 `runtime.server_addr`，所以只看配置值
会把「配置写回环、实际绑全网卡」这个最危险的组合当成安全。此时要么配 `auth_token`，要么把监听改回
回环。回环下无 token 仍会挂载（本地委派是正常用法），但会记一条 `WARN`：同机任意进程都能驱动一次
agent 轮次，而在 `send_policy: auto` 的订阅上这意味着真实外发。

## 修改与校验

修改配置后优先通过 WebUI 保存，或运行 `cc-stand config` 编辑运行中 server 的配置。
文本修改后运行 `cc-stand doctor`；重复 subscription ID、未知发送策略、无效 source 类型和缺失
A2A target URL 都会被校验拒绝。

### 多页面同时修改配置

Web 控制台保存整份配置时会带上配置版本号（ETag / If-Match）。如果另一个页面或窗口先保存了
配置，本次保存会被服务端拒绝（HTTP 409），页面顶部会出现「配置保存冲突」提示：

- 你当前未保存的草稿会保留，不会被自动刷新覆盖，也不会静默重试。
- 「查看最新配置」：只查看其他页面保存后的内容，不做任何改动。
- 「采用最新配置」：放弃本地草稿，页面刷新为服务端最新内容。
- 「保留草稿并重新保存」：基于最新版本重新提交你的草稿；注意这会覆盖其他页面刚做的修改。

冲突未处理前，新的整份配置保存会被拦截并提示先做选择。独立的 PATCH 接口（如全局设置）
不受该流程影响，行为保持不变。

## Codex 会话传输

Codex 普通 Proxy 和 Execution 统一使用 App Server，每个会话通过 stdio 连接独立进程，
无需配置监听端口，也不再提供 exec 后端选项。已有配置中的 `options.backend` 会被忽略，
包括历史 `backend: exec`；无需手工迁移 YAML。

Execution 可在同一进程中继续下一轮；关闭后通过原 thread ID 恢复，沿用既有空闲回收配置。
Codex、Qoder 等启动时绑定权限环境的 Proxy，在本轮最终结果和恢复 ID 保存后立即关闭进程，
下一轮刷新权限并恢复原会话，不再为了等待下一轮保留空闲进程。中间 checkpoint、工具执行和
等待权限不会触发这一回收。恢复仍受原生历史存在性及配置兼容校验约束。

macOS/Linux 的本地 Codex App Server 与共享 ACP 子进程由独立守护进程监管，cc-stand 被
强制终止后也会清理同组子进程；主动脱离进程组的工具不在此保证内。清理失败会保留诊断记录
并阻止当前 runtime 直接启动替代会话。Windows 保留有界进程树关闭，未提供相同父死亡保证。

显式 `app_server_url` 继续保留；未设置时默认 `stdio://`。App Server 初始化或恢复失败会
报告错误，不自动切回 exec 重试任务。Dream 等 output-only 调用继续走独立的隔离 exec
runner，保留 ephemeral、只读和工具禁用限制；它不属于可选择的普通会话后端。


## 任务运行时间与进程回收

普通 Proxy/Execution 不设置默认最长运行时间。旧 `options.timeout_mins` 会被忽略，
无需为了长任务调大分钟数。已有调用方明确设置的取消或截止时间仍生效。

运行中连续 15 分钟没有有效事件只记录诊断，不中断任务，也不会自动重跑。长工具调用可以
继续等待结果；用户仍可主动停止。任务结束后的空闲 session 回收与此独立，
`runtime.session_idle_retention` 默认 30 分钟，只回收没有活动 turn 的会话；
启动绑定权限的 Proxy 在终态保存后立即释放。

前台和后台 Execution 都登记进程并续租：启动后 30 秒未登记视为启动失联；登记后每 5 秒续租，
bridge 30 秒未收到续租才判定管理链路失联。单次续租请求上限 3 秒，连续 3 次失败时 child
停止当前任务。这些检查不代表模型有进展，也不把长时间运行判为失败。启动握手、控制请求和
关闭仍各有有界等待。Dream/init-memory 等维护操作的独立预算不属于普通任务最长时间设置。
