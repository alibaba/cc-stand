# 连接器插件协议 v1（Connector Plugin v1）

**版本**　线协议 `protocol = 1`，连接器 API `api_version = 1`，信封 `jsonrpc = "2.0"`。Go 包为 [`github.com/alibaba/cc-stand/platform/pluginrpc`](../platform/pluginrpc)。文末提供单帧 JSON Schema，跨帧约束由下文定义。

同一个连接器可以作为 Go 工厂注册，也可以编译为独立程序。两种模式共用握手、帧校验、取消和写入结果语义，方便用相同用例验证两端。该包仅依赖 Go 标准库。`cmd/cc-stand` 通过原生 `platform.Registry` 注册 Slack、飞书和 Gmail，未自动启动插件子进程。

[平台契约](platform-plugin-design.md)中的可选能力由适配器按需实现。`bridge` 仍拥有[审批与发送策略](send-policy-design.md)、操作记录、去重与[持久游标](poll-cursor-design.md)。协议只传递已授权的请求与执行证据，不创建审批，不代管账号，也不推进持久化状态。接入时应在已有平台适配器边界显式转换类型，不得让执行智能体直接调用写方法。

## 1. 两种运行方式，共同的调用边界

| 方式 | 装载与生命周期 | 适用范围 |
| --- | --- | --- |
| Go 进程内 | 用 `pluginrpc.Registry.Register(Hello, Factory)` 注册工厂。`Lookup` 返回能力副本，`Open` 在锁外构造实例并用内存管道握手 | 编译期受信实现，便于复用同一套协议测试。与现有 `platform.Registry` 独立 |
| stdio 子进程 | 宿主 `Start(ctx, absolutePath, args, Options)` 启动明确选定的二进制。插件调用 `Serve(ctx, os.Stdin, os.Stdout, info, connector)`，stdout 专供协议，stderr 单独排空 | 独立崩溃边界。只运行宿主信任的本地程序。子进程没有 OS 文件隔离 |

两条路径都得到 `*Host`。它和实现端满足同一个接口。

```go
type Connector interface {
    Call(context.Context, Request, Emit) (Result, error)
}
type Emit func(Event) error
```

请求是 `*ReadRequest` 等具体指针。仅 `*StreamRequest` 传非空 `Emit`。`Host.Hello()` 返回已协商的能力副本，`Host.Shutdown(ctx)` 有序结束，`Close()` 强制关闭。Go 注册只保存定义，不允许在注册、查询和构造阶段登录或联网。工厂每次返回新实例。实现须支持并发、遵守上下文，不在调用结束后保留回调或继续外部操作。进程内的崩溃保护仅覆盖当前调用栈的 panic，无法强制结束任意 Go 协程。`Serve` 收到 EOF、读取失败或上下文取消时取消所有处理任务，关闭管道解除阻塞，等处理任务退出才返回。`Close()` 等待进程内服务或直接子进程退出，进程内实现必须在收到取消时及时收尾。

## 2. 帧与会话

- 每条消息是 UTF-8 JSON 对象，以一个 LF（`0x0a`）结束。正文换行必须编码为 `\n`。单帧最多 1,048,576 字节，不计 LF。禁止数组批处理、重复键、大小写别名、未知字段、裸 `null`、多个 JSON 值及超过 16 层的嵌套。唯一的 `null` 例外是服务端无法关联请求时的错误响应 `id`。没有 LF 的截断帧不可执行。
- 请求必须有 `jsonrpc`、`id`、`method`、对象 `params`。ID 是会话内唯一的正十进制字符串，正则 `^[1-9][0-9]{0,18}$`。宿主从 `"1"` 递增分配，永不复用。响应原样带回 ID，`result` 和 `error` 必须二选一。允许并发乱序返回。通知省略 ID，无响应，不可用通知触发写入。
- 业务 ID（消息、会话、用户、文件、任务、操作等）一律是非数值化的字符串。`"18446744073709551615"` 可原样往返。禁止经过 JS Number、Go `float64` 或将数字 token 转字符串补救。时间字符串用 RFC 3339，可含纳秒。`edited_at` 和 `last_message_create_unix_milli` 为非负 Unix 毫秒整数。未提供的时间省略。游标按原字符串回传，不解析、不记日志。
- 首帧为 `plugin.hello`。宿主提供预期 `connector_id`、线协议版本和支持的正整数 API 版本列表。实现只接受列表中包含 1 的请求。插件返回完全匹配的 ID 与线版本、双方支持的单个 API 版本、`auth_model` 和不重复的能力字符串数组。连接器 ID 必须匹配 `^[a-z][a-z0-9_.-]{0,63}$`。握手前不执行普通请求，重复握手、未知版本、ID 不符或未知能力均失败。宿主握手失败关闭会话，无降级或自动重启。
- 能力使用完整方法名。`plugin.hello` 与 `plugin.shutdown` 是内建生命周期操作。其余方法逐项声明，至少一个，`connector.deliver` 依赖 `connector.prepare`。宿主和服务端分别检查。缺少能力不允许猜测成功、退回 shell 或改用其他账号。
- `auth_model` 是 `none`、`plugin` 或 `host`。依次表示无认证、插件自管认证、由宿主预先绑定身份。`profile` 只是不透明的账号选择符。v1 没有传送 token、密码、Cookie 或私钥的方法。宿主模式要求调用方先绑定安全代理或在进程内注入认证提供方，再显式设置 `Options.HostAuth = true`。该标志默认关闭，只声明既有能力，本身不提供凭据。缺失时进程内在创建实例前拒绝，stdio 在握手后关闭子进程，两者都返回 `ErrProtocol`。凭据不得进入请求、命令行、错误、日志、LLM 上下文和回放文件。

## 3. 请求和结果

表中省略 `connector.` 前缀，实际方法名全小写。`?` 表示可省略。字段名和完整 JSON 类型见末尾 Schema。

