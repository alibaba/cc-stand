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

### GET `/api/subscriptions/{id}`

读取单个订阅。

Response: `Subscription`

### PUT `/api/subscriptions/{id}`

整体更新单个订阅。

Request: `Subscription`

Response: `Subscription`

前端保存局部字段时应先读当前订阅，再合并 patch 后 PUT，避免覆盖 `source`、`execution`、`rules`。

### DELETE `/api/subscriptions/{id}`

删除订阅，同时删除 `source.kind=conversation` 且 `source.ref` 指向该订阅的全部 CC。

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

Response: `InboxItem`

### GET `/api/tree?path=`

列出 workspace 中指定目录的一层内容；`path` 为相对 workspace 根目录的路径，省略或为空表示根目录。

Response:

```json
{"entries":[{"kind":"folder","name":"资料","path":"资料"},{"kind":"stand","name":"评审","path":"评审","id":"stand-1"}]}
```

### GET `/api/tree/file?path=`

读取 workspace 中的 Markdown 文件。响应同时携带 `ETag` 响应头。

Response:

```json
{"path":"README.md","content":"# 文档","etag":"etag-1"}
```

### PUT `/api/tree/file?path=`

写入 Markdown 文件。`If-Match` 请求头可空；非空时按读取所得 ETag 做乐观并发检查。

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

在 `parent` 目录下新建普通目录或 Stand。`agents` 是 Stand 的 `AGENTS.md` 初稿，仅 `kind=stand` 使用。

Request:

```json
{"parent":"","name":"评审","kind":"stand","agents":"处理评审请求"}
```

Response: 新建普通目录时返回 `Entry`；新建 Stand 时返回：

```json
{"id":"stand-1","name":"评审","path":"评审","parent_id":"root"}
```

目标已存在返回 409，父目录不存在返回 404，路径或 `kind` 非法返回 400。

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

Response: `Entry`，其中 `path` 为重命名后的路径。移动和重命名时，路径非法返回 400，目标不存在返回 404，名称冲突返回 409。

### GET `/api/tree/recent?limit=`

列出 workspace 里最近改过的 Markdown 文件，按修改时间从新到旧；同一时间按路径升序。`limit` 默认 20，收敛到 1–100，不是整数返回 400。只含磁盘上真实的 `.md` 文件，跳过点开头的目录和文件，不含根目录的 `USER.md`，不跟符号链接。

Response:

```json
{"files":[{"path":"评审/笔记.md","name":"笔记.md","modified_at":"2026-12-16T10:00:00Z"}]}
```

### GET `/api/stands`

列出全部 Stand（含根 Stand），并统计指向各 Stand 的 CC 数量。`character` 是头像形象，没设时省略；`description` 是该 Stand `AGENTS.md` 的第一行正文（跳过标题和空行，去掉行首的列表、引用标记，最多 120 个字符），没有时省略。

Response:

```json
{"stands":[{"id":"root","name":"root","path":"","parent_id":"","cc_count":0},{"id":"stand-1","name":"评审","path":"评审","parent_id":"root","character":"coding","cc_count":2,"description":"准备评审材料"}]}
```

### PATCH `/api/stands/{id}`

改 Stand 用的 Agent 和头像形象，写进该 Stand 的 `.stand/stand.yaml`。字段不传表示不改；Agent 传空串表示用默认，名字必须是已配置的 Agent 或已注册的 Agent 类型；`character` 传空串表示清掉，须匹配 `[a-z0-9_-]{0,32}`。写操作要求本人或具备全局权限的 Agent 控制权限。

Request:

```json
{"proxy_agent":"subscription_proxy","execution_agent":"","character":"coding"}
```

Response: 改后的 Stand（不含 `cc_count`、`description`）。Agent 名不认识或 `character` 不合规返回 400，Stand 不存在返回 404。

### POST `/api/stands/{id}/chat`

Stand 对话入口预留；当前固定返回 501。

Response:

```json
{"error":"not implemented"}
```

### GET `/api/plugins`

返回插件列表；当前尚未开放插件，固定为空数组。

Response:

```json
{"plugins":[]}
```

### GET `/api/cc?source_kind=&source_ref=&stand_id=&takeover=true`

按来源类型、来源订阅、Stand 和是否接管筛选 CC；空筛选字段不参与过滤，`takeover` 只接受 `true` 或 `false`。

Response: `{"cc":[CCRule]}`。

### GET `/api/cc/{id}`

读取一条 CC。

Response: `CCRule`。不存在时返回 404。

### PUT `/api/cc/{id}`

新增或整体替换一条 CC；路径中的 `id` 覆盖请求体中的 `id`。写入前校验字段、来源订阅和 Stand 均存在。

Request: `CCRule`，例如：

```json
{"id":"cc-1","stand_id":"stand-1","folder":"评审请求","takeover":true,"state":"active","source":{"kind":"conversation","ref":"sub-1"}}
```

Response: 写入后的 `CCRule`。字段、来源订阅或 Stand 非法返回 400；同一来源已有其他接管 CC 返回 409。写操作要求本人或具备全局权限的 Agent 控制权限。

### DELETE `/api/cc/{id}`

删除一条 CC 及其缓存会话。不存在时返回 404；写操作权限与 PUT 相同。

Response:

```json
{"status":"ok"}
```

