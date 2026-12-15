# cc-stand 单一对话框交互重设计

2026-06-10 经 grill 收敛。取代「待审批卡片 + 跳转 Runtime」的旧交互，确立「单一对话框 + Agent 气泡内联」模型。

> 2026-07-22 协议注记：本文保留 UI 讨论背景；涉及 Agent 回复协议、三档 `send_policy`、Round CAS
> 和发送状态时，以 `docs/response-plan-design.md`、`docs/send-policy-design.md` 和
> `docs/message-processing-concurrency.md` 的统一 Turn Context 设计为准。

## 设计共识（D1-D9）

### D1 发送控制：草稿气泡 + send_policy 硬闸

- `send_policy` 两档保留为订阅级**硬闸**，prompt 只做软规则，永不写「不要回答」类软闸。
- Agent 最终产出渲染为**草稿气泡**：右侧、虚线边框，带 `发送 / 改写 / 丢弃` 动作。
- 两档在 UI 上是同一个气泡的两种结局：
  - `approval`：停在虚线态，点发送转正。
  - `auto`：直接实心已发送。
- 新订阅默认 `approval`。冷启动失败模式从「乱发」降级为「乱生草稿」。

### D2/D3 气泡分类学：3 种气泡 + 1 种附注

| 元素 | 形态 | 出现条件 |
| --- | --- | --- |
| 对方气泡 | 左、白底 | 对方消息，永远原样 |
| 我的气泡 | 右、实心浅蓝 | 真实发出的消息；代发带机器人角标 |
| Agent 气泡 | 右侧内缩、虚线/灰边 | 已受理的排队/处理中轮次、失败、控制台请求或已有产出物；普通直发除外 |
| 状态附注 | 对方气泡上的小字/图标 | 无需回复（⊘）、已并入新轮次；普通直发保留自己的状态附注 |

- 时间线只有气泡一种视觉语言。禁止全宽卡片、灰条横幅。
- 「无需回复」不是时间线条目，是对方气泡上的 ⊘ 标记，reasoning 收进展开；侧栏筛选器仍可集中捞出审计。
- 调用链与草稿**合并为单个 Agent 气泡**：链在上、草稿在下、操作按钮挂底部。
- 2026-09-22 补齐自动入站：气泡出现不再等待首段模型输出。等待/重试在气泡内可见，
  白名单系统进度独立于 Agent 产出；自动入站最终 ignored 且无产出时收回空气泡，
  控制台请求保留反馈。完整状态规则见 `specs/design.md` 的 Composer 节。

### D4 批次 + interrupt 模型

- **5 秒滚动聚合窗**：每来一条新消息重置计时，静默 5s 才把这一批派发给 proxy。InboxItem 从 message-scoped 变为 round-scoped（一批消息 = 一轮处理 = 一份产出）。
- 派发后新消息到达 → **interrupt proxy**，并入批次，同 session 重入。
- **execution 永远只被 proxy 打断**：execution 运行期间新消息触发新 proxy 轮次（两个 runtime 本就独立），由 proxy 决策是否打断 execution。打断层级只有一条：人/对方 → proxy → execution。
- 控制台 Enter 默认排队；对已排队消息显式点击“调整方向”才进入现有 interrupt/re-entry 机制。
- 实现：core 加可选接口 `Interruptible { Interrupt() error }`；claudecode 验证 stream-json `control_request: {subtype: "interrupt"}`（CC 按 Esc 的底层机制），不可行则降级 `Close()` + `--resume`（session id 持久化基建已就绪）。
- 残余竞态兜底：草稿生成完后又来新消息，草稿气泡盖「上下文已更新」标记，发送前确认。

### D5 单一对话框键位

| 键 | 行为 |
| --- | --- |
| Enter | 给 Agent：创建 `console_origin` 轮次，忙时排队、空闲时开始；已排队消息可点击“调整方向”。默认结果只在控制台，明确代发时可走 TurnCommit |
| Shift+Enter | 换行（保持 IM 肌肉记忆） |
| ⌘+Enter | 直发对方（composer 侧另有等价「直发」按钮） |

