# 统一调度框架与事件源契约（#93）

**状态**　[定时 CC](timer-cc-design.md)、[临时脚本 CC](script-cc-design.md) 与日历、待办、插件脚本触发器已共用 Engine 的调度内核。见 [#93](https://github.com/alibaba/cc-stand/issues/93) 和 [#82](https://github.com/alibaba/cc-stand/pull/82)。

框架在 `bridge/heartbeat`、`bridge/engine_heartbeat.go`、`bridge/trigger_source.go` 和 `bridge/trigger_scheduler.go`。来源的接口在 `internal/trigger`（`plugins/runtime` 与 `bridge` 共用），日历和待办的来源在 `plugins/calendar`、`plugins/todos`，脚本来源在 `bridge/plugins_script.go`，由 `bridge/plugins_triggers.go` 按清单找到；定时来源在 `bridge/timer_scheduler.go`。

## 1. 目标

让插件、定时 CC、脚本 CC 和消息平台共用一套调度：到时间就检查，命中后执行规则指定的动作，出问题时用户看得到。

**不变量：**

1. **调度内核只认识时间和函数。** 它不知道 CC、插件和事件，所以新来源不用改内核。
2. **来源只回答「现在有哪些命中」。** 去重、入箱和开轮次由 Engine 负责。
3. **没有命中就不调用模型。**
4. **一个检查卡住或出错，不影响其他检查和收消息。**
5. **同一来源同一时刻只有一个调度者。** 本人手动试运行未在监测的脚本时，复用同一 `Acquire` 分组名额，不登记调度条目，不影响正式监测的退避状态。

## 2. 整体架构

```mermaid
flowchart TB
    CC["插件 CC + 插件授权"] --> R

    subgraph FW["框架"]
        R["衔接层 · bridge<br/>找出有效 CC，生成调度条目"]
        H["调度内核 · bridge/heartbeat<br/>计时、防重入、限流、超时、降频"]
        A["衔接层 · 受理命中<br/>复核 CC → 入箱 → 记已触发"]
        R -->|Sync| H
    end

    subgraph AD["来源 · 实现 TriggerSource"]
        S1["日历、待办<br/>一次查询，匹配多条 CC"]
        S2["脚本<br/>每条 CC 运行一次"]
    end

    H -->|到期| S1 & S2
    S1 & S2 -->|命中| A
    A --> I["事件收件箱 → Dispatcher → Worker → Stand"]

    T["定时 CC（#29）<br/>Once · Cron · Interval"] -->|Sync| H
    H -->|定时 CC 到期 · cron/timer| I
    F1["临时脚本 CC · 本人确认"] -->|与定时 CC 一起 Sync| H
    H -->|Interval| P["单次脚本检查"]
    P -->|首次命中或检查异常 · cron/timer| I
    F2["后续 · 钉钉监听（#94）"] -.->|Wake| H

    classDef fw fill:#fff1bd,stroke:#bb8a19,color:#513a00
    classDef ad fill:#eee5fc,stroke:#9264bc,color:#402264
    classDef old fill:#e2efff,stroke:#5087c8,color:#153d70
    classDef later fill:#f5f6f8,stroke:#8b95a5,stroke-dasharray:5 4,color:#354358
    class R,H,A fw
    class S1,S2 ad
    class CC,T,I old
    class F1,P ad
    class F2 later
```

**例子**：用户有 10 条日历 CC，以及某个脚本插件的 8 条 CC。

- 日历生成 1 个条目。每次到期查询一次日程，逐条匹配 10 条 CC。
- 脚本生成 8 个条目，各自运行、超时和降频。
- 其中两条日历 CC 同时命中时，产生两个事件，由各自的 Stand 处理。

事件入箱之后的链路见[事件收件箱、派发器与处理键](event-pipeline-design.md)。

## 3. 调度内核：`bridge/heartbeat`

### 3.1 接口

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
    MaxBackoff int           // 失败后最多间隔几个周期，0 表示不降频
    Group      string        // 限流分组，空表示不限
    Run        func(ctx context.Context, due time.Time) error
}

