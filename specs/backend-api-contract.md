# cc-stand 后端接口契约

本文档记录当前 Go 后端暴露给未来 WebUI 的接口。所有业务接口默认挂在 `/api` 下，响应为 JSON；错误响应统一为：

```json
{"error":"error message"}
```

## 核心模型

### Config

```ts
type Config = {
  runtime: RuntimeConfig
  agents: Record<string, AgentConfig>
  platforms: Record<string, PlatformConfig>
  subscriptions: Subscription[]
}
```

### Subscription

```ts
type Subscription = {
  id: string
  name: string
  owner_name?: string
  agent_role?: "standard" | "global"
  platform: "dingtalkdws" | string
  source: {
    type: "user" | "group"
    target: string
    target_open_id?: string
  }
  mode: "transparent" | "translate_with_source" | "translate_private"
  send_policy: "approval" | "auto" | "always"
  reaction_emoji?: "random" | string
  reaction_scope?: "triggered" | "mentions"
  allow_extended_send: boolean
  skip_if_owner_replied?: boolean | null
  execution_policy: "required" | "auto" | "disabled"
  rules: string
  proxy_agent?: string
  execution_agent?: string
  execution?: Partial<AgentConfig>
  enabled?: boolean
  external_org?: boolean
  ingest_issue?: {
    kind: "cross_org_unauthorized" | string
    profile?: string
    message?: string
    external_org?: boolean
    failures?: number
    first_seen_at: string
    last_seen_at: string
    next_attempt_at?: string
    resolved_at?: string
  }
}
```

语义：
- `enabled`: `null` 或缺省等价于启用；显式 `false` 为停用。
- `external_org` / `ingest_issue`: 只读运行态，由后端摄取链路写入，不接受 PUT/POST。`external_org=true` 表示该会话属于外部组织（由 DWS 跨组织拒绝学习得到，授权成功后仍保留）；`ingest_issue` 只在问题未解决时出现，`kind=cross_org_unauthorized` 表示缺少跨组织数据授权，可调用 `POST /api/dws/cross-org-authorization` 修复。
- `agent_role=global`: 当前会话是 cc-stand 全局助手入口；显式开启仅支持名称包含 `cc-stand`（大小写不敏感）的群聊。全局群保留普通订阅能力，按 `trigger_scope` 处理消息，所有被触发的消息均可请求全局操作。
- Web 开启全局角色前必须二次确认；CLI 通过 `subs add/edit/set-role` 开启时必须显式传入 `--confirm`。撤回为 `standard` 不要求确认。
- 兼容旧配置：`owner_name` 非空的「我自己」订阅等价于 `agent_role=global`。
- `mode=transparent`: 仍然走订阅 session，但裸传给 execution session。
- `mode=translate_with_source`: proxy 转译，并允许 execution 感知来源。
- `mode=translate_private`: proxy 转译，并隔离外部发送方身份。
- `send_policy=approval`: `reply` 和 `reply --draft` 都生成草稿，由控制台审批发送。
- `send_policy=auto`: `reply` 自动发送，`reply --draft` 生成草稿等待审批。
- `send_policy=always`: `reply` 和 `reply --draft` 都自动发送。
- `reaction_emoji` 缺省或空值时关闭自动表情，`random` 表示每次触发时从后端公布的钉钉默认表情列表中随机选择，其他值必须是该列表中的表情名。
- `reaction_scope` 缺省或为 `triggered` 时，对所有命中触发条件的消息添加自动表情；`mentions`
  只允许群聊，只对 @ 当前账号的触发消息添加表情，且不改变 Agent 触发范围。类型化客户端做
  GET→全量 PUT 时应原样回传该字段；后端 `ApplyDefaults` 会把省略值规范为 `triggered`。
- `allow_extended_send=true`（默认）：允许 schedule / `subs proactive` 等主动轮次调用 `reply`，并允许群聊 `reply` 携带多个显式 `at_open_ids`；最终发送仍由 `send_policy` 裁决。旧配置缺少字段时同样按 `true` 处理。
- `allow_extended_send=false`：只允许收到消息后的普通回复和 `--at-sender`；主动轮次对外发送、显式指定一个或多个 `@` 成员会被后端拒绝。显式关闭会在保存和重启后保留。
- `skip_if_owner_replied`（可空布尔，仅单聊生效）：控制“本人回复后不再自动回复”。`true`/`null`（缺失）按**开启**处理，`false` 关闭；后端以 `ShouldSkipOwnerReplied()`（nil→true）为准。开启时，`send_policy=auto/always` 自动发送前若检测到账号本人已在触发消息之后手动回复对方（含控制台直发），则跳过本轮发送并标记 ignored；`TriggeredMessageIDs` 精确命中的本人 trigger 消息 ID 只从人工回复候选中排除，不豁免同 Round 内其后的普通本人回复；审批发送、手动发送不受影响。显式 `false` 完全关闭该 guard。**写回契约**：类型化客户端做 GET→全量 PUT 时必须原样回传该字段（显式 `false` 不能省略），否则后端收到 `null` 会按默认 `true` 重新开启，造成用户配置被意外改回。cc-stand Web 控制台的 GET 会返回显式 `false`（*bool 非 nil 不被 omitempty），已保证往返。
- `execution_policy=required`: prompt 要求 Proxy 把工程任务委派给 Execution Session。
- `execution_policy=auto`: Proxy 自主决定直接处理或按需委派。
- `execution_policy=disabled`: 后端拒绝 `execute`，仅允许 Proxy 直接处理。
- 历史订阅缺少 `execution_policy` 时按 `required`；新建订阅默认 `auto`。
- 所有正常 user/group 订阅固定使用统一 Turn Context；API 不返回或接受协议开关。

### DingMessage

```ts
type DingMessage = {
  id: string
  open_message_id: string
  conversation_id?: string
  sender?: string
  sender_user_id?: string
  sender_open_id?: string
  content: string
  create_time?: string
  create_time_unix_milli?: number
  raw?: Record<string, unknown>
}
```

### InboxItem

```ts
type InboxItem = {
  id: string
  subscription_id: string
  subscription: string
  status: InboxStatus
  created_at: string
  updated_at: string
  message: DingMessage
  messages?: DingMessage[]
  revision: number
  triggered_message_ids?: string[]
  source: Subscription["source"]
  mode: Subscription["mode"]
  send_policy: Subscription["send_policy"]
  decision?: Decision
  execution_result?: string
  exec_results?: ExecResultEvent[]
  async_exec?: boolean
  reply_draft?: string
  reply_quote?: boolean
  reply_at_open_ids?: string[]
  reply_explicit_at?: boolean
  sent_at?: string
  error?: string
  instructions?: UserInstruction[]
  events?: AgentEvent[]
  action_plan?: ActionPlan
  action_attempts?: ActionAttempt[]
  knowledge_reads?: KnowledgeRead[]  // 本轮通过知识工具查阅的资料与版本，审批草稿时供本人核对，不随回复外发
  knowledge_proposals?: string[]     // 本轮提交的资料修改建议 id（被同轮后续建议替代的除外）
  console_origin?: boolean // 控制台发起的轮次：直接输出只在控制台显示
  stand_id?: string        // 处理这一轮的 Stand
  cc_id?: string           // 这一轮所属的 CC
  cc_stacked?: boolean     // 额外 CC 或 Stand 对话的轮次；只有语义匹配开的轮次会续接再次命中的消息
  cc_binding_version?: string     // 点名或语义匹配开的轮次：建轮时那一版 CC，和当前的不一致就不能再处理
  route_ids?: string[]            // 并入这一轮的语义匹配记录
  routed_context?: { message_id: string; trigger_id: string; text: string }[] // 语义匹配选中的只读背景
  console_context?: string[]      // 点名时冻结的只读引用
  console_target_task_id?: string // 点名时选定、可以引导的在办轮次
  chat_session?: string    // 只有 Stand 对话的轮次有：所属会话，见 GET /api/stands/{id}/chat
}

type KnowledgeRead = {
  path: string
  commit_sha?: string // 为空表示当时未能记下版本，无法按版本回看
  version_at: string
  partial?: boolean   // 文档过长时只读了一部分
}

type InboxStatus =
  | "queued"
  | "processing"
  | "draft"
  | "sent"
  | "ignored"
  | "failed"
  | "superseded"
  | "pending_reply"

type ExecResultEvent = {
  exec_id: string
  item_id: string
  session_id?: string
  name?: string
  workspace?: string
  result: string
  error?: string
}

type ActionPlan = {
  item_id: string
  revision: number
  plan_id: string
  plan_hash: string
  force_draft?: boolean
  supersedes_plan_id?: string
  continue_turn?: boolean
  actions: Action[]
}

type TodoAssignee =
  | { kind: "self" }
  | { kind: "message_sender"; message_id: string }
  | { kind: "contact_query"; query: string }

type TodoTarget = {
  task_id?: string
  title_query?: string
}

type TodoReminder =
  | { kind: "before_due"; offset_minutes: number }
  | { kind: "at_time"; at: string }

type TodoRecurrence = {
  frequency: string
  interval?: number
  weekday?: string
  month_day?: number
}

type TodoPatch = {
  title?: string
  due_at?: string
  priority?: number
  // reminder 省略表示不修改；显式 null 表示清除。
  reminder?: TodoReminder | null
  clear_reminder?: boolean
}

type RecallTarget = {
  target_item_id: string
  target_plan_id: string
  target_action_id: string
}

type Action = {
  action_id: string
  ref: string
  type: "reply" | "react" | "react_text" | "unreact" | "recall" | "attachment" | "todo_create" | "todo_update" | "todo_done"
  depends_on?: string[]
  anchor_message_id?: string
  mention_sender_message_ids?: string[]
  additional_open_ids?: string[]
  quote?: boolean
  content?: string
  review_basis?: string
  emoji?: string
  media_type?: "file"
  file_path?: string
  sha256?: string
  assignee?: TodoAssignee
  target?: TodoTarget
  title?: string
  background?: string
  due_at?: string
  reminder?: TodoReminder
  recurrence?: TodoRecurrence
  priority?: number
  patch?: TodoPatch
  done?: boolean
  recall_target?: RecallTarget
  resolved_executor_user_id?: string
  todo_intent_key?: string
  reuse_todo_task_id?: string
  resolved_todo_task_id?: string
  resolved_recall_message_id?: string
  resolved_recall_conversation_id?: string
  resolved_recall_profile?: string
}

type TodoActionSubstep = {
  status: "pending" | "sending" | "sent" | "failed" | "unknown" | "skipped"
  error?: string
}

type ActionAttempt = {
  plan_id: string
  action_id: string
  type: Action["type"]
  payload_hash: string
  status: "pending" | "sending" | "sent" | "failed" | "partial_failed" | "unknown" | "skipped"
  delivery_uncertain?: boolean
  started_at?: string
  sent_at?: string
  resource_id?: string
  error?: string
  delivery_uuid?: string
  remote_task_id?: string
  remote_message_id?: string
  platform_audit_ref?: string
  platform_audit_ref_kind?: "open_message_id" | "open_task_id" | "delivery_uuid"
  remote_conversation_id?: string
  remote_profile?: string
  remote_profile_tag?: string
  outbound_content_hash?: string
  recall_status?: "recalling" | "recalled" | "failed" | "unknown"
  recall_started_at?: string
  recalled_at?: string
  recall_error?: string
  todo?: {
    create: TodoActionSubstep
    background_comment: TodoActionSubstep
    reminder: TodoActionSubstep
  }
}
```

`sending`、`unknown` 表示无法证明“远端未送达”，不得直接重试。用户先在钉钉核对，再调用 Action
Plan reconciliation 接口明确提交 `executed=true|false`。`ref` 只用于同一 plan 内的
`depends_on` 依赖解析，不携带发送格式或目标语义。普通 reply 不需要 message ID；只有
`anchor_message_id`、`mention_sender_message_ids` 和 `assignee.kind=message_sender` 等明确消息动作
才引用消息。

