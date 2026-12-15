# cc-stand 理想 WebUI 控制面草图

目标：WebUI 是“我的控制面”，不是钉钉聊天界面。钉钉里的对方只看到我最终发出的消息；WebUI 负责观察订阅消息、Subscription Proxy 的判断、Execution Session 的过程，以及在发送前干预。

参考示意图：

![cc-stand WebUI control plane v2](assets/cc-stand-webui-control-plane-v2.png)

代理层配置归属示意图：

![cc-stand proxy config placement](assets/cc-stand-proxy-config-placement.png)

## 设计原则

- 操作型控制台，不做 landing page。
- 第一屏直接进入可用工作台：订阅、消息上下文、执行状态、干预/审批。
- 产品模型分两层：主页面是 Linear / Slack 式 ChatOps inbox；控制页面是 Cursor / Claude Code 式 runtime debugger。
- 视觉密度接近 IDE/运维台：信息紧凑、状态清晰、少装饰。
- 以“一个订阅一个长会话”为主线：同一订阅的消息、proxy 决策、execution 事件应该聚合展示，而不是每条消息散落成互不相关的执行流。
- 发送与执行隔离：Execution Session 不感知 DWS 发送能力；发送只由 Subscription Proxy/后端发送层负责。
- Subscription Session 有权跳过 Execution Session：日常对话可以只润色或直接回复，不需要进入执行。

## 双页面产品模型

### 主页面：Linear / Slack 式控制台

主页面负责“我和订阅对象的关系”。它是默认入口，核心体验是 ChatOps inbox。

职责：
- 看一个人/群的完整消息上下文。
- 在同一条 timeline 中处理待审批、待回复、待执行消息。
- 只暴露足够做决策的信息：Agent 建议、原因、草稿、关键状态。
- 保留轻量 inspector，但不把 tool call、raw JSON、长日志塞满主视图。

主页面应该像：
- Slack channel/thread 的对话连续性。
- Linear inbox 的待办处理效率。
- 少量状态芯片和清晰动作按钮。

主页面不应该像：
- 普通 IM 客户端。这里不是给对方聊天，是给我控制代理。
- 纯日志页。执行细节应可钻取，但不抢主流程。

### 控制页面：Cursor / Claude Code 式执行台

控制页面负责“这个 session 正在怎么跑”。它是 runtime debugger，用来观察和干预 Subscription Proxy 与 Execution Session。

职责：
- 按 `subscription_id` 聚合 proxy/execution event；底层 agent `session_id` 是恢复点和历史元数据。
- 展示 tool call、tool input/output、错误、token、done 状态。
- 允许追加临时指令、重跑、查看 raw decision JSON。
- 从主页面某条待审批或执行中消息进入，也能返回同一个订阅 timeline。

控制页面应该像：
- Claude Code 的 event stream。
- Cursor agent 面板。
- 可过滤、可展开、可定位错误的执行调试器。

控制页面不应该像：
- 第二个聊天页面。它关注执行，不关注聊天美观。
- 单条 inbox item 详情页。它必须按 session 聚合，不应把同一长会话打散。

## 主信息架构

```mermaid
flowchart LR
  Ding["钉钉消息\n用户/群"] --> Sub["Subscription Session\n订阅代理"]
  Console["Web 控制面\n观察/干预/审批"] <--> Sub
  Sub -->|需要执行| Exec["Execution Session\n长会话执行线程"]
  Exec -->|结果| Sub
  Sub -->|按发送策略| Send["DWS Send Layer\n发送隔离层"]
  Send --> Ding
```

## 主页面结构

