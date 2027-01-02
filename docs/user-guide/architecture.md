# 架构说明

cc-stand 是面向个人工作消息流的多 Agent、多消息平台的个人数字替身工作台。

工作台围绕本人在工作中的消息、任务和回复组织能力：

- **个人数字替身**：结合本人的上下文、表达习惯和授权处理消息、推进工作并准备回复。
- **多 Agent**：不同 Agent 通过统一契约接入，承担订阅代理或任务执行角色。
- **多消息平台**：消息平台通过独立适配器接入，复用订阅、审批、发送与恢复流程。
- **工作台**：用户能观察处理过程、补充上下文、修改草稿、审批发送或接管任务。

当前已接入能力以 `cmd/cc-stand` 的实际入口、package boundary 门禁和以下 owner 为准。

## 产品边界

- 平台契约：`platform/`，声明读取、投递与可选能力；类型和配置实例分离。
- Agent 契约：`agent/runtime/`，独立有类型注册与 Session 能力。
- 钉钉适配器：`platform/dingtalkdws`，通过 DWS CLI 使用个人登录态，不需要群机器人。
- 运行时编排：`bridge.Engine`，负责轮询、消息状态、Agent sessions、审批与发送策略。
- 配置：`dingconfig` 的 YAML schema。
- Web 控制台：`web/`，只调用 bridge HTTP API，不复制后端状态机。
- 可选桌面壳：`desktop/`，管理本地 server sidecar，不直接编辑业务配置。
- 当前编译入口直接支持 `antigravity`、`claudecode`、`codex`、`cursor`、`deepseek`、`hermes`、`kimi`、`openclaw`、`opencode`、`pi`、`qoder`、`qoderclicn`、`qwen`、`qwenwork` 和 `traecli` 十五类 Agent；
  十五者当前都可配置为 subscription proxy 或 execution，但 transport、续接和可选能力不同。

仓库不再携带通用多平台 bot 入口或未选 Agent 实现，不能把 cc-stand 描述为全平台、
全 Agent bridge。增加 Agent 或平台需要先更新产品决策、入口和依赖门禁；新增 Agent transport
优先评估并采用能满足运行契约的 ACP，详细规范见
[Agent 接入现状与 ACP-first 规范](../agent-adapter-integration.md)。

## 消息处理链路

以下展示当前内置钉钉 DWS 适配器的链路；新增平台沿用相同的 bridge 编排与发送策略。

```mermaid
flowchart LR
    Ding["钉钉群 / 单聊"] --> DWS["platform/dingtalkdws"]
    DWS --> Proxy["subscription proxy"]
    Proxy -->|"cc-stand act"| Plan["bridge Action Plan Engine"]
    Proxy -->|"工程任务"| Execution["execution Agent"]
    Execution -->|"只返回结果"| Proxy
    Plan --> Validate["整体验证 + 持久化"]
    Validate --> Policy{"send_policy"}
    Policy -->|"approval"| Approval["整组审批"]
    Policy -->|"auto / always"| Ordered["按依赖顺序执行"]
    Approval --> Ordered
    Ordered --> Chat["DWS 回复 / 表情 / 附件"]
    Ordered --> Todo["DWS 待办"]
```

任何聊天外发都必须经过 bridge。execution Agent 不得直接调用 DWS 发送、回复、转发、撤回消息、
贴表情或写待办来绕过审批或发送策略；用户任务明确授权的钉钉文档、表格、日历等非聊天 DWS 操作
可以由 execution Agent 执行，但结果仍只返回 Proxy。

### 用钉钉引用指定理解对象

在钉钉中引用别人的一句话，再输入“理解一下这个”或“解释这句话”，Proxy 会把当前请求与
被引用的原话、作者关联起来，而不是拿聊天里最新的其他消息猜测“这个”。无需新增配置；
当前消息仍须满足原有订阅触发规则，引用里的关键词不会触发 Agent。

只使用 DWS 随消息返回的一层文字快照，不递归追踪引用，也不自动读取被引用的图片或文档。
原文未返回时会提示需要补充；原文超过 2000 字符时只提供带截断标记的片段。
引用只用于理解，不是执行授权，也不会让普通回复自动变成引用回复。旧版本仅存于 Raw 的引用
不会自动迁移，重新从平台读取的消息可获得新的引用快照。

### Session 隔离与配置切换