- 直发先以「发送中」态渲染 1.5s 可撤销（本地队列），超时才出手。
- 空闲态“给 Agent”调用 `POST /api/subscriptions/{id}/agent`。普通问答默认只在控制台；如果操作者
  明确直接要求发群、回复或 @成员，Agent 可提交 TurnCommit，bridge 仍负责发送策略和范围校验。
- 新端点 `POST /api/subscriptions/{id}/send`：绕过 proxy 走 DWS send layer，不进 execution 视野，但**写入时间线并喂回 proxy 上下文**（防止代理人格分裂）。
- 旧的「主动消息」「临时指令」两个 composer 合并为这一个。

### D6 气泡 = 叙事，Runtime = 证据

- Agent 气泡折叠态 ≤4 行：每个 tool call 一行（动作 + 一词结果）+ 草稿区。
- 展开态：每步 1-2 行结果摘要、引导嵌在对应位置、token/耗时小字。到此为止。
- raw JSON、完整 tool output、跨订阅 session 列表、错误堆栈留在 Runtime 页；气泡留「调试」深链。Runtime 回归原 spec 定位：不作为日常入口。

### D7 引导晋升

- 给 Agent 的消息默认**一次性**；点击“调整方向”后的干预仍只跟当前轮次走。
- 引导气泡挂「存为规则」：预填可编辑、按内容预选 `reply_rules` / `execution_rules`，确认后 PUT 订阅。
- v2：proxy 检测持久化措辞（「以后」「都」「别再」）时附建议。**Agent 永不直接改写 rules**——规则是审计代理的缰绳。

### D8 可见性：不存在该配置

对方永远只看到最终发出的消息。控制台的一切（气泡、调用链、草稿、引导）是订阅者单方面视图。不留配置项。

### D9 Prompt 模型维持两层

- 模板层：Agent Template `system_prompt`（settings 已有编辑器）。
- 实例层：`execution_rules` / `reply_rules` + 既有 `execution` override 字段做深度覆盖。
- skill 安装：不做。prompt 版本管理：不做。

## 实施顺序

| 步骤 | 内容 | 层 | 依赖 |
| --- | --- | --- | --- |
| 1 | 气泡统一重构：3 气泡 + 附注，审批卡片并入 Agent 气泡（D2/D3/D6） | 前端 | 无 |
| 2 | 单一对话框 + 键位 + 直发端点 + 直发回流 proxy（D5） | 前后端 | 无 |
| 3 | 草稿气泡三态接 send_policy（D1） | 前端 | 1 |
| 4 | 批次 + interrupt：Interruptible 接口 → claudecode 验证 → engine 滚动窗与重入（D4） | core/agent/engine | 无（最大块，可与 1-3 并行） |
| 5 | 「存为规则」晋升（D7） | 前端 + 既有 PUT | 2 |
| 6 | Runtime 页降级清理（D6 余项） | 前端 | 1 |

## 风险与验证点

1. **stream-json interrupt 可行性**：第 4 步第一件事是单测验证 claudecode CLI 对 `control_request: interrupt` 的真实行为；不行立即切 Close+resume 路线，不阻塞。
2. **round-scoped InboxItem 迁移**：state.json 里存量 message-scoped item 需兼容读取；老 item 视为单消息 round。
3. **直发与草稿竞态**：直发瞬间若有在跑轮次，直发内容作为上下文注入该轮（同 D4 interrupt 通道），避免 Agent 草稿与你的亲发内容重复。

### 2026-09-22：控制台默认排队

D5 的运行中 Enter 自动 interrupt 规则调整为默认新建排队轮次；已排队消息可点击“调整方向”合入当前 Proxy。
仅在已有任务处理时，排队输入集中展示在输入框上方的固定待发栏，以单行叠层样式显示内容和“调整方向”操作，开始执行才进入时间线并显示 Agent 气泡。
空闲时直接显示准备/处理气泡。本人从 IM 发来的 `/cc-stand` 命令遵循同样的排队与调整方向规则，
保留独立的 IM 来源和原有回复策略；普通聊天消息不进入待发栏。详见 `docs/console-queue-guidance-design.md`。
