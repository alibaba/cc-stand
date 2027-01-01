# cc-stand 开发指南

## 项目范围

cc-stand 是面向个人工作消息流的多 Agent、多消息平台的个人数字替身工作台。

Agent 和消息平台通过编译期插件扩展。当前内置钉钉 DWS，监听选定的群聊和单聊，
把相关消息转换成 agent 任务，再把执行结果改写成
像用户本人会发送的回复草稿，并且只按配置的发送策略发送。

仓库的发布与运行面只保留 cc-stand。部分基础类型和 Agent adapter 有上游代码血缘，
来源与许可证见 `THIRD_PARTY_NOTICES.md`；血缘不代表旧产品入口仍受支持。

- 主入口：`cmd/cc-stand`
- 运行时配置：`dingconfig/` YAML 配置，不使用 legacy TOML 配置
- 运行时编排：`bridge/`
- 钉钉个人消息适配器：`platform/dingtalkdws/`
- Web 控制台：`web/`
- 桌面 App：`desktop/`
- macOS 后台部署：`deploy/install-launchd.sh`

多平台扩展遵守 `docs/platform-plugin-design.md`，复用同一 bridge 状态机。
不要恢复旧产品入口、legacy TOML 配置或第二套消息发送编排。需要移植上游修复时，
只移植 cc-stand 实际依赖的最小改动，并保持当前 owner 边界。

## Agent 用户文档入口

处理安装、使用、配置、部署或故障排查任务时，先从
`docs/user-guide/README.md` 选择并读取相关章节。

这些仓库内的 Markdown 是面向用户与 Agent 的权威内容源。`docs.html` 是由它们生成的展示层，
不要反向从生成页面维护内容。

按任务需要读取相关文档，不要默认把整套用户指南加载进上下文。改变用户可见行为、配置方式、
部署步骤时，应在同一变更中更新对应 Markdown。

## 架构

```text
钉钉群 / 单聊
        |
        v
platform/dingtalkdws       DWS CLI，不需要 bot
        |
        v
bridge.Engine              轮询、状态、审批、发送策略
        |
        +--> subscription proxy agent
        |       理解消息，决定 ignore/draft/execute
        |
        +--> execution agent
        |       处理代码和工程任务；不能发送钉钉消息
        |
        +--> output/reply flow
                改写为个人回复草稿或经批准发送

cmd/cc-stand server        API server + embedded/static web console
web/                       React control plane
desktop/                   Tauri shell with cc-stand sidecar
deploy/install-launchd.sh  macOS user LaunchAgent deployment
```

当前编译后的 `cmd/cc-stand` 入口只导入它直接使用的 agent：`antigravity`、`claudecode`、`codex`、`cursor`、
`deepseek`、`hermes`、`kimi`、`openclaw`、`opencode`、`pi`、`qoder`、`qoderclicn`、`qwen`、`qwenwork` 和 `traecli`。不要把 cc-stand 描述成全 agent / 全平台桥，除非这个产品决策已经明确，
并且已在 `cmd/cc-stand` 实现。

新增 agent 或为现有 agent 新增主传输前，必须先按 `docs/agent-adapter-integration.md`
评估稳定 ACP endpoint。ACP 能满足 cc-stand 的 cwd、prompt、session、事件、取消、权限和生命周期
契约时，生产主路径优先使用 ACP；选择原生协议时必须在设计和 CR 中记录能力缺口、验证证据与
重新评估条件。不要为统一形式提前恢复通用 ACP gateway；ACP 侧复用 `agent/acpsession`（及声明式 `acpsession.Descriptor`），非 ACP 单轮流式 CLI 复用 `internal/oneshotcli`，CLI 路径解析复用 `internal/cliresolve`。

## 设计文档纪律

涉及内核层、状态机层、持久化、daemon 编排、消息投递、审批/发送策略、cursor、
并发或恢复机制的改动，必须先阅读 `docs/` 中相关设计文档，再阅读或修改实现。
如果没有相关设计文档，应在实现前或实现同时创建。

改这些区域时，必须在同一变更里更新对应设计文档。文档要记录背景、不变量、状态归属、
失败模式和取舍，而不是只复述代码做了什么。

