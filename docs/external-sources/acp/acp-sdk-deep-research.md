> 外部研究快照：2026-08-28。本文保留研究时点的版本与证据边界；当前实现与验收以 `../../external-execution-sessions.md` 为准。

# ACP、SDK 与跨 Session 调度：面向 cc-stand 的深入研究

研究日期：2026-08-28

研究范围：Agent Client Protocol v1 / v2 Draft、官方与社区 SDK、Codex / Claude / Qoder 集成、session manager 参考项目，以及 cc-stand 的可行架构。

证据边界：Codex 在本机可用并已有 cc-stand 原生集成；Claude Code 未安装。Qoder CLI 1.1.28 可用，本研究完成了只读 ACP initialize 与当前 cwd 的 session/list，但没有发送 prompt 或修改 session；Qoder 的 resume/load 等结论仍主要来自官方文档、公开实现和 1.1.32 发布包静态检查。
证据索引：[report-source.md](./report-source.md)

## 结论先行

ACP 很适合成为 cc-stand 的一种“统一 agent session 调用协议”，但不能单独成为“统一 session 管理器”。

用户最初的直觉基本正确：如果 Codex、Qoder、Claude 的其他 session 已经持久化，并且当前 provider/adapter 能发现并恢复它，那么 cc-stand 完全可以向这些并非由 cc-stand 创建的 session 发起新任务。ACP v1 已经给出了这条通路：

~~~text
initialize
  → session/list(cwd 可选)
  → 选择 provider-native sessionId
  → session/resume 或 session/load
  → session/prompt
  → session/update / permission / stopReason
  → session/close
~~~

但“同一个 cwd”只说明这些 session 与同一工作目录有关，不代表它们是同一个 session，也不授予 cc-stand 对它们的所有权。安全接管至少需要同时满足：

1. session 对当前 provider、账号、配置 profile、主机或共享 SessionStore 可见；
2. 能取得稳定的 provider-native session ID；
3. agent 声明并实际通过了 resume 或 load；
4. 没有另一个客户端正在对同一 session 写入，或者 cc-stand 已拿到唯一执行租约；
5. cc-stand 对该 session 的 cwd、权限、sandbox、MCP 与发送边界重新做了校验。

因此最合理的产品形态不是“按 cwd 直接给任意 session 发消息”，而是：

> 新增一个外部 session catalog，显示同 cwd 下由各 provider 发现的 session；用户或 Proxy 明确选择“接管/恢复”；bridge 取得 cc-stand 自己的 lease 后，才通过原生协议或 ACP 发起 turn。

推荐的 provider 路线：

| Provider | 首选集成 | 原因 |
|---|---|---|
| Qoder | 原生 <code>qoder --acp</code> | 官方原生 ACP，最适合做第一个 ACP pilot |
| Claude | 可选 <code>claude-agent-acp</code>，同时保留现有 native adapter | 可以统一 ACP surface，但增加 Node 22、Agent SDK 语义与授权/许可边界 |
| Codex | 继续直接使用 Codex App Server | App Server 比 ACP 映射更丰富；改走 codex-acp 会丢掉能力和控制 |
| 其他 native ACP agent | 通过新的 <code>agent/acp</code> adapter | 能以统一协议接入，但必须逐个做 conformance test |

一句话判断：

> ACP 能统一“怎么跟 session 说话”，cc-stand 仍必须统一“哪个 session、谁拥有它、何时能写、失败后如何恢复、结果回到哪里”。

## 1. ACP 到底是什么