```text
┌──────────────────────────────────────────────────────────────────────────────┐
│ Header: cc-stand / 当前状态 / DWS 登录态 / daemon 状态 / 全局搜索          │
├───────────────┬───────────────────────────────────┬──────────────────────────┤
│ Sidebar       │ Conversation Timeline             │ Control Inspector        │
│               │                                   │                          │
│ 状态筛选       │ 订阅：庄潮丰(墨陌)                 │ Subscription Session     │
│ - 全部         │ 代理模式：转译隐藏来源              │ - 当前 proxy 状态         │
│ - 待审批       │ 发送策略：审批后发送                │ - 决策 JSON              │
│ - 执行中       │                                   │ - 是否跳过执行           │
│ - 失败         │ ── 历史上下文 ──                   │                          │
│ - 已发送       │ 左侧：对方消息                     │ Execution Session        │
│ - 无需回复     │ 右侧：我已发送消息                  │ - session id             │
│ 订阅           │ ── 待审批 ──                       │ - tool/event stream      │
│ - 墨陌单聊  3  │ 待审批卡片：Agent 建议              │ - token/error            │
│ - 效果组    1  │ 操作：回复 / 无需回复 / 查看执行     │                          │
│ + 添加订阅     │                                   │                          │
│ 系统           │                                   │ Composer                 │
│ - 设置         │                                   │ - 临时指令               │
│ - 日志         │                                   │ - 编辑草稿               │
│               │                                   │ - 批准发送               │
└───────────────┴───────────────────────────────────┴──────────────────────────┘
```

从主页面进入控制页面：
- 点击待审批消息上的“查看执行”。
- 点击右侧 inspector 的 session id。
- 点击失败状态、tool error、重跑后的运行中状态。

从控制页面回到主页面：
- 顶部“回到对话”。
- event 关联消息上的“查看上下文”。
- 浏览器后退应保持订阅和滚动位置。

## 左侧：订阅导航

目标：快速定位“哪个人/群现在需要我看”。

内容：
- 工作台
- 状态筛选：全部、待审批、执行中、失败、已发送、无需回复
- 发送策略筛选：全部、请求批准（approval）、替我审批（auto）、完全自动（always），按订阅 `send_policy` 收窄订阅列表与中间消息卡片区，与状态筛选 AND 组合。工作台仅在主工具栏展示一组策略选项；进入订阅详情后，侧栏使用紧凑下拉框提供相同筛选。
- 订阅列表
- 添加订阅
- 设置/诊断

订阅项字段：
- 名称：`庄潮丰(墨陌)`
- 类型：单聊/群聊
- 模式：透明/转译带来源/转译隐藏来源
- 状态：启用、暂停、DWS 未登录、配置错误
- 发送策略：审批后发送、自动发送
- badge：待审批数
- 小型活动指示：最近 1 分钟内有事件时高亮

添加订阅：
- 搜人：输入花名/工号，调用 `/api/search/person`
- 搜群：输入群名，调用 `/api/search/group`
- 不要求用户手写 `id`、`target_open_id`、`openConversationId`
- 选择结果后进入二步确认：名称、模式、发送策略、基础规则

## 中间：Conversation Timeline

目标：像聊天一样读上下文，但不是复制钉钉。这里要把“历史消息”和“待审批/执行中消息”合并成一条可读时间线。

布局：
- 对方消息在左，我的消息在右。
- 历史消息正常气泡。
- 待审批消息是增强气泡，带 Agent 建议、草稿和操作按钮。
- 消息顺序严格按时间升序。
- 同一订阅下所有消息在同一 timeline，不要每条消息跳到一个新页面。

待审批消息卡片：

```text
┌──────────────────────────────────────────────┐
│ 墨陌MoBAi  11:01                            │
│ 机器人发的？                                │
├──────────────────────────────────────────────┤
│ Agent 建议：通知主人                         │
│ 理由：对方询问消息来源，需要人工确认          │
│ 草稿：是我这边在测 cc-stand 链路            │
├──────────────────────────────────────────────┤
│ [回复] [无需回复] [查看执行] [临时指令]       │
└──────────────────────────────────────────────┘
```

## 右侧：Control Inspector

目标：看清 proxy 和 execution 各自在干什么，并能干预。

右侧不是配置表单优先，而是状态优先：

1. Subscription Session
   - 代理模式：透明裸传、转译带来源、转译隐藏来源
   - 发送策略：审批后发送、自动发送
   - 当前规则
   - 最近一次 proxy prompt 摘要
   - 决策 JSON
   - 是否跳过 execution

2. Execution Session
   - session id
   - 当前工作目录
   - 状态：idle/running/waiting/failed
   - tool/event stream
   - 最后错误

3. Composer
   - 临时指令：发给 Subscription Session，用来影响当前处理
   - 草稿编辑：改写最终要发给钉钉的内容
   - 发送按钮：批准发送/改写并发送
   - 发送策略：修改 `send_policy`

## 代理层配置归属

代理层配置不要藏在全局设置，也不要放到控制页面的 runtime debugger 里。它应该贴着当前订阅和当前对话，放在主页面右侧 `Subscription Session` inspector 中。