修改相关代码前优先参考这些文档：

- `docs/architecture-heavy-daemon.md`：daemon/server 权责、单写者状态、健康检查、恢复、
  未来事件日志方向。
- `docs/event-pipeline-design.md`：事件收件箱、派发器与处理键——外部触发怎样变成轮次、
  轮次按什么排队、Stand 对话的范围、叠加 CC 的通道、Proxy 会话绑定值、管理操作的检查点、
  启动重放与失败模式。新增事件源或开轮次的入口前先读它。
- `docs/plugin-heartbeat-design.md`：统一调度框架与事件源契约（#93，框架已实现、尚未接入来源）——调度内核、
  `TriggerSource` 接口、CC 与调度的衔接、失败降频、单次命中上限，以及定时 CC 和消息平台的接入位置。
- `docs/poll-cursor-design.md`：`PollOnce`、`poll_cursor`、`sync_cursor`、滑动窗口、
  消息摄取可靠性。
- `docs/trigger-matcher-design.md`：订阅结构化触发条件 `trigger_match`——组与条件的
  schema、与 `trigger_keywords` 的 AND 叠加、`{me}` 与 DWS 权威 @ 信号的见证边界、
  失败方向（fail-closed）、成本上界与取舍。
- `docs/owner-reply-skip-design.md`：单聊 owner-reply 两道闸（发送时 / pre-round）的
  独立开关、命中证据、同账号多实例语义边界与 fail-open 规则。
- `docs/execution-dispatch-context-design.md`：execution 子进程的派发上下文契约
  （`CC_STAND_EXEC_SUBSCRIPTION_ID` / `_SOURCE_TYPE` / `_SENDER_REF`）、发送人句柄的
  稳定性/作用域/fail-closed 规则，以及 `origin_item_id` 轮次互链。
- `docs/send-policy-design.md`：`send_policy` 三档语义、`reply --draft` 裁决、
  bridge 发送不变量和失败模式。
- `docs/action-plan-todo-design.md`：回复、主动表情和 DWS 待办的统一 Action Plan、状态归属、
  幂等与 unknown 恢复、整组审批及 L1/L2/L3 验证边界。
- `docs/response-plan-design.md`：统一 Turn Decision、message ID 目标解析、revision CAS、
  action 投递状态和恢复边界。
- `docs/bug-outbound-echo-reprocess.md`：出站回显过滤和钉钉自发消息处理（含 ID 级回显证据
  与平台改写出站正文的实测边界）。
- `docs/bug-self-subscription-duplicate-id.md`：自订阅持久化写出重复 subscription id
  （v2.6.5）——保 ID 窄增量使派生 source 与存储 ID 长期不一致、discovery 不可用时
  `selfProfile` 为空漏认亲、写盘侧不查重三因叠加；两档认亲 + 追加前 ID 占位闸 +
  `dingconfig.Save` 写侧重复 ID 硬闸的不变量、失败模式与取舍。
- `docs/duplicate-outbound-gate-design.md`：同轮重复外发闸门（R2）——同源判据（origin 链为主、
  会话+锚点+窗口兜底）、提交/审批/投递三道闸、机器可读拦截原因（与 R8 同 Story）、
  失败模式与分期；**P1（G3 投递前闸）已实现**，P2/P3/P4 待做。
- `docs/session-context-cap.md`：proxy/execution session 撞 context window 时的自动
  rotate 策略、`agentruntime.SessionRotatable` opt-in 契约、70% pre-gate 与阈值上下限、
  agent 建议与 harness 兜底的分层、状态转移与失败模式。
- `docs/stateless-agent-turn-context.md`：`agentruntime.StatelessTurnSession` opt-in 契约、
  无状态 agent 每轮重建 session bootstrap 的行为（Hermes one-shot 已退役）、prompt 预算代价
  与失败模式。
- `docs/rich-media-memory-design.md`：dream/nightly review 与 proxy 按需读取钉钉文档、
  AI 听记等富媒体正文的引用模型、缓存、DWS resolver、预算和失败降级。
- `docs/init-memory-resume-design.md`：init-memory 历史回填的单轮超时、有界重试、
  分段落盘、断点游标与 completed/partial 状态语义。
