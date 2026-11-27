# [AUDIT-REPORT] State.Inbox 访问模式审计

> 归档说明：本文档为 P51 只读审计的完整报告原样落盘（2026-08-20）。
> 审计基线：工作树 `release/v2.3.5`（HEAD `364f3961`）。该基线中不存在 eviction
> 代码（`grep evict` 无命中）；`fix/oom-inbox-eviction` 当时仅存在于独立分支。
> 后续实施（fix/inbox-minimal-residency）已将 eviction 分支合入作为保底安全网。

**审计基线**：当前工作树 `release/v2.3.5`（HEAD `364f3961`，非 main，结论按此树为准）。本树中**不存在** eviction 代码（`grep evict` 无命中）；`fix/oom-inbox-eviction` 仅存在于本地 worktree `.worktrees/oom-inbox-eviction`。只读完成，未改任何代码。

**数据模型前提**：round = `InboxItem`（bridge/types.go:81），全量存于 `State.Inbox` map（types.go:302）。SQLite `inbox` 表只有 `(id, data JSON)` 两列、**无二级索引**（store_sqlite.go:71），且启动时 `SELECT id, data FROM inbox` **全量加载进内存**（store_sqlite.go:335-353）。`Store.msgIndex` 是从全量 inbox 派生的内存索引、**不持久化**（store.go:36-42）。

---

## 1. 读者清单表

### A. 全量扫描读者（ListInbox / 直接遍历 state.Inbox）

| # | 调用点 | 读者 | 理论触碰的 round 类别 | 分类 |
|---|--------|------|----------------------|------|
| A1 | engine.go:357 | `RecoverStaleRounds` 主循环 | 非终态（processing/queued）+ MissionLink 带发送中 plan 的条目 | 非终态 |
| A2 | engine.go:495 | `RecoverStaleRounds` 反应清理循环 | 已 sent/ignored 且带未清理 TriggerReactions | 全量（按 reaction 未清理标记） |
| A3 | engine.go:511 | `recoverInterruptedRecalls` | ActionAttempts 含 recalling 的任意条目 | 全量（按 attempt 状态） |
| A4 | server.go:543 | 启动期从 Events 恢复 execution session ID | 全量（仅当 kv 无 session 时的兜底） | 全量（可废除） |
| A5 | inbox_recovery.go:45 | `BlockedInboxItems`（阻塞视图 API） | 非终态 + attempts unknown/sending/uncertain | 非终态 |
| A6 | engine.go:6784 | `DismissAllContext` | draft/failed 且无 MissionLink | 非终态子集 |
| A7 | execution_progress.go:318 | `waitingExecutionProgressRelatedIDs` | ExecutionProgressStates.WaitingInput 且匹配 sessionID | 全量（实际命中集=活跃 exec，极小） |
| A8 | action_plan_todo.go:257 | todo intent 去重 | **全历史**所有带 ActionPlan 的条目（跨订阅，按 TodoIntentKey） | 全量 |
| A9 | action_plan_engine.go:787 | `validateSupersedingPlan` | **全历史**按 PlanID 查被取代 plan | 全量 |
| A10 | mission_engine.go:1399 | `recoverMissionLinkedRounds` | MissionLink != nil 的全部条目 | 全量（按 mission 标记） |
| A11 | mission_engine.go:1440 | `resumeMissionRecoveredActionPlans` | 按 missionID 过滤的 Mission 子轮 | 全量（按 mission_id） |
| A12 | server.go:2661 | `handleMessages` pending 投影 | 指定订阅非 sent/ignored | 每订阅非终态 |
| A13 | store.go:1636 | `LastActiveAtBySubscription` | 全量聚合 UpdatedAt/SentAt/消息时间 | 全量（可摘要化） |
| A14 | store.go:1668 | `HasDirectSendSince`（本人直发守卫） | 全量 Direct=true 且 SentAt≥since | 全量（可摘要化） |
| A15 | store.go:1260 | `ChildCountOf` | 全量按 ParentID | **本分支无生产调用方（死代码）** |
| A16 | mission_store.go:704 | `EnsureMissionChild` 幂等扫描 | 全量按 MissionLink 值相等 | 全量（需唯一索引） |
| A17 | store.go:1355/1569 | `MigrateSubscriptionID`/`AdoptOrphanItems` | 全量（一次性迁移） | 全量（低频，可接受） |
| A18 | store.go:1682 → server.go:3914 | `Snapshot()` 仅为取 Sessions | cloneState 会 JSON 克隆**整个 inbox** | 全量（应改直读 kv） |
| A19 | store.go:777 | `rebuildMsgIndexLocked` | 加载/迁移时全量重建 msgIndex | 全量（派生索引） |