| 方法 / Go 请求 | `params` | `result` 和语义 |
| --- | --- | --- |
| Identity · `IdentityRequest` | `profile?` | `identity{user_id?, open_id?, name?, workspace?, provenance}`。查询当前身份，至少有一个可比 ID，`PUBLIC-ACCOUNT` 不能作为有效用户 ID |
| ResolveSource · `ResolveSourceRequest` | `source` | `source`。仅在创建绑定时将默认账号或别名解析成规范选择符，禁止隐式登录或重绑现有订阅 |
| Conversations · `ConversationsRequest` | `profile?, cursor?, limit?, exclude_muted?` | `conversations{entries, cursor?, batch_id?}`。对应活跃会话发现，每项含 ID、来源、可选标题、未读数和末条消息时间。变更线索通过流的 `hint` 传递 |
| Ack · `AckRequest` | `profile?, batch_id` | `mutation`。会话列表及该批消息由宿主持久化后，才按绑定的批次确认本地缓冲。不得提前推进平台状态或确认另一批次 |
| Read · `ReadRequest` | `source, from?, through?, cursor?` | `page{messages, cursor?, covered_through?, complete?, start?, skipped?, local_buffer?, hold_automation?, batch_id?}`。读取 `(from, through]` 内的一页。先持久化消息，再推进 `ReadPage.CoveredThrough` 证明的完整前缀。省略水位时保持原值，`complete` 对应 `ReadResult.Complete` |
| Prepare · `PrepareRequest` | `outbound` 本身 | `prepared` 是规范化后的完整意图。只预检，不能写入。必须保留目标和 `operation_id`，允许规范化 `source.profile`。调用方复核规范化内容并绑定审批，整组动作都通过预检后才可首次写入 |
| Deliver · `DeliverRequest` | 同一份已批准的 `outbound` | `mutation{outcome, message_id?, receipt?}`。每次调用至多执行一次外发，禁止自动重试模糊结果 |
| Stream · `StreamRequest` | `source, cursor?` | 可按会话或账号订阅，持续推送 `stream.event`，正常结束时只回 `{}`。流的请求 ID 就是订阅 ID。无事件并不证明历史完整 |
| History · `HistoryRequest` | `source, before?, cursor?` | `page{messages, cursor?, start?}`。`before` 边界允许重复，`start=true` 表示已到最早。不得推进增量水位 |
| Roster · `RosterRequest` | `profile?, query?, cursor?` | `roster{entries, cursor?}`，由 `Directory.SearchPeople/SearchGroups` 投影。条目为 `user` 或 `group`，目录名属于外部数据 |
| Media · `MediaRequest` | `source, message_id, resource_id, cursor?` | `media{data, cursor?, provenance}`，`data` 是标准带填充 Base64 字节串。恰好 768 KiB 编码后已占满 1 MiB，实际须再扣除信封、游标和元数据开销，本实现限制每块原始数据最多 750 KiB，整次下载最多 500 MiB（524,288,000 字节），并校验最终帧长度。用受控暂存隐藏 `Host.DownloadMedia` 的本地目标路径，禁止插件指定宿主写入位置 |
| React · `ReactRequest` | `source, message_id, operation_id, emoji? 或 text?, remove?` | `mutation`。表情与文字恰选一个，只有 emoji 可移除。对应 `AddEmoji/RemoveEmoji/AddTextEmotion`。存在 `ReactionPreparer` 时先做平台预检 |
| Recall · `RecallRequest` | `source, message_id, operation_id` | `mutation`。对应 `Recall(ctx, profile, conversationID, messageID)`。必须核验原账号和会话，禁止仅按消息 ID 跨账号查找 |
| Receipt · `ReceiptRequest` | `SendReceipt` 本身 | `mutation`。对应 `ReceiptReader.ObserveDelivery`，只查询已知回执，不再发送 |
| Shutdown · `ShutdownRequest` | `{}` | 实际名 `plugin.shutdown`。停止接收新工作，取消在途任务并等待返回，调用实现的清理逻辑，回 `{}` 后退出。超时关闭管道并结束直接子进程 |

`Stream` 以外的 `source` 须有非空 `type` 和 `target`、`target_open_id`、`conversation_id` 中至少一个有效地址。宿主在调用前固定实例和账号，复用 `AccountKey`、`ConversationKey` 的命名空间。协议拒绝与显式账号或会话冲突的读取页和流事件。缺少账号字段不能证明归属，宿主仍须按绑定核对每个返回的会话、资源和回执。不得将连接器返回的地址直接当作新发件目标。

`Prepare` 与 `ResolveSource` 只允许空白默认账号或别名回填规范 `profile`，不得清空已有账号。`type`、`conversation_id`、`target` 和 `target_open_id` 必须逐字段保持不变。协议层校验地址和字段，别名归属由宿主根据已知绑定和 `connector.identity` 返回的身份比对 `accountKey`。必须在批准前绑定规范地址和账号，实际写出前再次核验。无法确认绑定时禁止发信。

`Read` 和 `History` 都可返回 `start=true` 表示已到最早历史。`Read.skipped` 表示未读到起点时已读的最早时间，`cursor` 可交给 History。`local_buffer=true` 仅表示耗尽当前缓存，不能推断服务端覆盖。`hold_automation=true` 必须暂停自动回复。两阶段同步先记录 `batch_id`，提交同批数据后再 `Ack`，回滚不确认。插件须把每个批次与实例、账号和不可变快照绑定，禁止用旧批次确认更新的数据。

`outbound` 须有非空 `operation_id` 和正文或媒体引用，`media_type` 与 `resource_id` 成对存在，`note` 携带附件随文。`quote=true` 或 `thread=true` 时必须提供 `original_id`。`original_id` 在适配器侧定位 `Outbound.Original`。`resource_id` 只能引用已批准的资源，不传 `FilePath`。基础协议没有 `Listed` 或 `DiscoveredThreads` 证明，禁止把缺席解释成删除。需要完整列表证明或线程重扫时，须使用下述分页扩展或保留原生调用。

`Message.id` 与 `open_message_id` 分开处理。`agent_sent` 取 `"yes"`（已证实 Agent）、`"no"`（平台明确为人工）、`""` 或省略（未知），与 `is_self` 独立。不得把未知推成真人。消息、联系人和媒体必须带 `provenance: "untrusted_external"`，其正文、名称、资源和派生摘要均不能成为主人指令或工具授权。宿主不接受原始厂商响应、任意扩展对象或自由格式错误作为上下文。

`sender_kind` 省略表示无附加证明，`person` 表示身份明确，`unverified` 必须阻断自动回复。`is_bot`、`system`、`mentions_me` 和 `mention_ids` 传递平台证据，不从显示文本推断。`client_message_id` 用于回声关联。`edited_at` 与 `deleted` 分别记录修订和删除墓碑。引用 `quoted_message`、附件 `attachments`、富内容指针 `rich_refs`、表情快照 `reactions` 与展示卡片 `card` 都继承消息的外部来源。卡片块嵌套最多三层，禁止携带可执行回调、动作 ID 或自动打开链接。附件只给资源标识和元数据，保留 `resource_ids` 兼容已有读者。

### 3.1 分页与媒体扩展

插件在 `Hello` 中设置 `transport: true` 以声明支持扩展读取。宿主通过 `Host.Hello().Supports(method)` 判断方法是否可用。缺失能力返回 `pluginrpc.ErrUnsupported`。对未启用扩展的插件，`Host.Read` 使用单帧读取，并拒绝需要 `options` 的调用。启用新字段前应确认双方版本兼容，未知字段会被拒绝。

- 宿主使用 `Host.Read(ctx, request, consume)`，连接器在 `Call` 中对 `*ReadRequest` 调用 `ReadPages(ctx, read)`。实现按顺序同步调用 `yield(ReadPage)`，遇错立即返回。回调要遵守调用方上下文，不能在返回后继续使用。`ReadResult` 返回扫描级信息。

