# cc-stand 与 task-intake 的 CLI 交接

更新：2026-09-23。本文说明两条 CLI 交接流程及其实现边界。

## 两件事

1. cc-stand 的对话 Agent（Proxy）判断需要交任务，直接调用 task-intake CLI，读取结果后回复用户。
2. task-intake 的通知程序调用 cc-stand CLI，把状态消息发到指定订阅。消息进入已有审批和发送流程，不交给 Agent 改写。

```text
用户消息 → Proxy → task-intake work-item admit → 受理结果 → Proxy 回复
任务状态变化 → task-intake 通知程序 → cc-stand subs send → 审批或发送到订阅
```

任务状态、路由和处理过程由 task-intake 持有；cc-stand 只负责提交和消息投递，不轮询或复制任务生命周期。CLI 内部调用自己的本地服务。

## 提交任务

Proxy 使用 `cc-stand handoff-id --title <标题> --description <内容> --json` 取得 `subscription_id` 和 `request_id`。此命令使用当前 Proxy 轮次的既有上下文和 capability，由服务端保存标识；不创建 Execution、不提交任务，也不发送消息。没有有效轮次时返回错误。

随后 Proxy 直接调用：

```text
task-intake work-item admit <request_id>
  --title <同一标题>
  --description <同一内容>
  --source-type cc-stand
  --source-tenant <subscription_id>
  --request-id <request_id>
  --format json
```

实际命令配置在 Proxy 的「需求交接」工作角色中。task-intake 必须在 Proxy 所在机器可执行，并预先配置 `source_type=cc-stand`、`source_tenant=订阅 ID` 的处理规则。任务只是交给外部系统受理，不需要为此调用 `cc-stand execute`。Execution 仍保留原有工程任务能力。

只靠 context-file 绑定订阅的 Agent（当前是 OpenClaw Gateway）拿不到 Proxy 环境变量，裸命令会以「需要当前 Proxy 轮次的上下文」失败。因此编译系统提示时，若可编辑 Prompt 确实要求 `cc-stand handoff-id`，就在角色模块后面额外给出一行带 `--context-file <路径>` 前缀、占位符已引用的同一条命令；环境变量绑定的 Agent 不产生这个代码块。前缀是 Agent 传输属性，不进跨仓命令形状，可编辑 Markdown 里仍写裸命令。

同一订阅、同一来源消息、同一标题和内容使用同一个持久化请求 ID；一条消息中的不同任务分别取 ID。标题和内容在重试中保持原样，超时后不换 ID 补交。已有的文件锁、原子写入和 task-intake 请求去重继续使用。这份记录只保存提交标识，不保存任务进度。

不带 `--stable-key` 时上面这条按来源消息区分的规则不变。需要把同一业务对象的多张卡片收成一次交接时，在仍处于当前 Proxy 轮次的前提下加上 `--stable-key <业务键>`（例如 `mr-30272985`）。同一订阅、同一业务键恒返回同一个 `request_id`，不看来源消息、轮次或进程是否重启。业务键会去掉首尾空白；全空白、超长或含空格与 `|` 等非法字符直接报错，不会退回来源消息键。大小写区分。首次写入的标题和内容被记成指纹：之后换正文仍要这个键时命令失败，不返回标识，已保存的 `request_id` 也不改。这样第二次卡片不会拿着另一份正文去提交，避免对端以同一 `request_id` 回报 `idempotency_conflict`。Execution 环境里这条命令依旧拒绝。回执仍然只有 `subscription_id` 和 `request_id`。取舍见 [业务键设计](handoff-stable-key-design.md)。

Proxy 读取 JSON 回执后只回复一次：

- 受理成功：可以说“已提交”，不能说“已开始”或“已完成”。
- `routing_status=unmatched`：说“已保存，但尚未配置处理规则”，给出工作项 ID。
- `routing_status=matched`：说“已受理，等待处理”；不推断任务已经开始。
- 老回执缺少路由信息：如实说明受理结果，后续到 task-intake 查看。
- 超时或断连：结果不明，只能使用原 ID、原参数重试；明确拒绝则说明原因。提交失败不转交 Execution 自行执行任务。

`handoff_kind`、`peer_id` 和 Execution 环境中的交接标识不再用于这条链路。`prompt show`、`prompt subscription show` 和 `prompt preview` 按退役方案的字段名与指令形状提醒迁移，判据同时覆盖未填写的占位符和已填写的登记行，因此把 `peer_id:` 填成真值不算已迁移；内置预设用否定句提到这些词，重新载入预设不会触发提醒。

