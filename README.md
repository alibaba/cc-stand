<p align="center">
  <img src="./assets/brand/cc-stand-avatar-light.png" alt="cc-stand avatar" width="180"/>
</p>

<p align="center">
  <img src="./assets/brand/cc-stand-logo-light.png" alt="cc-stand logo" width="760"/>
</p>

[English](./README.en.md) · 中文

# cc-stand

cc-stand 是面向个人工作消息流的多 Agent、多消息平台的个人数字替身工作台。

它围绕你的上下文、表达习惯和授权，理解消息、推进任务并准备回复。你可以在工作台观察处理过程、补充信息、修改草稿、审批发送或接管任务。

当前内置的消息平台是钉钉 DWS，监听你关心的群聊和单聊；Agent 已接入 `antigravity`、`claudecode`、`codex`、`cursor`、`deepseek`、`hermes`、`loopat`、`openclaw`、`opencode`、`pi`、`qoder` 和 `qwenwork`。其他消息平台通过统一的平台契约扩展，飞书等仍需实现并验证对应适配器。

你仍然像平时一样工作：别人给你发消息，你在控制台里看到 cc-stand 正在理解、执行、生成草稿。对外看到的是你的回复，不是一段生硬的机器人输出。

## 文档入口

- [用户与 Agent 文档索引](docs/user-guide/README.md)：入门、架构、配置、部署和故障排查。

浏览器中的 `cc-stand Docs` 由这些 Markdown 文档构建生成；Agent 应直接读取 Markdown，
不要把生成后的 `docs.html` 当作内容源。

## 为什么需要 cc-stand

很多工作从消息开始：

- 同事询问某个事项的进展，需要结合此前的对话和任务记录答复；
- 群里有人贴了一段报错日志；
- 同事单聊问某个接口为什么 500；
- 测试在群里反馈发布后功能异常；
- 产品追问一个 SQL 为什么慢；
- 有人希望你帮忙看 PR、看日志、看发布失败原因。

这些消息本质上都是 Agent 输入。但直接把 IM 接到某个 AI Agent，通常会变成“机器人收到消息，然后机器人返回结果”。这能远程调用 Agent，却不适合真实协作：

- 群里必须添加机器人；
- 回复身份明显是机器人；
- AI Agent 的中间过程要么刷屏，要么完全不可见；
- 用户很难中途纠偏、补上下文、控制是否发送；
- 最终输出往往不像你本人会说的话。

cc-stand 解决的是另一个问题：

```text
如何让 Claude Code、Codex、Qoder CLI 等 AI Agent 接入我的个人工作消息流，
并在不打断协作关系的前提下，
帮我理解消息、执行任务、生成回复。
```

## 架构

Agent 与消息平台通过独立的有类型注册表接入，所有平台共用 bridge 的审批和状态机。
当前内置真实消息平台为 DWS；飞书等需实现并验证适配器后再注册。同一类型可配置多个实例。
参见 [插件设计](docs/platform-plugin-design.md) 和 [接入说明](docs/user-guide/plugins.md)。

![cc-stand architecture](./specs/cc-stand-architecture.png)

当前钉钉 DWS 接入的处理链路：

```text
钉钉群 / 钉钉单聊
        ↓
DWS / CLI 监听个人相关消息
        ↓
Input Proxy：解析消息、补上下文、转换任务
        ↓
AI Agent：分析代码、定位问题、执行工程任务
        ↓
Output Proxy：摘要结果、适配语气、生成回复草稿
        ↓
个人钉钉回复 / 草稿确认 / 自动回复
```

核心边界很明确：

- `platform/dingtalkdws` 只负责通过 DWS 读写钉钉消息；
- `SubscriptionAgentSession` 负责理解消息，决定回复、执行、草稿或忽略；
- `ExecutionSession` 只处理工程任务，不能直接发送钉钉消息；
- `Bridge` 负责状态、审批、发送策略、轮询和 Web 控制台 API；
- 控制台让用户观察中间过程，并在必要时接管。