| 配置 | UI 位置 | 作用范围 |
| --- | --- | --- |
| 代理模式 `mode` | 主页面右侧 `Subscription Session` | 当前订阅长期生效 |
| 发送策略 `send_policy` | 主页面右侧 `Subscription Session` | 当前订阅长期生效 |
| 基础规则 `rules` | 主页面右侧 `Subscription Session` | 当前订阅长期生效 |
| 临时指令 | 待审批卡片 / 控制页底部 composer | 当前消息或当前执行轮次 |
| proxy agent 类型、模型、system prompt | 订阅高级设置抽屉 / 全局设置默认值 | 当前订阅覆盖或新建订阅默认 |
| execution workdir、模型、权限 | 控制页面 / 订阅高级设置 | Execution Session |
| DWS 登录态 | 顶部状态 / 设置页诊断 | 全局 |

原则：
- 代理层配置跟订阅走。
- 临时干预跟消息走。
- 执行配置跟 Execution Session 走。
- 默认值放设置页，只用于新建订阅或未覆盖字段。

## 控制页面：Runtime Debugger

控制页面用于 session 级观察和干预，不作为日常主入口。

```text
┌────────────────┬──────────────────────────────────────┬────────────────────────┐
│ Session List   │ Runtime Event Stream                 │ Event Inspector        │
│                │                                      │                        │
│ 墨陌/default    │ session: momo/default                │ selected event         │
│ processing     │ ├ proxy: received                    │ - raw event/json       │
│ draft          │ ├ proxy: decision execute            │ - tool input/output    │
│ failed         │ ├ execution: tool use                │ - error stack          │
│                │ ├ execution: done                    │                        │
│ 效果组/default  │ └ proxy: draft ready                 │ Controls               │
│                │                                      │ - add instruction      │
│                │ Bottom Composer: 临时指令 / 重跑       │ - reprocess            │
└────────────────┴──────────────────────────────────────┴────────────────────────┘
```

要求：
- 默认按 `subscription_id` 聚合，而不是按 inbox item 或底层 agent session 打散。
- 支持从任意消息跳到对应 session timeline。
- 支持筛选：订阅、状态、角色 proxy/execution、错误、最近时间。
- event stream 使用等宽字体和紧凑行高，长内容默认折叠。
- 选中 event 后，右侧 inspector 展示完整 JSON、tool input/output 和错误信息。

## 工作台页面

工作台顶部用标题、当前结果数量、状态下拉框和独立的发送策略选项区分两种筛选维度，避免窄面板把标签挤成竖排。卡片保留独立分列、底部对齐并向上堆叠的瀑布流，按既有紧急度顺序分配到各列；首次进入滚动到底部，后续沿用接近底部时跟随的规则。会话名称及策略放在卡片头部；空态提供恢复全部筛选的入口。小于 640px 时，订阅列表默认折叠，展开后在限定高度内滚动；状态与策略筛选仍完整保留在主工具栏，不能被订阅区域覆盖。

筛选只改变控制台的可见结果，订阅的发送策略、审批与发送行为仍由后端决定。策略计数沿用未关闭待办口径，状态下拉框沿用各状态的计数口径。

工作台展示今天需要关注的事项：
- DWS 登录态
- daemon 运行态
- 当前订阅数
- 待审批数
- 失败数
- 最近自动发送
- 最近被跳过 execution 的日常对话

## 状态命名

UI 中需要区分三类状态，不能都叫“状态”。

### 消息处理状态

用于主页面左侧筛选和 timeline 卡片。

| UI 文案 | 后端状态 | 含义 |
| --- | --- | --- |
| 全部 | all | 所有消息处理项 |
| 待审批 | `draft` | Agent 已生成草稿，等待批准、改写或无需回复 |
| 执行中 | `queued` + `processing` | 已进入 proxy/execution 流程，尚未产出最终草稿 |
| 失败 | `failed` | proxy、execution 或发送失败，需要查看控制页面 |
| 已发送 | `sent` | 已经通过 DWS 发送给钉钉 |
| 无需回复 | `ignored` | 已处理闭环，结论是不对外回复 |