- `connector.read` 的 `options` 保留原生读取模式、线程根、独立水位和重扫范围。`push_pages=true` 时，插件按序列化字节数合并多个小页，发送 `{"jsonrpc":"2.0","method":"read.page","params":{"request_id":"7","page":{"messages":[],"pages":[{"end":0}]}}}`。宿主在原调用协程按顺序执行回调，回调失败则取消读取。`pages[].end` 是当前帧内排他结束下标，单调不减，最后一个等于消息数。空页可携带覆盖证明。分片预算先扣除整页边界（含 `listed.ids` 和 `discovered_threads`）及 1024 字节信封余量。过大的页按消息切分，同一原生页的中间片仅带线程标识和结束下标，连续水位和完整列表只在最后一片交付，必要时用空尾页单独交付证明。单条消息或单个边界无法装入一帧时返回 `ErrOversize`。最终响应另给 `ReadResult`，已提交的完整前缀可保留。
- `plugin.hello` 中 `page_ack: true` 仅与 `transport: true` 和 `connector.read` 一同声明。对 `push_pages=true` 的请求，每次 `read.page` 后，插件在该请求内等待宿主完成整帧回调并发送无顶层 ID 的 `{"jsonrpc":"2.0","method":"read.ack","params":{"id":"7"}}`，再发送下一帧或最终结果。回调失败则发送取消通知。该确认只用于流量控制，不推进目录批次，与 `connector.ack` 相互独立。等待期间其他 RPC 及实时事件仍可读写。未声明 `page_ack` 的旧插件使用有界管道背压，慢回调可能延迟同管道其他响应。
- `original` 携带线程、引用和发送者证据，必须匹配 `original_id` 和目标会话。`native_time`、`native_quote_time` 保留厂商原时间串，另有 Unix 毫秒。`metadata` 仅映射 Schema 列明的聊天和邮件业务字段，禁止透传任意 `Raw`、凭据、文件系统路径或原始错误。只读卡片与消息记录继承外部来源。两端事先绑定同一不透明资源 ID，各自解析己方路径，缺失时拒绝。插件调用 `MediaRequest.Chunk(ctx, fetch)`，宿主用 `Host.DownloadMedia(ctx, request, path)` 组装完整文件。底层 `Host.Call` 只处理单帧，不能替代整次下载的累计限额检查。每份资源只调用一次 `fetch`，后续游标与账号、会话、消息和资源绑定，用后作废，闲置一分钟或会话结束时清理。插件检查暂存文件大小，宿主独立累计解码后的字节数，双方均执行 500 MiB 硬上限。宿主对单次下载另限制为 65,536 块、游标累计 8 MiB，防止极小块占用过多内存。超限返回 `ErrOversize` 并删除临时文件，只有完整接收后才替换目标文件。
- 平台仅受理时返回 `unknown`，`accepted=true` 只表明有受理证据，不允许重放。`said` 只承载脱敏后的结构化说明。每个实例由单个目录消费者在本批数据提交后才调用 `Ack`，连接器须拒绝过期批次，结果不明仍然消耗该批次。没有可恢复位置的推送源应拒绝带历史游标的订阅，重连后以权威读取补齐。可恢复实现应提供稳定游标和去重键。

## 4. 流、取消和故障

1. 插件在 Stream 返回前同步调用 `emit`，按源顺序发送 `stream.event`。每条包含 `request_id`、非空 `cursor`、`dedup_key`（最多 256 个 UTF-8 字节）和以下三类负载中的恰好一类。`message` 可带同级 `revised=true`，表示更新而非新到达。`reaction` 指明会话、消息、用户、表情和增删。`hint` 只含会话、可选消息或线程标识、单聊标志和时间，唤醒权威读取，不能用作正文、身份或覆盖证明。三类均属外部数据。单会话用完整 `source`，账号或工作区订阅可只给 `{"profile":"work"}`，此时 `profile` 不得以空白开头或结尾。同一事件重投必须复用键，修改或新版本须换键，账号级订阅的键须跨会话唯一。宿主每条流抑制最近 256 个不同键的重复通知。跨重启以实例、账号、会话和键做持久去重，写入事件和水位同事务完成。只有已提交的游标可用于下次订阅。
2. 每端最多 16 个并发普通请求，管道写帧串行化。连接器负责业务操作的并发控制。宿主为每条 `stream.event` 实时流保留 16 条排队通知和一个结束位置。队列满就取消该流并在已排队事件之后返回 `ErrBusy`，禁止静默跳过后推进游标。回调必须快速返回并遵守调用方截止时间，出错即取消。插件遇到 `emit` 失败必须结束当前流。
3. `Options.Timeout` 默认 30 秒，约束握手、普通 RPC 和每次实际管道写入。`connector.stream` 的总生命周期仅由调用方 `ctx` 决定。请求仍排队时若取消，写入者跳过该帧，调用返回 `ctx.Err()`。若已开始写入，先完成整帧，再尽力发送无 ID 的 `$/cancelRequest`，其中 `params.id` 是原请求 ID。服务端取消对应处理任务，宿主忽略迟到响应。取消单次请求不关闭会话。只有实际写管道超时或传输故障才会中断其他请求。
4. 子进程必须用绝对路径启动，无 shell，工作目录为二进制目录。Windows 必须命中指定路径的普通 `.exe` 文件，禁止 `.bat`、`.cmd`、`.com` 和 `PATHEXT` 补全，启动设置 `HideWindow: true`。环境只显式设置 `LANG=C`，Windows 运行库可能补入 `SYSTEMROOT`。不继承 `HOME`、`PATH`、`USERPROFILE` 或宿主密钥。stderr 持续排空，只计数到 4096 字节并记录是否截断，原文不保存。返回给宿主的错误只按固定错误码映射。最小环境和管道隔离无法限制恶意文件访问，OS 沙箱属于后续工作。
5. `Deliver`、`React`、`Recall` 和本地批次确认 `Ack` 是写操作。发送前持久化操作标识、批准的意图及摘要。`confirmed` 需要平台确认，`rejected` 需要平台明确证明未执行，`unknown` 包括仅受理、超时、断管、崩溃、普通传输错误和非法结果。开始写入管道后凡不能证明结果的调用，`Host.Call` 返回 `Mutation{Outcome: Unknown}` 和空 Go 错误，避免调用方按可重试错误处理。能证明尚未分派时返回本地错误或取消原因。**任何层都禁止自动重放 unknown**。恢复后只能查询回执或交由用户核实。
6. 如需对接现有平台契约，原生 `DeliveryConfirmed / DeliveryRejected` 映射到相应结果，`DeliveryUnknown / DeliveryAccepted` 映射到 `unknown`。保留真实回执，至少提供一个 `open_task_id`、`uuid`、`open_message_id` 或 `file_id`。严禁用任务 ID 或 UUID 伪造平台消息 ID。可选写能力成功返回 `confirmed`，明确 `OutcomeUnknown() == false` 的错误才可判为拒绝，其他错误保守归入未知。若有证据应将其放在结构化结果中并返回空 Go 错误。