## 发送状态消息

```sh
printf '%s' '任务已完成，回归测试通过。' | cc-stand subs send <subscription-id> \
  --source task-intake --request-id <event-id> --stdin --json
```

`--source` 是来源标签，用于投递记录和去重，不是调用凭证。入口接受可信本机进程调用，不宣称只有 task-intake 进程可以使用。删除专用的 `program_notify.enabled` 和调用方/订阅白名单，不增加另一套程序权限配置。

Execution 环境（`CC_STAND_EXEC_ID` 已注入的 Agent 执行路径）内这条入口由 CLI 在本地按 `not_authorized` 拒绝，退出非 0，不打服务端也不发消息：execution agent 只返回结果，不借这个入口外发。这不是通用安全边界——本机任何普通进程仍可调用，Execution 里的进程也能清掉该变量再调；它只关掉 Agent 执行路径这条最容易误触的通道。task-intake 的通知程序作为普通本机进程运行时不受影响；若它被 Execution 的 shell 直接拉起并继承了该变量，同样会被拒绝。

继续使用订阅已有规则：订阅必须存在并启用，允许主动发送（`allow_extended_send`），目标可以寻址。`send_policy=approval` 时等待审批；`auto`/`always` 按已有策略投递。程序通知不使用本人手动直发的 `DirectSend` 或 `HumanAuthorized`，也不直接调用 DWS。真正发送前再次检查订阅状态和发送限制，因此首次发送、审批和重试不会绕过停用的订阅。已经开始的网络发送不能靠随后停用撤回。

受理时冻结的是订阅 ID，不是解析后的会话目标：去重键和投递记录只保存 `subscription_id`，投递、审批和重试都按当前配置重新解析目标。因此订阅改绑（换群、换单聊对端或换 profile）之后，操作员显式重试旧记录会把同一条通知发往新会话。这是有意语义，不是缺陷：通知跟随订阅这个逻辑目标，而不是快照一个可能已经作废的会话地址。需要锁定原会话时不要改绑该订阅，或改绑后不再重试旧记录。

本人原有 `cc-stand subs send <id> <text...>` 保持原行为。浏览器通知命令 `cc-stand notify` 与这里无关。

### 去重与结果

通知键为 `(source, subscription_id, request_id)`：相同键、相同正文返回原记录当前状态；相同键、不同正文返回 `conflict`，不新建消息。去重记录和通知消息在同一事务中保存，重启后继续有效。重复查询已存在记录不因订阅随后停用而变成一条新通知。

程序模式 stdout 为 JSON，诊断写 stderr。保留现有字段 `request_id`、`delivery_id`、`status`、`error_code`；`pending_approval` 只表示待审批，`sent` 才表示发送成功，`unknown` 不得作为普通失败自动重发。底层的失败恢复、审批和投递记录继续由已有 Action Plan 流程管理。

## 兼容与健康检查

`cc-stand health --json [--source task-intake] [--config <path>]` 仍然只访问带超时的健康旁路，并从同一配置文件读取订阅列表。`--config` 只选择打哪个 cc-stand 实例（隔离联调用），不参与授权。健康成功只说明服务可响应，不证明消息可发送。

构建时未注入 version/commit 的二进制，`cli_version` 与 `cli_commit` 输出 `null`，不回显 `dev`/`none` 占位串；判据复用 `doctor` 的 `buildStamp.stamped()`，与 `server_version`/`server_commit` 的「不可得即 null」同口径。文本面此时显示 `cli: unknown`。

健康读失败一律 fail-closed：stdout 为空 + 退出非 0，不输出半截信封，也不引入「部分成功」。stderr 诊断区分三类原因，三者修复动作不同：`配置文件不可读`（缺失 / 无权限 / 路径是目录）、`配置内容非法`（YAML 解析或 Validate 失败，消息带配置路径）、`无法连接 cc-stand 服务`（连接被拒，或健康旁路超过 2s 上限，超时时消息带实际上限）。服务端确实回了非 2xx 时保留 `server error (<status>)` 原文，不改写成「不可达」。配置读失败发生在任何 HTTP 之前。

为兼容 task-intake 当前的严格 JSON 解析，暂时保留健康 JSON 的 `program_notify` 字段与键序：`enabled=true` 表示本机程序入口存在；指定 `--source` 时 `source_authorized=true` 仅为旧消费者兼容值，不表示来源经过身份认证。订阅的 `notify_allowed` 根据已有的启用状态和主动发送设置计算。普通文本输出不再展示程序授权开关。将来两边同时升级消费者后再删除这些兼容字段。

