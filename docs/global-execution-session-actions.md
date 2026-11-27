# 全局 Execution 会话与发起方式

> 状态：已实施。本文补充 `execution-workspace-sessions.md` 与
> `external-execution-sessions.md`；会话租约、结果回投和发送策略仍由 bridge 持有。

## 背景

用户需要在一个列表里看见不同 Agent 的历史 Execution，以及当前配置允许发现的外部
provider 会话。选中后可以继续原会话、从它分叉独立会话，或选择已有 Agent 配置从空白
会话开始。订阅的默认 Execution Agent 只决定未指定 Agent 时的新建选择，不过滤列表。

## 身份与状态

- Managed 列表读取全部已知 Execution registry；External 发现遍历已配置 Agent 的
  canonical 工作目录及订阅覆盖的工作目录。只读发现失败不隐藏 Managed 行。
- provider 身份仍是 Agent 类型、canonical cwd、provider session ID 的组合；当前和历史
  Proxy 会话继续排除。同一身份被多份配置发现时合并；owner transport 相互冲突则
  禁止接管。会话能列出、能继续、能分叉是三种不同能力。
- 继续使用来源会话记录的 `agent_type`、provider session ID、工作目录和有记录时的
  `agent_config_name`。配置名绑定当前 YAML 的同类型配置；旧记录按类型与 cwd 找到配置，
  找不到时用不带模型及 provider 专有选项的同类型配置恢复，不挪用其他 Agent 配置。
  新建显式指定的 Agent 配置必须已存在；未指定时沿用订阅默认配置。
- 新建时，同类型有多份配置且仅给类型会返回歧义错误。旧会话没有配置名且无法唯一
  匹配时，沿用来源类型与 cwd，以空模型/空 provider 选项恢复，避免误用当前默认配置。
- 没有额外的执行前探活。Agent 启动、恢复、分叉和模型调用失败进入原有 completion
  回调，交回本次发起的 Proxy 决策。配置错误在 registry commit 前返回。

## 三种发起方式

- `continue` 复用来源 provider session，保持单飞和来源身份；External 继续先复核
  provider 状态、cwd 和可恢复性，再原子接管。
- `fork` 要求 provider 返回与来源不同的 session ID，创建新的本地 registry 行并记录
  `forked_from`；来源行不被改写。外部来源按 catalog key 精确选择并重新发现，避免
  同名或跨目录串线。adapter 没有原生分叉能力时明确失败，不可恢复原 session 冒充分叉。
- `new` 创建空白 provider session，允许选择已配置的 Agent 名或唯一类型；模型取配置或
  provider 原生默认值。fork 默认继承来源 cwd，但不创建 Git worktree。

三种方式都经现有 Proxy/Execution 工具、run lease、结果 Round 和 Action Plan。
Web/TUI 只创建 Console-origin Proxy 请求；执行体不能直接发送消息。

## 失败与验证

发现结果是只读快照。继续或分叉外部会话前重新校验当前身份、状态及目录。外部
provider 的 live writer 或 owner 路由无法安全确认时拒绝分叉；Codex Desktop 空闲来源可由
App Server `thread/fork` 只读复制为独立 thread，不通过 Desktop IPC 续写来源。不得抢占来源会话。
native fork 返回空 ID 或原 ID 时失败。Codex/ACP 在发送第一条 prompt 前核验新 ID；
Claude CLI 的新 ID 在首轮输出后核验，不能将来源 ID 记作成功分叉。Codex App Server 对
没有持久化轮次的空 thread 会返回 `no rollout found`，按本次 Execution 失败处理。
fork 已成功而 prompt 失败时保留失败的 Managed 行，供用户核对，不自动重试。

本改动改变模型可见的 `execute` 参数和会话路由，按
`agent-interaction-verification.md` 的 L2 级别验证：L1 覆盖全局发现、身份去重、
配置解析、真实分叉 ID、回调和竞态；L2 使用隔离配置与合成任务回放实际 adapter。
真实钉钉写入不在本能力的验证范围。
本次证据和未覆盖范围见
[`verification/global-execution-sessions-2026-09-30.md`](verification/global-execution-sessions-2026-09-30.md)。
