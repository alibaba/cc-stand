# Response Plan 退役与统一 Turn Decision 设计

> 状态：MR2 已退役旧 Response Plan 协议。本文保留原文件名，避免历史链接失效；它描述的唯一现行协议是订阅级 Turn Context、`TurnCommit`、`ActionPlan` 和 `Decision`。
>
> 验证等级：L3。原因是本次变更删除了模型可见工具协议、消息路由分支、持久化状态机和发送恢复兼容层。

## 1. 结论

每个订阅同一时刻只有一个 active Proxy Turn。消息只是触发和上下文输入，不是决策挂靠对象。
Proxy 使用以下三个命令结束或继续当前 Turn：

```text
cc-stand reply [--continue] -stdin
cc-stand act -stdin
cc-stand ignore [reason]
```

命令通过进程环境或可选的订阅 context file 取得 subscription ID，解析当前 active Turn。bridge 在模型不可见的一侧取得 inbox item、
delivered revision 和 turn capability，并执行 CAS。模型、prompt、正常工具参数和正常工具结果都不暴露
当前 item ID 或 revision。

`cc-stand --context-file <path> <command>` 的文件固定为
`${data_dir}/subscriptions/<subscription_id>/tool-context.json`。bridge 以原子替换和 0600 权限发布
当前调用快照，轮次结束时清空 capability；重启会撤销旧快照，删除/禁用订阅会尽力移除文件，
服务端 capability 校验始终是权限边界。文件与订阅一起管理，不使用 provider cwd 或 session ID 命名。

完整 Proxy 身份环境优先，不读取文件；缺少两项身份环境时才使用文件。部分环境、旧环境被拒绝后
都不能回退到新文件。CLI 每次调用只读一次，后续 resolver/提交/失败处理继续使用这份快照。
因此已读取旧快照的命令会过期失败；迟到命令若此前尚未读取，则绑定首次读取时的当前轮次。
本设计接受这个边界，不增加后台命令来源识别。模型只接收路径，不能自行读取、打印或改写文件。
Execution 不借用 Proxy 文件，进度走已有执行租约，见 [Execution 进度设计](execution-progress-design.md)。

`execute` 也复用这一 Turn Context resolver；不能先通过通用 execute item resolver 只取得 item，
再提交缺少 invocation capability 的 start 请求。后者会被并发 fence 正确拒绝为 `stale_turn`，
使活动 Proxy 无法启动任何 Execution。

旧 `ResponsePlan`、`OutboundActions`、`respond` 命令、`/api/internal/respond`、
`response_plan_enabled`、启动迁移、quarantine 和 Web 兼容视图已删除。旧状态和旧配置不再解码、迁移、
双写或降级。

## 2. 状态归属

- Turn 属于 subscription；worker 持有 active Proxy Turn 和已投递 revision。
- `TurnCommit` 是 Proxy 的决策提交边界。
- `ActionPlan` 是零到多个外部动作的不可拆分计划。
- `ActionAttempts` 持有 action 级 claim、投递结果和 unknown 恢复事实。
- `Decision` 持有 ignore 等无外部动作的终态决策。
- 消息 ID 只标识明确针对某条消息的动作。
- `send_policy` 只决定计划进入 draft 还是立即执行，不改变 Agent 协议。

Execution agent 只能返回执行结果。它不能提交 Turn 决策，也不能直接调用 DWS 发送、回复、转发、
撤回聊天消息、贴表情或写待办。用户任务明确授权的钉钉文档、表格、日历等非聊天 DWS 操作可以由
Execution 执行，但结果仍只返回 Proxy，不获得聊天发送权限。

## 3. Anchorless 与定向动作

普通 `reply` 和 `act` 中的普通 reply action 不需要 message ID。群聊发送目标固定来自
`subscription.source.target`，单聊目标固定来自订阅 source。

以下动作必须提供并校验属于当前订阅的真实 `message_id`，可来自当前输入或订阅历史，
不要求消息属于当前 Turn、曾经触发 Proxy，或由群聊而非控制台触发此次任务：

- quote reply；
- react、react_text、unreact；
- `mention_sender_message_ids`；
- todo assignee 的 `message_sender`。

### 2026-09-22：消息目标与触发轮次分离（L3）

控制台要求给历史致谢贴表情时，旧实现只在 `InboxItem.AllMessages()` 内查找，导致真实存在的
消息被报告成 `invalid_message_id`。轮次负责调度与并发，不决定业务动作可引用哪些消息。
`history` 的普通消息行输出 `[message_id=...]`，仅使用订阅内稳定 ID，不拿平台原始 ID 替代。
Proxy 查到历史目标后可以直接提交；缺少目标时查询或澄清，不要求用户重新触发。