### Decision

```ts
type Decision = {
  action: "ignore" | "reply" | "execute" | "ask_user" | string
  reasoning: string
  task?: string
  reply_draft?: string
  send_policy_override?: "" | "approval" | "auto" | "always"
}
```

### AgentEvent

```ts
type AgentEvent = {
  at: string
  role: "proxy" | "execution" | string
  type: string
  content?: string
  tool_name?: string
  tool_input?: string
  tool_result?: string
  tool_status?: string
  session_id?: string
  request_id?: string
  done: boolean
  error?: string
  input_tokens?: number
  output_tokens?: number
  metadata?: Record<string, unknown>
  raw_tool_input?: Record<string, unknown>
  questions?: unknown[]
}
```

## 接口列表

### GET `/api/config`

返回完整运行配置。

Response: `Config`

### GET `/api/reaction-emojis`

返回触发表情选择器使用的后端权威列表，避免 Web 与运行时维护不同的表情集合。

```json
{"random_value":"random","emojis":["微笑","赞","收到"]}
```

### GET `/api/subscriptions`

返回所有订阅。

Response: `Subscription[]`

### POST `/api/subscriptions`

创建订阅。

Request: `Subscription`

Response: `Subscription`

注意：后端会调用 `ApplyDefaults()`，未传字段会填默认值。

对话一建立就有自己的 Stand 和一条接管 CC（见 `GET /api/stands`、`GET /api/cc`）：接管 CC 照这类对话的默认规则建（`source.type` 为 `group` 用 `group_mentions`，其余用 `direct`，见 `/api/cc-defaults`），不看默认规则的 `enabled`，也不看请求体里的 `trigger_*`、`send_policy`。`owner_name` 非空的「我自己」对话例外：接管 CC 交给根 Stand，`when.trigger_scope` 为 `all`，`boundary.send_policy` 为 `auto`。

### GET `/api/subscriptions/{id}`

读取单个订阅。

Response: `Subscription`

### PUT `/api/subscriptions/{id}`

整体更新单个订阅。

Request: `Subscription`

Response: `Subscription`

前端保存局部字段时应先读当前订阅，再合并 patch 后 PUT，避免覆盖 `source`、`execution`、`rules`。

### DELETE `/api/subscriptions/{id}`

删除订阅，同时删除 `source.kind=conversation` 且 `source.ref` 指向该订阅的全部 CC。对话自己的 Stand 还没起名（`placeholder` 为 `true`）时连目录一起删除，已经起名的保留；仍被别的对话的 CC 指着的也保留。

Response:

```json
{"status":"ok"}
```

### GET `/api/subscriptions/{id}/messages?limit=80&before=2026-06-10T10:00:00+08:00`

返回某个订阅的钉钉历史消息和仍需处理的 inbox。

Response:

```ts
type SubscriptionMessages = {
  messages: DingMessage[]
  pending: InboxItem[]
}
```

规则：
- `limit` 默认 `50`，最大 `200`。
- 单聊未传 `before` 时，从当天 00:00 拉取，便于控制台看到当天上下文。
- 群聊使用 DWS group message list。
- `pending` 只包含当前订阅下非 `sent`、非 `ignored` 的处理项。

### POST `/api/subscriptions/{id}/messages/sync`

立即拉取该订阅的历史消息到本地缓存，返回 `{ subscription_id, new_messages }`。
不执行新消息轮询，不唤醒 Agent。全局检查新消息使用 `POST /api/poll-once`。

### POST `/api/subscriptions/{id}/init-memory`

请求字段均可选。用 `since` 指定回溯起点（RFC3339）。传 `async: true` 时返回
`{ status: "started", subscription_id }`，后台任务完成或失败后通过事件通知。
只有显式传入布尔值 `enable_dream` 时，初始化成功后才写回该订阅的记忆巩固设置。
省略或传 `null` 保留原值，不回写配置。

### POST `/api/subscriptions/{id}/proactive`

显式发起一条允许对外发送的主动消息或任务，仍然经过 Subscription Proxy、
`allow_extended_send` 和发送策略。Web 空闲态“给 Agent”不调用此端点。

Request:

```json
{"content":"请结合上下文发一条测试消息"}
```

Response: `InboxItem`

### POST `/api/subscriptions/{id}/agent`

从 Web 控制台发起问答、处理或代发指令。创建 `console_origin=true` 的无消息 Round。普通提问、
分析、状态查询和任务结果默认只在控制台显示；只有操作者明确直接要求“发群里、回复对方、通知或
@某人”时，Agent 才可提交 TurnCommit，并继续受 `allow_extended_send` 与 `send_policy` 约束。
`control_only=true` 仅供系统内部绝不允许外发的 Round 使用。

Request:

```json
{"content":"分析一下刚才为什么失败"}
```

点名对话里的某个 Stand 时加上 `target`，字段取自 `GET /api/cc` 的列表项：

```json
{"content":"只看最近一周","target":{"cc_id":"cc-1","stand_id":"stand-1","binding_version":"...","task_id":"round-1"},"context_message_ids":["m1"]}
```

`task_id` 指定要补充的在办任务，省略时由服务端在提交时确定所选 CC 的活动任务。`context_message_ids` 只能和 `target` 一起用，最多 5 条，必须是本对话里仍可见的消息；省略时取最近 5 条。引用在提交时冻结，作为只读背景。上传图片时，两个字段在 multipart 表单里各传一次 JSON 文本。字段未知、重复或为 `null` 返回 400，CC 不属于本对话返回 404，CC 已变化、暂停或任务已切换返回 409。点名不能用于直发。

Response: `InboxItem`

### GET `/api/tree?path=`

列出 workspace 中指定目录的一层内容；`path` 为相对 workspace 根目录的路径，省略或为空表示根目录。

根目录下的 `conversations` 是保留目录：对话自己的 Stand 起名之前放在 `conversations/<目录名>`。列根目录时不返回它；按路径列它或它底下的目录（如 `path=conversations/张三/memory`）、读写它底下的文件照常。

Response:

```json
{"entries":[{"kind":"file","name":"计划.md","path":"计划.md","modified_at":"2026-12-24T08:00:00Z"},{"kind":"folder","name":"资料","path":"资料"},{"kind":"stand","name":"评审","path":"评审","id":"stand-1"}]}
```

### GET `/api/tree/file?path=`

读取 workspace 中的 Markdown 文件。响应同时携带 `ETag` 响应头。

Response:

```json
{"path":"README.md","content":"# 文档","etag":"etag-1"}
```

按规则不记版本的文件（见下面的版本回执）多一个 `"unversioned":true`，页面据此不显示「历史」。

### 版本回执

新建、保存、移动、重命名、导入、删除文档，给 Stand 改名，以及恢复版本的响应里，按需附带三个字段：

- `version_recorded`：改动有没有记下版本。为 `false` 时改动本身已经生效。
- `commit_sha`：记下的版本；内容没有变化时没有这个字段。
- `commit_error`：没记下版本的原因，可以直接给用户看。

不归版本管的文件（`AGENTS.md`、记忆、技能、`USER.md`、CC 工作子目录和 `conversations` 底下的文件）三个字段都没有。规则见 [知识库设计](../docs/knowledge-base-design.md)。

### GET `/api/knowledge/history?path=&limit=`

一份知识文档以前的版本，新的在前，改名、移动之前的也算。`limit` 默认 50，收敛到 1–200。`author` 为 `owner`（本人）、`stand` 或 `cc-stand`（改动前补记的内容，不知道是谁写的）。文件不归版本管时 `versioned` 为 `false`。

```json
{"path":"登录失败.md","versioned":true,"versions":[{"commit_sha":"4f0c…","committed_at":"2026-12-24T16:00:00+08:00","author":"owner","summary":"保存"}]}
```

带 `commit_sha` 时返回那一版的正文 `content` 和相对上一版的改动 `diff`；只改名、移动的版本 `diff` 为空。版本不属于这份文档时返回 404，Git 用不了时返回 503。

### POST `/api/knowledge/revert`

把一份文档恢复成某个版本的内容，并记成新的一版。只给本人用。必须带 `If-Match`，不符时返回 409；恢复前没能记下当前内容时返回 503，文件不变。

```json
{"path":"登录失败.md","commit_sha":"4f0c…"}
```

```json
{"path":"登录失败.md","etag":"etag-3","restored_from":"4f0c…","version_recorded":true,"commit_sha":"9a1b…"}
```

### POST `/api/knowledge/import`

把一批 Markdown 文档放到 `target` 目录下，记成一版。只给本人用。一次 1–2000 份，请求体不超过 64 MiB。已经有的不覆盖；`target` 是 Stand 的记忆或技能目录时返回 400；跳过的逐个列出，`reason` 为 `exists`（已经有了）、`runtime`（运行时文件）或 `invalid`（不是 `.md`，或路径不合法）。

```json
{"target":"资料","files":[{"path":"笔记/一.md","content":"# 一"}]}
```

```json
{"imported":["资料/笔记/一.md"],"skipped":[],"version_recorded":true,"commit_sha":"4f0c…"}
```

### POST `/api/knowledge/remove`、POST `/api/knowledge/unremove`

删除一份文档或一个文件夹，以及撤销。只给本人用。删除是移到 `<data_dir>/trash/`，返回的 `trash_id` 用来撤销。Stand、运行时文件和含有它们的文件夹返回 400；撤销时原处又有了同名的返回 409。

```json
{"path":"资料/旧.md"}
```

```json
{"trash_id":"20261225-101500-1a2b3c4d","version_recorded":true,"commit_sha":"9a1b…"}
```

撤销的请求是 `{"trash_id":"…"}`，放回删除前的位置，响应是放回来的 `Entry`。

### POST `/api/knowledge/open`

在运行服务的电脑上用默认应用打开文档；`reveal` 为 `true` 时只在文件管理器里显示。文件夹一律只显示。只给本人用，不是本机发来的请求返回 403，没能打开返回 502。

```json
{"path":"资料/登录失败.md","reveal":false}
```

### GET `/api/knowledge/snapshot?path=&commit_sha=`

取一份资料在 Stand 查阅时的内容。`path` 是当时的路径，文档后来改名、删除了也能看。`exists` 是这个路径现在还有没有文档，`current` 是内容现在还是不是这样。没有这一版返回 404。

```json
{"path":"资料/值班.md","commit_sha":"4f0c…","content":"本周值班：小王","exists":true,"current":false}
```

### GET `/api/knowledge/proposals?item_id=`

列出 Stand 提的资料修改建议，新的在前。不带 `item_id` 时只列待批准的；带上时列那一轮提的全部。`status` 为 `pending`、`applied` 或 `rejected`，`create` 为 `true` 表示新建文档。

```json
{"proposals":[{"id":"20261228-103000-1a2b3c4d","path":"资料/值班.md","reason":"补上请假时找谁","stand_id":"root","item_id":"…","created_at":"2026-12-28T10:30:00+08:00","status":"pending"}]}
```

`GET /api/knowledge/proposals/{id}` 在一条建议上另带 `content`（改完之后的全文）和 `diff`（相对 Stand 读到的那一版）。

### POST `/api/knowledge/proposals/{id}/decision`

批准或拒绝一条建议。只给本人用。批准时和正文现在的内容合并，写入并记成一版；和后来的修改合不上、文档已改名或删除、新建的位置已有不同的内容时返回 409，正文不变，建议仍待批准。已经处理过的建议返回原来的结果。

```json
{"decision":"approve"}
```

Response 是这条建议，批准时附带版本回执。

### GET、PUT `/api/knowledge/shared`

