# cc-connect 架构参考

参考源码：`/Users/test/Documents/cc-connect`  
参考版本：`8eab2749 feat(pi): add ContextUsageReporter for reply footer token stats (#1235)`

## 1. 语言与项目定位

cc-connect 不是 Python 项目，主实现语言是 Go。

它的定位是：

```text
把 Claude Code、Codex、Gemini CLI、Cursor 等 Coding Agent
连接到飞书、钉钉、Slack、Telegram、Discord、企业微信等 IM 平台。
```

它不是单个平台机器人，也不是只为 Claude Code 写的 webhook，而是一个多平台、多 Agent 的桥接框架。

## 2. 顶层目录分层

cc-connect 的核心目录结构如下：

```text
cmd/cc-connect/        CLI 入口、daemon 启动、命令行参数
config/                TOML 配置解析
core/                  核心抽象、Engine、Session、Bridge、能力接口
agent/                 各类 Coding Agent 适配器
  claudecode/
  codex/
  gemini/
  cursor/
  ...
platform/              各类 IM 平台适配器
  dingtalk/
  feishu/
  slack/
  telegram/
  ...
daemon/                systemd / launchd 等 daemon 管理
web/                   管理端或 Web 相关资源
docs/                  平台接入和使用文档
```

最关键的分层原则是：

```text
core 不依赖任何具体 agent 或 platform；
agent/* 只依赖 core；
platform/* 只依赖 core；
cmd 负责把 config、core、agent、platform 组装起来。
```

## 3. 核心抽象

cc-connect 的核心抽象在 `core/interfaces.go`。

### 3.1 Platform

`Platform` 抽象一个 IM 平台：

```go
type Platform interface {
    Name() string
    Start(handler MessageHandler) error
    Reply(ctx context.Context, replyCtx any, content string) error
    Send(ctx context.Context, replyCtx any, content string) error
    Stop() error
}
```

它负责：

- 接收 IM 消息；
- 把消息交给统一的 `MessageHandler`；
- 根据 `replyCtx` 回复当前消息；
- 支持主动发送消息；
- 管理平台连接生命周期。

对 cc-stand 的启发是：钉钉接入不应该直接写死在核心流程里，而应该作为一个 `DingTalkAdapter`。

### 3.2 Agent

`Agent` 抽象一个 Coding Agent，例如 Claude Code、Codex、Gemini CLI。

Agent 适配器负责：

- 启动 agent session；
- 向 session 发送用户消息；
- 解析 agent 输出事件；
- 管理权限确认、流式输出、会话恢复等细节。

对 cc-stand 的启发是：Claude Code 不应该直接等同于业务 handler，而应该作为一个 `ExecutionAdapter` 或 `AgentAdapter`。

### 3.3 Engine

`core.Engine` 是 cc-connect 的中枢，负责把 Platform 和 Agent 连接起来。

它做的事情包括：

- 根据消息找到或创建 session；
- 调用 agent session；
- 把 agent 输出转回平台回复；
- 管理消息队列、限流、权限、进度展示；
- 维护多 workspace、多 session、cron、relay 等横向能力。

对 cc-stand 的启发是：应该有一个独立的 `Bridge / Engine` 层，负责协调 input channel、output channel、reply session、execution session，而不是让 listener、handler、server 互相直接调用。

## 4. 注册式插件架构

cc-connect 通过注册表解耦具体实现。

典型模式是：

```go
func init() {
    core.RegisterAgent("claudecode", New)
}

func init() {
    core.RegisterPlatform("dingtalk", New)
}
```

启动时由配置决定创建哪个 agent、哪个 platform。

这种方式带来两个好处：

1. core 不需要知道有哪些平台或 agent；
2. 新增平台或 agent 时，只需要实现接口并注册。

对 cc-stand 来说，可以简化为 Python 版本：

```text
BridgeCore
├── InputAdapter: DingTalkDWSAdapter
├── ReplyAgent: ClaudeCodeReplyAdapter
├── ExecutionAgent: ClaudeCodeExecutionAdapter
└── OutputAdapter: DingTalkDWSAdapter
```

## 5. DingTalk 接入方式

cc-connect 的钉钉实现位于 `platform/dingtalk/`。

它使用的是钉钉 Stream SDK 和机器人回调：

```text
DingTalk StreamClient
        ↓
BotMessageCallbackTopic
        ↓
onRawMessage
        ↓
core.MessageHandler
        ↓
Engine
        ↓
Platform Reply / Send
```