func New(groupLimits map[string]int) *Scheduler
func (s *Scheduler) Run(ctx context.Context)              // 阻塞到 ctx 结束
func (s *Scheduler) Sync(owner string, entries []Entry)   // 提交该 owner 的全部条目
func (s *Scheduler) CheckNow(owner, key, rev string) bool // 本人要求当前版本立即检查
func (s *Scheduler) Wake(owner, key string)               // 提前检查一次
func (s *Scheduler) Status() []Status
func (s *Scheduler) StatusFor(owner, key string) Status
```

内核提供 `Every(d)`。定时 CC 在来源侧实现 `Schedule`，支持单次、日历规则和从创建时间起算的固定间隔。

**内核由 Engine 统一持有，所有来源共用一个。** daemon 每次启动时由 `Engine.startHeartbeat` 新建，停止时取消在途的执行并等它退出。创建和发布在 daemon 的生命周期锁里完成，所以迟到的旧 daemon 不会盖掉新的内核。限流分组也在创建内核时统一登记。

来源从 `Engine.heartbeat` 取用，只登记自己的条目，不另建内核，并遵守：

- **能单独停止。** 一停止就用空的 `Sync` 撤销自己的条目，再等其他收尾。登记和撤销用来源自己的同一把锁，登记前在锁里确认 `ctx` 没有取消，否则卡住的登记会在撤销之后又写回去，而内核还在为别的来源运行。
- **启动时先看 `ctx`。** 已经取消就不再碰取到的内核，那可能是下一次运行的。
- **`Status` 返回所有来源的条目**，按 `Owner` 取自己的。查单条时用 `StatusFor`，按同一个调度索引读取，未登记或已撤销时返回零值。检查执行期间没有下一次到期时间。

`Run` 收到的 `ctx` 只在条目被撤销或调度停止时取消。执行时限由 `Run` 自己加：如果时限也放在这个 `ctx` 上，先超时、再撤销时就分不清了。

`Sync` 按 `owner` 整组替换。插件、定时 CC 和消息平台各用一个 `owner`，互不影响。#93 要求的 `Watch` / `Unwatch` 由它表达：条目出现就是登记，消失就是撤销。这样即使漏掉一次变更通知，下次对账也会纠正。现有的 [`syncTargets`](https://github.com/alibaba/cc-stand/blob/f978e87/bridge/message_events.go#L83) 也是这种做法。

### 3.2 行为

| 情况 | 行为 |
|---|---|
| 新条目 | `RunAtStart` 为真时立即执行，否则等到首次到期 |
| 一次执行结束 | **从结束时刻计算下次到期。** 执行期间不会再次到期，错过的时点不补 |
| 规则没变，内容变了 | 保留下次到期时间。若正在降频，清除并立即重试 |
| 规则变了 | 从现在起重新计算到期时间 |
| 条目消失 | 不再执行，取消在途检查 |
| 错过多次，例如电脑休眠 | 只执行一次，不补跑 |
| 系统时间被往回调 | 按新的时间重新计算到期时间 |
| 分组已满 | 等待空位，**拿到空位后才调用 `Run`**，所以等待不占用执行时限 |
| 等待空位时规则变了 | 旧计划的这一次作废，按新规则重新计算 |
| 等待空位时内容变了 | 拿到空位后用新内容执行；换了分组则改等新分组的空位 |
| `CheckNow` | 本人提前触发当前版本，允许跳过退避等待，保留失败计数。未登记、已撤销、版本变化或已派发时返回 false，不追加检查 |
| `Wake` | 执行中则结束后再执行一次；还在等空位时，等到的那次就算；降频期间忽略。之后改了规则仍然有效，因为它表示外部有变化 |

从结束时刻计算，是为了避免慢的一次刚结束又立刻开始。[收消息的循环](https://github.com/alibaba/cc-stand/blob/f978e87/bridge/server.go#L5058)也是这样做的。

**失败降频**：连续失败后，依次间隔 1、2、4、8 个周期，之后保持 8 个。成功一次即恢复，空结果也算成功。用户修改 CC 后立即重试，不用等降频结束。

**计时方式**：单次最多等待 30 秒，醒来后按系统时间判断是否到期。macOS 休眠时 Go 的计时器会暂停，一次等到底会让 09:00 的定时任务明显推迟。

**不响应取消的检查**：Go 无法强制结束协程。条目会一直保持「执行中」，不再重入，也不影响其他条目，开始时间在状态里可见。停止 daemon 时最多等 5 秒，不会卡住退出；对账被插件授权或状态库卡住时也一样，它之后才返回的结果不再生效。

**执行时 panic**：算一次失败。日志只记类型和堆栈，不记 panic 的内容，因为其中可能带有外部数据。

### 3.3 `due` 的用途

`due` 是计划时刻，不是实际执行时刻。插件用不到它，但定时 CC 需要用「CC ID + 计划时刻」去重。

## 4. 衔接层：CC 与调度之间

### 4.1 来源接口

```go
type TriggerSource interface {
    Check(ctx context.Context, now time.Time, watches []TriggerWatch) ([]TriggerHit, error)
}