所有对话可用的资料：每个 Stand 都能查，包括没起名的和以后新建的。`auto_send` 表示有不经批准就发送的对话。`PUT` 整个换掉名单，只给本人用，校验规则和给单个 Stand 指定时相同。应用内删除文档时一并取消，撤销删除时恢复。

```json
{"refs":[{"path":"公开","folder":true}],"auto_send":false}
```

### GET `/api/knowledge/origin?path=`、GET `/api/knowledge/recent-changes`

`origin` 说明一份文档从哪来：`created` 是第一版，`updated` 是最近一次改内容的那一版，字段和历史里的版本相同；没记过版本或不记版本的文件两个都是 `null`。`recent-changes` 按文档现在的路径给出最近改动里最后改内容的那一版。

采纳修改建议的版本带 `proposal`，其中 `stand_name`（全局 Stand 没有）、`conversation` 和 `subscription_id`（和 Stand 直接说话时没有 `conversation`）、`reason` 说明是谁、在哪、为什么改。历史接口里的版本同样带这个字段。

```json
{"created":{"commit_sha":"4f0c…","committed_at":"2026-12-28T10:00:00+08:00","author":"owner","summary":"新建"},"updated":{"commit_sha":"9a1b…","committed_at":"2026-12-28T10:30:00+08:00","author":"stand","summary":"采纳建议：补上请假时找谁","proposal":{"id":"…","stand_name":"客服","conversation":"产品群","subscription_id":"…","reason":"补上请假时找谁"}}}
```

### GET、PUT `/api/stands/{id}/knowledge`

一个 Stand 能查的资料。`docs` 是现在能查的全部文档，含它自己目录底下的；`refs` 是本人指定的文档和文件夹，`missing` 表示现在找不到；`shared` 是所有对话可用的；`auto_send` 表示它有不经批准就发送的对话，指定资料时应提醒本人。

```json
{"docs":["客服/话术.md","资料/退款规则.md"],"refs":[{"path":"资料","folder":true}],"shared":[],"auto_send":false}
```

`PUT` 整个换掉指定的名单，只给本人用，响应同上。新加的路径不存在返回 404，是运行态文件或不是 Markdown 返回 400；名单里原有的即使现在找不到也可以保留。

```json
{"paths":["资料"]}
```

### GET、POST `/api/knowledge/doc-cc`、PUT、DELETE `/api/knowledge/doc-cc/{id}`

管理单篇知识文档的变化触发 CC（`source.kind` 为 `"document"`，`source.ref` 为规范化后的文档相对路径）。写操作仅限本人（`knowledge.doc_cc.write`）；`/api/cc/{id}` 的 `PUT`/`DELETE` 拒绝修改或删除 `document` 来源。

- `GET /api/knowledge/doc-cc?path=&stand_id=`：列出文档变化 CC 及其调度状态，返回 `{"cc": CCRule[], "statuses": TriggerStatus[]}`。
- `POST /api/knowledge/doc-cc`：为单篇普通 Markdown 知识文档创建文档变化 CC。请求体：`{"path":"资料/发布规范.md","stand_id":"stand_…","folder?":"文档跟进/…","prompt?":"…","state?":"active","boundary?":{…}}`。路径为文件夹、符号链接、越界路径或运行态文件（`AGENTS.md`、`MEMORY.md`、`USER.md`、`memory/`、`skills/`、CC 工作子目录等）返回 400；版本功能不可用时返回 503。创建前对目标文档执行 `EnsureSnapshot` 建立 `when.plugin_params.baseline_commit` 基线；若目标文档尚未在该 Stand 的资料范围内，一并加入 `.stand/knowledge.yaml`；默认 `boundary` 保守（`allowed_actions: []`、`send_policy: "approval"`）。响应为创建的 `CCRule`。
- `PUT /api/knowledge/doc-cc/{id}`：仅更新 `prompt`、`state`、`boundary`，不存在或不是 `document` 来源返回 404，响应为更新后的 `CCRule`。
- `DELETE /api/knowledge/doc-cc/{id}`：删除文档变化 CC 并清理会话缓存，返回 `{"status":"ok"}`。

应用内改名或移动文档、文件夹或 Stand（`POST /api/tree/rename`、`POST /api/tree/move`、`PATCH /api/stands/{id}`）时，后端同步更新受影响文档 CC 的 `source.ref`。触发命中的事件以 `source="document"` 提交，沿用该 CC 独立通道。

### POST `/api/knowledge/distill-draft`

本人修改回复草稿后，手动触发原 Stand 在控制台独立对话中核对改稿差异并起草知识修改建议（不点击不调用模型）。仅限本人（`knowledge.distill`）。

Request:

```json
{"item_id":"…","note":"可选补充说明"}
```

后端沿 `action_plan.supersedes_plan_id` 链回溯 `action_plan_history`（跳过 `continue_turn` 与非改稿历史记录）比对被本人修改的 `reply` 动作。轮次不存在返回 404；轮次没有 `stand_id` 或草稿未被本人修改返回 400。不会改动原对话草稿，也不会对外发送消息。

Response:

```json
{"status":"queued","stand_id":"stand_…","item_id":"…"}
```

### POST `/api/internal/knowledge/{list|search|read|propose}`

Stand 在处理一轮时用的工具，由 `cc-stand knowledge` 调用。必须带正在进行的轮次凭证，否则返回 403；范围按这一轮所属的 Stand 现算。请求字段：`search` 用 `query`，`read` 用 `path` 和 `line`，`propose` 用 `path`、`content`（全文）、`reason`。响应是 `{"content":"…"}`，给 Agent 直接阅读。

`propose` 修改已有的资料时，要求这一轮完整读过它，否则返回 409；不能新建在自己目录和指定的文件夹之外，否则返回 403。

### PUT `/api/tree/file?path=`

带轮次凭证的 Stand 写知识文档返回 403，应改用修改建议；工作指南、记忆等不受影响。`POST /api/tree/nodes` 新建文档时相同。

写入 Markdown 文件，对归版本管的知识文档记录版本并返回版本回执。`If-Match` 请求头可空；非空时按读取所得 ETag 做乐观并发检查。

Request:

```json
{"content":"# 新内容"}
```

Response:

```json
{"path":"README.md","etag":"etag-2"}
```

路径非法返回 400，文件不存在返回 404，ETag 冲突返回 409。

### POST `/api/tree/nodes`

在 `parent` 目录下新建普通目录、Stand 或空的 Markdown 文档（`kind` 为 `folder`、`stand`、`file`；文档的 `name` 要带 `.md`）。`agents` 是 Stand 的 `AGENTS.md` 初稿，仅 `kind=stand` 使用。

Request:

```json
{"parent":"","name":"评审","kind":"stand","agents":"处理评审请求"}
```

Response: 新建普通目录和文档时返回 `Entry`；新建 Stand 时返回：

```json
{"id":"stand-1","name":"评审","path":"评审","parent_id":"root"}
```

目标已存在返回 409，父目录不存在返回 404，路径或 `kind` 非法返回 400。在根目录下建名为 `conversations`（不分大小写）的项、或直接在 `conversations` 下建项返回 400；对话 Stand 内部（`conversations/<目录名>/...`）可以建。

### POST `/api/tree/move`

移动树中一项，Stand 的稳定 `id` 不变。

Request:

```json
{"path":"评审","new_parent":"工作"}
```

Response: `Entry`，其中 `path` 为移动后的路径。

### POST `/api/tree/rename`

重命名树中一项，Stand 的稳定 `id` 不变。

Request:

```json
{"path":"评审","new_name":"代码评审"}
```

Response: `Entry`，其中 `path` 为重命名后的路径。移动和重命名时，路径非法、对象是符号链接、文件的新名字没有 `.md` 后缀或落到根目录的 `USER.md` 返回 400，目标不存在返回 404，名称冲突返回 409。

移动或重命名的是 CC 的工作子目录（或它的上层文件夹）时，用着它的 CC 一起改过去。跟不过去的返回 422 和可以直接给用户看的原因，什么都不改：移出所属 Stand、放进别的 Stand、Stand 对话固定的目录，或正有一轮在用它。

保留目录 `conversations` 相关的移动和重命名返回 400：把一项改名或移动成根目录下的 `conversations`；移动、重命名 `conversations` 本身或它直接下一层的对话 Stand（给对话 Stand 起名用 `PATCH /api/stands/{id}`）；把外面的东西移进 `conversations` 底下。同一个对话 Stand 内部的移动和重命名不受限。

### GET `/api/tree/recent?limit=`

列出 workspace 里最近改过的 Markdown 文件，按修改时间从新到旧；同一时间按路径升序。`limit` 默认 20，收敛到 1–100，不是整数返回 400。只含磁盘上真实的 `.md` 文件，跳过点开头的目录和文件，不含根目录的 `USER.md`，不含保留目录 `conversations` 底下的文件，不跟符号链接。

Response:

```json
{"files":[{"path":"评审/笔记.md","name":"笔记.md","modified_at":"2026-12-16T10:00:00Z"}]}
```

### GET `/api/stands`

列出全部 Stand（含根 Stand 和 `conversations` 下各对话自己的 Stand），并统计指向各 Stand 的 CC 数量。`character` 是头像形象，没设时省略；`description` 是该 Stand `AGENTS.md` 的第一行正文（跳过标题和空行，去掉行首的列表、引用标记，最多 120 个字符），没有时省略。

对话自己的 Stand 多两个字段，其余 Stand 省略：`conversation_id` 是它所属对话的订阅 id，起名之后也一直保留；`placeholder` 为 `true` 表示还没起名（目录在 `conversations/<目录名>`，`name` 是由对话名得到的目录名），起名之后省略。

Response:

```json
{"stands":[{"id":"root","name":"root","path":"","parent_id":"","cc_count":0},{"id":"stand-1","name":"评审","path":"评审","parent_id":"root","character":"coding","cc_count":2,"description":"准备评审材料"},{"id":"stand_0f3a9c1b2d4e","name":"张三","path":"conversations/张三","parent_id":"root","conversation_id":"sub-1","placeholder":true,"cc_count":1,"description":"负责处理「张三」这个对话。"}]}
```

### PATCH `/api/stands/{id}`

改 Stand 用的 Agent、头像形象和名字。字段不传表示不改；Agent 传空串表示用默认，名字必须是已配置的 Agent 或已注册的 Agent 类型；`character` 传空串表示清掉，须匹配 `[a-z0-9_-]{0,32}`。Agent 和形象写进该 Stand 的 `.stand/stand.yaml`。写操作要求本人或具备全局权限的 Agent 控制权限。

`name` 是新名字（目录名），去掉首尾空白后不能为空、不能含 `/`、不能以 `.` 开头：

- 还没起名的对话 Stand（`placeholder` 为 `true`）：目录从 `conversations/` 移到 workspace 根目录下、改成这个名字，`placeholder` 清掉；`id`、`conversation_id` 和目录里的文件都不变，引用它的 CC 照常生效。
- 其余 Stand：原地改名，`id` 不变；和现在的名字相同时不动。
- 根 Stand 不能改名。

Request:

```json
{"proxy_agent":"subscription_proxy","execution_agent":"","character":"coding","name":"小张助手"}
```

Response: 改后的 Stand（不含 `cc_count`、`description`），例如给对话 Stand 起名后：

```json
{"id":"stand_0f3a9c1b2d4e","name":"小张助手","path":"小张助手","parent_id":"root","character":"coding","conversation_id":"sub-1"}
```

Agent 名不认识、`character` 不合规、`name` 不合规、`name` 落在保留的 `conversations` 上、或给根 Stand 改名返回 400；Stand 不存在返回 404；目标位置已有同名项返回 409。改名后广播 `tree_changed`，`paths` 含原路径和新路径。

### GET `/api/stands/{id}/chat`

Stand 对话：本人在控制台里选一个 Stand 直接说话，由这个 Stand 处理，和任何钉钉对话的时间线无关。本接口返回这个 Stand 的对话当前所在的会话和其中的轮次（按创建时间从旧到新）。没聊过时后端记下一个空会话再返回：`session_id`、`started_at` 始终有，没有轮次时 `items` 是 `[]`。

