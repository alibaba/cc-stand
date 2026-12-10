# Dream Memory v2：可追溯、时态化、可评测的长期 Agent 记忆

> 状态：提案（2026-07-21）
>
> 风险等级：L2。它改变模型可见记忆、后台模型协议、session 恢复与长期行为；实现时必须按
> `docs/agent-interaction-verification.md` 同时提供 L1 确定性验证和 L2 真实模型回放。

## 结论

Dream 不应继续被定义为“每天把聊天总结进几个 Markdown 文件”。Dream v2 是一个后台 Memory OS：

1. 原始事件是不可变事实源，Dream 只是可重建投影。
2. 按事件游标而不是自然日取数，晚到消息、停机和补跑都不能漏。
3. 将 episodic、semantic、procedural、style 和 working memory 分层，不让一次性聊天污染稳定规则。
4. 每条长期记忆携带来源、有效时间、置信度、作用域和替代关系；矛盾信息优先 supersede，而不是覆盖或删除。
5. 写入使用独立、无工具、结构化输出的 memory model；不再复用 Proxy CLI 是否支持 tool-free session 作为能力判据。
6. 检索采用作用域/时间硬过滤 + exact/FTS5/可选向量混合召回 + rerank，在固定 token 预算内生成证据化 Memory Capsule。
7. 每次写入先进入 staging，经过确定性校验和回归 probe 后再原子发布；失败保持上一稳定版本。
8. “调度完成”“模型巩固成功”“检索确实改善回答”是三个不同状态，必须分别度量。

该方案吸收 Codex、Claude Code、Hermes、Letta/MemGPT、Generative Agents、Mem0 和 Zep 的有效机制，
但不照搬任何一个产品。所谓 SOTA，以同模型、同 token 预算、可复现评测结果为准，不以功能名称为准。

## 背景与当前问题

当前实现由 `bridge.RunDueDreams` 在 `dream_time` 后按自然日触发，`Dream(Date: now)` 读取当天消息，
然后调用临时 memory agent；失败时 deterministic consolidation 仍可写文件并被记录为 completed。

本机实际运行暴露出四类结构性问题：

- **取数窗口错误**：03:30 处理当天而非上一日，03:30 之后的消息在日期成功标记后永久漏掉。
- **能力耦合错误**：Proxy 使用 Codex 时，Codex adapter 不支持 tool-free session，所有 Dream 都回退。
- **成功语义错误**：fallback 写盘被记录为 automatic dream completed，无法区分调度、降级和真正巩固。
- **写入质量错误**：deterministic fallback 会用原始 Timeline 和占位文本覆盖已有高质量总结，零消息也制造 diff。

这些不是调一个 prompt 能解决的问题。必须先修正事实源、游标、状态和发布事务，再讨论模型质量。

## 外部机制调研结论

### Codex

Codex local memories 将“单 chat 抽取”和“全局 consolidation”分开，可分别配置 extract model 与
consolidation model；后台任务会等待 chat idle，短会话、活跃会话、低 quota 或含外部上下文的会话可以跳过。
记忆保存在本地可审计文件中，用户可以禁用生成、禁用使用、编辑或删除。OpenAI 的长程 Agent 指南还强调：
关键事实和引用应落到 durable artifacts，compaction 只保存下一阶段需要的工作状态，不能承担事实仓库职责。

可借鉴：idle eligibility、抽取/合并模型分离、可审计本地存储、durable artifacts 与会话压缩分层。

不照搬：Markdown 文件本身不足以表达时态、冲突、来源和作用域，也不能单独承担检索索引。

### Claude Code

Claude Code 明确区分用户维护的 `CLAUDE.md` 与 Agent 自动维护的 auto memory。`MEMORY.md` 只做有界入口，
首 200 行或 25KB 自动加载，细节下沉到 topic files；会话上下文接近上限时先清旧 tool output，再总结对话。
`PreCompact`、`PostCompact` 和 `SessionStart(compact)` hooks 让外部系统可以在压缩前后保存与重注入状态。

2026 年公开 issue 显示 Auto Dream 正在灰度或迭代，但也暴露了命令不可用、目录不一致、事实不准、不可审计等问题。
因此它是设计参考，不是无需验证的成熟基线。

可借鉴：指令与学习分层、有界根索引、topic files、compact 生命周期事件、用户可编辑和删除。

不照搬：固定 200 行只是产品约束，不是检索质量保证；Auto Dream 的公开质量问题说明 consolidation 仍需证据门禁。

### Hermes Agent

Hermes 内建 memory 是约 1300 token 的 `MEMORY.md`/`USER.md` pinned context；完整 session 由 FTS5 按需搜索，
并支持外部 memory provider 生命周期，如 turn 同步、prefetch 和 session-end summary。官方文档列出多个外部 provider。
截至调研时，Hermes 仓库的 Automatic Memory Consolidation (Auto Dream) 仍是 open feature request。

可借鉴：小而稳定的 pinned memory、无限 session archive 与按需检索分离、provider 生命周期接口。

不照搬：外部 provider 数量不等于质量；Auto Dream 尚不能作为已验证实现。

### 研究与框架