它保留了 `replyContext`，用于后续回复：

```go
type replyContext struct {
    sessionWebhook string
    conversationId string
    senderStaffId  string
    messageID      string
    isGroup        bool
    proactive      bool
}
```

对 cc-stand 的差异点是：

- cc-connect 依赖钉钉机器人和 Stream SDK；
- cc-stand 当前目标更偏向个人消息流，可以通过 dws CLI 监听和发送；
- 但两者都需要一个稳定的 reply context，避免处理结果和原始消息脱节。

## 6. Claude Code 接入方式

cc-connect 的 Claude Code 适配器位于 `agent/claudecode/`。

它不是简单调用一次 `claude -p`，而是把 Claude Code 作为可配置 Agent：

- 支持 workdir；
- 支持 cli path；
- 支持 model；
- 支持 permission mode；
- 支持 allowed / disallowed tools；
- 支持 provider / router；
- 支持 per-session env；
- 支持 system prompt 注入；
- 支持 session 恢复和事件流解析。

对 cc-stand 的启发是：

```text
Claude Code 适配器应只负责“如何运行 Claude Code”；
是否回复、如何包装回复、是否需要人工确认，应该由 Bridge / Output Proxy 决定。
```

## 7. Session 模型

cc-connect 的 session 管理位于 `core/session.go`。

Session 记录：

- session id；
- agent session id；
- agent type；
- 历史消息；
-创建时间和更新时间；
-最后一次真实用户消息时间；
-busy 状态；
-用户和会话的映射关系。

这个模型解决了几个问题：

- 同一个用户可以有多个命名 session；
- 一个 IM 会话可以绑定到一个 agent session；
- agent session 可以恢复；
- 忙碌状态可以防止并发写入；
- 会话状态可以持久化。

对 cc-stand 的启发是：回复 session 和执行 session 应该拆开管理：

```text
Reply Session
    负责理解 IM 语境、生成草稿、控制是否发送

Execution Session
    负责代码分析、文件修改、命令执行、测试验证

Bridge Session
    负责把消息、任务、草稿、执行结果串起来
```

## 8. Bridge Server

cc-connect 还有 `core/bridge.go`，它提供 WebSocket Bridge。

Bridge Server 的职责是：

- 允许外部 platform adapter 注册；
- 维护 adapter 与 project engine 的关系；
- 接收外部消息；
- 把消息路由到对应 project；
- 支持 preview、card action、session 管理等能力。

这说明 cc-connect 的 bridge 不只是一个 HTTP 转发器，而是一个可注册、可路由、可管理 session 的交互层。

对 cc-stand 的启发是：Bridge 应该成为消息来源和 Claude Code 之间的中枢，而不是一个薄 proxy。

## 9. 可借鉴的改造方向

结合 cc-stand 当前目标，建议参考 cc-connect，但不要照搬：

| cc-connect | cc-stand 可借鉴做法 |
| --- | --- |
| `core.Engine` | 建立 `BridgeCore`，统一协调输入、执行、输出 |
| `Platform` 接口 | 建立 `InputAdapter` / `OutputAdapter`，先实现 dws 钉钉适配 |
| `Agent` 接口 | 建立 `AgentAdapter`，先实现 Claude Code |
| `SessionManager` | 拆分 Reply Session 与 Execution Session |
| `replyContext` | 在每条消息中保存可重建的回复上下文 |
| 插件注册 | Python 里可用简单 registry 或配置工厂 |
| progress/card | 后续可映射为 Console / Control Plane 的事件流 |

## 10. 与 cc-stand 目标架构的关系

cc-stand 不应该直接复刻 cc-connect 的“机器人桥接”模式。

更适合的方向是：

```text
钉钉个人消息流 / 群消息
        ↓
DingTalk DWS Input Adapter
        ↓
Bridge Core
   ├── Input Channel
   ├── Reply Session
   ├── Execution Session
   ├── Output Channel
   └── Console / Control Plane
        ↓
DingTalk DWS Output Adapter
```

其中：

- Input Adapter 只负责拉取或接收消息；
- Bridge Core 负责建立任务、路由、状态、session；
- Reply Session 负责判断回复策略和生成草稿；
- Execution Session 负责真正执行代码任务；
- Output Adapter 负责发送个人回复或群回复；
- Console / Control Plane 负责观测、确认、干预和重试。

这个方向保留了 cc-connect 的工程化分层，但更贴合当前文档中“个人消息增强”和“Bridge 抽象交互层”的目标。
