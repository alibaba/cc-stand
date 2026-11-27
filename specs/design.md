# cc-stand WebUI Design

本文档定义 cc-stand 新 WebUI 的设计系统、前端技术框架和页面实现约束。它取代旧 `dws-message-trigger` 原型设计。

## 设计稿

### 设计稿 1：ChatOps Inbox + Runtime Debugger

这张是整体 WebUI 方向：主页面采用 Linear / Slack 式 ChatOps inbox，控制页面采用 Cursor / Claude Code 式 runtime debugger。

![设计稿 1：ChatOps Inbox + Runtime Debugger](assets/cc-stand-webui-control-plane-v2.png)

### 设计稿 2：代理层配置归属

这张说明代理层配置应该放在当前订阅的 `Subscription Session` inspector 中；临时指令跟消息/执行轮次走；全局默认值放设置页。

![设计稿 2：代理层配置归属](assets/cc-stand-proxy-config-placement.png)

## 产品定位

cc-stand WebUI 是我的 AI Agent 控制面，不是钉钉聊天客户端。

它要同时解决两个问题：

1. 主页面看清“这条钉钉消息要不要处理、要发什么”。
2. 控制页面看清“Agent 为什么这么判断、Execution Session 跑到哪了”。

因此产品模型分两层：

| 页面 | 定位 | 参考风格 |
| --- | --- | --- |
| ChatOps Inbox | 订阅消息、上下文、待审批、草稿发送 | Linear + Slack |
| Runtime Debugger | session event stream、tool call、raw JSON、临时指令 | Cursor + Claude Code |

## 推荐框架

### 结论

使用：

```text
React + TypeScript + Vite
Tailwind CSS
shadcn/ui + Radix UI
TanStack Router
TanStack Query
TanStack Virtual
Zustand
CodeMirror
Lucide Icons
```

### 为什么不是 Ant Design

Ant Design 能快速搭企业后台，但这次不适合做主框架：

- 默认视觉太“表单后台”，不贴近 Linear / Slack / Cursor 的控制台质感。
- 组件样式覆盖成本高，容易把 ChatOps timeline 做成表格和卡片堆叠。
- Runtime Debugger 需要 event stream、代码块、inspector、composer 等强定制组件，AntD 的收益有限。

AntD 可以作为参考，但不作为依赖。

### 为什么不是 Next.js

当前后端是 Go server，前端只需要静态资源加 API/SSE：

- Vite SPA 足够，构建简单，能直接嵌入或由 Go server 托管。
- 不需要 SSR、Server Components、Next API routes。
- 路由和数据状态完全在浏览器侧，和现有 `/api/*` 契约匹配。

### 为什么是 shadcn/ui + Radix

shadcn/ui 是复制式组件，不是重型组件库，适合做高定制内部工具：

- Radix 提供无障碍基础：Dialog、Popover、Tabs、Tooltip、Switch、Select、ScrollArea。
- Tailwind 让 Linear/Cursor 风格更容易落地。
- 组件源码在项目内，可按设计系统精修。
- 不强行绑定视觉风格，能做密集、克制、工程化控制台。

## 前端目录建议

```text
web/
  package.json
  vite.config.ts
  index.html
  src/
    main.tsx
    app.tsx
    routes/
      root.tsx
      inbox.tsx
      subscription.$id.tsx
      runtime.$sessionId.tsx
      settings.tsx
    api/
      client.ts
      subscriptions.ts
      inbox.ts
      events.ts
      search.ts
    components/
      layout/
      sidebar/
      timeline/
      inspector/
      runtime/
      composer/
      ui/
    stores/
      app-store.ts
    styles/
      globals.css
      tokens.css
    types/
      api.ts
```

## 核心页面

### 1. ChatOps Inbox

默认入口。回答：

> 这条消息要不要我处理？要发什么？

布局：

```text
┌───────────────┬──────────────────────────────┬──────────────────────────┐
│ Sidebar       │ Conversation Timeline         │ Subscription Inspector   │
│               │                              │                          │
│ 状态筛选       │ 对方消息 / 我的消息           │ Subscription Session     │
│ 订阅列表       │ 待审批卡片                    │ 代理模式 / 发送策略       │
│ 设置入口       │ Agent 建议 / 草稿 / 操作       │ 基础规则 / 当前状态       │
└───────────────┴──────────────────────────────┴──────────────────────────┘
```