Response:

```json
{"session_id":"chat_3f9a1c2b4d5e","started_at":"2026-12-17T10:00:00.123+08:00","items":[]}
```

`items` 的每一项是一条 `InboxItem`：`console_origin` 为 `true`，没有钉钉消息（本人说的话在 `instructions`），`stand_id` 是这个 Stand，`cc_id` 是这个 Stand 的对话 CC（见 `GET /api/cc`），`cc_stacked` 为 `true`，`chat_session` 等于所属会话的 `session_id`，`send_policy` 固定为 `approval`，`subscription_id` 是这个 Stand 的对话范围 `standchat_<stand id>`（不是任何钉钉对话；2026-12-19 之前建的轮次是「我自己」对话的 id，照常列出）。Agent 直接输出的答复在 `reply_draft`，状态为 `pending_reply`。

Stand 不存在返回 404 `{"error":"stand not found"}`，下面两个接口相同。

### POST `/api/stands/{id}/chat`

对这个 Stand 说一句。请求体、大小限制和校验与 `POST /api/subscriptions/{id}/agent` 相同，权限也相同：仅供本人操作，带 Agent 身份头的请求、有 Agent 轮次在跑时不带本人凭据的请求返回 403。

Request:

```json
{"content":"帮我看看这个方案"}
```

Response: 新建的 `InboxItem`（200，`status` 通常为 `queued`）。处理异步进行，进展和其他轮次一样经 `/api/events` 的 `inbox_created`、`inbox_updated`、`agent_event` 等事件推送。

规则：
- 这一轮由这个 Stand 处理：用 Stand 的 Agent（没配就用全局默认的）和从根到它的 `AGENTS.md`，工作目录是 Stand 底下的 `对话` 目录（第一次说话时建好，放一份 `MEMORY.md` 和 `memory/`；这个名字已经是另一个 Stand 时用 `对话-<8 位十六进制>`）。同一个会话里的各轮共用一个缓存的 Agent 会话。
- 每个 Stand 的对话有自己的队列：同一个 Stand 的对话同一时间只跑一轮，还有轮次在跑时新的一轮保持 `queued`，轮到再处理；和别的 Stand 的对话、和各个钉钉对话互不等待（整体并发仍受 `runtime.max_concurrent_sessions` 约束）。排队中的一句可以用 `POST /api/inbox/{id}/steer` 并进同一个 Stand 对话正在跑的那一轮；并进别的轮次返回 409。
- 不依赖任何平台连接：没有「我自己」对话（`owner_name` 非空的订阅）时照样建轮次、得到答复。
- 直接输出只在控制台显示。Agent 提交的对外动作（回复、表情、待办、附件、撤回，沿用「我自己」对话所在的平台、账号和发送目标；没有「我自己」对话时没有发送目标，提交会被拒绝）一律落成草稿（`status` 为 `draft`，带 `action_plan`），本人 `POST /api/inbox/{id}/approve` 之后才执行。这不看「我自己」对话接管 CC 的 `send_policy`；要求 `auto` / `always` 的续接发送被拒绝；对话里的 Agent 不带「我自己」对话的全局管理权限，不能替本人批准。
- 不进 `GET /api/subscriptions/{id}/messages` 的 `pending`，不触发「我自己」对话的接管 CC；在 `GET /api/inbox`、`GET /api/activity` 里照常出现，用 `chat_session` 区分。

### POST `/api/stands/{id}/chat/new`

新开会话：换一个 `session_id`，丢掉缓存的 Agent 会话，下一轮冷启动。之前的轮次留在处理记录里（`GET /api/inbox` 仍能看到，`chat_session` 是旧值），只是不再出现在 `GET /api/stands/{id}/chat`；Stand 的文件和 `对话` 目录里的记忆不动，冷启动时照常读到。无请求体，仅供本人操作（同上）。

Response:

```json
{"session_id":"chat_8b2e4d6f0a1c","started_at":"2026-12-17T11:00:00.456+08:00"}
```

这个 Stand 的对话还有轮次在 `queued` 或 `processing` 时返回 409 `{"error":"这个对话还有一轮在处理，等它结束或中断后再新开会话"}`，会话不变。

### GET `/api/plugins`

返回已安装插件、官方内置插件（`todos`、`calendar`、`workspace`）与社区 Gallery 插件列表。社区列表支持 `?sort=stars|updated`，默认按 `stars` 降序。

已安装插件声明了触发器、动作或技能时，控制台显示 Stand 授权选项。响应中的 `triggers`、`actions`、`skills` 分别对应这些能力。`skills` 仅包含清单声明的插件内相对路径，未声明时省略。

Response:

```json
{
  "plugins": [
    {
      "id": "todos",
      "name": "待办",
      "official": true,
      "builtin": true,
      "installed": true,
      "enabled": true,
      "status": "active",
      "page": "/plugins/todos",
      "preview_url": "",
      "permissions": [
        {"id": "todo.read", "label": "读取你的待办列表与详情", "risk": "read"},
        {"id": "todo.write", "label": "创建待办并标记完成状态", "risk": "external_write"}
      ],
      "granted_permissions": ["todo.read", "todo.write"],
      "stand_ids": null,
      "manifest_path": "plugins/todos/plugin.yaml"
    }
  ]
}
```

### GET `/api/plugins/{id}/recipe`

读取插件的 `RECIPE.md` 正文（支持已安装插件与官方内置目录），供插件库详情弹窗与全局 Stand 查看。

Response: `{"id": "todos", "recipe": "# 待办..."}`

### POST `/api/plugins/{id}/actions/{action}`

Stand 受控执行插件动作的统一入口（供 `cc-stand plugin act <plugin>:<action>` 调用）。后端强制执行权限检查，任一项不满足返回 403：

- 请求带轮次凭证时，CC、Stand、轮次取自当前轮次；`cc_id`、`stand_id`、`item_id` 可以不填，填了必须一致。
- 带有 CC 时，校验归属与 `boundary.allowed_actions`；再校验插件激活、权限已授与 `stand_ids` 白名单。
- 对外写入的动作在 CC 的发送策略为 `approval`，或轮次不属于任何 CC 时拒绝。

Request: `{"stand_id": "root", "cc_id": "cc-xxx", "item_id": "", "params": {"title": "..."}}`

### GET `/api/plugins/watches`

返回每条有效的插件 CC 的检查状态，说明它为什么没有触发。CC 暂停、插件停用或没授权的不在列表里；daemon 没在运行时为空数组。

Response:

```json
{"watches":[{"cc_id":"cc-xxx","last_success":"2026-12-25T10:00:00+08:00","next_check":"2026-12-25T10:01:00+08:00","last_error":"脚本执行失败（exit status 1）","backing_off":true,"pending_hits":3,"failed_hits":1,"last_hit_error":"..."}]}
```

除 `cc_id` 外，没有值的字段省略。`checking_from` 只在检查执行期间出现，这时没有 `next_check`。`pending_hits` 是超出单次上限、等下次检查处理的命中数；`failed_hits` 是重试后仍没能交给 Stand 的命中数。错误说明不含脚本原始输出和凭据。

### POST `/api/plugins/check`

对本地插件目录（`{"dir": "..."}`）或单个清单文本（`{"id": "...", "manifest_yaml": "..."}`）执行无副作用静态校验，供控制台与全局 Stand 复用。

### POST `/api/plugins/{id}/install`（仅本人）

本人确认权限快照后安装插件并激活，落盘 `plugins/<id>/plugin.yaml`、写入 `state.db` `plugins` 表，并广播 SSE `plugins_changed`。来自 Agent 轮次的请求返回 403。

Request: `{"granted_permissions": ["todo.read", "todo.write"], "source_url": "..."}`

### PUT `/api/plugins/{id}`（仅本人）

修改插件 `enabled`、`stand_ids`（或 `reset_stand_ids: true` 恢复全部 Stand）或重审 `granted_permissions`，广播 `plugins_changed`。来自 Agent 轮次的请求返回 403。

### DELETE `/api/plugins/{id}`（仅本人）

卸载插件：删除 `plugins/<id>/` 与控制面授权行；默认保留独立数据目录 `plugin-data/<id>/`（传 `?purge_data=true` 时一并清除）；广播 `plugins_changed`。

### 插件业务接口（待办 #44 与日历 #45）

均在入口校验对应插件处于 `active` 且已授对应权限，写操作校验人工控制鉴权：

- `GET /api/plugins/todos?done=all|false|true&size=100`、`POST /api/plugins/todos`、`POST /api/plugins/todos/{id}/done`
- `GET /api/plugins/calendar/events?start=...&end=...`、`POST /api/plugins/calendar/events`、`PATCH /api/plugins/calendar/events/{id}`、`DELETE /api/plugins/calendar/events/{id}`

### GET `/api/cc?source_kind=&source_ref=&stand_id=&takeover=true`

按来源类型、来源订阅、Stand 和是否接管筛选 CC；空筛选字段不参与过滤，`takeover` 只接受 `true` 或 `false`。

每个对话始终恰有一条接管 CC（`takeover` 为 `true`）：对话建立时、服务启动时由后端补齐，`id` 由后端生成（`cc_` 加 12 位十六进制），`created_by` 为 `system`。`GET /api/cc?source_ref={订阅 id}&takeover=true` 取到的就是这个对话当前交给谁。

`source_kind` 不传时不含 Stand 对话的内部 CC（`source.kind` 为 `chat`、`source.ref` 是 Stand 的 id、`created_by` 为 `system`，每个 Stand 最多一条，`id` 为 `cc_chat_` 加 12 位十六进制）；传 `source_kind=chat` 才列出。它们由后端管理：不计入 `GET /api/stands` 的 `cc_count`，对它们 PUT、DELETE 返回 409。

Response: `{"cc":[CCRule],"semantic_trigger":true}`。列表项在 `CCRule` 之外附带只读字段：`binding_version` 标识这份定义，用于识别过期的选择；不可用时有 `unavailable:true`；`active_task`（`{id,summary}`）是这条 CC 可以引导的在办任务，只给本人，接力轮次不列。

有语义匹配记录时附带 `routing`，按 CC ID 列出当前定义最近 10 次判断。每项有 `id`、`message_id`、`message_at`、`at`、`elapsed_ms`、`stage`、`retry_count`、`retryable` 和 `status`（`routing`、`matched`、`unmatched`、`timeout`、`error`、`unavailable`），可选 `error_kind`、`retry_after_ms`、`round_id`。时间均为毫秒。

按单个对话查询（`source_kind=conversation` 且有 `source_ref`）时另有：`pending_trigger` 表示接管通道有等待处理的触发，`pending_cc_ids` 列出有等待触发的 CC，`aggregate_until_ms` 按 CC ID 给出聚合截止时间，仅供显示。

`when.semantic_trigger` 为 `{"description":"有人请我确认时间或地点"}`，去掉首尾空白后 1 至 500 字，只用于对话来源的 CC 和新对话默认规则。省略 `trigger_keywords` 表示只按描述判断；两者都有时规则优先，未命中再判断描述。

### 定时 CC 与 POST `/api/cc/timer/preview`

`POST /api/cc/timer/preview` 要求 `cc.write`。提交 `{"cron_expr":"0 18 * * *"}`、`{"once_at":"2030-01-02T18:00:00+08:00"}` 或 `{"interval_seconds":7200}` 预览下次时间，返回 `{"next_at":"<RFC3339>"}`，不写入规则。Cron 使用服务端本地时区和五字段表达式。固定间隔使用正整数秒，以 CC 创建时间为起点。新建预览以当前时间估算，编辑间隔时附加 `?cc_id=<ID>`，后端读取原创建时间，找不到定时 CC 返回 404。三种时间只能选一个，格式错误或没有未来计划点返回 400。