- `docs/bounded-close-leak-registry.md`：OpenCode Close 有界化分级、放弃
  进程的 leak registry（内存+持久化）、doctor 与 /api/status 可见性。
- `docs/inbox-terminal-eviction-design.md`：终态 inbox 条目的内存逐出、SQLite 归档
  回读/复水、full-state 保存不删归档行的不变量与失败模式（issue #688576）。
- `docs/inbox-residency-design.md`：inbox 最小常驻——启动加载收窄、摘要/归档分层、
  消息 ID 可查范围不变量（round_message_ids）、语义索引与分层落地边界
  （issue #688576）。
- `docs/profile-repair-engine-design.md`：D1 profile 绑定修复引擎——空 profile
  订阅显式化、证据判定与 fail-closed、窄增量落盘不变量、触发器收编与
  /api/dws/fix 入口语义（issue #692955）。
- `docs/unified-subscription-repair-design.md`：统一订阅问题修复——右上角一键
  修复一轮收敛，跨组织隔离批量授权（只读、账号级全量、固定 24h）、
  「已提交 ≠ 生效」语义与结构化汇总（v2.5.3）。
- `docs/stock-blank-subscription-migration-design.md`：存量空白单聊订阅固化——
  7/15「空 profile=主组织」兼容决策收尾，摄取证据优先的预填清单 +
  一键确认、未确认不落盘与保 ID 窄增量改绑（v2.5.3）。
- `docs/require-org-on-subscribe-design.md`：新建单聊订阅显式组织门禁——
  空 profile 物化主组织、无法确认时 400、存量订阅零扰动、
  候选列表组织标签与多组织并排展示。
- `docs/handoff-stable-key-design.md`：`handoff-id --stable-key` 的键空间、正文指纹冲突时 fail-closed、与旧记录的兼容。
- `docs/subscription-rule-template-design.md`：`subs export/import` 规则面模板——只搬规则不搬
  路由身份与发送权限、`{{name}}` 参数 fail-closed（示例值永不自动代入）、整体替换与零写入拒绝路径。
- `docs/default-subscription-reply-rules-design.md`：默认订阅（私聊 / 群 @ 我）的 `reply_rules`——
  创建时按提交时 live 配置快照写入、存量订阅不回写、手动创建/fork/群快捷命令 `create` 排除，
  以及 Web 回执校验防旧 server 静默丢字段。
- `docs/peer-handoff-epic.md`：cc-stand 与 task-intake 的双向 CLI 交接。Proxy 直接提交任务，
  不经 Execution 中转；task-intake 调 cc-stand 发送状态消息，沿用订阅审批和发送策略。
  稳定请求 ID 与通知去重继续复用，不另加程序通知开关和白名单。用户用法及迁移在
  `docs/user-guide/peer-handoff.md`；真实模型与两端真实联调尚未完成，不宣称已经接通。
- `docs/agent-interaction-verification.md`：系统提示词、上下文、工具协议、消息路由、
  会话并发和模型决策副作用变更的分级验证规范。
- `docs/platform-plugin-design.md`：插件注册、能力、身份命名空间、热更新与验证。
- `docs/plugin-system-design.md`：4.0 用户级插件体系（#35）——安装目录与持久化隔离、`plugin.yaml` 与 `RECIPE.md` 格式、授权与扩权拦截、页面/触发器/动作接入 CC、编译进程序的插件契约（`plugins/`），以及基于 GitHub Topic 的 Gallery 发现与 Star 排序机制。
- `docs/knowledge-base-design.md`：4.0 知识库设计（#36/#37/#38/#41）——Workspace 的 Git 数据放在 `<data_dir>/knowledge.git`（不放进 `workspace/`，免得影响 Agent 读规则和记忆），承载版本历史、文本搜索、修改建议与 `merge-tree` 预合并，SQLite 记录资料引用、实际查阅版本与修改建议状态；Stand 按 Agentic Search 自主查阅（先提交再从提交读取）并在草稿展示工具查阅记录，修改存为 `refs/cc-stand/proposals/` 下的提交、经本人确认后写入（含手动从改稿触发），单篇文档变化以独立 owner 接入 #93/#97 调度内核（文件级有效修订 SHA + `Wake`）并沿用 #82 独立通道；权限归口 #74，调优另开 Issue 走可插拔插件。
- `docs/agent-runtime-decoupling.md`：运行时抽取与模块迁移。
- `docs/shared-acp-design.md`：四个 ACP adapter 的共享边界、OpenClaw Gateway 所有权、订阅 context file 与恢复验证。
- `docs/agent-adapter-integration.md`：当前十五个 Agent 的 transport/session 能力清单、
  新 Agent 的 ACP-first 选择规则、原生协议例外与验收清单。