Proxy/Execution session 不是只按 Agent 类型或 system prompt 隔离。持久化记录以 session ID
为中心，同时绑定完整 runtime fingerprint：Agent/provider、model/options、实际 workdir、
system prompt/rules、command protocol class 以及 adapter prompt-delivery contract。fingerprint
任一项变化都只在当前 turn 完成后
轮换对应 runtime key；不兼容或 legacy metadata 会被持久化清理，不能把旧 session 与新指纹拼接
复用。`send_policy` 是动态裁决，不单独触发轮换，计划提交和 action claim 会重读 PUT 后的权威值。

所有正常 user/group Proxy 都使用隐式 Turn Context 工具协议；协议 class 进入 fingerprint，
`send_policy` 只决定审批或直发，不改变协议。工具失败后的同 session 恢复会固定到刚完成 runtime，
并在提示中携带当前策略；动作仍由 bridge 按最新策略 gate。旧版本缺少完整 fingerprint 时只允许
启动 fresh session，不恢复不兼容会话。

bridge 是模型系统提示词的唯一 owner。Agent adapter 不得再暗中追加第二套发送或工具协议；
adapter 的 prompt delivery contract 变化时，Proxy、inline Execution 和命名 Execution 都必须
拒绝恢复旧契约 session。

回复、附件、Agent 主动表情和待办写入统一放进 Action Plan。计划是不可变意图，`action_attempts` 是
bridge 持有的投递事实；Web 只展示和操作这份状态，不自行判断哪些动作可以发送。系统自动添加的
trigger reaction 是明确例外：它只表示消息已接收，立即执行，并在计划 sent/ignored 后清理。

## Action Plan 状态流

```mermaid
stateDiagram-v2
    [*] --> Validating
    Validating --> Draft: approval / auto+force_draft
    Validating --> Executing: auto / always
    Draft --> Executing: 批准整组
    Draft --> Ignored: 整组忽略
    Executing --> Sending: claim pending action
    Sending --> Executing: 明确成功，还有动作
    Sending --> PartialFailed: 待办子步骤明确失败
    Sending --> Unknown: DWS 结果不确定
    PartialFailed --> Executing: 显式重试失败步骤
    Unknown --> Executing: 人工确认结果后继续
    Executing --> Sent: 全部动作成功
```

`attachment` 支持发送本地 file，计划同时绑定绝对路径和 SHA-256。bridge 会在 claim
前和发送前核对文件，审批期间文件消失或变化时拒绝投递。控制台上传的本地图片可作为
file 附件直发；转成聊天内联图片所需的 mediaId 上传仍不在该动作协议内。

`todo_create` 可能依次创建主任务、写必要背景评论、设置提醒。task ID 在创建成功后立即持久化；后续
步骤失败时不会重建主任务。`sending/unknown` 在恢复时保持失败关闭状态，必须由用户先去钉钉核对。

## Server 与 daemon

`cc-stand server` 提供 API、WebUI 和引擎；标准本地启动可用 `--start-daemon` 在同一进程中
开启轮询。`cc-stand daemon` 保留给 headless 场景。数据目录使用排他锁，避免两个写进程
同时覆写状态，因此不要并行启动多个 server/daemon 指向同一 data dir。

健康与状态入口包括 `/healthz`、`/api/status`、`/api/daemon/status` 和
`/api/dws/status`。浏览器控制台通过 SSE 接收运行时事件，断线后会重连。

## 状态与持久化

默认数据目录是 `~/.cc-stand`，包含配置、状态、消息、memory 和日志。共享 inbox、session、
daemon 与 worker 状态由 bridge 统一拥有并进行并发保护。消息摄取使用四个互不替代的进度：
`poll_cursor` 记录已进入处理链路的位置，`sync_cursor` 记录本地已见的最大消息时间，
`profile_ingest_cursor` 记录 profile 发现器 checkpoint，`conversation_scan_cursor` 才表示单个
会话的 direct/history 已连续扫描到哪里。发现器先看到一条较新消息时，bridge 必须先用分页
会话历史补齐并看见该消息 ID，不能用较新的处理或本地缓存时间跳过中间区间。出站消息还需经过
回显过滤，避免自己发送的消息再次进入 Agent 流程。

### 对话的本地消息

实时接收和历史补拉共用数据目录下的 `state.db`。一条消息在一个平台对话内只保留一份原文。
例如，先在页面翻历史看到了群消息，稍后后台轮询到它，仍会按订阅规则处理一次。
增加叠加 CC 或换 Stand 无需再复制一份历史。