ACP 是 coding agent 与 client/harness 之间的协议。官方文档把 agent 描述为通常由 client 启动的子进程，通信模型为 JSON-RPC 2.0；典型本地传输是 stdio 上的 newline-delimited JSON。Client 可以是编辑器，也可以是 cc-stand 这样的无头控制器。[ACP v1 Overview](https://agentclientprotocol.com/protocol/v1/overview)

这让 ACP 很像 coding agent 世界里的 Language Server Protocol：

- agent 实现一套统一的 session、prompt、update、permission 能力；
- client 负责 UI、环境、权限裁决和进程管理；
- capability negotiation 决定具体 agent 支持哪些可选能力；
- provider-specific 数据可以进入 <code>_meta</code>，自定义方法以下划线开头。

它不是以下三种东西：

- 不是 durable task scheduler；
- 不是跨 provider 的全局 session database；
- 不是 A2A agent delegation protocol。

ACP、MCP 与 A2A 的边界可概括为：

| 协议 | 主要关系 | 管什么 | 不管什么 |
|---|---|---|---|
| ACP | client / harness ↔ coding agent | session、turn、stream、permission、workspace interaction | task registry、跨 client lease、业务审批 |
| MCP | model / agent ↔ tools/resources | 工具、资源、prompt、外部能力 | coding session 生命周期 |
| A2A | agent ↔ agent | 跨 agent task delegation / status / result | IDE/CLI session UI 与本地 turn stream |

所以 cc-stand 现有 A2A 不应被 ACP 替换；ACP 更适合进入 <code>agent/*</code> adapter 层。

## 2. ACP v1 的 Session 模型

### 2.1 初始化和 capability negotiation

Client 首先发送 <code>initialize</code>，双方交换 protocol version、client/agent info 与 capability。不能因为某个 SDK 有对应类型，就假设远端实现一定支持方法；必须以 initialize 结果为准。

特别要避免一个版本陷阱：

- 当前稳定协议线是 ACP v1；
- v2 仍明确标记为 Draft；
- SDK 自身的 2.0.0、1.4.0 等包版本与 wire protocol version 不是一回事。

例如 Rust SDK 2.0.0 默认仍服务于稳定协议线，ACP protocol v2 需要显式的不稳定 feature。把 SDK 主版本号当作 wire version 会产生错误的兼容判断。

### 2.2 session/new、list、load、resume 的差别

| 方法 | 语义 | 是否修改 session | 历史重放 |
|---|---|---:|---:|
| <code>session/new</code> | 在指定绝对 cwd 创建新 session | 是 | 不适用 |
| <code>session/list</code> | 枚举 agent 已知 session，可按 cwd 过滤和分页 | 否 | 否 |
| <code>session/load</code> | 恢复 session，并把完整历史作为 update 重放给 client | 加载运行资源 | 是 |
| <code>session/resume</code> | 恢复 session 和上下文，准备接收后续 prompt | 加载运行资源 | 否 |
| <code>session/close</code> | 取消进行中的工作，释放当前活动资源 | 关闭活动实例 | 否；通常不删除 transcript |
| <code>session/delete</code> | 从未来 list 中移除 session | provider-defined retention | 不适用 |

ACP 官方明确把 <code>session/list</code> 定义为 discovery mechanism only；列出 session 不会恢复或修改它。<code>cwd</code> 是可选的绝对路径过滤条件，cursor 是不透明分页 token。[ACP Session List](https://github.com/agentclientprotocol/agent-client-protocol/blob/main/docs/protocol/v1/session-list.mdx)

这正面回答了“同 cwd 下其他 session 能否统一”的问题：

- 可以列出同 cwd 下的多个 session；
- 每一个仍有自己的 sessionId；
- cwd 不能替代 sessionId；
- list 成功也不能证明 resume/load 一定成功；
- session 可能来自不同 client，但是否能恢复取决于 agent 的持久化与 capability。

### 2.3 Prompt turn

在 v1 中，<code>session/prompt</code> 是一个长生命周期 request：

1. client 发送 prompt；
2. agent 用 <code>session/update</code> 流式发送文本、thought、tool call、plan 等；
3. agent 可以反向发 permission request；
4. client 可以发送 <code>session/cancel</code>；
5. prompt request 最终返回 <code>stopReason</code>。

官方基础流程见 [Prompt Turn](https://github.com/agentclientprotocol/agent-client-protocol/blob/main/docs/protocol/v1/prompt-turn.mdx) 与 [Cancellation](https://github.com/agentclientprotocol/agent-client-protocol/blob/main/docs/protocol/v1/cancellation.mdx)。

这与 cc-stand 现有 <code>AgentSession.Send → Events → terminal event</code> 模型很接近，因此 adapter 映射并不困难。真正困难的是 session ownership、进程重连、durable run 状态和 provider-specific 边缘语义。

### 2.4 Permission 不是 sandbox

ACP permission request 允许 client 向用户展示 allow once、allow always、reject once、reject always 等选择，但这是控制面消息，不是安全边界本身。[ACP Tool Calls](https://github.com/agentclientprotocol/agent-client-protocol/blob/main/docs/protocol/v1/tool-calls.mdx)

如果 agent 在 bypass/yolo 模式下绕过 permission，ACP client 不会自动获得文件系统隔离。因此：

- cc-stand 仍需设置 provider-native sandbox/approval policy；
- ACP child process 的 cwd、env、PATH、MCP server 与附加目录必须受控；
- DingTalk 的 <code>send_policy</code> 与 ACP tool permission 完全是两层概念；
- execution agent 仍不能通过 ACP 绕过 bridge 直接发送钉钉消息。

## 3. “其他 Session”能否被接管：精确定义

### 3.1 可以接管的情况

以下情况通常可行：

- 另一个 IDE/CLI 创建的 session 已写入同一 provider store；
- cc-stand 使用同一账号/profile，并能通过 <code>session/list</code> 或已知 ID 找到它；
- session 已处于可恢复状态，或者 provider 支持从持久化 transcript 重建；
- 原来的前端可以退出，因为 logical session 与 UI process 已解耦；
- cc-stand 取得了唯一 writer lease。

Codex App Server 是最清晰的例子。它的 <code>thread/list</code> 支持 cwd、sourceKinds、archived 等过滤，并返回 runtime status；<code>thread/resume</code> 可以重新打开持久化 thread，后续 <code>turn/start</code> 继续追加。[Codex App Server](https://developers.openai.com/codex/app-server/)

Claude Agent SDK 也支持按 session ID resume/fork，并暴露本地 session 枚举与读取；跨 host 时则需要 SessionStore 或搬运 transcript。[Claude Agent SDK Sessions](https://code.claude.com/docs/en/agent-sdk/sessions)

Qoder CLI 原生支持 <code>qoder --acp</code>，是三者中最直接的 ACP agent。[Qoder ACP](https://docs.qoder.com/cli/acp)

### 3.2 不能直接接管的情况

ACP 不能神奇地“附着”到任意已经运行的终端进程。常见不可行场景：

- 打开的 CLI/TUI 没有暴露 ACP server；
- live context 只在原进程内存中，尚未持久化；
- 新 session 还没进行第一次 prompt，provider 尚未落盘；
- cc-stand 使用不同账号、home、配置 profile、容器或 host；
- session store 只有原进程能访问；
- provider 没实现 resume/load；
- session 正被另一个 client 写入，且 provider 没有冲突控制；
- 同 cwd 下有多个 session，但用户没有指定目标 ID。

<code>claude-agent-acp</code> 的实现很说明问题：它不是附着到现有 Claude TUI，而是在内部通过 Claude Agent SDK 建立 query stream；resume/load 是围绕持久化 session 做的。新 session 在第一次 prompt 落盘之前，另一 adapter 进程甚至可能无法恢复。[claude-agent-acp](https://github.com/agentclientprotocol/claude-agent-acp)

### 3.3 一个连接支持多 Session，不等于多 Client 可并发写同一 Session

ACP 允许一个连接承载多个 session；这解决的是 multiplexing，不是 ownership。

ACP v1 没有定义：

- 谁是某个 session 的唯一 owner；
- lease 如何续期；
- 两个 client 同时 prompt 的顺序；
- 一个 client crash 后另一个何时可接管；
- 正在运行的 turn 是否允许外部 prompt queue；
- 旧 owner 复活后的 fencing token；
- 跨进程 subscription / replay cursor；
- durable deadline、retry、watchdog 和 once-only terminal state。

因此对 cc-stand 来说，以下约束仍然必须成立：

> 同一个 provider-native session，同一时间只允许一个 cc-stand run；发现另一个活跃 owner 时应拒绝、排队、steer 或 fork，而不是并发 resume 后同时 prompt。

## 4. ACP v2 Draft 值得借鉴什么

ACP v2 的设计方向比 v1 更适合 daemon 与多 UI：

| v1 | v2 Draft |
|---|---|
| prompt request 长时间挂起，最后返回 stopReason | prompt 立即 ack，turn 状态通过 update 推进 |
| 文本等常以 chunk 方式流式追加 | message/tool/plan 以稳定 ID 做 upsert |
| load 与 resume 分离 | load 移除，resume 使用 replayFrom 控制回放 |
| modes 与 config options 并存 | modes 移除，统一 config options |
| client 可提供 fs / terminal | 工具执行向 MCP 收敛，terminal 更偏 agent-owned display |
| 基础方法与大量 optional capability | new/list/resume/close/prompt/cancel/update 进入更强 baseline |

官方仍明确把它标作 Draft。[ACP v2 Draft announcement](https://github.com/agentclientprotocol/agent-client-protocol/blob/main/docs/announcements/acp-v2-draft.mdx)

建议：

- 生产 wire：先固定 v1 stdio；
- cc-stand 内部状态：可以直接采用 v2 风格的 <code>running → requires_action → idle</code>；
- update 聚合：按 message/tool/plan ID 做幂等 upsert；
- adapter 边界：提前保留 replay mode 与 negotiated protocol version；
- v2 接入：必须 feature flag，并等规范与目标 agent 的实现稳定。

这能避免以后迁移时重写 bridge 状态机，又不会把 Draft 变成当前生产依赖。

## 5. SDK 深入比较

截至研究时点，ACP 的 SDK 生态已经覆盖 TypeScript、Rust、Python、Kotlin、Java；Go 主要依赖社区实现。

| SDK | 研究版本 | 官方性 | 传输/抽象 | 对 cc-stand 的判断 |
|---|---:|---|---|---|
| TypeScript | 1.4.0 | 官方 | typed builder、NDJSON、高阶 session helper、experimental v2/HTTP/WS | 功能成熟；作为 sidecar 会引入 Node |
| Rust | 2.0.0 | 官方 | Client/Agent/Proxy/Conductor、trace、polyfill、HTTP/SSE/WS、MCP | 协议工程最强；sidecar 复杂且不必要 |
| Python | 0.12.1 | 官方 | async base、Pydantic schema、stdio helper、contrib | 适合原型与测试，不宜给 Go 主产品加 runtime |
| Kotlin | 0.31.0 | 官方 | JVM 21、stdio/Ktor | 与现有栈不匹配 |
| Java | 0.16.1 | 官方 | Java 17、sync/Reactor/annotation | 与现有栈不匹配 |
| Go | 0.13.5 | 社区 | stdio、生成类型、基础 connection | 最接近嵌入需求，但规范同步和可靠性能力需要补强 |

### 5.1 TypeScript SDK

优点：

- client 与 agent 两侧 API 都完整；
- builder API 和 handler registration 清晰；
- high-level ActiveSession 可直接 prompt、读取 update、收集文本；
- v2 通过 experimental import 隔离；
- codex-acp、claude-agent-acp、acpx 都能提供真实使用样本。

注意：

- ActiveSession.dispose 只是取消本地 update routing，不代表发出 <code>session/close</code>；
- 进程、session、listener 的三层生命周期必须分开处理；
- 如果把它做成 sidecar，cc-stand 仍需在 Go 侧保留 registry、lease 和 result routing，不能把控制权交给 Node helper。

[TypeScript SDK](https://github.com/agentclientprotocol/typescript-sdk)

### 5.2 Rust SDK

优点：

- protocol proxy/conductor、trace viewer、test infrastructure 和 transport 支持最强；
- 对 ACP v1/v2、HTTP/SSE/WS、MCP/RMCP 的实验能力丰富；
- 适合做协议网关、调试器或高保证 reference implementation。

不适合当前 cc-stand 主路径的原因：

- 引入 Rust sidecar 增加构建、分发、进程监控和跨平台 packaging；
- cc-stand 已经是 Go daemon，真正缺的是窄 ACP v1 client，而不是另一套 orchestrator；
- Rust SDK 的 2.0.0 容易被误解成稳定 protocol v2，需要额外治理。

[Rust SDK](https://github.com/agentclientprotocol/rust-sdk)

### 5.3 Python / Kotlin / Java

这些官方 SDK 对其生态很有价值，但对 cc-stand 更适合作为：

- conformance fixture；
- adapter 行为参考；
- 测试时的 mock agent/client；
- 未来外部插件开发入口。

不建议把它们作为 cc-stand daemon 的主 ACP runtime，因为会为一个 stdio JSON-RPC client 引入不必要的语言运行时。

[Python SDK](https://github.com/agentclientprotocol/python-sdk) · [Kotlin SDK](https://github.com/agentclientprotocol/kotlin-sdk) · [Java SDK](https://github.com/agentclientprotocol/java-sdk)

### 5.4 社区 Go SDK

<code>github.com/coder/acp-go-sdk</code> 是最自然的 Go 起点，但还不能被当作完整 session manager。[acp-go-sdk](https://github.com/coder/acp-go-sdk)

静态检查得到的要点：

- 调用方创建并拥有 agent child process；
- transport 目前聚焦 stdio；
- context cancellation 会向 session/cancel 映射；
- 类型和接口覆盖稳定 v1 的核心 surface；
- 没有 durable registry、lease、queue owner、idle TTL、watchdog 或 crash recovery；
- 固定 notification queue 为 1024；
- Scanner 单条 JSON 上限为 10 MiB；
- 0.13.5 的 capability/type 分类落后于 2026 年中后期协议演进。

Go 侧有三条实现路线：

| 路线 | 优点 | 风险 |
|---|---|---|
| 固定并 fork 社区 Go SDK | 上线最快，类型现成 | 需要自己同步 schema、维护 patch |
| 从官方 schema 生成/手写最小 v1 client | 依赖小、边界清晰、完全控制 | 初期工作略多，需要 conformance harness |
| 使用 TS/Rust sidecar | 借成熟 SDK | 增加 runtime、IPC、部署和故障域 |

本研究推荐第二条，或者把第一条作为短期 spike：

> 为 cc-stand 实现一个只覆盖 v1 stdio 的窄客户端；如果复用 acp-go-sdk，固定 commit 并把它视为可替换 transport library，而不是 session ownership 的来源。

## 6. Codex：为什么不该为了统一而改走 ACP

Codex 有三层容易混淆：

1. Codex SDK：面向代码工作流的高阶库；
2. Codex App Server：深度集成协议，提供 thread、turn、approval、history、auth、stream；
3. codex-acp：把 ACP 映射到 App Server 的 adapter。

Codex App Server 已经提供：

- <code>thread/list</code>：cursor、cwd、sourceKinds、archived、runtime status 等；
- <code>thread/read</code>：不 resume 就可读历史；
- <code>thread/resume</code> / <code>thread/fork</code>；
- <code>thread/loaded/list</code>；
- <code>turn/start</code> / <code>turn/steer</code> / interrupt；
- approvals、item stream、usage、sandbox 与更多运行参数。

[Codex App Server 文档](https://developers.openai.com/codex/app-server/)

<code>codex-acp</code> 的映射大致为：

| ACP | Codex App Server |
|---|---|
| session/new | thread/start |
| session/list | thread/list |
| session/resume | thread/resume |
| session/load | thread/resume + thread/read + replay |
| session/prompt | turn/start + 等待 turn 结束 |
| session/cancel | turn/interrupt |
| session/close | interrupt active turn + thread/unsubscribe |
| session/delete | close + thread/archive |

Adapter 还必须维护 active prompt map、close fence、generation、steering queue 和 event mapping。[codex-acp source](https://github.com/agentclientprotocol/codex-acp/blob/main/src/CodexAcpServer.ts)

这带来两个关键结论：

- ACP 没有消除 Codex runtime complexity，只是把它包在 adapter 里；
- <code>session/delete</code> 映射为 archive，说明跨 provider “同名方法”仍不一定具有完全一致的物理语义。

cc-stand 已有原生 App Server session，并在 turn/start 前检查 active turn、用 turn ID 防止迟到 steer 误投。见本地 [appserver_session.go](../../../agent/codex/appserver_session.go#L508)。

因此建议：

- 保留直接 App Server backend；
- 在 cc-stand 上层统一 provider-neutral session catalog 和 lifecycle；
- 用 codex-acp 做协议对照/兼容测试，而不是替换生产 Codex adapter；
- ACP adapter 与 native Codex adapter可以共同实现一套新的 capability-oriented core interface。

## 7. Claude：ACP Adapter 的价值与限制

Claude Agent SDK 是 Claude Code agent loop 的库化形态，不是普通 Claude API client。官方文档支持：

- 捕获 session ID；
- resume 指定 session；
- fork session；
- 枚举、读取、重命名、tag 本地 session；
- 通过 SessionStore 在多 host 之间镜像 transcript。

[Claude Agent SDK Sessions](https://code.claude.com/docs/en/agent-sdk/sessions)

<code>claude-agent-acp</code> 在其上实现 ACP：

- list 通过 SDK 枚举 cwd 下 session；
- resume/load 传入 provider session ID；
- load 读取并重放历史；
- fork 使用 Agent SDK 的 forkSession；
- close 关闭 query/process/in-memory state；
- delete 调用 SDK 删除 session；
- query consumer、prompt queue、permission、subagent/background task 仍由 adapter 自己维护。

[claude-agent-acp source](https://github.com/agentclientprotocol/claude-agent-acp/blob/main/src/acp-agent.ts)

它的价值：

- 给 cc-stand 提供统一的 ACP surface；
- 比自己解析 Claude streaming JSON 更接近官方 Agent SDK；
- list/load/resume/fork 能力更容易进入统一 catalog；
- 可与其他 ACP agent 共用 client conformance tests。

它的限制：

- 增加 Node 22 与 adapter 进程；
- Agent SDK 受 Anthropic 商业条款约束，adapter 自身 Apache-2.0 不会改变底层服务条款；
- auth、settings、plugin/MCP、session store 的实际可见性仍取决于运行环境；
- live TUI 不是 ACP endpoint；恢复的是持久化 session，不是控制原终端 UI；
- 第一次 prompt 前 session 可能尚未持久化；
- 本机缺少 Claude Code，当前只能给出静态结论。

建议把 Claude ACP 作为第二阶段可选 provider，保留 native adapter 作为回退，等真实 L2/L3 验证后再决定默认路径。

## 8. Qoder：最适合做第一个 ACP Pilot

Qoder CLI 原生实现 ACP，通过：

~~~text
qoder --acp
~~~

以 stdio 运行。官方文档列出 tools、subagents、MCP、permissions、context compression、images、file/terminal integration，并复用 Qoder CLI 登录状态。[Qoder ACP](https://docs.qoder.com/cli/acp)

本机 Qoder CLI 1.1.28 的真实只读握手返回：

~~~json
{
  "protocolVersion": 1,
  "agentInfo": {
    "name": "qoder-cli",
    "version": "1.1.28"
  },
  "agentCapabilities": {
    "loadSession": true,
    "sessionCapabilities": {
      "additionalDirectories": {},
      "close": {},
      "delete": {},
      "fork": {},
      "list": {},
      "resume": {}
    }
  }
}
~~~

同一进程随后接受 <code>session/list</code>，当前 cc-stand worktree 返回空 sessions。这个结果证明 1.1.28 的 ACP v1 握手、capability negotiation 和 list 路径真实可用；由于目标 cwd 没有 session，本次不能宣称 resume/load 已被真实验证。测试没有调用 new、prompt、load、resume、close 或 delete。

对另行获取的 npm 发布包 <code>@qoder-ai/qodercli@1.1.32</code> 的静态检查进一步显示：

- 宣告 list/resume/load/close/delete/fork/additional directories 等 capability；
- list 按 cwd 读取已保存 transcript；
- resume/load 恢复 config/session；
- load 重放历史；
- close 取消当前 turn 并释放 session；
- 当前 list 实现未返回分页 cursor。

这里要区分两类能力：

- Qoder CLI ACP：统一 client ↔ agent 协议；
- Qoder Agent SDK：TypeScript/Python 侧直接管理 qodercli JSONL runtime。

Qoder SDK 文档还明确了一个重要限制：一个 qodercli 进程只有一个 live local runtime session；External SessionStore 只保存 transcript，不自动同步 auth、config、checkpoint、retention，而且同 session writer 需要调用方串行化。[Qoder Session Storage](https://docs.qoder.com/cli/sdk/session-storage)

这再次证明 ACP/session store 都不会替 cc-stand解决 writer ownership。

为什么建议先用 Qoder：

- 是 native ACP，不需要第三方 bridge；
- v1 stdio 与 cc-stand 进程模型吻合；
- 可以直接验证统一 adapter 的最小 surface；
- 不会干扰已成熟的 Codex App Server 路径；
- 已有真实握手基础，下一步可以在隔离 session 中覆盖 resume、load、cancel、permission 和 crash recovery。

## 9. GitHub 上类似的 Session 管理项目

### 9.1 acpx：最接近 cc-stand 设想的参考实现

<code>acpx</code> 是 headless ACP client 和 local session manager。它把 session 定义为：

> 一个本地 JSON record，加上活跃时持有 ACP connection 的唯一 queue owner process。

其 session scope、provider-native ID 与 runtime owner 是分开的：

- scope：agent command + absolute cwd + optional name；
- local record ID：acpx 自己的稳定 ID；
- agentSessionId：provider-native session ID；
- queue owner：当前唯一持有 live ACP connection 的进程。

它在 ACP 之外实现：

- Unix socket / Windows named pipe IPC；
- owner-only lock/socket 权限；
- random generation ID；
- heartbeat + PID probe；
- 300 秒默认 idle TTL；
- 同 session prompt queue；
- cancel grace；
- crash 后 resume → load → new fallback；
- soft close 与显式 prune。

[acpx Session design](https://github.com/openclaw/acpx/blob/main/docs/sessions.md)

这正是本研究最重要的对照证据：

> 如果 ACP 自己已经提供可靠 session ownership，acpx 就不需要再实现 queue owner、lock、heartbeat、generation 和 crash recovery；这些机制的存在说明 ACP 只提供调用协议。

cc-stand 已经有更强的 execution registry、durable deadline、lease、watchdog、result callback 和 terminal-state fencing，所以不建议把 acpx 嵌入为新的权威状态层。可以借鉴它的：

- provider-native ID 与 local ID 分离；
- queue owner；
- fencing generation；
- soft close；
- explicit import/export；
- crash reconnect capability order。

### 9.2 Kandev：ACP 上方仍有完整 Orchestrator

Kandev 是 self-hosted 多 agent 开发环境。它让所有 agent 通过 ACP 通信，同时自己管理 task、worktree、executor、SQLite、review 与 UI。[Kandev](https://github.com/kdlbs/kandev)

它支持 native ACP agent，也支持通过 adapter 接入 Codex、Claude 等。该架构与推荐的 cc-stand 分层高度一致：

~~~text
Kandev/cc-stand control plane
  ├── durable task/session registry
  ├── workspace/worktree
  ├── owner/lease/queue/recovery
  └── ACP provider connection
~~~

### 9.3 Gemini CLI：Native ACP 的测试参照

Gemini CLI 有原生 ACP 实现，可作为另一套真实 agent 的 conformance oracle。[Gemini CLI ACP](https://github.com/google-gemini/gemini-cli/blob/main/packages/cli/src/acp/README.md)

同时，公开 issue 中也出现过 load/history 行为回归。[Gemini CLI issue #27913](https://github.com/google-gemini/gemini-cli/issues/27913)

工程启示是：initialize 里声明 capability 只是必要条件，cc-stand 仍需对每个 provider/version 做实际的 list/load/resume/cancel/history 测试。

## 10. cc-stand 当前基础已经具备什么

cc-stand 现有接口已经非常接近 ACP 的抽象：

- <code>core.Agent.StartSession(ctx, sessionID)</code>：创建或恢复；
- <code>core.Agent.ListSessions</code>：发现；
- <code>AgentSession.Send</code>：prompt；
- <code>RespondPermission</code>：permission response；
- <code>Events</code>：session/update；
- <code>CurrentSessionID</code>：provider-native ID；
- <code>Alive / Close</code>：process/session lifecycle；
- 可选接口：interrupt、steer、name、usage、context usage 等。

见 [core/interfaces.go](../../../core/interfaces.go#L335) 与 [core/message.go](../../../core/message.go#L318)。

更关键的是，cc-stand 已经把 execution 的业务状态放在 agent adapter 之上：

- execution identity 当前为 <code>workspace + session_id</code>；
- record 保存 agent type、agent cwd、native session ID、status、runs、origin；
- 一个 session 同时只允许一个 run；
- resume/new/fork/ephemeral 有明确语义；
- durable deadline、child/watchdog/heartbeat lease、restart recovery、result callback 与 once-only terminal state 已有 owner。

见 [execution-workspace-sessions.md](../../execution-workspace-sessions.md#L58)。

因此不需要重建一套 acpx 式 session database。真正缺失的是：

1. provider-neutral 的 external session discovery；
2. 显式的 provider/runtime/store identity；
3. attachability 与 capability snapshot；
4. 把外部 native session 纳入现有 lease/run registry；
5. 一个 ACP v1 stdio adapter；
6. Web/CLI 上的“发现、接管、恢复、fork”控制面。

## 11. 推荐架构

### 11.1 分层

~~~mermaid
flowchart TD
    D[DingTalk / Web / CLI request] --> B[bridge execution control plane]
    B --> C[External Session Catalog]
    C --> L[cc-stand Registry + Lease + Run]
    L --> N[Provider-neutral Session Driver]
    N --> CA[Codex native App Server]
    N --> ACP[ACP v1 stdio client]
    N --> CL[Existing native Claude/Qoder fallback]
    ACP --> QA[Qoder native ACP]
    ACP --> CAA[Claude ACP adapter]
    ACP --> OA[Other native ACP agents]
    CA --> PS[(Provider session store)]
    QA --> PS
    CAA --> PS
~~~

权威边界：

- bridge：task/run/session ownership、deadline、recovery、approval、result routing；
- catalog：发现并展示 provider sessions，不自动取得所有权；
- driver：把统一操作映射为 provider-native 或 ACP；
- provider store：保存 transcript/thread；
- DingTalk send policy：始终由 bridge 独占。

### 11.2 Session Identity

仅使用 cwd 或仅使用 native session ID 都不够。推荐 identity：

~~~text
provider
+ runtime/store fingerprint
+ provider-native session ID
~~~

其中：

- provider：codex、qoder、claude 等；
- runtime/store fingerprint：host、account/profile、data-dir/session-store、agent command/config 的脱敏稳定指纹；
- native session ID：ACP sessionId、Codex threadId、Claude session ID 等；
- cwd：immutable metadata/filter，不进入全局唯一性的唯一依据；
- cc-stand execution session ID：继续作为产品侧稳定 ID，与 native ID 分离。

示例：

~~~text
cc-stand ID: exec-login-timeout-b7k2
provider: qoder
store fingerprint: macbook-pro / qoder-default / hash(...)
native session ID: 90e0...
cwd: /Users/me/repos/api
source: external-discovery
attachability: resumable
owner lease: none
~~~

这个设计可以正确表达：

- 同 cwd 有多个 session；
- 同一个 native ID 在不同 store/profile 中不应被误合并；
- 外部 session 被 cc-stand 接管后，仍保留原始来源；
- provider-native ID 可以在 adapter 重连后更新，而 cc-stand ID 保持稳定。

### 11.3 Capability-oriented Driver

不要把所有 provider 强行压成最低公共分母。建议增加类似以下能力模型：

~~~go
type SessionDescriptor struct {
    Provider          string
    RuntimeFingerprint string
    NativeID          string
    CWD               string
    Title             string
    UpdatedAt         time.Time
    Source            string
    State             string
    Capabilities      SessionCapabilities
}

type SessionDriver interface {
    Discover(ctx context.Context, filter SessionFilter) (Page, error)
    New(ctx context.Context, spec NewSessionSpec) (LiveSession, error)
    Attach(ctx context.Context, ref SessionRef, replay ReplayMode) (LiveSession, error)
}

type LiveSession interface {
    Prompt(ctx context.Context, input Input) (<-chan Update, error)
    Cancel(ctx context.Context) error
    Close(ctx context.Context) error
}
~~~

可选 capability 单独暴露：

- Delete；
- Fork；
- Steer；
- Rename；
- Usage；
- ContextUsage；
- ReadWithoutResume；
- AdditionalDirectories；
- SessionStoreExport/Import。

这样 Codex 可以保留 thread/read、steer、usage 等原生优势；Qoder/Claude ACP 只实现自己真实支持的部分。

### 11.4 接管流程

推荐状态流：

~~~text
discover
  → normalize provider/runtime/native identity
  → validate cwd and allowed roots
  → read capability snapshot
  → inspect provider runtime status
  → claim cc-stand lease with fencing generation
  → spawn/reuse provider process
  → initialize and re-check capabilities
  → resume preferred; load only when history replay is required
  → prompt
  → map updates/permissions into core.Event
  → persist run progress and native ID
  → terminal result
  → close/unsubscribe process resources
  → release lease
~~~

失败处理：

- list 不支持：允许用户输入已知 native ID，或只展示 cc-stand registry；
- resume 不支持但 load 支持：使用 load；
- resume/load 返回 unknown：标记 stale，不静默 new；
- agent process crash：在 deadline 内重启并 resume/load；
- active owner 存在：拒绝、排队、steer 或 fork，由明确策略决定；
- capability 与上次不同：暂停并要求重新评估，不沿用旧假设；
- cwd 不匹配：默认 fail closed，不能因 session ID 有效就越权；
- history replay 超大：有界处理，不能让单条 NDJSON 或 event queue 拖死 daemon。

特别建议：不要像通用 CLI 工具那样在 resume/load 失败后自动 new 并悄悄更新 native ID。对 cc-stand 来说，这会把用户以为的“继续原任务”变成无上下文的新任务，破坏审计语义。

### 11.5 Connection 与 Process 策略

ACP 支持一个连接多个 session，但第一阶段应优先正确性：

- 每个 live session 一个 ACP agent process，或至少一个 provider process 内严格 singleflight；
- 先验证取消、close、进程 crash、历史重放和 permission；
- 之后再考虑一个长期 ACP process multiplex 多 session；
- multiplex 时仍保持每 session queue/lease；
- 一个 provider process crash 会影响所有复用 session，必须评估 blast radius；
- adapter 内存状态不一定能仅凭 native ID完全恢复。

长期进程可以降低 spawn cost，但不应先于 ownership 正确性。

## 12. 建议的落地阶段

### Phase 0：协议探针与能力矩阵

先做只读/测试工具，不接入生产执行：

- 启动 ACP binary；
- initialize；
- 输出 capabilities；
- list 所有 session / 按 cwd list；
- 对选中测试 session 做 resume/load；
- prompt 一个无副作用请求；
- cancel、close；
- 记录 provider/version/OS/行为差异。

目标 agent：

- Qoder native ACP；
- Gemini native ACP，作为第二 reference；
- claude-agent-acp；
- codex-acp，只作对照；
- 自制 mock ACP agent。

### Phase 1：<code>agent/acp</code> v1 stdio Adapter

范围应窄：

- v1 stdio only；
- initialize + capability gate；
- new/list/resume/load/prompt/cancel/close；
- permission 与 update 映射；
- child process lifecycle；
- 有界 JSON line、event queue、stderr capture 与脱敏；
- context cancellation；
- 不实现 HTTP/WebSocket；
- 不实现 ACP v2。

第一个 production pilot 选择 Qoder，behind feature flag；现有 qoder adapter 保留 fallback。

### Phase 2：External Session Catalog

Bridge/API/Web 展示：

- provider；
- native session ID 的安全短格式；
- title；
- cwd；
- updatedAt；
- source；
- provider runtime status；
- cc-stand owner status；
- attachability；
- capability；
- 是否需要 replay；
- 同 cwd 冲突数量。

操作：

- 接管/恢复；
- fork 后接管；
- 只读历史；
- close；
- delete/archive 必须展示 provider-specific 语义；
- 不允许点击 session 行就直接发任务。

### Phase 3：Claude ACP 可选路径

- Node 22 sidecar；
- 真实登录/profile；
- list/resume/load/fork；
- 第一次 prompt 前 session 可见性；
- cancel grace；
- background task/subagent；
- SessionStore；
- 与原 Claude CLI transcript 的互操作；
- 保留 native adapter 回退。

### Phase 4：评估 ACP v2

只有在以下条件满足后推进：

- 规范不再 Draft 或目标 agent 形成稳定共同子集；
- SDK 的 v2 不再只放在 experimental feature；
- v1/v2 capability negotiation 有真实跨实现验证；
- replay、state update、MCP-only tool 路径有迁移测试。

内部可以更早采用 v2 风格状态，但 wire 不必提前切换。

## 13. 验证计划

这项改动影响 session 路由、并发、工具协议、权限与真实副作用，应按 cc-stand 规范至少视为 L2；一旦在真实 repo 执行写文件/命令或与 DingTalk 回投关联，属于 L3 风险面。参见 [agent-interaction-verification.md](../../agent-interaction-verification.md#L1)。

### L1：确定性协议与状态机

- initialize 版本/capability fixture；
- list pagination、cwd filtering、empty result；
- same cwd 返回两个以上 session，不误合并；
- load replay 去重；
- resume 无 replay；
- prompt update 顺序与 terminal stopReason；
- cancel 与 prompt response race；
- close 时 active turn；
- unknown/stale session；
- process exit、malformed JSON、oversized line；
- notification queue backpressure；
- stderr 脱敏；
- context cancellation；
- lease fencing generation；
- 两个 controller 同时 claim；
- deadline/restart/once-only terminal state；
- provider-specific delete/archive semantic；
- capability snapshot 改变后的 fail closed。

### L2：真实 Agent、无外部业务写入

每个 provider 至少验证：

1. 在同 cwd 创建两个 session；
2. 一个由原 CLI/IDE 创建，一个由 cc-stand/ACP 创建；
3. list 能区分二者；
4. 退出原前端后 resume；
5. 第一次 prompt 前后分别测试可见性；
6. load 后历史完整且不重复；
7. active turn 中 cancel；
8. permission round-trip；
9. agent crash 后恢复；
10. 一个 ACP connection 多 session；
11. 同 session 两个 client collision；
12. cwd/profile/data-dir 不同的隔离。

所有 DingTalk 写入使用 fake DWS，真实发送为 0。

### L3：隔离仓库真实副作用

在 disposable repo 和隔离账号/群中验证：

- 文件修改；
- command execution；
- sandbox 越界拒绝；
- permission approval/reject；
- cancel 后无迟到写；
- 两 controller collision 不产生双 turn；
- process crash 与续租；
- result 只回投一次；
- execution 不可直接调用 DWS send；
- bridge send_policy 仍是唯一发送裁决。

L3 需要单独授权，不能把本地 event 或 fake DWS 的 sent 当作真实收件方证据。

## 14. 安全与运维清单

- ACP child env 使用 allowlist，不继承不必要 secret；
- 不记录 auth output、PAT、cookies、MCP secret 或私有 prompt payload；
- cwd 与 additionalDirectories 必须绝对路径、规范化并校验允许根；
- 防 symlink/reparse point 越界；
- permission 不当作 sandbox；
- bypass/yolo 只能在隔离环境；
- 每个 provider process 有 pid/generation/lease；
- session/native ID 允许记录，但 UI 与日志可使用短格式；
- runtime/store fingerprint 使用脱敏 hash，不持久化 token；
- session/delete 在 UI 明确显示 archive/soft-delete/hard-delete 的 provider 语义；
- load replay 有字节、事件数和时间预算；
- stdout 只解析协议，stderr 独立收集；
- process close 有 grace + bounded kill；
- multiplex 多 session 时计算故障影响面；
- adapter update 需要 version pin 与兼容矩阵。

## 15. 对 cc-stand 的最终建议

### 应做

1. 把 ACP 定位为新的 provider adapter，而不是替换 bridge。
2. 新增 external session catalog，按 provider/runtime/native ID 标识。
3. cwd 只作为过滤与安全 metadata，不作为 session identity。
4. 外部 session 接管必须进入现有 execution registry 和 lease。
5. Qoder native ACP 作为第一个 pilot。
6. Codex 保留原生 App Server。
7. Claude ACP 作为可选第二阶段，并保留 native fallback。
8. 先 v1 stdio，内部采用 v2 风格状态，暂不依赖 v2 Draft。
9. 对每个 provider/version 做真实 conformance，而不是只信 capability。
10. 实现前创建 <code>docs/acp-external-session-design.md</code>，并同步更新 execution session 与 verification 文档。

### 不应做

1. 不按 cwd 自动选“最近 session”并直接执行。
2. 不把“一个连接多 session”理解成“多 client 可安全并发写一个 session”。
3. 不尝试附着任意正在运行的 CLI/TUI 进程。
4. 不在 resume/load 失败时静默新建 session。
5. 不让 ACP adapter 持有 cc-stand 的业务 registry 权威。
6. 不把 permission request 当作 sandbox。
7. 不为了协议表面统一，把 Codex 从丰富的 App Server 降级到 ACP wrapper。
8. 不在第一阶段引入 ACP HTTP/WebSocket 或 v2 Draft。
9. 不复制 acpx 的整套 registry；只借鉴它的 queue owner 与 lease 设计。
10. 不允许 execution ACP agent 绕过 bridge 发送钉钉消息。

## 最后回答最初的问题

“既然都是 session，为什么不能统一？”

可以统一，但要统一的是操作模型，不是把所有 session 当成同一种存储对象：

- <strong>可以统一</strong>：发现、创建、恢复、发 prompt、流式更新、权限、取消、关闭；
- <strong>不能天然统一</strong>：session 的存储位置、账号可见性、fork/steer、delete 语义、历史重放、运行状态、并发所有权；
- <strong>必须由 cc-stand 统一</strong>：产品侧 ID、workspace、lease、queue、deadline、watchdog、恢复、审计、结果回投和 DingTalk send policy。

因此最终架构应是：

> cc-stand 管任务和 session 所有权；ACP 管与支持 ACP 的 agent 通信；原生协议保留 provider 的高级能力。

这条路线既能让 cc-stand 对“别的 session”发起任务，又不会因为同 cwd、跨进程 resume 或多客户端竞争而破坏现有 execution 的可靠性。