- `docs/desktop-app.md` 与 `docs/launchd.md`：桌面 sidecar 和 macOS 后台部署行为。

## 包边界

- `cmd/cc-stand/` 只负责 CLI 命令、flags、构建信息和进程启动。业务逻辑放在
  `bridge/`、`dingconfig/` 或相关 adapter。
- `dingconfig/` 负责 `~/.cc-stand/config.yaml`、默认值、校验、环境变量覆盖和 YAML
  schema 兼容。
- `bridge/` 负责订阅轮询、消息状态、proxy/execution sessions、审批、通知、A2A、
  以及 Web 控制台 HTTP API。
- `platform/dingtalkdws/` 负责所有 DWS 交互。它可以 shell out 到配置的 `dws` 二进制，
  但不得读取、复制、记录或迁移 DWS token。
- `web/` 负责 React 控制台。前端应调用 cc-stand API，不要复制后端状态流转逻辑。
- `desktop/` 负责 Tauri shell、sidecar 生命周期、托盘、诊断和平台 data-dir 行为。
  它不得直接编辑业务配置字段。
- `deploy/` 负责服务部署脚本。脚本要幂等，并明确说明 OS 支持范围。
- `agent/runtime/` 提供最小 Agent 契约；`platform/` 提供消息平台契约与注册表。
- `agent/*` 与 `platform/*` 独立于产品编排，派生实现保留 notice。它们不得 import
  `bridge/`、`dingconfig/` 或 `cmd/cc-stand`。
- `internal/trigger/` 提供跨来源中性的触发器契约（`Source`/`Watch`/`Hit`/`Error`），供 `bridge/`（含知识库文档触发）与 `plugins/runtime/` 平级复用。
- `plugins/` 放编译进程序的插件：`plugins/runtime/` 是契约和注册表（仅依赖 `platform` 和 `internal/trigger`），其余每个目录是一个插件（`calendar`、`todos`、`workspace`），自带清单、触发器、动作和页面查询。插件只能 import `platform` 和 `plugins/runtime`；`bridge/` 只能由 `plugins*.go` import `plugins/runtime`，不认识具体插件。授权、CC 边界、发送策略和调度留在 `bridge/`。

cc-stand 专属代码的依赖方向：

```text
cmd/cc-stand    -> dingconfig, bridge, selected agent/platform packages, plugins/*
bridge          -> dingconfig, agent/runtime, internal/trigger, plugins/runtime, platform capabilities
plugins/runtime -> internal/trigger, platform capabilities
plugins/*       -> plugins/runtime, platform capabilities
web             -> bridge HTTP API contract
desktop         -> local cc-stand server process + web URL
```

## 运行命令

`cc-stand` 命令定义在 `cmd/cc-stand/main.go`。

面向用户的命令：

```bash
cc-stand init-config
cc-stand doctor
cc-stand server
cc-stand daemon
cc-stand poll-once
```

供 agent 或控制台使用的 proxy/internal 命令：

```bash
cc-stand reply
cc-stand execute
cc-stand ignore
cc-stand history
cc-stand notify
cc-stand a2a
cc-stand init-memory
cc-stand dream
```

新增命令前先明确归属：CLI-only wiring 属于 `cmd/cc-stand`，可复用行为属于
`bridge/` 或 `dingconfig/`。

## 配置

cc-stand 使用 YAML 配置。默认路径解析顺序：

