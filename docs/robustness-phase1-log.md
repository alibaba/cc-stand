# 鲁棒性修复批次 + 重 Daemon 阶段 1 收敛记录

> 时间：2026-06-11 ~ 06-12。分支 `fix/proxy-no-action-fallback`。
> 配套设计：[architecture-heavy-daemon.md](./architecture-heavy-daemon.md)、
> [bug-execute-no-action.md](./bug-execute-no-action.md)。

本批次定位是**鲁棒性**而非设计变更——核心设计理念（proxy 始终挡在前面、
事件驱动、单写者）是完整的，问题都出在各环节缺乏容错。

## 一、已修复的 bug（按提交序）

| 提交 | 问题 | 修复 |
|------|------|------|
| 497d3b7 | proxy 完成工作后 engine 误报「未执行任何操作」 | 四层兜底（见下「无操作判定」） |
| a6f1e36 | 缺回归测试 | 7 场景 no-action harness |
| 679a770 | subscription ID 随机，删除重建即漂移、历史 items 成孤儿 | ID 改为 `sub_`+SHA256(source) 确定性派生 |
| ee3442c | 迁移逻辑空 configPath 时静默覆写生产配置 | configPath 为空跳过；后续 Save("") 直接报错 |
| 363424e | 配置被覆盖后重建订阅，旧 items 认领不回来 | AdoptOrphanItems：按 item.Source 派生 ID 认领 |
| 6c42c5f | Agent 发送内容被钉钉回显成游离气泡；审批期间已有草稿却报失败 | 回显去重（内容+10min 窗）；有草稿轮次重入回落 draft |
| d227c88 | 进程重启后在途轮次永远卡「执行中」 | 启动 RecoverStaleRounds：有产出回落 draft，无产出标记 failed |
| 95c5594 | 中断「神神经经」、Agent 气泡位置混乱 | 中断状态机加固 + 气泡纯时间序（见下） |

### 无操作判定的四层兜底（ProcessRound）

agent 轮次结束后 item 仍为 `Processing` 时，依次判定：

1. `ReplyDraft != ""` → 回落 `Draft`（审批等待期被重跑等场景，不报失败）
2. `ExecutionResult != ""` → 回落 `Draft`，结果提升为草稿
3. `looksLikeNoReply(agentText)`（NO_REPLY/无需回复）→ 标记 `pending_reply`，作为“对你说”保留
4. 都不满足 → 才真正标记 `Failed`

配套：`InternalExecute` 完成后状态从 `Processing` 转 `Draft`；
prompt「每轮恰好一个指令」放宽为「至少一个」+ 说明 execute→reply。

### 中断状态机现状（95c5594 加固后）

- **底层 `interruptTurn(sub, role)`**：置 `interrupted` 标记 → 协议级
  `Interrupt()`（Claude Code Esc）→ `turnCancel()`；runAgentTurn 收到取消后
  关会话、返回 `errTurnInterrupted`，下一轮用持久 session id `--resume` 续上下文。
- **新消息**：不再立即打断，统一进聚合窗，窗口到期 flush 才决定打断并入或开新轮次
  （连发消息最多每窗口打断一次，消灭反复打断重启）。
- **用户引导**（AddInstruction）：按 roleOf 分流——proxy 在跑则打断重入；
  execution 在跑则 markReenter + 打断回 proxy 重新决策。
- **手动中断**（InterruptItem，等同 Esc）：置 `Status=Draft` + `UserInterrupted=true`；
  仅当 `roleOf(itemID)!=""`（确属本轮在跑）才发协议中断，避免误杀同订阅其他轮次。
- **竞态防线 `UserInterrupted`**：即使 agent 抢在信号前把状态改回 processing
  （如调 execute），ProcessRound 仍据此标记强制停住，不自动重入；下一轮重新开始时清除。
- **flush 持锁预占轮次表**：杜绝创建/登记空窗导致的双开轮次（压测暴露的真竞态）。

### 气泡渲染（timeline.tsx / agent-bubble.tsx）

- 移除 PIN_OFFSET 置底：失败气泡不再沉底、完成轮次不再从底部瞬移；纯时间序锚定自己轮次。
- 回显去重：Agent 发送/直发内容被钉钉同步回显时，按内容+时间窗去重，只保留气泡内呈现。
- 空草稿的中断态显示「已中断」而非「待审批」。

## 二、重 Daemon 阶段 1（7238ac7，已收敛）

目标：分离架构（daemon 本机 / server 远端）的前置——先把本机收敛为单一主权进程，
消灭双写。详见 architecture-heavy-daemon.md。

- **单写者强制**：Store 启动对 `<data_dir>/.lock` 取非阻塞排他文件锁，第二个写进程
  fail-fast（带占有者 pid）。已实测：server 运行时 `cc-stand poll-once` 被拒。
- **Save("") 报错**：不再 fallback 到 DefaultPath()（生产配置路径）——这是测试
  覆写生产配置事故的根源。
- **data_dir 出 /tmp**：DefaultDataDir 从 `/tmp/cc-stand` 改为 `~/.cc-stand`（/tmp 重启即清空）。
  已迁移 131 条记录。
- **/healthz 健康旁路**：原子值读取不经互斥锁，agent turn 卡死时进程仍可观察；
  `last_poll_at` 供半死检测（连着≠对着）。

阶段 1 验收清单见 architecture-heavy-daemon.md 末尾及本次会话讨论。

## 三、待决策（阻塞，已发钉钉问有怀）

**execution agent 从未被调用。** 统计本地 132 轮次：execution 调用 0 次，
proxy 用 Bash 直接干了 spectrum(14)/dws(6)/mcporter(5)/curl(12) 等。

根因：proxy 同时持有 reply/execute/ignore **和**完整 Bash/Read/Write，
LLM 走阻力最小路径，不绕道 cc-stand execute。

澄清后定位（有怀确认设计意图「proxy 始终挡在前面随时响应」后）：
真正矛盾是 **`InternalExecute` 同步阻塞**——proxy 调 execute 即被钉死，
「随时响应」在那段时间失效。收敛为一个问题：

> proxy 处理耗时任务期间，需不需要同时响应另一条新消息？

- **A. 需要** → execute 改异步：proxy 派发即返回继续待命，execution 后台跑，
  结果作为新触发回到 proxy 收尾。唯一能兑现「随时响应」，但引入异步状态机
  （execution 在跑时来新消息、结果回来时 proxy 在忙别的——衔接逻辑是工程量所在）。
- **B. 不需要** → 现状够用，execution 删除或留作超长任务可选出口。最简单。

> ⏳ 等有怀回复方向，A=异步编排改造，B=删代码。

## 四、阶段路线回顾

| 阶段 | 内容 | 状态 |
|------|------|------|
| 1 | 单写者 + 持久化加固 + 健康旁路 | ✅ 本批次收敛 |
| 2 | messages+inbox 合并为分段事件日志；message_sent 一等事件；删回显去重启发式 | 待做（本地开发期，可不写迁移直接换格式） |
| 3 | 远端隧道头（daemon 出站长连，server 无状态路由；心跳带 seq 新鲜度） | 分离架构启动时 |
| 4 | 优雅接管（锁竞争→信号→在途轮次移交） | 按需 |

> execution 异步化（三-A）若采纳，逻辑上先于阶段 2——它会改变事件流的形态。