必须有：

- 状态筛选：`全部`、`待审批`、`执行中`、`失败`、`已发送`、`无需回复`
- 订阅列表：人/群、badge、状态、发送策略
- 聊天 timeline：左侧对方、右侧自己
- 待审批卡片：`Agent 建议`、原因、草稿、操作
- 右侧 inspector：订阅级代理配置和当前处理状态

不能有：

- 大面积 hero、营销卡片、装饰图
- 表格式聊天记录
- 把 tool call 长日志塞满主页面

### 2. Runtime Debugger

从主页面 `查看执行` 进入。回答：

> Agent 为什么这么判断？执行线程跑到哪了？

布局：

```text
┌────────────────┬──────────────────────────────┬────────────────────────┐
│ Session List   │ Runtime Event Stream          │ Event Inspector        │
│                │                              │                        │
│ subscription   │ proxy received                │ raw JSON               │
│ session id     │ proxy decision                │ tool input/output      │
│ status         │ execution tool call           │ errors                 │
│                │ execution done                │ controls               │
│                │ bottom composer               │                        │
└────────────────┴──────────────────────────────┴────────────────────────┘
```

必须有：

- 按 `subscription_id` 聚合，不按单条 inbox item 打散；底层 `session_id` 只是当前恢复点和历史事件元数据。
- event stream 不做表格，使用 Claude Code 风格的分段日志。
- 选中 event 后右侧展示完整 JSON、tool input、tool output。
- 底部 composer 用于临时指令。
- 顶部或右侧提供 `回到对话`。

### 3. Settings

设置页只放全局默认和诊断，不放当前订阅的常用代理配置。

内容：

- DWS 登录态与诊断
- daemon 状态
- 默认代理模型
- 默认代理模式
- 默认发送策略
- 新建订阅默认 rules

## 信息归属

| 信息 | 放置位置 | 作用范围 |
| --- | --- | --- |
| 代理模式 `mode` | ChatOps 右侧 `Subscription Session` | 当前订阅长期生效 |
| 发送策略 `send_policy` | ChatOps 右侧 `Subscription Session` | 当前订阅长期生效 |
| 触发表情 `reaction_emoji` | ChatOps 右侧 `Subscription Session` | 命中触发时贴指定或随机表情，也可关闭 |
| 扩展发送 `allow_extended_send` | ChatOps 右侧 `Subscription Session` 的高级配置 | 当前订阅长期生效，默认开启 |
| 本人回复后不再自动回复 `skip_if_owner_replied` | ChatOps 右侧 `Subscription Session` 的高级配置（仅单聊显示） | 默认开启；只排除明确触发 Proxy 的本人 trigger 消息，后续普通本人回复仍拦截；显式关闭后完全不拦截 |
| 统一 Turn Context | 固定运行时协议，无配置开关 | 所有正常单聊/群聊；内部 item/revision 不暴露给 Agent |
| Agent 角色 `agent_role` | ChatOps 右侧 `Subscription Session` 的高级配置 | 当前会话是否拥有全局配置管理能力 |
| 基础规则 `rules` | ChatOps 右侧 `Subscription Session` | 当前订阅长期生效 |
| 临时指令 | 待审批卡片 / Runtime 底部 composer | 当前消息或当前执行轮次 |
| proxy agent 类型/模型 | 订阅高级设置 / Settings 默认值 | 当前订阅覆盖或新建默认 |
| execution workdir/model/permission | Runtime / 订阅高级设置 | Execution Session |
| DWS 登录态 | 顶部状态 / Settings 诊断 | 全局 |

原则：

- 代理层配置跟订阅走。
- 临时干预跟消息走。
- 执行配置跟 Execution Session 走。
- 默认值放设置页，只用于新建订阅或未覆盖字段。

## 术语规范

### 消息处理状态