避免使用：
- `待处理`：太泛，分不清执行中还是待审批。
- `草稿`：描述产物，不描述用户下一步动作。
- `已忽略`：容易理解成系统没管；真实含义是“已处理且无需回复”。
- `全部会话`：会话含义太多，应使用“全部”或“全部消息”。

### 订阅状态

用于订阅列表和订阅详情。

| UI 文案 | 含义 |
| --- | --- |
| 启用 | 订阅会被 daemon 轮询和处理 |
| 暂停 | 订阅保留配置，但不处理新消息 |
| DWS 未登录 | DWS auth 失效，无法搜索、拉消息或发送 |
| 配置错误 | source、agent、workdir 等配置不可用 |

### Session 状态

用于控制页面。

| UI 文案 | 含义 |
| --- | --- |
| idle | session 存在，但当前无运行任务 |
| running | proxy 或 execution 正在运行 |
| waiting_input | 等待控制台临时指令或用户决策 |
| failed | session 最近一次运行失败 |
| done | 本轮处理完成 |

## 模式命名

### 代理模式 `mode`

决定 Subscription Proxy 如何处理输入。

| UI 文案 | 后端值 | 含义 |
| --- | --- | --- |
| 透明裸传 | `transparent` | 仍走订阅 session，但不做 input/output proxy 转译 |
| 转译带来源 | `translate_with_source` | proxy 转译，同时让 execution 感知发送方 |
| 转译隐藏来源 | `translate_private` | proxy 转译，并隔离外部发送方身份 |

### 发送策略 `send_policy`

决定草稿产出后如何处理。

| UI 文案 | 后端值 | 含义 |
| --- | --- | --- |
| 请求批准 | `approval` | `reply` 和 `reply --draft` 都生成草稿，等待批准或改写 |
| 替我审批 | `auto` | `reply` 直接通过 DWS 发送，`reply --draft` 等待批准 |
| 完全自动 | `always` | `reply` 和 `reply --draft` 都直接通过 DWS 发送 |

避免使用：
- `监听模式`：会和代理模式混。
- `手动回复`：听起来像 Agent 不参与；真实逻辑是 Agent 生成、人工审批。
- `自动回复`：可以口语使用，但配置项里更建议写“替我审批”或“完全自动”。

## 状态与颜色

建议使用冷静的浅色控制台：
- 背景：`#F7F8FA`
- 主内容 surface：`#FFFFFF`
- 主色：`#2563EB`
- 成功：`#16A34A`
- 警告：`#D97706`
- 失败：`#DC2626`
- 文本：`#111827` / `#4B5563` / `#9CA3AF`

不要使用大面积紫色渐变、装饰性卡片、营销 hero。

## 关键交互

### 订阅启停

- 控制项：顶部 switch。
- 调用：`PUT /api/subscriptions/{id}`。
- 表现：立即 optimistic 更新；失败回滚并 toast。

### 发送策略

- 控制项：右侧 segmented control。
- 请求批准：`send_policy=approval`
- 替我审批：`send_policy=auto`
- 完全自动：`send_policy=always`
- 调用：`PUT /api/subscriptions/{id}`。

### 主动发送

- 入口：右侧 Composer 的“主动消息”模式。
- 调用：`POST /api/subscriptions/{id}/proactive`。
- 结果：生成 inbox item，timeline 出现一条“主动处理”卡片。

### 临时指令

- 入口：待审批卡片或右侧 Composer。
- 调用：`POST /api/inbox/{id}/instruction`。
- 结果：追加指令，重新进入 proxy/execution 流程。

### 审批发送

- 直接批准：`POST /api/inbox/{id}/approve`
- 改写发送：`POST /api/inbox/{id}/reply`
- 无需回复：`POST /api/inbox/{id}/ignore`

## 第一版验收标准

- 可以搜人和搜群创建订阅。
- 可以看到某个订阅的历史消息，左右气泡方向正确。
- 可以看到待审批/执行中消息、proxy 决策、execution event。
- 可以用控制台追加临时指令。
- 可以编辑草稿并发送到钉钉。
- 可以切换启用/停用和发送策略。
- 可以看到 DWS 未登录等诊断状态，而不是空白失败。
- 同一订阅的消息默认在同一个 timeline 展示。

## 更新记录

| 日期 | 变更 |
| --- | --- |
| 2026-06-10 | 移除发送策略 `draft_only`（仅生成草稿），简化为审批后发送 / 自动发送两种策略 |
