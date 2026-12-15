> 外部证据快照：2026-08-28。版本与链接是研究时点记录。

# ACP 与 Session 管理研究：证据与来源清单

研究日期：2026-08-28

研究对象：Agent Client Protocol（ACP）、官方/社区 SDK、Codex/Claude/Qoder 适配层、session manager 参考项目，以及 cc-stand 的适配边界。
来源策略：协议和产品事实优先采用官方规范、官方文档、官方仓库与发布记录；第三方项目只用于架构对照；所有“对 cc-stand 的建议”均标记为本研究推论。

## 1. ACP 规范

- ACP 官方文档与规范仓库
  - https://agentclientprotocol.com/
  - https://github.com/agentclientprotocol/agent-client-protocol
  - 本地研究快照 commit：9f40e018012a2634af9ecab1d89157561fcffba5
- 架构与协议
  - https://agentclientprotocol.com/get-started/architecture
  - https://agentclientprotocol.com/protocol/v1/overview
  - https://github.com/agentclientprotocol/agent-client-protocol/blob/main/docs/protocol/v1/initialization.mdx
  - https://github.com/agentclientprotocol/agent-client-protocol/blob/main/docs/protocol/v1/session-setup.mdx
  - https://github.com/agentclientprotocol/agent-client-protocol/blob/main/docs/protocol/v1/session-list.mdx
  - https://github.com/agentclientprotocol/agent-client-protocol/blob/main/docs/protocol/v1/session-delete.mdx
  - https://github.com/agentclientprotocol/agent-client-protocol/blob/main/docs/protocol/v1/prompt-turn.mdx
  - https://github.com/agentclientprotocol/agent-client-protocol/blob/main/docs/protocol/v1/tool-calls.mdx
  - https://github.com/agentclientprotocol/agent-client-protocol/blob/main/docs/protocol/v1/cancellation.mdx
  - https://github.com/agentclientprotocol/agent-client-protocol/blob/main/docs/protocol/v1/transports.mdx
- ACP v2 草案
  - https://github.com/agentclientprotocol/agent-client-protocol/blob/main/docs/announcements/acp-v2-draft.mdx
  - https://github.com/agentclientprotocol/agent-client-protocol/blob/main/docs/protocol/v2/migration.mdx
- Agent 生态清单
  - https://github.com/agentclientprotocol/agent-client-protocol/blob/main/docs/get-started/agents.mdx

关键证据：

- ACP 是 Client 与 coding Agent 之间的 JSON-RPC 2.0 协议；本地典型形态是 Client 启动 Agent 子进程，以 stdio 上的换行分隔 JSON 通信。
- 一个连接可以承载多个 session，但协议 v1 没有定义多个独立 Client 对同一 session 的所有权、租约、排队或 single-writer 规则。
- session/list 是发现接口，cwd 是绝对路径过滤条件；sessionId 才是 provider 返回的会话标识。
- session/load 会恢复并重放历史；session/resume 恢复而不重放；支持与否必须以 initialize 返回的 capability 为准。
- v2 当前仍属于 Draft；其 turn state、ID-keyed update、MCP-only tool execution 等方向可作为内部模型参考，但不应被当成稳定生产线协议。

## 2. ACP SDK

### 官方 TypeScript SDK

- 仓库：https://github.com/agentclientprotocol/typescript-sdk
- 研究版本：1.4.0
- commit：5dac09aaae3ebde1eaaf4a11840f7543f4806e20
- 重点文件：
  - https://github.com/agentclientprotocol/typescript-sdk/blob/main/src/acp.ts
  - https://github.com/agentclientprotocol/typescript-sdk/tree/main/src/experimental

观察：Node/TypeScript 侧抽象最顺手，提供 typed client/agent builder、NDJSON transport 和高阶 session helper；v2 通过 experimental 子路径显式隔离。ActiveSession 的 dispose 只移除本地 update routing，不等同于协议 session/close。

### 官方 Rust SDK