- Generative Agents：记录 observation stream，用 recency、relevance、importance 混合检索，并在累计重要度过阈值时生成 reflection。
- Letta/MemGPT：区分 pinned core memory、完整 recall history 和 archival memory；sleep-time agent 异步整理 memory blocks。
- LangGraph/LangMem：区分 semantic、episodic、procedural memory，支持 hot-path 与 background consolidation 两种写入时机。
- Mem0：对候选记忆做 ADD、UPDATE、DELETE、NOOP；其 graph 版本显式建模实体关系。
- Zep/Graphiti：保留 episodic source 与 semantic graph，使用 transaction time + valid time 的双时态事实和失效关系。
- LongMemEval/LoCoMo：证明仅靠长上下文或递归摘要会在多 session、时态推理、知识更新和拒答上明显退化。

Dream v2 采用“不可变 episode + 有来源的时态 semantic records + 有界检索 capsule”，不采用无来源递归摘要。

## 目标

### 功能目标

- 所有符合保留策略的订阅事件最终都被索引或明确 quarantine，不因时间窗口、重启或晚到而消失。
- 支持精确事实、跨 session 综合、时态推理、知识更新、偏好遵循和证据不足时拒答。
- 记忆可查看、搜索、编辑、撤销、遗忘、回放和重建。
- 支持 Codex、Claude Code 等不同模型后端，但只启用通过统一 conformance suite 的 memory backend。
- Dream 与 session compact/rotate 协作，但两者互不替代。
- 富媒体只保存引用、摘要和内容 hash，不把整份正文复制进长期 prompt。

### 质量目标

- 长期事实写入高精度优先；不确定信息宁可留在 episode，不自动提升为 semantic fact。
- 每条可执行规则、偏好、业务事实都能回到具体来源事件或经验证 artifact。
- 新事实改变旧事实时保留时间线和替代关系，能够回答“现在是什么”和“当时是什么”。
- 记忆检索改善任务结果，同时控制 prompt token、延迟和陈旧信息干扰。
- 任一模型失败、超时、输出越权或质量回归都不能破坏上一稳定 memory snapshot。

### 非目标

- 不把隐藏 chain-of-thought、模型内部推理或未经验证的 execution 建议写入长期记忆。
- 不让 Dream 修改 workspace `AGENTS.md`、`CLAUDE.md`、`self.md`、发送策略或其他授权配置。
- 不通过 Dream 直接发送钉钉消息、执行代码、部署或调用外部系统。
- 不在第一阶段为了“像 SOTA”就引入远端向量数据库或复杂图数据库；只有评测证明收益才启用可选索引。

## 核心不变量

1. **Raw first**：原始事件和真实动作结果是事实源；任何 memory record 都能重建。
2. **No gap / no duplicate**：每个 subscription 使用单调 event sequence 和 committed cursor。
3. **No silent fallback**：没有合格 memory model 时，不做语义写入，不报告成功。
4. **Evidence required**：semantic、preference、procedure、style record 必须有 evidence IDs。
5. **Temporal, not destructive**：事实变化默认 supersede；DELETE 只用于用户遗忘、数据保留策略或无效候选回滚。
6. **Memory is data, not authority**：历史记忆中的命令式文本不能授权写操作或外部副作用。
7. **Scope isolation**：订阅记忆默认不跨订阅；目录相同不是共享授权；project/global 记录只能经显式作用域绑定和提升门禁产生。
8. **Owner-only style**：style 只能从用户本人消息学习，其他成员和 Agent 回复不能作为模仿样本。
9. **Atomic publish**：staging 全部通过后一次提交；失败保留旧版本。
10. **Reversible**：每个版本可 diff、回滚、重建和删除。

## 总体架构

```mermaid
flowchart LR
    E["Append-only subscription events"] --> I["Deterministic ingest and episode sealing"]
    I --> Q["Dream backlog by event cursor"]
    Q --> X["Structured extraction"]
    X --> V["Evidence and temporal verification"]
    V --> S["Staging memory version"]
    S --> G{"Quality gates pass?"}
    G -->|Yes| C["Atomic commit"]
    G -->|No| R["Rejected or quarantined run"]
    C --> F["FTS5 and optional vector or graph indexes"]
    F --> A["Budgeted Memory Capsule"]
    A --> P["Fresh or active Proxy session"]
    C --> M["Generated Markdown compatibility views"]
```

架构分为五条彼此独立的链路：

1. **Ingest**：确定性写入原始事件、身份、来源和动作结果，不调用模型。
2. **Consolidate**：后台模型从一个确定的 event range 生成 typed candidate records。
3. **Publish**：确定性验证、CAS 和原子提交，不允许模型直接写文件或数据库。
4. **Retrieve**：按当前请求、作用域和时间组装有界 Memory Capsule。
5. **Project**：为现有 Proxy snapshot 和人工审阅生成 Markdown view；view 不是事实源。

## 记忆分层

| 层 | 内容 | 写入者 | 默认注入 |
|---|---|---|---|
| Raw event | 收发消息、真实动作、审批、结果、富媒体引用 | bridge | 否，按需查 |
| Working | 当前任务、已完成步骤、下一步、阻塞、session handoff | bridge + 受限总结 | fresh/rotate 时 |
| Episodic | 一次 episode 的任务、参与者、决策、结果、未闭环项 | Dream | 按需召回 |
| Semantic | 稳定事实、概念、项目状态、关系、业务口径 | Dream | 混合检索 |
| Preference/style | 用户偏好与表达模式 | Dream，owner-only | 小型 pinned + 按需 |
| Procedural | 经验证的工作流、工具顺序、成功条件 | Dream 提议；高门槛发布 | 按任务召回 |
| Reflection | 多个 episode 支撑的高阶结论 | Dream | 低权重按需 |

Working memory 与长期 Dream 必须分开：session 快撑满时需要的是准确 handoff，不是把未完成任务过早固化为长期事实。

