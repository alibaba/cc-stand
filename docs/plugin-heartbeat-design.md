# 统一调度框架与事件源契约（#93）

**状态**：设计提案，未实施 · 需求见 [#93](https://github.com/alibaba/cc-stand/issues/93)

基线为 `dev/4.0` 的 [`08739e5`](https://github.com/alibaba/cc-stand/commit/08739e51d5b656c3c56640a62bcdf2f17b4bbaee)。插件侧的现状以 [#82](https://github.com/alibaba/cc-stand/pull/82) 的 `0d3d6b4` 为准，该 PR 尚未合入。

## 1. 要解决什么

#82 已经把插件检查移出收消息循环，固定每分钟检查一次。本设计在它的基础上补齐通用部分，让插件、定时 CC、脚本 CC 和消息平台共用一套调度。

**核心设计有三条：**

1. **调度内核只认识时间和函数。** 它不知道 CC、插件和事件，所以新来源不用改内核。
2. **来源只回答「现在有哪些命中」。** 去重、入箱和开轮次由 Engine 负责。
3. **没有命中就不调用模型。**

### #82 已完成，本设计直接沿用

| 能力 | #82 的实现 |
|---|---|
| 检查与收消息互不阻塞，同一检查不重入 | [`pluginTriggerRunner`](https://github.com/alibaba/cc-stand/blob/0d3d6b4/bridge/plugins_trigger_runner.go#L26) |
| 日历、待办按插件合并，脚本每条 CC 一次 | [`pluginCheckKey`](https://github.com/alibaba/cc-stand/blob/0d3d6b4/bridge/plugins_trigger_runner.go#L49) |
| 脚本超时后结束整个进程组 | [`plugins_cli.go`](https://github.com/alibaba/cc-stand/blob/0d3d6b4/bridge/plugins_cli.go) |
| 先写入事件收件箱，再记「已触发」 | [`dispatchPluginTriggerMatches`](https://github.com/alibaba/cc-stand/blob/0d3d6b4/bridge/plugins_triggers.go#L533) |
| 轮次归触发它的 CC，走独立通道 | [`handleProactiveEvent`](https://github.com/alibaba/cc-stand/blob/0d3d6b4/bridge/events.go#L443) |
| 外部内容标为 `plugin_event`，不当作本人指令 | [`turn_input.go`](https://github.com/alibaba/cc-stand/blob/0d3d6b4/bridge/turn_input.go) |

### 本设计新增

- 插件声明检查周期。
- 连续失败自动降频。
- 统一的来源接口，替换按插件名写死的 `switch`。
- 可扩展到 Once、Cron 的调度内核。
- 脚本与内置检查分开限流。
- 单次命中数量上限。
- 检查状态可供界面展示。

## 2. 分工与合入顺序

| PR | 负责人 | 内容 | 合入后的效果 |
|---|---|---|---|
| **框架 PR** | CC 负责人 | 第 4、5 节：调度内核、来源接口、CC 与调度的衔接 | 没有变化。未接入任何真实来源，也不启动 |
| **#82** | 插件负责人 | 按现有进度合入 | 插件可用，固定每分钟检查 |
| **接入 PR** | 插件负责人，CC 负责人评审 | 第 6 节：接入日历、待办和脚本，启动新调度，删除 `pluginTriggerRunner` | 周期、降频和状态生效 |

```text
框架 PR ─┐
         ├─→ 接入 PR
#82 ─────┘
```

框架 PR 与 #82 谁先合入都可以。为此框架 PR 只新增文件，不修改 `server.go`、`events.go` 和 `plugins_triggers.go`，边界脚本和文档除外。

**接入 PR 必须一次完成切换。** 启动新调度和删除旧调度放在同一个 PR，避免两套同时检查。

插件功能尚未发布，不考虑旧插件、旧脚本协议和旧事件的兼容。脚本协议在 4.0 发布前定稿。

## 3. 整体架构

```mermaid
flowchart TB
    CC["插件 CC + 插件授权"] --> R

    subgraph FW["框架 PR"]
        R["衔接层 · bridge<br/>找出有效 CC，生成调度条目"]
        H["调度内核 · bridge/heartbeat<br/>计时、防重入、限流、超时、降频"]
        A["衔接层 · 受理命中<br/>复核 CC → 入箱 → 记已触发"]
        R -->|Sync| H
    end

    subgraph AD["接入 PR · 实现 TriggerSource"]
        S1["日历、待办<br/>一次查询，匹配多条 CC"]
        S2["脚本<br/>每条 CC 运行一次"]
    end

    H -->|到期| S1 & S2
    S1 & S2 -->|命中| A
    A --> I["#79 事件收件箱 → Dispatcher → Worker → Stand"]

    F1["后续 · 定时 CC、脚本 CC（#29）"] -.->|Sync| H
    F2["后续 · 钉钉监听（#94）"] -.->|Wake| H

    classDef fw fill:#fff1bd,stroke:#bb8a19,color:#513a00
    classDef ad fill:#eee5fc,stroke:#9264bc,color:#402264
    classDef old fill:#e2efff,stroke:#5087c8,color:#153d70
    classDef later fill:#f5f6f8,stroke:#8b95a5,stroke-dasharray:5 4,color:#354358
    class R,H,A fw
    class S1,S2 ad
    class CC,I old
    class F1,F2 later
```

**例子**：用户有 10 条日历 CC，以及某个脚本插件的 8 条 CC。

- 日历生成 1 个条目。每次到期查询一次日程，逐条匹配 10 条 CC。
- 脚本生成 8 个条目，各自运行、超时和降频。
- 其中两条日历 CC 同时命中时，产生两个事件，由各自的 Stand 处理。

## 4. 调度内核：`bridge/heartbeat`

### 4.1 接口

```go
type Schedule interface {
    Next(after time.Time) time.Time // 零值表示不再到期
    String() string                 // 规则的规范写法，用来判断规则是否变化
}

type Entry struct {
    Key        string        // 同一 owner 内唯一
    Rev        string        // 内容指纹，变化时清除降频
    Schedule   Schedule
    RunAtStart bool          // 新条目是否立即执行一次
    Timeout    time.Duration
    MaxBackoff int           // 失败后最多间隔几个周期，0 表示不降频
    Group      string        // 限流分组，空表示不限
    Run        func(ctx context.Context, due time.Time) error
}

func New(groupLimits map[string]int) *Scheduler
func (s *Scheduler) Run(ctx context.Context)              // 阻塞到 ctx 结束
func (s *Scheduler) Sync(owner string, entries []Entry)   // 提交该 owner 的全部条目
func (s *Scheduler) Wake(owner, key string)               // 提前检查一次
func (s *Scheduler) Status() []Status
```

本期只实现 `Every(d)` 一种 `Schedule`。

`Sync` 按 `owner` 整组替换。插件、定时 CC 和消息平台各用一个 `owner`，互不影响。#93 要求的 `Watch` / `Unwatch` 由它表达：条目出现就是登记，消失就是撤销。这样即使漏掉一次变更通知，下次对账也会纠正。现有的 [`syncTargets`](https://github.com/alibaba/cc-stand/blob/08739e5/bridge/message_events.go#L83) 也是这种做法。

### 4.2 行为

| 情况 | 行为 |
|---|---|
| 新条目 | `RunAtStart` 为真时立即执行，否则等到首次到期 |
| 规则没变，内容变了 | 保留下次到期时间。若正在降频，清除并立即重试 |
| 规则变了 | 从现在起重新计算到期时间 |
| 条目消失 | 不再执行，取消在途检查 |
| 上一次还没结束又到期 | 跳过这一次，不排队 |
| 错过多次，例如电脑休眠 | 只执行一次，不补跑 |
| 分组已满 | 等待空位。**拿到空位后才开始计算超时** |
| `Wake` | 执行中则结束后再执行一次；降频期间忽略 |

**失败降频**：连续失败后，依次间隔 1、2、4、8 个周期，之后保持 8 个。成功一次即恢复，空结果也算成功。用户修改 CC 后立即重试，不用等降频结束。

**计时方式**：单次最多等待 30 秒，醒来后按系统时间判断是否到期。macOS 休眠时 Go 的计时器会暂停，一次等到底会让 09:00 的定时任务明显推迟。

**不响应取消的检查**：Go 无法强制结束协程。条目会一直保持「执行中」，不再重入，也不影响其他条目。停止 daemon 时最多等 5 秒，不会卡住退出。

### 4.3 `due` 的用途

`due` 是计划时刻，不是实际执行时刻。插件用不到它，但定时 CC 需要用「CC ID + 计划时刻」去重，所以现在就要传入。

## 5. 衔接层：CC 与调度之间

### 5.1 来源接口

```go
type TriggerSource interface {
    Check(ctx context.Context, now time.Time, watches []TriggerWatch) ([]TriggerHit, error)
}

type TriggerWatch struct {
    CCID      string // 只作标识，命中时原样带回
    PluginID  string
    TriggerID string
    Params    map[string]any // CC 的 plugin_params
}

type TriggerHit struct {
    CCID       string // 命中的是哪一条
    EntityID   string // 外部对象，必填
    Occurrence string // 哪一次变化，可空
    Title      string
    Context    string // 给 Stand 看的外部内容
}
```

框架只传入属于这个来源、当前有效的 CC。来源按 `Params` 逐条判断是否命中，不需要知道 CC 的 Prompt、权限和由哪个 Stand 处理。

**来源需要遵守四条约定：**

1. **返回当前满足条件的全部命中，不用记住上次报过什么。** 重复的由 Engine 去掉。所以来源不需要保存进度，Engine 没收下的命中下次还会再来。
2. **同一次变化的 `EntityID` 和 `Occurrence` 保持不变。** 不能用当前时间。`Occurrence` 为空表示同一对象只触发一次。
3. **没有命中返回空列表和 `nil`。** 返回错误只表示检查本身失败，会引起降频。「流水线失败」是命中，不是错误。
4. **响应 `ctx` 取消。** 不调用模型，不执行动作，不直接写收件箱。

可以同时返回部分命中和错误，命中照常受理。

### 5.2 来源怎样接进来

`TriggerSource` 和 `BindTrigger` 由框架定义，接入 PR 实现，框架在需要时调用。`BindTrigger` 根据插件清单返回该触发器的检查方式。

```go
type TriggerBinding struct {
    Source   TriggerSource
    PerCC    bool // true：每条 CC 一个条目；false：整个插件一个条目
    Interval time.Duration
    Timeout  time.Duration
    Group    string
}

type BindTrigger func(PluginManifest, PluginTrigger) (TriggerBinding, bool)
```

`PerCC` 由接入代码决定，插件作者不用关心。同一插件中 `PerCC` 为假的触发器共用一个条目，必须返回相同的 `Binding`。

接入代码主动调用框架的只有下面几个函数：

```go
func newTriggerScheduler(e *Engine, pm *PluginManager, bind BindTrigger) *triggerScheduler
func (t *triggerScheduler) Run(ctx context.Context)  // 启动，阻塞到 ctx 结束
func (t *triggerScheduler) Refresh()                 // CC 或插件变化后调用，立即返回
func (t *triggerScheduler) Status() []TriggerStatus  // 每条 CC 的检查状态

type TriggerStatus struct {
    CCID        string
    LastSuccess time.Time // 零值表示还没有成功过
    NextCheck   time.Time
    LastError   string    // 已脱敏，成功后清空
    BackingOff  bool
    PendingHits int       // 超出单次上限、等待受理的命中数
}
```

`Refresh` 只通知框架重新对账，多次调用会合并。漏掉一次也会由每分钟的对账补上。共用一个条目的多条 CC，检查时间和错误相同，`PendingHits` 各自统计。

### 5.3 生成条目

`Run` 启动后、收到 `Refresh` 时，以及每分钟，衔接层执行一次对账：

1. 读取启用的插件 CC，用 `AuthorizeTrigger` 检查插件状态、权限和 Stand 白名单。
2. 按 `PerCC` 归组，生成条目。键为 `<插件 ID>` 或 `<插件 ID>/<CC ID>`。
3. `Rev` 取组内各 CC 的 ID、`Source`、`When` 和 `StandID`。
4. 调用 `Sync`。读取失败时保留上次的条目，不当作「全部删除」。

条目只在内存里，重启后重新生成。到期执行时重新读取有效 CC，所以暂停或撤权后不会再检查。

### 5.4 受理命中

检查返回后，逐条处理：

1. `CCID` 必须属于本次检查，`EntityID` 不能为空，否则丢弃并记日志。
2. 已触发过的跳过。去重键为 `CC ID | 插件:触发器 | EntityID | Occurrence`。
3. 重读 CC 并再次授权。CC 已停用，或 `Source`、`When`、`StandID` 与检查前不同，则丢弃。
4. 用去重键作为 `source_key`，以 `PutOnce` 提交 `plugin/proactive` 事件。正文只放 `Context`，不拼接 CC 的 Prompt。
5. 记录「已触发」。

| 中断位置 | 结果 |
|---|---|
| 入箱失败 | 没有记录已触发，下次检查重试，不计入来源失败 |
| 入箱后、记录前退出 | 下次再提交时被收件箱的唯一键挡住，然后补记 |
| 入箱后、开轮次前退出 | 由 #79 重放，处理方会再次核对 CC 和授权 |
| 停机期间窗口已过 | 不补触发，需写入用户文档 |

daemon 停止或条目撤销后才返回的命中全部丢弃。检查超时但已返回部分命中的，照常受理。

### 5.5 单次命中上限

每条命中都会开一个轮次，至少调用一次模型。脚本漏写条件，或首次启用时积压了大量旧数据，都可能一次返回几百条不同的命中，去重挡不住。

**因此每条 CC 每次检查最多受理 10 条新命中。** 已触发过的不占名额。

超出的部分不记为已触发，下次检查继续受理。来源会重复返回仍然有效的命中，因此不需要另外保存。若等待期间窗口已过，这些命中不再触发。

界面提示「本次命中较多，还有 N 条等待处理」，用户可以先暂停这条 CC。

## 6. 接入 PR 需要做什么

1. **清单增加周期**：`runtime.interval_sec`，整数，10～3600，缺省 60。只有插件一级，触发器和 CC 不能单独设置。

   ```yaml
   runtime:
     kind: cli
     interval_sec: 120
   ```

2. **实现三个来源**，把 [`matchPluginWatches`](https://github.com/alibaba/cc-stand/blob/0d3d6b4/bridge/plugins_triggers.go#L126) 里的 `switch` 拆开：

   | 来源 | `PerCC` | 超时 | 分组 |
   |---|---|---|---|
   | 日历 | 否 | 30 秒 | 不限 |
   | 待办 | 否 | 30 秒 | 不限 |
   | 脚本 | 是 | 清单声明，缺省 10 秒，最多 30 秒 | `script`，同时最多 4 个 |

   内置检查不占脚本的名额，慢脚本不会拖住日历。去重统一放到衔接层，来源里不再查询「已触发」。

3. **修正脚本空结果**：`{"events":[]}` 和 `{}` 目前[被当成格式错误](https://github.com/alibaba/cc-stand/blob/0d3d6b4/bridge/plugins_cli.go#L263)。加上降频后，没有命中的正常脚本会越查越慢，必须改为成功。脚本的检查输入和环境变量不再包含 Stand ID，因为判断是否命中用不到它。

4. **切换**：在 [`runInProcessDaemon`](https://github.com/alibaba/cc-stand/blob/0d3d6b4/bridge/server.go#L5049) 调用 `Run`，CC 和插件变化时调用 `Refresh`，同时删除 `pluginTriggerRunner` 及其专用的检查和提交函数。

5. **展示状态**：在 `GET /api/plugins/watches` 返回 `Status()` 的内容，让用户知道为什么没有触发。错误信息不含脚本原始输出和凭据。

## 7. 后续来源如何接入

| 来源 | 做法 | 需要改内核吗 |
|---|---|---|
| 定时 CC（[#29](https://github.com/alibaba/cc-stand/issues/29)） | 每条 CC 一个条目，增加 Once、Cron 两种 `Schedule`。到点直接提交事件，不经过 `TriggerSource`。错过多久就不再执行，由 #29 决定 | 不改 |
| Agent 临时脚本 CC | 每条 CC 一个条目，复用脚本来源 | 不改 |
| 钉钉（[#94](https://github.com/alibaba/cc-stand/issues/94)） | 拉取注册为条目。常驻监听收到消息后只调用 `Wake`，拉取、游标和入箱仍由拉取一侧负责 | 不改 |

钉钉监听目前就是[只写提示，由 `PollOnce` 统一拉取](https://github.com/alibaba/cc-stand/blob/08739e5/bridge/message_events.go#L46)，`Wake` 延续这个做法。消息先入箱再匹配 CC，因此不使用 `TriggerSource`。

**本期不做**：定时任务迁移、触发次数与过期、临时脚本的授权、CC 级周期、检查游标、多账号。

检查游标的归属先定下来：如果以后有来源必须增量读取，进度由 Engine 保存，并且在事件入箱之后才推进。

## 8. 对 #93 问题的回答

| #93 的问题 | 回答 |
|---|---|
| 怎样保证不被卡死 | 每个检查独立执行，不重入，脚本同时最多 4 个，超时结束整个进程组 |
| 间隔由谁声明，下限多少 | 插件清单声明，缺省 60 秒，下限 10 秒。下限只在清单校验，内核不限制 |
| 失败怎样降频，用户怎样看到 | 间隔 1、2、4、8 个周期。状态显示在插件 CC 上 |
| 进度由谁保存 | 去重由 Engine 保存，本期没有游标 |
| 常驻监听怎样纳入 | 监听只负责 `Wake`，不直接提交事件 |

## 9. 验收

**框架 PR**，使用假来源：

- 一个检查永不返回时，其他条目按时执行，该条目不重入，daemon 能正常停止。
- 连续失败按 1、2、4、8 个周期执行，修改 CC 后立即重试。
- 等待名额的时间不计入超时。
- 增减 CC 不影响同组其他 CC 的检查时间。读取失败不会清空条目。
- 检查期间暂停、改条件、换 Stand 或撤权，命中不入箱。
- 在入箱后、记录前中断，不丢失也不重复。
- 一次返回 25 条命中，三次检查依次受理 10、10、5 条。
- 用假的一次性计划验证 `due`，内核不需要修改。
- 边界脚本保证 `bridge/heartbeat` 不依赖 `bridge`、配置、平台和 Agent。

**接入 PR**，走完从检查到 Stand 处理的全程：

- 10 条日历 CC 每次只查询一次。日历报错不影响待办。
- 8 条脚本 CC 各自运行，4 个慢脚本占满名额时，日历和收消息不受影响。
- 缺省 60 秒，声明 120 秒后按 120 秒检查。空结果不降频。
- 停用插件后不再检查。
- 轮次由触发 CC 的 Stand 处理，受该 CC 的边界约束。这一项沿用 #82 的[现有测试](https://github.com/alibaba/cc-stand/blob/0d3d6b4/bridge/plugins_triggers_event_test.go#L139)。
- 代码中不再有 `pluginTriggerRunner`。

接入 PR 按[智能体交互验证规范](agent-interaction-verification.md)补充真实模型和真实账号验证。

**文档**：框架 PR 更新 `event-pipeline-design.md` 和 `architecture-heavy-daemon.md`，接入 PR 更新 `plugin-system-design.md`、接口契约和插件用户指南。

### 原型验证

接口已用临时原型验证，代码未提交。

- 同一份框架代码在 `08739e5` 和 `0d3d6b4` 上都能编译并通过测试，支持「谁先合入都可以」。
- 内核约 250 行，衔接层约 170 行，内核测试通过竞态检测。
- 在 `0d3d6b4` 上接入日历和真实脚本进程：两条日历 CC 只查询一次，两条脚本 CC 各自运行，四个轮次都由目标 Stand 处理。日程数据和 Agent 是模拟的。

尚未验证：真实钉钉与模型、电脑休眠、Windows 进程回收。原型没有实现 `Refresh` 和衔接层的 `Status`，当时的 `TriggerWatch` 还带有 `StandID`。
