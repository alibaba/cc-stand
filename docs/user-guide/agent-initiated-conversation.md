# 从 Agent App 发起临时单聊

`cc-stand talk` 让工程里的 Agent 主动联系一位钉钉联系人，再把对方的新消息带回发起操作的
App 原聊天。Agent 继续当前任务，完成后显式关闭这次监听。一次模型回答结束时，监听仍会
保留，方便等待对方回复。

当前实现范围是**本机 Codex Desktop 原聊天 + 钉钉单聊**。原 App 忙时，CLI 支持
`codex queue` 就将回复排入同一个原聊天的 App Queue，当前轮结束后继续处理；空闲时直接
启动下一轮。旧 CLI 不支持 Queue 时，消息留在 cc-stand 的持久队列，等待空闲后投递。
其他 Agent App、Codex TUI、跨机器回流和群聊暂不支持。

App 接受排队尚不代表模型已处理。cc-stand 保留本批消息和关闭保护，直到确认它进入原聊天的
实际轮次。入队结果不明时只读对账，不重复入队；正在排队的消息不能被一次普通 close 丢弃。
协议、收据和验证边界见[设计说明](../agent-initiated-conversation-design.md)。

## 准备条件

- 本机安装的 CLI 和正在运行的 server 都包含 `talk` 命令；可先运行 `cc-stand talk --help`。
- server 的 daemon 已运行，目标组织的 DWS 已登录，并且可以读取、发送该联系人的单聊。
- Codex Desktop 原聊天可达，其原生 thread ID 与工作目录能够准确确认。
- 已确认联系人的 OpenID 和明确的组织 profile；不能仅凭显示名选人，也不能省略组织。

从本地开发环境新启动服务时可以运行：

```sh
cc-stand server --start-daemon
```

已有 server 时先查看其 daemon 状态，需要时启动同一服务里的 daemon：

```sh
cc-stand daemon status --json
cc-stand daemon start --json
```

不要再启动指向同一数据目录的第二个 server。`talk` 是短请求，持续读取与回流由现有 daemon
负责，Agent 无需挂着 shell 等回复。daemon 停止时，`start` 和 `send` 会失败；仍然可以查询状态
或尝试结束已有监听。

所有命令都接受 `--config <配置路径>` 和 `--json`。结果默认写 stdout，错误写 stderr；调用失败
时退出非零，不输出成功回执。`talk` 只连接本机 loopback server，不接受浏览器调用。

## 绑定发起操作的原聊天

发起、继续发送、结束监听都需要同一组来源参数：

```sh
--agent codex --session '<原 App thread ID>' --cwd '<原 App 工作目录>'
```

`--session` 是 Codex Desktop 的原生聊天 ID。不要使用 cc-stand 的 execution registry ID，
也不要按标题、最近更新时间或同目录中的其他 session 猜测。

CLI 默认 `--agent codex`、`--cwd` 为当前目录。如果调用环境有 `CODEX_THREAD_ID`，CLI 使用它
作为默认 `--session`；显式参数优先。仅在该变量确实属于当前 App 聊天、当前目录就是该聊天的
工作目录时才能省略参数。缺少 session 时直接报错，不会寻找“最近聊天”。

以下命令中的 ID、OpenID、profile 和目录都是占位符，使用前需要替换。

## 发起消息

```sh
cc-stand talk start \
  --to '<联系人 OpenID>' --profile '<组织 profile>' \
  --agent codex --session '<原 App thread ID>' --cwd '<原 App 工作目录>' \
  --request-id '<本次发起操作的稳定 ID>' --ttl 24h --stdin --json <<'EOF'
请确认这次接口调整需要兼容哪些调用方。
EOF
```

正文只从 `--stdin` 读取，保留换行与空行，最长 64 KiB，不能全为空白。命令不接受位置参数中的
消息正文。`--ttl` 默认 24 小时，允许 1 分钟至 7 天，以整数秒指定，例如 `30m`、`24h`、`168h`。
租期限制监听资源，不限制原工程任务的执行时长。