## 三个核心差异

### 不需要钉钉机器人

cc-stand 通过 DWS / CLI 接入个人相关的钉钉消息流，不要求群里添加机器人，也不要求对方改变交互方式。

这让它更适合单聊、研发群、临时排障群这类真实协作场景。对方不是“召唤一个机器人”，而是照常找你。

| 维度 | 机器人模式 | cc-stand |
| --- | --- | --- |
| 接入方式 | 群机器人 / Bot Webhook | DWS / CLI 监听个人消息流 |
| 对外身份 | 机器人 | 围绕个人身份辅助回复 |
| 使用方式 | 用户显式和机器人对话 | 对方照常给你发消息 |
| 单聊适配 | 受机器人能力限制 | 更适合个人单聊消息处理 |
| 群聊体验 | 容易暴露机器人感 | 更无感地嵌入协作流 |

### 不是 AI 直接回消息，而是辅助你回复

AI Agent 的原始输出通常是技术结论，不一定适合直接发到群里。

例如 AI Agent 可能返回：

```text
NPE 出现在 OrderService.java:138，原因是 request.getTenantId() 为空。建议加参数校验并兼容历史请求。
```

cc-stand 的 Output Proxy 会把它改成更像个人回复的草稿：

```text
我看了下，应该是 tenant_id 缺失导致的空指针。我先补一个参数校验和历史兼容逻辑，顺手加条单测覆盖一下。
```

用户可以选择：

- 只看草稿，不发送；
- 改写后手动发送；
- 审批后由 cc-stand 发送；
- 对低风险订阅启用自动发送。

关键不是“让 AI 替你说话”，而是让 AI 把技术工作和表达工作都先处理到可发送状态。

### 不是黑盒执行，而是可感测、可控制、可引导

简单消息桥接通常只有两种极端：把中间过程全部发到群里，或者 quiet 模式下只等最终结果。前者刷屏，后者黑盒。

cc-stand 把中间过程放进控制台：

- 当前是否正在处理任务；
- 哪条消息触发了任务；
- 当前处于理解、执行、生成草稿还是等待确认；
- 执行结果和回复草稿是什么；
- 是否失败、超时或需要用户补充上下文。

用户可以在过程中干预：

- 暂停或取消任务；
- 要求只分析原因，不改代码；
- 补充“不是这个仓库，是另一个仓库”；
- 要求回复更短、更委婉或不发到群里；
- 把自动发送改成审批发送。

cc-stand 不试图把人完全拿掉。它把人放在监督和决策的位置。

## Proxy 层做什么

### Input Proxy：从消息到任务

Input Proxy 把钉钉消息转换成 AI Agent 能执行的任务。它会处理：

- 消息来源和会话类型；
- 发送人、群聊、单聊上下文；
- 订阅规则和项目绑定；
- 历史消息、附件、日志、代码片段；
- 执行边界和发送策略。

同事发：

```text
这个接口一直 500，帮我看下。
```

Input Proxy 可以转换成：

```text
请基于当前订阅绑定的项目，分析接口 500 的原因。优先检查最近发布变更、异常日志、接口入参校验和下游依赖异常。先返回结论草稿，不要直接对外发送。
```

### Output Proxy：从结果到个人回复

Output Proxy 把 AI Agent 的结果变成可以被人接受的回复。它关心的不是“格式化 Markdown”，而是：

- 摘要技术结论；
- 改写成个人语气；
- 区分群聊和单聊表达；
- 过滤不适合外发的细节；
- 决定草稿、审批或自动发送；
- 保留必要的风险提示。

这也是 cc-stand 和普通机器人最不一样的地方：机器人把结果发出去，cc-stand 先把结果变成你的回复。

## 控制台

Web 控制台是 cc-stand 的操作面板。它负责把 Agent 的黑盒过程摊开：