旧 YAML 中的 `program_notify` 被忽略，不再控制通知。升级后需要停止通知时，使用订阅已有的停用或主动发送设置。

## 交接契约

本节是 cc-stand 与 task-intake 双向 CLI 交接的跨仓规范契约：只写命令形状与判据，不写实现位置、行号或交付状态。对端文档是 `task-intake:docs/cc-stand-cli-handoff.md`。两侧按各自文档风格排版，判据语义必须一致；一致性由「同批修改 + 各自守卫」保证（见「变更纪律」），**不再**要求逐字相同，也不再比对行数或哈希。上文各节写的是 cc-stand 侧实现边界，判据与本节冲突时以本节为准。

三条 cc-stand 命令（`handoff-id`、`subs send`、`health`）都带同一个可选位 `[--config <path>]`：只选择打哪个 cc-stand 实例（隔离联调用），不参与授权；缺省时走各自的默认配置解析顺序。

### 提交面（cc-stand → task-intake）

```text
cc-stand handoff-id --title <标题> --description <内容> --json [--config <path>]
task-intake work-item admit <request_id> --title <同一标题> --description <同一内容> --source-type cc-stand --source-tenant <subscription_id> --request-id <request_id> --format json
```

- `handoff-id` 只在 Proxy 轮次内取标识：需要当前轮次的订阅与 capability，**在 Execution 进程内硬拒绝**（`CC_STAND_EXEC_ID` 非空即拒绝），拒绝时退出非 0 + stderr 诊断。它不建任务、不提交任务、不发消息。
- 标识由 cc-stand 服务端持久化：同一订阅、同一来源消息、同一标题与内容复用同一个 `request_id`；标题与正文在重试中逐字保持，超时不换 ID 补交。
- `handoff-id` 回执键序：`subscription_id`、`request_id`。Proxy 直接用回执里的两个值调 `work-item admit`，不经 Execution 传话，也不从执行上下文取订阅 ID。
- `admit` 回执键序：`work_item_id`、`task_ids`、`created`、`routing_status`、`routing_code`、`routing_reason`。
- `routing_status` ∈ {`matched`, `unmatched`, `null`}；旧回执或尚未同步路由的来源三项均为 `null`。
- `routing_status=matched` 允许 `task_ids` 为空数组：**受理 ≠ 派发**。消费方不得把 `task_ids` 非空当作 `matched` 的必要条件，也不得据空数组判为 `unmatched` 或失败。
- 相同 `(source_item_id, request_id)` 重放原回执，不重新路由；同键不同正文 → `idempotency_conflict`（受理面拼写，不属于通知面枚举）。

### 通知面（task-intake → cc-stand）

```text
cc-stand subs send <subscription-id> --source <label> --request-id <id> --stdin --json [--config <path>]
```

- flag 可出现在订阅 ID 之前或之后；正文只从 stdin 读取，换行与 `--xxx` 字面量逐字保留（正文里的 `--xxx` 是正文，不是选项）。
- 未知选项、缺参或非法参数一律回机器结果 `invalid_request`，不得以用法文本退出、不得把用法写到 stdout。
- 正文上限 **64000 字节**（= `bridge.ProgramNotifyMaxBodyBytes`），且不得为空或纯空白；超限或为空按 `invalid_request` 拒绝，不截断发送。改这个常量必须同批改两侧文档：本仓守卫直接从代码读出该常量并与本节字面量做 parity。
- stdout 只写单行机器结果 JSON，stderr 只写诊断。
- 信封键序固定为 `request_id`、`delivery_id`、`status`、`error_code`：前三键恒在（可为 `null`）；`error_code` 一旦出现必为第四键，成功时不得出现该键。
- `request_id` 尽可能原样回显；仅 `invalid_request` 时允许为 `null`。
- 不变量：`status` 非空 ⇔ `delivery_id` 非空 ⇔ 已受理；`delivery_id` 为 `null` 时不得出现 `status=unknown` 或 `error_code=unknown_result`。
- `--source` 是 **fail-open 的来源标签，不是凭证**：拼错不影响受理，只改变去重键与投递记录里的来源名。

`status`（5 个）与退出码：

| status | 现语义 | 退出码 |
|---|---|---|
| `accepted` | 已受理、投递记录已建立且仍在途；不得记为已发送 | 0 |
| `pending_approval` | 等待本人批准；不得记为已发送 | 0 |
| `sent` | 按 cc-stand 的平台投递判据确认成功 | 0 |
| `failed` | 确定未送达；细分原因走投递记录与 stderr | 非 0 |
| `unknown` | 投递记录已建立，但最终是否送达无法确认；配 `error_code=unknown_result` | 非 0 |