bridge 先核对原 App、消息读取起点和单聊归属，再登记临时监听、提交首条发送计划。对方快速
回复时也可以先保存；首条消息待审批期间不会把这些消息直接当作已发起对话的回复唤醒 App。

发送沿用现有 Action Plan：

- 目标有匹配的长期订阅时，沿用该订阅当前的发送策略与权限。
- 没有长期订阅时，默认 `approval`，需要在控制台审批首条及后续消息。
- 没有 `--auto` 提权参数。已有订阅被停用、只读或禁止主动发送时会拒绝发起。
- 同一单聊已有活动任务、草稿、未决发送或另一个临时对话时，返回 `route_conflict`，先处理
  已有工作，再使用明确的新请求发起。

历史纯文本输出，以及没有发送计划、发送尝试或执行占用的旧失败记录，会保留在原订阅中，
不要求先清理它们才能发起新对话。临时监听期间，这些旧记录也不能另行重跑后台任务；先结束
临时监听后再操作。真实的未决发送、执行占用或尚未处理的计划仍会阻止接管。

待审批消息显示在控制台首页工作台的临时对话卡片中，可以使用现有的批准、忽略操作；卡片
显示明确的联系人与组织供核对，不需要先创建长期订阅。临时卡片不提供长期订阅的配置或
主动指令入口。监听关闭后，已登记的外发记录仍保留在 Inbox 中供审计。

成功回执包含 `talk_id` 和 `event_id`。保存它们：`talk_id` 用来继续操作，`event_id` 是已观察
进展的标识，结束监听时需要提供。重复执行同一发起请求时，保持来源、目标、正文、租期和
`--request-id` 不变；完全一致只返回原记录，改变内容复用同一 ID 会报 `conflict`。关闭后的
同一个发起请求也只返回原记录；独立的新任务需要新的发起 ID。

## 收到回复后继续任务

对方新消息会作为带来源标签的外部内容，进入原 App 的同一个聊天。输入包含 `talk_id`、本批
`event_id`、消息与操作提示。原聊天正在运行时先保存排队，不抢占活动 turn，也不切到后台
恢复 session 或新建聊天。

Agent 应结合已有工程上下文处理消息。需要向对方进一步追问或反馈时，显式调用：

```sh
cc-stand talk send '<talk-id>' \
  --agent codex --session '<原 App thread ID>' --cwd '<原 App 工作目录>' \
  --request-id '<本条消息的稳定 ID>' --stdin --json <<'EOF'
已确认兼容范围，调整完成后再同步结果。
EOF
```

目标联系人、组织和原聊天沿用已有绑定，`send` 不能改绑到其他人。每条独立消息使用不同的
稳定请求 ID；同一条消息超时重试时，ID 和正文必须保持不变。App 内普通最终回答只留在 App，
不会自动变成钉钉消息。

首条消息尚待审批、发送中或结果不明时，新的 `send` 返回 `first_send_pending`，不会创建第二条
发送计划。先处理首发审批或对账，得到平台 accepted 后再继续发送；不必等待下一次轮询把
状态切到 active。同一已登记请求的原样重试仍返回原回执，不新建计划。早期版本已创建的
后续草稿也必须等待首发成功，不能通过先批准最新卡片改变发起顺序。

临时监听期间，对方新增消息由原 App 处理，原长期订阅不会再为同一批消息生成第二份自动
回复。长期订阅配置和历史会保留；监听结束后的新消息恢复原订阅规则。

## 查看状态

```sh
cc-stand talk status '<talk-id>' --json
cc-stand talk list --json
```

状态查询不需要来源参数。回执中的字段分别表达不同事实：