### GET `/api/activity?subscription_id=&stand_id=&limit=100`

从现有 inbox 处理记录生成动态，按 `updated_at` 倒序返回。可按订阅和 Stand 过滤；`limit` 默认 100，最大 500。`title` 优先取回复草稿，否则取首条消息，最多保留前 80 个字符。

Response:

```json
{"entries":[{"id":"round-1","item_id":"round-1","subscription_id":"sub-1","stand_id":"stand-1","cc_id":"cc-1","status":"sent","title":"已处理","at":"2026-12-16T10:00:00Z"}]}
```

树接口、`GET /api/stands` 和 `PUT /api/cc/{id}` 在未接入 workspace 时返回 503 `{"error":"workspace unavailable"}`。

### GET `/api/inbox`

返回当前配置中仍存在订阅的 inbox item 列表。

Response: `InboxItem[]`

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
控制台正常提交仍使用 `POST /api/subscriptions/{id}/agent`，不会自动引导。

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

批量将所有非终态 inbox item 标记为 ignored（一键已读）。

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

按 ID 批量忽略条目。只接受 `draft` / `failed` 且未绑定 Mission 的条目；
其余逐条拒绝并在 `results` 中给出原因。`ids` 必填、去重、最多 500 个。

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
| `tree_changed` | `{paths:string[]}` | workspace 树或文件变化，包含受影响的旧路径、新路径及父目录 |
| `cc_changed` | `{id:string}` | CC 新增、更新或删除 |
| `inbox_created` | `InboxItem` | 新消息进入处理 |
| `inbox_updated` | `InboxItem` | 状态或字段更新 |
| `proxy_decision` | `InboxItem` | Subscription Proxy 已给出决策 |
| `agent_event` | `InboxItem` | proxy 或 execution session 产生事件 |
| `reply_draft_ready` | `InboxItem` | 草稿已生成 |
| `reply_sent` | `InboxItem` | 回复已发送 |
| `inbox_failed` | `InboxItem` | 处理失败 |
| `inbox_ignored` | `InboxItem` | 已忽略 |
| `user_instruction` | `InboxItem` | 控制台追加了干预指令 |
| `action_plan_reconciled` | `{id:string,executed:boolean}` | 用户核对未知投递并明确记录是否已执行 |

## 推荐前端数据组织

1. 左侧订阅列表来自 `GET /api/subscriptions`，badge 来自 `GET /api/inbox` 中未完成条目数。
2. 中间消息流来自 `GET /api/subscriptions/{id}/messages`，按 `create_time` 升序展示。
3. 右侧执行观察面板来自 `GET /api/inbox` 或 `GET /api/inbox/{id}`，按 `subscription_id` 合并展示；`events.session_id` 仅用于显示当前恢复点和历史底层会话。
4. 所有页面都监听 `/api/events`。收到事件后，不直接拼局部状态；重新拉取当前页需要的数据，避免状态漂移。

## 更新记录

| 日期 | 变更 |
| --- | --- |
| 2026-12-16 | 新增 workspace 树、Stand、CC、插件占位和动态接口；树与 CC 变化新增 `tree_changed`、`cc_changed` SSE 事件；删除订阅时连带删除其 CC |
| 2026-09-01 | 修复面板一键到底：`/api/dws/fix` 接受可选 body `{"one_click": true}`，同轮直接落盘存量固化（歧义订阅归入当前主组织），`unified_repair` 新增 `org_bound`（本轮固化条数）与 `cross_org_applied`（解除隔离的订阅数）；新增 `GET /api/dws/repair-preview` 只读两分类计数（`org_unclear_*` / `cross_org_unauthorized`，不触发修复、不发 DWS 命令）供右上角徽标面板渲染；`/api/dws/stock-migration/confirm` 保留为兜底入口。契约见 `docs/unified-subscription-repair-design.md` |
| 2026-09-01 | `/api/dws/fix` 的 `unified_repair` 新增 `stock_migration` 存量固化预览（`entries`：每条空 profile 单聊将钉的组织与依据 default/evidence；`manual`：主组织无法判定项，证据冲突归入默认主组织并标注）；空 profile 单聊不再折进 `manual_required`。新增 `POST /api/dws/stock-migration/confirm`：消费最近一轮预览做保 ID 窄增量改绑，逐条返回 confirmed/skipped；无待确认预览时 400。契约见 `docs/stock-blank-subscription-migration-design.md` |
| 2026-09-01 | 新建单聊订阅显式组织门禁（空 profile 物化主组织 / 无法确认 400）；新增 `GET /api/dws/active-profiles` |
| 2026-08-28 | `/api/dws/fix` 响应新增 `unified_repair` 结构化汇总（rebound 数、跨组织批量授权已提交/失败账号、需手动处理订阅清单）；跨组织批量授权固定 24h timed、账号级全量，契约见 `docs/unified-subscription-repair-design.md` |
| 2026-07-15 | 补齐 Action Plan/Attempt wire schema、revision 执行栅栏和未知投递 reconciliation 契约 |
| 2026-07-02 | 新增发送策略 `always`，表示 `reply` 与 `reply --draft` 都直接发送 |
| 2026-06-10 | 移除发送策略 `draft_only`，`send_policy` 仅保留 `approval` / `auto` 两个值；同步移除 `Decision.send_policy_override` 中的 `draft_only` |