type TriggerWatch struct {
    CCID      string    // 只作标识，命中时原样带回
    CreatedAt time.Time // 这条 CC 的创建时间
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

**来源需要遵守五条约定：**

1. **返回当前满足条件的全部命中，不用记住上次报过什么。** 重复的由 Engine 去掉。所以来源不需要保存进度，Engine 没收下的命中下次还会再来。
2. **不返回 `CreatedAt` 之前就已经发生的变化。** 例如 CC 创建前已经逾期的待办、已经结束的会议、文档当时的版本，都不算命中。尚未发生的照常提醒：会议 10 分钟后开始，现在才创建「提前 30 分钟提醒」，仍然命中。
3. **同一次变化的 `EntityID` 和 `Occurrence` 保持不变。** 不能用当前时间。`Occurrence` 为空表示同一对象只触发一次。
4. **没有命中返回空列表和 `nil`。** 返回错误只表示检查本身失败，会引起降频。「流水线失败」是命中，不是错误。
5. **响应 `ctx` 取消。** 不调用模型，不执行动作，不直接写收件箱。

可以同时返回部分命中和错误，命中照常受理。

**错误说明**会显示给用户，也会写进日志。来源用 `TriggerError` 给出可以展示的说明，不能包含脚本原始输出、凭据或消息正文。其他错误只显示「检查超时」或「检查失败」。

```go
type TriggerError struct {
    Message string // 给用户看的说明
    Err     error  // 原始错误，不展示
}
```

### 4.2 来源怎样接进来

`TriggerSource` 和 `BindTrigger` 由框架定义，插件一侧实现，框架在需要时调用。`BindTrigger` 根据插件清单返回该触发器的检查方式。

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

`PerCC` 由接入代码决定，插件作者不用关心。同一插件中 `PerCC` 为假的触发器共用一个条目，必须返回相同的 `Binding`，其中 `Source` 使用可比较的类型，例如指针。对账时会检查，不一致则这个共用条目不运行，并在相关 CC 的状态里报错。`BindTrigger` 返回 `false`、没有来源，或缺少周期、超时的，同样不运行并报错。

插件一侧主动调用框架的只有下面几个函数：

```go
func newTriggerScheduler(e *Engine, pm *PluginManager, bind BindTrigger) *triggerScheduler
func (t *triggerScheduler) Run(ctx context.Context)  // 登记并维护条目，阻塞到 ctx 结束
func (t *triggerScheduler) Refresh()                 // CC 或插件变化后调用，立即返回
func (t *triggerScheduler) Status() []TriggerStatus  // 每条 CC 的检查状态

type TriggerStatus struct {
    CCID         string
    CheckingFrom time.Time // 正在执行的这次检查的开始时间，零值表示没有在执行
    LastSuccess  time.Time // 零值表示还没有成功过
    NextCheck    time.Time // 执行期间为零值
    LastError    string    // 检查失败的原因，已脱敏，检查成功后清空
    BackingOff   bool
    PendingHits  int       // 超出单次上限、等待受理的命中数
    FailedHits   int       // 重试后仍然没能交给 Stand 的命中数
    LastHitError string    // 最近一次交付失败的原因，已脱敏
}
```

`Refresh` 只通知框架重新对账，多次调用会合并。漏掉一次也会由每分钟的对账补上。共用一个条目的多条 CC，检查时间和 `LastError` 相同，命中数和 `LastHitError` 各自统计。

检查超时后仍不返回时，`CheckingFrom` 保持不变，界面据此提示「已经执行了多久」。

### 4.3 生成条目

`Run` 启动后、收到 `Refresh` 时，以及每分钟，衔接层执行一次对账：

1. 读取启用的插件 CC，用 `AuthorizeTrigger` 检查插件状态、权限和 Stand 白名单。
2. 按 `PerCC` 归组，生成条目。键为 `<插件 ID>` 或 `<插件 ID>/<CC ID>`。
3. `Rev` 取组内各 CC 的 ID、`Source`、`When` 和 `StandID`。
4. 调用 `Sync`。读取失败时保留上次的条目，不当作「全部删除」。

到期执行时重新读取有效 CC，所以暂停或撤权后不会再检查。

### 4.4 受理命中

检查返回后，逐条处理：

1. `CCID` 必须属于本次检查，`EntityID` 不能为空，否则丢弃并记日志。
2. 已触发过的跳过。去重键为 `CC ID | 插件:触发器 | EntityID | Occurrence`，各段里的分隔符会转义。
3. 再次授权。插件已停用或撤权则丢弃。授权要读插件目录和状态库，不能放进下一步的事务。
4. **在同一个事务里复核 CC 并写入事件。** CC 已停用或删除，`Source`、`When`、`StandID` 与检查前不同，或者调度已经停止，就丢弃，由下次检查按新的配置来。只改 Prompt、边界等不影响这次结果，开轮次时用最新的；否则提醒窗口过了就再也不会触发。事件为 `plugin/proactive`，`source_key` 是去重键，正文只放 `Context`，不拼接 CC 的 Prompt。
5. **按事件状态决定是否记「已触发」**，新提交和重复提交规则相同：

| 事件状态 | 做法 |
|---|---|
| `done`，已开轮次 | 记「已触发」 |
| `done`，但处理方丢弃了（结果以 `dropped:` 开头） | 不记。下次检查重新交付，否则插件恢复后也不会再处理 |
| `pending` | 立即交付。如果启动重放正在交付它，不改动也不记，下次检查再看。处理方报告暂时性故障（`dispatch.ErrDeferred`）时也留在这个状态，不计次数 |
| `failed` | 不记。下次检查重新交付 |

重新交付沿用原来那一行，事件 ID 不变，处理方按它查找已有轮次，不会开出第二轮。交付前先用 `Dispatcher.DispatchUpdated` 占住那一行，再换成现在的内容：CC 可能已经改交给别的 Stand。占住期间启动重放不会同时处理它。如果轮次其实已经开出，只是没来得及记结果，就保持原来的归属和内容，直接记「已触发」。

**对处理方的要求**：启动重放可能先于检查交付旧事件。处理方发现 CC 现在的 Stand 与事件里的不同，应当返回 `dropped:` 丢弃，由下次检查用新内容交付；否则旧正文会交给新的 Stand。

同一条命中连同首次最多交付 3 次。仍然失败就停止，计入 `FailedHits` 并显示原因。没能写入收件箱的不计次数。次数只记在内存里，重启或修改这条 CC 后重新计数；来源暂时不报告这条命中时，次数保留，超过 7 天没有报告才清除。处理方丢弃也算一次。检查只完成一部分时，没看到的失败和积压照旧显示。

daemon 停止或条目撤销后才返回的命中全部丢弃。检查超时但已返回部分命中的，照常受理；超过时限才返回的，即使没有报错也算超时。

### 4.5 单次命中上限

每条命中都会开一个轮次，至少调用一次模型。脚本漏写条件，可能一次返回几百条不同的命中，去重挡不住。

**因此每条 CC 每次检查最多受理 10 条命中。** 已触发过的不占名额，重新交付的占名额。

超出的部分不记为已触发，下次检查继续受理。来源会重复返回仍然有效的命中，因此不需要另外保存。若等待期间窗口已过，这些命中不再触发。

界面提示「本次命中较多，还有 N 条等待处理」，用户可以先暂停这条 CC。

## 5. 插件来源

### 5.1 检查周期

在插件清单中声明 `runtime.interval_sec`，整数，10～3600，缺省 60。只有插件一级，触发器和 CC 不能单独设置。

```yaml
runtime:
  kind: cli
  interval_sec: 120
```

### 5.2 各来源的运行方式

| 来源 | `PerCC` | 超时 | 分组 |
|---|---|---|---|
| 日历 | 否 | 30 秒 | 不限 |
| 待办 | 否 | 30 秒 | 不限 |
| 脚本 | 是 | 清单声明，缺省 10 秒，最多 30 秒 | `script`，同时最多 4 个 |

内置检查不占脚本的名额，慢脚本不会拖住日历。

### 5.3 脚本协议

脚本每次只检查一条 CC，不常驻。输入包含触发器、参数、CC 的创建时间和当前时间，不包含 Stand ID。超时后结束它启动的所有进程。

| 输出 | 含义 |
|---|---|
| `{"events":[...]}` | 命中列表。`entity_id` 必填，`occurrence_time` 可省略 |
| `{"events":[]}` | 没有命中，算成功 |
| 缺少 `events` 字段，例如 `{}` | 格式错误，多半是字段名写错了 |
| 超过 64 KiB | 报「输出过长」，不截断后再解析 |

### 5.4 状态展示

`GET /api/plugins/watches` 返回 `Status()` 的内容，让用户知道一条 CC 为什么没有触发。错误信息不含脚本原始输出和凭据。

## 6. 其他来源如何接入

| 来源 | 做法 | 需要改内核吗 |
|---|---|---|
| 定时 CC（[#29](https://github.com/alibaba/cc-stand/issues/29)） | 每条 CC 一个条目，支持 Once、Cron 和 Interval。到点直接提交事件，不经过 `TriggerSource`。迟到和重启行为见[定时 CC 设计](timer-cc-design.md#错过跳过与失败) | 不改 |
| [Agent 临时脚本 CC](script-cc-design.md) | 每条一项，和普通定时 CC 一起登记。复用插件脚本的并发组和进程管理，命中后由 Stand 按定时 CC 权限处理 | 不改 |
| Stand 一次性自唤醒（[接力设计](stand-continuation-design.md)） | 整个机制两个条目：每秒领取到期的等待，每 5 秒重试暂时失败的接力。每个等待不单独登记，到期时间、取消和去重仍由事件收件箱负责。接入时同时移除 daemon 里现有的计时循环 | 不改 |
| 钉钉（[#94](https://github.com/alibaba/cc-stand/issues/94)） | 拉取注册为条目。常驻监听收到消息后只调用 `Wake`，拉取、游标和入箱仍由拉取一侧负责 | 不改 |

钉钉监听目前就是[只写提示，由 `PollOnce` 统一拉取](https://github.com/alibaba/cc-stand/blob/f978e87/bridge/message_events.go#L46)，`Wake` 延续这个做法。消息先入箱再匹配 CC，因此不使用 `TriggerSource`。

**不在本设计内**：定时任务迁移、一段时间内的触发次数限制、CC 过期、临时脚本的授权、CC 级周期、多账号。

## 7. 状态归属与失败模式

| 状态 | 归属 | 重启后 |
|---|---|---|
| CC、插件授权 | 现有 Store 和插件清单 | 不变 |
| 调度条目、到期时间、降频、交付次数、检查状态 | 内存 | 重新生成，立即检查一次 |
| 已触发记录 | `plugin_trigger_runs` | 不变 |
| 事件 | 事件收件箱 | 按现有规则重放 6 小时内未结束的事件 |

| 失败 | 结果 |
|---|---|
| 检查出错或超时 | 只影响这个条目，按失败降频，原因可见 |
| 检查一直不返回 | 不再重入，`CheckingFrom` 可见 |
| 入箱失败 | 没有记录已触发，下次检查重试，不计入来源失败 |
| 入箱后、开轮次前退出 | 重启后重放，处理方会再次核对 CC 和授权 |
| 处理方报错 | 事件记为 `failed`，下次检查重新交付，最多 3 次，仍失败则在状态里显示 |
| 处理方丢弃事件，例如插件恰好被停用 | 不记已触发，下次检查重新交付，计入次数 |
| 开轮次后、记录前退出 | 下次提交发现事件已是 `done`，或轮次已经开出，补记已触发 |
| 停机期间窗口已过 | 不补触发，需写入用户文档 |

## 8. 取舍

- **去重和入箱不放在同一个事务。** 先入箱、后记已触发，中间退出由收件箱的唯一键兜底，不需要改表。代价是一种极端情况：交付完成后、记录之前退出，并且超过事件的 7 天保留期才再次检查，而来源仍在报告同一条变化，这时会重复触发一次。
- **重试由下次检查驱动，不另设重试队列。** 代价是来源不再报告这条变化时，不会继续重试。
- **不保存检查游标。** 现有来源都能重复返回窗口内的命中。以后有来源必须增量读取时，进度由 Engine 保存，并且在事件入箱之后才推进。
- **周期下限只在插件清单校验。** 内核不限制，因为收消息的间隔可以短到 1 秒。
- **单次上限不能阻止脚本持续产生新命中。** 它只保证用户有机会发现并暂停，长时间的限制需要另外设计。

## 9. 验证要点

框架用假来源验证：

- 一个检查永不返回时，其他条目按时执行，该条目不重入，开始时间可见，daemon 能正常停止。
- 执行时间超过一个周期时，从结束时刻起再等一个完整周期。
- 连续失败按 1、2、4、8 个周期执行，修改 CC 后立即重试。
- 等待名额的时间不计入超时。等待期间改了周期，不再执行旧计划。
- 增减 CC 不影响同组其他 CC 的检查时间。读取失败不会清空条目。`Binding` 不一致时不运行并报错。
- 检查期间，以及复核授权被卡住期间，暂停、改条件、换 Stand、撤权或停止，命中都不入箱；先超时再撤销也一样。只改 Prompt 不影响命中。
- 上个进程留下的事件：检查先到时使用当前的目标和内容；重放正在处理时不改动；轮次已经开出时保持原归属。每种情况都只有一轮。
- 被处理方丢弃的命中，恢复后能再次交付，次数有上限。
- 插件授权卡住时，停止仍在 5 秒内完成。
- 在入箱后、记录前中断，不丢失也不重复。
- 处理方报错一次后恢复，下次检查开出且只开出一轮。一直报错时交付 3 次后停止，状态里可见；来源时有时无地报告也不会重新计数。
- 一次返回 25 条命中，三次检查依次受理 10、10、5 条。
- 用假的一次性计划验证 `due`，内核不需要修改。
- 边界脚本保证 `bridge/heartbeat` 不依赖 `bridge`、配置、平台和 Agent。
- 两个来源共用一个内核时，一个停止不影响另一个。daemon 重启后换成新的内核。

接入真实来源后，验证从检查到 Stand 处理的全程：

- 10 条日历 CC 每次只查询一次。日历报错不影响待办。
- 8 条脚本 CC 各自运行，4 个慢脚本占满名额时，日历和收消息不受影响。
- 新建「待办逾期」CC 时，之前已经逾期的待办不触发。
- 重启前后把 CC 从一个 Stand 换给另一个，无论重放和检查谁先到，都只开一轮，目标和正文一致。
- 缺省 60 秒，声明 120 秒后按 120 秒检查。`{"events":[]}` 不降频，`{}` 和超长输出分别报错。
- 停用插件后不再检查。
- 轮次由触发 CC 的 Stand 处理，受该 CC 的边界约束。

涉及真实模型和真实账号的部分，按[智能体交互验证规范](agent-interaction-verification.md)执行。
