# Inbox 最小常驻设计（inbox minimal residency）

状态：L1 实施中。审计依据见 `docs/inbox-residency-audit-20260820.md`；
终态年龄驱逐的安全网见 `docs/inbox-terminal-eviction-design.md`。

## 动态列表的读路径

全局动态与侧栏反复刷新。若每次把所有归档轮次连同事件、工具入参和计划历史解码、传给浏览器，刷新会和新请求重叠。
为此 `GET /api/inbox?view=activity` 从同一次 Store 快照读取常驻轮次和归档摘要，共用正常列表的订阅、Talk 所有权和系统轮次过滤。单条详情和默认列表保持完整契约。

启动缩载和运行期驱逐沿用同一个摘要构造器。每条额外保留展示和关联字段，原消息与结果各截取至多 120 个字符并断开长字符串的引用，保留命中消息 ID 用于关联语义匹配。摘要没有可执行计划、事件、附件路径或工具内容。它只随内存中的常驻与归档转换更新，无新持久化副本。代价是每条归档增加小块内存，换取刷新不解码归档正文。读取失败不能把缺失的详情当成可审批的草稿。

## 会话时间线的读取与缓存

`GET /api/inbox?subscription_id=…&view=timeline` 沿用完整列表的归档合并、归属检查、排序和自发消息标记。
在响应副本上省去 `message.raw` 与 `messages[].raw`，避免将平台原始对象反复传给 WebView。
保留标准化消息、附件、引用、Agent 事件（包括工具原始入参）和审批计划；不改 Store、默认列表或单条详情。
不带 `limit` 时仍返回完整数组。Web 在相同路径显式传 `limit=80`，使用以下分页契约：

- 仅单订阅降序，`limit` 为 1～200，返回 `{items, next_before?}`。按根轮次创建时间倒序、同时间 ID 升序，
  `before` 使用上一页的 `next_before`（根轮次 ID），不是偏移量。失效或跨范围的游标返回 409。
  不持久化分页状态。前端按需加载更早记录，刷新从首页重新推导后续游标；旧版桥返回数组时按单页处理。
- 首页额外包括运行、排队、待审批、失败、投递未决和 `focus` 指定的可见轮次。子草稿随同父轮次整组返回。
  `pending_reply` 是给用户的私有输出，按历史展示；有未投递指令的定时报告仍在首页。Stand 对话不占页数。
- 在 Store 锁内提取轻量元数据，锁外排序选页。驻留正文直接取内存副本，只有选中的归档 ID 通过独立读连接
  分批读取。取回后重新检查驻留状态及归属，清理掉的行不复活，最新驻留覆盖旧归档。读取失败显式报错。
  扫描元数据的开销仍随历史条数增长，首屏不约束任务数、单轮字节数或用户主动加载的总页数。
- 消息页同样显式传 `view=timeline`，返回 `pending: []`，避免重复读取上述轮次。普通消息与轮次独立分页；
  较早的普通消息在对应轮次加载后会按消息 ID 和回显规则合并。默认消息接口仍返回原有 `pending`。

消息和时间线轮次查询都在最后一个观察者离开时取消在途读取，普通视图保留 15 秒缓存供快速返回，
指定 `focus` 的独立快照离开即回收。提交回执只合入已有快照，不为已回收的会话重建缓存；下次打开从服务端重新读取。
首次合并前等待轮次快照，避免先把轮次中的消息当作普通消息显示。初次读取轮次失败时仍可查看普通消息，
后台刷新失败时保留已有快照并提示用户；手动重试只重新读取轮次，不重复提交任务。

`agent_event` 在广播副本上附带订阅 ID，不写入事件历史，不因输出片段重读平台消息页。
收到明确带订阅标识的消息或轮次事件时，
只跳过标记为其他订阅的时间线；全局动态、详情和 Stand 对话仍按原前缀刷新。缺少归属时仍刷新全部 Inbox，
断线重连仍补取快照，定时轮询继续兜底。事件不直接拼接进缓存，避免把部分事件当成完整轮次。