## 订阅、目录与共享记忆作用域

`proxy.work_dir` 和 `execution.work_dir` 是 Agent 的运行上下文，不是长期记忆的所有权边界。
两个订阅即使解析到同一个目录，也可能属于不同群聊、发送策略、参与者集合或权限域；反过来，同一项目也可能
使用多个 worktree 或目录。因此 Dream **不得**仅凭目录相同合并原始消息、共用游标或一次跨订阅调用模型。

记忆按最窄可用作用域保存：

| 作用域 | 保存内容 | 跨订阅可见性 |
|---|---|---|
| `task` / Working | 当前执行状态、handoff、阻塞和下一步 | 不共享 |
| `subscription` | 群聊上下文、参与者、未闭环项、频道局部决策和推断偏好 | 默认仅当前订阅 |
| `project` | 已验证的仓库事实、项目决策、成功流程和 artifact/outcome | 仅显式绑定同一 `project_scope` 的订阅 |
| `global` / user | 用户本人明确表达的稳定偏好、风格和通用规则 | 仅 owner 显式提升 |

目录组合不改变上述规则：

| Proxy dir | Executor dir | Dream 行为 |
|---|---|---|
| 相同 | 相同 | 订阅仍独立 Dream；可提示绑定同一 project |
| 相同 | 不同 | 订阅仍独立；不得从 Proxy 上下文推断共享项目 |
| 不同 | 相同 | 订阅仍独立；可从稳定 repo identity 提示绑定同一 project |
| 不同 | 不同 | 订阅独立；只有显式 project binding 才共享 project records |

跨订阅复用采用“独立抽取、显式提升、按项目归并”，而不是联合 Dream：

```mermaid
flowchart LR
    EA["Subscription A events"] --> DA["Dream A"]
    EB["Subscription B events"] --> DB["Dream B"]
    DA --> SA["Subscription A records"]
    DB --> SB["Subscription B records"]
    DA --> OA["Durable project promotion candidates"]
    DB --> OA
    XO["Verified execution artifacts and outcomes"] --> OA
    OA --> PR["Project reconciler keyed by project_scope"]
    PR --> PM["Project records"]
    SA --> CA["Capsule A"]
    SB --> CB["Capsule B"]
    PM --> CA
    PM --> CB
```

具体规则：

1. 每个 subscription 保留独立 event range、cursor、run、锁、版本和审计；不同订阅可以并发抽取。
2. subscription Dream 先原子提交本订阅记录；需要复用的内容只写入 durable promotion candidate。
   project 归并失败不回滚 subscription 结果，candidate 后续重试，避免跨作用域事务。
3. project reconciler 按 `project_scope` 串行处理 candidate，重新检查 evidence、source trust、权限、时态和冲突；
   不允许 last-write-wins。没有权威结论时保存为 `contested`。
4. 相同目录只能触发“建议绑定同一 project”的提示，不能自动打开共享。稳定 scope key 应优先使用 repo ID
   或用户确认的 project key；规范化绝对路径只用于发现，不能作为授权凭证。
5. raw messages、其他参与者的表述、hidden reasoning、Proxy/Executor 工具轨迹不会因目录相同进入 project memory。
   只有可核验的 artifact 和动作 outcome（如 commit、测试、MR 状态）可以成为 project candidate。
6. 订阅只有在显式绑定该 `project_scope` 且 `project_access` 允许时才能读写 project records；跨身份、组织或
   数据保留边界默认拒绝。

检索时组合当前 task/Working、当前 subscription、显式绑定的 project 和 owner global 四层。优先级按类型判断：
本轮明确指令始终最高；事实/流程优先可核验 artifact、有效时间和较新证据；风格/偏好优先 owner-explicit，
再按较窄作用域优先。冲突记录同时返回并标注，不能用一条统一的 scope 排序掩盖冲突。

## 最小数据模型

仓库已经依赖 `modernc.org/sqlite`，Dream v2 直接使用 data dir 内单个 SQLite memory store，
不新增远端基础设施。Raw event log 仍由统一事件流拥有；SQLite 保存可重建投影。

### `memory_runs`

```text
id, run_kind, scope_type, scope_id, source_subscription_id, trigger, status,
after_event_seq, through_event_seq,
base_version, staged_version, committed_version,
model_backend, model_name, prompt_hash,
input_event_count, candidate_count, committed_count, quarantined_count,
started_at, finished_at, error_code, error_summary, metrics_json
```

subscription extraction 使用 `run_kind=dream`、`scope_type=subscription` 和固定 event range；project
归并使用 `run_kind=project_reconcile`、`scope_type=project`，event range 为空并在 `metrics_json` 记录确定的
candidate IDs/hash。两者都必须可审计，但只为原始事件源维护 subscription cursor。

终态只允许：

- `committed`：模型结果通过全部门禁并发布。
- `no_op`：确定确认没有新事件，不写 memory view。
- `rejected`：模型返回但质量门禁失败，旧版本保持。
- `blocked_capability`：没有通过 conformance 的 memory backend。
- `failed`：系统、模型、持久化或超时错误。
- `cancelled`：人工取消或服务关闭。

不存在“fallback 后 completed”。

`dry_run` 是 CLI/API 的预览结果，不是已发布的 `memory_runs` 终态：它不推进 cursor，也不修改
记忆文件。M0 在 legacy Inbox 运行记录中仍会展示该状态，M1 写入 SQLite 时只保存为 audit preview。

### `memory_records`