- 仓库：https://github.com/agentclientprotocol/rust-sdk
- 研究版本：2.0.0
- commit：754d5aa1ce2cfa54ba2c2a6d3edc7e7b6bce28eb

观察：协议工程能力最完整，包含 Client、Agent、Proxy、Conductor、trace/test、HTTP/SSE/WebSocket 和 MCP 适配。SDK 的 2.0.0 是 crate 版本，不代表默认使用 ACP protocol v2；v2 需要不稳定特性开关。

### 官方 Python SDK

- 仓库：https://github.com/agentclientprotocol/python-sdk
- 研究版本：0.12.1
- commit：ce23c4a6932b3d873f9965d671852d2fbe64e1e3

观察：异步基类、Pydantic schema、stdio process helper 与 session/tool/permission 辅助组件齐全，适合原型和 conformance harness；用于 Go 产品会增加 Python runtime。

### 官方 Kotlin SDK

- 仓库：https://github.com/agentclientprotocol/kotlin-sdk
- 研究版本：0.31.0
- commit：f80d3a9f6bd97d423a7faa822028ccc36ff998f2

观察：JVM 21/Kotlin，支持 stdio 与 Ktor HTTP/WebSocket。README badge 与 LICENSE.txt/GitHub license 元数据存在许可证展示不一致，采用仓库 LICENSE.txt 的 Apache-2.0 作为判断依据。

### 官方 Java SDK

- 仓库：https://github.com/agentclientprotocol/java-sdk
- 研究版本：0.16.1
- commit：37a4095ba2235843817720d681f123686778b94d

观察：Java 17，提供同步、Reactor 和 annotation API；不适合直接嵌入当前 Go 主进程。

### 社区 Go SDK

- 仓库：https://github.com/coder/acp-go-sdk
- 研究版本：0.13.5
- commit：0845a3bb9eddda5bfc22a94dd3598c90cb842451

观察：

- Go 1.21，stdio-only，调用方负责 exec.Cmd 生命周期。
- 提供生成的 v1 类型和基本连接抽象，但不提供 durable session catalog、lease、queue owner 或恢复注册表。
- context cancellation 会映射为 session/cancel。
- 实现含固定 notification queue（1024）与单条 JSON 扫描上限（10 MiB），需要在真实 agent 输出下做压力验证。
- 该版本的能力模型落后于 2026 年中后期规范演进，部分如今已进入 v1 capability 的方法仍被放在 experimental；引入前应固定 commit、补 schema diff 与 conformance tests。

## 3. Codex

- 官方 Codex SDK：
  - https://developers.openai.com/codex/codex-sdk
- 官方 Codex App Server：
  - https://developers.openai.com/codex/app-server
- ACP adapter：
  - https://github.com/agentclientprotocol/codex-acp
  - 研究版本：1.7.0
  - commit：2b48e9822330fc09f3a94a81563e5c4bb779601a
  - 重点源码：
    - https://github.com/agentclientprotocol/codex-acp/blob/main/src/CodexAcpServer.ts
    - https://github.com/agentclientprotocol/codex-acp/blob/main/src/CodexAcpClient.ts

关键证据：

- App Server 自身已经提供 thread/list、thread/read、thread/resume、thread/fork、thread/archive、turn/start、turn/steer、turn/interrupt 及审批/事件流，且 thread/list 支持 cwd、sourceKinds 等过滤。
- codex-acp 是 ACP 组织下的适配器：在内部启动 Codex App Server，把 ACP session 方法映射为 Codex thread/turn 方法。
- codex-acp 的 close、delete、load 等语义需要做适配：例如 delete 当前映射到 archive，而不是保证物理删除。
- 对 cc-stand 的推论：已有原生 App Server 集成比 ACP 包装层更丰富，不宜为了“统一”而降级；可把 codex-acp 用作 ACP 行为参考或 conformance oracle。

## 4. Claude / Claude Code

- Claude Agent SDK 概览：
  - https://platform.claude.com/docs/en/agent-sdk/overview