通过 `PUT /api/cc/{id}` 创建或整体替换。所属对话限群聊和平台单聊，要求必填。示例请求体如下。

```json
{"stand_id":"stand-1","folder":"日报","source":{"kind":"timer","ref":"sub-1"},"when":{"schedule":{"cron_expr":"0 18 * * *"}},"prompt":"汇总本群今天的进展，只向我汇报。"}
```

定时 CC 不能接管对话或混用消息条件，保存后不能与消息 CC 互转。与消息 CC 共用 `boundary`。省略 `allowed_actions` 或传 `null` 时 CC 层不额外限制动作类型，`[]` 禁止平台和插件动作，非空列表只允许指定动作。`send_policy` 支持 `approval`（默认）、`auto`、`always`。直接向本人汇报不触发外发。`created_by` 由服务端确定。使用 `GET /api/cc?source_kind=timer&source_ref=sub-1` 列出该对话的定时规则。列表项、单条读取和写入响应附带 `next_at`，不可运行时返回 `unavailable:true` 和 `disabled_reason`。暂停用整体替换设置 `state=paused`，删除沿用 `DELETE /api/cc/{id}`。

新建定时 CC 时省略 `binding_version`。通过面板接口替换已有定时 CC（包括暂停和恢复）时，必须传回读取时的 `binding_version`。版本不符返回 409，请重新读取，不能直接覆盖。手动恢复已过期的 Once 返回 400，须先改期。

### Stand 代建定时 CC

`POST /api/internal/timer/{操作}` 供 `cc-stand timer` 使用。服务端校验当前 Proxy 的处理键和轮次凭据、本轮实际交付的本人输入及消息 CC。钉钉「我自己」里实际触发本轮的普通手发消息也可作为本人输入，排除自动发送、回显和背景消息。范围固定为当前群聊或平台单聊、当前 Stand，拒绝由请求体指定身份或对话。定时轮次和派生执行不可代建。

| 操作 | JSON 请求体 | 返回 |
|---|---|---|
| `create` | `{"prompt":"汇总本群今天的进展，只向我汇报","cron":"0 18 * * *"}`，或将 `cron` 换为带时区的 RFC3339 `at` 或正整数 `interval_seconds` | 规则回执 |
| `list` | `{}` | `{"timers":[…]}`，仅含本范围的规则回执 |
| `update` | `id` 和至少一项待修改的 `prompt`、`at`、`cron`、`interval_seconds` 或 `send`。三种时间互斥 | 规则回执 |
| `pause`、`resume` | `{"id":"<CC ID>"}` | 规则回执 |
| `delete` | `{"id":"<CC ID>"}` | `{"id":"<CC ID>","status":"deleted"}` |

规则回执包含 `id`、`state`、`prompt`、`schedule`、`boundary` 以及 `next_at` 或 `disabled_reason`。新建记录 `created_by=stand:<id>`。新建只允许 `reply`，默认 `send_policy=approval`。`send` 仅接受 `approval`、`auto` 或 `always`，省略时保留原策略。修改策略不会改变 `allowed_actions`，动作权限在面板设置。消息 CC 仅决定代建范围，定时 CC 的动作和策略独立配置，改期和恢复保留原权限。并发改派或修改导致写入冲突时返回 409，先重新查询再决定如何处理。

### 临时脚本 CC

沿用 `POST /api/internal/timer/create` 的本人输入、轮次和权限校验。请求包含 `prompt`、`script: {language, code}`，可选 `interval_seconds`（60 到 86400，默认 60）和 `send`（同定时 CC，默认仅允许回复，外发请求批准）。解释器为 `sh`、`bash` 或 `python3`，源码最多 32 KiB。不能指定 Cron 或 Once。返回 `state=paused`、`script_status=pending`，代理可在 `timer list` 中查看同范围摘要。

- `GET /api/cc?source_kind=script&source_ref=<订阅 ID>` 返回 `script_status`、可选的 `script_detail` 和 `next_at`，省略源码和内部运行记录。`next_at` 与 `timer list` 一致，取调度器的实际计划时间，未登记或检查进行中时省略。本人通过 `GET /api/cc/{id}` 获取含 `when.script.code` 和可选 `script_diagnostic` 的详情。异常详情仅在当前后台进程中按版本保留，脱敏后最多 1024 字符，不通过列表或轮次返回。不能用普通 PUT 创建、覆盖或启用脚本。
- `POST /api/cc/{id}/script` 可选操作 `{"action":"test","binding_version":"<详情版本>"}` 仅限本人对待确认、暂停、待登录或受阻的已存脚本试运行。不能提交源码或边界。返回 `{status, detail, elapsed_ms, diagnostic?}`，业务失败 `failed` 也算命中，`auth_required` 和 `blocked` 表示检查受阻。结果不保存，不启用、不推进基准、不入箱。版本过期返回 409，后台未运行返回 503。
- `POST /api/cc/{id}/script` 仅限本人，传 `{"action":"enable","binding_version":"<详情版本>"}`，版本过期返回 409。待确认用 `enable`，监测中用 `pause` 暂停或 `check` 立即检查。`check` 不接收边界，按原规则异步检查，允许提前结束退避，命中会唤醒 Stand。已派发或当前不可调度时返回 409，暂停、需登录或受阻时用 `resume`。启用或恢复可提交完整 `boundary`（同定时 CC），省略则保留。监测没有总时限，业务成功或失败后面板不提供恢复。删除沿用本人 `DELETE /api/cc/{id}`。
- `POST /api/internal/timer/resume` 接受脚本业务命中轮次的 Proxy 传 `{"id":"<本条 CC ID>"}`。仅可恢复本轮对应的 `succeeded` 或 `failed`，不接受其他参数。核对活动轮次、来源、执行者、规则版本和命中事件。禁止跨 CC、启用草稿、覆盖暂停或恢复登录与检查异常。返回同一 `id`、`script_status=watching` 的规则回执。恢复时应用本次命中暂存的新基准，未提供则沿用当前基准。权限不变，下一次按原间隔检查。
- 检查脚本从 `CC_STAND_BASELINE` 读取当前基准。`waiting` 可在首次检查时初始化 `baseline`，已有值时不得更改。`succeeded` 和 `failed` 可选返回 `baseline`（1 到 256 个英文字母、数字或 `._:-`），随事件入箱暂存在本条 CC 的 `script_run.next_baseline`。仅本次命中的 `resume` 成功后生效。本人暂停、重启和检查异常后的手动恢复均不推进基准。
- 检查返回 `blocked` 且 `reason` 为 `unavailable` 或 `timeout`，或执行超时，调度器自动退避。`script_status` 保持 `watching`，列表和详情用只读的 `script_failures` 表示连续失败次数，成功后省略。`script_detail` 只显示固定的失败原因，不暴露原始错误。`next_at` 指向实际下次检查时间，检查执行期间省略。保留基准，不产生轮次。
- 脚本轮次沿用 `timer_due_at`，`script_result` 只含检查结果文案。业务命中的轮次可带 `script_message`，取自检查脚本的 `message` 字符串，最多 256 个字符，仅作为外部数据。业务命中时，轮次及派生执行、追问携带 `script_hit_event_id`，动作和发送权限沿用定时 CC。登录失效或检查受阻时仅向本人报告，Agent 不能执行任务、外发或使用跨订阅协调和 Mission。
- 在平台对话中，本人可用 `POST /api/inbox/{id}/reply` 转发 `pending_reply` 的内容或编辑后的正文。服务端复核原目标和所属 CC 的 `reply` 权限，单次回复不更改规则或发送策略。脚本检查异常时，只有本人能在当前提醒上直接回复或批准草稿，恢复监听后旧提醒失效。

### POST `/api/cc/{id}/retry-route`

本人重新判断一次失败的语义匹配，只影响这条 CC。

Request: `{"route_id":"..."}`，取自 `routing` 中 `retryable` 为 `true` 的项。

Response: `{"status":"queued"}`。记录已更新、配置已变、消息不可重试、还没到可重试时间或后台服务未启动时返回 409。

### GET `/api/cc/{id}`

读取一条 CC。

Response: `CCRule`。不存在时返回 404。

### PUT `/api/cc/{id}`

新增或整体替换一条 CC；路径中的 `id` 覆盖请求体中的 `id`。写入前校验字段、来源订阅和 Stand 均存在。

Request: `CCRule`，例如：

```json
{"id":"cc-1","stand_id":"stand-1","folder":"评审请求","takeover":true,"state":"active","source":{"kind":"conversation","ref":"sub-1"}}
```

Response: 写入后的 `CCRule`。字段、来源订阅或 Stand 非法返回 400；同一来源已有其他接管 CC 返回 409。`source.kind` 为 `document` 时返回 400（请改用 `/api/knowledge/doc-cc`）。写操作要求本人或具备全局权限的 Agent 控制权限。

把对话交给别的 Stand，是用对话那条接管 CC 的 `id` 整体替换它、改 `stand_id`；把 `stand_id` 改回对话自己的 Stand 就是解除绑定。因为每个对话已经有一条接管 CC，用新的 `id` 再建一条接管 CC 一定返回 409。把接管 CC 改成不接管（`takeover` 为 `false`）或改到别的来源时，原来的对话立刻得到一条新的接管 CC，规则同下面的删除。

### DELETE `/api/cc/{id}`

删除一条 CC 及其缓存会话。不存在时返回 404；`source.kind` 为 `chat` 返回 409，`document` 返回 400（请改用 `DELETE /api/knowledge/doc-cc/{id}`）；写操作权限与 PUT 相同（脚本 CC 另限本人）。

删的是接管 CC 时，对话立刻得到一条新的接管 CC（新的 `id`，`created_by` 为 `system`）：交给对话自己的 Stand，`when`、`prompt`、`boundary` 照这类对话的默认规则（不看默认规则的 `stand_id`）；「我自己」对话是 `when.trigger_scope` 为 `all`、`boundary.send_policy` 为 `auto`。会先后广播被删的和新建的两条 `cc_changed`。

Response:

```json
{"status":"ok"}
```

### GET `/api/cc-defaults`

读新对话的默认规则：新私聊（`direct`）和新群聊（`group_mentions`）各一份 CC 形状的模板，存在 `config.yaml` 的 `runtime.default_subscriptions.<kind>`。新对话建立时照着它建接管 CC；改默认规则不回写已有对话。

```ts
type CCDefault = {
  enabled: boolean      // 这类对话是否自动建立；手动添加的对话不看它
  stand_id: string      // "" 表示交给新对话自己的 Stand；否则是一个已有 Stand 的 id，建对话时找不到就交给对话自己的 Stand
  when: CCWhen          // 和 CCRule.when 同义
  prompt: string
  boundary: {
    allowed_actions: string[] | null  // null 全部允许，[] 只整理信息
    send_policy: string               // "" 请求批准，或 "approval" / "auto" / "always"
  }
}
```

Response（没配过时的出厂值）:

```json
{"direct":{"enabled":true,"stand_id":"","when":{"trigger_scope":"others"},"prompt":"","boundary":{"allowed_actions":null,"send_policy":""}},"group_mentions":{"enabled":true,"stand_id":"","when":{"trigger_scope":"others","trigger_keywords":["{me}"]},"prompt":"","boundary":{"allowed_actions":null,"send_policy":""}}}
```

`when.trigger_scope` 为 `none` 表示建立但先不处理。配置文件里完全没有 `default_subscriptions` 一段时两类的 `enabled` 都是 `false`。旧配置里的 `first_match`、`send_policy`、`reply_rules` 读入时映射为 `when.trigger_scope: "none"`（仅 `create_passive` / `create_only`）、`boundary.send_policy`、`prompt`，保存后只剩新字段；`GET /api/config` 的 `runtime.default_subscriptions` 是同一份数据、同一个形状。