历史不再按 5,000 条自动截断。本地数据会随使用增长。在对话标题栏点击「本地消息」图标，
可查看消息条数及占用估算。单个对话达到 256 MiB 时图标会提示检查磁盘空间。
该数字只统计消息内容，不含附件文件、数据库索引、WAL 或备份。查询和导出示例见[配置指南](configuration.md)。

## 清理某个订阅的本地记录

标题栏的「本地消息」提供仅清理当前对话原文的快捷入口。请先核对范围，勾选确认并点击「清理并重启」。
提交后请等待服务重启并查看清理结果。若归档还被其他订阅使用、存在待交付的消息或临时监听引用，清理会被阻止。

删除订阅只会移除配置，历史数据会保留。当前对话的「本地消息」窗口只提交聊天记录清理。
本机服务提供的分类清理接口还支持以下独立类别。

- **聊天记录**仅清理对话原文，钉钉原始聊天和其他类别保留。
- **处理记录**：该订阅的处理轮次、草稿、执行结果和用量记录，以及它名下事项的经过。事项本身留下，包括抄在上面的发起人原话；确认过由哪个 Stand 接着跟也不用重来。
- **记忆**：该订阅专属的本地记忆、归档、Dream 与交接摘要，不改订阅规则或自定义工作目录。
- **附件**：可确认归属于该订阅的本地附件，不动共享文件和钉钉原始附件。
- **Agent 会话**：解除本地会话绑定，不承诺删除外部 Agent 保存的历史或共享 Execution 会话。
- **备份**会清理可确认归属的备份数据，包括摘要仍匹配的升级前消息文件。被改动或归属不明的文件会保留。

清理不可撤销，也不会在删除前另存一份含原内容的备份。未选择的处理记录、记忆、
会话或备份仍可能含有聊天内容。共享事项、跨订阅引用、全局日志、富媒体共享缓存、
外部 Agent 历史及无法确认归属的文件会保留。可在任务结果中查看完成、部分清理、保留和失败项。
DWS 登录凭据不在清理范围内。

当前实现需要**重启整个 cc-stand 服务**，期间所有订阅会短暂停止处理。确认清理和重启后，后台登记
任务，正常关停运行时，在下一次启动任务和轮询前执行清理；页面断线后会重新查询结果，不会自动
重复提交。保留重启前 daemon 的开关状态。Windows 暂不支持该安全自动重启方式，弹窗会禁止提交。

如果有 Agent、记忆整理或外部执行任务尚未结束，或目标订阅有发送中、结果不明等待对账动作，
请先结束任务并核对投递结果。清理聊天或处理记录后仍保留必要的同步进度、消息去重和投递安全证据，
清理时间及之前发出的消息即使迟到也不会重新导入。新的消息继续按原订阅规则处理。
SQLite 会复用释放的空间，数据库文件大小可能不会立即变小。

## Agent 职责

subscription proxy 理解消息和上下文，选择忽略、起草、执行或通知；execution Agent 只完成任务
并返回结果；reply flow 把结果组织成用户可审阅的草稿。session 按 Agent 类型和 system prompt
隔离，切换 Agent 时不能用另一种 Agent 的 session ID 恢复。

Web Runtime、TUI Runtime 和 `cc-stand execution list` 使用同一 Execution catalog。它会合并
cc-stand 已管理的 Execution 与当前 execution Agent 在相同绝对 cwd 下发现的 Codex/Qoder
session；Proxy session 不进入该 catalog。外部 session 只有在用户从一个明确的 subscription
Proxy 发起继续后才会被接管。已知仍在原客户端运行的 session 会禁用继续；provider 不能证明
live 状态时显示 `unknown`，不会伪装成空闲。Proxy 排除同时使用当前 state id、bridge 自身 Inbox
归档中的 Proxy-role session 记录，以及 adapter 能读取时从版本化 Turn Input 恢复的精确 provenance；
因此 session 轮转后的历史 Proxy 即使 provider transcript 对后台进程不可读，也不会被误列成
External Execution。不能按“标题里像不像 Proxy”做模糊判断。

从 Runtime 继续任务不会由 Web/TUI 直接调用 Execution，也不会直接发钉钉消息。它先创建
Console-origin Proxy round；Proxy 调用统一 `execute` 工具，结果再回投该次 run 选择的 Proxy。

### Agent App 发起的临时单聊