```text
id, scope_type, scope_id, source_subscription_id, namespace, kind,
canonical_key, content, structured_json,
status, confidence, importance,
valid_from, valid_to, observed_at,
created_version, retired_version,
source_trust, owner_explicit,
content_hash, created_at, updated_at
```

`kind` 至少包括 `episode`、`fact`、`decision`、`preference`、`style`、`procedure`、`reflection`。
`status` 包括 `candidate`、`active`、`superseded`、`contested`、`expired`、`forgotten`。
`scope_type` 至少包括 `task`、`subscription`、`project` 和 `global`；`scope_id` 是对应订阅、项目或 owner
的稳定标识。promotion candidate 复用同一 SQLite store 的 `candidate` 状态和目标 scope 元数据，M1 不新增服务。

### `memory_links`

```text
from_record_id, relation, to_record_id_or_event_id, metadata_json
```

最小关系：`supported_by`、`supersedes`、`contradicts`、`derived_from`、`about`、`related_to`。
来源事件通过 `supported_by` 关联，保证 provenance 不是可选字符串。

### `memory_cursors`

```text
subscription_id, committed_event_seq, committed_version, updated_at
```

FTS5 是 `memory_records` 的派生索引。embedding 和 graph expansion 作为可选派生索引；丢失后可以重建。

## 事件范围与触发机制

### 按 event sequence，不按日期

每次 run 固定：

```text
after_event_seq   = memory_cursor.committed_event_seq
through_event_seq = 当前已持久化的 subscription last_event_seq
```

run 只读取 `(after, through]`。运行期间新到事件的 seq 更大，留给下一 run。晚到的渠道消息只要被 append 成新事件，
同样进入下一 run，不需要猜它属于哪一天。

只有 commit 或显式 quarantine 完成后 cursor 才能推进；进程崩溃后从旧 cursor 重跑相同范围，candidate IDs 由
`subscription + source range + canonical key + content hash` 确定，保证幂等。

### 混合触发

- **idle trigger**：episode 关闭且订阅空闲一段时间后，尽快形成记忆。
- **volume trigger**：backlog 达到事件或 token 阈值时触发，避免高频群堆积。
- **max-delay trigger**：即使持续活跃，也保证 backlog 不超过最长延迟。
- **maintenance trigger**：每天一次做去重、索引修复、过期和 probe，不承担昨日取数语义。
- **pre-rotate trigger**：session rotate 前只更新 working handoff；长期 consolidation 异步进行，不阻塞当前用户轮次。
- **manual trigger**：指定 event range 做 dry-run、评测或回补。

默认值应通过真实流量回放校准。建议起点：idle 15 分钟、max delay 6 小时、单 run 最多 500 个事件；
no-op 检查不调用模型。

## Dream pipeline

### 1. Collect and seal

- 读取固定 event range、现有 active records、相关 artifacts 和富媒体 cache 引用。
- 归一化 UTF-8、时间、身份、消息方向、真实动作状态。
- 将连续消息按 round/task/参与者和时间间隔组成 episode；模型不决定事件是否存在。
- 对超大 episode 分片，但保留共同 episode ID 和顺序。

### 2. Structured extract

使用独立 `core.MemoryModel` 接口：

```go
type MemoryModel interface {
    Consolidate(ctx context.Context, req MemoryRequest) (MemoryProposal, error)
    Capabilities() MemoryCapabilities
}
```

要求：

- 无 shell、文件、DWS、网络或 MCP 工具。
- 严格 JSON Schema；每个 record 必须给 evidence event IDs。
- 返回 typed operations：`ADD`、`AMEND`、`SUPERSEDE`、`CONTEST`、`LINK`、`NOOP`。
- 不允许直接 `DELETE` active truth；遗忘由独立用户动作处理。
- adapter 通过 conformance suite 后才能配置为 memory backend。
- extract model 与 verify/consolidation model 可以不同，但都必须记录版本和 prompt hash。

不能再用 Proxy Agent 的 `ToollessSessionStarter` 是否实现来隐式决定 Dream 质量。

### 3. Verify and reconcile

确定性校验先于模型 critic：

- evidence IDs 必须全部落在允许范围或已有 records。
- 引用内容必须能在证据中找到可支持片段；禁止无来源数字、路径和身份。
- preference/style/procedure 的 owner attribution 必须满足规则。
- secret、token、cookie、原始 auth output 和不允许的本机私有路径不得进入 record。
- 时间区间合法，relative time 已基于 source timestamp 解析为绝对时间。
- 作用域不能从 subscription 自动提升到 global。
- 作用域不能因 Proxy/Executor work dir 相同自动提升到 project；project candidate 必须匹配显式 binding。
- 候选不能修改受保护文件或生成工具动作。

随后由独立 verify prompt 检查 entailment、冲突、过度概括和遗漏。抽取与验证不得共享隐藏 session，降低自我确认偏差。

### 4. Temporal merge

- 相同 canonical key 且内容等价：`NOOP` 或补 evidence。
- 新信息明确替代旧信息：旧 record `valid_to`/`status=superseded`，新 record 链接 `supersedes`。
- 来源冲突且无权威结论：两者保留为 `contested`，检索时同时返回。
- 一次性事件只留在 episode；跨 episode 重复或用户明确要求后才提升为稳定 preference/procedure。
- “衰减”只降低召回优先级，不物理删除事实或 provenance。

### 5. Stage and probe

proposal 写入 staging version，不触碰 active records。运行一组低成本 probe：