### B. 每订阅扫描读者（ListInboxForSubscription）

| # | 调用点 | 读者 | 理论触碰类别 | 分类 |
|---|--------|------|--------------|------|
| B1 | engine.go:5673 | `waitingContinuedTurnForSubscription`（flush 路由热路径，worker.go:431） | 每订阅最新 processing+continuedReplyPlan+未中断 | 每订阅非终态最新 |
| B2 | engine.go:6410 | `latestOpenItemForSubscription`（engine.go:6228 execute 目标解析） | 每订阅最新非终态 | 每订阅非终态最新 |
| B3 | engine.go:9195 | `outboundEchoes`（回显过滤+本人回复守卫，10 分钟窗） | 时间窗内已发送条目 + ActionPlan attempts | 时间窗口 |
| B4 | engine.go:7099 | `recentOutbound`（proxy prompt "我说过什么"，engine.go:4443、worker.go:1050） | 每订阅最近 N 条已发送回复 | 时间窗口/TopN |
| B5 | action_plan_recall.go:83 | `bindOutboundMessage`（每次 poll 回显绑定，热路径） | 窗口内 sending/sent 且 hash+会话匹配的 attempts | 时间窗口 |
| B6 | action_plan_recall.go:295 | `RecallableActions`（控制台 UI） | 已发送 reply attempts | 全量（UI 查询） |
| B7 | action_plan_delivery.go:76 | `reconcileUnconfirmedDeliveries`（每 poll 周期） | 有超时未确认 attempts 的条目 | 实际为小活跃集 |
| B8 | engine.go:8779 | `FormatHistory` 撤回标记集 | RecallStatus=recalled 的 attempts | 全量（按撤回标记） |
| B9 | server.go:2345 | `subscriptionLastActiveAt` | 每订阅聚合时间 | 可摘要化 |
| B10 | server.go:2378 | `handleInbox`（Web 控制台列表，**返回全字段 payload**） | 全量或每订阅全量 | 全量（需投影/分页） |

### C. 派生内存索引（非 round 对象但依赖全量常驻）

| # | 调用点 | 说明 |
|---|--------|------|
| C1 | store.go:714 `MessageInInbox`，被 worker.go:141（入队守卫）与 engine.go:3453（PollOnce 去重）调用 | msgIndex 由全量 inbox 的消息 ID 派生，O(1) 查询，**不持久化** |

### D. 点查读者（Item/ItemSnapshot/MutateItem 按 ID）

约 40+ 处生产调用（worker.go:499/542/579/896-952/998-1161、engine.go:1294/6420/7082、execution_progress.go:75/144/208/261、mission_store.go:193/197/346、server.go handleInboxByID 全家族等）。全部以**活跃 round ID 或 API 传入 ID**为键 —— 正是"活跃 turn 常驻"策略天然覆盖的集合，未命中时按需 rehydrate 即可。

---

## 2. 三个重点问题

### ① 消息去重与本人回复守卫是否还读内存 round？——**部分石锤：出站侧已迁 ActionAttempt，入站侧没有**

