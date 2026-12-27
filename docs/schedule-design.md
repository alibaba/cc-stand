# cc-stand 原生定时任务调度设计

> 状态：MVP 设计。关联 issue：678315；一次性调度扩展：676720。

本文描述原有的订阅定时任务。新建的[定时 CC](timer-cc-design.md) 独立保存，由共享内核登记。两种规则不双写，已有任务无需迁移。

## 背景

cc-stand 需要原生调度能力，让用户或「我自己」全局助手可以定期或在指定时间发起 proactive
代理任务。该能力面向 cc-stand 的订阅模型，不复用 cc-connect 的 project/session
cron 执行模型。

## 不变量

1. schedule 只负责按时创建 proactive round，不直接发送钉钉消息。
2. 对外发送仍由目标订阅 proxy 调用 `cc-stand reply`，再由 bridge 按目标订阅
   `allow_extended_send` 和 `send_policy` 依次裁决。
3. schedule 不支持 shell exec，不覆盖 `send_policy`，不调用 `DirectSend`。
4. target 只接受稳定订阅 ID，不做名称或模糊匹配。
5. `target_type=self` 只代表 `owner_name` 非空的「我自己」订阅，不包含其他
   `agent_role=global` 群入口。创建时固化 `target_id`，运行时再次校验它仍是自订阅。
6. 全局助手即时交办使用 `subs message`；只有明确的定时意图才创建或管理 schedule。
   scheduler 仍在系统内部创建 proactive round，不通过 Agent 的 CLI 入口。
   schedule 后端不提供 fanout 字段或第二套编排 DSL。
7. schedule 创建和运行不等于发送成功；目标订阅未开启 `allow_extended_send` 时仍可创建
   proactive item，但该轮的 `reply` 会被 bridge 拒绝，并在 inbox 中保留可诊断结果。
8. 每个 job 严格二选一：`cron_expr` 表示重复调度，`once_at` 表示一次性调度。
9. 一次性任务的自动回调必须先原子消费，再执行 proactive；手动 `schedule run` 不消费
   尚未到期的一次性任务。

## 持久化

schedule 状态独立保存在 data dir 下：

```text
<data_dir>/schedules/jobs.json
<data_dir>/schedules/runs.json
```

`jobs.json` 保存 job 定义（`cron_expr` 或 RFC3339 `once_at`）与最近一次触发状态：`last_run_at`、`last_success_at`、
`last_error`、`last_item_id`。`next_run_at` 是运行时派生值，不持久化。

`runs.json` 保存轻量 run history。每个 schedule 保留最近 100 条。run 的
`success` 只表示成功创建 proactive inbox item；proxy 后续 ignore、draft、send、
execution failed 等结果通过 `item_id` 到 inbox 侧查看。

旧版 `jobs.json` 只有 `cron_expr`，加载时仍按 cron job 解释，不要求迁移或补字段。

### 一次性任务的持久化顺序

一次性自动回调不能先执行再禁用。scheduler 必须在 `ScheduleStore` 的同一临界区重新检查
job 当前仍是 `once_at`、`enabled=true` 且已经到期，然后原子写入 `enabled=false`。
只有写盘成功并获得 `consumed=true` 的回调才进入现有 `Run` → proactive 路径。并发或重复
callback 最多一个获得 `consumed=true`。

原子消费同时返回当时 job 定义的不可变快照。自动 once 必须用该快照执行并写 run history，
不能按 ID 重新读取可能已经被 PATCH 的定义。执行完成后，只有当前 job 仍匹配被消费定义时
才回写 `last_run_at`、`last_error`、`last_success_at` 和 `last_item_id`；并发 PATCH 出的新未来
定义保持 enabled，旧 run 结果只保留在 history 中。
注册回调还要固定原调度类型：旧 once callback 只能尝试消费 once；旧 cron callback 触发时若
当前定义已切换为 once 则静默退出。cron→cron 编辑仍执行当前 cron 定义。

如果预消费写盘失败，本次不得创建 proactive item，也不新增 run history，只记录不包含 prompt
的结构化错误日志。这样即使 proactive 成功后进程崩溃，重启也不会重复触发；业务执行失败时
job 同样保持 disabled，并保留 failed run history。
该顺序选择 at-most-once：如果进程在预消费成功后、进入 `Run` 前崩溃，任务保持 disabled，
不会自动重试，可能没有 run history；相比重复执行，一次漏执行是这里接受的安全取舍。

## Daemon 生命周期

自动调度只在 daemon running 时生效：

- `cc-stand server` 仅启动 API/Web，不跑 schedule。
- `cc-stand server --start-daemon`、`POST /api/daemon/start` 和 `cc-stand daemon`
  会加载 enabled schedules 并注册 cron。