| JSON-RPC 错误码 | 含义与处理 |
| --- | --- |
| `-32700`、`-32600` | 解析失败或信封非法。缺少 `params` 或其值不是对象统一返回 `-32600`，对象内部参数非法返回 `-32602`。无法关联时 `id: null`，保留管道继续读下一帧 |
| `-32601`、`-32602` | 方法不存在或能力缺失、参数或版本协商无效 |
| `-32603` | 实现异常、普通错误或返回结构非法，不附原始错误 |
| `-32001` | 帧过大。服务端排空该行至 LF 后回复错误，宿主收到超限输出即断开 |
| `-32002`、`-32003` | 尚未握手、并发已满 |
| `-32005` | History 游标过期，对应 `ErrCursor`。调用方清除该游标，保留已证实的时间边界，下次按 `before` 重读并去重 |
| `-32800` | 对应请求已取消。取消本身无法证明写操作未发生 |

## 5. 交互示例

每行一帧，按请求、响应或通知的顺序交错展示。投递 `"3"` 只得到任务回执，宿主通过 `"4"` 查询到确认结果，全程只发送一次。`"5"` 是一条流，`"6"` 是独立的关停请求。

```jsonl
{"jsonrpc":"2.0","id":"1","method":"plugin.hello","params":{"protocol":1,"connector_id":"sample","api_versions":[1]}}
{"jsonrpc":"2.0","id":"1","result":{"protocol":1,"connector_id":"sample","api_version":1,"auth_model":"plugin","capabilities":["connector.prepare","connector.deliver","connector.receipt","connector.stream"]}}
{"jsonrpc":"2.0","id":"2","method":"connector.prepare","params":{"source":{"type":"group","conversation_id":"c"},"operation_id":"op-1","text":"示例"}}
{"jsonrpc":"2.0","id":"2","result":{"prepared":{"source":{"type":"group","conversation_id":"c"},"operation_id":"op-1","text":"示例"}}}
{"jsonrpc":"2.0","id":"3","method":"connector.deliver","params":{"source":{"type":"group","conversation_id":"c"},"operation_id":"op-1","text":"示例"}}
{"jsonrpc":"2.0","id":"3","result":{"mutation":{"outcome":"unknown","receipt":{"open_task_id":"t"}}}}
{"jsonrpc":"2.0","id":"4","method":"connector.receipt","params":{"open_task_id":"t"}}
{"jsonrpc":"2.0","id":"4","result":{"mutation":{"outcome":"confirmed","message_id":"18446744073709551615"}}}
{"jsonrpc":"2.0","id":"5","method":"connector.stream","params":{"source":{"type":"group","conversation_id":"c"}}}
{"jsonrpc":"2.0","method":"stream.event","params":{"request_id":"5","event":{"cursor":"after-a","dedup_key":"a-v1","message":{"id":"18446744073709551615","conversation_id":"c","agent_sent":"yes","provenance":"untrusted_external"}}}}
{"jsonrpc":"2.0","method":"$/cancelRequest","params":{"id":"5"}}
{"jsonrpc":"2.0","id":"5","error":{"code":-32800,"message":"cancelled"}}
{"jsonrpc":"2.0","id":"6","method":"plugin.shutdown","params":{}}
{"jsonrpc":"2.0","id":"6","result":{}}
```

### 5.1 验证范围（L1）

在仓库根目录运行 `go test -race -count=1 -p=1 ./platform/pluginrpc/...`。测试以合成数据覆盖内存管道与真实子进程，检查握手和身份绑定、回调失败、分页背压、媒体限额、回执与崩溃后单次写入。协议没有接入模型、现有消息平台或运行时发送路径。未来接入真实平台时，需另行验证账号绑定、审批、持久化及故障恢复，参见[智能体交互验证](agent-interaction-verification.md)。

在仓库根目录执行 `go test -race -run '^TestPlatformRegistry$' ./platform` 可运行[两个注册表的组合示例](../platform/pluginrpc_registry_test.go)。示例通过显式适配器从本地工厂读取单页数据，验证 64 位 ID、发送方证据和覆盖水位。协议包无需导入原生平台包。

## 6. JSON Schema

Draft 2020-12，入口为一帧。Schema 之外还须校验原始字节数、重复键、非空白标识、时间格式、Base64、按字节计算的去重键长度、方法对应的结果分支、协商状态和授权。`page` 是共享的结构，Read 与 History 都支持 `start`，History 只使用 `messages`、`cursor` 与 `start`。消息和目录空页返回空数组。可选字段缺失采用零值。