`error_code`（7 个）与现语义：

| error_code | 现语义 |
|---|---|
| `not_found` | 目标订阅不存在或未保存在存储中 |
| `disabled` | **订阅停用**（唯一含义；已无「程序通知停用」半义） |
| `not_authorized` | **非本机回环调用，或在 Execution 进程内调用**（判据：`CC_STAND_EXEC_ID` 非空，与 `handoff-id` 的 Execution 硬拒绝同源）。Execution 这一条由 CLI 在本地判：**在读 stdin 与任何网络调用之前**，所以拒绝时零外发、也不依赖服务端是否可达；同一调用里的参数形状错误仍先按 `invalid_request` 回报，不得被改写成 `not_authorized` |
| `extended_send_denied` | 订阅未开启扩展发送（`allow_extended_send=false`），**或目标当前不可寻址**（群缺 target、单聊缺对端 open id） |
| `conflict` | 同去重键、不同正文；不借用原记录标识 |
| `invalid_request` | 参数不可解析或非法：缺 `--source` / `--request-id` / 订阅 ID、未带 `--stdin`、显式关闭 `--json`、未知选项、正文为空或超上限、`request_id` 全空白 |
| `unknown_result` | 只随 `status=unknown` 出现；`delivery_id` 为 `null` 时不得出现 |

- 退出码判据：`accepted` / `pending_approval` / `sent` → 0；`failed` / `unknown` 与六个未受理码 → 非 0。
- 未受理形状：`request_id` 原样回显（`invalid_request` 允许 `null`）、`delivery_id=null`、`status=null`、`error_code` 为六码之一、退出非 0。
- `internal_error` 形状：stdout 为空 + 退出非 0 + stderr 说明原因；**不得新增枚举之外的第 8 个错误码**。
- 消费方映射：`unknown` → task-intake 既有 `indeterminate`；空 stdout + 非 0 → 按不可确认处理，同键同正文安全重试。重试不得换键（换键即新消息、新配额），也不得把结果不明当失败处置或当新通知补发。

### 去重与目标语义

- 去重键为 `(source, subscription_id, request_id)`，**三段各自裁剪首尾空白后参与摘要**；正文以调用方原始字节的摘要比对，不含平台包装。
- 同键同正文 → 返回原投递记录的当前状态（`delivery_id` 为原记录 ID），不新建、不重复占配额；订阅随后停用也读回放，不会变成一条新通知。
- 同键异正文 → `conflict`，退出非 0，原记录保持不变。
- **受理时冻结的是订阅 ID，不是解析后的会话目标**：投递、审批与重试都按当前配置重新解析目标。
- 订阅改绑（换群、换单聊对端或换 profile）之后，对旧记录的一次显式重试会把同一条通知发往新会话。这是**有意语义，不是缺陷**：通知跟随订阅这个逻辑目标，而不是快照一个可能已作废的会话地址。需要锁定原会话时不要改绑该订阅，或改绑后不再重试旧记录。

### 只读健康面（task-intake → cc-stand）

```text
cc-stand health --json [--source task-intake] [--config <path>]
```