- 设置 `CC_STAND_CONFIG` 时使用该路径
- 否则设置 `CC_STAND_DATA_DIR` 时使用 `${CC_STAND_DATA_DIR}/config.yaml`
- 否则使用 `~/.cc-stand/config.yaml`
- 只有无法解析 home 目录时才回退到 `/tmp/cc-stand/config.yaml`

重要运行时环境变量：

- `CC_STAND_CONFIG`：配置文件路径
- `CC_STAND_DATA_DIR`：state、memory、messages、logs 和默认配置目录
- `CC_STAND_WEB_DIST`：`cc-stand server` 使用的静态 Web 资源目录
- `CC_STAND_ADDR`：launchd 部署监听地址覆盖；同时作为客户端命令拨号地址覆盖，优先于 config 的 `server_addr`（见 `docs/launchd.md`）
- `CC_STAND_BIN`：launchd 部署二进制路径覆盖

Server 参数：

```bash
cc-stand server --config /path/to/config.yaml --data-dir /path/to/data --addr 127.0.0.1:8420
```

配置规则：

- 新字段加到 `dingconfig.Config`，并在 `ApplyDefaults` 中提供安全默认值。
- 尽量保持现有配置兼容。
- 部署相关路径必须可配置，不要硬编码本机用户路径。
- 订阅默认值保持保守：除非订阅显式选择自动发送，否则默认审批后发送。
- `execution` agent 只能返回结果，不得直接发送钉钉消息。

## 消息与安全模型

cc-stand 不是公共群 bot，而是辅助个人账号工作流。

- 进入的钉钉消息先按配置订阅过滤。
- subscription proxy 决定 ignore、draft、execute、notify 或请求审批。
- execution agent 执行代码或工程任务并返回结果。
- reply generation 将结果改写成用户语气和策略下的回复。
- 发送由 `send_policy`（`approval`、`auto` 或 `always`）和 bridge 状态控制。

不要在 execution 路径里直接调用 DWS send 绕过 bridge 发送策略。任何需要发送的能力，
都必须通过 `bridge` 审批和 reply API。

敏感数据规则：

- 运行时日志使用 `slog`。
- 记录错误前先脱敏 token 和 secret。
- 诊断中不要打印原始 DWS auth output、cookies、tokens 或私有消息 payload。
- DWS 登录和 token 管理交给官方 `dws auth ...` 命令。

## A2A

A2A 支持位于 `bridge/a2a.go` 和 `dingconfig.A2AConfig`。

- 本地 A2A server 暴露由顶层 `a2a` 控制。
- `cc-stand a2a --target <name>` 从配置解析命名 target。
- 如果配置了 `auth_token`，agent-card 和 JSON-RPC endpoints 都必须要求
  `Bearer <token>`。
- **未配 `auth_token` 时只允许回环绑定**：`a2aBearerGuard` 在 token 为空时直接放行，
  所以 `bridge/a2a.go` 的 `a2aMountDecision` 会在「无 token 且**生效监听地址**不是回环」时
  **拒绍挂载**并记 Error（注意 `:8420` 这种空 host 形式绑定的是全部网卡，不算回环）。
  判据取的是进程实际绑定的地址（`Server.serverAddr()`：`--addr` 覆盖后的 `listenAddr` 优先、
  config 兜底），不是 `runtime.server_addr` 本身——否则 `cc-stand server --addr 0.0.0.0:8420`
  能带着「config 写的是回环」把闸门骗开。回环下无 token 仍允许挂载（本地委派是已文档化的
  用法），但会记一条 Warn。
- A2A 只服务 cc-stand 委派需求。不要在没有明确产品方向时把它扩成通用 gateway。

## Web 控制台

Web 控制台是控制面，不是钉钉客户端。

它应暴露：

- daemon 和 DWS 状态
- subscriptions 和 trigger rules
- inbox、drafts、approvals、failed messages、sent state
- agent runtime events 和 execution results
- 回复编辑、审批、忽略和发送动作
- memory 与 subscription context 管理

前端要求：

- 使用现有 React/Vite/TanStack/Zustand 结构。
- 使用现有 UI primitives 和 `lucide-react` icons。
- 操作型页面要紧凑、可扫描，避免 landing-page 风格。
- 不要在前端复制业务决策。后端拥有状态流转。

