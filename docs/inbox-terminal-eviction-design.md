# 终态 Inbox 内存逐出设计（issue #688576）

## 背景

`bridge.Store` 的内存态 `State.Inbox`（`map[string]*InboxItem`）曾经永久持有全部 inbox
轮次：`sqliteBackend.loadState` 在启动时解码所有 inbox 行，运行时没有任何路径删除条目
（仅有的 `delete(state.Inbox, ...)` 是持久化失败回滚，`deleteInboxItem` 是死代码）。
每个条目携带消息正文、完整 Events 流水、ActionAttempts 与 ActionPlanHistory，
高订阅量实例（如 SVIP 120 订阅）RSS 随运行时长无界增长直至 OOM，而磁盘 inbox 只有
几十 MB——是内存泄漏式累积，不是数据体积。

## 机制

终态（`sent` / `ignored` / `superseded`，见 `isTerminalStatus`）且最后活动时间
（`CreatedAt` / `UpdatedAt` / `SentAt` / `ReactionSentAt` 的最大值）早于
`now - runtime.inbox_terminal_retention`（默认 168h）的条目，从内存 `State.Inbox`
与派生 `msgIndex` 中移除。**SQLite 行不动**，仍是持久归档。

触发点：

- 启动：`newServer` 在 `RecoverStaleRounds` 之后跑一次（恢复路径先看到完整近期集合）。
- daemon 循环：每个 poll 周期后检查，节流为每 `inboxEvictionInterval`（1 小时）一次。
- `cc-stand daemon` 复用 server daemon 循环；`poll-once` 等短命进程不逐出。

配置：`runtime.inbox_terminal_retention`，零值回填默认 168h，负值关闭逐出。
正值有下限：必须 ≥ `dingconfig.EchoGuardWindow`（= 10m，回显守卫窗口；bridge 侧的消费者是
`outboundEchoEvidenceFor`（旧名 `recentOutboundEchoes` 的内容腿）与同源重复外发闸门的
`duplicateOutboundWindow`，两者都由该常量派生），
低于下限的正值在 `dingconfig.Validate` 中被拒绝——否则逐出可能在出站回显仍被守卫
过滤时就把对应终态 round 从内存移除。0（默认）和负值不受下限约束。

## 不变量

1. **已持久化才可逐**：`EvictTerminalInbox` 先用 `inboxRowsExist` 批量确认候选行存在，
   缺行的条目 fail-closed 留在内存。正常路径下内存条目必然已持久化（所有 mutation 在
   `Store.mu` 下先落盘后改内存，失败即回滚），该校验是兜底防线。
2. **只逐终态**：`queued` / `processing` / `draft` / `failed` / `pending_reply` 永不逐出，
   无论账龄。
3. **full-state 保存不删归档行**：`writeFullStateTx` 不再 `DELETE FROM inbox`，只 upsert
   在内存中的行；内存缺席不再等于删除（仓库中不存在合法的 inbox 行删除路径）。
   kv / cursors / mission_records 仍全量驻留内存，保留 DELETE+重写语义。一次性 state.json
   迁移仍在事务内先清空 inbox 表，保持 `verifyMigrationTx` 的精确集合校验。
4. **内存是驻留条目的权威**：合并读取时先读磁盘再用内存副本覆盖同 ID 行。
5. **Proxy provider 身份不随逐出丢失**：Store 持有从全量 SQLite Inbox 启动流中提取的去重
   `EventRecord.role=proxy + session_id` 投影，成功提交新事件后单调追加。逐出只删除完整 InboxItem，
   不删除这个紧凑身份集合，保证历史 Proxy 不会被 External Execution catalog 重新发现和接管。

## 状态归属与读路径

| 路径 | 逐出后行为 |
| --- | --- |
| `Item` / `ItemSnapshot` | 内存缺失时从 SQLite 回读（不落回内存） |
| `MutateItem*` 四个变更入口 | 先 `rehydrateItemLocked` 把归档行复水进内存再变更；仍是终态且超龄时下次逐出周期再次逐出 |
| `ListInbox` / `ListInboxForSubscription` | 只返回驻留集合（引擎热路径用） |
| `ListInboxIncludingArchived` / `...ForSubscription...` | 内存 + 归档合并，按 `CreatedAt` 倒序；`/api/inbox` 用这个，控制台历史不缺失 |
| `MessageInInbox` / `msgIndex` | 逐出即解除索引；回读不复位索引 |
| `Snapshot` / `cloneState` 系 | 只覆盖驻留集合 |

## 引擎侧扫描为什么安全

引擎对 `ListInbox` 的扫描只关心活跃集合：恢复（processing/queued）、召回与投递守卫
（分钟级窗口）、reaction 清理（上一进程生命周期的终态，必然 < 7 天）、todo 复用与
plan supersede 校验（命中 7 天前终态时按 unknown 处理是正确语义）。逐出条目不可能
再参与任何在途流程。

## 失败模式

- **回读失败**（磁盘错误）：`Item` 返回 nil 并告警；合并列表降级为仅驻留集合并告警。
  不伪装成功。
- **store 已关闭**：逐出与回读返回 `ErrStoreClosed`，与其他持久化路径一致。
- **订阅 ID 迁移 / 孤儿认领**：只改驻留条目；首次启用逐出的升级启动时迁移先于逐出
  执行（全量在内存），后续启动迁移已是幂等 no-op。极端情况下归档行可能保留旧
  subscription_id：按 ID 仍可回读，控制台列表按活跃订阅过滤，不影响正确性。
- **消息去重**：`msgIndex` 失去超龄终态条目的消息 ID；这些消息远超轮询滑动窗口，
  且每订阅 1000 条的 seen cursor 是主去重，风险可忽略。

## 取舍

- 逐出阈值按账龄而非内存水位：实现简单、行为可预测；水位式 LRU 留作后续。
- 合并列表是请求级临时归档解码，GC 可回收。2026-09-16 起归档读取使用独立只读连接，
  扫描、解码、排序移出 Store 锁；订阅在 SQL 中先过滤，驻留状态后合并并覆盖旧快照。
  全局列表仍读取完整历史，进一步分页需要 API 与前端共同迁移，不能静默截断历史。
  参见 [流式背压设计](agent-stream-backpressure-design.md)。
- 启动时 `loadState` 仍全量解码一次（瞬时峰值同现状），随后启动逐出立即释放；
  消除峰值需要 load 期过滤，留作后续优化。