- **出站去重证据已持久化**：`currentRoundReplyEchoEvidence`（engine.go:9372-9398）只读本 round 的 `ActionAttempts[].RemoteMessageID / OutboundContentHash`（随 round 持久化到 SQLite），注释明确 "ActionAttempt is the durable delivery record and survives daemon restart"。`bindOutboundMessage`（action_plan_recall.go:83-100）也按 attempt 的 hash 匹配。#688223 的迁移在**出站方向成立**。
- **但入站消息去重仍依赖全量内存**：PollOnce 去重 = `Seen`（持久化 cursors 表，每订阅上限 1000 条，store.go:646）`&&` `MessageInInbox`（engine.go:3453；worker.go:141 二次校验）。后者是纯内存 msgIndex，覆盖**全部历史 round 的消息 ID**。驱逐历史 round 而不同步持久化 msgIndex，会让已入过箱的旧消息重新 dispatch。
- **本人回复守卫仍扫内存**：`ownerRepliedSinceTrigger(Local)`（engine.go:9630/9672）调用 `outboundEchoes`（全扫每订阅 inbox 取 10 分钟窗回显指纹，engine.go:9195）和 `HasDirectSendSince`（全量扫 Direct 条目，store.go:1668）。只有 round 内证据那一段走了持久化 ActionAttempt。

### ② 新消息路由/接续判断能否只靠轻量摘要？——**可以**

路由链：`flush`（worker.go:394）→ 运行中检查用 `w.activeProxy/w.running`（纯运行时态，不碰 inbox）→ `waitingContinuedTurnForSubscription`（engine.go:5671-5682）。该判断只需：`status==processing`、`continuedReplyPlan`（action_plan_engine.go:394，可压成一个 bool）、`!UserInterrupted`、`UpdatedAt` 取最新 —— 即 **round ID + 状态 + 时间戳 + 2 个 flag** 的摘要即可回答。命中后才 `adoptPendingForPlanLocked` 需要完整 round（worker.go:432），此时按需 rehydrate 一次即可，命中率低。`latestOpenItemForSubscription`（engine.go:6409-6417）同理只需"每订阅最新非终态 ID"。

### ③ 非终态枚举与操作能否完全走 SQLite 索引+按需 rehydrate？——**可以，但需要先补 schema**

- 所有枚举器都是**谓词过滤**而非内容读取：状态∈{queued,processing,draft,failed}（A1/A5/A6/A12）、attempts 状态∈{recalling,unknown,sending,uncertain}（A3/A5/B7）、MissionLink/mission_id（A10/A11）、WaitingInput（A7）。均可由索引列回答。
- 所有操作（重试/批准/continue/忽略/撤回）都经 `handleInboxByID` → `ItemSnapshot`/`MutateItem` **按 ID** 进行（如 inbox_recovery.go:154-177、engine.go:6784-6808），天然支持"先查索引、再 rehydrate 单条"。
- **阻碍**：当前 `inbox` 表无二级索引（store_sqlite.go:71），且启动全量载入（store_sqlite.go:335-353）；`MutateItem`（store.go:1187-1208）假定条目在内存中（缺失返回 `os.ErrNotExist`），rehydrate-on-write 需要保持 revision CAS 与单写者不变量。

---

## 3. 每类可削减性结论