| 字段 | 应如何理解 |
| --- | --- |
| `talk_id` | 这次临时对话的稳定标识 |
| `event_id` | 最近一批公开进展的标识；不能代替 Agent 实际处理该批消息 |
| `origin`、`target` | 固定绑定的来源 App 聊天、工作目录和目标单聊，发送前可据此核对 |
| `send_policy` | 本次发送实际采用的策略，新目标默认为 `approval` |
| `daemon_running` | 通过真实 server 查询时的 daemon 状态；停止时不会继续轮询和回流 |
| `listen_status` | `opening` 表示准备中，`active` 表示已启用；`closed`、`expired`、`failed` 表示已停止新增回流 |
| `send_status` | `pending_approval` 仍待审批；`accepted_pending` 已登记但尚未取得平台接受证据；`accepted` 表示平台接受；`failed` 表示明确失败；`unknown` 表示结果待确认 |
| `origin_status` | 原 App 最近一次检查得到的状态，例如 `busy`、`idle`；不是实时在线保证 |
| `pending_count` | 已进入回流队列、尚未证明在原 App 启动的消息数，包含已排入 App Queue 的消息；不含首发待审批上下文 |
| `app_delivery_status` | 本次投递状态：`queued` 为 App 已排队、`accepted` 为已启动原轮次、`sending` / `unknown` 需等待或对账 |
| `app_queue_id` | 本批真实队列 ID；不是 turn ID，也不表示 App 完整队列长度或位置 |
| `blocked_reason` | 当前无法继续的原因；有值时先核对原因 |
| `expires_at` | 监听租期截止时间 |

命令退出成功不等于消息已发出。平台 `accepted` 不证明对方收到，App 接收下一轮也不证明任务
完成。状态展示可能受轮询间隔影响，需要结合待审批记录和阻塞原因判断。

## 完成后结束监听

Agent 判断不再需要对方的信息、已处理本批消息后调用：

```sh
cc-stand talk close '<talk-id>' \
  --agent codex --session '<原 App thread ID>' --cwd '<原 App 工作目录>' \
  --after '<本轮已处理的 event-id>' \
  --request-id '<本次关闭操作的稳定 ID>' --reason completed --json
```

`--after` 使用本轮已处理的回流事件 ID；尚未收到回复时，可使用 `start` 返回的起点事件。
不要为了绕过关闭冲突，把 `status` 返回的较新 ID 直接填进去：需要先实际处理那一批消息。

关闭可能返回：

| 错误 | 后续处理 |
| --- | --- |
| `stale_close` | 已有更新批次，先处理新进展，再用该批事件 ID 和新的关闭请求 ID 操作 |
| `pending_messages` | 还有未交给 App 的消息，保留监听并等待继续处理 |
| `unresolved_send` | 有待审批或结果未定的外发，先核对对应发送记录 |
| `unresolved_delivery` | 无法确认某批回流是否已在 App 启动，先核对原聊天与阻塞原因 |
| `conflict` | 同一关闭请求 ID 的参数发生变化，核对原请求 |

同一个关闭请求的成功或拒绝裁决都会保留；原样重试不会把曾被拒绝的旧请求改判成功。处理新
进展后再次申请关闭，需要新的关闭请求 ID。

`close` 只结束这一条临时监听，保留原 App 聊天、上下文和审计记录，不停止 daemon，不取消
已经在 App 运行的 turn。模型暂停、当前回答完成和等待对方回复都不会自动关闭监听。租期
到达时进入 `expired`，停止新增回流并保留未决记录；这不代表业务任务完成。当前 CLI 不提供
延长租期命令。

## 阻塞与结果不明

原 App 不可达、工作目录不符或不支持原 owner 路由时，bridge 保留消息并给出阻塞原因，不改投
其他聊天。回流启动超时或进程在收据保存前退出时，先按精确聊天和事件标记只读核对；证据
不足则保持 `unknown`，不会仅因为没拿到响应就再启动一个 turn。不要手工另建聊天来假定这批
消息已被正确处理。

外发 `unknown` 同样需要核对原发送记录与钉钉侧结果，不能换请求 ID 再发一条。旧审批、发送
与 App 回流记录不因监听关闭或到期而消失。

`talk start/send/close` 拒绝 cc-stand 派发的 Execution 环境与现有 Proxy 上下文。它提供给
外部 Agent App 的当前聊天使用；Proxy 仍使用原有回复、协作和执行工具，Execution 仍只向
Proxy 返回结果。不得清除这些环境绑定来绕过现有发送边界。

状态模型、并发与恢复取舍见[设计说明](../agent-initiated-conversation-design.md)。