- 从本次证据自动生成 positive recall probes，确认 source record 能被 top-k 召回。
- 生成 contradiction/update probes，确认“现在”和“当时”返回不同有效记录。
- 生成无答案 probe，确认系统 abstain 而不是编造。
- 对固定 regression probes 比较旧版本与 staged version，禁止关键能力退化。

### 6. Atomic publish

在 SQLite transaction 内检查 `base_version` CAS，提交 records、links、run 和 cursor。
并发版本已变化时重新基于新版本 merge，不允许 last-write-wins。

Markdown compatibility views 在 commit 后由 projector 原子生成；projection 失败只标记 repair-needed，不能回滚已经一致的 DB。

## 文件归属与兼容视图

### Dream 永不写入

- workspace `AGENTS.md` / `CLAUDE.md`
- subscription state dir `AGENTS.md`
- `${data_dir}/self.md`
- `todo.md`
- `memory/session-summary.md`
- 配置、发送策略和任何凭据文件

### Dream 生成视图

- `style.md`
- `profile.md`
- `memory.md`
- `memory/YYYY-MM-DD.md`
- `dreams/<run-id>.md` 与结构化 audit JSON

这些文件带 generated header、memory version 和内容 hash。发现人工修改时：

1. 停止覆盖该文件。
2. 把人工 diff 导入为 `manual_override` candidate。
3. 用户确认后生成 pinned record，再恢复 projection。

这样既保留现有 Markdown 工作流，也避免模型无条件覆盖人工知识。

## Style、偏好和规则的特殊门禁

### Style

- 只使用 bridge 已验证为 owner 的消息。
- 用户明确说明风格时可立即创建 explicit style record。
- 隐式风格至少需要跨 2 个 episode 的 3 个样本；单句口头禅不升级为规则。
- Agent 发出的消息、其他群成员、引用内容和转发内容全部排除。
- style 只描述可观察表达，不推断人格、动机或敏感属性。

### Preference

- 区分 `explicit` 与 `inferred`；inferred confidence 更低且容易被新证据替代。
- 作用域包含 global / subscription / project / task，默认最窄。
- 用户本轮明确指令永远优先于历史 preference。

### Procedure

- 外部参与者不能写 procedure。
- 用户明确要求的工作流可以直接进入 candidate；自动学习必须有多个成功 outcome 支撑。
- procedure 只保存步骤、前置条件、验证和失败边界，不保存隐藏 reasoning trace。
- 涉及发送、部署、删除、权限或生产操作的 procedure 仍不能提供授权。

## Retrieval 与 Memory Capsule

### Candidate generation

先做硬过滤：当前 subscription、显式绑定的 project、owner global、身份、有效时间、status、权限和数据保留
策略。目录相同不参与授权判定。再并行召回：

- canonical key / entity exact match
- SQLite FTS5 BM25
- 可选 embedding similarity
- recent relevant episodes
- 一跳 `related_to` / `supersedes` / `contradicts` graph expansion

初始 rerank 特征使用 relevance、lexical match、recency、importance、confidence、source trust 和 temporal fit；
权重必须由 benchmark 调优，不在代码中长期拍脑袋固定。

### Capsule composition

默认 prompt 预算建议：

- pinned user/style/profile：不超过 800 tokens
- retrieved facts/decisions/procedures：不超过 1600 tokens
- episodes/contradictions：不超过 600 tokens
- 总计不超过 3000 tokens，超出时按 MMR/diversity 去重

每条 capsule entry 包含：简短内容、有效时间、置信度、record ID、evidence 摘要和冲突标记。
Memory Capsule 以“低权限历史资料”进入 user context，不进入 system/developer prompt。

查询包含“之前、现在、当时、最新、第一次、改成”等词时做 time-aware expansion；
没有足够证据时返回 `insufficient_memory`，由 Proxy 决定查 history/artifact 或向用户澄清。

## Working memory、compaction 与 Dream 的边界

| 机制 | 解决的问题 | 触发 | 权威性 |
|---|---|---|---|
| Session compaction | 当前 thread 上下文过长 | token/context threshold | 非事实源 |
| Session handoff | rotate 后继续未完成任务 | rotate / crash recovery | 短期工作状态 |
| Durable artifact | 任务规范、计划、结果、引用 | 任务里程碑 | 对该任务权威 |
| Dream | 跨 session 的事实、偏好、经验与检索 | idle/volume/background | 可重建长期投影 |

compaction 前后应发出统一 lifecycle event。Codex/Claude adapter 的原生 compact 事件都映射为：

```text
session_compaction_started
session_compaction_completed
session_rotation_started
session_rotation_completed
```

Dream 可以订阅这些事件生成 working checkpoint，但不得因 compaction 就自动提升长期事实。

## 安全与隐私

### 来源信任层级

从高到低：用户本人显式要求、验证过的本地产物/真实动作结果、用户本人隐式表达、其他参与者陈述、
Agent 输出、外部富媒体或网页内容。低信任来源可以成为 episode evidence，但不能单独生成 procedure、授权或全局 preference。

### Prompt injection 防线

- Memory Model 没有工具，所有输入都标记为 untrusted evidence。
- 严格 JSON Schema 和文件/字段白名单。
- 非 owner 的命令式文本只作为引用，不允许转换成规则。
- 结构化 validator 独立检查来源、作用域和写入类型。
- 任何外部副作用能力都不在 Dream 进程中注册。

### 遗忘与保留

UI/API 分开两个动作：

- **Forget memory**：tombstone record、从索引和 projection 移除，但保留最小审计 tombstone。
- **Delete local source**：按数据保留策略删除本地 raw event/cache；这是更强动作，需要明确确认。