Web 构建命令：

```bash
cd web
npm install
npm run build
```

CI 在配置处使用 pnpm；Makefile 使用 npm 作为本地 fallback。

## 部署

### 本地开发

```bash
go run ./cmd/cc-stand init-config
go run ./cmd/cc-stand doctor
go run ./cmd/cc-stand server
```

构建本地二进制：

```bash
make build
./cc-stand server
```

`make build` 会先构建 `web/dist`，再带 version ldflags 构建 `./cmd/cc-stand`。

### macOS launchd

支持的后台部署方式是 macOS 用户级 launchd：

```bash
make start
make status
make restart
make stop
make logs
```

实现文件：`deploy/install-launchd.sh`。

脚本会：

- 缺少 `cc-stand` 时构建它
- 写入 `~/.cc-stand/cc-stand-launchd.sh`
- 写入 `~/Library/LaunchAgents/com.cc-stand.server.plist`
- 将当前 `PATH` 写入 launchd，保证能找到 `dws`、`qodercli`、`codex`、`opencode`、`claude` 和 `hermes`
- 设置 `CC_STAND_WEB_DIST` 为仓库 `web/dist`
- 启动 `cc-stand server`
- server 就绪后调用 `/api/daemon/start`

日志：

```text
~/Library/Logs/cc-stand.log
```

部署更新：

```bash
git pull
make restart
```

不要对 launchd 管理的 cc-stand 使用 `pkill`。使用 `make restart`、`make stop`
或 `deploy/install-launchd.sh restart`。

### 桌面 App

桌面 App 是 Tauri shell，会启动或复用本地 `cc-stand` server，并打开 Web 控制台 URL。

命令：

```bash
make desktop-dev
make desktop-build
make desktop-package-mac
make desktop-package-mac-arm64
make desktop-package-mac-x64
make desktop-package-mac-universal
make desktop-package-win-x64
```

规则：

- `desktop-prepare` 构建 Go sidecar 和 `web/dist`，然后复制到
  `desktop/src-tauri/resources`。
- 生产桌面模式管理自己的 sidecar 生命周期。
- 桌面模式不得创建或要求 launchd 服务。
- 如果已有外部 cc-stand server 在运行，兼容时复用它，并显示为外部服务。
- 默认端口是 `8420`，fallback 范围是 `8421-8499`。
- macOS data dir 保持 `~/.cc-stand`；Windows data dir 是 `%APPDATA%\cc-stand`。
- Windows NSIS/MSI 打包必须在 Windows host 或 Windows CI runner 上运行。

### 发布产物

CLI/server 发布：

```bash
make release TARGET=linux/amd64
make release-all
```

桌面产物收集在：

```text
dist/desktop/<version>/
```

打包成功时，该目录应包含 installers、`latest.json` 和 `checksums.txt`。

## 构建边界

Go module 使用公开模块路径 `github.com/alibaba/cc-stand`，内部 imports 使用 `github.com/alibaba/cc-stand/...`。它不绑定当前
Git remote 或仓库名称；边界脚本从 `go.mod` 读取名称，不得额外锁定托管域名。当前按源码
构建二进制、npm 和桌面产物；新增公共 Go SDK 或远程 Go 安装方式前，先确定可下载的
正式模块路径与版本规则。

`scripts/check-cc-stand-boundary.sh` 固化 `cmd/cc-stand` 的本地依赖图，并阻止旧入口、
未选 Agent、通用 bot platform 和 legacy 配置重新进入产品面。

cc-stand 运行时行为的权威来源是 `cmd/cc-stand` 实际 imports 和暴露的命令。增加 Agent
或平台前必须先做产品决策，并同时更新入口、依赖 allowlist、配置默认值、文档和测试。

## 测试

cc-stand 相关改动优先跑确定性门禁：

```bash
make test-boundary-ci
make test-unit-ci
make test-integration-ci
cd web && pnpm install --frozen-lockfile && pnpm build && pnpm test
```

