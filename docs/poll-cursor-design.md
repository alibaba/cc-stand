# PollOnce Cursor 设计

## 事件接收顺序

普通平台消息和默认订阅首条消息的原文、IM 事件、Seen 与轮询游标在同一事务提交，见[消息归档设计](message-archive-design.md#提交与恢复)。提交失败向调用方返回错误，游标不动，避免跳过尚未接收的输入。提交成功后的派发失败由保留的事件恢复，不靠游标回退重拉。异步语义判断不延后轮询，未完成的判断由 CC 自己的交付记录恢复。同步历史和已过滤的回显不会额外触发语义判断。

## DWS 消息事件提示与轮询降级（L1）

默认 daemon 为每个实际参与轮询的 DWS profile 启动一个常驻 consumer，同时订阅全部单聊和
全部群聊接收事件，共享 DWS 管理的组织 Stream bus。账号 selector 在启动时解析并固定，
不能跟随 DWS current。`poll-once` 不启动消费者。平台选项 `message_events: false` 可恢复
原轮询频率；配置关闭平台、停用最后一个订阅或 daemon 停止时取消对应消费者。
临时 App Talk 在常规平台轮询之前独立摄取；即使已无常规订阅平台，本轮仍可能已处理 Talk
回复。这个早退出口需同时清理已不需要的事件消费者，并返回已摄取的 Talk 计数，不能将其清零。

事件只是发现线索：只保留会话 ID、消息 ID、单聊标记和创建时间，不缓存正文、token 或
完整 envelope。daemon 原有 heartbeat 消费提示，所以正常延迟仍由 `listen_interval` 决定。
连接 ready 后，空闲 unread 查询降至每分钟一次；连接未就绪或退出后，降级为每 5 秒一次
（用户配置更慢时仍按配置）。mentions、list-all、self scan 和公平会话补扫保留原周期，
保障本人消息、已读消息、未知群 create/fork 命令及断线期间的恢复。

已绑定会话收到事件后，直接走 `reconcileConversationScan`，沿用限流、组织授权隔离、
附件、Seen、live dispatch fencing 与原有审批路径。重复事件合并到同一会话；补拉成功前
不删除提示，ack 按 revision 比较，不能吞掉补拉期间的新事件。每 profile 最多保留 256 个
会话提示，每周期最多尝试补拉 16 个；单会话退避/隔离只跳过当前提示，不占补拉预算，
不能由队首冷却会话饿死后续会话。账号级限流仍停止该 profile 本轮的全部采集，所有未处理
提示保留至冷却结束后的下次轮询；它不受 5 秒 fallback unread 周期限制。提示表溢出转为
全账号历史补偿，内存不会随事件流无限增长。
尚未绑定的会话用已有 list-all 发现和身份匹配，不能用事件正文创建订阅或证明身份。
未知会话的 hint 会让本轮 list-all 立即具备调度资格（仍遵守现有退避/限流）。已绑定会话
则直接历史补拉，两者都不等待每分钟的 unread 安全网，因此不会由该周期引入平均 30 秒延迟。
回调不并发发起 unread：事件在下次 `PollOnce` 消费，实际等待还包含当前轮询工作、
`listen_interval`、队列预算和退避，不承诺绝对一秒到达。

事件时间不能证明连续覆盖。特别是 Stream 可能早于历史索引：若事件命名的消息尚未落库，
即使其时间早于已完成 coverage，也必须从该边界重查历史；未观察到目标消息不能报完成，
失败不推进扫描终点，提示保留并沿用既有退避。历史中已落库的重复 ID 可以直接收敛。
事件与历史共用创建时间解析：兼容 DWS 实际输出的本地 `YYYY-MM-DD HH:mm:ss`、
RFC3339 和毫秒时间戳；无时区格式沿用历史消息的进程本地时区。不能因格式不同丢掉
延迟事件的旧时间，否则补拉会从较新的 coverage 开始并一直找不到边界 ID。
ready 触发一次补偿以关闭连接建立前的窗口；补偿期间发生的 overflow 保留到下一轮。

消费者不直接摄取消息，不推进任何 cursor，不改变模型输入或发送裁决，风险等级 L1。
验收场景包含空闲 60 周期的调用计数、事件到达后消息已读、重复事件、历史索引滞后、
不同 profile 同会话 ID、终态订阅失败与停用/取消。真实账号投递、实机 CPU 和长期运行
仍需另行验证，不能从命令存在或合成测试通过推断这些结果。

## 2026-09-15 平台插件边界

根 platform.Transport.Read 提供分页消息与 CoveredThrough。bridge 在持久化成功后推进已证明的连续扫描范围，零 coverage 不能用最新消息时间补齐。DWS 发现线索继续触发权威历史扫描；其他平台直接复用同一扫描/摄取路径。实例、账号与会话共同限定路由，默认 DWS 的旧键兼容，其他实例不能继承主 DWS 身份。

详细接口与失败不变量见 [插件设计](platform-plugin-design.md)。


## 公共账号身份与已验证提及

身份解析优先使用当前 profile 的持久缓存，单组织显式 primary selector 与空 tag 共用身份。
get-self 失败不阻止采集；`list-mentions` 已验证的 `@我` 可以在身份未知时满足 `others` 与
`{me}` 触发条件，`me`、自定义关键词、本人消息和回显/去重规则继续生效。没有姓名时 `{me}`
不能变成匹配全部消息。自动补全的证据边界见 [身份补全设计](dws-self-identity-fallback.md)。

此次不改变 Seen、VerifiedMentions 和 cursor 的提交点，不新增历史重放；保留既有去重与
提及升级规则，不因修复重置消费标记。验证新入站链路应使用新的真实 @。

### 扫描与触发之间的组织标识

`source.profile` 是请求 selector，`Message.Profile` 是 adapter 确认后的路由 tag。
`FetchHistoryPages` 固定 DWS selector，并为整页消息打标；conversation scan 将页内的
tag 原样传给 ingest。空 tag 已经代表主组织，不能再次补成订阅里保存的 corpId，否则
身份修复写 `self_info`、触发读 `profile_self_info[corpId]`，会只入 history 而漏建 turn。
扫描函数不再接收第二份 profile 参数，避免未读扫描、定时扫描、list-all/mentions 补扫
各自重新解释同一个组织。旧群改绑后的重试使用更新后的 source，由 adapter 重新打标。

未读指纹、会话 collector、限流和退避也使用已归一 tag，与定时扫描共用状态键；归一不改变
订阅 ID 或任何持久游标。身份读取只依据已发现的主组织绑定复用主账号缓存，次组织与尚未
确认的组织继续隔离。完整失败边界和重启验证见 [身份补全设计](dws-self-identity-fallback.md)。

## PollOnce 与配置写的锁解耦（Issue #688126）

### 锁模型

| 锁 | 保护对象 | 持有者 |
|---|---|---|
| `pollCycleMu` (context 可取消互斥门) | 轮询周期串行化；poll 状态 map（backoff、collector 时间、unread 指纹） | `PollOnce` 全程；HTTP fork 入口在创建订阅期间 |
| `pollMu` (RWMutex) | `Engine.cfg` 配置权威 | 快照读 RLock；配置写/窄增量提交 Lock，均为毫秒级短临界区 |

锁顺序固定 `pollCycleMu -> pollMu`，禁止反向。`PollOnce` 不再用
`pollMu.Lock()` 覆盖整轮：周期开始时短暂 RLock 取得不可变配置快照
（`pollCycle`），所有 DWS、附件、消息读取都在配置锁外执行；配置写
（`withConfigMutation`）因此只等待快照/提交临界区，不再等待整个轮询周期。
poll 状态 map 由 `pollCycleMu` 保护，只有持有周期锁的路径读写。

Action Plan 的 `pending -> sending` claim 与 plan commit 继续在
`pollMu.RLock` 下重读当前订阅与策略，既有安全语义不变。

### 窄增量提交（commitConfigIncrement）

轮询周期对配置的修改只有三类窄增量，全部通过统一提交路径落回 live 配置：

1. 学习单聊 `conversation_id`（`learnConversationIDsFromCache`、单会话补拉、
   默认订阅发现）；
2. 旧空 profile 群自愈（`rebindLegacyGroupProfile*`）；
3. 默认自动订阅与群快捷命令创建（`commitAddedDefaultSubscriptions`、
   `createDefaultGroupSubscriptionLocked`、`forkSubscriptionLocked`）。

提交在 `pollMu.Lock` 内按 read-modify-write 完成：clone live -> 窄合并 ->
`ApplyDefaults + Validate` -> 持久化 -> 发布内存 -> 释放锁后 broadcast。
不变量：

- **先持久化，后发布**：save 失败时内存、broadcast、cursor 全部不变，错误
  上抛使本批失败，不推进 cursor；不存在内存领先磁盘的脏状态，也没有失败后
  依赖脏标志的自动重试。
- **合并不覆盖用户并发修改**：conversation ID 只填充 live 仍为空的订阅；
  新增订阅按 ID 与稳定会话身份双重去重；profile 自愈只写 live 仍为空的
  `source.profile`。
- **live 规则门禁**：默认自动订阅候选在写锁内按 LIVE 配置重新判定。周期
  快照里规则开启、但并发保存已关闭 `default_subscriptions.*` 时，旧 unread
  结果不会新增订阅、不写配置、不创建 workdir、不 enqueue。
- **目录生命周期**：自动订阅的 memory workspace 只在候选被 live 门禁接受后
  创建；提交失败时删除本轮新建目录，不残留。fork/create 的 workspace 在
  提交失败时同样回滚。
- **静默周期零副作用**：增量为空（`errConfigIncrementUnchanged`）时不落盘、
  不广播。
- 提交成功后周期快照从 live 刷新（`refreshCycleFromLive`），同一轮后续路由
  使用新状态；因提交会重建订阅切片，索引一律按订阅 ID 重新定位。

### 副作用 fencing

周期基于开始时的快照路由，但产生 Enqueue、proactive round、自动确认表情等
agent 副作用前，必须按 live 配置重新授权（`dispatchAuthorized` /
`ingestDefaultSubscriptionLastMessages` 的 live 重读）：

- 订阅被并发保存删除、禁用，或 platform/profile/source type/target 路由身份
  变化时，跳过 dispatch；
- 被 fence 的消息保持已持久化、已 Seen，`poll_cursor` 照常推进到该消息——
  按既有 cursor 语义安全收敛，下一轮不会重放；
- 发送/动作路径的 fencing 仍由 plan commit/action claim 在配置读锁内重读
  订阅完成，两条栅栏互不替代。

### 失败模式

| 失败 | 行为 |
|---|---|
| 慢 unread 在途时配置写 | 配置写只等快照/提交临界区，毫秒级返回；周期继续用旧快照路由，副作用前 fence |
| 周期中订阅被禁用/删除 | dispatch 被 fence；消息已 seen 且 cursor 推进，不重放 |
| 周期中自动订阅规则被关闭 | live 门禁丢弃候选；零配置写、零 workdir、零 enqueue |
| 窄增量保存失败 | 零内存发布、零广播、cursor 不推进；本批失败，下一轮从旧状态重新发现 |
| 学到的 conversation ID 与用户并发手填 | 用户值赢（fill-only-empty） |
| fork/create 目标被并发创建 | 写锁内 live 复查返回冲突，workspace 回滚 |
| 进程在提交前崩溃 | 增量未发布即未发生；发现机制下一轮重建 |

## 背景

`cc-stand` 的 daemon 按 `runtime.listen_interval` 周期调用 `Engine.PollOnce()`。
`PollOnce()` 的职责不是简单缓存消息，而是把 DingTalk 新消息送入
proxy / execution 流程。当前采用 profile 级混合采集：

```text
每轮：list-unread-conversations（每个 profile 一次）
  -> 未读指纹变化时，对该会话执行分页 history scan
  -> 对已绑定的自聊订阅补拉（沿用会话扫描间隔、退避和连续覆盖游标）
每 30 秒：list-mentions 补偿已经读掉的群 @
每 60 秒：list-all 增量补偿未进入未读列表的消息
  -> 已订阅会话先用分页 history scan 补到发现批次的最新消息 ID
  -> 再识别未知群里的本人严格 create/fork 命令
  -> profile + conversation ID 本地路由 -> 持久化 -> 去重
  -> 附件准备 -> MarkSeen -> 回显过滤 -> agent 流程
每轮每个 profile：最多补扫一个最久未扫描的启用订阅
  -> 同一订阅最短间隔 1 分钟，覆盖始终已读、不再出现于 unread 的会话
```

旧实现每个订阅每轮同时执行一次 `Poll` 和一次 `History`。19 个订阅、2 个 profile、
1 秒间隔时会产生约 40 次消息读取，并且固定 ticker 在慢轮次结束后可能立即追赶下一轮。
新实现把每轮消息读取限制为 O(profile)：除变化的 unread 会话和发现批次要求的正确性补拉外，
每个 profile 每轮最多增加一个自聊优先扫描和一个公平周期扫描，而不是遍历所有订阅。未读会话使用
`(unreadCount, lastMessageCreateTime, lastMessageId)` 内存指纹，只在指纹变化时补拉会话；
`list-all` 不再作为每秒消息流，也不能单独证明会话没有缺口，只是低频发现器。daemon 在每轮完成后再等待
`listen_interval`，不会追赶欠下的 tick。

### 自聊不等待全账号历史补偿（2026-10-10，L1，补充 L2 回放）

自聊可能始终处于已读状态，不进入 DWS 未读列表。服务停机后的 `list-all`
历史补偿可能需要多页、缩小窗口或超时；它位于普通周期扫描之前，失败分支
还会跳过本轮周期扫描，导致自聊消息长时间不进入本地仓库。

在 unread 摄取后、mentions/list-all 之前，每个 profile 至多额外补扫一个启用的
自聊订阅（user 且 owner_name 非空）。使用同一会话扫描实现、collector key、
最短一分钟间隔、限流/跨组织隔离和失败退避；不从最新时间重新建窗口，不重置
历史 profile cursor 或 Seen。身份和组织解析仍沿用生产匹配规则。
正常周期扫描保留原有公平选择，刚扫描的自聊本轮不可再次占用普通扫描名额，
其余订阅不会因自聊优先被挤掉。额外读取上界为每 profile 每轮一个会话，
不恢复遍历全部订阅的旧方式。

自聊页完成摄取后才推进自身 coverage；之后的历史补偿失败不能撤销已经落盘的
消息或推进未完成的 profile 区间。消息入队、回显过滤、Proxy 工具和发送策略
均由既有流程裁决。该修复保证自聊不被同一轮的历史补偿挡在后面；下一轮仍受
当前轮调用耗时和一分钟扫描间隔影响，不承诺按 listen_interval 秒级送达。
回归与真实 Codex 合成场景回放见
自聊优先扫描验证记录。

历史实现每轮按固定滑动窗口拉取：

```text
lookback = max(2 * listen_interval, 10m)
start    = now - lookback
end      = now
```

这个策略能降低漏消息风险，但有两个问题：

1. `listen_interval=10s` 时，实际每轮仍回看 10 分钟，UI 语义和运行行为不一致。
2. 固定窗口无法表达“已经成功处理到哪里”，只能依赖 message ID 去重抵消重复拉取。

更准确的会话读取模型是独立的连续覆盖 cursor：

```text
start = conversation_scan_cursor.timestamp - overlap
end   = now
```

`overlap` 是一个很小的回看补偿，用来覆盖 DWS 时间精度、同秒消息和轻微延迟。
重复消息仍由 message ID 去重。`poll_cursor` 记录处理进度，不能再作为“服务端区间已完整读取”的证明。

### DWS profile 隔离

订阅源可选携带 `source.profile`。primary profile 对外保持空字符串，以兼容既有订阅 ID；
发现多个 profile 后，DWS 命令内部仍对 primary 使用固定 corpId，其他组织的固定 corpId
写入 source 并参与确定性订阅 ID 的哈希，因此相同会话 ID 在不同组织不会共享订阅、消息
或游标。空 profile 固定路由到 primary，不随 DWS current profile 切换。轮询和历史补拉
只使用订阅所属的单一 profile。

跨 profile 的未读、@我搜索和全量补偿都固定到单一 profile。普通临时错误按采集器或会话
分别退避；一旦 DWS 返回 `RATE_LIMIT_ERROR`，则对该 profile 启用共享冷却，避免不同会话的
独立重试持续消耗同一组织配额。DWS 限流实测多为瞬时抖动而非持续限流，因此冷却分两段：
连续命中在前 3 次内只暂停 5 秒（快速重试，不阻塞实时性），仅当同一 profile 连续第 4 次
仍被限流才开始指数拉长（15 秒起步），并封顶 1 分钟——远低于放大到 5 分钟的旧值。期间任
何一次采集成功都会清零连续计数，下一次命中重新从 5 秒起步。冷却期间暂停该 profile 的
未读、@我、全量补偿和单会话补拉，其他 profile 继续工作；全部实时采集都失败时才返回
聚合错误。

失败退避按类别分表（SVIP-4）。普通临时错误维持既有 5s×2 封顶 1m；跨组织权限拒绝
（`CrossOrgPermissionDenied`）、会话扫描抓取失败（`errConversationScanFetch`）以及落在
会话扫描 collector key（`conversation:<subID>`）上的非进度类错误改用陡化表：2s 起、每次
×4、封顶 10m。这类失败由对端权限或会话可抓取性决定，按分钟打转不会自愈，实测在 6GB
无 swap 主机上贡献了 900+ WARN/h 的日志风暴直至 OOM。incomplete/boundary-absent 等
进度信号不属于此类，仍走短退避，避免消息可见性抖动拖慢投递。告警同步收敛：同一失败
只在首次、退避时长升级、以及之后每第 10 次记 WARN，稳态重试记 Debug。

轮询目标是“DWS 发现的 profile”和“启用订阅显式声明的非空 `source.profile`”的并集。
profile discovery 首次失败时，隐式空 primary 失败关闭，但显式 secondary profile 仍按其
selector 独立轮询；`discover_profiles=false` 也不会让显式 profile 订阅从轮询目标中消失。
profile list 可用时，组织名 selector 会先规范化为 stable corpId；轮询目标、消息 tag 和订阅
匹配共享同一规范化结果，名称与 corpId 不会让同一组织重复采集。

空 profile 解析遵循 fail-fast 不变量：`sourceProfile` 只有在单 profile 兼容模式
（legacy 无 profile 配置，或 discovery 恰好只发现一个 profile）下才允许返回空 selector；
没有任何可用 profile 快照时必须返回错误，由 Poll/History 等调用方记日志并走既有失败
退避，绝不带空 selector 静默拉取——空 selector 会落到 DWS current profile，错 profile
的 list/list-direct 返回空且无错误，订阅会"安静地坏掉"（见
`specs/profile-fallback-instability.md`）。相应地，discovery 的空快照不再被
`configuredProfiles` 伪装成单 profile 兼容模式。作为可观测性兜底，Poll 成功但结果为空、
且使用的正是空 selector 时，会按 source 限频（默认每 10 分钟一次）记一条 `slog.Warn`，
用于区分"窗口内真无消息"与"DWS 登录/profile 状态异常"；显式绑定 profile 的拉取不受影响。

DWS 的跨组织数据授权可能让同一个稳定 `conversation_id` 同时出现在 primary 和 secondary
profile。profile 仍参与订阅 ID、消息、游标和发送路由，但**默认自动订阅**会把这种结果视为
同一会话的镜像，只保留一个归属 profile：已有订阅优先；同一批首次发现时空 profile 的
primary 优先。另一个 profile 不会再自动创建副本，也不会接管发送。只有携带稳定
`conversation_id` 的会话才执行此去重；无法证明同源的未绑定私聊继续保持 profile 隔离，
不同 `conversation_id` 即使联系人相同也仍是两个独立订阅。用户显式创建的跨 profile 订阅
不由该自动发现规则合并。

升级前没有 `source.profile` 的旧群订阅若实际属于 secondary，可在轮询持有 `pollMu` 时执行窄化
自愈。secondary 的未读、@我或 `list-all` 批次直接发现相同 conversation ID 时即可补写该 profile；
若空 profile 单会话补拉明确返回 `CrossOrgPermissionDenied`，则只探测本轮新鲜发现的其他 active
profile，并且必须恰好一个成功、其余均为同类跨组织拒绝。任何网络/认证错误、profile discovery
失败或多 profile 成功都使结果不确定，保持空 profile。配置原子保存成功后当前消息批次继续按新
profile 写入；保存失败回滚且本批失败，不推进 cursor。

该修复不派生新 subscription ID，也不移动 `poll_cursor`、`sync_cursor`、归档原文、Inbox、Memory
或 Agent Session。后续启动识别“非空 profile + 空 profile 时代的确定性 ID”为已修复旧群，不再
执行 ID 迁移。普通用户/API 修改 profile 仍由 routing identity 不可变规则拒绝。

## 四类 Cursor

当前实现保留四类相互独立的 cursor。任何一个较新的 cursor 都不能替代另一个 cursor 的故障边界。

### `profile_ingest_cursor`

位置：`state.json` 的 `profile_ingest_cursors` 字段，key 为 `platform|profile`。

语义：某个平台/profile 的低频 `list-all` 补偿批次已经完成本地路由和持久化的时间边界。

推进条件：该 profile 查询成功，发现批次中所有已订阅会话都已通过下述
`conversation_scan_cursor` 补到批次最新消息 ID，并且本批所有可路由消息都已写入对应对话的消息表、
完成 Seen/触发处理。空批次也推进，避免反复读取同一冷启动窗口。正常增量批次推进到本轮
`now`；历史积压先按最多 6 小时切片，仍超过 DWS 单次 20 页预算时，再把时间窗口逐步减半到可完整分页的区间，
只推进到该区间的 `chunk_end`，并让下一轮立即继续后续区间。查询、路由、配置落盘或消息
落盘任一步失败都不推进。下一轮从 cursor 减去 2～10 秒 overlap 后继续，因此分段边界处
仍由 message ID 去重，不跳过消息。

profile 之间 cursor 完全隔离；一个 profile 失败不会阻止其他 profile 推进。

例外：跨组织数据授权缺失（DWS `CrossOrgPermissionDenied`）不是可重试的临时错误，只有订阅者
重新授权才会恢复。若按上述「所有已订阅会话都必须补齐」的条件处理，一个外部组织会话就能让整个
profile 的 `profile_ingest_cursor` 永久停住，其他订阅全部饿死（线上表现：游标冻结 27 小时，
自己在群里发的消息再也不被消费）。因此这类失败按订阅隔离：

1. 该订阅从本批 `list-all` 摄取中被剔除，不参与批次完整性判定，其余会话照常摄取，游标照常推进；
2. 被剔除的订阅**不推进**自己的 `conversation_scan_cursor`，也不写 Seen，因此被跳过的窗口仍是
   「未证明」状态，重新授权后由权威会话扫描重放，不会静默丢消息；
3. 隔离窗口记录在 SQLite `kv` 的 `subscription_ingest_issues` 行（`next_attempt_at`），不放在
   轮询协程的内存退避表里；控制台授权成功后由 HTTP 侧改写同一行即可立刻解除隔离，
   `list-all` 补偿、未读扫描和周期兜底三条路径共用这一个判定；
4. `next_attempt_at` 到期后仍会再探一次，因此授权在钉钉侧被静默恢复时无需控制台操作也能自愈。

其他可重试错误（分页不完整、边界消息暂不可见、限流、超时）语义不变，仍然阻塞本批游标推进。

### `conversation_scan_cursor`

位置：SQLite `kv` 的 `conversation_scan_cursors` 类别，key 为 subscription ID；旧 JSON
状态导入时读取同名字段。值是 Unix 毫秒时间戳。

语义：该订阅绑定会话的权威 `list-direct` / group history 来源，已经从更早覆盖边界开始连续分页、
持久化、Seen 并分发到的时间边界。它是唯一表示“这段会话时间区间已经扫描过”的游标。

单写者：只有 `reconcileConversationScan` 可以在运行时推进。`list-all`、mentions、unread 摘要、
历史查看、`sync_cursor` 和单条消息处理都不得写它。

推进规则：

1. 每页先按时间排序，完成消息持久化、Seen、回显/命令/agent 分发，再推进到该页最新时间；
2. 分页失败、取消或达到本轮 20 页上限时，只保留最后已完成页的边界；
3. 全部追到请求 `end` 后才推进到 `end`，因此空的尾段也能被证明；
4. `list-all` 或 mentions 要求补到某个发现批次时，除了 `caughtUp` 还必须在权威页中实际看到该批
   最新消息 ID。ID 尚不可见时不越过该时间、不处理发现器副本、不推进 profile/mention checkpoint；
5. unread 指纹同样只在上述补齐和摄取成功后记录。

全新自动订阅尚无 coverage 和 `poll_cursor` 时，首次扫描通常使用冷启动窗口；若 unread 或 mentions
给出的精确发现边界早于该窗口，则只把起点扩到该边界减 overlap，保证已知消息仍由权威会话接口
摄取。该例外不扫描边界以前的历史，也不适用于手工订阅或已有 `poll_cursor` 的升级状态。

周期兜底按 profile 选择最久未尝试的一个启用订阅，同一订阅至少间隔 1 分钟。尝试时间只用于公平
调度，不是持久化覆盖证明；大积压或失败会让出下一轮给同 profile 的其他订阅。尚未学习稳定
`conversation_id` 的单聊也可按 peer 使用 `list-direct`，成功页会学习 ID。

这个语义依赖一个明确前提：`FetchHistoryPages` 对已绑定会话按起点前向返回完整、有序结果。如果 DWS
会永久省略中间消息，或空结果并不表示该时间段完整，则客户端时间戳无法给出严格无缺口保证；需要
DWS 提供服务端 sequence/resume cursor 才能解决。

### `sync_cursor`

版本 12 起保存在 `state.db` 的 `message_bindings.sync_cursor`。同一对话的不同订阅分别推进。

语义：已成功写入本地消息仓库的最新消息时间。

用途：

- 时间线和历史消息缓存
- 订阅消息查看
- memory 初始化和上下文补齐

控制台向上翻页的 `has_more`、`next_cursor` 和 `next_before` 合约独立记录在
[`history-pagination.md`](./history-pagination.md)。它只决定 Web 时间线如何展示
本地缓存和按需 DWS backfill 结果，不推进 `poll_cursor`。

推进条件分两条路径：

```text
后台实时扫描 → commitLivePage → 原文、受理证据、事件与本批允许推进的位置一同提交
按需同步 → adapter.History(cursor, now) → PersistMessages 提交原文与 sync_cursor
```

`sync_cursor` 不代表消息已经触发 agent，也不代表它之前的服务端区间无缺口。覆盖游标存在时，按需
历史从较旧的覆盖边界开始，避免较新的本地最大时间遮住缺口；历史查看本身仍不得推进覆盖游标。

### `poll_cursor`

位置：`state.json` 的 `poll_cursors` 字段。

结构：

```json
{
  "timestamp_unix_milli": 1782302400000,
  "message_id": "xxx"
}
```

语义：指定 subscription 已经成功进入 `PollOnce` 处理链路的最新消息。

用途：

- 记录指定订阅已经进入处理链路的位置，供诊断和兼容降级使用
- 避免固定大窗口反复扫描
- 与 `sync_cursor` 解耦，防止“已缓存但未触发”的消息被跳过

主轮询的 DWS 时间窗口现在由 `profile_ingest_cursor` 决定；`poll_cursor` 不再导致每个
订阅各发一次 DWS 请求。

推进条件：

```text
消息 ID 非空
未 Seen
附件准备完成
MarkSeen 成功
消息被判定为回显并跳过，或 /cc-stand 分流成功，或 EnqueueMessage 成功
```

回显消息也会推进 `poll_cursor`。原因是回显已经通过 `MarkSeen` 进入
PollOnce 的处理链路，只是不应该投递给 agent。

`/cc-stand` 会话内命令也会推进 `poll_cursor`。当已启用订阅中拉取到用户本人发送的
严格前缀 `/cc-stand <prompt>` 时，`PollOnce` 在回显过滤之后、普通
`EnqueueMessage` 之前短路普通触发规则，将去掉前缀后的内容作为当前订阅的 proactive
round 投递给该订阅 proxy。该分流不路由到 `owner_name` 全局助手，不新增发送通道；
prompt 会提示 proxy 这类指令来自当前钉钉会话，完成后默认用当前 item 的 `reply`
回到该钉钉会话；后续是否直接发送仍由当前订阅 proxy 和 `send_policy` 决定。原始钉钉消息已经
`MarkSeen`，并继续由独立的 `sync_cursor` 路径进入本地消息时间线。
命令轮次同时保存 `owner_command` 来源和原消息 ID，供忙时的控制台待发栏识别；
不借用 `console_origin`，不修改原始 IM 命令的独立执行和发送策略。显式调整方向复用
[本人输入队列](console-queue-guidance-design.md) 的原子迁移，普通消息摄取不受影响。

## 为什么四个都要记录

`sync_cursor`、`poll_cursor`、`profile_ingest_cursor` 和 `conversation_scan_cursor` 的故障边界不同。

如果只用 `sync_cursor`：

```text
1. syncMessages 把消息 A 写入本地仓库，并推进 sync_cursor
2. 进程在 PollOnce 触发 A 之前崩溃
3. 下轮 PollOnce 若复用 sync_cursor，A 可能被跳过
```

如果只用 `poll_cursor`：

```text
1. PollOnce 成功触发消息 A
2. syncMessages 失败
3. 本地时间线缺少 A，历史查看和 memory 上下文不完整
```

因此：

```text
sync_cursor 负责本地仓库完整性
poll_cursor 负责 agent 触发可靠性
profile_ingest_cursor 负责 profile 级 DWS 增量读取边界
conversation_scan_cursor 负责单会话权威历史的连续覆盖边界
```

四者可以短暂不一致。尤其不能因为 `list-all` 先看到一条较新消息，就把 `poll_cursor` 或
`sync_cursor` 的较新时间当作中间区间已经完整读取。

## PollOnce 窗口算法

### 默认订阅未配置会话

`PollOnce` 每轮从 `list-unread-conversations` 发现未配置私聊和群聊。私聊只使用能可靠
识别对端身份的入站消息；群聊读取该次未读窗口确认 `{me}` 后创建订阅。每 30 秒一次的
`list-mentions` 是强语义补偿：服务端已经确认消息 @ 当前用户，因此即使卡片正文不包含
`@真名`、或会话已经被用户读掉，也能创建群订阅。每 60 秒一次的 `list-all` 继续作为
低频发现补偿，但它本身不是无缺口证明；已订阅会话仍须由 conversation scan 验证批次边界。

默认订阅具有这些不变量：

- 使用基于 DingTalk source 的确定性 subscription ID，重复发现不会重复创建。
- 同一稳定 `conversation_id` 被多个 profile 镜像发现时只自动创建一个订阅；已有归属优先，
  首次同批发现时 primary 优先，避免一条消息产生两轮 proxy / approval。
- `runtime.default_subscriptions.direct` 默认开启，未配置私聊命中后自动创建订阅。
- `runtime.default_subscriptions.group_mentions` 默认开启，但未配置群聊只有在未读群会话的
  未读消息窗口里匹配 `{me}`（当前实现为 `@真名`），或被 `list-mentions` 明确返回时才自动
  创建订阅；普通未知群消息不会创建订阅。例外是低频 `list-all` 中当前账号本人单独发送的
  `/cc-stand create`、`/cc-stand fork <来源>` 或兼容别名 `/cc-stand 分身 <来源>`：这是显式
  控制命令，不要求开启默认群 @ 订阅；但全局默认订阅与已有订阅均显式停用时仍遵守“停止 DWS
  轮询”的原有语义。
- 未知群快捷命令必须占满整条消息；sender identity 无法验证时失败关闭，只接受群聊，已有订阅
  不重复创建，并跨 profile 按稳定 `conversation_id` 去重。目标 ID 仍由 DingTalk source
  确定性生成，目标名称直接使用群名。
- 快捷命令在配置和 state dir 原子创建成功后，立即作为目标订阅的 self message 持久化、
  `MarkSeen` 并推进 `poll_cursor`，避免新 Proxy 把控制命令当业务消息重放。机器回执和首次
  Proxy“你好”在释放 `PollOnce` single-flight 门后执行，避免首次 Proxy 反向调用 bridge 时死锁。
- `list-mentions` 返回的消息携带服务端已验证的 mention 语义。该语义满足 `{me}` trigger
  keyword，也满足已有群订阅的 `reaction_scope=mentions`，但不绕过 `trigger_scope`、自消息
  识别或用户配置的其他关键词。collector 在默认群 @ 订阅开启，或目标 profile 存在已启用、
  已配置自动表情的 mentions 范围订阅时运行；`runtime.default_subscriptions.group_mentions`
  只控制是否从结果自动创建订阅。因此卡片正文没有字面 `@真名` 时，`create_and_process` 仍能
  唤醒 agent，已有 mentions 范围订阅也能获得权威 @ 证据。
- 如果群已出现在未读会话列表、但读取该次未读窗口时遇到限流或临时 DWS 错误，系统把该次
  窗口的最小定位信息写入 `state.json.pending_default_group_mentions`，按 5 秒起步、最长
  5 分钟的指数退避重试。重试不依赖群继续保持未读，因此用户随后打开会话或 daemon 重启
  都不会永久丢失这次 @。候选保留 24 小时；确认窗口无 @、订阅创建成功、状态非法或过期后
  删除。状态只保存会话 ID、标题、profile、未读数、时间边界和重试计数，不保存消息正文或
  DWS 原始载荷。
- 未读群候选的消息窗口补拉按 profile 每轮最多执行 1 次；超出预算的候选先持久化并至少
  顺延 5 秒，不计为失败。这样冷启动或重启恢复大量未读群时不会在同一轮突发调用群消息
  接口，也不会在 1 秒轮询配置下把不同候选变成每秒一次的连续请求。
- 若某个未读群只是已有订阅在另一 profile 下的镜像，发现阶段直接跳过并清理其待重试状态，
  不再向无该群历史权限的 profile 重复请求消息窗口。
- `{me}` 使用消息所属 `source.profile` 的用户身份展开；不同组织中的姓名可以不同，不回退到
  primary profile 的姓名误判。
- DWS CLI 在 daemon 启动后新增 profile 时，首次采集前惰性读取该 profile 的 self identity；
  身份读取失败独立退避，消息采集继续，但 `{me}`、`others` 等身份触发保持失败关闭。
- 新自动订阅继承对应规则的 `send_policy`，默认 `approval`，不默认扩大自动发送半径。
- `first_match=create_and_process` 时新订阅不写 `trigger_scope`，使用默认 `others`
  触发范围；`first_match=create_passive` 时写入 `trigger_scope=none`，只添加订阅，
  不自动回复。该配置只影响未来自动加入的订阅，不批量修改已有订阅。
- 兼容旧 API / Web 载荷中的 `first_match=create_only`，后端读取后按
  `create_passive` 处理并保存为规范值。
- 自动创建时会初始化订阅 state 目录、`memory/` / `archive/` 目录、`AGENTS.md`
  索引和基础 `style.md` / `profile.md` / `memory.md`，确保后续手动开启触发或
  启动 proxy 时有基础记忆协议。
- 不自动执行 `init-memory`。
- 自动 dream 会跳过 `trigger_scope=none` 的订阅。

旧 `runtime.auto_subscribe_*` 字段只作为兼容输入读取并迁移到 `default_subscriptions`；
保存配置时不再输出旧字段。旧的群未读自动订阅语义迁移后收窄为群 @ 我。

`trigger_scope=none` 的消息仍会经 `sync_cursor` 进入本地消息仓库，供 Web 时间线展示；
但不会创建 inbox round，也不会推进 agent session。

### 已订阅会话轮询

`enabled=false` 表示订阅被用户暂停。暂停订阅在后台 `PollOnce` 中完全跳过：
不主动 poll、不推进 `poll_cursor`、不执行后台 `syncMessages`，也不会产生浏览器通知。
但 Web 控制台主动打开该订阅时间线时，`EnsureSync` 会做一次显式懒同步，让用户仍能查看
最新消息；这次同步只写本地消息仓库，不创建 inbox round，也不唤醒 Agent。

### 控制台手动拉取消息（L1）

对话详情页「初始化记忆」右侧的「拉取消息」调用
`POST /api/subscriptions/:id/messages/sync`，即使启用订阅已有缓存也执行一次当前会话的
增量历史读取，不等后台扫描间隔。暂停订阅和 daemon 停止时仍允许本人显式读取；入口沿用
人工控制鉴权，不赋予 Proxy 或 Execution 新工具。它不调用全账号 `PollOnce`、记忆初始化或
Dream，也不创建 inbox round、表情或外发动作。

读取沿用订阅的 platform/profile/source 和 `syncMessages` 窗口：存在会话 coverage 时优先
使用它，否则使用 `sync_cursor`，两者都没有时读取最近 24 小时。只按消息 ID 去重并原子
持久化消息及单调 `sync_cursor`，成功提交后才广播新增条数；不写 Seen、`poll_cursor` 或
`conversation_scan_cursor`。后台随后仍从原摄取边界处理新缓存消息，不会因手动查看跳过触发。

请求继承 HTTP 取消且最多两分钟，不新增后台任务；读取、取消或落盘失败返回错误，按钮可
重试，不把失败说成「没有新消息」。并发读取允许重复外部查询，Store 事务负责去重和游标
不回退，不占用全局轮询周期门。Web 在拉取期间禁用按钮，成功后刷新发起订阅的时间线。
这只是本地历史缓存更新，保留既有附件和出站回显识别逻辑，不构成摄取完成或外部送达证明。

无 profile cursor 的冷启动窗口：

```text
initial_lookback = max(2 * listen_interval, 1m)
start            = now - initial_lookback
```

已有 profile cursor 的低频 `list-all` 增量窗口：

```text
overlap = clamp(listen_interval, min=2s, max=10s)
start   = profile_ingest_cursor.timestamp - overlap
end     = now
```

单会话分页扫描窗口：

```text
已有 conversation_scan_cursor：start = conversation_scan_cursor - overlap
无 coverage、有 poll_cursor：   start = poll_cursor - overlap（仅升级兼容基线）
两者都没有：                    start = now - initial_lookback
全新自动订阅且精确发现边界更早： start = discovery_boundary - overlap
end = 本轮请求边界
```

升级兼容基线刻意不做 24 小时或更长历史回查：旧状态没有 coverage 时，第一次扫描把已有
`poll_cursor` 作为已知起点并持久化；没有 `poll_cursor` 才沿用当前 1 分钟冷启动窗口。本次修复
只保证升级后的未来消息，不自动重放升级前已漏消息，也不修改正在运行的数据目录。

设计考量：

- 窗口跟随 `listen_interval`，不再有固定 10 分钟下限。
- `overlap` 有上限，避免低频轮询时每轮回看过大。
- `overlap` 有下限，避免亚秒/极短轮询间隔踩到 DWS 秒级时间精度。
- 冷启动仍保留 1 分钟兜底，避免首次启动刚错过一轮消息。
- 精确发现边界只为全新、无旧游标的自动订阅扩展首次起点，不构成升级历史回查。

## `(timestamp, message_id)` 的作用

`poll_cursor` 记录 `(timestamp, message_id)`，而不是只记录时间戳。

原因：

- 多条消息可能有相同时间戳。
- DWS 查询参数目前按时间起点过滤，不能表达 `id > last_id`。
- 本地仍需要 message ID 作为边界信息，便于后续实现更严格的复合 cursor
  或调试同时间戳消息。

当前第一版行为：

```text
DWS 仍按 start time 拉取
返回消息按 (timestamp, message_id) 稳定排序
Seen/MarkSeen 用 message ID 去重
poll_cursor 记录本轮最后成功处理的 (timestamp, message_id)
```

也就是说，`message_id` 当前主要用于状态记录、排序边界和未来扩展；
不替代 `Seen` 去重。

## 失败处理

### DWS 拉取失败

未读发现、@我搜索、全量补偿和单会话补拉分别使用独立 key。失败采集器按 5 秒、10 秒、
20 秒、40 秒、最长 60 秒退避；同一 profile 的其他采集器和其他 profile 继续工作。
只有 `list-all` 查询、会话补齐和摄取全部成功后推进 `profile_ingest_cursor`；mentions 的 last-run
同样在补齐后推进。未读或 @我路径失败不会回退已有 cursor，但也不能提交新的 checkpoint。

跨组织数据授权缺失单独分类：命中 `CrossOrgPermissionDenied` 时不走上面的 5～60 秒采集器退避，
而是把该订阅按 10 分钟窗口隔离，并在 `subscription_ingest_issues` 里记一条 `cross_org_unauthorized`
（含 profile、脱敏提示、首次/最近时间、失败次数、`next_attempt_at`）。`failures` 与 `first_seen_at`
只描述当前这一段阻塞，行被解除后重新计数，避免控制台把中间恢复过的会话显示成连续阻塞。控制台据此
在会话页与订阅列表展示【外部组织】标记，并在未解决时提供一键授权
（`POST /api/dws/cross-org-authorization`，可选 24h / 7d / 永久）。

授权成功后只解除**该账号**的隔离：匹配接受精确 selector、corpId 和空标签三种写法，空标签仅代表
primary 账号——把空标签当成「全部账号」会把其他账号的订阅一并报成已恢复，而它们下一轮探测仍会失败。
回补由后台一次轮询完成而不是在授权 HTTP 请求内同步等待。`PollOnce` 的调度入口合并重叠请求，
等待周期门可被 context 取消；执行中的请求最多合并一个后续周期，取消最后一个等待者会移除该周期。
详见 [消息摄取进展与并发隔离](./poll-progress-isolation-design.md)。`external_org` 标记保留，因为组织归属不随授权变化。日志只记录
分类后的条件，不落 DWS 原始 payload 与 trace id。

没有 profile 标记的旧版群订阅（`legacyGroupAwaitingProfileRebind`：dingtalkdws + group + 空 profile）
另作处理：这类跨组织拒绝的根因通常是 profile 路由错误，`reconcileConversationScan` 会先用
`rebindLegacyGroupProfileAfterPermissionError` 修归属，授权按钮对它无效。分类器对这种订阅**承认**
该错误（让共享补偿扫描像跨组织隔离一样只跳过这一个订阅、共享游标照常推进，不会重演 27 小时冻结），
但**不写**隔离行、不打【外部组织】标记、不进 10 分钟窗口。为避免一个永久不可 rebind 的外部组织群
每个补偿周期都重跑一遍 `ActiveProfileTags` + 每账号一次 `Poll`，分类器会在共享的
`subscriptionConversationCollectorKey` 上记一个退避：未读与周期兜底路径在尝试前本就查这个键，
补偿批次对 legacy group 也加了同一道门，因此 rebind 探测被限流成每个退避窗口一次（上限 1min），
而不是每轮一次。它的覆盖游标保持不动，退避到期后再试一次 rebind。rebind 失败时的错误被包成
`errConversationScanFetch`（可重试），因此周期兜底等路径也不会因为一个非 sentinel 错误硬中断整轮。
分类器还会顺手 `resolveCrossOrgIngestQuarantine`：若一条订阅先带 profile 被隔离、之后 profile 被清空，
这条「授权问题」的旧行会被收掉，控制台不再挂着一个帮不上忙的授权按钮。

`list-all` 的 20 页限制属于容量信号，不按普通失败原窗重试。bridge 先把历史积压限制为
最多 6 小时的时间片；若仍超过页数预算，再在不改变起点的前提下逐次减半 `end`，直到选出
能完整拉完的最早时间片；该时间片完成持久化和触发处理后才推进
`profile_ingest_cursor`。如果缩到 2 秒仍超过 20 页，则保持 cursor 不动并进入普通失败退避，
避免在无法证明完整性的高密度时间点跳数据。分段成功但仍落后于 `now` 时不等待 1 分钟的
常规 reconcile 间隔，而是在下一 poll cycle 继续排空积压；未读和 @我实时链路仍独立运行。

DWS 的未读摘要和单会话消息列表可能短暂不一致。如果未读摘要指向一条晚于
`conversation_scan_cursor` 的消息，但 history page 暂时没有该摘要的最新消息 ID，系统不记录
该未读指纹，也不推进 coverage，而是沿用单会话的 5 秒起步指数退避继续补拉；消息出现并成功进入处理链路后再清除
退避。这样不会把服务端一致性延迟误判成“本轮没有新消息”。

未配置群的 @ 发现有独立故障边界：只有实际出现在未读会话列表中的群才会创建补偿候选。
读取候选的未读窗口失败时持久化并退避重试，不会扩大为扫描全部历史群或历史已读 @；一个
候选失败也不阻断其他未读私聊、群候选和已有订阅的轮询。每个 profile 每轮只消费一个需要
额外读取消息窗口的群候选，积压按轮次逐步排空。

### 附件准备失败

当前附件准备函数内部消化错误，不阻断消息进入处理链路。
只要后续 `MarkSeen` 成功，就可能推进 `poll_cursor`。

### 附件下载预算（media budget）

附件（图片）下载会 shell out 到 `dws download-media`。图片密集的会话每轮可能
产生几十个下载子进程，串行执行、且共享同一个 2 分钟 poll 超时。历史上这会：

1. 打满 dws / 钉钉网关，连带让同轮的 `Poll`/`History` 调用 `http2 timeout` 或被
   poll 超时 `signal: killed`；
2. 在 `AppendMessages`/`SetSyncCursor` 之前耗尽预算，导致 `sync_cursor` 不前进，
   下一轮再次拉取同一个 24h 窗口并重新下载全部图片——形成死循环；
3. 饿死循环中靠后的订阅（例如本应轮询的自订阅）。

因此 `PollOnce` 为整轮（跨所有订阅）维护一个共享的下载预算：

```text
maxMediaDownloadsPerCycle   每轮最多下载的图片数（默认 6）
mediaDownloadPerFileTimeout 每个文件的独立超时（默认 12s）
```

不变量：

- 预算用尽后，剩余图片**跳过下载**，标记为未下载（`图片未下载`），消息文本照常
  进入处理链路，cursor 照常推进。prompt 已能优雅降级，不需要图片也能处理。
- 每个下载使用**从 `context.Background()` 派生的独立超时**，与 poll 超时解耦：
  单个慢文件既不会被 poll 截止时间 `kill`，也不会吃掉其它订阅的预算。
- 按需历史视图（控制台翻页/回填）不受预算限制（`downloadOpts{}` 零值=无限），
  因为它不在轮询关键路径上。

相关代码：`bridge.downloadOpts`、`Engine.prepareMessageAttachmentsOpts`、
`Engine.prepareMessagesAttachmentsOpts`、`Engine.PollOnce`、`Engine.syncMessages`。

### 实时页提交失败

`Store.commitLivePage` 在同一事务写原文、Seen、可信提及证据、受理回执、待交付事件和相关游标。
任何一步失败均回滚，不发布内存游标。补拉命中原文不能跳过第一次普通实时受理。
临时监听接管时先持久化原文和引用，引用失败时仍从旧位置重读。
详见[消息归档与实时受理](message-archive-design.md)。

### 提交后 Agent 失败

`poll_cursor` 仍然可以推进。因为 `PollOnce` 的职责是“进入处理队列”，
不是保证 agent 最终回复成功。agent 失败由 inbox item 状态、重跑和人工处理承接。
自动确认表情同样只在这里登记 in-flight owner，DWS `AddEmoji` 由对应 subscription worker
异步完成；它不会阻塞其他订阅的摄取或 cursor 推进，但对应消息必须等表情尝试结束后才能启动
Agent round。
daemon 停止时会取消并 join 尚未完成的 AddEmoji；消息仍留在 worker pending，但不会在 stop 后
启动 round。下一次 daemon start 会恢复这些 pending worker。

### 进程在批次中途崩溃

`conversation_scan_cursor` 在每个完整页摄取后写入。进程在页内崩溃时该页不推进，下轮从上一页
coverage 减 overlap 重拉；进程在若干页后崩溃时从最后完成页续拉。已 `MarkSeen` 的消息会被跳过，
未 `MarkSeen` 的消息会重新进入处理。`poll_cursor` 仍只记录实际进入处理链路的最新消息。

## 与回显过滤的关系

回显过滤解决的是 cc-stand 自己发送的消息被 DWS 再次拉回后，不应重新触发
proxy 的问题。详见 [bug-outbound-echo-reprocess.md](./bug-outbound-echo-reprocess.md)。

cursor 改造后：

- 变化会话和周期兜底的直接补拉窗口由 `conversation_scan_cursor` 决定；`poll_cursor` 只记录处理，
  `profile_ingest_cursor` 只记录 profile 发现器 checkpoint。
- 回显候选仍按最近已发送 item 计算，目前窗口为 10 分钟；候选会按发送规则重建
  `@发送对象` 和声明后缀，空白归一化后只做完整内容精确匹配。
- 这两个窗口语义不同，不再强行共用。

## 状态兼容

旧状态没有 `conversation_scan_cursors` 字段。加载时会初始化为空 map；第一次扫描若存在
`poll_cursor`，就以其时间作为兼容基线，否则使用当前 1 分钟冷启动窗口。不会自动执行 24 小时
回查。仅全新自动订阅可由明确发现边界扩展首次扫描起点；手工订阅和已有 `poll_cursor` 的存量订阅不走
该例外。新增类别只是 SQLite KV，不提升 SQL schema 版本，旧程序会忽略它。

旧 `state.json` 没有 `profile_ingest_cursors` 字段。加载时会初始化为空 map；升级后的
第一个 profile 周期使用 1 分钟冷启动窗口，已有 subscription Seen 集合负责去重，成功后
写入新的 profile cursor。旧 `poll_cursors` 继续保留，不需要迁移。

订阅 ID 迁移时，`poll_cursors` 和 `conversation_scan_cursors` 会随 `cursors`、session 和 inbox
一起迁移。自动修复 profile 的旧群保留原 ID，不进入该迁移，因此四类 cursor 和既有状态都继续
使用原 key。

## 相关代码

- `bridge.Engine.PollOnce`
- `bridge.pollCycle` / `bridge.Engine.commitConfigIncrement`（`bridge/poll_cycle.go`）
- `bridge.Engine.dispatchAuthorized`
- `bridge.pollStartTime`
- `bridge.PollCursor`
- `bridge.Store.PollCursor`
- `bridge.Store.SetPollCursor`
- `bridge.Store.ConversationScanCursor`
- `bridge.Store.SetConversationScanCursor`
- `bridge.Engine.reconcileConversationScan`
- `bridge.Engine.ingestProfileConversations`
- `bridge.Engine.ingestUnreadConversations`
- `bridge.Engine.noteCrossOrgIngestQuarantine` / `bridge.Engine.crossOrgIngestQuarantined`
- `bridge.Engine.ClearCrossOrgIngestQuarantine`
- `bridge.Engine.SchedulePostGrantReplay`
- `bridge.Store.NoteSubscriptionIngestIssue` / `bridge.Store.ResolveSubscriptionIngestIssue`
- `platform/dingtalkdws.Adapter.GrantCrossOrgDataAuth`
- `platform/dingtalkdws.Adapter.ListAllProfile`
- `platform/dingtalkdws.Adapter.ListMentionsProfile`
- `platform/dingtalkdws.Adapter.UnreadConversationsProfile`
- `bridge/poll_cursor_test.go`
- `bridge/cross_org_quarantine_test.go` / `bridge/cross_org_authorization_api_test.go`

## 后续可选改进

1. 将 `poll_cursor` 的复合边界用于本地过滤：
   对 `timestamp == cursor.timestamp` 的消息，只处理 `message_id > cursor.message_id`
   且未 Seen 的消息。
2. 将 `overlap` 暴露为配置项，但默认仍跟随 `listen_interval`。
3. 在健康 API 或诊断信息里暴露每个 subscription 的 `poll_cursor` 和
   `sync_cursor`，便于排查 DWS 拉取与 agent 触发是否脱节。
4. 如果 DWS 后续支持稳定的 server-side cursor 或 sequence number，优先迁移到
   服务端 cursor，timestamp cursor 只作为兼容路径。

## 轮询调度与维护隔离（2026-09-16）

所有周期入口经 `pollScheduler` 合并：同一时刻一个执行周期、最多一个待执行周期；执行者同步运行，
没有为排队请求新建后台 goroutine。其余等待者共享结果，执行者取消会使共享周期失败。
群订阅 bootstrap 在调度门和周期门都释放后执行，避免 Proxy 反向请求 PollOnce 造成自锁；
bootstrap 继承原请求 context，不再获得独立的 30 分钟后台生命周期。

空闲 session 回收属于 daemon 的独立 worker。每分钟扫描，跳过活跃/正在重置的 runtime，
跨 daemon generation 共享一个执行门；旧 worker 退出前新 worker 不会开始 Close。
拉取结束、拉取成功和当前阶段分别观察，不以一次失败返回或无来源空转刷新成功时间。

## 按需 history 覆盖证明

Agent 的 `history` 不从 poll/sync/conversation_scan_cursor 推断完整历史；它维护独立的
只读历史扫描区间，缺口进行有界补拉，只追加消息、不进入摄取派发和 Seen/处理游标。
后台 cursor 仍只承担上述原有职责。设计见 [历史覆盖与补拉](history-coverage-design.md)。
