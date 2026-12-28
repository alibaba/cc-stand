# 定时 CC 设计

[需求 #29](https://github.com/alibaba/cc-stand/issues/29) · 基线 [dev/4.0 @ a13b210](https://github.com/alibaba/cc-stand/commit/a13b210981c0d32a1b4dccf828d54f4458efb64d)

**在当前对话创建，交给指定 Stand，到点在原对话向本人汇报。** 定时 CC 支持指定时刻执行一次、按日历规则执行或每隔固定时长执行。每条规则有自己的执行通道和 Agent 会话。结果在动态和所属对话里可见，默认不发到消息平台。首版支持群聊和平台单聊。

## 1. 规则归属

消息 CC 和定时 CC 同属一个对话，彼此平级，没有父子关系。同一个 Stand 可以同时负责多条 CC。任务在哪里展示、由谁执行、从哪条通道运行，分别由 `source.ref`、`stand_id`、CC ID 决定。

```mermaid
flowchart TB
    C["所属对话"] --> M["消息 CC · 接管或额外"]
    C --> T["定时 CC · 每条独立配置"]
    T -->|Once / Cron / Interval| S["Engine 共享 Scheduler · #93 / #105"]
    S -->|定时 CC 到期 · cron/timer| E["Event Inbox · #79"]
    C --> X["临时脚本 CC · 本人确认"]
    X -->|Interval| S
    S -->|脚本 CC 到期| K["执行一次脚本 · 未命中不唤醒"]
    K -->|临时故障 · 退避重试| S
    K -->|业务命中或需本人处理 · cron/timer| E
    IM["平台消息"] -->|im/message| E
    E --> D["Dispatcher"]
    D -->|消息| R["消息匹配与路由"]
    M -.->|提供规则| R
    D -->|cron/timer| F["读取当前 CC，复核计划点或检查结果"]
    R --> A["消息 CC 通道与会话"]
    F --> B["定时与脚本 CC · 各自独立通道与会话 · 普通身份"]
    A -->|本人要求定时执行独立任务| U["timer 命令 · 核对本轮与权限"]
    U -->|在本对话交给自己| T
    U -->|代建检查脚本| X
    B -.->|按交办恢复原脚本 CC · 应用可选新基准，等一个间隔| S
    A -.->|稍后继续当前任务| W["#102 自唤醒"]
    W -.->|stand/wake| E
    D -.->|唤醒原通道| A
    A --> O["原对话与动态"]
    B -->|直接汇报 · 仅本人可见| O
    O -.->|定时首次汇报且通知已启用| N["浏览器提醒 · 仅显示所属对话"]
    A -->|提交平台动作| P["共用动作边界和发送策略"]
    B -->|提交平台动作| P
    P -->|需要批准| H["待审批草稿"]
    P -->|允许自动发送| G["发送前复核"]
    H -->|本人批准| G
    G -->|通过| Q["所属消息平台"]
    classDef timer fill:#fff5da,stroke:#c88a12,color:#624200
    classDef shared fill:#e9f3ff,stroke:#558bd7,color:#133e70
    classDef future fill:#faf7ff,stroke:#9765c8,color:#562f86,stroke-dasharray:5 4
    class X,K timer
    class T,B,F timer
    class S,E,D,P,H,G shared
```

| 变更 | 定时 CC 的行为 |
|---|---|
| 修改、暂停、删除消息 CC，或更换接管 Stand | 不影响同一对话里的定时 CC，也不改变其执行者 |
| 暂停、恢复对话 | 暂停时停止触发，恢复时仅登记自身仍启用的规则。保留每条 CC 的暂停状态 |
| 改名或迁移对话 ID | 改显示名不影响归属。ID 迁移时同步更新定时 CC 的 `source.ref` |
| 删除对话 | 一起删除所属定时 CC，撤销调度，释放会话 |
| 删除 Stand | 群聊或平台单聊中交给该 Stand 的定时 CC 停止触发，保留规则并提示「改派或删除」。 |
| 编辑、暂停、删除定时 CC | 只影响本条规则。改派后释放旧 Stand 的会话，新执行者不继承旧会话 |

[对话配置变更](../bridge/server.go)在迁移 ID 和删除对话时同时处理 `conversation` 和 `timer` 规则。

首版仅允许在群聊和平台单聊创建定时 CC。Stand 独立对话的定时规则和会话清理随该入口一起实现。

### 数据模型

```yaml
id: cc_timer_001
stand_id: stand_rd
created_by: user
folder: 研发日报
takeover: false
state: active
source:
  kind: timer
  ref: sub_rd_group
when:
  schedule:
    cron_expr: "0 18 * * *"
prompt: 汇总本群今天截至执行时的进展、风险和待办，向我汇报。
boundary:
  allowed_actions: null
  send_policy: approval
```

- `source.kind` 固定为 `timer`。群聊和平台单聊的 `source.ref` 为订阅 ID，独立对话预留[范围键 `standchat_<stand_id>`](https://github.com/alibaba/cc-stand/blob/a13b210/bridge/stand_chat.go#L48-L57)。创建后不能改挂其他对话。`stand_id` 明确指定执行者。
- `created_by` 只记录创建来源，取 `user` 或 `stand:<id>`。不参与授权、管理范围、调度和级联删除。
- `when.schedule` 必须从下面三种时间规则中选一种。定时 CC 不参与接管、发送人筛选、消息匹配、语义匹配和自动贴表情。其他来源不能填写 `schedule`。
- `prompt` 必填，完整描述要做的事、读取范围和预期结果。执行时不依赖创建轮次的上下文。
- 定时 CC 和消息 CC 共用[动作边界与发送策略](https://github.com/alibaba/cc-stand/blob/a13b210/bridge/cc.go#L59-L78)。省略 `boundary`、未填 `allowed_actions` 或显式传 `null` 时，CC 层不额外限制动作类型。显式 `[]` 禁止平台和插件动作，仍可查阅所属对话历史并直接向本人汇报。非空列表按现有动作名和插件动作标识限制范围。创建、编辑和回读都保留 `null` 与 `[]` 的区别，已存的空列表不自动放宽。
- `boundary.send_policy` 缺省为 `approval`。发送策略只在提交平台动作时生效，直接输出的汇报不会因此自动外发。

| 时间规则 | 输入与计算 |
|---|---|
| Once · `once_at` | 带时区偏移的 RFC3339 时间。新建或改期时必须在未来。相对时间只解析一次，回执显示绝对时刻 |
| Cron · `cron_expr` | 标准五字段表达式，复用现有 Cron 解析器，按 daemon 本地时区计算。后端返回的下次触发时间带时区偏移 |
| Interval · `interval_seconds` | 固定间隔，填正整数秒。首次在创建后满一个间隔时执行，后续按创建时间的整倍间隔触发，不受时区和夏令时影响 |

`CCWhen.schedule` 与其他触发条件一起校验、复制和判空。规则复用 [CC 存储](../bridge/store_cc.go)，计划点和执行结果复用事件、轮次存储，无需新增表。旧定时任务继续使用[原有命令和存储](schedule-design.md)。

## 2. 从登记到开轮

### 调度

[Engine 持有共享 Scheduler](https://github.com/alibaba/cc-stand/blob/a13b210/bridge/engine_heartbeat.go#L14-L31)。定时事件源使用 `owner=timer`，每条可运行的 CC 登记一个 `heartbeat.Entry`，`Key` 为 CC ID。时间规则在事件源侧实现 [Schedule](https://github.com/alibaba/cc-stand/blob/a13b210/bridge/heartbeat/heartbeat.go#L31-L61)，不改调度内核。

1. daemon 启动、规则变更、对话或 Stand 变更、全局定时开关变化时，沿用 Engine 的加载路径，按当前状态调用 [Sync](https://github.com/alibaba/cc-stand/blob/a13b210/bridge/heartbeat/heartbeat.go#L155-L190)。每次提交该 owner 的完整条目集合，移除的条目随之撤销。停止沿用 daemon 的上下文和共享内核的退出流程。
2. `Next(after)` 只返回严格晚于 `after` 的时间。Once 没有下次时返回零值，Cron 取下一日历计划点。Interval 用已有 `created_at` 找到最近一个周期的起点，再用 `heartbeat.Every` 前进一步。直接从查询时刻加间隔会让预览随刷新后移，也无法复核已入箱的计划点。暂停恢复、重启或改间隔后，均按原创建时间计算下一个未来计划点。`String()` 返回规范化的时间规则。登记时不提前触发。
3. Once 使用 `RunAtStart`。首次登记即检查一次，未到点直接返回。若改期登记或首次检查结束时刚好跨过计划点，尚未交付的 Once 再检查一次。入箱、去重和迟到判断始终使用原 `once_at`。登记中的标记只控制下一次检查，重启去重由事件收件箱负责。
4. Cron 和 Interval 使用调度器传入的原计划时刻 `due`。回调提交事件即结束，不等待 Agent。三类到期都由事件处理方读取规则和对话，失效或冲突时记录跳过原因。暂停期间撤销登记，恢复时仅登记启用的规则。

Once 到期后不再登记未来计划点，规则保留供查看和改期。入箱后不自动暂停规则，避免[停用检查](https://github.com/alibaba/cc-stand/blob/a13b210/bridge/cc_engine.go#L253-L267)拦住本次执行。

### 临时脚本 CC

[临时脚本 CC](script-cc-design.md) 使用 `source.kind=script`，复用 `when.schedule.interval_seconds` 和 Engine 的调度器。普通定时 CC 到点直接提交事件。脚本 CC 经本人确认后先检查条件，等待期间不调用模型。业务命中后停止检查并入箱，按原交办要求唤醒 Stand。默认只处理一次。明确要求持续监测时，处理完本次增量即可恢复原监听，命中时返回的新基准随恢复生效。监测 PR 冲突等状态时，仍须确认条件解除后再恢复。脚本 CC 与定时 CC 共用代建默认值、执行身份、动作边界、插件授权和发送复核。临时网络故障、限流和超时由原调度条目退避重试。其他检查异常只唤醒 Stand 提醒本人，不能执行交办任务。

### 事件契约

[Dispatcher](../bridge/events.go) 用 `cron/timer` 处理 Once、Cron 和 Interval，旧任务仍使用 `cron/proactive`。

| 位置 | 内容 |
|---|---|
| 事件信封 | `source=cron`、`kind=timer`、`scope=source.ref`，标明系统触发 |
| `source_key` | `timer/<编码后的 CC ID>/<计划时刻 UTC>`。用原计划时刻，同一条 CC 同一次到期始终用同一个键。前缀隔开旧定时任务，[唯一索引](https://github.com/alibaba/cc-stand/blob/a13b210/bridge/eventinbox/inbox.go#L109-L118)只含来源和键 |
| `payload` | 仅 `cc_id` 和 `due_at`。执行者、任务内容和权限在开轮时从当前 CC 读取 |

```mermaid
sequenceDiagram
    participant S as Engine 调度 / Once 补跑
    participant D as Dispatcher
    participant I as Event Inbox
    participant C as 定时 CC 处理器
    participant W as 对应 CC 的 Worker
    S->>D: 提交 cron/timer（CC ID，计划时刻）
    D->>I: PutOnce
    alt 同一计划点已有记录
        I-->>D: 返回已有结果
    else 新事件
        I-->>D: 返回事件 ID
        D->>C: 按事件 ID 交付
        C->>C: 查已有轮次，读取最新规则，检查时间和通道
        alt 已有轮次或本次跳过
            C-->>D: 已有轮次 ID 或跳过原因
        else 允许执行
            C->>W: 以普通身份在定时 CC 通道建轮
            C-->>D: 新轮次 ID
        end
        D->>I: 记录交付结果
    end
```

### 开轮与并发

[插件触发器 #82](https://github.com/alibaba/cc-stand/pull/82) 和定时 CC 共用 Engine 调度内核、CC 绑定和轮次归属逻辑。`bindTriggeredCC` 按触发规则设置 Stand、通道和发送策略。插件命中走 `plugin/proactive`，借用 Stand 对话范围，外部正文标记为 `plugin_event`。定时任务走 `cron/timer`，保留所属对话和计划点，交办内容标记为 `timer_task`。两个来源独立登记，按来源加载的规则互不参与消息匹配。

- 调用 [Dispatcher.Submit + PutOnce](https://github.com/alibaba/cc-stand/blob/a13b210/bridge/dispatch/dispatcher.go#L95-L115)。未结束事件重放时先用 [roundForEvent](https://github.com/alibaba/cc-stand/blob/a13b210/bridge/events.go#L189-L195) 查找已建轮次，找到就返回原轮次 ID。事件交付完成只表示已建轮或已跳过，任务执行结果由轮次记录。
- 开轮前按 ID 读取当前规则，核对来源为 `timer`、所属对话与事件范围一致、规则和对话启用、定时总开关开启、执行 Stand 可用、原计划点仍属于当前规则。条件不符则记录原因并跳过。改过要求或改派且计划点仍有效时，使用最新的 Stand、要求和边界。
- [Worker 默认会排队](https://github.com/alibaba/cc-stand/blob/a13b210/bridge/worker.go#L1057-L1082)。在同一 CC 通道里串行完成忙闲判断和占用，再建轮。上一轮仍排队、执行中或等待执行任务返回时，本次直接跳过。已结束处理、仅等本人查看或审批的结果不占用下一次。不同 CC 可并行。
- 本人忽略或已生成草稿后，执行回调仍需清除对应的在途标记，不能覆盖本人决定。重启时清除已中断的执行标记，保留已有草稿和汇报，避免后续计划一直被判为忙碌。
- `ReplyDraft` 同时保存本人可见的汇报和待发草稿。追问期间进程中断，若旧汇报尚未发送、没有动作计划且没有在途执行，恢复为 `pending_reply`，保留正文和输入游标。已提交动作计划和异步执行各自沿用原有恢复路径。
- 定时通道不接收后续群消息。Stand 用 `reply --continue` 发出进度后，若 Agent 正常退出、进度已确认送达且没有新输入或在途执行，按已发送收尾，释放通道。重启时按已确认的投递结果收尾，不重发进度，也不自动重放中断前的追问。`sent` 只表示该条消息已送达，不能据此推断业务任务成功。
- 定时规则加入[按 ID 查找的绑定](https://github.com/alibaba/cc-stand/blob/a13b210/bridge/cc_engine.go#L143-L193)，不加入接管、额外消息或语义匹配索引。轮次记录事件 ID、所属对话、CC ID、Stand ID、定时来源和计划时间。后续执行与结果轮次保留来源和范围。
- 使用 `CCStacked=true`、空 `ChatSession`，按[所属对话和 CC 通道](https://github.com/alibaba/cc-stand/blob/a13b210/bridge/lane.go#L34-L47)派发，按 [CC ID 隔离 Agent 会话](https://github.com/alibaba/cc-stand/blob/a13b210/bridge/cc_engine.go#L380-L398)。`CCStacked` 只用于选择通道，不能单凭它判断消息类型和历史权限。
- 不填 `CCVersion`。[compatibleTarget](https://github.com/alibaba/cc-stand/blob/a13b210/bridge/cc_target.go#L168-L172) 的版本校验仅适用于 `conversation`，版本为空会直接通过。轮次进入 [beginCCRound](https://github.com/alibaba/cc-stand/blob/a13b210/bridge/cc_engine.go#L804-L826) 时要按定时来源再核对绑定和权限。首次执行与旧任务续接按下表分别判断。

### 规则变更对在途任务的影响

| 阶段 | 复核规则 |
|---|---|
| 已建轮，尚未首次执行 | 核对所属对话、执行 Stand、计划点、原要求、策略和启用状态。已失效的旧轮次不再开始 |
| 本人追问、执行进度与结果回传 | 同一对话的 CC 仍存在且未改派，按原任务继续汇报。修改要求或时间、暂停 CC 或对话、关闭定时总开关都不打断汇报。删除或改派后阻止续接，原报告保留 |
| 创建、编辑或批准草稿 | 核对原投递目标、CC、执行 Stand 和当前动作权限。改要求、改时间或暂停触发不妨碍本人处理草稿。编辑后需批准新版本 |
| 未经本人批准的自动发送 | 在动作转为 `sending` 前核对规则、对话和定时总开关是否启用，按最新发送策略裁决。原定时任务及其执行回传仍须匹配原要求和计划点。任务失效或需要批准时保留待审批草稿 |
| 草稿或已发消息后的本人新指令 | 在原 CC 通道另开轮次，按本人当次指令和当前权限处理，无需匹配旧计划点。追问本身不批准发送。暂停后仍禁止自动发送和插件写入 |

定时任务的要求只通过 [timer_task](../bridge/turn_input.go) 随该期输入交付，不写入系统提示词，避免仅因任务内容变化而重建 Agent 会话。群聊和单聊追问原汇报、接收执行回传时，已交付的任务只作上下文，不再标记为新输入。草稿或已发消息后的追问在同一 CC 通道另开轮次，沿用兼容的会话，只交付本人的新要求。后续修改规则不会把新要求带进旧汇报。新一期正在运行时，追问排队，不能注入新一期。

单聊轮询可以把空的 `ConversationID` 补全。仅在原 `TargetOpenID` 非空且其他来源字段全部相同时，定时轮次接受这项补全。已经有值的会话 ID 变化、换人或换账号仍会被拒绝。

历史读取、插件动作和平台发送各自校验当前授权。本人批准仍受原账号、目标对话、平台能力、`allow_extended_send` 和防重复投递检查约束。预检或认领时撤权，尚未投递的动作退回原草稿，释放通道。恢复权限后需重新批准。已投递记录不变，发送中、送达情况未知或失败的动作沿用原有恢复流程。

### 执行身份

**定时轮次及其派生执行始终使用 `AgentRoleStandard`，同时清空 `OwnerName`。** 这条规则也适用于「我自己」和已开启全局管理的群聊。只覆盖本次执行使用的配置，保留原对话的管理设置。

[deriveCCSub 和 subscriptionForItemLocked](../bridge/cc_engine.go) 在生成本轮配置和恢复轮次时统一应用身份限制。`OwnerName` 非空也会被识别为全局身份，所以降级时必须一并清空。

### 错过、跳过与失败

| 情形 | 处理 |
|---|---|
| 手动恢复已过期的单次 CC | 必须先改到未来的时间。面板和 Stand 的恢复命令遵循同一规则 |
| 进程退出或关机，Once 到期未入箱 | 启动时按原计划时刻判断。距今不超过 6 小时补交一次，超过则跳过，按下方规则记录 |
| 进程退出或关机，Cron 或 Interval 错过计划点 | 不补发。重新登记时从当前时间算下一个计划点 |
| 进程未退出，电脑休眠后唤醒 | 三种规则都按休眠前已排定的 `due` 判断。迟到不超过 6 小时执行一次，超过则跳过并记原因。即使错过多个周期计划点，也只判断最早未执行的那一个 |
| 原 App 临时会话占用该单聊 | 事件记录 `skipped:talk`。Once 不再补发，周期任务等下一次 |
| 同一 CC 忙 | 本次记为忙碌跳过，不排队、不延后。Once 到此结束，周期任务等下一次 |
| 进程退出时事件已入箱、尚未结束 | 沿用 [#79 启动重放](https://github.com/alibaba/cc-stand/blob/a13b210/bridge/events.go#L121-L135)。已入箱的周期任务也走这条路径 |
| 入箱失败或交付失败 | 记录错误。首版不自动重试失败事件，周期任务后续计划点照常生效 |

时间窗口复用 [`eventReplayWindow`](https://github.com/alibaba/cc-stand/blob/a13b210/bridge/events.go#L51-L55)，恰好 6 小时仍可执行。尚未建轮的事件按原 `due` 判断，入箱或重放不重置窗口。跳过原因写入[事件结果](https://github.com/alibaba/cc-stand/blob/a13b210/bridge/eventinbox/inbox.go#L259-L269)，不创建空轮次。

**休眠后不逐次追赶。** 调度器[按系统时间判断到期](https://github.com/alibaba/cc-stand/blob/a13b210/bridge/heartbeat/heartbeat.go#L145-L146)，唤醒后在[下一次检查](https://github.com/alibaba/cc-stand/blob/a13b210/bridge/heartbeat/heartbeat.go#L278-L319)交付保留的 `due`。处理结束后[从当前时间算下一次](https://github.com/alibaba/cc-stand/blob/a13b210/bridge/heartbeat/heartbeat.go#L388-L408)。如果原 `due` 已超窗，即使期间有更近的计划点，也不改用它补跑。

**每个 Once 计划点只记录一次超窗。** 到期回调和启动补交共用原事件键，超窗时用 `PutOnce` 记录跳过。已有结果不重复写、不覆盖。启动或重新加载时，若距计划时刻已超过 [`eventRetention`](https://github.com/alibaba/cc-stand/blob/a13b210/bridge/events.go#L53-L55)，直接显示「已结束」，不再补写事件。即使首次恢复已超过 7 天也遵循此规则，避免把[清理过的终态记录](https://github.com/alibaba/cc-stand/blob/a13b210/bridge/eventinbox/inbox.go#L436-L438)误判为未执行。

## 3. 上下文与结果

### 历史与输入

**群聊和平台单聊的定时 CC 均可读取所属对话的历史，权限限于本对话、只读。** 服务端按当前定时 CC 的 `source.ref` 限定范围，不回查创建它的 CC，也不在 `boundary` 中新增历史字段。暂停定时 CC、暂停所属对话或关闭定时总开关后，仍可根据已有上下文追问，不能重新查询对话历史。额外消息 CC 仍只能读取本轮输入。独立对话首版不提供历史查询。

本人在研发群 @研发 Stand 要求每天 18 点汇总时，即使本轮由额外消息 CC 处理，也可以直接代建。到点后，日报轮次能读取研发群历史，不能读取其他对话。原消息 CC 的可读范围不变，日报默认仅向本人汇报。

| 位置 | 设计要求 |
|---|---|
| [历史授权](https://github.com/alibaba/cc-stand/blob/a13b210/bridge/server_history.go#L102-L122)与[额外 CC 历史](https://github.com/alibaba/cc-stand/blob/a13b210/bridge/server_history.go#L228-L245) | 服务端校验当前轮次、通道、定时 CC、执行者和对话状态。查询仅接受所属对话 ID，拒绝附加对话。按来源分支，定时轮次不走额外消息 CC 的本轮输入过滤 |
| [历史能力判断](https://github.com/alibaba/cc-stand/blob/a13b210/bridge/prompts.go#L138-L139)、[代理提示词](https://github.com/alibaba/cc-stand/blob/a13b210/bridge/prompts.go#L424-L428)、[执行提示词](https://github.com/alibaba/cc-stand/blob/a13b210/bridge/prompts.go#L875-L878) | 单独说明定时轮次可查范围及历史缺口。查询不完整时说明缺口，不能据此断言没有消息 |
| [消息角色](https://github.com/alibaba/cc-stand/blob/a13b210/bridge/turn_input.go#L315-L325)与[主动指令](https://github.com/alibaba/cc-stand/blob/a13b210/bridge/turn_input.go#L357-L365) | 标明定时触发、计划时刻和规则要求。不得将定时内容一律标成 `owner_instruction`，也不能把历史消息当作本人本轮授权 |
| [接力地址](https://github.com/alibaba/cc-stand/blob/a13b210/bridge/stand_continuation.go#L112-L122)与[接力提示词](https://github.com/alibaba/cc-stand/blob/a13b210/bridge/prompts.go#L327-L329) | [#102](https://github.com/alibaba/cc-stand/pull/102) 当前只接受对话和 Stand 独立对话来源。定时轮次不注入接力、自唤醒和创建定时 CC 的用法 |

### 汇报与发送

- **默认只向本人汇报。** 即使禁止对外动作，也允许 Stand 直接输出正文。汇报以 `pending_reply` 保存在原对话中，在动态中也能看到。首次生成汇报时复用[浏览器通知](../bridge/engine.go)的 `execution_done` 开关，通知只显示所属对话，不包含汇报正文。追问不重复提醒，执行进度不提醒，执行回传沿用已有完成通知。通知不改变待处理计数，也不产生平台消息。
- **追问与执行回传。** 定时轮次收到执行进度、补充信息请求或执行结果后，Stand 直接输出的正文进入 `pending_reply`。本人追问后展示新答复，未提交外发动作也可正常结束。追问已生成的草稿时可另出新稿，原稿仍保留。直接编辑原草稿则会替换原版本。
- **提交平台动作。** 只有定时任务或本人本轮指令明确要求外发且权限允许时，Stand 才应调用 `reply` 或 `act`。本人也可把已收到的汇报转为草稿，转换本身不会发送。平台外发沿用消息 CC 的[发送策略](send-policy-design.md)，提交和认领时按第 2 节复核。若要从权限上禁止动作，显式配置 `allowed_actions: []`，不能只依赖任务文案。
- **调用插件。** 任务只要求汇报时不应写入插件。直接调用插件动作时，服务端从活动轮次确定 CC 和 Stand，核对当前规则、动作边界及插件授权。写待办或日历时，`auto` 和 `always` 可直接执行，`approval` 在 #74 支持批准后执行前拒绝写入。
- **独立 Stand 对话暂不支持定时 CC。** 群聊和平台单聊的定时轮次不填 `ChatSession`，汇报展示在所属对话。

在其他发送条件均满足时，Stand 提交的普通平台回复按下表处理。本人明确批准的草稿仍需通过发送前复核。

| 发送策略 | 仅输出汇报正文 | 普通 `reply` 或 `act` | 请求草稿（`--draft` 或 `force_draft`） |
|---|---|---|---|
| `approval`（默认） | 仅本人可见 | 等待批准 | 等待批准 |
| `auto` | 仅本人可见 | 直接执行 | 等待批准 |
| `always` | 仅本人可见 | 直接执行 | 直接执行 |

## 4. 控制台

**对话右侧 CC →「+ Stand」→ 选择 Stand → 触发方式「按时间」**。沿用[对话 CC 面板](../web/src/stand/ConversationStandControl.tsx)。

1. 新建时可以选「收到消息」或「按时间」。接管 CC 不提供「按时间」。选定时间触发后隐藏发送人、匹配方式和贴表情，显示一次或周期的时间设置，「要求」必填。
2. 后端校验并返回下次触发时间，固定间隔支持秒、分钟和小时。新建时按预览时刻估算，以保存回执为准。编辑时预览带上 `cc_id`，使用已保存的创建时间，和列表、调度登记保持一致。没有下次时展示已结束、已暂停或执行者缺失等原因。
3. 定时 CC 与消息 CC 同列显示，可编辑、暂停、恢复和删除。保存后前后端均禁止在「收到消息」与「按时间」间切换。[列表分组](../web/src/stand/api.ts)纳入 `timer`，[保存转换](../web/src/stand/cc.ts)保留真实来源，并区分未限制动作和显式空列表。定时和脚本 CC 取消最后一个插件时只保存仍勾选的动作。消息 CC 沿用原有选择方式，编辑内置动作时不把加载出来的插件自动加入白名单。
4. 编辑、暂停或恢复时带上读取时的 `binding_version`，在写入事务内校验。规则已更新或删除时要求刷新，避免旧面板把本人刚收回的权限写回去。
5. [@Stand 候选数据](../web/src/api/stands.ts)只列可点名的消息 CC。绑定定时 CC 不影响同一 Stand 通过其他消息 CC 被点名。

「已结束」仅表示没有下次计划，执行结果以轮次记录为准。[对话气泡](../web/src/stand/RoundBubble.tsx)沿用消息 CC 的两种交互。外发草稿由本人审批，Stand 直接汇报用「对你说」。允许 `reply` 时，本人可编辑并点击「发给对方」。服务端在提交和认领时核对原目标和当前动作权限，改派或撤权后不能发送。

## 5. Stand 代建与管理

### 适用场景

| 本人意图 | 选择 |
|---|---|
| 稍后继续当前这件事，保留原任务关系 | 使用 #102 自唤醒，回到原通道 |
| 在指定时刻独立执行一次，或周期性执行 | 创建定时 CC，任务要求必须脱离当前聊天也能执行 |

本人在群聊或平台单聊的控制台中交办时，可直接点名普通 Stand。钉钉「我自己」还支持用普通消息交办。两种入口都只能在当前对话里为当前 Stand 创建任务。独立 Stand 对话暂不开放代建。

普通消息 CC 保留原有系统提示词，避免因新增命令改变会话指纹。仅在本轮交付了本人指令或符合条件的本人自聊消息时，随轮次输入提示 `timer --help`，简述独立定时、接力唤醒和旧订阅任务的区别。参数、权限和回执处理见命令帮助。提示不授予权限，服务端仍独立核验当前轮次。

### 服务端权限

**已有全局管理入口。** 首版沿用 [`cc.write` 的本人及全局代理权限](https://github.com/alibaba/cc-stand/blob/a13b210/bridge/checkpoint/checkpoint.go#L103-L108)。[全局权限](https://github.com/alibaba/cc-stand/blob/a13b210/bridge/server_checkpoint.go#L77-L85)取决于经验证的当前轮次。[本人 @Stand 的定向轮次](https://github.com/alibaba/cc-stand/blob/a13b210/bridge/cc_target.go#L157-L164)按普通代理执行，不能仅凭 Stand 身份使用全局管理权限。

定时轮次及其派生执行固定使用 `AgentRoleStandard` 并清空 `OwnerName`，无法通过[现有全局授权检查](https://github.com/alibaba/cc-stand/blob/a13b210/bridge/checkpoint/checkpoint.go#L210-L232)。通用 `cc.write` 沿用现有判定，无需新增定时来源分支。

**普通 Stand 使用受限的 timer 入口。** 命令和面板共用规则校验、存储、调度刷新和下次时间计算。代理通过[内部接口](../specs/backend-api-contract.md#stand-代建定时-cc)管理任务，无需通用 `cc.write`。

- 服务端核实[活动轮次与本次交付的输入](../bridge/timer_command.go)，接受控制台本人指令、已核实的本人命令，以及「我自己」里实际触发本轮且平台明确标记为本人手发的普通消息。群聊和其他单聊的普通消息、历史、背景、回显和自动发送的消息均不能授权代建。
- 服务端校验当前范围确为群聊或平台单聊，拒绝独立对话代建。对话和执行者从当前轮次取得，只能在当前对话给自己创建。管理范围为**同一对话且同一 Stand**，不按创建者或创建时命中的 CC 划分。编辑、恢复、删除同样核验范围。
- 消息 CC 确定本轮身份、对话和 Stand。定时 CC 独立保存 `allowed_actions` 和 `send_policy`，创建、修改、恢复和投递均不继承消息 CC 的权限。历史读取按第 3 节执行。
- 定时轮次及其派生执行均不得代建。唯一允许的管理操作是脚本业务命中的 Proxy 用 `timer resume --id` 恢复这一次命中对应的原监听。
- 保存完整的任务要求。时间不明确时先询问本人。成功后告知 ID 和带时区的下次触发时间，已停用时说明原因。回执丢失时先查询列表核对，避免重建。

是否要求定时、是否明确要求外发由 Stand 根据本人指令判断，意图不明确时先确认。普通任务执行结果回到 Proxy 时，如果本人在本轮追加了新指令，也可按该指令代建。

代建默认只允许 `reply`，外发请求批准。“只向我汇报”写入任务要求，省略 `--send`，保留本人手动发送的能力。本人在 CC 面板调整动作权限。命令的 `--send` 只设置 `approval`、`auto` 或 `always`，保留已有的动作列表，包括未限制、全部禁用和指定插件动作。改期和恢复也保留原设置。服务端校验本人输入，由 Stand 判断本人是否明确要求自动发送。

写入前在 Store 锁内复核当前轮次、消息 CC 和定时 CC，避免覆盖并发改派或撤权。释放锁后再刷新调度。

## 6. 验收

| 模块 | 范围 | 验收重点 |
|---|---|---|
| 后端 | 规则校验、共享调度、事件交付、开轮、身份与历史授权、结果查询和生命周期清理 | 覆盖正常触发、恢复、越权拒绝和清理 |
| 界面 | 群聊与平台单聊的 CC 面板、动态和汇报气泡 | 验证表单校验、时间预览、同列管理、@Stand 过滤、权限变化及已删除或改派的规则 |
| Stand 代建 | 受限命令、服务端校验、帮助和创建回执 | 验证本人点名、普通自聊消息和回显过滤，拒绝跨范围管理、递归创建和越权发送 |

### 后端验收

- **调度与恢复**　验证时间规则三选一、间隔预览及改期、恰好 6 小时、重复启动、已建轮重放、忙碌跳过及记录。停机后 Cron 和 Interval 不补，超窗 Once 只记一次，7 天清理后重启不重建记录。
- **休眠唤醒**　进程保持运行，按原 `due` 分别模拟迟到 3 小时和 7 小时。三类规则在 3 小时时各执行一次，7 小时时各跳过并记录。错过多次周期任务也只处理一个计划点。
- **历史与汇报**　通过 Engine 公共方法模拟本人 @研发 Stand，由额外消息 CC 代建群日报。原轮次仍只能看本轮，定时轮次能读本群历史、不能跨对话。动作列表为空时仍能向本人汇报，平台零外发。
- **任务续接**　修改要求、改期或暂停后可在原日报上继续追问，执行进度和结果都能向本人汇报。删除、改派后不转交旧内容。
- **动作与发送策略**　验证来源消息 CC 禁用动作时仍可代建独立的审批规则，修改和恢复不改变目标规则已有权限。验证省略、`null`、`[]` 和指定动作的保存与回读。三档策略下直接汇报均不生成外发计划，验证汇报转草稿、批准后发送、普通回复和强制草稿的差异，以及插件动作的独立授权。
- **发送复核**　在群聊用三档策略验证首次回复及后续追问。修改规则后仍能编辑草稿。验证自动发送前改要求、撤销权限或收紧策略不会误发，单聊补全会话 ID 后仍可批准原稿。进度已发且没有在途工作时，正常退出或重启后下一次仍能触发。
- **身份隔离**　在「我自己」和全局管理群中验证定时轮次及派生执行无管理权限，不能改配置、批准草稿或调用通用 `cc.write`。原对话的全局管理权限不受影响。
- **生命周期**　覆盖暂停、改派、会话隔离、对话 ID 迁移和删除。删除 Stand 后，平台对话里的相关规则停止触发，仍能改派或删除。

按[智能体交互验证规范](agent-interaction-verification.md)分层验证。L1 覆盖调度、权限、事件、会话复用与通知去重。L2 用真实模型验证时间理解、自唤醒与定时 CC 的选择、命令帮助、创建回执与汇报。L3 在授权的隔离对话中核对收件人、审批和发送次数，确认默认汇报不产生平台消息。

**后续单独设计**　独立对话的管理和代建入口、Stand 主动提议、旧定时任务迁移、失败事件重试。