### PUT `/api/cc-defaults/{kind}`

整体替换一类默认规则，`kind` 为 `direct` 或 `group_mentions`。写操作权限与 `PUT /api/cc/{id}` 相同；和其他配置写入走同一提交路径，`GET /api/config` 的 ETag 随之变化，并广播 `config_changed`。

Request: `CCDefault`。`enabled` 不传表示不改；`when` 一项都不写时存成这一类的出厂触发条件；`boundary` 可传 `null`，等于全部允许、请求批准；`prompt` 去掉首尾空白。

```json
{"enabled":true,"stand_id":"stand-1","when":{"trigger_scope":"all"},"prompt":"先给结论","boundary":{"allowed_actions":["reply"],"send_policy":"auto"}}
```

Response: 存下的 `CCDefault`。`when`、`boundary` 的校验和 `PUT /api/cc/{id}` 相同，不合规返回 400；`stand_id` 非空但找不到这个 Stand 返回 400（未接入 workspace 时 503）；`kind` 不认识返回 404。

### GET `/api/activity?subscription_id=&stand_id=&limit=100`

从现有 inbox 处理记录生成动态，按 `updated_at` 倒序返回。可按订阅和 Stand 过滤；`limit` 默认 100，最大 500。`title` 优先取回复草稿，否则取首条消息，最多保留前 80 个字符。

Response:

```json
{"entries":[{"id":"round-1","item_id":"round-1","subscription_id":"sub-1","stand_id":"stand-1","cc_id":"cc-1","status":"sent","title":"已处理","at":"2026-12-16T10:00:00Z"}]}
```

树接口、`GET /api/stands`、`PATCH /api/stands/{id}`、`/api/stands/{id}/chat` 的三个接口和 `PUT /api/cc/{id}` 在未接入 workspace 时返回 503 `{"error":"workspace unavailable"}`。

### GET `/api/inbox`

返回当前配置中仍存在订阅的 inbox item 列表。定时 CC 轮次及其派生轮次带有 `timer_due_at`，值为原计划时刻（RFC3339）。

Response: `InboxItem[]`

可选 `view=activity` 返回动态列表摘要，沿用订阅和 Talk 可见性限制，排除独立 Stand 聊天。
每项含轮次 ID、订阅、状态、时间、`revision`、`message`（ID、发送人、原文预览）和
`can_dismiss`，以及按需提供的 `stand_id`、`cc_id`、`triggered_message_ids`、
`send_policy`、`timer_due_at`、`script`、`preview`、`no_reply`、`internal_continuation`、
`plan_id`、`action_count`、`delivery_state`（`uncertain`、`sending`、`failed`）。
原文及结果预览各最多 120 个字符。列表不携带完整行动方案或工具轨迹。
审批前按 ID 读取详情并核对版本、状态和计划 ID，不能用截断预览提交回复。

### GET `/api/inbox/{id}`

读取单个执行流条目。

Response: `InboxItem`

### POST `/api/inbox/{id}/instruction`

向当前执行流追加控制台干预指令。

Request:

```json
{"content":"简短点，不要提 MR"}
```

Response:

```json
{"status":"ok"}
```

### POST `/api/inbox/{id}/steer`

将尚未开始的控制台排队消息合入指定的当前 Proxy 轮次，仅供本人操作。
控制台正常提交使用 `POST /api/subscriptions/{id}/agent`，会先尝试自动引导同通道的活动任务。成功时回执中的 `steered_to` 指向目标轮次。点名时，自动和手动引导都限定在提交时选定的 CC 和任务。

Request:

```json
{"target_id":"current-round-id"}
```

成功返回 `{"status":"ok"}`。源条目和目标指令在一个事务中更新：源变为
`superseded`，新增 `steered_to` 指向目标；同一源与目标的重复请求幂等成功。
若源已开始、目标切换/结束或不属于同一订阅，返回 409，消息保留原位。
已迁移源不允许 `/reprocess`，返回 409；后续操作应指向目标轮次。

### POST `/api/inbox/{id}/approve`

批准当前草稿并按原草稿发送。

Response:

```json
{"status":"ok"}
```

### POST `/api/inbox/{id}/reply`

用控制台输入的内容直接回复。

Request:

```json
{"content":"收到，我来处理。"}
```

Response:

```json
{"status":"ok"}
```

所有正常订阅的控制台 Reply 都先原子提交一份 bridge 生成的单 action plan，再调用 DWS；它与
Agent TurnCommit 共用同一 action claim，不存在两边同时发送的窗口。

### POST `/api/inbox/{id}/recall`

Web 对一条已发送 reply 的人工授权撤回。`id` 是原发送 item；后端创建独立审计 item，并绕过
`send_policy` 的 Agent 审批分支，但仍走 Action Plan 校验和状态机。前端必须先二次确认。

```json
{"plan_id":"plan-previous","action_id":"action-1"}
```

只有同订阅、attempt 状态为 `sent`、且已经唯一绑定 `remote_message_id` 与会话 ID 的正式 reply 可撤回。
成功返回 `{"status":"recalled","item": InboxItem}`；结果不确定时进入 `unknown`，不得自动重试。

### POST `/api/internal/recall/list`

Proxy 的只读目标发现接口。Agent 使用隐式绑定的 `cc-stand recall list`；CLI 根据当前活动 Proxy
Turn 注入 `{"item_id":"current-round"}`，显式 `item_id` 仅保留给内部调试/兼容调用。接口返回该
item 所属订阅中由 cc-stand 持久化的 reply attempt 列表及其本地
`item_id + plan_id + action_id`。该接口不执行撤回，也不把 DWS token、当前 Round item ID 或原始
响应暴露给 Agent。Proxy 必须把查询结果中的本地标识写入 `recall_target` 后通过
`cc-stand act` 提交，不能直接填写或猜测 `openMessageId`。
### POST `/api/inbox/{id}/ignore`

忽略当前条目。

Response:

```json
{"status":"ok"}
```

### POST `/api/inbox/{id}/action-plan/retry`

只重试已经授权且处于可证明失败状态的 Action Plan。`sending` / `unknown` 不可直接重试，必须先核对
远端结果并调用 reconcile。

Request: 无 body。

Response:

```json
{"status":"ok"}
```

### POST `/api/inbox/{id}/action-plan/reply`

替换待审批 Action Plan 中一条尚未执行的 reply 内容。只有计划未批准、item 为 `draft` 且所有
attempt 都是 `pending` 时允许编辑。`plan_id` 必须等于页面当前所见版本，`action_id` 必须指向
reply；保存成功后服务端归档旧计划并返回新的 `plan_id`，其他动作及依赖保持不变。缺少字段、空正文、
未知字段或额外 JSON 值返回 `400`；计划已变化或不再可编辑返回 `409`。

Request:

```json
{"plan_id":"plan-current","action_id":"action-2","content":"修改后的回复内容"}
```

Response:

```json
{"status":"updated","plan_id":"plan-replacement"}
```

### POST `/api/inbox/{id}/action-plan/reconcile`

核对 Action Plan 的 unknown 投递结果。`executed` 是必填布尔值：`true` 表示远端已执行，bridge
据此收敛为成功；`false` 表示确认未执行，bridge 才允许进入安全重试路径。缺少 `executed`、传
`null`、未知字段或额外 JSON 值均返回 `400`。

Request:

```json
{"executed":false}
```

Response:

```json
{"status":"ok"}
```

### POST `/api/internal/execute/start`

Proxy 发起 Execution 的内部接口。正常 Turn Context 调用只携带任务参数，bridge 由订阅环境解析
内部 item/revision；以下显式字段只供 turn 外调试兼容：

```json
{
  "item_id":"round-1",
  "task":"检查 CI",
  "revision":7,
  "new":true,
  "name":"ci-check"
}
```

bridge 在订阅 mailbox 内先吸收已经排队的人类消息，再比较内部 revision 和已提交 plan。stale 或
plan 已提交时不会创建 Execution run；正常路径 interrupt 当前 turn，再用最新 delta 重入同一 Round。

### POST `/api/inbox/dismiss-all`

将符合忽略条件的草稿和明确失败项标记为 `ignored`，保留原记录。
带筛选条件的「全部忽略」使用 `batch-dismiss`，按确认时的 ID 集合提交。

Response:

```json
{"dismissed":5}
```

### GET `/api/inbox/blocked`

聚合所有订阅中阻塞 Round 推进的条目：item 为 `failed`，或任一 attempt 为
`sending` / `unknown` / 不可确认。终态条目不出现。结果按账龄从长到短排序。
`delivery_state` 为 `failed` / `uncertain` / `sending`；`suggested_action` 为
`retry`（确定失败可重放）/ `reconcile`（先核对远端结果）/ `restart`（sending
卡住，建议重启 daemon 后再核对）。

Response:

```json
[
  {
    "id": "round-1",
    "subscription_id": "sub-1",
    "subscription": "测试群",
    "status": "failed",
    "delivery_state": "failed",
    "error": "dws send failed",
    "age_seconds": 3600,
    "suggested_action": "retry"
  }
]
```

### POST `/api/inbox/batch-retry`

批量重试确定失败的 Action Plan。逐条复用单条 retry 的校验：只重放可证明
`failed` / `partial_failed` 的 attempt；`sending` / `unknown` / 不可确认的条目
逐条拒绝并在 `results` 中给出原因，不会整批失败。`ids` 必填、去重、最多 500 个。

Request:

```json
{"ids":["round-1","round-2"]}
```

Response:

```json
{
  "retried": 1,
  "results": [
    {"id": "round-1", "ok": true},
    {"id": "round-2", "ok": false, "reason": "unknown delivery state"}
  ]
}
```

### POST `/api/inbox/batch-dismiss`

按 ID 批量忽略条目。只接受结果明确的 `draft` / `failed` 条目。
独立 Stand 聊天、发送或撤回途中、投递结果不明的条目会被拒绝。写入前再次校验，
逐条在 `results` 中返回结果和失败原因。`ids` 必填、去重、最多 500 个。

Request:

```json
{"ids":["round-1","round-3"]}
```

Response:

```json
{
  "dismissed": 1,
  "results": [
    {"id": "round-1", "ok": true},
    {"id": "round-3", "ok": false, "reason": "status \"processing\" is not dismissible"}
  ]
}
```

### POST `/api/inbox/{id}/reprocess`

重新处理当前 inbox item。

Response:

```json
{"status":"queued"}
```

### GET `/api/search/person?q=墨陌`

通过 DWS 搜人。

Response:

```ts
type Contact = {
  name: string
  nick: string
  userId: string
  openDingTalkId: string
  department: string
}
```

### GET `/api/search/group?q=效果`

通过 DWS 搜索当前用户可见群聊。

Response:

```ts
type Group = {
  title: string
  openConversationId: string
  memberCount: number
  myRole: string
  groupType: string
  createAt: string
}
```

注意：该接口依赖 `dws auth login` 的本机登录态。登录态失效时会返回 DWS 的 auth error。

### GET `/api/sessions`

返回 session 映射。

Response:

```ts
Record<string, string>
```

### POST `/api/dws/cross-org-authorization`

为当前 DWS 账号授予「跨组织数据授权」，并解除因缺少该授权而被隔离的订阅摄取。

Request:

```ts
type DWSCrossOrgAuthorizationInput = {
  subscription_id?: string
  profile?: string
  grant_type: "timed" | "permanent"
  ttl?: string
  confirmed: boolean
}
```

Response:

```ts
type DWSCrossOrgAuthorizationResponse = {
  status: string
  profile: string
  organization?: string
  grant_type: "timed" | "permanent"
  ttl?: string
  expires_at?: string
  message?: string
  resolved_subscriptions: string[]
  replay_scheduled: boolean
}
```