- **状态面板**：daemon、DWS 登录态、订阅状态、运行时状态；
- **消息队列**：待审批、执行中、失败、已发送；
- **执行观察**：查看 AI Agent 的任务阶段、事件流和结果；
- **回复控制**：审批、编辑、发送、忽略；
- **订阅配置**：为不同群聊和单聊设置规则、发送策略和回复风格。

控制台不是钉钉聊天客户端。它是你管理 cc-stand 的地方。

## 终端 TUI（cc-stand tui）

除了 Web 控制台，cc-stand 还内置一个**全屏终端 TUI**：纯键盘操作、能在 SSH 里直接用，
能力与 Web 控制台对齐（收件箱 / 运行时 / 设置）。适合无图形界面或远程服务器场景。

前提：本机已有一个运行中的 cc-stand server（`cc-stand server` 或 launchd 部署）。
TUI 只是它的客户端，默认连接本地 `http://127.0.0.1:8420`：

```bash
cc-stand tui                              # 自动探测本地 server
cc-stand tui --url http://127.0.0.1:8420  # 显式指定 server 地址
```

三个标签页（`Tab` / `Shift+Tab` 切换）：

- **Inbox（收件箱）**：三栏——左「订阅」、中「会话 + 待处理」、右「订阅配置 / 消息详情」；
- **Runtime（运行时）**：执行会话列表 + 实时 agent 事件流；
- **Settings（设置）**：daemon、DWS 状态、订阅启用/停用、轮询 / 登录等操作。

常用按键：

| 键 | 作用 |
| --- | --- |
| `Tab` / `Shift+Tab` | 切换标签页 |
| `←/→`（或 `h/l`） | 在三栏间移动焦点 |
| `↑/↓` | 左栏选订阅 · 中栏选消息 · 右栏滚动 |
| `1`–`9` | 左栏跳订阅 · 中/右栏选第 N 个待处理项 |
| `[` `]` / `空格` | 切换待处理项 · `Enter` 打开到右栏 |
| `c` | 打开输入框发消息 · `Tab` 切「我亲发 / 代理处理」 |
| `a` `e` `r` `x` `p` | 右栏选中项：批准发送 / 改草稿 / 加指令 / 忽略 / 重跑 |
| `e` / `Esc`（左栏或配置视图） | 编辑当前订阅 / 返回配置视图 |
| `y` | 复制选中的消息或草稿到剪贴板（OSC52，穿透 SSH + tmux） |
| `Ctrl+O` | 开关鼠标捕获（关 = 终端拖选复制 · 开 = 滚轮滚动） |
| `/` | 命令面板（模糊搜索全部操作） |
| `R` / `q` | 刷新 / 退出 |

> 复制说明：TUI 默认**不捕获鼠标**，可直接拖选 + `Cmd/Ctrl+C`；想用滚轮滚动按 `Ctrl+O` 切换。
> `y` 走 OSC52 把内容写进你本地终端剪贴板（在 tmux 里需 `set -g allow-passthrough on`）。

## 快速开始

普通使用：

```bash
npx --registry=https://registry.anpm.alibaba-inc.com @ali/cc-stand
```

如果本机已经全局配置 Ali NPM registry，也可以直接运行 `npx @ali/cc-stand`。
这会下载/复用当前平台的 cc-stand 二进制，按需引导 DWS CLI，然后启动本地 WebUI 和内置
daemon。Claude Code 等本机 AI Agent 由 cc-stand 在运行任务时调用已有 CLI，不会在
npx 启动时自动安装；登录授权仍由用户在终端或 WebUI 设置页完成，其他本机 AI Agent 可在设置里切换。

开发模式：

```bash
go run ./cmd/cc-stand init-config
go run ./cmd/cc-stand doctor
go run ./cmd/cc-stand
```

构建本地二进制：

```bash
go build -o cc-stand ./cmd/cc-stand
./cc-stand
```

高级/后台场景仍可显式启动 server：

```bash
cc-stand server
```