| UI 文案 | 后端状态 | 含义 |
| --- | --- | --- |
| 全部 | all | 所有消息处理项 |
| 待审批 | `draft` | Agent 已生成草稿，等待批准、改写或无需回复 |
| 执行中 | `queued` + `processing` | proxy/execution 正在处理 |
| 失败 | `failed` | proxy、execution 或 DWS 发送失败 |
| 已发送 | `sent` | 已通过 DWS 发给钉钉 |
| 无需回复 | `ignored` | 已处理闭环，结论是不对外回复 |

避免使用：

- `待处理`
- `草稿`
- `已忽略`
- `全部会话`

### 模式与策略

代理模式 `mode`：

| UI 文案 | 后端值 |
| --- | --- |
| 透明裸传 | `transparent` |
| 转译带来源 | `translate_with_source` |
| 转译隐藏来源 | `translate_private` |

发送策略 `send_policy`：

| UI 文案 | 后端值 |
| --- | --- |
| 请求批准 | `approval` |
| 替我审批 | `auto` |
| 完全自动 | `always` |

语义：
- `approval`：`reply` 和 `reply --draft` 都生成待审批草稿。
- `auto`：`reply` 直接发送，`reply --draft` 生成待审批草稿。
- `always`：`reply` 和 `reply --draft` 都直接发送，不等待审批。

触发表情 `reaction_emoji` 使用下拉列表，不接受自由文本：

- 关闭：空值，不自动贴表情。
- 随机：`random`，每次触发时从后端公布的钉钉默认表情列表中选择。
- 指定表情：保存后端列表中的表情名；未知旧值明确标记并允许改选。

避免使用：

- `监听模式`
- `手动回复`
- `自动回复` 作为配置项标题

## 视觉系统

### 风格

Data-dense dashboard，偏 Linear / Slack / Cursor：

- 密集但可扫描
- 轻量边框
- 少阴影
- 无装饰性背景
- 代码和事件流使用等宽字体

### 颜色

默认跟随系统主题，同时支持显式浅色和暗色。主题入口统一放在页面 Header 右上角、
连接状态左侧，以三段图标选择器展示当前选择；设置页不保留重复入口。

```css
:root {
  --background: #f8fafc;
  --foreground: #111827;
  --surface: #ffffff;
  --surface-muted: #f1f5f9;
  --border: #e2e8f0;
  --border-strong: #cbd5e1;

  --primary: #2563eb;
  --primary-foreground: #ffffff;
  --success: #16a34a;
  --warning: #d97706;
  --destructive: #dc2626;

  --text-primary: #111827;
  --text-secondary: #4b5563;
  --text-muted: #64748b;
  --text-subtle: #94a3b8;
}
```

状态颜色：

| 状态 | 颜色 |
| --- | --- |
| 待审批 | `--warning` |
| 执行中 | `--primary` |
| 失败 | `--destructive` |
| 已发送 | `--success` |
| 无需回复 | `--text-muted` |

### Typography

- UI 字体：system UI 或 Inter。
- 事件流、JSON、tool input/output：JetBrains Mono 或 Fira Code。
- 不使用装饰性标题字体。
- 正文最小 14px；关键操作和表单最小 14px；代码区可 12px，但必须可缩放。

### Spacing

使用 4/8px spacing scale：

```text
4, 8, 12, 16, 20, 24, 32
```

固定布局建议：

| 区域 | 尺寸 |
| --- | --- |
| Sidebar | 260px |
| Timeline | minmax(520px, 1fr) |
| Inspector | 360px - 420px |
| Runtime session list | 280px |
| Runtime inspector | 420px |
| Header | 48px - 56px |

### Radius and Elevation

- 常规控件 radius：6px
- 卡片/面板 radius：8px
- 弹窗 radius：10px
- 阴影只用于浮层、popover、dialog；主布局靠边框分区。

## 组件规范

### Sidebar

- 分成状态筛选和订阅列表两个区域。
- 状态筛选使用 icon + label + count。
- 订阅项展示：名称、类型、badge、订阅状态、发送策略。
- 当前订阅高亮使用浅蓝背景和左侧 2px active indicator。

### Timeline Bubble

- 对方消息左侧白色气泡。
- 我的消息右侧浅蓝气泡。
- 时间和发送者作为 metadata，不放进正文。
- 长文本自然换行，不横向滚动。

### Approval Card