bridge 在提交前按消息 ID 批量查询当前订阅的持久消息记录。解析结果作为服务端生成的
`ActionPlan.message_targets` 与计划一起保存，只包含投递所需的消息、会话、账号和发送者字段，
不复制正文、附件或原始报文。Agent 不能在请求里设置这些字段。校验、审批、投递和恢复都使用
同一份目标引用；历史滚动裁剪或刷新不改变已经提交的目标。既有计划缺少该字段时仍使用原轮次
消息，保持存量兼容。追加回复继承已有引用，并解析新增引用；编辑正文保留目标。

历史目标不加入 `Messages`、触发消息集合或 `round_message_ids`，因此不会制造已消费触发、
推进 revision 或重投上下文。消息查询仅限当前订阅；未知 ID、其他订阅的 ID、缺少投递所需平台
引用都在整组外部动作前失败。仍保留实际调用的 capability、revision、人工中断、发送策略、
幂等与 unknown 恢复。查找仅覆盖本地已经同步且仍保留的历史；未同步或已裁剪且未绑定进计划的
消息不会通过猜 ID 发送。

旧 react/react-text 入口直接调用计划提交层，必须同时传递当前调用的 capability 与
`DeferStaleInterrupt`。缺少前者会让已经通过 HTTP 授权的有效调用被误判为过期；三种表情操作
都通过隐式 HTTP 回归验证当前授权可用、过期授权无提交副作用。

手动表情覆盖同一订阅中旧轮次对该消息的自动表情所有权。清理与手动操作使用原消息相同的
平台/账号/消息锁，并在持锁期间保存覆盖标记，避免之后的审批或恢复撤掉用户明确要求的表情。

L1 使用合成控制台指令与历史消息，覆盖表情三种操作、引用与 @、待办执行人、订阅隔离、
整组零副作用失败、重复提交以及审批前历史变更/服务重启。L2 复用致谢表情场景，经生产 adapter、
真实 history/react CLI 与内部 API 回放；L3 真实聊天写入需单独授权。实际验证记录见
验证记录。

`attachment` 不绑定某条入站消息，发送目标固定来自当前订阅。它必须绑定绝对本地路径、支持的
`media_type=file` 和最终文件 SHA-256，并与 reply、reaction、todo、recall 一样经过
同一 Action Plan 和 `send_policy`。

显式 `additional_open_ids` 仍受 `allow_extended_send` 约束。bridge 不允许模型复制用户 open ID 或手写
`<@...>` 绕过校验。

## 4. 提交、审批与发送

`reply` 规范化成只有一个 reply action 的 `TurnCommit`；`act` 提交完整 action group，并以顶层
`continue_turn` 表示继续或完成；`ignore` 提交无外部动作的终态 `Decision`。`reply --continue` 是
`continue_turn=true` 且只有一条 reply action 的兼容简写，不是另一套服务端能力。

bridge 在同一个 worker/Store 提交边界内：

1. 吸收已投递前到达且允许领养的输入；
2. 校验 turn capability、delivered revision 和当前终态；
3. 规范化并校验完整 Action Plan；
4. 原子写入计划、attempt 和状态；
5. 根据 `send_policy` 形成整组草稿或进入执行。

`approval` 必须先形成 draft，人工批准后整组执行一次。`auto` 和 `always` 可直接执行；两者的 Agent
命令和计划 schema 与 `approval` 完全相同。人工 ignore、interrupt、approve 的终态优先于迟到的 Agent
结果。

## 5. CAS、幂等与恢复

- 新消息先提交时 revision 前进，旧 Turn 在内部返回 stale 且零副作用；正常 Agent CLI 将其收敛为
  `turn_superseded` control 后自动重入，不把它暴露成普通工具失败。
- 同一 canonical plan 重放返回已有结果，不重复发送。
- 不同 plan 不能覆盖已提交的 plan，除非是受控 continuation replacement。
- action claim 从 pending 进入 sending 后才调用 adapter。
- 明确发送成功记录 sent；明确发送前失败可安全 retry。
- 无法判断 DWS 是否执行时记录 unknown，禁止盲目重试；只能由 Action Plan 的显式
  `executed=true|false` reconciliation 收敛。
- restart 只恢复当前 Action Plan/ActionAttempts，不读取或解释旧协议字段。

## 6. Continuation

Action Plan 请求与持久化返回共用顶层 `continue_turn`。`true` 只允许
`send_policy=auto|always`、非 control-only、`force_draft=false` 且 actions 恰好为一条 reply；合法计划
可在同一 Turn 发送非终态进度并保持 Turn 打开。多动作、非 reply、approval 或草稿 continuation 在
写计划和调用 DWS 前拒绝。`reply --continue` 规范化到同一 `TurnCommit(continue)`。普通 `reply`、
省略 `continue_turn` 或填 `false` 的 `act`、以及 `ignore` 都会结束本轮的外部动作提交。晚到的第二条
普通回复可能只读到 `already_sent`，表示已有发送结果。多条正文已就绪时，在一个最终 `act` 中提交。
`approval` 下多条回复以同一个计划整组审批。

