# SQLite 持久化层设计

## 事项台账（schema 15）

`mission_ledger` 以事项和序号为主键，只追加，和引起它的那次 `mission_records` 写入在同一个事务里提交。`(mission_id, handoff_id, event_id)` 唯一，用来认出重放；没有外部上报时 `handoff_id` 为空。`round_item_id` 记为这条记录起过的那一轮，属于投递状态。归属、种类和清理规则见[事项设计](cross-subscription-mission-design.md#归属改派与台账)。事项记录多出的归属、长期跟进、关注成员和摘要字段在行内 JSON 里，不改 `mission_records` 的结构，旧事项没有这些字段。台账以后增加种类也不用改表。

新库、JSON 导入和旧库都先走到 14，再在一个事务里建表并把版本从 14 改为 15。失败时停在 14，不留下半张表。早期开发版在 schema 13 的库里建过同名的表，没有升版本号；升级时按现在的样子重建，原来的记录和序号照搬。那时另外两张表 `mission_handoffs`、`execution_grants` 不读、不改、不删。旧程序不能直接打开升级后的库，回退应恢复升级前备份。程序拒绝打开版本相同但缺少 `mission_ledger` 的开发库。

## 语义匹配与交付（schema 14）

`cc_routes` 以对话、消息和 CC 为唯一键。记录判断版本、材料引用与指纹、截止时间、已用调用次数、交付状态和对应轮次。原始消息仍从消息归档读取，不复制密钥和模型响应。重试替换尝试标识，旧响应不能覆盖新判断。未开启语义的对话不写入判断记录。

进入聚合窗口仍属未完成交付。建轮或续接时，在 inbox 写入事务内为各输入确认同一轮次 ID，额外 CC 不写入对话的 `round_message_ids`。重启时按未完成记录和原时限恢复，不用已清空的 IM 事件正文重算。6 小时外不自动重放，判断记录保留 7 天。清理对话时同步删除交付记录。

新库、JSON 导入和旧库都先完成消息归档（12）和事件定时（13），再在一个事务里建 `cc_routes` 并把版本从 13 改为 14。失败时停在 13，不留下半张表。原型库含未完成 `cc_pending` 时在任何迁移之前拒绝升级，须先在原版本排空。旧程序不能直接打开升级后的库，回退应恢复升级前备份。程序拒绝打开版本相同但缺少 `cc_routes` 的开发库。

## 事件定时与请求去重（schema 13）

第 13 版在 `events` 增加 `not_before_ms`（到期时间，零立即交付）、`request_hash`（由来源计算的请求摘要）和按状态及到期时间的索引。新建和导入复用相同建表逻辑。从 12 升级时，增加字段与版本 CAS 在同一个事务中完成。更早的库先完成消息归档，再升级接力字段。已有事件均保持立即交付、无摘要的行为。程序拒绝打开版本相同但缺少本分支所需事件字段的开发库。

这些字段属于事件收件箱，等待不是另一份事项状态。一次性唤醒在等待时持久化，交付后的处理与审批仍由 inbox 持有。升级前备份数据目录，降级需要恢复备份。升级前先检查旧编排数据，拒绝时保留原库。

## 消息归档（schema 12）

[消息归档与实时受理](message-archive-design.md)接续 schema 11 的事件收件箱。已有库、旧 JSON 状态导入和初装沿同一入口发布。升级前保存一致备份，逐个导入旧消息文件，最后校验引用并提交 `schema_version=12` 与 `message_archive=complete`。中途失败保留未发布的进度。已发布后不再回读旧消息文件。

`message_streams`、`message_bindings`、`messages`、`im_receipts` 和 `message_imports` 均由 Store 负责，独立于全量 State 保存。正文与进度按行更新，`eventinbox.PutTx` 参与实时页事务。所有权、升级与清理显式校验引用，不依赖外键级联。读者只在读取一页时持有只读事务。

## CC 与缓存会话（schema 8）

3.x 直接升级时，原库的 `schema_version` 为 7。7 → 8 的事务在 `meta` 写入 `subscription_memory_v3_pending`，供首次启动 server 时[复制旧订阅记忆](workspace-tree-design.md#从-3x-升级时继承对话记忆27)。仅打开 Store 的命令会保留标记。新安装、已升级的 4.0 库和从更早版本逐级升级经过 7 的库均不补写。

文件复制在数据目录排他锁内、恢复轮次之前执行。先独占新建归档文件，再用 ETag 校验并原子替换初始记忆。归档同名同内容可重入，内容冲突或读写出错时中止启动并保留标记。所有订阅处理完才清除标记。中断后重启会复核已写的文件，不重复追加，也不覆盖已编辑的记忆。

schema 8 新增 `cc` 和 `cc_sessions`，不新增对话表。没有接管 CC 的对话仍完全由 `config.yaml`
中的旧订阅处理；CC 只保存事件订阅本身。模型、路由边界和失效规则见
[Workspace 树与 CC 设计](workspace-tree-design.md)。

`cc` 以 id 为主键，把来源、Stand、工作子目录、接管标记和状态等查询字段单独成列，其余定义放在
行内 JSON。来源与 Stand 各有索引；同一来源的接管 CC 由部分唯一索引限制为最多一条。CC 可以按
来源、Stand 和是否接管筛选，更新 CC 时保留创建时间。删除一条 CC 或删除某个来源的全部 CC 时，
对应缓存会话在同一事务中删除，不能把已删除委托的会话留给后续处理。

Store 在同一写事务内改绑 CC 来源时，先读完并关闭查询游标，检查遍历错误后再更新。
读取、解码或写入失败时由事务回滚，保留原始错误。提交成功后，延迟执行的回滚只负责清理，
不会把已提交的删除或改绑报告为失败。

三条建表路径都必须得到完整的两张表及索引：

- **全新安装**：`initializeFreshSchema` 与其他当前版本对象一起建表，再在同一事务写入
  `migrated=fresh` 和 `schema_version=8`。
- **旧 `state.json` 导入**：全量写入事务调用当前 schema 建表逻辑；CC 初始为空，旧订阅不从
  JSON 猜建接管 CC。导入校验、权威标记和失败回滚规则不变。
- **schema 7 升级**：`migrateSQLiteV7ToV8` 在一个事务内执行幂等 DDL，并以
  `UPDATE ... WHERE schema_version='7'` 的 CAS 推进到 8。DDL 或版本围栏失败就整体回滚，
  不能留下「版本已是 8、表却未建全」的状态。更早版本先逐级升到 7，再走同一升级。

`cc_sessions` 以 `cc_id` 为主键，保存 Agent、Agent 会话 id 和最近活跃时间，因此一条 CC 最多
一个缓存会话。它不是业务状态权威：整张表清空不影响 CC、文件、处理记录或审批状态；换 Stand 或
工作子目录时删除旧行，闲置或过长时也可回收。恢复所需上下文只能重新读取文件和处理记录，不能
依赖这张表一定存在。普通 full-state Save 不用删除或重写这两张表来表达内存状态。

## Codex 用量账本（schema 7）

`token_usage` 是独立的追加/更新计量账本，以采集源、provider thread、turn 为唯一键。
计量记录和首次基线在同一事务中保存，full-state Save 不删除此表；查询走只读 WAL 快照，
不把历史用量加载进内存 State。该账本的权威在 SQLite，与下面业务状态的内存权威区分。
schema 6→7 的 DDL 和版本号 CAS 在同一事务中提交；升级失败不写版本、不回退读 JSON。
旧二进制无法读取 schema 7；本功能不提供自动备份或降级，也不能假定部署已有备份。
恢复升级前备份会同时回退其后的业务状态；若已有消息、审批或外发，须先停服、保留当前
状态并核对差异，不能为删除用量功能直接覆盖整库。优先保留当前 schema 做前向修复，
不得手改版本号或删表后强行让旧版打开数据库。
启动时将遗留 running 记录标为 interrupted/partial，仅保留已知消耗，不发起模型重放。
计量通过有界异步缓冲合并，由独立 worker TryLock 获取同一业务写锁；繁忙时退让，
不降低 FULL，不引入第二个写连接或数据库。查询按视图分离，历史目录仅按需读取。
已经开始的计量事务不可抢占；缓冲丢失不回滚业务，API 暴露本进程采集缺口。
统计口径、失败边界及隔离验证见 [Codex 用量设计](codex-usage-design.md)。

## 显式订阅清理与归档保留的例外

普通 Store 保存、终态逐出和归档回读仍不删除历史。本人确认的分类清理是单独的破坏性操作：
只在进程重启后取得 data-dir 排他锁、尚未启动 Engine 和异步用量写入器时执行，随后重新加载内存，
避免旧 State 在下一次 Save 时复活已删除行。启动顺序与权限边界见
[daemon 设计](architecture-heavy-daemon.md#订阅记录清理的重启边界)。

清理任务只保存类别、订阅身份指纹、固定时间水位及逐项结果，不保存聊天原文，也不自动创建历史
内容备份。SQLite 事务与文件操作不是一笔原子事务，因此按类别持久化进度并允许幂等恢复；任务
失败或只完成一部分必须通过查询可见，不把进程断线当作完成。启动时重新验证订阅身份和副作用
状态，无法确认时不执行删除。

类别不能互相隐含：清聊天缓存不顺带删处理或记忆，清处理不顺带删会话。清理内容时保留必要的
消息 ID、同步游标、投递安全证据和历史 Proxy provider 身份；额外的清理水位阻止旧历史重新
导入。水位同时约束摄取、附件下载前入口和最终 SQLite 写入；早于或等于水位、时间未知的消息
拒绝重新导入，新消息及其他订阅不受影响。删除处理记录前，将 Todo intent 的 ID、payload hash、
投递状态和远端资源 ID 转成最小墓碑，普通 Save 不删除它们；相同请求仍复用已创建待办，不同内容
继续拒绝冲突。程序通知同样保留原去重键及正文 hash，不保留正文。

订阅 ID 迁移必须在同一事务中移动清理水位、已删除条目的归属和消息 ID 去重行；配置保存失败时，
这些元数据、完整 State、程序通知去重表、资源路径和内存水位一起回滚，不能遗留新 ID 的去重绑定。
消息类别单独清理时，保留处理记录只允许
改归属，正文仍经过普通写入屏障。Todo/通知的去重键包含原订阅 ID，删除正文后不能重算；存在这类
墓碑时保留原 ID 并跳过自动迁移，不用重新生成身份来绕过去重，也不另建兼容别名表。

重复订阅的多对一合并不等同于上述 ID 迁移：当前合并路径没有同事务重键清理水位、已删除条目
归属和独立消息 ID 去重行。`MergeSubscriptionState` 因此在 Store 锁内、归档复水及任何写入前，
查询双方 `subscription_cleanup_identity_bound:<sid>`、`subscription_cleanup_cutoff:<sid>`，以及
`subscription_cleanup_item:*` 中 value 等于双方 ID 的归属记录；有证据即确定性拒绝。检查归属值
而非 item key 中的订阅前缀，避免无共同命名前缀的已删除条目漏过。数据库关闭或查询失败也必须
拒绝，但属于需要返回调用方的存储错误，不是 Engine 可以跳过的清理保护结果。

这一保守边界有意包含 messages-only cutoff，不影响 `MigrateSubscriptionID` 已有的事务迁移能力。
Todo/通知墓碑里的原 hash 不可逆，缺少已删除正文时不能安全重算；本轮暂缓涉及清理证据的合并，
不创建别名、不交换保留方、不删除墓碑。Engine 只排除本轮被拒绝的无序 pair，继续其他候选并保留
双方配置；后续若支持合并，必须先设计清理元数据、原身份去重和资源的一致恢复契约。

未知格式或不能证明独占归属的文件和共享数据保留并报告，不对数据库空闲页、操作系统快照或
第三方缓存承诺安全擦除。

SQLite 文件及 WAL/SHM/journal 必须是非符号链接、单硬链接常规文件；先检查文件身份，打开连接后
在写 PRAGMA/schema 前再核验，清理事务前还要匹配 backend 保存的数据库身份。保留单写连接、WAL、
FULL 同步及独立只读 reader。该防护避免可信 data-dir 中意外链接或替换导致误删，不声称能抵御
同一 OS 用户持续恶意换路径；受支持备份也按独立文件处理。

## 2026-09-16：流式输出与归档查询

在原单写者、WAL、`synchronous=FULL` 和失败回滚语义上，归档列表新增最多两个独立只读连接。
SQL 读取、JSON 解码和排序在 Store 锁外完成；之后短暂持锁合并最新驻留对象，内存仍为业务
状态权威。订阅查询通过 `json_extract(data, '$.subscription_id')` 的表达式索引先过滤。
API 保留全部历史，未改为驻留列表；读连接不用于业务 claim、审批或其他 mutation。

reader 与 writer 随 Store 一起关闭，读取失败保留既有驻留降级。SQL rows 在重新获取 Store
锁之前关闭，避免与 Close 的等待形成锁环。相同会话元数据跳过重复 KV 事务；关闭检查和
runtime 身份 fence 仍保留。Agent 纯显示输出由 turn owner 按 100ms / 32KiB / 128 片段合并
后写单条 Inbox，工具和终态先 flush。详见 [背压设计](agent-stream-backpressure-design.md)。

## 背景

`bridge.Store` 早期把完整 `State`（sessions、三类 cursor、inbox 全量轮次）序列化成
一个 `state.json`：每次状态变更都在 Store 全局锁内 `json.MarshalIndent` 整个状态，
写入 `state.json.tmp` 再 rename。

在 2,000 inbox item / 128 session / 20 subscription 的隔离 harness 上（固定种子、
fake DWS、stub agent），`state.json` 约 37.6 MB。基线 commit
`61f7fe76` 上的测量（3 样本，见“指标”一节）显示：

- 一次 poll 周期的持久化阶段（PersistMessages + MarkSeen×N + SetPollCursor）
  约 860–940 ms；6k/384/60 档位（112.5 MB）升到约 2,500 ms。
- 单次 `MutateItem`（dispatch / processing / sent 各一次）约 135–150 ms（2k 档），
  6k 档约 400–430 ms，随历史状态总量近似线性增长。
- CPU profile 中 `saveLocked → json.MarshalIndent` 累计占比约 77%，
  `appendIndent` flat 约 44%。

根因是**每次高频状态变更都重写与完整历史状态等量的数据**，而不是某次具体的
DWS 慢查询或锁竞争。这解释了“状态越积越重”：inbox 是只增不删的审计历史，
终态轮次永远保留，于是单次变更成本随运行时长单调上升。

## 方案

把磁盘权威格式从单一大 JSON 文件换成 SQLite（`modernc.org/sqlite`，纯 Go、
无 CGO、无外部二进制依赖，已在 go.mod 中），并按状态归属拆表，使单次变更只
重写它自己的行：

| 表 | 内容 | 写入粒度 |
| --- | --- | --- |
| `meta` | schema 版本、迁移完成标记 | 迁移时一次 |
| `kv` | sessions / session_agents / prompt_hashes / session_config_hashes / verified_mentions / poll_cursors / profile_ingest_cursors / pending_default_group_mentions / self_info | 按类别一个小文档 |
| `inbox` | 每个 InboxItem 一行（有界 JSON payload） | 单行 |
| `cursors` | 每个 subscription 的 seen message id 列表（上限 1000） | 单行 |

### 状态归属与不变量

- **内存 `State` 仍是运行时权威**。所有读路径（HTTP API、worker、恢复扫描）
  继续读内存，不从 SQLite 逐请求 reload。SQLite 只是持久化层，不改变读写时序。
  这与 `docs/architecture-heavy-daemon.md` 的“内存态权威、避免大文件反序列化
  阻塞 Web”一致。
- **daemon 仍是 data dir 单写者**。`acquireDirLock`（flock）不变，先于打开
  SQLite 执行；第二个进程 fail-fast。SQLite 额外以 `MaxOpenConns(1)` 串行化
  本进程内写入。
- **各类游标独立推进**。同步进度位于 `message_bindings.sync_cursor`。处理、连续扫描
  和 profile 检查点仍由各自的路径推进。历史覆盖证明不能替代这些检查点。
- **终态不可重开、sending/unknown 不盲发、外部副作用前先持久化 claim** 等
  不变量由上层状态机保证，持久化层只负责把每次 commit 原子落盘。

### 事务边界

- 单 item 变更（`MutateItem`、`UpsertItem`、`InsertItem`、`MarkSeen`、
  `SetPollCursor` 等）= 一个 SQLite 事务内 upsert 一行（或一个 kv 文档）。
- 多 item 原子变更（`MutateItemAndInsert`、`MutateItemAndRelated`，用于
  execution 终态 + 结果轮次同 commit）= 一个事务内 upsert 全部受影响行。
  崩溃后要么全可见要么全不可见，保持原有“两者同 commit”语义。
- 批量操作（`MigrateSubscriptionID`、`MigrateExecutionSessionKeys`、
  `AdoptOrphanItems`、显式 `Save`）= 一个事务内重写全量。这些是低频启动/
  迁移路径，不是高频热路径。
- **持久化失败回滚内存快照**：每个 mutator（inbox 变更、session 变更、
  `MarkSeen` / `MarkVerifiedMentionSeen` / `SetPollCursor` /
  `SetProfileIngestCursor` 等游标变更）都保留旧值，`persist*Locked` 返回
  错误时恢复内存，不产生“内存已改、磁盘未落”的半提交。游标 mutator 若落盘
  失败而内存提前标记 seen，会让当前进程跳过本应重试的消息，因此同样必须回滚。

### 失败模式与持久性边界

- SQLite 写失败 → mutator 返回错误并回滚内存；调用方（worker、engine）按既有
  重试/恢复逻辑处理，与旧 `saveLocked` 失败行为一致。
- **`synchronous=FULL`**：每次 commit 在返回前 fsync，已提交事务在**进程崩溃、
  OS 崩溃乃至掉电**后都不丢。这是刻意选择而非默认：出站发送 claim（sending
  围栏）在调用 DWS 这一外部副作用**之前**提交，若该围栏在掉电时丢失，恢复后
  可能盲目重发。单行 commit 的 fsync 成本有界，不构成写放大。
- 未提交的单行写入被丢弃，等价于旧方案 tmp 文件未 rename。
- WAL 模式下读者不阻塞写者；`busy_timeout=5000` 处理偶发锁等待。
- 测试用 `faultPersist` 钩子在事务开启前注入错误，覆盖“发送成功但落盘失败”
  的 sending/unknown 围栏场景。

#### Store 关闭后的写入：`ErrStoreClosed`（2026-08-18 修复）

`Store.Close()` 会把 `s.db` 置为 nil。此后到达的持久化调用**曾直接解引用 nil backend**，表现为
SIGSEGV 而不是错误。这不是只有测试才碰得到的路径：**daemon 关停与在飞轮次竞争**时，轮次在
store 关闭后落盘结果，进程就会崩。发现于 2026-08-18 的 L3-draft 实跑
（`docs/agent-interaction-verification.md`）。

不变量：**关闭后的写入必须返回错误，不得崩溃，也不得假装成功**。

- `sqliteBackend.beginTx` 与 `persistFullStateGuarded` 显式判空并返回 `ErrStoreClosed`。两个入口
  都要判：定向持久化（inbox/kv/cursors/missions）汇聚到 `beginTx`，而批量 `Save` 走
  `persistFullState`，不经过前者。
- 判空只覆盖「关闭完成后到达」的写入，不覆盖竞争本身：所有持久化路径都在 `s.mu` 下
  读取 `s.db`，`Store.Close()` 因此也在 `s.mu` 下完成 db 关闭与置 nil（2026-08-18 复审
  补强）。若 Close 不拿这把锁，一面是 `s.db` 字段的 data race，另一面是 check-then-close
  窗口——writer 已通过判空、事务已开，Close 再关掉底层 `sql.DB`，在飞写入报
  「database is closed」而非可识别的哨兵。串行化后二选一：在飞持久化完整跑完再关，
  或写入看到 nil 后返回 `ErrStoreClosed`。
- Close-vs-Close 同样要在同一临界区内收敛：目录锁句柄 `s.lock` 的摘取与置 nil 也在
  `s.mu` 下完成，锁外只 release captured handle（syscall 不占锁）。关停路径会从多处
  调用 Close，两个并发 Close 若都能读到非 nil 句柄，会双重 unlock/close 同一个目录锁，
  第二次 unlock 还可能释放掉其他进程随后刚获取的锁（2026-08-18 二轮复审补强）。
- 为什么是错误而不是静默成功：单写者不变量下没有第二个写者兜底，落不了盘的调用方必须知道。
- 哨兵可被 `errors.Is` 识别，让「正在关停」与「真实持久化故障」可区分。

**恢复路径不得升级故障**（同一次修复的另一半）：`Engine.recoverRoundPanic` 在恢复时要写 store，
于是撞上同一个 nil 并二次 panic，recover 变 repanic——本该防止「单个坏轮次拖垮 server」的机制
恰好把 server 打死了。现在恢复路径自带内层 recover，只记日志不再向上抛。

两半各有确定性回归，且**都用实验证明过会响**（`bridge/store_closed_test.go`）：去掉 `beginTx`
判空，store 级用例立刻 SIGSEGV；去掉内层 recover，`nil store` 用例立刻 SIGSEGV。特别注意
「关闭的 store + 轮次 panic」这一个场景被两道网同时覆盖，**单独去掉任一道都仍然绿**，所以两个
用例各自针对只有一道网能救的输入——否则会得到一份看起来覆盖、实际证明不了任何一半的测试。

竞争本身另有确定性回归：`TestStoreCloseSerializesWithInFlightPersist` 用 `faultPersist` 钩子把一次
`Save` 确定性地停在 `s.mu` 临界区内（不是 sleep 撞运气），然后要求 Close 在飞写入期间不得返回、
在飞持久化必须完整跑完。去掉 Close 里的 `s.mu` 后该用例实测失败：排序断言命中「Close 在飞写入
期间返回」，`-race` 另会报 `s.db` 字段的数据竞争。「先关后写」的串行用例证明不了这一半。
Close-vs-Close 半边由 `TestStoreCloseConcurrentIdempotent` 覆盖：8 个 goroutine 同时调 Close，
串行幂等用例覆盖不到这个窗口；`s.lock` 若移出临界区，该用例在 `-race` 下实测报字段竞争。

## 迁移

### 触发与时机

`NewStore` 在已持有 data-dir 排他锁后、任何消息消费开始前检查数据库内
`meta.migrated` / `meta.schema_version` 与数据库外
`state.db.authoritative` 权威围栏：

- 标记为本构建写入的值（`complete` / `fresh`）→ 直接从 SQLite 加载。
- 已有合法 SQLite 元数据但缺少权威围栏 → 原子、持久地回填围栏；这兼容已经
  完成迁移的早期 SQLite 版本。
- 标记缺失且 `state.json` 存在 → 执行迁移。
- 标记缺失且无 `state.json` → 全新数据目录，写入 `migrated=fresh` 与
  `schema_version`。
- 两个元数据标记均缺失，但权威围栏或
  `state.json.pre-sqlite-migration.bak` 存在 → **失败关闭**。这些外部证据说明
  SQLite 可能曾经是权威源，不得从迁移时刻的旧 `state.json` 静默回灌。
- **标记为任意其他值、标记与 `schema_version` 只出现其一，或版本不受支持 →
  失败关闭**：拒绝启动并给出可操作错误。本进程无法确认未知格式/版本的权威性，
  绝不把它当作权威数据源静默使用（见
  `TestUnknownMigrationMarkerFailsClosed`、`TestUnknownSchemaVersionFailsClosed`、
  `TestMissingSchemaVersionFailsClosed`、`TestSchemaWithoutMigrationMarkerFailsClosed`）。

### 步骤

1. 读取并解析 `state.json`（兼容 pretty 与 compact 编码，`json.Unmarshal`
   两者通吃），归一化 nil map 与 `Revision < 1`。
2. 创建**不可变**备份 `state.json.pre-sqlite-migration.bak`（权限 0444，已存在
   则跳过）。备份是回滚来源，任何进程都不得就地改写。原文件全程只读，绝不
   改写或删除。
3. 在单个 SQLite 事务内导入全部 kv / cursors / inbox 行。
4. 事务提交前全量校验：逐行比较所有 kv 类别、subscription cursor 和 inbox item
   的确定性 JSON 内容，同时核对 key/行数集合。inbox 比较覆盖完整 payload，包括
   revision、Action Plan、ActionAttempts、Messages 和发送状态围栏，不做抽样。
   这是一次性启动迁移成本，不进入日常消息处理热路径。
5. 校验通过后在同一事务写入 `migrated=complete` 与 `schema_version` 并 commit。
6. commit 成功后原子、持久地写入 `state.db.authoritative`。如果进程在 commit
   与围栏写入之间退出，下次启动会依据合法 SQLite 元数据补写围栏。

### 失败与重试

- 任意阶段失败 → 事务回滚，`meta.migrated` 不存在；下次启动安全重试。
  `state.db` 的 schema 骨架可能保留，但导入行和事务内写入的 schema version
  不会提交，因此不会被当作权威。
- 原 `state.json` 在任何失败路径下都保持原样。当前进程创建备份后若遇到普通
  可捕获错误，会删除该新备份，使下次启动可重试；若进程硬退出而留下备份，
  后续启动会失败关闭，要求先核验 `state.db`，避免误判为首次迁移。
- `COMMIT` 返回错误时结果可能不确定，因此保留备份作为权威证据并失败关闭，
  不把它当作可自动重试的普通事务失败。
- 迁移是幂等的：没有任何权威证据时可重跑；合法标记存在就跳过；权威证据存在
  但标记缺失则失败关闭，不会用旧 JSON 覆盖迁移后的新数据（见
  `TestMigrationIsIdempotentAndSkippedWhenComplete`、
  `TestMissingBothMetaRowsFailsClosedWithoutRemigration`、
  `TestMovedAuthoritativeDatabaseFailsClosed`）。
- 元数据查询只有 `sql.ErrNoRows` 表示“缺失”；表损坏、I/O 或查询错误都会原样
  向上返回并停止启动，不会降级进入 JSON 迁移。

### 降级边界

- 切换后**不**做 SQLite → JSON 双写，也**不**自动把新数据降级回旧格式。
- 旧二进制直接降级会看到迁移前的 `state.json`（数据停留在迁移时刻），且因
  排他锁存在无法与新版同时运行。需要回滚时，运维应明确以备份/旧快照为准，
  这是有意的边界，不是静默行为。

## 指标（同机同 harness，3 样本）

harness：`go test -tags bench_ingest -run TestBenchIngest ./bridge/`。
固定种子 42/7，2,000 inbox / 128 session / 20 subscription（37.6 MB）与
6,000 / 384 / 60（112.5 MB）两档，fake DWS + stub agent。

阶段持久化（PersistMessages + MarkSeen×5 + SetPollCursor，2k 档）：

| | 样本1 | 样本2 | 样本3 |
| --- | --- | --- | --- |
| 基线 store | 865.8 ms | 913.8 ms | 935.7 ms |
| 候选 store | 1.0 ms | 0.9 ms | 1.0 ms |

单次 MutateItem（dispatch/processing/completed，2k 档）：

| | 基线 | 候选 |
| --- | --- | --- |
| dispatch | 133–143 ms | 0.1 ms |
| first processing | 135–141 ms | 0.0–0.1 ms |
| completed | 134–149 ms | 0.0 ms |

线性放大检验（6k 档 / 2k 档）：基线 store 阶段 2,514–2,552 ms vs 865–936 ms
（约 2.9x，随状态量增长）；候选 0.9–5.5 ms vs 0.9–1.0 ms（基本持平）。
`TestInboxItemGrowthDoesNotAmplifySingleMutation` 断言 4000 item 下单次
MutateItem 不超过 100 item 的 8 倍（实测 17µs vs 20µs）。

E2E（PollOnce → 首个 dispatch → 终态，2k 档）：

| | 基线 | 候选 |
| --- | --- | --- |
| poll_once | 1,673–1,973 ms | 530 ms |
| poll → dispatch | 1–168 ms | 13 ms |
| poll → terminal | 3,221 ms | 554 ms |

CPU profile：基线 `json.MarshalIndent` 累计约 77%；候选热路径中该符号消失，
剩余主要是迁移（一次性）与 DWS 子进程。

## category-wide KV 的边界

`kv` 表按类别保存完整文档（sessions、session_agents、prompt_hashes、
session_config_hashes、
verified_mentions、poll_cursors、profile_ingest_cursors 等），`SetSession`
会在一个事务里重写四个 session 类别。这**不是**逐行写入，但其成本上界由
**会话/订阅数量**决定，而不是 inbox 历史总量：

- sessions 四类的条目数 = 活跃 proxy/execution 会话数（每个订阅至多各一，
  且 prompt-hash 失效会删除旧条目），与历史轮次数量无关。
- `TestSessionMutationDoesNotTouchInbox` 分别准备 100 和 4000 条历史消息。
  测试禁止改写历史消息及其查询索引（按消息 ID 查找记录的数据），并记录历史消息被转换为
  JSON（保存数据的文字格式）的次数。`SetSession` 必须成功，且转换次数必须为零；
  重新打开存储后，会话更新必须保留，历史消息和查询索引必须不变。
  该检查直接验证会话写入不改写或转换历史消息，不以机器负载和磁盘等待影响的耗时比值判定。
- 对照：inbox 是只增不删的审计历史，是真正会随运行时长无界增长的部分，因此
  只有 inbox 必须逐行。把无界的 inbox 与有界的会话元数据区分对待，是最小充分
  的拆分；继续把 sessions 拆成逐行只会增加事务数与恢复复杂度，收益为零。

若未来会话数量本身大到成为瓶颈（例如数千活跃会话），再按 key 拆行；当前没有
证据支持这一步。

## 读路径放大（独立于 SQLite 的修复）

现场证据显示另一条与持久化格式无关的读放大：`/api/subscriptions` 与
`/api/inbox?subscription_id=` 会为每个订阅复制并排序**全量** inbox。
3,516 inbox / 21 订阅时，订阅列表 11–16 秒、单订阅消息 2–5 秒，而按订阅过滤
后的数据只有约 150 KB（全量约 27 MB）。修复（不改“内存权威”，不做读穿数据库）：

- `Store.LastActiveAtBySubscription()`：单次遍历 inbox（不复制、不排序）得到
  每个订阅的最近活跃时间；`subscriptionViews` 用它替换“每订阅一次
  `ListInbox()`”的 O(订阅数 × inbox) 复制排序。
- `Store.ListInboxForSubscription(subID)`：只复制并排序单个订阅的条目；
  `/api/inbox?subscription_id=` 命中过滤分支时使用，不再复制排序全量。
- 单订阅详情路径 `subscriptionLastActiveAt` 同样改用
  `ListInboxForSubscription`。

这些是读路径的算法修复，与 SQLite 无关；即使回到 JSON 持久化也应当保留。

第二版补充（端到端生效 + 消息页写放大）：

- **前端改用 scoped 查询**：后端虽已支持 `/api/inbox?subscription_id=`，但
  timeline 与 inspector 此前仍调用全量 `useInbox()` 再客户端过滤，27 MB→152 KB
  的收益没有端到端生效。新增 `useSubscriptionInbox(subscriptionId)`（queryKey
  `["inbox", subId]`，仍在 `["inbox"]` 前缀下，故既有 `inv.inbox()` 前缀失效
  依旧覆盖它），timeline/inspector 改用它；sidebar/dashboard/inbox/runtime 的
  全局计数仍用全量 `useInbox()`，API shape 不变。
- 版本 12 中 `UpdateMessages` 只改动有差异的行。时间线无需下载时不排队申请写连接，
  有变化时在写入前验证当前读取版本。参见 `TestUpdateMessagesOnlyWritesChangedRow`。
- `LastMessageTime` 从流内时间索引定位最新记录。改名只切换绑定。一次配置保存失败后，
  恢复绑定和未交付 IM 事件的原归属即可恢复正确的最新时间。相关测试为
  `TestSubscriptionMigrationRollbackRestoresMessageBinding` 和
  `TestLastMessageTimeCostAcrossSubscriptions`。

第三版补充（摄取热路径的算法放大）：

SQLite 把持久化写放大降到单行后，隔离 probe（`t.TempDir()`，2000 inbox /
20 订阅）显示摄取热路径上剩余的成本全部是**内存算法放大**，与持久化格式无关：

- **`MessageInInbox` 派生消息 ID 索引**：摄取每条消息都会调用两次
  `MessageInInbox`（`ingestProfileConversationForSubscription` 的已读短路和
  `enqueueMessage` 的入队去重），旧实现遍历**全量** inbox 的每个 item 及其
  全部消息：100 item 0.8 µs、2000 item 20 µs、8000 item 93 µs，随历史总量
  线性增长。新增 `Store.msgIndex`（`subscriptionID -> messageID -> 引用计数`）
  派生索引，查询降到 O(1)（实测 23 ns，且不随 inbox 增长：100 与 4000 item
  持平）。

  状态归属与不变量：

  - 索引是**纯内存派生结构**，不落盘、不参与迁移、不是持久化权威。`loadLocked`
    在从 SQLite 重建内存态后整体重建索引；此后所有 inbox 变更点增量维护：
    `UpsertItem`、`InsertItem`、`MutateItem`、`MutateItemAndInsert`、
    `MutateItemAndRelated`、`MigrateSubscriptionID`、`AdoptOrphanItems`。
  - 每个 mutator 的持久化失败回滚路径同时回滚索引（swap 回旧 item 或移除新建
    item 的条目），与内存态回滚保持同一语义，不产生"内存已改、索引未回滚"。
  - 引用计数覆盖同一订阅内多条 round 共享同一消息 ID 的场景（steered round）；
    空 message ID 不入索引，与旧扫描语义一致。
  - **一致性不变量（无降级）**：索引**没有**全量扫描 fallback，它必须与内存态
    精确一致；一旦失配，`MessageInInbox` 会返回**错误结论**（不是变慢）。这是
    刻意选择——加 fallback 只会掩盖维护缺陷。因此正确性由两条规则强制：
    1. **每个 inbox 变更点都在 `Store.mu` 内同步维护索引**（上述 7 个 mutator
       及回滚路径），`loadLocked` 负责冷启动整体重建；
    2. **Store 拥有 `state.Inbox` 里的每个对象**：所有写入 mutator 在存入前
       `cloneInboxItem`。若允许调用方指针别名进入 `state.Inbox`，调用方在 upsert
       之后复用并改写该指针，会同时（a）在锁外篡改活内存态、（b）让索引 swap
       用"已被改写的旧对象"计算删除键，留下陈旧条目——这正是
       `TestUpsertCallerReuseKeepsIndexConsistent` 复现并阻止的缺陷（修复前
       `UpsertItem` 直接存调用方指针，`MessageInInbox("sub-old","message-old")`
       在权威扫描已为 false 时仍返回 true）。
  - 验证：`TestMessageInInboxIndexMatchesScan` 在全部变更点与故障注入回滚后逐条
    对照索引与暴力扫描；`TestUpsertCallerReuseKeepsIndexConsistent` 覆盖调用方
    复用指针、reopen 重建与"锁外篡改不得泄漏"；增长不放大由
    `TestMessageInInboxDoesNotAmplifyWithGrowth` 断言。

- **热路径改用 `ListInboxForSubscription`**：`ListInbox()` 复制并排序全量
  inbox（2000 item 约 515 µs，8000 item 约 2.6 ms，O(N log N)），但摄取/
  dispatch 路径上 7 个调用方只需要单个订阅的条目：`outboundEchoes`（每订阅
  每轮回显过滤）、`waitingContinuedTurnForSubscription`（每次 worker flush）、
  `latestOpenItemForSubscription`、`recentOutbound`（每次 round dispatch）、
  `FormatHistory`、回显绑定候选扫描与 `RecallableActions`。全部改用已有的
  `ListInboxForSubscription`（2000 item 约 54 µs，只复制排序 N/20 的条目），
  返回顺序同为 `CreatedAt` 倒序，无行为变化。启动恢复等确需全量视图的冷路径
  仍用 `ListInbox()`。

两者都不改变"内存态权威"、SQLite 事务边界、cursor 语义或发送策略，是独立于
持久化格式的读路径算法修复。

## 取舍

- 选择 SQLite 而非“继续 JSON 但 compact/增量”：compact 只降常数（约 2–3x），
  不改变 O(全量状态) 的写放大；随审计历史增长仍会回到分钟级。SQLite 把单次
  变更降到 O(单行)，从根上解除与历史总量的耦合。
- 保留内存权威而非“读穿 SQLite”：避免每次 API/扫描查询引入 SQL 往返与
  反序列化，维持既有并发模型与恢复扫描语义。
- inbox 行内仍是 JSON payload：InboxItem 字段多且演进频繁，行内 JSON 保持
  schema 兼容弹性；边界是“单条记录有界”，写放大不再来自全表。
- 版本 12 从旧分片迁入消息后取消 5,000 条自动截断。代价是本地库持续增长，
  由控制台显示每个对话的条数、逻辑大小、容量提醒和显式清理入口。

## 相关文档

- `docs/architecture-heavy-daemon.md`：单写者、内存权威、恢复。
- `docs/poll-cursor-design.md`：三类 cursor 的推进与故障边界。
- `docs/message-processing-concurrency.md`：线性化点与半提交禁令。

## Schema 5：共享 Mission 记录

`mission_records(id, data)` 保存共享事项的 JSON 记录。
小体积记录与现有 State 一样保留内存快照，参与全量保存、订阅 ID 迁移和回滚。
关联查询使用 JSON participants；内部消息保存在 Inbox 的 subscription_message 字段，
由 Inbox 统一拥有处理状态。消息写入和参与者登记共用事务，提交后才激活 worker；
崩溃恢复只重启未完成的内部消息，不将已处理消息再投递。

第 13 版不再支持 coordinator 历史协议，不读写其任务、子步骤或投影。新库只创建当前记录需要的对象。旧调度生成的轮次不能在失去旧权限约束后按普通轮次加载，因此包含该协议数据的库不直接升级。现行事项、内部消息和发送事实仍由各自的表保存。

用量账本按 `runtime.usage_retention_days`（默认 90 天）独立保留，仅分批删除 `token_usage`
过期终态行；不参与其他业务表或文件的清理，不新增备份机制。详见 [用量设计](codex-usage-design.md)。