- Session 文档：
  - https://code.claude.com/docs/en/agent-sdk/sessions
- Session browser cookbook：
  - https://platform.claude.com/cookbook/claude-agent-sdk-05-building-a-session-browser
- TypeScript SDK：
  - https://github.com/anthropics/claude-agent-sdk-typescript
- ACP adapter：
  - https://github.com/agentclientprotocol/claude-agent-acp
  - 研究版本：0.70.0
  - commit：14d192d1087ea8662392b5c61c9fcdd496c5a179
  - 核心实现：https://github.com/agentclientprotocol/claude-agent-acp/blob/main/src/acp-agent.ts
- External SessionStore 示例：
  - https://github.com/anthropics/claude-agent-sdk-typescript/blob/main/examples/session-stores/README.md

关键证据：

- Agent SDK 可以按 session ID resume/fork，并能枚举/读取本机 transcript；跨 host 需要复制 session file 或配置 SessionStore。
- claude-agent-acp 连接的是 Claude Agent SDK/持久化 session，并不是把 ACP 注入一个已经打开的 Claude Code TUI 进程。
- 新 ACP session 在第一次 prompt 写出 transcript 之前，可能尚不能被另一进程 load/resume。
- Adapter 自己必须管理 query consumer、prompt queue、cancel grace、background task/subagent 与权限回调，说明“协议适配”并不消除 provider 生命周期复杂度。
- 本机没有 claude 可执行文件，因此本研究没有进行真实 Claude ACP 动态回放。

上游 issue（仅作为风险线索，不作为稳定产品事实）：

- https://github.com/anthropics/claude-agent-sdk-typescript/issues/268
- https://github.com/anthropics/claude-agent-sdk-typescript/issues/387
- https://github.com/anthropics/claude-agent-sdk-typescript/issues/164

这些 issue 反映特定版本/语言绑定的性能、flush 与互操作问题；当前官方 Python 文档已经把部分枚举能力描述为直接读取本地文件，不能把旧 issue 泛化成所有当前 SDK 的必然行为。

## 5. Qoder

- Qoder CLI ACP：
  - https://docs.qoder.com/cli/acp
- Qoder ACP demos：
  - https://github.com/QoderAI/qoder-acp-demos
- Qoder Agent SDK：
  - https://docs.qoder.com/cli/sdk/how-it-works
  - https://docs.qoder.com/cli/sdk/session-control
  - https://docs.qoder.com/cli/sdk/session-storage
- 发布包静态检查：
  - npm package：@qoder-ai/qodercli@1.1.32
- 本机只读协议实测：
  - 已安装 binary：qoder/qodercli 1.1.28
  - 命令：qoder --acp
  - 操作：仅 initialize 与当前 cc-stand cwd 的 session/list；未调用 session/new、prompt、load、resume、close 或 delete

关键证据：

- Qoder CLI 原生支持 qoder --acp，通过 stdio 暴露 ACP，并复用 Qoder CLI 的登录/PAT 状态。
- 官方文档列出 tools、subagents、MCP、permissions、context compression、images 以及 IDE file/terminal integration。
- 本机 Qoder CLI 1.1.28 的真实 initialize 返回 protocolVersion=1，agentInfo=qoder-cli/1.1.28，声明 loadSession=true，并声明 additionalDirectories、close、delete、fork、list、resume；另有 qoder.promptQueueing=true、image/embeddedContext 与 MCP HTTP/SSE capability。
- 对当前 cc-stand worktree 调用 session/list(cwd) 成功返回空 sessions；这验证了握手、capability 与 list 路径，但由于没有可见 session，不能外推 resume/load 已通过真实回放。
- 对另行获取的 npm 发布包 1.1.32 做静态检查，显示其声明并实现 list/resume/load/close/delete/fork 等 session 方法；list 按 cwd 读取 transcript，但当前实现没有返回分页 cursor。
- Qoder Agent SDK 的一个 qodercli 进程只持有一个 live local runtime session；External SessionStore 只镜像 transcript，不自动搬运 auth、config、checkpoint 或 retention policy，并要求调用方串行化同一 session 的 writer。
- 本次没有发送 prompt 或修改任何 Qoder session；真实验证严格停留在只读 initialize/session-list。