最终计划不允许追加外部动作；其仍运行的 Proxy 调用可以向当前内部请求回传真实回执。
该能力绑定当前调用提交的最终 plan hash、revision 和原消息收发关系，在调用退出时撤销。
审批计划只回报待审批，不触发实际发送。详见 [内部消息收尾](cross-subscription-mission-design.md)。

## 7. Prompt 不变量

所有正常 group/user 订阅使用同一个 Turn Context prompt：

- 消息只是 trigger；
- 普通回复不绑定消息；
- `reply`、`act`、`ignore` 是唯一决策出口；
- bridge 负责 CAS、审批、发送和恢复；
- 普通终端文本、thinking 和工具输出不会自动发送；
- quote/reaction/mention/message_sender 才需要 message ID。

prompt 和正常工具协议不得包含旧命令、旧配置开关、当前 inbox item ID 或 revision。

## 8. 隐式 Turn 失败边界

隐式 `reply`、`act`、`ignore` 及同一 Turn 的辅助命令先解析活动 Turn Context，再提交操作。bridge
内部错误可能携带 item、revision、capability、action ID 或下游错误细节；CLI 不得把这些内容原样
放入模型可见的 ToolResult。失败只返回稳定类别和静态操作提示：

`control_only` 继续被普通 Turn resolver 一律拒绝。唯一例外是 Mission 专用 resolver：它只接受
当前 console-origin、Mission-linked `source_attention` child，供 `mission report|active|show` 读取或
提交已经投影的私有补充；同一 capability 不能用于 reply、act、execute 或任意 DWS 写入。专用 resolver
只是把 item/revision 交给后续 Mission assignment 校验，不替代 revision、projection 或 evidence
归属验证。

- `implicit_turn_context_missing`：当前没有活动订阅 Turn，等待新的 Proxy Turn；
- `implicit_turn_context_expired`：调用绑定的 capability 已不是当前 Turn，停止本次操作；
- `implicit_turn_forbidden`：当前 Turn 不具备该类操作授权；
- `implicit_turn_delivery_unknown`：外部动作可能已经发生，核对前禁止重试；
- `implicit_turn_service_unavailable` / `implicit_turn_protocol_error`：检查本地 server、配置或版本；
- `implicit_turn_request_invalid`：修正请求后再提交；
- `implicit_turn_operation_failed`：操作未能确认完成，先检查当前状态再决定是否重试。

既有 `invalid_message_id`、`turn_interrupted` 继续保留。revision/plan CAS 失败由 CLI typed sentinel
和专用退出码收敛为 bridge `turn_superseded` control，不形成模型可见 ToolResult，也不进入普通工具失败
恢复；context resolver 返回的 capability 过期或 Turn 不匹配则显示
`implicit_turn_context_expired`。错误分类只连接该 owner 边界，不调整 stale Turn 的调度、计数或重入
语义。

Agent adapter 把安全类别和提示保存在 ToolResult；`EventRecord.Error` 只记录稳定类别，供控制台和
聚合统计使用。Web 展开运行轨迹时优先显示安全 ToolResult，而不是笼统的 exit code。任何一层都不得
输出 item ID、revision、capability、凭据或原始内部失败状态。

Agent 自身终态失败由 adapter 的结构化失败事件、失败状态或进程非零退出负责提交，bridge 不再对
任意最终自然语言做包含式关键词扫描。为避免旧 CLI 把认证/额度原始错误当作退出码 0 的普通结果，
bridge 只对一组短、单行、从已知 provider 错误前缀开始的完整错误信封 fail closed；错误词出现在
排障结论正文中时不命中。`429`、`rate limit`、`overloaded` 等高频业务词不属于该兼容信封，避免把
正常诊断误归为 Agent 自身失败。该窄兜底只影响 inbox 状态，不改变模型可见协议或发送策略。

## 9. 验证

L1 确定性验证必须覆盖：

- config/API/CLI/Web/prompt 不存在旧协议表面；
- group/user 的 reply、act、ignore 都通过订阅 Turn 解析；
- 群聊普通 reply anchorless，明确消息动作缺 message ID 时整体拒绝；
- approval/auto/always 的发送裁决；
- stale CAS、并发提交、幂等重放、restart recovery 和 unknown reconciliation；
- 旧命令是 unknown command，旧 endpoint 返回 404；
- Windows cross-build、Web build、race 和 touched-package vet。

L2/L3 真实验证遵循 `docs/agent-interaction-verification.md`。任何真实 DWS 发送都必须使用隔离订阅并获得
明确授权；未授权时不得把模拟或 approval 零发送验证描述成真实链路验证。