| 类别 | 结论 | 理由 |
|------|------|------|
| 活跃 turn 的 round（非终态 + attempts 未决 + WaitingInput） | **必须常驻** | 路由热路径（B1/B2）、turn 内 CAS 变更、执行事件追加（engine.go:6420）要求低延迟；数量天然有界 |
| 每订阅轻量摘要索引（ID+状态+UpdatedAt+continued/interrupted flag） | **必须常驻（新建）** | ②中路由判断、A12 pending 投影、B9 活跃时间都只需它 |
| 非终态枚举（启动恢复/阻塞视图/批量操作） | **可削减 → SQLite 索引查询** | 纯谓词过滤；启动一次性场景可容忍 rehydrate |
| 时间窗口读者（B3/B4/B5） | **可削减 → 持久化结构** | 出站回显环（10 分钟窗）+ attempts 按 hash/状态索引；内容不需要全量 round |
| 全历史语义查询（A8 todo intent、A9 plan_id、A16 MissionLink 幂等、B8 撤回集） | **需改造 → 专用持久索引** | 语义上必须查全历史，靠常驻内存不可持续 |
| 聚合类（A13/A14/B9） | **可削减 → 每订阅增量维护的摘要字段** | last_active_at、last_direct_send_at 单值即可 |
| A4（Events 恢复 session）、A15（ChildCountOf）、A18（Snapshot 取 Sessions） | **可削减/废除** | 兜底逻辑、死代码、应直读 kv |
| handleInbox（B10） | **需改造** | 前端契约：需分页 + 摘要投影，详情按 ID 拉取 |
| C1 msgIndex | **需改造为持久索引** | 见风险 R1，是驱逐策略的硬前提 |

## 4. 最小常驻策略建议

1. **常驻集** = 非终态 round 全对象 + 每订阅摘要索引 +（可选）未决 attempts 所属 round。其余 round 只在 SQLite。
2. **SQLite 侧新增**：inbox 表加索引列（subscription_id、status、created_at、updated_at、mission_id、has_plan、continued、user_interrupted）或独立 `inbox_summary` 表；`round_message_ids`（替代 msgIndex）；attempts 索引（content_hash、delivery_status、sent_at）；`todo_intent_keys`、`plan_id→item_id`、`mission_link` 唯一索引；每订阅摘要（last_active_at、last_direct_send_at、recent outbound echo ring、recalled message IDs）。
3. **启动路径改造**：loadLocked 只加载摘要+非终态行（替换 store_sqlite.go:335-353 的全量加载）；`MutateItem`/`Item` 增加 miss 时按需 rehydrate（保持 revision CAS）。
4. **API 改造**：handleInbox 分页+投影；`Snapshot()` 取 Sessions 改直读 kv（顺带消除一个 OOM 放大器）。

## 5. 风险清单

- **R1（最高）**：驱逐历史 round 而 msgIndex 未持久化 → `MessageInInbox` 漏判，seen 列表又只有 1000 条上限，旧消息会被重新 dispatch/触发（engine.go:3453、worker.go:141）。
- **R2**：`outboundEchoes`/`HasDirectSendSince` 是本人回复守卫的输入（engine.go:9644/9702/9735）；窗口数据源收窄不当会导致"用户已手动回复但 AI 仍发送"的用户可见事故。
- **R3**：`bindOutboundMessage` 依赖窗口内 attempts hash 匹配（action_plan_recall.go:83）；匹配失败静默返回，撤回/对账能力退化且无告警。
- **R4**：todo intent 去重（action_plan_todo.go:257）与 supersedes 校验（action_plan_engine.go:787）是全历史查询，无持久索引会重复建待办或接受非法取代。
- **R5**：`EnsureMissionChild` 靠全量 MissionLink 扫描做幂等（mission_store.go:704），驱逐后可能产生重复 Mission 子轮。
- **R6**：启动全量加载不改，仅运行时驱逐无法降低启动峰值 RSS。
- **R7**：rehydrate-on-write 必须与单写者/revision CAS 不变量对齐（docs/architecture-heavy-daemon.md、docs/response-plan-design.md 范畴），否则出现丢更新。
- **R8**：A2 反应清理扫描 sent/ignored 历史条目，需要"reaction 未清理"持久标记，否则重启后漏清理表情。
- **R9**：本审计基于 release/v2.3.5；与 main 及 fix/oom-inbox-eviction 分支可能存在差异，落地前需对齐。

---

审计完成：共枚举 19 处全量扫描、10 处每订阅扫描、1 个派生索引、40+ 处点查；三问结论为"出站已迁/入站未迁、路由可纯摘要、枚举可全走 SQLite 但需先补索引与懒加载"。