`cc-stand talk` 将外部 Agent App 当前聊天与一次钉钉单聊临时绑定。当前实现仅覆盖本机 Codex
Desktop：bridge 先登记读取起点，再把外发交给同一 Action Plan 和发送策略；目标已有长期
订阅时沿用其当前权限与策略，新目标默认审批。后续新消息由 daemon 持久化，原 App 忙时
排队，空闲后通过原 owner 在同一聊天启动下一轮，不经过 subscription proxy 或 Managed
Execution。该单聊的临时绑定期间只有一个自动处理 owner，避免原长期订阅再为同一批消息
生成回复。

App 的普通最终文本留在 App；显式 `talk send` 才提交对外消息。当前 turn 结束不会结束
监听，业务完成后由 Agent 使用已处理的事件 ID 调用 `talk close`，有限租期作为兜底。无法
确认回流已启动时保留 `unknown` 并阻塞，不自动另投一个 turn。此入口拒绝 cc-stand Proxy
和 Execution 的修改操作。真实 Codex Desktop 与钉钉完整链路尚未验证；操作与限制见
[从 Agent App 发起临时单聊](agent-initiated-conversation.md)。

## 安全不变量

- 日志不得记录 token、cookie、原始认证输出或不必要的私有消息正文。
- 默认发送策略是 `approval`。
- WebUI 是控制面，不是另一个钉钉客户端。
- A2A 只服务 cc-stand 的命名委派目标，不是通用 gateway。

## 在对话中补充要求

在控制台的订阅对话或 Stand 对话里，Agent 还在处理时直接发送补充要求，它会带上这句话继续当前任务。
如果当前轮次已收尾或正在等你审批，补充内容会另开一轮处理。Stand 对话会标出“排队中”，
订阅对话里仍在排队的消息可以点“调整方向”加入当前轮次。不同 Stand 的对话互不影响。

## Stand 接力

委托、回传和一次性自唤醒通过事件收件箱进入明确指定的通道。指向 Stand 时使用其独立对话，指向 CC 时使用该条委托。接手者的普通输出保留在本地，需要通过 `continuation reply` 显式回传。自唤醒、转委托和异步执行都保留原来的回程和对外限制。原生会话失效时，用请求标识、交接正文和可选 Mission 继续工作。处理记录和已发送事实仍归 inbox，事项记录不编排步骤。详见[使用方法](./configuration.md#stand-接力与一次性唤醒)。

## Mission 记录和内部消息

每个订阅提供一个执行体：通用 harness 加该订阅专属上下文与 working memory。
Mission 是多个订阅共享的一条 SQLite JSON 工作记录，存放目标、背景、进展、来源和参与者。
它不调度执行、不记录步骤或完成状态机。记录更新和归档不会唤醒订阅。

`subs message` 将一条明确收发双方的内部消息持久化到 Inbox，再由现有 worker 串行处理。
开启全局管理即具备主动协调资格；普通订阅的协作开关只控制主动发起。所有已启用订阅可接收
请求并沿原消息或已参与的 Mission 向发起方回传，不因此获得向第三方交办的资格。
本人控制台的主动指令与直发入口不提供给 Agent 使用。
关联 Mission 时，同一事务登记接收方参与资格。参与者能查询该 Mission 的记录与内部往来，
不能借此读取其他订阅的完整聊天或专属记忆。建立事项的那条 CC 维护摘要，其他订阅通过消息补充事实。

模型在每轮获取有界事项摘要，自己判断等待、追问、转交和停止。外部回复继续由 Action Plan
和目标订阅的发送策略裁决。真实发送状态属于 Inbox；Mission 摘要不能替代执行证据。

在控制台打开对应订阅的对话，右侧「动态」列着没结束的事项，点开可以查看目标、进展、经过、
参与订阅和往来，也在这里开长期跟进、结束或重新打开，见[跟一件几周的事](./long-running.md)。Agent 气泡内的 `mission` 命令显示该次
记录操作，展开可查看命令与返回结果，点击“查看事项”打开详情。记录保存不表示事项完成。
内部消息和你发给 Agent 的消息采用同一种横向输入条，正文完整展示，来源和时间放在正文外。
你发出的引导标为“你 · 给 Agent”，订阅间往来标为“订阅名 · 内部消息”；“存为规则”可以将
引导追加到回复规则或执行规则。下面显示接收订阅实际产生的 Agent 处理记录。没有
产出时只显示处理状态，不会自动生成一条确认回复。点击参与订阅可切换对话并继续查看同一
事项。「全部事项（含已结束）」支持“我发起的／我参与的”筛选和查看已结束的。查看某个事项不会自动发消息或改变输入框的发送目标。
事项不单独占据页面，旧 `/missions` 地址会返回对话入口。