待审批卡片嵌在 timeline，不做弹窗。

内容顺序：

1. 原始消息
2. Agent 建议
3. reasoning 摘要
4. 草稿
5. 操作按钮：`回复`、`无需回复`、`查看执行`、`临时指令`

主按钮只能有一个：通常是 `回复` 或 `批准发送`。

### Subscription Inspector

右侧 inspector 默认展示：

1. Subscription Session 状态
2. 代理模式 segmented control
3. 发送策略 segmented control
4. 基础规则编辑区
5. 当前草稿和发送动作

高级配置收进 disclosure / drawer。

### Runtime Event Stream

- 使用虚拟列表，避免事件多时卡顿。
- 每条 event 是一块 compact event row，不是表格行。
- tool call 默认折叠，点击展开 input/output。
- proxy 和 execution 用不同左侧色条区分。
- 错误 event 固定红色边框和错误摘要。

### Event Inspector

- 展示选中 event 的 raw JSON。
- tool input/output 使用代码块。
- 支持复制。
- 大文本默认折叠，提供展开。

### Composer

用于临时指令或主动消息。

- 有明确 label：`临时指令`、`主动消息`、`改写草稿`
- 不依赖 placeholder 解释用途。
- 提交时按钮 loading，失败时显示可恢复错误。

“给 Agent”默认提交新轮次：空闲时点击即显示用户输入和“准备中”的 Agent 气泡；
忙时先显示“正在加入队列”，受理后保留在输入框上方的叠层待发栏，紧凑显示消息正文和“调整方向”入口，
不等待 HTTP 响应或首个模型事件。发送状态来自 TanStack Query 的在途 mutation，按订阅隔离，
不写成服务端 InboxItem，也不提供中断、审批等轮次操作。失败时移除临时展示，保留输入供重试。
HTTP 受理结果直接写入当前订阅的 Inbox 查询缓存，然后照常刷新快照；写入前取消旧的在途读取，
已有更新快照时保留它，防止旧响应覆盖。若快照先于 POST 返回且已有本次输入，暂时隐藏对应发送
占位；提交前已经存在的同文轮次不参与这个判断，正式轮次仍按 ID 去重。控制台轮次即使没有模型输出也显示
实际状态，后续事件继续更新气泡。SSE 仍只负责失效通知。此变更属于 L1 展示机制，不改变 Agent
提示词、消息路由或发送策略。

气泡可见性与 Agent 产出分开判断；已有 processing 轮次时，新到的控制台本人输入或经身份确认的
IM `/cc-stand` 命令在输入区上方的待发栏展示，开始 processing 后移入时间线并出现 Agent 气泡。
空闲时直接显示准备/处理气泡。队列固定可见，多条消息在面板内滚动，干预成功后移出队列。
引导原子迁移规则见 `docs/console-queue-guidance-design.md`。
其余轮次保留受理后的显示规则：
非 direct 轮次处于 queued、processing 或 failed 时，即使还没有模型事件也显示气泡；
控制台来源、本人指令、pending_reply 和既有产出保持可见。queued 展示“排队中”，
processing 无可见事件时提示“处理中，等待 Agent 输出”，不从等待时长推断模型正在思考、
执行或失败。没有 Inbox 轮次的历史消息不创建占位。自动入站只经过等待或系统进度、最终
ignored 且无 Agent 产出时，收回气泡并保留原消息的附注；控制台主动请求保留反馈。

系统进度与 Runtime 复用 ACP 白名单（acp_initialize_retry、acp_prompt_recovery、
acp_retry_finished），以独立的“系统进度”事件行显示后端文案和时间。其他 control 不展示，
系统事件不计为 Agent 产出，不进入回复正文、编辑框或草稿。重试时间和尝试次数由后端提供，
前端不启动计时器、重试或修改轮次状态。后续快照继续更新同一个按轮次 ID 标识的气泡，
失败保留现有错误与恢复入口。本项为 L1 展示机制；模型上下文、任务生命周期和发送策略不变。

## 数据与状态

### API 状态

使用 TanStack Query：

- `subscriptions`
- `subscriptionMessages(subscriptionId)`
- `inbox`
- `inboxItem(id)`
- `sessions`
- `daemonStatus`