默认配置路径：

```text
~/.cc-stand/config.yaml
```

如果设置了 `CC_STAND_CONFIG`，优先使用该路径；如果设置了
`CC_STAND_DATA_DIR`，默认配置路径为 `${CC_STAND_DATA_DIR}/config.yaml`。
只有在无法解析用户 home 目录时才回退到 `/tmp/cc-stand/config.yaml`。

生产运行建议使用：

```bash
CC_STAND_CONFIG=/path/to/config.yaml
CC_STAND_DATA_DIR=/path/to/data
CC_STAND_WEB_DIST=/path/to/web-dist
```

`CC_STAND_WEB_DIST` 是高级外部资源覆盖。使用它时，页面内自动更新会保持关闭，避免只更新二进制
却遗留旧前端；请由同一个安装流程同步替换两者。`CC_STAND_RUNTIME_OWNER` 由 launchd/Desktop
启动器声明，不是用户侧的更新开关。

常驻部署（macOS / launchd，开机自启 + 崩溃自动重拉 + 自动轮询）：

```bash
make start                           # 构建并安装/启动
make status                          # 查看状态
make restart                         # 部署新版本后重建并重启
make logs                            # 跟随日志
```

详见 [`docs/launchd.md`](docs/launchd.md)。

桌面 App（macOS / Windows，Tauri + 内置 `cc-stand` sidecar）：

```bash
make desktop-dev                    # 开发模式：准备 sidecar/web-dist 并启动 Tauri
make desktop-package-mac            # 当前 macOS 架构 DMG
make desktop-package-mac-arm64      # macOS arm64 DMG
make desktop-package-mac-x64        # macOS x64 DMG
make desktop-package-mac-universal  # macOS universal DMG
make desktop-package-win-x64        # Windows x64 NSIS/MSI，必须在 Windows host 执行
```

桌面打包会先执行 `desktop-prepare`，把 Go sidecar 和 `web/dist` 放入 Tauri resources。产物统一归档到 `dist/desktop/<version>/`，包含安装包、`latest.json` 草稿和 `checksums.txt`。macOS host 只能产 DMG；NSIS/MSI 需要在 Windows host 或 Windows CI runner 上执行。

桌面 App 自行管理后台 sidecar；`make start` / launchd 仍保留给开发、调试和无桌面壳后台部署。详见 [`docs/desktop-app.md`](docs/desktop-app.md)。

版本号以 `Makefile` 里的 `VERSION` 为权威源。发布前用脚本同步其他包元数据，并跑一致性检查：

```bash
scripts/sync-version.sh v1.4.0-beta.3
make check-version
```

`sync-version.sh` 会让 Go/release 版本保留 `v` 前缀，同时把 Tauri、Cargo、Web 和 npm package 元数据同步为无 `v` 的 semver。

完整打 tag、构建 release 和发布桌面更新清单的流程见 [`docs/release-versioning.md`](docs/release-versioning.md)。

## 配置示例

```yaml
# 全局规则不会复制进订阅；运行时按“全局在前、订阅在后”append。
global_execution_rules: |
  修改代码前先运行相关测试，完成后给出验证结果。
global_reply_rules: |
  回复保持简洁，明确说明结论和下一步。

runtime:
  data_dir: ~/.cc-stand
  listen_interval: 1s
  server_addr: ":8420"

agents:
  subscription_proxy:
    type: claudecode
    work_dir: /path/to/project
    permission_mode: bypassPermissions
    system_prompt: |
      你是 cc-stand 的订阅代理，负责理解消息、转换任务、润色回复。
  execution:
    type: claudecode
    work_dir: /path/to/workspace
    permission_mode: bypassPermissions
    system_prompt: |
      你是 cc-stand 的执行代理。你不能发送钉钉消息，只能返回执行结果。

platforms:
  dingtalkdws:
    type: dingtalkdws
    options:
      dws_bin: /Users/test/.local/bin/dws
      # 默认自动读取 `dws profile list`；也可补充额外 selector。
      discover_profiles: true
      profiles:
        - corp-secondary

subscriptions:
  - id: zhangsan_dm
    name: 张三单聊
    platform: dingtalkdws
    source:
      type: user
      target: "223367"
      target_open_id: "DU..."
    send_policy: approval
    # 默认 true；设为 false 可关闭定时/主动轮次外发和群聊指定 @成员。
    allow_extended_send: false
    # required=工程任务始终委派；auto=Proxy 自主决定；disabled=仅 Proxy。
    execution_policy: auto
    # 仅当前订阅参与 nightly dream；runtime.dream_enabled 只是调度总开关。
    dream_enabled: false
    execution_rules: |
      涉及生产变更时必须先向我确认。
    reply_rules: |
      按我的表达习惯生成回复。涉及风险结论时先进入草稿，不要自动发送。
```