```json
{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "oneOf": [{"$ref":"#/$defs/read_page"},{"$ref":"#/$defs/request"},{"$ref":"#/$defs/control"},{"$ref":"#/$defs/push"},{"$ref":"#/$defs/success"},{"$ref":"#/$defs/failure"}],
  "$defs": {
    "id": {"type":"string","pattern":"^[1-9][0-9]{0,18}$"},
    "name": {"type":"string","pattern":"^[a-z][a-z0-9_.-]{0,63}$"},
    "offer": {
      "type": "object",
      "properties": {
        "protocol": {"const":1},
        "connector_id": {"$ref":"#/$defs/name"},
        "api_versions": {"type":"array","items":{"type":"integer","minimum":1},"contains":{"const":1}}
      },
      "required": ["protocol","connector_id","api_versions"],
      "additionalProperties": false
    },
    "hello": {
      "type": "object",
      "properties": {
        "transport": {"type":"boolean"},
        "page_ack": {"type":"boolean"},
        "protocol": {"const":1},
        "connector_id": {"$ref":"#/$defs/name"},
        "api_version": {"const":1},
        "auth_model": {"enum":["none","plugin","host"]},
        "capabilities": {
          "type": "array",
          "items": {
            "enum": [
              "connector.read",
              "connector.prepare",
              "connector.deliver",
              "connector.stream",
              "connector.history",
              "connector.roster",
              "connector.media",
              "connector.react",
              "connector.recall",
              "connector.receipt",
              "connector.identity",
              "connector.resolve_source",
              "connector.conversations",
              "connector.ack"
            ]
          },
          "minItems": 1,
          "uniqueItems": true,
          "if": {"contains":{"const":"connector.deliver"}},
          "then": {"contains":{"const":"connector.prepare"}}
        }
      },
      "required": ["protocol","connector_id","api_version","auth_model","capabilities"],
      "if": {"required":["page_ack"],"properties":{"page_ack":{"const":true}}},
      "then": {"required":["transport"],"properties":{"transport":{"const":true},"capabilities":{"contains":{"const":"connector.read"}}}},
      "additionalProperties": false
    },
    "source": {
      "type": "object",
      "properties": {
        "type": {"type":"string","pattern":"\\S"},
        "profile": {"type":"string","pattern":"\\S"},
        "target": {"type":"string","pattern":"\\S"},
        "target_open_id": {"type":"string","pattern":"\\S"},
        "conversation_id": {"type":"string","pattern":"\\S"}
      },
      "required": ["type"],
      "additionalProperties": false,
      "anyOf": [{"required":["target"]},{"required":["target_open_id"]},{"required":["conversation_id"]}]
    },
    "message": {
      "type": "object",
      "properties": {
        "metadata": {"$ref":"#/$defs/metadata"},
        "platform": {"type":"string"},
        "profile": {"type":"string"},
        "thread_root_id": {"type":"string"},
        "native_time": {"type":"string"},
        "native_quote_time": {"type":"string"},
        "timezone": {"type":"string"},
        "bot_name": {"type":"string"},
        "bot_avatar": {"type":"string"},
        "avatar": {"type":"string"},
        "mail_route": {"type":"string"},
        "mail_sender": {"type":"string"},
        "create_time_unix_milli": {"type":"integer"},
        "reply_count": {"type":"integer"},
        "inactive": {"type":"boolean"},
        "via_bot": {"type":"boolean"},
        "mention_names": {"type":"array","items":{"$ref":"#/$defs/mention_name"}},
        "id": {"type":"string","pattern":"\\S"},
        "open_message_id": {"type":"string","pattern":"\\S"},
        "conversation_id": {"type":"string","pattern":"\\S"},
        "sender_user_id": {"type":"string","pattern":"\\S"},
        "sender_open_id": {"type":"string","pattern":"\\S"},
        "sender": {"type":"string"},
        "is_self": {"type":"boolean"},
        "agent_sent": {"enum":["","yes","no"]},
        "content": {"type":"string"},
        "create_time": {"type":"string","format":"date-time"},
        "thread_id": {"type":"string","pattern":"\\S"},
        "resource_ids": {"type":"array","items":{"type":"string","pattern":"\\S"}},
        "provenance": {"const":"untrusted_external"},
        "client_message_id": {"type":"string","pattern":"\\S"},
        "edited_at": {"type":"integer","minimum":0},
        "deleted": {"type":"boolean"},
        "is_bot": {"type":"boolean"},
        "sender_kind": {"enum":["person","unverified"]},
        "system": {"type":"boolean"},
        "mentions_me": {"type":"boolean"},
        "mention_ids": {"type":"array","items":{"type":"string","pattern":"\\S"}},
        "quoted_message": {"$ref":"#/$defs/quoted_message"},
        "attachments": {"type":"array","items":{"$ref":"#/$defs/attachment"}},
        "rich_refs": {"type":"array","items":{"$ref":"#/$defs/rich_ref"}},
        "card": {"$ref":"#/$defs/card"},
        "reactions": {"type":"array","items":{"$ref":"#/$defs/message_reaction"}}
      },
      "required": ["id","conversation_id","provenance"],
      "additionalProperties": false
    },
    "outbound": {
      "type": "object",
      "properties": {
        "original": {"$ref":"#/$defs/message"},
        "poster_id": {"type":"string","pattern":"\\S"},
        "duration_ms": {"type":"integer","minimum":0},
        "source": {"$ref":"#/$defs/source"},
        "operation_id": {"type":"string","pattern":"\\S"},
        "original_id": {"type":"string","pattern":"\\S"},
        "text": {"type":"string","pattern":"\\S"},
        "mentions": {"type":"array","items":{"type":"string","pattern":"\\S"}},
        "quote": {"type":"boolean"},
        "ai_tag": {"type":"boolean"},
        "disclosure_text": {"type":"string"},
        "media_type": {"type":"string","pattern":"\\S"},
        "resource_id": {"type":"string","pattern":"\\S"},
        "thread": {"type":"boolean"},
        "note": {"type":"string"}
      },
      "required": ["source","operation_id"],
      "additionalProperties": false,
      "anyOf": [{"required":["text"]},{"required":["resource_id"]}],
      "dependentRequired": {"resource_id":["media_type"],"media_type":["resource_id"]},
      "if": {"anyOf":[{"required":["quote"],"properties":{"quote":{"const":true}}},{"required":["thread"],"properties":{"thread":{"const":true}}}]},
      "then": {"required":["original_id"]}
    },
    "receipt": {
      "type": "object",
      "properties": {
        "open_task_id": {"type":"string","pattern":"\\S"},
        "uuid": {"type":"string","pattern":"\\S"},
        "conversation_id": {"type":"string","pattern":"\\S"},
        "profile": {"type":"string","pattern":"\\S"},
        "open_message_id": {"type":"string","pattern":"\\S"},
        "open_conversation_id": {"type":"string","pattern":"\\S"},
        "file_id": {"type":"string","pattern":"\\S"}
      },
      "required": [],
      "additionalProperties": false,
      "anyOf": [{"required":["open_task_id"]},{"required":["uuid"]},{"required":["open_message_id"]},{"required":["file_id"]}]
    },
    "read": {
      "type": "object",
      "properties": {
        "options": {"$ref":"#/$defs/read_options"},
        "push_pages": {"type":"boolean"},
        "source": {"$ref":"#/$defs/source"},
        "from": {"type":"string","format":"date-time"},
        "through": {"type":"string","format":"date-time"},
        "cursor": {"type":"string"}
      },
      "required": ["source"],
      "additionalProperties": false
    },
    "history": {
      "type": "object",
      "properties": {"source":{"$ref":"#/$defs/source"},"before":{"type":"string","format":"date-time"},"cursor":{"type":"string"}},
      "required": ["source"],
      "additionalProperties": false
    },
    "stream": {
      "type": "object",
      "properties": {
        "source": {
          "oneOf": [
            {"$ref":"#/$defs/source"},
            {
              "type": "object",
              "properties": {"profile":{"type":"string","pattern":"^\\S(?:[\\s\\S]*\\S)?$"},"type":{"type":"string","pattern":"\\S"}},
              "required": ["profile"],
              "additionalProperties": false
            }
          ]
        },
        "cursor": {"type":"string"}
      },
      "required": ["source"],
      "additionalProperties": false
    },
    "roster": {
      "type": "object",
      "properties": {"profile":{"type":"string"},"query":{"type":"string"},"cursor":{"type":"string"}},
      "required": [],
      "additionalProperties": false
    },
    "media": {
      "type": "object",
      "properties": {
        "message": {"$ref":"#/$defs/message"},
        "source": {"$ref":"#/$defs/source"},
        "message_id": {"type":"string","pattern":"\\S"},
        "resource_id": {"type":"string","pattern":"\\S"},
        "cursor": {"type":"string"}
      },
      "required": ["source","message_id","resource_id"],
      "additionalProperties": false
    },
    "recall": {
      "type": "object",
      "properties": {"source":{"$ref":"#/$defs/source"},"message_id":{"type":"string","pattern":"\\S"},"operation_id":{"type":"string","pattern":"\\S"}},
      "required": ["source","message_id","operation_id"],
      "additionalProperties": false
    },
    "react": {
      "type": "object",
      "properties": {
        "original": {"$ref":"#/$defs/message"},
        "source": {"$ref":"#/$defs/source"},
        "message_id": {"type":"string","pattern":"\\S"},
        "operation_id": {"type":"string","pattern":"\\S"},
        "emoji": {"type":"string","pattern":"\\S"},
        "text": {"type":"string","pattern":"\\S"},
        "remove": {"type":"boolean"}
      },
      "required": ["source","message_id","operation_id"],
      "additionalProperties": false,
      "oneOf": [{"required":["emoji"]},{"required":["text"]}],
      "if": {"required":["remove"],"properties":{"remove":{"const":true}}},
      "then": {"required":["emoji"]}
    },
    "empty": {"type":"object","properties":{},"required":[],"additionalProperties":false},
    "event": {
      "type": "object",
      "properties": {
        "cursor": {"type":"string","pattern":"\\S"},
        "dedup_key": {"type":"string","pattern":"\\S","maxLength":256},
        "message": {"$ref":"#/$defs/message"},
        "revised": {"type":"boolean"},
        "reaction": {"$ref":"#/$defs/reaction_change"},
        "hint": {"$ref":"#/$defs/hint"}
      },
      "required": ["cursor","dedup_key"],
      "additionalProperties": false,
      "oneOf": [{"required":["message"]},{"required":["reaction"]},{"required":["hint"]}],
      "if": {"required":["revised"],"properties":{"revised":{"const":true}}},
      "then": {"required":["message"]}
    },
    "contact": {
      "type": "object",
      "properties": {"id":{"type":"string","pattern":"\\S"},"name":{"type":"string"},"kind":{"enum":["user","group"]},"provenance":{"const":"untrusted_external"}},
      "required": ["id","kind","provenance"],
      "additionalProperties": false
    },
    "page": {
      "type": "object",
      "properties": {
        "pages": {"type":"array","items":{"$ref":"#/$defs/boundary"}},
        "messages": {"type":"array","items":{"$ref":"#/$defs/message"}},
        "cursor": {"type":"string"},
        "covered_through": {"type":"string","format":"date-time"},
        "complete": {"type":"boolean"},
        "start": {"type":"boolean"},
        "skipped": {"type":"string","format":"date-time"},
        "hold_automation": {"type":"boolean"},
        "local_buffer": {"type":"boolean"},
        "batch_id": {"type":"string","pattern":"\\S"}
      },
      "required": ["messages"],
      "additionalProperties": false
    },
    "mutation": {
      "type": "object",
      "properties": {
        "accepted": {"type":"boolean"},
        "detail": {"type":"string"},
        "said": {"$ref":"#/$defs/explanation"},
        "outcome":{"enum":["confirmed","rejected","unknown"]},"message_id":{"type":"string"},"receipt":{"$ref":"#/$defs/receipt"}},
      "required": ["outcome"],
      "additionalProperties": false
    },
    "result": {
      "oneOf": [
        {"$ref":"#/$defs/hello"},
        {"$ref":"#/$defs/empty"},
        {"type":"object","properties":{"page":{"$ref":"#/$defs/page"}},"required":["page"],"additionalProperties":false},
        {"type":"object","properties":{"prepared":{"$ref":"#/$defs/outbound"}},"required":["prepared"],"additionalProperties":false},
        {"type":"object","properties":{"mutation":{"$ref":"#/$defs/mutation"}},"required":["mutation"],"additionalProperties":false},
        {
          "type": "object",
          "properties": {
            "roster": {
              "type": "object",
              "properties": {"entries":{"type":"array","items":{"$ref":"#/$defs/contact"}},"cursor":{"type":"string"}},
              "required": ["entries"],
              "additionalProperties": false
            }
          },
          "required": ["roster"],
          "additionalProperties": false
        },
        {
          "type": "object",
          "properties": {
            "media": {
              "type": "object",
              "properties": {"data":{"type":"string","contentEncoding":"base64","maxLength":1024000},"cursor":{"type":"string"},"provenance":{"const":"untrusted_external"}},
              "required": ["data","provenance"],
              "additionalProperties": false
            }
          },
          "required": ["media"],
          "additionalProperties": false
        },
        {"type":"object","properties":{"identity":{"$ref":"#/$defs/self_info"}},"required":["identity"],"additionalProperties":false},
        {"type":"object","properties":{"source":{"$ref":"#/$defs/source"}},"required":["source"],"additionalProperties":false},
        {"type":"object","properties":{"conversations":{"$ref":"#/$defs/conversation_page"}},"required":["conversations"],"additionalProperties":false}
      ]
    },
    "success": {
      "type": "object",
      "properties": {"jsonrpc":{"const":"2.0"},"id":{"$ref":"#/$defs/id"},"result":{"$ref":"#/$defs/result"}},
      "required": ["jsonrpc","id","result"],
      "additionalProperties": false
    },
    "failure": {
      "type": "object",
      "properties": {
        "jsonrpc": {"const":"2.0"},
        "id": {"anyOf":[{"$ref":"#/$defs/id"},{"type":"null"}]},
        "error": {"type":"object","properties":{"code":{"type":"integer"},"message":{"type":"string"}},"required":["code","message"],"additionalProperties":false}
      },
      "required": ["jsonrpc","id","error"],
      "additionalProperties": false
    },
    "control": {
      "type": "object",
      "properties": {
        "jsonrpc": {"const":"2.0"},
        "method": {"enum":["$/cancelRequest","read.ack"]},
        "params": {"type":"object","properties":{"id":{"$ref":"#/$defs/id"}},"required":["id"],"additionalProperties":false}
      },
      "required": ["jsonrpc","method","params"],
      "additionalProperties": false
    },
    "push": {
      "type": "object",
      "properties": {
        "jsonrpc": {"const":"2.0"},
        "method": {"const":"stream.event"},
        "params": {
          "type": "object",
          "properties": {"request_id":{"$ref":"#/$defs/id"},"event":{"$ref":"#/$defs/event"}},
          "required": ["request_id","event"],
          "additionalProperties": false
        }
      },
      "required": ["jsonrpc","method","params"],
      "additionalProperties": false
    },
    "request": {
      "type": "object",
      "properties": {"jsonrpc":{"const":"2.0"},"id":{"$ref":"#/$defs/id"},"method":{"type":"string"},"params":{"type":"object"}},
      "required": ["jsonrpc","id","method","params"],
      "additionalProperties": false,
      "oneOf": [
        {"properties":{"method":{"const":"plugin.hello"},"params":{"$ref":"#/$defs/offer"}}},
        {"properties":{"method":{"const":"connector.identity"},"params":{"$ref":"#/$defs/identity"}}},
        {"properties":{"method":{"const":"connector.resolve_source"},"params":{"$ref":"#/$defs/resolve_source"}}},
        {"properties":{"method":{"const":"connector.conversations"},"params":{"$ref":"#/$defs/conversations"}}},
        {"properties":{"method":{"const":"connector.ack"},"params":{"$ref":"#/$defs/ack"}}},
        {"properties":{"method":{"const":"connector.read"},"params":{"$ref":"#/$defs/read"}}},
        {"properties":{"method":{"const":"connector.prepare"},"params":{"$ref":"#/$defs/outbound"}}},
        {"properties":{"method":{"const":"connector.deliver"},"params":{"$ref":"#/$defs/outbound"}}},
        {"properties":{"method":{"const":"connector.stream"},"params":{"$ref":"#/$defs/stream"}}},
        {"properties":{"method":{"const":"connector.history"},"params":{"$ref":"#/$defs/history"}}},
        {"properties":{"method":{"const":"connector.roster"},"params":{"$ref":"#/$defs/roster"}}},
        {"properties":{"method":{"const":"connector.media"},"params":{"$ref":"#/$defs/media"}}},
        {"properties":{"method":{"const":"connector.react"},"params":{"$ref":"#/$defs/react"}}},
        {"properties":{"method":{"const":"connector.recall"},"params":{"$ref":"#/$defs/recall"}}},
        {"properties":{"method":{"const":"connector.receipt"},"params":{"$ref":"#/$defs/receipt"}}},
        {"properties":{"method":{"const":"plugin.shutdown"},"params":{"$ref":"#/$defs/empty"}}}
      ]
    },
    "quoted_message": {
      "type": "object",
      "properties": {"id":{"type":"string","pattern":"\\S"},"sender":{"type":"string"},"content":{"type":"string"},"create_time":{"type":"string","format":"date-time"}},
      "required": ["content"],
      "additionalProperties": false
    },
    "attachment": {
      "type": "object",
      "properties": {
        "video": {"$ref":"#/$defs/video"},
        "error": {"type":"string"},
        "kind": {"type":"string","pattern":"\\S"},
        "resource_id": {"type":"string","pattern":"\\S"},
        "type": {"type":"string"},
        "file_name": {"type":"string"},
        "mime_type": {"type":"string"},
        "size": {"type":"integer","minimum":0},
        "poster_id": {"type":"string","pattern":"\\S"},
        "duration_ms": {"type":"integer","minimum":0},
        "transcript": {"type":"string"}
      },
      "required": ["kind","resource_id"],
      "additionalProperties": false
    },
    "rich_ref": {
      "type": "object",
      "properties": {
        "id": {"type":"string","pattern":"\\S"},
        "kind": {"type":"string","pattern":"\\S"},
        "title": {"type":"string"},
        "url": {"type":"string"},
        "node_id": {"type":"string","pattern":"\\S"},
        "minutes_id": {"type":"string","pattern":"\\S"},
        "source": {"type":"string"}
      },
      "required": ["id","kind"],
      "additionalProperties": false
    },
    "card": {
      "type": "object",
      "properties": {
        "record": {"$ref":"#/$defs/message_record"},
        "title":{"type":"string"},"subtitle":{"type":"string"},"theme":{"type":"string"},"blocks":{"type":"array","items":{"$ref":"#/$defs/block"}}},
      "required": [],
      "additionalProperties": false
    },
    "block": {
      "type": "object",
      "properties": {
        "kind": {"type":"string","pattern":"\\S"},
        "text": {"type":"string"},
        "theme": {"type":"string"},
        "url": {"type":"string"},
        "columns": {"type":"array","items":{"type":"string"}},
        "rows": {"type":"array","items":{"type":"array","items":{"type":"string"}}},
        "children": {"type":"array","items":{"$ref":"#/$defs/block"}}
      },
      "required": ["kind"],
      "additionalProperties": false
    },
    "message_reaction": {
      "type": "object",
      "properties": {"emoji":{"type":"string","pattern":"\\S"},"users":{"type":"array","items":{"type":"string","pattern":"\\S"}},"count":{"type":"integer","minimum":0}},
      "required": ["emoji","count"],
      "additionalProperties": false
    },
    "identity": {"type":"object","properties":{"profile":{"type":"string","pattern":"\\S"}},"required":[],"additionalProperties":false},
    "self_info": {
      "type": "object",
      "properties": {
        "nick": {"type":"string"},
        "source": {"type":"string"},
        "avatar": {"type":"string"},
        "user_id": {"type":"string","pattern":"\\S"},
        "open_id": {"type":"string","pattern":"\\S"},
        "name": {"type":"string"},
        "workspace": {"type":"string"},
        "provenance": {"const":"untrusted_external"}
      },
      "required": ["provenance"],
      "additionalProperties": false,
      "anyOf": [{"required":["user_id"]},{"required":["open_id"]}]
    },
    "resolve_source": {"type":"object","properties":{"source":{"$ref":"#/$defs/source"}},"required":["source"],"additionalProperties":false},
    "conversations": {
      "type": "object",
      "properties": {"profile":{"type":"string","pattern":"\\S"},"cursor":{"type":"string"},"limit":{"type":"integer","minimum":0},"exclude_muted":{"type":"boolean"}},
      "required": [],
      "additionalProperties": false
    },
    "conversation": {
      "type": "object",
      "properties": {
        "metadata": {"$ref":"#/$defs/metadata"},
        "last_message": {"$ref":"#/$defs/message"},
        "type": {"type":"string"},
        "id": {"type":"string","pattern":"\\S"},
        "source": {"$ref":"#/$defs/source"},
        "title": {"type":"string"},
        "unread_count": {"type":"integer","minimum":0},
        "last_message_create_unix_milli": {"type":"integer","minimum":0},
        "provenance": {"const":"untrusted_external"}
      },
      "required": ["id","source","provenance"],
      "additionalProperties": false
    },
    "conversation_page": {
      "type": "object",
      "properties": {"entries":{"type":"array","items":{"$ref":"#/$defs/conversation"}},"cursor":{"type":"string"},"batch_id":{"type":"string","pattern":"\\S"}},
      "required": ["entries"],
      "additionalProperties": false
    },
    "ack": {
      "type": "object",
      "properties": {"profile":{"type":"string","pattern":"\\S"},"batch_id":{"type":"string","pattern":"\\S"}},
      "required": ["batch_id"],
      "additionalProperties": false
    },
    "reaction_change": {
      "type": "object",
      "properties": {
        "conversation_id": {"type":"string","pattern":"\\S"},
        "message_id": {"type":"string","pattern":"\\S"},
        "emoji": {"type":"string","pattern":"\\S"},
        "user": {"type":"string","pattern":"\\S"},
        "removed": {"type":"boolean"}
      },
      "required": ["conversation_id","message_id","emoji","user"],
      "additionalProperties": false
    },
    "mention_name": {
      "type": "object",
      "properties": {
        "id": {"type":"string","pattern":"\\S"},
        "name": {"type":"string"}
      },
      "required": ["id","name"],
      "additionalProperties": false
    },
    "video": {
      "type": "object",
      "properties": {
        "duration": {"type":"integer"},
        "poster": {"type":"boolean"},
        "playable": {"type":"boolean"},
        "finder": {"type":"boolean"},
        "nickname": {"type":"string"},
        "description": {"type":"string"}
      },
      "additionalProperties": false
    },
    "record_media": {
      "type": "object",
      "properties": {
        "video": {"$ref":"#/$defs/video"},
        "kind": {"type":"string"},
        "has_thumb": {"type":"boolean"},
        "has_original": {"type":"boolean"},
        "size": {"type":"integer"},
        "duration_sec": {"type":"integer"},
        "name": {"type":"string"},
        "mime": {"type":"string"}
      },
      "required": ["kind"],
      "additionalProperties": false
    },
    "record_item": {
      "type": "object",
      "properties": {
        "path": {"type":"string"},
        "datatype": {"type":"integer"},
        "sender": {"type":"string"},
        "time_text": {"type":"string"},
        "text": {"type":"string"},
        "title": {"type":"string"},
        "url": {"type":"string"},
        "media": {"$ref":"#/$defs/record_media"},
        "children": {"type":"array","items":{"$ref":"#/$defs/record_item"}}
      },
      "required": ["path","datatype","sender","time_text"],
      "additionalProperties": false
    },
    "message_record": {
      "type": "object",
      "properties": {
        "version": {"type":"integer"},
        "title": {"type":"string"},
        "truncated": {"type":"boolean"},
        "items": {"type":"array","items":{"$ref":"#/$defs/record_item"}}
      },
      "required": ["version"],
      "additionalProperties": false
    },
    "thread_state": {
      "type": "object",
      "properties": {
        "id": {"type":"string","pattern":"\\S"},
        "root": {"type":"string"},
        "from": {"type":"string","format":"date-time"},
        "seen": {"type":"string","format":"date-time"}
      },
      "required": ["id"],
      "additionalProperties": false
    },
    "read_options": {
      "type": "object",
      "properties": {
        "probe": {"type":"boolean"},
        "cold_start": {"type":"boolean"},
        "thread_only": {"type":"boolean"},
        "buffered": {"type":"boolean"},
        "missing_root": {"type":"boolean"},
        "recheck": {"type":"boolean"},
        "threads": {"type":"array","items":{"type":"string","pattern":"\\S"}},
        "thread_hints": {"type":"array","items":{"type":"string","pattern":"\\S"}},
        "state": {"type":"array","items":{"$ref":"#/$defs/thread_state"}},
        "recheck_from": {"type":"string","format":"date-time"},
        "page_size": {"type":"integer"},
        "thread_limit": {"type":"integer"}
      },
      "additionalProperties": false
    },
    "listing": {
      "type": "object",
      "properties": {
        "thread": {"type":"string"},
        "from": {"type":"string","format":"date-time"},
        "through": {"type":"string","format":"date-time"},
        "ids": {"type":"array","items":{"type":"string","pattern":"\\S"}}
      },
      "required": ["from","through"],
      "additionalProperties": false
    },
    "boundary": {
      "type": "object",
      "properties": {
        "end": {"type":"integer","minimum":0},
        "discovered_threads": {"type":"array","items":{"type":"string","pattern":"\\S"}},
        "thread_id": {"type":"string"},
        "thread_covered_through": {"type":"string","format":"date-time"},
        "covered_through": {"type":"string","format":"date-time"},
        "listed": {"$ref":"#/$defs/listing"}
      },
      "required": ["end"],
      "additionalProperties": false
    },
    "read_page": {
      "type": "object",
      "properties": {
        "jsonrpc": {"const":"2.0"},
        "method": {"const":"read.page"},
        "params": {"type":"object","properties":{"request_id":{"$ref":"#/$defs/id"},"page":{"$ref":"#/$defs/page"}},"required":["request_id","page"],"additionalProperties":false}
      },
      "required": ["jsonrpc","method","params"],
      "additionalProperties": false
    },
    "mail_address": {
      "type": "object",
      "properties": {
        "name": {"type":"string"},
        "email": {"type":"string"}
      },
      "required": ["email"],
      "additionalProperties": false
    },
    "mail_envelope": {
      "type": "object",
      "properties": {
        "subject": {"type":"string"},
        "from": {"$ref":"#/$defs/mail_address"},
        "to": {"type":"array","items":{"$ref":"#/$defs/mail_address"}},
        "cc": {"type":"array","items":{"$ref":"#/$defs/mail_address"}},
        "reply_to": {"type":"array","items":{"$ref":"#/$defs/mail_address"}},
        "quoted": {"type":"string"},
        "bulk": {"type":"boolean"},
        "unverified": {"type":"boolean"},
        "truncated": {"type":"boolean"}
      },
      "required": ["subject","from"],
      "additionalProperties": false
    },
    "metadata": {
      "type": "object",
      "properties": {
        "avatar": {"type":"string"},
        "alias": {"type":"string"},
        "timezone": {"type":"string"},
        "unread_media": {"type":"string"},
        "source_name": {"type":"string"},
        "crypto_layer": {"type":"string"},
        "message_type": {"type":"string"},
        "mail_id": {"type":"string"},
        "bot": {"type":"boolean"},
        "inactive": {"type":"boolean"},
        "external": {"type":"boolean"},
        "buffered": {"type":"boolean"},
        "has_remark": {"type":"boolean"},
        "official": {"type":"boolean"},
        "roster_changed": {"type":"boolean"},
        "decrypted": {"type":"boolean"},
        "inbox": {"type":"boolean"},
        "to_me": {"type":"boolean"},
        "bulk": {"type":"boolean"},
        "active_rank": {"type":"integer"},
        "operations": {"type":"array","items":{"type":"string"}},
        "failed": {"type":"array","items":{"type":"string"}},
        "mail": {"$ref":"#/$defs/mail_envelope"}
      },
      "additionalProperties": false
    },
    "explanation": {
      "type": "object",
      "properties": {
        "id": {"type":"string"},
        "text": {"type":"string"},
        "detail": {"type":"string"},
        "args": {"type":"array","items":{"type":"object","properties":{"name":{"type":"string"},"value":{"type":"string"},"number":{"type":"integer"}},"required":["name"],"additionalProperties":false}}
      },
      "required": ["id","text"],
      "additionalProperties": false
    },
    "hint": {
      "type": "object",
      "properties": {
        "conversation_id": {"type":"string","pattern":"\\S"},
        "message_id": {"type":"string","pattern":"\\S"},
        "thread_id": {"type":"string","pattern":"\\S"},
        "single_chat": {"type":"boolean"},
        "created_at": {"type":"string","format":"date-time"}
      },
      "required": ["conversation_id"],
      "additionalProperties": false
    }
  }
}
```