### SSE

`/api/events` 只作为 invalidation trigger：

- 收到事件后 invalidate 对应 query。
- 不直接在多个组件里重复注册 EventSource。
- 使用单例 event client 或 Zustand store 管理连接。

连续 Agent 事件可能比快照读取更快。SSE 的刷新由连接生命周期内的 invalidator 按 query
合并：保留正在进行的读取，先呈现它的结果；读取期间再收到事件时，只登记一次后续读取，
完成后补取最新快照。不同 query 独立推进，侧栏全量 Inbox 的慢请求不能挡住当前订阅。
事件碰到页面首次加载、轮询或聚焦刷新时，同样等待已有读取，并补取事件后的快照，避免最终
结果因没有后续事件而丢失。纯 text/thinking 事件的相邻刷新开始时间至少相隔 1 秒，首个事件
立即刷新，并保留末次更新。工具、权限、错误、终态及业务状态事件可立即唤醒等待中的刷新；
它们仍不取消在飞查询。未挂载的缓存只标记失效，不主动加载；断线重连仍补偿刷新，连接
清理时丢弃待执行的刷新。API 错误仍由 query 呈现，不转成 Agent 错误或操作重试。

这里不在浏览器拼接模型事件、不修改 Round 或重新投递任务。完整快照仍是服务端事实；只把
逐事件的取消/重发改为完成当前读取后合并刷新。后端归档读取走独立只读连接，不占用事件保存
锁；分页与 API 形状迁移属于另一项工作。参见 [流式背压设计](../docs/agent-stream-backpressure-design.md)。
时间线在用户贴底时跟随内容增长，即使流式文本合并后事件时间戳不变；用户上翻后保持位置，
新到达条目仍通过原有提示计数。

### 本地 UI 状态

使用 Zustand：

- 当前状态筛选
- 当前订阅 id
- 当前 selected inbox item
- 当前 selected session id
- Runtime selected event
- inspector collapsed/expanded 状态

不要把服务端数据复制进 Zustand。

## 可访问性与交互

必须满足：

- 所有功能可键盘操作。
- focus ring 可见。
- icon-only 按钮必须有 `aria-label` 和 tooltip。
- Dialog、Popover、Select 使用 Radix/shadcn 基础组件。
- loading button 禁用并显示状态。
- 错误信息说明原因和恢复动作。
- SSE 断开时顶部状态提示，不静默失败。

## 响应式策略

第一版优先桌面，支持窄屏降级：

| 宽度 | 布局 |
| --- | --- |
| >= 1280px | 三栏完整布局 |
| 1024px - 1279px | inspector 可折叠 |
| 768px - 1023px | sidebar 抽屉 + timeline 主视图 |
| < 768px | 只保证可读和可操作，不作为主要体验 |

移动端不是第一版优化目标，但不能横向溢出导致不可用。

## 禁止项

- 不做 landing page。
- 不做大面积渐变、紫色主题、装饰性 blob。
- 不用 emoji 作为结构图标。
- 不把聊天做成数据表格。
- 不把 runtime event stream 做成 AntD Table。
- 不把代理层配置放进全局设置作为唯一入口。
- 不把临时指令写回订阅基础规则。

## 第一版验收标准

- 可以搜索人/群创建订阅。
- 可以在 ChatOps Inbox 看到同一订阅的历史消息和待审批消息。
- 左右气泡方向正确。
- 可以在 timeline 中审批、改写、无需回复。
- 可以从待审批消息进入 Runtime Debugger。
- Runtime Debugger 按 `subscription_id` 聚合展示 event；底层 agent `session_id` 可换代但不作为一级列表项。
- 可以查看 tool input/output 和 raw JSON。
- 可以追加临时指令。
- 可以修改订阅级代理模式、发送策略、基础规则。
- 可以看到 DWS 未登录、daemon 停止等诊断状态。

## 更新记录

| 日期 | 变更 |
| --- | --- |
| 2026-07-02 | 新增发送策略 `always`，UI 文案改为“请求批准 / 替我审批 / 完全自动” |
| 2026-06-10 | 移除发送策略 `draft_only`（仅生成草稿），简化为审批后发送 / 自动发送两种策略 |