最终执行规则为“全局执行规则 + 当前订阅 `execution_rules`”，最终回复规则为“全局回复规则
+ 当前订阅 `reply_rules`”。每个来源保留独立段落，订阅规则更具体，冲突时优先。全局设置
保存后对后续新回合动态生效；Web 控制台的订阅右栏可展开查看并复制该订阅最终生效的两类
规则 Prompt。详细设计见 [`docs/global-rules-design.md`](docs/global-rules-design.md)。

本机 proxy session 在 PID 可见后记录 PID 与精确创建身份；回收前核对身份，旧整数 PID
记录不会直接用于杀活进程。Codex、Qoder 等启动绑定权限的 Proxy 在每轮最终结果保存后
释放进程，下轮恢复同一逻辑会话。macOS/Linux 的本地 Codex App Server 和共享 ACP 还通过
独立 guardian 处理 cc-stand 被强制终止后的同组清理。范围与限制见
[Agent 进程所有权设计](docs/agent-process-ownership-design.md)。

`cmd/cc-stand` 当前注册的 agent 类型包括 `antigravity`、`claudecode`、`codex`、`cursor`、`deepseek`、`hermes`、`loopat`、`openclaw`、`opencode`、`pi`、`qoder` 和 `qwenwork`。
Antigravity 通过官方 `agy acp` 接入，登录、工具权限和会话恢复见[配置指南](docs/user-guide/configuration.md#antigravity)。
DeepSeek Harness 使用官方 `dsh --profile acp`；原生凭据、完整 ACP 模型 ID 和 preview 验证限制见[配置指南](docs/user-guide/configuration.md#deepseek-harness)。
`subscription_proxy` 需要在收到消息的当轮直接调用内部动作，不应使用会触发 Plan Mode 的权限模式。
默认 `claudecode` agent 使用 `bypassPermissions` 放行本地工具权限；钉钉消息是否发送仍由订阅的
`send_policy` 控制。
运行中的 server 可以用一条命令同时切换默认 proxy 和 execution agent：

```bash
cc-stand agent set-default qoder
cc-stand agent set-default codex
cc-stand agent set-default opencode
cc-stand agent set-default claudecode
```

命令只更新顶层 `subscription_proxy` 和 `execution` 模板的 `type`，保留已有模型、工作目录和
权限配置；订阅级显式 `proxy_agent` / `execution_agent` 覆盖不受影响。千问办公配置与
共享认证见[使用指南](docs/user-guide/qwenwork.md)。其他 Agent 切换前应确保 server
进程的 `PATH` 能找到对应 CLI，例如 qoder 使用 `qodercli`，opencode 使用 `opencode`。
`send_policy` 有三档：`approval` 始终生成待审批草稿；`auto` 下 `reply` 直接发送、
`reply --draft` 等待审批；`always` 下 `reply` 和 `reply --draft` 都直接发送。
`allow_extended_send` 默认开启；目标订阅的主动轮次（包括定时任务和
`subs proactive`）可以对外 `reply`，群聊回复也可以指定一个或多个成员 `@`。
显式设为 `false` 可关闭这些扩展能力。它只决定能力是否可用，具体是生成草稿还是直接发送仍由
`send_policy` 决定；默认 `send_policy=approval`，不会因为扩展发送默认开启而直接外发。
`execution_policy` 有三档：`required` 用提示词要求工程任务始终委派给 Execution Session；
`auto` 允许 Proxy 自主选择直接处理或按需委派；`disabled` 禁用 `execute`，所有任务由
Proxy 直接完成。历史配置缺少该字段时按 `required` 兼容，新建订阅默认 `auto`。
所有正常单聊和群聊都使用统一 Turn Context：Proxy 不接触内部 item/revision，普通 reply 发往当前
订阅，只有 quote、reaction、@消息发送者和 message-sender todo 使用稳定 message ID。bridge 在内部
完成 pending adoption、revision CAS、Action Plan 幂等与发送策略裁决。旧回复计划配置和协议不再
解码或迁移。详细设计见
[`docs/response-plan-design.md`](docs/response-plan-design.md)。
默认发送会使用 DWS `chat message send` 的 AI 角标，也就是个人身份消息带“通过 AI 发送”标识。
全局 `runtime.reply_disclaimer` 和订阅级 `reply_disclaimer` 现在控制这个标识；设为 `false`
时发送会附加 `--ai-tag=false`。`reply_disclaimer_text` 默认追加
`来自 [cc-stand](https://cc-stand.io.alibaba-inc.com/)`；显式设为空字符串时只保留钉钉 AI 角标。
当前默认 proxy 流程通过 `cc-stand reply` / `cc-stand react` / `cc-stand react-text` /
`cc-stand execute` / `cc-stand ignore` 等 CLI 命令行动。`react` 添加钉钉默认 emoji，
`react-text` 在原消息下添加最多 9 个 Unicode 字符（含 emoji）的“表情评论”；两者都不是最终
动作，之后仍需 `ignore` 或提交其他终态。文档或日志中出现的 JSON，通常是 CLI/API 返回状态或历史兼容协议，
不是要求用户在配置里写“输出决策 JSON”的 prompt。
订阅默认代理模式是 `translate_private`。需要调试或高级覆盖时，用
`cc-stand subs set-mode <subscription_id> <transparent|translate_with_source|translate_private>`。
如果要把某个 agent 切到 Codex，可以把对应 `type` 改成 `codex`，并确保运行
`cc-stand server` / launchd 服务的 `PATH` 能找到 `codex` CLI：

```yaml
agents:
  subscription_proxy:
    type: codex
    work_dir: /path/to/project
    permission_mode: suggest
    model: gpt-5.5
  execution:
    type: codex
    work_dir: /path/to/workspace
    permission_mode: auto-edit
```

Codex adapter 会把 `model: default` 归一为 `gpt-5.5`，避免 ChatGPT 账号模式下
Codex CLI 拒绝 `default` 模型名。

Web 控制台的订阅高级配置也可以直接选择已注册 agent 类型（例如 `codex`）。当
`proxy_agent` / `execution_agent` 的值不是顶层 `agents` 配置名、但正好是已注册
agent 类型时，cc-stand 会使用对应角色的默认配置作为模板，并把 `type` 覆盖为该值。
订阅级 `proxy.model` / `execution.model` 可以单独覆盖当前订阅的模型：

```yaml
subscriptions:
  - id: zhangsan_dm
    proxy_agent: codex
    execution_agent: codex
    proxy:
      model: gpt-5.5
    execution:
      model: gpt-5.5
      work_dir: /path/to/project
```

Codex 运行细节见 [`docs/codex-agent.md`](docs/codex-agent.md)。

如果要把某个 agent 切到 OpenCode，把对应 `type` 改成 `opencode`，并确保运行
`cc-stand server` / launchd 服务的 `PATH` 能找到 `opencode` CLI：

```yaml
agents:
  subscription_proxy:
    type: opencode
    work_dir: /path/to/project
    permission_mode: yolo
    model: anthropic/claude-sonnet-4-5
  execution:
    type: opencode
    work_dir: /path/to/workspace
    permission_mode: yolo
```

OpenCode 的 `permission_mode` 只有 `default` 和 `yolo` 两档；`auto` / `bypassPermissions`
会被 adapter 归一为 `yolo`。

默认订阅会通过 DWS 的未读会话能力发现尚未订阅的钉钉会话。默认开启私聊和群 @ 我，
首次命中自动创建订阅并进入处理，但发送策略仍是 `approval`：

```yaml
runtime:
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
```

私聊默认订阅会处理他人私聊消息。群聊默认订阅只在未读会话的最新消息文本包含
`@你的真名` 时创建，自动创建的群订阅会写入 `trigger_keywords: ["{me}"]`。

`reply_rules` 只在默认订阅自动创建时复制到新订阅的回复规则；之后修改只影响新创建的订阅，
已有订阅、手动创建、复制订阅和群快捷命令 `create` 都不套用。所有订阅都生效的规则用
`global_reply_rules`。

`first_match: create_passive` 表示只创建订阅并同步展示消息，写入 `trigger_scope: none`，
不触发 Agent。自动创建会初始化订阅 state 目录、`memory/` / `archive/` 目录、基础
`AGENTS.md` 以及 `style.md` / `profile.md` / `memory.md`；不会自动执行完整
`init-memory`，也不会默认开启 dream。旧 `auto_subscribe_*` 配置会在加载时迁移为
`default_subscriptions`，保存时不再输出旧字段。

cc-stand 还会在数据目录根部初始化一份全局 `self.md`（默认是
`~/.cc-stand/self.md`）。它保存用户本人对所有订阅共享的稳定规则与要求；每个订阅的
Proxy 都会优先读取，并可在用户本人明确提出或信息已验证时更新。已有文件不会被默认模板覆盖。

外部程序（例如 task-intake）可用
`cc-stand subs send <id> --source <名称> --request-id <唯一标识> --stdin --json`
向订阅发送状态消息。通知沿用订阅的启用状态、`allow_extended_send` 和 `send_policy`，
没有单独的程序开关或调用方白名单。正文直接进入审批/发送流程，不经过 Agent。
不带这些参数的 `cc-stand subs send <id> <text...>` 仍是本人手动直发。
任务提交由 Proxy 直接调用 task-intake CLI，配置与迁移见[外部任务交接](docs/user-guide/peer-handoff.md)。

## Web 控制台构建

```bash
cd web
npm install
npm run build
```

独立安装默认使用二进制内嵌 Web。`CC_STAND_WEB_DIST` 指定的自定义目录仍会被使用，但不会获得
页面内更新权限；`make start` 和 Desktop 管理的目录只有 version/commit marker 与二进制一致时才
挂载，否则自动回退到内嵌页面。详见
[`docs/runtime-distribution-update-design.md`](docs/runtime-distribution-update-design.md)。

## 品牌资源

- 深色头像：`assets/brand/cc-stand-avatar.png`
- 浅色头像：`assets/brand/cc-stand-avatar-light.png`
- 深色 Logo：`assets/brand/cc-stand-logo.png`
- 浅色 Logo：`assets/brand/cc-stand-logo-light.png`
- 控制台 Banner：`assets/brand/cc-stand-console.txt`

## 验证

```bash
make test-boundary-ci
make test-unit-ci
make test-integration-ci
cd web && npm run build
```

## License

cc-stand is licensed under the Apache License 2.0 (`Apache-2.0`).
See [`LICENSE`](LICENSE).

Third-party code lineage and retained license notices are documented in
[`THIRD_PARTY_NOTICES.md`](THIRD_PARTY_NOTICES.md).

Upstream synchronization notes are kept in [`UPSTREAM.md`](UPSTREAM.md).