## 6. Session manager / orchestrator 参考项目

### acpx

- 仓库：https://github.com/openclaw/acpx
- Session 设计：https://github.com/openclaw/acpx/blob/main/docs/sessions.md
- 研究版本：0.13.1（README 标记为 alpha）
- commit：0a6220c823ae0058f22416d51bb65ce897ce6c4c
- 许可证：MIT

关键证据：

- session = 本地 JSON record + active queue owner process。
- scope key 由 agent command、absolute cwd、optional name 组成；另行保存 provider-native agentSessionId。
- 同 session 后续 prompt 通过 Unix socket / Windows named pipe 进入唯一 queue owner，依靠 lock、generation、heartbeat、PID probe 和 idle TTL 维持所有权。
- crash 后重新 spawn agent，优先 session/resume，其次 load，失败再 new。
- 这些 local registry/lease/queue 机制均在 ACP 之外实现，直接证明 ACP 自身不是可靠 session manager。

### Kandev

- 仓库：https://github.com/kdlbs/kandev

关键证据：Kandev 用 ACP 统一多 provider 通信，同时自己实现 task、worktree、executor、数据库与控制面；它是“ACP 作为 agent transport，orchestrator 继续拥有状态”的另一实例。

### Gemini CLI ACP

- 实现说明：
  - https://github.com/google-gemini/gemini-cli/blob/main/packages/cli/src/acp/README.md
- 相关回归 issue：
  - https://github.com/google-gemini/gemini-cli/issues/27913

用途：可作为 native ACP agent 的 conformance 参考；公开回归也提示不能只信 capability 声明，必须做 list/load/history/cancel 的真实验证。

## 7. cc-stand 本地事实

- Agent 与 AgentSession 接口：
  - [core/interfaces.go](../../../core/interfaces.go)
- AgentSessionInfo：
  - [core/message.go](../../../core/message.go)
- Execution workspace/session 设计：
  - [execution-workspace-sessions.md](../../execution-workspace-sessions.md)
- Session context cap：
  - [session-context-cap.md](../../session-context-cap.md)
- Agent interaction 验证等级：
  - [agent-interaction-verification.md](../../agent-interaction-verification.md)
- Codex App Server session：
  - [agent/codex/appserver_session.go](../../../agent/codex/appserver_session.go)

本地事实：

- cc-stand 当前 core.Agent 已支持 StartSession(sessionID) 与 ListSessions；AgentSession 支持 Send、permission、Events、CurrentSessionID、Alive、Close，并以可选接口扩展 interrupt、steer、name、usage 等。
- 既有 execution 设计已经把 workspace 与 provider session 分开，identity 为 workspace + session_id；每个 session 同时只允许一个 run。
- registry、durable deadline、child/watchdog/heartbeat lease、crash recovery、result callback 和 once-only terminal state 都属于 bridge 控制面，能力明显高于 ACP 本身。
- Codex adapter 已直接使用 App Server thread/turn 协议，并对 active turn 做本地并发约束。

## 8. 版本与证据解释

- 所有版本/commit 均为 2026-08-28 研究时点快照，不承诺后续不变化。
- “SDK 2.0.0”与“ACP protocol v2”必须分开解释；协议线版本由 initialize 协商，不能从包版本号推断。
- adapter 仓库描述的是适配层行为，不等同于底层厂商 API 的兼容性承诺。
- Claude Code 未安装，只能做官方文档与公开源码分析；Qoder CLI 1.1.28 已完成只读 initialize/session-list，其他 Qoder session lifecycle 结论仍以文档与静态检查为主。没有把未运行的 resume/load/prompt 包装成真实链路证据。
- 最终报告中的 cc-stand 架构方案是基于上述证据的工程推论，不是 ACP 规范要求。