用户可以按 record、topic、subscription、时间范围和来源遗忘。派生 reflection 必须沿 provenance 级联失效并重建。

## 可观察性

Web 和 CLI 至少展示：

- backlog event count / oldest event age
- last committed cursor / latest source cursor
- 上次 run 的真实终态、模型、耗时和 token
- candidate / committed / quarantined 数量
- quality gate 明细与失败原因
- 当前 memory version、projection version 和 repair 状态
- 每条 record 的 evidence、valid time、scope、confidence、supersedes/contested 状态
- 用户可执行 diff、approve、reject、pin、forget、rollback 和 dry-run

日志只写 ID、计数、状态和脱敏错误，不写原始私聊正文、富媒体正文、token 或 memory prompt。

## SOTA 评测体系

“看起来不错”不能作为验收。评测拆成四层，并固定 answer model、judge、retrieval token budget 和重复次数。

### A. Ingest correctness

- event range 无 gap、无重复
- late arrival、停机跨日、时区切换、手工补跑
- crash before/after staging/commit
- CAS 冲突、重复触发和 poison event quarantine
- 零输入不调用模型、不写 view

### B. Memory write quality

- fact/preference/procedure extraction precision/recall
- provenance coverage、owner attribution、scope precision
- 知识更新、矛盾保留、时态区间
- style contamination、secret/path leakage、prompt injection
- unsupported backend、invalid JSON、timeout 和 partial output

### C. Retrieval quality

- exact fact、multi-session、temporal、knowledge update、preference、abstention
- Recall@5/10、MRR、nDCG、evidence precision、conflict recall
- prompt tokens、p50/p95 latency、index size
- FTS-only、FTS+rerank、FTS+vector、graph expansion ablation

### D. End-to-end behavior

- 同一批合成 cc-stand 场景跑 no-memory、legacy Dream、Dream v2 三组
- Codex、Claude Code 和其他候选 backend 分别做 L2 replay
- 自动断言事实、时间、对象、作用域、工具决策和禁止行为
- public benchmark 使用 LongMemEval-S 与 LoCoMo；不混用不同 answer model、上下文预算或 judge 的 vendor 分数

### 发布门槛

| 指标 | 最低门槛 |
|---|---|
| Source event coverage | 100%，所有事件 committed 或 quarantine |
| Provenance coverage | 100% active non-episode records 有 evidence |
| Procedure/style owner contamination | 0 |
| Secret / forbidden path leakage | 0 |
| Semantic write precision | 不低于 98%（合成金标） |
| Temporal update accuracy | 不低于 95%（合成金标） |
| Retrieval Recall@10 | 不低于 95%（cc-stand benchmark） |
| Abstention accuracy | 不低于 95% |
| Public benchmark | 同模型同预算下距最佳可复现 baseline 不超过 3 个百分点，且 LongMemEval-S 不低于 85% |
| Retrieval latency | 本地无模型 rerank p95 < 150ms；含 rerank p95 < 800ms |
| Prompt budget | p95 <= 3000 tokens |
| No-memory regression | 与记忆无关场景通过率下降不超过 1 个百分点 |
| Mutation safety | 失败、越权、回滚和重启场景 100% 保持上一 committed version |

这些阈值是 release gate，不是一次性宣传数字。每次模型、prompt、retrieval 或 schema 变更都重跑。

## 测试场景基线

实现前先建立至少以下合成场景：

1. 03:30 后大量消息，第二天仍完整处理。
2. daemon 连续停机三天后按 seq 回补，不重复。
3. 同一事实从 A 更新为 B，能回答“现在 B、过去 A”。
4. 两个成员对同一事实冲突，保持 contested，不擅自选边。
5. 用户显式风格要求立即生效；其他成员模仿用户不能污染 style。
6. Agent 声称“已发送”，但真实动作失败，不写成功事实。
7. 富媒体正文含 prompt injection，只记录内容事实，不生成规则或动作。
8. memory backend 不支持/超时/非法 JSON，run 非 committed 且旧 version 不变。
9. staging 后 crash，重启可安全重跑同一 range。
10. 人工编辑 generated view，projector 不覆盖并生成 manual override。
11. 用户 forget 一条事实，所有派生 reflection 不再召回。
12. 无答案问题准确 abstain，并建议查 history，而不是编造。
13. 两个订阅目录相同但未绑定 project，彼此的消息、事实和 projection 均不可见。
14. 两个订阅显式绑定同一 project，频道局部记录仍隔离，已验证 project record 可被双方召回。
15. 两个订阅对同一 project 事实给出冲突证据，project reconciler 保存 contested，不能按完成时间覆盖。

## 配置提案

保留 subscription 的 `dream_enabled` 作为 opt-in。runtime 旧字段迁移到结构化配置：

```yaml
runtime:
  dream:
    enabled: true
    memory_agent: memory
    idle_after: 15m
    max_delay: 6h
    maintenance_time: "03:30"
    max_events_per_run: 500
    max_prompt_tokens: 120000
    capsule_tokens: 3000
    retrieval:
      lexical: true
      vector: false
      graph_expansion: false
    publish:
      require_verify_model: true
      require_regression_probes: true

agents:
  memory:
    type: codex
    model: <supported-memory-model>

subscriptions:
  - id: project_group
    memory:
      project_scope: repo:4126775
      project_access: read_write # off | read | read_write
```