- 信封十键且键序固定：`status`、`daemon_running`、`active_turns`、`last_poll_at`、`server_version`、`server_commit`、`cli_version`、`cli_commit`、`program_notify`、`subscriptions`；不得出现额外键。
- 成功恒 `status=ok`、退出 0；`daemon_running=false` 与 `subscriptions` 空数组都是成功信封内的事实，不是失败。
- `active_turns` 只是数据：任何消费方不得把它解释为不可发或不健康，不进入退出码、`status` 取值或任何合成判据。
- 只读、无出站副作用：不带 `request_id`、不做去重，可随时重发；且必须在 agent turn 卡死或存储慢 I/O 时仍可响应（旁路调用带超时上限，超时归入下面第三类诊断），否则「读不到」与「对端卡住」不可区分。
- `last_poll_at` 为 `null` 表示从未轮询，消费方不得判为故障；非 `null` 时为 RFC3339，「曾轮询但陈旧」仍可按陈旧告警，陈旧阈值不属于本契约。两种状态必须可区分。
- 未 stamp 的构建：`cli_version` / `cli_commit` 为 `null`，不回显占位串；`server_version` / `server_commit` 不可得时同为 `null`，仅诊断降级，不判失败。
- 失败形态：stdout 为空 + 退出非 0 + stderr 人可读诊断；不输出半截信封、不引入「部分成功」、不新增错误码、不复用通知面 `error_code` 枚举。
- stderr **三类可区分诊断**，修复动作不同：`配置文件不可读`（缺失 / 无权限 / 路径是目录）、`配置内容非法`（解析或校验失败，消息带配置路径）、`无法连接 cc-stand 服务`（连接被拒，或健康旁路超过上限，超时消息带实际上限）。服务端确实回了非 2xx 时保留状态码原文，不改写成「不可达」。配置读失败发生在任何 HTTP 之前。
- 消费方 fail-closed：未知键、键序不符或类型不符一律读作「无法确认」，不猜测一个合法值；失败读一律读作「不可用（可退避重试）」，不得坍缩为没有订阅 / daemon 未运行 / 从未轮询；不得据 stderr 做版本特征识别或断言对端版本旧。
- `program_notify.enabled` 与 `program_notify.source_authorized` 是**为兼容 task-intake 的严格解码器保留的常量**（分别为 `true` 与「带 `--source` 时 `true`」），只表示本机程序入口存在，**不构成授权证明**，也不表示来源经过身份认证；`program_notify.source` 原样回显 `--source`，未带时为 `null`。两侧消费者都升级后同批删除这三个兼容键。
- **可发性只看 `subscriptions[].notify_allowed`**（= 订阅 `enabled` && `allow_extended_send`）；未带 `--source` 无法求值时为 `null`。`enabled` 与 `notify_allowed` 只用于展示与提前诊断，绑定与路由解析仍只按 id 与 name。健康读成功只说明服务可响应，不证明消息可发送。

### 鉴权口径

- `--source` 是来源标签，不是凭证；**不再有程序通知专用总开关与调用方/订阅白名单**，旧 YAML 里的 `program_notify` 段被忽略、不控制通知。
- 唯一闸门是订阅既有规则：订阅存在且启用、`allow_extended_send`、`send_policy`（`approval` 等待审批，`auto` / `always` 按策略投递），以及真正发送前对订阅状态与发送限制的复检；首次发送、审批与重试都不得绕过停用的订阅。已经开始的网络发送不能靠随后停用撤回。
- 程序通知入口只接受本机回环调用；来源名不参与授权。
- Execution 收口（`CC_STAND_EXEC_ID` 非空即拒）**不是通用安全边界**：本机任何普通进程仍可调用这个入口，Execution 里的进程也能清掉该变量再调，服务端仍只按回环判据放行；它只关掉 Agent 执行路径这条最容易误触的通道，消费方不得把它读成身份认证或权限控制。
- 对 task-intake 的后果：通知程序作为普通本机进程运行时不受影响。cc-stand 侧只按 `CC_STAND_EXEC_ID` 是否非空判，不识别调用方身份；对端登记的现状是其子进程环境为最小允许集、**不透传 `CC_STAND_EXEC_ID`**，所以 worker 即使由 Execution 的 shell 拉起通常也不带该变量，操作员在 Execution shell 里手工跑 `subs send` 才会被拒。
- **不使用本人手动直发**：`HumanAuthorized` 与 `Direct` 均为 `false`，也不直接调用 DWS；无参数的 `subs send <id> <text…>` 是本人手动入口，不是程序通知的兼容回退。

### 变更纪律

任何一侧修改本节的命令形状、字段与键序、枚举拼写、退出码判据或判据语义，必须在同一批修改两侧文档，并在 MR 描述点名对端路径 `task-intake:docs/cc-stand-cli-handoff.md`（跨仓引用一律写「仓名:仓内路径」，不使用相对链接）。两侧各有一条文档守卫钉住本侧判据句：本仓 `web/scripts/docs.test.mjs`，对端 `task-intake:server/tests/test_cc_stand_cli_handoff_contract.py`。守卫的职责是「判据句被删或被改写就红」，**不再比对逐字文本、行数或哈希**：排版差异合法，判据语义分叉不合法。

## 旧方案修正

- 撤回本 CR 为交接新增的 Execution 环境注入、按消息保存的临时派发映射和对应测试，保留原有 Execution 派发契约。
- 把受理命令和稳定标识的读取移到 Proxy，删除两层 Agent 传话要求。
- 删除专用通知开关和白名单，保留订阅限制、审批、去重和真实投递结果。
- 文档和回归测试按两条 CLI 路径更新。

测试结果、未完成项和两端联调记录统一发布到 [CR 30223518 的评论](https://code.alibaba-inc.com/alidingtalk-dws/cc-stand/codereview/30223518)。

具体配置和可复制示例见[使用指南](user-guide/peer-handoff.md)。