语义：
- 该授权对整个 DWS 账号生效（底层为官方命令 `dws chat data-auth cross-org --all`），不是按会话授权；`confirmed` 必须为 `true`，否则返回 400。
- 底层授权维度为 `scope=chat.data:cross-org`、`grantCategory=data`、`grantParams={"targetOrgId":"*"}`：只授予 chat 数据读取，不含发送、撤回、群管理，但覆盖**所有**外部组织而非单个会话——包括尚未订阅和之后新增的外部组织会话，因此前端必须按「账号级放行」而不是「单会话放行」来提示。DWS 仍会在宿主应用弹出确认并记录审计；`dws` 没有列举或撤销已有授权的子命令（`chat data-auth`、`chat chmod`、`pat` 下均只有授予），因此推荐 `timed`，到期自动失效是唯一的自助回滚方式。
- `grant_type` 只允许 `timed` 或 `permanent`；`timed` 必须带 `ttl`，取值范围 1h～720h，格式为 Go duration（如 `24h`、`168h`）。DWS 另有 `once`/`session` 策略，但前者短于一次轮询周期、后者需要 session id，不适合后台摄取，故未开放。
- `subscription_id` 优先于 `profile`：两者同时传入时按订阅的 `source.profile` 定位组织，因为隔离记录是用订阅上的这个写法落的。订阅不存在返回 404；空 profile 解析为 primary 账号的精确 selector。
- 授权成功后只解除**该账号**的 `cross_org_unauthorized` 摄取隔离（见 `resolved_subscriptions`）。匹配同时接受精确 selector、corpId 和空标签三种写法，其中空标签仅代表 primary 账号；其他账号的隔离不动，因为本次授权并不覆盖它们。
- `resolved_subscriptions` 必为数组（可能为空）。当带 `subscription_id` 且该订阅仍有 active 的 `cross_org_unauthorized` 隔离、却因其 `issue.profile` 已与被授权账号不一致（落行后订阅换过 profile 或经历 rebind）而未被本次解除时，接口仍返回 200 且 `resolved_subscriptions` 不含它，服务端记一条 warn。因此调用方不能仅凭空数组判断成败：这既可能是「本来就没有要解除的」，也可能是「指名的那条没被覆盖」。
- `status` 反映 dws 命令的返回，不代表授权已生效：DWS 可能仍要求在钉钉客户端二次确认，此时回补会失败并重新隔离。
- 回补是异步的：`replay_scheduled` 表示已排队一次后台轮询（已有回补在跑时为 `false`）。接口不在请求内同步跑 `PollOnce`——`pollCycleMu` 是不感知 context 的互斥锁，等锁时间无法被请求超时约束。隔离期间跳过的窗口由会话扫描逐个补齐，会话较多时需要多轮轮询。
- DWS 登录态失效、账号已变化或授权被拒返回 409。

### GET `/api/dws/active-profiles`

返回当前 DWS 账号的活跃组织清单，供前端候选列表做组织标签展示与显式选择。

Response:

```ts
type ActiveProfile = {
  profile: string        // 组织 tag；主组织为空字符串
  organization: string   // 组织名；不可用时为「组织名称不可用」
  primary: boolean
  current: boolean
}
type Response = ActiveProfile[]
```

语义：
- 复用 `dws profile list` 发现；DWS 不可用时返回错误，前端静默降级为无组织名标签。
- 仅用于展示，不改变任何配置。

### 新建单聊订阅的显式组织门禁

`POST /api/subscriptions`、`PUT /api/config`（仅限 ID 不在基线中的新增订阅）与
`POST /api/subscriptions/:id/fork` 共用同一规则（见
`docs/require-org-on-subscribe-design.md`）：

- `source.type == "user"` 且 `source.profile` 为空时，后端探测 `dws profile list`
  并把空 profile 物化为当前主组织的显式稳定 selector 后落库。
- 无法确认主组织（DWS 不可用或无活跃组织）时返回 400，配置不落盘；文案提示
  从候选列表选择带组织标签的会话或显式填写 `source.profile`。
- 存量订阅（ID 已在基线）不受该门禁影响；群订阅本期不受影响。

### POST `/api/poll-once`

手动触发一次拉取。

Response:

```json
{"new_messages":0}
```

### GET `/api/daemon/status`

返回 daemon 运行状态。

Response:

```ts
type DaemonStatus = {
  running: boolean
  pid: number | string | null
}
```

### POST `/api/daemon/start`

启动 daemon。

Response:

```json
{"status":"started"}
```

### POST `/api/daemon/stop`

停止 daemon。

Response:

```json
{"status":"stopped"}
```

### GET `/api/events`

Server-Sent Events。前端应打开一个长连接，用于刷新控制台状态。

响应头在连接建立时立即发出，并带 `X-Accel-Buffering: no`：经云桌面流网关等反向代理访问时，缺少该头会被缓冲，
响应头、心跳和事件都到不了浏览器。无事件时每 20 秒发送一次 `: ping` 注释心跳。

事件类型：

| event | payload | 语义 |
| --- | --- | --- |
| `subscriptions_changed` | `Subscription[]` | 订阅增删改 |
| `tree_changed` | `{paths:string[]}` | workspace 树或文件变化，包含受影响的旧路径、新路径及父目录；后端给对话建、删它自己的 Stand 时也发（`paths` 含 `conversations` 和该 Stand 的路径） |
| `cc_changed` | `{id:string}` | CC 新增、更新或删除；后端给对话补接管 CC 时也发 |
| `cc_trigger_pending` | `{subscription_id:string}` | 有消息命中触发条件，正在聚合；刷新这个对话的 CC 列表 |
| `cc_routing` | `{subscription_id:string}` | 语义匹配记录有变化；刷新 CC 列表 |
| `inbox_created` | `InboxItem` | 新消息进入处理 |
| `inbox_updated` | `InboxItem` | 状态或字段更新 |
| `proxy_decision` | `InboxItem` | Subscription Proxy 已给出决策 |
| `agent_event` | `InboxItem` | proxy 或 execution session 产生事件 |
| `reply_draft_ready` | `InboxItem` | 草稿已生成 |
| `knowledge_proposals_changed` | `{ item_id }` | 资料修改建议新增或已处理 |
| `reply_sent` | `InboxItem` | 回复已发送 |
| `inbox_failed` | `InboxItem` | 处理失败 |
| `inbox_ignored` | `InboxItem` | 已忽略 |
| `user_instruction` | `InboxItem` | 控制台追加了干预指令 |
| `action_plan_reconciled` | `{id:string,executed:boolean}` | 用户核对未知投递并明确记录是否已执行 |

### 事项的归属与台账

- `GET /api/missions` 的 `records[]`、`GET /api/missions/{id}` 的 `record`，以及 `start`、`update`、`archive`、`reopen` 的返回，在原有字段之外都可能带：

```json
{
  "origin_cc_id": "cc_release",
  "origin_stand_id": "stand_a",
  "requester": {"user_id": "u1", "name": "甲", "source_message_id": "m1", "sent_at": "2026-12-01T17:00:00+08:00", "text": "看下登录报错"},
  "assignment": {"state": "unconfirmed", "stand_id": "stand_b", "confirmed_stand_id": "stand_a"},
  "follow": {"since": "2026-12-02T09:00:00Z", "reminder_days": 7},
  "members": [{"user_id": "u2", "name": "乙"}],
  "brief": {"agreed": "用下划线", "blocked": "", "next": "等样例", "by": "stand", "by_round": "round_1", "stand_id": "stand_a", "updated_at": "2026-12-05T09:00:00Z", "ledger_seq": 8},
  "work": {
    "status": "waiting",
    "waiting": [{"seq": 5, "who": "requester", "text": "给出样例", "since": "2026-12-03T09:00:00Z", "by": "stand"}],
    "stopped": [{"reason": "no_progress", "entry": {"seq": 9, "kind": "followup", "created_at": "2026-12-05T10:00:00Z", "by": "stand", "text": "已经催过一次"}}],
    "feedback": {"seq": 4, "message": {"message_id": "m3", "user_id": "u1", "name": "甲", "sent_at": "2026-12-03T16:00:00+08:00", "agent_sent": "no", "text": "样例下周给"}},
    "behind": {"followup": 1}
  }
}
```

- `GET /api/missions` 按 `updated_at` 倒序，`limit` 默认 25、至多 100，还有下一页时带 `next_offset`。很久没有动静的事项因此排在最后，要找停住的就取到底。
- 没有来源 CC 的事项（升级之前建的，和本人用命令行、接口建的）没有 `origin_cc_id` 和 `assignment`。`assignment.state` 为 `active`、`unconfirmed`（已改派，等本人确认）或 `cc_missing`（来源 CC 已删除，没有 `stand_id`）。`requester` 可能没有。
- `GET /api/missions/{id}` 另有 `ledger`，是最近 50 条经过，按 `seq` 升序；更早的还有时 `ledger_more` 为 true。每条有 `seq`、`kind`、`created_at`、`by`（`stand`、`owner`、`bridge`），按种类另有 `stand_id`、`by_round`、`part`、`text`、`baseline`、`state`、`reason`。`kind` 现有 `followup`、`question`、`pending`、`dismissed`、`follow_changed`、`members_changed`、`state_changed`、`stand_confirmed`、`cleared`，遇到不认识的照常列出。单条正文超过 2000 字会截断。
- `POST /api/missions/{id}/confirm-stand`：来源 CC 改派之后，本人确认由新的 Stand 接着跟。请求 `{"stand_id":"stand_b"}`，取自 `assignment.stand_id`。CC 这时又换了 Stand、已删除，或者事项没有来源 CC，返回 409 `mission_stand_changed`，重新读取后再让本人决定。重复确认同一个 Stand 不多记。只给本人，带 Agent 身份的请求返回 403，全局 Agent 也一样。
- `POST /api/missions/{id}/archive` 可带 `reason`：`done` 或 `cancelled`。`POST /api/missions/{id}/reopen` 重新打开。两者重复调用都不多记。`update` 可带 `request_id`，同一个标识换了内容返回 409 `request_id_conflict`。
- `follow` 没有就是没开长期跟进。`members` 是关注成员，至多 5 个。`brief` 是摘要里由人写的三部分和这一版的出处，没写过就没有；只写过目标或进展时，三部分可能都是空的。
- `work` 由后端现算，不能写；旧事项也有，别的对话里的参与者没有。`status` 为 `following`（Stand 跟进中）、`waiting`（等对方）或 `ended`。`waiting[].who` 为 `requester`、`member`、`owner`、`external`，只有 `member` 带 `user_id`、`name`。`stopped[].reason` 为 `no_progress`、`listen_stopped`、`end_proposed`，`entry` 是最后一条记录或那条提议，可能没有。`feedback` 是对方最近一次的原话，没有时照实说明台账里还没有。`agent_sent` 为 `yes`、`no`，平台没有标明时不带。`behind` 是摘要写完之后各种类又多了几条，有它就提示摘要可能已落后。
- 台账各种类的字段：跟进记录有 `text`，可以带 `message`；本人只点了「知道了」或「再等 7 天」时没有 `text`；抄下的旧版另有 `part`（`goal`、`context`、`progress`、`agreed`、`blocked`、`next`）。`question` 有 `expects`、`wait_for`、`text`。`pending` 有 `purpose`（`end`）和可选的 `reason`。`dismissed` 的 `ref` 是它了结的序号；`state_changed` 的 `ref` 是它采纳的提议。`follow_changed` 有 `state`（`on`、`off`）和 `reminder_days`。`members_changed` 有 `state`（`added`、`removed`、`requester`）和 `person`，换发起人时 `message` 是原来那位的来源消息。
- `POST /api/missions/{id}/update` 可带 `brief`，三部分都可省略，省略的不改；超过 1000 字返回 400 `mission brief is too long`。
- `POST /api/missions/{id}/note`：`{"text":"..."}`，本人可以不带 `text`，表示看过了，提醒和多听从这时重新算。`/expect`：`{"text":"...","wait_for":{"who":"member","user_id":"u2"}}`，`text` 超过 300 字会截断。`/drop`：`{"seq":5}`，撤掉一条等待条件。三者返回 `{"mission_id","seq","status"}`，`status` 分别为 `recorded`、`waiting`、`dropped`。
- 以下只给本人，返回更新后的事项，带 Agent 身份的请求返回 403，全局 Agent 也一样：
  - `/follow`：`{"on":true,"reminder_days":7}`，天数 1 到 365，不填是 7。没有来源 CC 或它已删除时开不了，返回 403 `mission_cc_required`。
  - `/members`：`{"change":"add","user_id":"u2","name":"乙"}`，`change` 为 `add` 或 `remove`。没有 `user_id` 返回 400 `user_id_required`，超过 5 个返回 409 `too_many_members`。
  - `/requester`：`{"source_message_id":"m7"}`，取来源对话里这条消息的发送人，找不到返回 404 `source_message_not_found`；或者 `{"user_id":"u3","name":"丙"}`，这时没有来源消息。
  - `/decline-end`：`{"seq":9}`，取自 `end_proposed` 的 `entry.seq`。已经处理过返回 409 `proposal_settled`。采纳就是调用 `/archive`。
