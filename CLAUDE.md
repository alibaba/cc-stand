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
- `docs/poll-cursor-design.md`：`PollOnce`、`poll_cursor`、`sync_cursor`、滑动窗口、
  消息摄取可靠性。
- `docs/send-policy-design.md`：`send_policy` 三档语义、`reply --draft` 裁决、
  bridge 发送不变量和失败模式。
- `docs/quote-reply-design.md`：`reply --quote` 引用回复的场景化判断（dispatchRound
  带原 Message + send() 自动 quote + prompt 引导），execution-result round 引用触发消息。
- `docs/bug-outbound-echo-reprocess.md`：出站回显过滤和钉钉自发消息处理。
- `docs/session-context-cap.md`：proxy/execution session 撞 context window 时的自动
  rotate 策略、`agentruntime.SessionRotatable` opt-in 契约、70% pre-gate 与阈值上下限、
  agent 建议与 harness 兜底的分层、状态转移与失败模式。
- `docs/stateless-agent-turn-context.md`：`agentruntime.StatelessTurnSession` opt-in 契约、
  无状态 agent（hermes one-shot）每轮重建 session bootstrap 的行为、prompt 预算代价
  与失败模式。
- `docs/rich-media-memory-design.md`：dream/nightly review 与 proxy 按需读取钉钉文档、
  AI 听记等富媒体正文的引用模型、缓存、DWS resolver、预算和失败降级。
- `docs/trigger-matcher-design.md`：订阅结构化触发条件 `trigger_match`——组与条件的
  schema、与 `trigger_keywords` 的 AND 叠加、`{me}` 与 DWS 权威 @ 信号的见证边界、
  失败方向（fail-closed）、成本上界与取舍。
- `docs/handoff-stable-key-design.md`：`handoff-id --stable-key` 的键空间、正文指纹冲突时 fail-closed、与旧记录的兼容。
- `docs/subscription-rule-template-design.md`：`subs export/import` 规则面模板——只搬规则不搬
  路由身份与发送权限、`{{name}}` 参数 fail-closed（示例值永不自动代入）、整体替换与零写入拒绝路径。
- `docs/peer-handoff-epic.md`：cc-stand 与 task-intake 的双向 CLI 交接。Proxy 直接提交任务，
  不经 Execution 中转；task-intake 调 cc-stand 发送状态消息，沿用订阅审批和发送策略。
  稳定请求 ID 与通知去重继续复用，不另加程序通知开关和白名单。用户用法及迁移在
  `docs/user-guide/peer-handoff.md`；真实模型与两端真实联调尚未完成，不宣称已经接通。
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
- 将当前 `PATH` 写入 launchd，保证能找到 `dws`、`qodercli`、`codex` 和 `claude`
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
cd web && npm run build
```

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
fix 要加回归测试。Web 改动要跑 `npm run build`，如果附近已有组件/API 测试模式，也要补测试。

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
2. Web 或 embedded assets 受影响时运行 `cd web && npm run build`
3. Server/Web packaging 受影响时运行 `make build`
4. Sidecar resources、desktop code 或 packaging 变更时运行 `make desktop-prepare`
   或对应 desktop package target
5. 不得恢复已删除的旧入口、通用 bot platform 或 legacy TOML 配置
6. 任何 execution 路径都不能绕过 bridge approval policy 发送钉钉消息
7. 不得记录 DWS tokens、cookies、private message payloads 或 credentials
8. launchd、desktop、ports、env vars 或 data-dir 行为变化时，同步更新部署文档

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