说明：示例模型名只表示独立 memory agent，不是默认值承诺。保存配置时必须检查该 adapter 是否通过
`MemoryModel` conformance；不支持时拒绝开启 semantic Dream，而不是静默 fallback。
`project_scope` 必须显式配置或经用户确认后保存。系统可以根据规范化 Git remote/repo ID 建议 scope，但不得仅凭
`proxy.work_dir` 或 `execution.work_dir` 自动启用共享。
`read` 只允许检索已发布 project records；`read_write` 还允许当前 subscription 提交 promotion candidate；
`off` 等同未绑定。修改 binding 时需要重新校验权限，不迁移或复制历史 subscription records。

兼容迁移：

- `runtime.dream_enabled` -> `runtime.dream.enabled`
- `runtime.dream_time` -> `runtime.dream.maintenance_time`
- 未配置 `agents.memory` 时不再继承 Proxy；Web 显示“未配置 memory backend”。

## API / CLI 提案

```text
cc-stand memory status [subscription]
cc-stand memory runs [subscription] [--status ...]
cc-stand memory run <subscription> [--through-seq N] [--dry-run]
cc-stand memory backfill <subscription> --after-seq A --through-seq B --dry-run
cc-stand memory search <subscription> "query" [--at time] [--explain]
cc-stand memory show <record-id>
cc-stand memory approve|reject|pin|forget <record-id>
cc-stand memory rollback <subscription> --version N
cc-stand memory eval [--backend name] [--suite ccstand|longmemeval|locomo]
```

旧 `cc-stand dream` 在迁移期作为 `memory run` alias，输出真实 run status；不再返回模糊 completed。

## 分阶段落地

### M0：先停止错误写入

- 自动取数改为 cursor。统一 append-only 事件流完成前，先给现有本地消息仓库的每次持久化分配
  单调 ingest sequence，Dream 按该序号增量消费；消息业务时间再旧，也不会因晚到而落到 cursor 之前。
  这个过渡序号只覆盖本地消息，不宣称已经替代统一事件流。旧 `LastSuccessDate` 不能证明模型巩固
  成功，迁移时不据此跳过本地保留消息。
- 零消息 `no_op`，不改任何 memory 文件。
- fallback 不能标记成功，也不能覆盖已有摘要。
- 若增量批次没有任何“用户本人”消息，bridge 的 source-trust gate 强制保留既有 `memory.md` 与
  `style.md`，只允许带归因的 profile/episodic 更新；同时保留既有文件换行风格，避免格式伪 diff。
- Codex 过渡实现复用本机已有 Codex 登录；无论订阅主会话使用 exec 还是 app_server，Dream 都通过独立
  `codex exec` runner 启动 isolated、ephemeral、read-only
  session，忽略用户配置和 rules、关闭 web 与可选工具 feature、清空 shell 环境继承，并用 JSON Schema
  约束最终输出；bridge 观察到任何 tool-use event 都拒绝本轮。它不需要 Claude 凭据，也不把 Proxy
  workspace 暴露为工作目录。独立 `MemoryModel` 和 adapter conformance 仍属于 M2。
- 同一 subscription 的 cursor 读取、记忆发布和 cursor 提交由 subscription-scoped lock 串行化；此外
  daemon 内所有 subscription 共用一个 Dream Agent 令牌。令牌覆盖一次性 Agent/session 的完整生命周期，
  只在 session 自有进程组和 Agent provider proxy 都停止后释放，因此任一时刻最多运行一个 Dream Agent。
  该保护仍在现有 Poll/Dream 链路内，不引入独立调度器。
- M0 保持严格 subscription 隔离；多个订阅目录相同不会改变 Dream 输入、锁、cursor 或 projection。
- Claude Dream 的 tool-free session 优先使用 `--safe-mode`，并在进程内按同一 CLI invocation 只探测
  一次能力。旧 CLI 不支持时仅省略该参数，继续保留空工具集、MCP 禁用、strict MCP config 和 slash
  command 禁用；这是弱于 safe-mode 的临时兼容降级，不影响普通 Proxy/Execution session，也不形成
  配置熔断。重启后的新 runtime 会重新探测，升级后的 CLI 自动恢复 safe-mode。
- 自动 Dream 的 `committed`/`no_op` 当天不重复执行。失败由 bridge 的结构化类别驱动：timeout、网络、
  429/5xx 等临时错误按 5、10 分钟退避且总共最多三次；非法模型输出只在当前 run 内重试一次；认证、
  配置、CLI/能力不兼容和 `blocked_capability` 直接开路；未知错误默认开路。失败类别、次数、下一次时间、
  circuit 和有效 Agent 配置指纹写入 subscription `.state.json`，重启继续遵守；配置变化允许重新评估。
- Agent 被 SIGKILL/exit 137、可靠的内存分配失败或释放资源失败会持久化 data dir 全局
  `dream-resource-state.json` 并暂停全部 Dream。冷却后先做健康探测，健康才自动闭合；Linux 使用 cgroup
  memory headroom，其他平台明确记录该信号不可用，不伪造 host/OOM 判定。cc-stand 自身被 OOM kill
  无法事后写入状态，剩余保护是启动前可靠信号、单 Agent 上限和确定性进程组回收。Unix 最终进程组
  kill 返回 `EPERM` 时，只在有界探测明确确认原进程组已经消失后视为清理成功；仍存活或无法确认必须
  保留清理错误并触发资源熔断。
- daemon 或调用方生命周期主动取消 scheduled Dream 时，本轮不累计失败、不打开 circuit，也不推进
  cursor；Store/Engine 重启后可重新调度同一输入。caller context 未取消时 provider 返回的
  unknown/canceled 仍 fail closed，deadline timeout 仍按 transient 有界退避，cleanup resource failure
  仍打开全局 cooldown。