`make test-web-ci` 已进 `pre-test`，所以 `make test-full` 会跑到它（有 pnpm 时用 pnpm，与 CI 同一
解析；无 pnpm 时回退 npm 并告警）。它不是可选步骤：`web/scripts/*.test.mjs` 里放着跨语言守卫
（例如 `inbox-status-parity.test.mjs` 断言 Go `openClass()` 的开放集合与 TS `isOpenItem` 白名单相等），
只 build 不 test 时这类漂移不会有任何门禁响。

⚠️ 但要分清「守卫存在」与「守卫已在 CI 上执行」：参考 fork 或内部镜像如果只跑显式 Go 包列表，
就**跑不到 `web/`**；`.github/workflows/ci.yml` 里的 web 测试 job 才会执行它们。接线方式见
`docs/testing.md`。

通用验证：

```bash
go test ./...
go test -race ./...
go vet ./...
```

Makefile 检查：

```bash
make test-boundary-ci
make test-full
make test-release
```

`bridge/`、`dingconfig/`、`platform/dingtalkdws/`、命令行为、发送策略或审批逻辑的 bug
fix 要加回归测试。Web 改动要跑 `pnpm build` 与 `pnpm test`（或 `make test-web-ci`），
如果附近已有组件/API 测试模式，也要补测试。

涉及系统提示词、模型可见上下文、智能体工具协议、消息路由、Proxy/Execution 边界、会话并发或
模型决策副作用的变更，必须按 `docs/agent-interaction-verification.md` 标注 L1/L2/L3 风险等级，
并在 MR 中提供对应的测试、真实模型回放或真实链路验证证据。

## 编码规则

- 遵循 Go conventions，并运行 `gofmt`。
- 优先小而聚焦的函数；行为难以 review 时再抽 helper。
- 轮询、agent 执行、DWS 调用、HTTP handlers 和 sidecar 管理都使用 `context.Context`
  支持取消。
- 共享 session、inbox、daemon 和 worker 状态必须用 `sync.Mutex`、`sync.RWMutex`、
  `atomic` 或清晰的单 owner channel 保护。
- goroutine 关闭 channel 时，说明 channel ownership。
- 一次性 teardown 路径使用 `sync.Once`。
- 错误要带上下文，例如 `fmt.Errorf("dingtalkdws: fetch messages: %w", err)`。
- 运行时日志使用 `slog`；CLI 命令输出以外避免 `log.Printf` 和 `fmt.Printf`。
- 面向用户的 CLI 文案要简短、可操作。
- cc-stand Web/CLI 保持中文产品语言；协议字段和外部 Agent 原生输出保留各自契约。

## 提交前检查清单

1. `make test-boundary-ci && make test-unit-ci && make test-integration-ci`
2. Web 或 embedded assets 受影响时运行 `cd web && pnpm install --frozen-lockfile && pnpm build && pnpm test`
   （或 `make test-web-ci`）
3. Server/Web packaging 受影响时运行 `make build`
4. Sidecar resources、desktop code 或 packaging 变更时运行 `make desktop-prepare`
   或对应 desktop package target
5. 不得恢复已删除的旧入口、通用 bot platform 或 legacy TOML 配置
6. 任何 execution 路径都不能绕过 bridge approval policy 发送钉钉消息
7. 不得记录 DWS tokens、cookies、private message payloads 或 credentials
8. launchd、desktop、ports、env vars 或 data-dir 行为变化时，同步更新部署文档
9. 智能体核心交互变更按 `docs/agent-interaction-verification.md` 在 MR 中逐层提供验证证据

## 新增 cc-stand 功能

新增功能时选择最窄 owner：

- 新 CLI flag/command：`cmd/cc-stand`，逻辑委托出去
- 新 config field：`dingconfig`，补 defaults、validation、README/docs
- 新 subscription 行为：`bridge`，补状态和策略测试
- 新 DWS 能力：`platform/dingtalkdws`，补 mocked command tests
- 新控制台能力：先在 `bridge/server.go` 增加 backend API，再做 Web UI
- 新桌面能力：`desktop/`，覆盖 sidecar 和 external-service 行为
- 新部署行为：`deploy/`，并更新 `docs/launchd.md` 或 `docs/desktop-app.md`

新增平台和 Agent 通过有类型注册表接入；配置实例与账号分离，并验证摄取、审批、投递和 unknown 恢复。