- 结束会一起关掉长期跟进，重新打开不恢复。事项结束之后，除 `update`、`reopen`、`archive`、`confirm-stand` 之外的写都返回 409 `mission_archived`。
- Agent 用 `/api/internal/mission/{start,list,show,update,note,expect,drop,archive,reopen}`。`note` 的 `message_id` 只收本轮的触发消息。开着长期跟进时 `archive` 返回 `{"status":"accepted","reason":"end_proposed","seq":9}`，事项没有结束。Stand 建的等待条件同时至多 3 条，超出返回 429 `throttled`；撤本人建的返回 403 `condition_not_own`。清单里的 `work.recent[]` 是最近 5 条跟进记录。`start` 可带 `source_message_id`，不是本轮触发消息时返回 400 `message_not_in_round`；返回的 `same_source_missions[]` 是同一条消息在本对话里已经建过的事项。不是来源 CC 的轮次写，返回 403 `mission_cc_required`；改派之后还没确认，返回 403 `mission_stand_unconfirmed`。给 Agent 的事项不含任何 `user_id`、`by_round` 和 `agent_sent`，`work.stopped` 里只有 `end_proposed`，另有 `read_only`、`summary_only`（只给了标题和发起人，全文用 show）和 `note`。别的对话里的参与者拿不到 `requester`、归属字段和 `ledger`。

### Stand 接力与自唤醒

接力（Continuation）共用事件收件箱。`send`、`reply`、`wake` 的回执 `kind` 分别为 `delegate`、`result`、`wake`。`id` 使用 `cont_` 前缀，调用方应原样传回。收件箱轮次的 `continuation` 字段记录接力关系。Proxy 只接收 `stand_continuation` 中用于处理和回传的字段。

- `POST /api/internal/continuation/{targets,send,reply,wake,pending,cancel}` 是 CLI 入口。受信任的本机 owner 凭证和当前 Proxy 的处理键、Turn 凭证两种身份互斥。Proxy 必须让 `proxy_subscription_id` 与身份头一致，不得指定发起方。本人对 send、reply、wake 必须传 `from_cc` 或 `from_stand` 之一。
- `targets` 返回 `targets[]`，每项给出 `name`、`stand_id`，有 `cc_id` 的项另含对话名和工作子目录。`send` 在 `stand_id`、`cc_id` 中选一个。`reply` 传 `in_reply_to`，目标和事项从原请求解析。`wake` 传 `at`（RFC3339）或 `after`（时长）。三者都传 `content`，上限 64,000 字节；send、wake 可传 `mission_id`、`request_id`。返回 `id`、`kind`、`status`，可选 `duplicate`、`not_before_ms` 和 `blocked`。
- `pending` 列出可取消的等待，`cancel` 接受 `id`。Proxy 只能查看、取消本通道登记的等待。本人可不指定来源查看和取消全部。错误 400 表示输入不合法，403 表示身份或协作范围不满足，409 表示幂等冲突、目标已变化、定时关闭或等待已领取。
- `GET /api/continuations` 限本人，返回 `entries` 数组，含待唤醒记录及最近 100 条接力事件。每项提供发起与目标的 scope、Stand、CC，事件类型、更新时间和状态。`round_status`、`returned`、`blocked` 分别记录轮次状态、是否已内部回传、是否因超过跳数而停下。`POST /api/continuations/{id}/cancel` 只允许本人取消尚未领取的等待，已交付时返回 409。`continuation_changed` 仅用于触发刷新。
- 接力轮次沿用 `subscription_message` 和可选关联的 Mission。判定外发、审批和动作结果仍读取现有 `action_plan` 与 `action_attempts`，不能根据接力完成状态推导。

## 推荐前端数据组织

1. 左侧订阅列表来自 `GET /api/subscriptions`，badge 来自 `GET /api/inbox` 中未完成条目数。
2. 中间消息流来自 `GET /api/subscriptions/{id}/messages`，按 `create_time` 升序展示。
3. 右侧执行观察面板来自 `GET /api/inbox` 或 `GET /api/inbox/{id}`，按 `subscription_id` 合并展示；`events.session_id` 仅用于显示当前恢复点和历史底层会话。
4. 所有页面都监听 `/api/events`。收到事件后，不直接拼局部状态；重新拉取当前页需要的数据，避免状态漂移。

## 更新记录

| 日期 | 变更 |
| --- | --- |
| 2026-12-29 | 新增文档变化触发 CC（#38）与改稿沉淀入口：`GET`/`POST /api/knowledge/doc-cc`、`PUT`/`DELETE /api/knowledge/doc-cc/{id}`（`CCSource.kind="document"`，`/api/cc` 拒绝写入/修改 `document` 来源，应用内改名/移动同步更新 `source.ref`，事件来源 `document`）；新增 `POST /api/knowledge/distill-draft`（本人改稿后手动触发原 Stand 在控制台对话起草知识修改建议） |
| 2026-12-28 | 事项新增 `follow`、`members`、`brief`、`work`；新增 `POST /api/missions/{id}/{note,expect,drop,follow,members,requester,decline-end}`；开着长期跟进时 Agent 的 `archive` 只记成提议，返回 `end_proposed` |
| 2026-12-28 | 事项新增来源 CC、发起人和 `assignment`，详情新增 `ledger`；新增 `POST /api/missions/{id}/confirm-stand`、`/reopen`，`archive` 可带 `reason`；写已有事项只归来源 CC，新增 `mission_cc_required`、`mission_stand_unconfirmed` |
| 2026-12-28 | 新增资料查阅与修改建议：`/api/internal/knowledge/*`、`/api/knowledge/snapshot`、`/api/knowledge/proposals`、`/api/knowledge/shared`、`/api/knowledge/origin`、`/api/knowledge/recent-changes`、`/api/stands/{id}/knowledge`；`InboxItem` 新增 `knowledge_reads`、`knowledge_proposals`；新增 `knowledge_proposals_changed` 事件；Stand 不能再直接写知识文档 |
| 2026-12-28 | `POST /api/plugins/{id}/actions/{action}` 在轮次里以当前轮次的 CC 和 Stand 为准；发送策略为 `approval` 时拒绝对外写入 |
| 2026-12-25 | 新增 `GET /api/plugins/watches`；插件的 `triggers[]` 新增 `command`、`timeout_sec`；日历新增 `after_event`、待办新增 `overdue` 触发器；插件触发的轮次归触发它的 CC（`cc_id`、`stand_id`、`cc_stacked`），消息 id 以 `plugin-event-` 开头 |
| 2026-12-23 | 对话 CC 支持语义匹配与点名：`GET /api/cc` 新增 `binding_version`、`active_task`、`routing` 和聚合进度，`when` 新增 `semantic_trigger`；新增 `POST /api/cc/{id}/retry-route`；`POST /api/subscriptions/{id}/agent` 新增 `target`、`context_message_ids`；新增 `cc_trigger_pending`、`cc_routing` 事件 |
| 2026-12-19 | Stand 对话是独立的范围：轮次的 `subscription_id` 为 `standchat_<stand id>`，各 Stand 的对话各自排队；`POST /api/stands/{id}/chat` 不再因为没有「我自己」对话返回 409。叠加 CC 的轮次在自己的通道上排队，不再等对话自己的轮次 |
| 2026-12-17 | Stand 对话：`POST /api/stands/{id}/chat` 不再返回 501，新增 `GET /api/stands/{id}/chat`、`POST /api/stands/{id}/chat/new`；`InboxItem` 新增 `chat_session`；`GET /api/cc` 默认不含 Stand 对话的内部 CC（`source.kind` 为 `chat`） |
| 2026-12-17 | 每个对话始终有一条接管 CC 和一个自己的 Stand：新建订阅、服务启动时由后端补齐；删除接管 CC 后回到对话自己的 Stand；Stand 新增 `conversation_id`、`placeholder`，`PATCH /api/stands/{id}` 新增 `name`（起名转正与改名）；workspace 根目录保留 `conversations`，根目录列表和最近文件不显示它；新增 `GET /api/cc-defaults`、`PUT /api/cc-defaults/{kind}`；`runtime.default_subscriptions.<kind>` 改为 CC 形状，移除 `first_match`、`send_policy`、`reply_rules`；删除订阅时连带删除它还没起名的 Stand |
| 2026-12-16 | 新增 workspace 树、Stand、CC、插件占位和动态接口；树与 CC 变化新增 `tree_changed`、`cc_changed` SSE 事件；删除订阅时连带删除其 CC |
| 2026-09-01 | 修复面板一键到底：`/api/dws/fix` 接受可选 body `{"one_click": true}`，同轮直接落盘存量固化（歧义订阅归入当前主组织），`unified_repair` 新增 `org_bound`（本轮固化条数）与 `cross_org_applied`（解除隔离的订阅数）；新增 `GET /api/dws/repair-preview` 只读两分类计数（`org_unclear_*` / `cross_org_unauthorized`，不触发修复、不发 DWS 命令）供右上角徽标面板渲染；`/api/dws/stock-migration/confirm` 保留为兜底入口。契约见 `docs/unified-subscription-repair-design.md` |
| 2026-09-01 | `/api/dws/fix` 的 `unified_repair` 新增 `stock_migration` 存量固化预览（`entries`：每条空 profile 单聊将钉的组织与依据 default/evidence；`manual`：主组织无法判定项，证据冲突归入默认主组织并标注）；空 profile 单聊不再折进 `manual_required`。新增 `POST /api/dws/stock-migration/confirm`：消费最近一轮预览做保 ID 窄增量改绑，逐条返回 confirmed/skipped；无待确认预览时 400。契约见 `docs/stock-blank-subscription-migration-design.md` |
| 2026-09-01 | 新建单聊订阅显式组织门禁（空 profile 物化主组织 / 无法确认 400）；新增 `GET /api/dws/active-profiles` |
| 2026-08-28 | `/api/dws/fix` 响应新增 `unified_repair` 结构化汇总（rebound 数、跨组织批量授权已提交/失败账号、需手动处理订阅清单）；跨组织批量授权固定 24h timed、账号级全量，契约见 `docs/unified-subscription-repair-design.md` |
| 2026-07-15 | 补齐 Action Plan/Attempt wire schema、revision 执行栅栏和未知投递 reconciliation 契约 |
| 2026-07-02 | 新增发送策略 `always`，表示 `reply` 与 `reply --draft` 都直接发送 |
| 2026-06-10 | 移除发送策略 `draft_only`，`send_policy` 仅保留 `approval` / `auto` 两个值；同步移除 `Decision.send_policy_override` 中的 `draft_only` |