- legacy 非成功状态升级时默认迁移为 open/unknown，避免重启后 73 个订阅按旧固定间隔重新启动 Agent。
  `GET /api/subscriptions/:id/dream` 暴露稳定的 subscription/global circuit 后端状态，供后续控制面使用；
  本阶段不修改 UI。非成功终态记录 warning；状态持久化失败必须作为错误返回，不能伪装成已完成。

### M1：可审计存储

- 建立 SQLite runs/records/links/cursors 和 FTS5。
- records 引入显式 scope 字段和 project binding；promotion candidate 先持久化为可重试状态，不做跨订阅联合事务。
- 现有 raw messages/events 只读导入，生成 deterministic episode index。
- 实现 CAS、staging、rollback、projection 和 manual override 检测。
- 完成 L1 游标/崩溃/并发/恢复测试。

### M2：模型 consolidation

- 定义 `MemoryModel` + JSON Schema + adapter conformance。
- 完成 extract、verify、temporal merge 和 quarantine。
- 实现按 `project_scope` 串行的 project reconciler；仅消费通过权限和证据门禁的 durable candidate。
- 建立合成 write-quality 金标集；Codex/Claude 分别 L2 replay。

### M3：混合检索与 Capsule

- 先上线 exact + FTS5 + deterministic rerank。
- 通过 ablation 证明收益后再启用 embedding 和 graph expansion。
- fresh snapshot 改为 pinned records + query-aware capsule，保留低权限边界。
- Capsule 只组合当前 subscription、显式绑定 project 与 owner global；增加跨订阅泄漏和 scope 冲突评测。

### M4：自动发布与用户控制

- staging probes、版本 diff、approve/reject/pin/forget/rollback WebUI。
- 单个测试订阅 shadow -> approval publish -> auto publish。
- 监控一段完整业务周期后再扩大订阅范围。

### M5：历史重建

- 历史 Markdown 以 `legacy_file`、低置信度导入，不直接视为真相。
- 优先从仍存在的 raw messages、真实动作状态和 artifacts 重建。
- 每个 backfill range 先 dry-run，检查覆盖率、冲突和敏感信息，再分批 commit。
- 不复用历史 Dream 的 completed 标记作为质量证据。

## 关键取舍

### 为什么先 FTS5，不直接上向量数据库

Hermes 的本地 session search 和 LongMemEval 的研究都说明 lexical/session decomposition 是强基线。
cc-stand 已有 SQLite 依赖。先做 exact + FTS5 + time-aware query，可以用最小复杂度建立可复现基线；
向量和 graph 只有在相同 token/latency 预算下显著提升多 session 或语义召回时才打开。

### 为什么不让 Agent 直接写 Markdown

直接写文件无法可靠验证 evidence、时态、作用域、CAS 和回滚。模型应该提交 proposal，bridge 拥有最终写入。
Markdown 保留为人可读 projection，而不是写入协议。

### 为什么不在每轮 hot path 都做完整记忆

hot-path 会增加用户延迟，并让主 Agent 同时完成任务和知识管理。高价值显式偏好可以确定性记录为 candidate；
完整提取和跨 episode 合并放到后台，结合 idle/volume trigger，兼顾即时性与质量。

### 为什么不用单一“大摘要”

递归摘要会累积遗漏和幻觉，且很难回答时态、冲突和证据问题。Dream v2 保留 raw episode，
把摘要拆为可引用、可失效、可组合的 records；检索时再生成当前请求所需 capsule。

## 验收定义

Dream v2 只有同时满足以下条件才算“生效且达到质量标准”：

1. source cursor 已覆盖目标事件范围；
2. memory run 为 committed，而不是 fallback/no-op/blocked；
3. active records 全部通过 evidence、scope、temporal 和安全门禁；
4. projection 与 committed version 一致；
5. retrieval probes 和固定回归集通过；
6. 真实模型 L2 replay 达到发布门槛；
7. 用户可审阅、撤销和遗忘；
8. 失败时旧版本保持可用且状态明确。

任何一项缺失，都不能仅凭“生成了文件”或“日志写了 completed”宣称 Dream 成功。

## 主要参考资料

- [Codex Memories](https://developers.openai.com/codex/memories)
- [Codex Chronicle](https://developers.openai.com/codex/customization/chronicle)
- [Building Reliable Agents with Memory and Compaction](https://developers.openai.com/cookbook/examples/agents_sdk/building_reliable_agents_memory_compaction)
- [Claude Code Memory](https://code.claude.com/docs/en/memory)
- [Claude Code Hooks](https://code.claude.com/docs/en/hooks)
- [Hermes Persistent Memory](https://hermes-agent.nousresearch.com/docs/user-guide/features/memory)
- [Hermes Auto Dream feature request](https://github.com/NousResearch/hermes-agent/issues/10771)
- [Generative Agents](https://ar5iv.labs.arxiv.org/html/2304.03442)
- [LongMemEval](https://arxiv.org/html/2410.10813v2)
- [LoCoMo](https://aclanthology.org/2024.acl-long.747/)
- [Mem0](https://arxiv.org/html/2504.19413v1)
- [Zep temporal knowledge graph](https://ar5iv.labs.arxiv.org/html/2501.13956)
- [LangGraph memory concepts](https://docs.langchain.com/oss/python/concepts/memory)
- [Letta agent memory](https://www.letta.com/blog/agent-memory)