## 背景

`State.Inbox` 曾把全部历史 round 常驻内存，loadState 启动时全量解码
SQLite inbox 行（issue #688576 OOM）。fix/oom-inbox-eviction 引入按年龄
驱逐终态 round 的安全网（默认保留 7 天），本设计在其之上收敛到
"最小常驻"：只常驻活跃工作集，历史 round 以摘要 + SQLite 归档存在。

## 不变量

1. **消息 ID 可查范围不变量（R1，最高优先级）——定稿：SQLite 持久索引**
   去重不再依赖内存 msgIndex（已移除），改为 SQLite 持久表
   `round_message_ids (message_id PRIMARY KEY, subscription_id, item_id)`
   （schema v3，subscription_id 带二级索引）：
   - 写入：`persistInboxItem` 在同一事务内 upsert round 的消息 ID，
     提交即生效；事务回滚不泄漏未提交身份。
   - 读取：`MessageInInbox` 单点查、`MessagesInInbox` 批量 IN 查询
     （摄入批一条 SQL，不逐条）。摄入是单线程串行管道（PollOnce 顺序
     处理、Store.mu 内查重+落库），无并发写者，批内自重复由 alreadySeen
     与 worker pending 按 ID 替换覆盖，平迁无竞态负担。
   - 覆盖是**单调的**：消息 ID 一经登记永不删除。round 消息集变更、
     终态驱逐、启动加载收窄都不减少覆盖；订阅变更按 upsert 重映射归属。
   - v2→v3 迁移在同一事务内建表 + 从全部 inbox 行回填（只提取小体积
     ID 三元组，内存不随归档规模增长），CAS 版本栅栏与既有迁移一致。
   - seen 列表（cursors 表，每订阅 1000 条上限）**保留**：它标记的是
     "已处理"，包括从未进 inbox 的消息（回显跳过、fenced dispatch、
     本人消息），这部分 SQLite 去重索引天然不覆盖；二者职责不同，
     不构成双轨。PollOnce 门控保持 `alreadySeen && inInbox` 合取语义。
   - Action Plan 可以引用订阅历史消息，投递引用保存在 `message_targets`。
     它们不进入 round 输入和此去重索引；贴表情或引用旧消息不代表消息已经作为 trigger 消费。
     目标解析与审批后的引用保持见 [消息目标设计](response-plan-design.md#3-anchorless-与定向动作)。

2. **单写者与 revision CAS**
   数据目录单写者不变（daemon 独占）。所有变更仍走 Store.mu 线性化 +
   SQLite 单行提交；rehydrate-on-write 必须先读归档行再克隆变更，
   revision 语义与常驻路径一致。

3. **普通保存不删除归档行**
   full-state 保存只 upsert 常驻行，不删除归档行（沿用 eviction 设计）。本人显式确认的订阅记录
   清理是例外：只在持锁启动维护窗口按订阅删除内容，之后重载 State；保留 `round_message_ids`、
   必要投递证据和历史 Proxy 负面身份，并以清理水位阻止旧消息重放。详见
   [SQLite 清理边界](sqlite-persistence-design.md#显式订阅清理与归档保留的例外)。

## 常驻规则（L1b 启动收窄）

启动加载与运行时驱逐共用同一判定（`residencyWanted`）：

- 常驻（完整对象）：非终态 round（queued/processing/draft/failed/
  pending_reply）；带未决投递 attempt（sending/unknown/recalling/
  uncertain）的 round；带未清理 trigger reaction 的 round；
  保留窗（runtime.inbox_terminal_retention，默认 7 天）内的终态 round
  （回显守卫/本人回复守卫/prompt 上下文需要近期已发送内容，与驱逐
  安全网的稳态保持一致）。
- 摘要（`inboxSummary`，含动态列表所需的短预览、标识、状态与时间）：其余
  终态 round。聚合读者（LastActiveAtBySubscription、HasDirectSendSince）
  合并摘要；点查/变更经归档回读与 rehydrate 兜底；`InsertItem` 对摘要
  存在的 ID 拒绝插入，防止覆盖归档行。
- 归档（仅 SQLite 行）：摘要数据也不需要的超龄历史——当前版本摘要
  全量保留，短预览的内存成本随条目数增长，年龄驱逐只作用于完整对象。

外部 Execution catalog 需要排除曾被 Proxy 使用过的 provider session，但不能为每次列表请求
全量解码归档。`Store` 因此在 `loadState` 本来就逐行解码 Inbox 时，额外构建一个去重的
`role=proxy + session_id` 紧凑投影；每次 Inbox 事务成功提交后只做单调追加。投影不保存消息正文、
Event 内容或完整 round，大小只随历史 Proxy session 数增长；驱逐、summary-only 启动和归档回读
都不会删除它。该投影是 Execution/Proxy 产品边界的 fail-closed 负面身份，不是第二套 session 状态机。

`NewStore(dataDir, retention)` 传入保留窗即启用收窄；不传保持全量加载
（测试与工具路径）。生产入口传 `runtime.inbox_terminal_retention`。
订阅迁移（MigrateSubscriptionID/AdoptOrphanItems）执行前先
`rehydrateAllSummariesLocked`，保证全历史可见（迁移低频，代价可接受）。

已知边界（L2 前）：validateSupersedingPlan 与 todo intent 去重只扫常驻
集，引用超龄归档 plan/intent 会失配——L2 语义索引落地后消除。
已知代价：收窄加载仍会解码全部行后丢弃非驻留对象（内存达标，启动
CPU 未降）；如需连解码也省，需要摘要列 schema，属后续优化。

非终态 round 全部常驻意味着路由读者（waitingContinuedTurnForSubscription、
latestOpenItemForSubscription）与恢复读者（RecoverStaleRounds、
BlockedInboxItems）在 L1b 无需改动即保持正确：它们只关心非终态/未决集。

## 观测

`Store.ResidencyStats()` 与 `/api/health` 的 `inbox_residency` 段：
常驻 round 数、估算字节、启动加载行数、冷回读/复水/驱逐计数、
按 purpose 分类的读路径计数（recovery/engine_scan/ui_list/routing/
guard/dedup/aggregate/point/merged）。观测只读、不改变行为，后续重构
必须保留。

## 失败模式

- 摘要与归档行不一致（摘要丢失）：点查走归档回读兜底，摘要缺失只影响
  枚举类查询的可见性，不影响数据完整性。
- rehydrate 失败（SQLite 读错误）：变更路径返回错误、fail-closed，
  不做静默重建。
- 订阅迁移：迁移前先把受影响订阅的归档 round 复水为常驻，迁移逻辑
  保持对全量可见（迁移低频，代价可接受）。

## 分层落地

- L1a（R1 定稿）：round_message_ids 持久索引 + MessageInInbox 批量点查
  切换 + 内存 msgIndex 移除。L1b 的启动收窄以本层为硬前提。
- L1b：loadState 只加载非终态 round + 订阅摘要（消息 ID 集合不再装
  内存）；点查/变更按需 rehydrate，保持 revision CAS 与单写者不变量。
- L2：todo_intent/plan_id 语义索引（R4/R5）。
- L3（暂缓，2026-08-20 评估）：时间窗读者（outboundEchoes 回显守卫、
  bindOutboundMessage 撤回对账）改持久结构 + handleInbox 分页投影。
  暂缓原因：守卫窗口（回显 10 分钟 / 绑定 15 分钟）远小于最小保留窗
  （7 天），L1b 之后窗口内 round 必然常驻，现有常驻扫描在功能上已经
  完整——改持久结构只是性能/结构优化，却要承担 R2/R3 用户可见事故级
  风险；现有定向测试（echo_filter_test、direct_turn_continue_test）
  固化的是当前数据源行为，不足以护航数据源重写。handleInbox 分页需要
  Web 前端契约同步变更，超出后端安全增量范围。待出现实际规模压力或
  前端分页需求时，再带定向回归（本人已回复不再发送、撤回对账匹配）
  重新立项。