- `POST /api/daemon/stop` 停止 scheduler，不取消已创建的 proactive round。
- 进程关闭、笔记本睡眠或 daemon 停止期间错过的 run 不补跑。

daemon Start（包括 pause 后 resume）发现已经到期但仍 enabled 的一次性任务时，使用相同的
原子消费操作持久化 `enabled=false`，但不调用 `Run`：不新增 history，`last_run_at` 保持零值。
Start 扫描时尚未到期、但 runner 首次计算 `Next(now)` 时已经过期的任务也按 missed 处理，
执行同一消费操作而不补跑。future once 无论 target 当前是否 missing/disabled 都要注册；到点后
先消费，再由现有 target 校验生成 failed run。cron 继续沿用 target gating，不改变既有行为。

已经注册的 once timer 可能因机器睡眠或进程长时间暂停而延迟回调。回调仍先按既定顺序原子消费，
然后使用同一次回调取得的时间与被消费快照比较：`now <= once_at + 1 分钟` 视为正常调度延迟，
继续创建 proactive；超过 1 分钟则视为错过，只保留持久化后的 disabled 状态并广播状态变化，
不创建 item/history，`last_run_at` 保持零值。1 分钟 grace 用于容纳正常 timer、goroutine 调度和
短暂系统抖动，同时保守地避免睡眠唤醒后的陈旧任务补跑。runner 首次 `Next(now)` 已经过期时
仍走上述独立的 missed 路径，不等待 grace。

全局开关 `runtime.schedule_enabled` 默认 true。`schedule pause/resume` 会写入
`config.yaml`，并立即停止或恢复当前 daemon 中的 scheduler。全局 pause 不修改
单个 job 的 `enabled`，也不禁止手动 `schedule run`。

## 失败模式

- 创建和编辑时校验 cron 与 once 严格二选一、5 字段 cron、target type、target id、prompt
  非空和长度上限。服务端拒绝 `once_at <= now`，不依赖 CLI 校验。
- 创建可指向 disabled 订阅；实际 run 时 target missing 或 disabled 会失败并记录
  `last_error` 和 failed run。
- disabled schedule 不自动触发，但允许手动 run。
- 没有自动 retry/backoff。下一次 cron 或手动 run 会重新尝试。
- store 写失败时，手动 run 返回错误；自动 run 记录结构化日志，daemon 继续运行。
- Start/Reschedule 消费过期 once 写盘失败时，该 job 保持 enabled/expired，不注册、不执行；
  scheduler 继续注册其他 job，后续重启再次尝试消费。
- 结构化日志只记录 schedule ID、target、trigger、item 和 error，不记录完整 prompt。

## 接口

CLI 暴露用户命令：

```bash
cc-stand schedule add --sub <subscription_id> --cron "0 9 * * *" --prompt "..."
cc-stand schedule add --self --cron "0 18 * * *" --prompt "..."
cc-stand schedule add --sub <subscription_id> --once "2026-07-16T09:00:00+08:00" --prompt "..."
cc-stand schedule add --self --once "2026-07-16 18:00" --prompt "..."
cc-stand schedule list|show|edit|rm|run|runs|enable|disable|pause|resume|status
```

HTTP API：

```text
GET    /api/schedules
POST   /api/schedules
GET    /api/schedules/{id}
PATCH  /api/schedules/{id}
DELETE /api/schedules/{id}
POST   /api/schedules/{id}/run
GET    /api/schedules/{id}/runs?limit=N
GET    /api/schedules/status
POST   /api/schedules/pause
POST   /api/schedules/resume
```

## 测试策略

- Store 测试覆盖 jobs/runs 的增删改查、原子保存加载、每 job 100 条 history 裁剪。
- Store 返回值和更新事务使用深拷贝，测试覆盖 `once_at` 指针隔离以及失败更新不污染内存/磁盘。
- Scheduler 测试覆盖 start/stop、pause/resume、manual run、target missing/disabled、
  self target 校验、一次性成功/业务失败、预消费写盘失败、并发重复 callback、并发 PATCH
  快照隔离、首次 Next 跨界、已注册 timer 超过 grace 不补跑、grace 内正常执行、单 job 消费失败隔离、
  Stop 竞态、手动运行不消费、过期重启不补跑
  和 successful run 创建 proactive item。
- API/CLI 测试覆盖 wire shape、错误码和命令参数。
- 端到端测试使用 fake DWS/agent 和 fake runner/clock，覆盖真实 server/daemon/API/CLI
  到 proactive inbox 的链路；不连接真实 DWS，不等待真实分钟。
