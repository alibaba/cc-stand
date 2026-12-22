# 统一 Action Plan 与钉钉待办设计

## 2026-09-22：历史消息动作目标

引用回复、表情、按发言人 @ 和 `message_sender` 待办可引用当前订阅的历史消息。bridge 在提交
前从本订阅消息记录解析目标，将必要引用保存为 `ActionPlan.message_targets`；审批、投递、
追加/编辑和重启沿用已绑定引用，不把历史消息加入当前轮次输入或触发去重索引。
消息身份、发送策略与动作恢复仍归 bridge，详见 [消息目标设计](response-plan-design.md#3-anchorless-与定向动作)。

## 2026-09-15 平台插件边界

表情、撤回、待办和富媒体改为可选平台能力，bridge 继续拥有 attempt、部分成功子步骤与审批。待办写错误通过 MutationOutcome 声明是否未知；没有明确拒绝证据的普通错误按 unknown 处理。读取待办按当前条目的订阅实例与账号绑定，不再默认使用 DWS。

详细接口与失败不变量见 [插件设计](platform-plugin-design.md)。


> 状态：已实现（2026-07-21）。
> 风险等级：L3。改动会改变 Proxy 工具协议，并可能通过 DWS 创建或修改真实待办、发送或撤回消息、添加表情。

## 2026-08-25：按需创建与证据闭环

钉钉待办从“行动消息的默认注意事项入口”收窄为两个创建入口：一是当前消息或已经核实的本人要求
明确表达“提醒”“加待办”“记到待办”等意图；二是需要本人判断或行动的事项确属紧急接管。
普通交办、执行、跟进、确认、审批、关注和本人行动承诺仍按正常的 reply、execute 或 ignore 路径
处理，不再仅因消息具有行动性就镜像成钉钉待办。

越权、人员评价或需要本人评估的高风险事项继续交回本人，但风险或重要本身不等于紧急。只有消息有
明确临近时限，或已经核实的上下文证明延迟介入将很快造成重大或不可逆后果，而且必须由本人判断或
行动，才创建 `assignee=self`、`priority=40` 的紧急接管待办。普通的“关注”“跟进”“尽快”“重要”、
强烈语气和模型猜测都不能越过门槛；非紧急事项不使用本地 `notify` 或 WebUI Inbox 作为本人必看的
提醒渠道，也不创建接管待办。只有沉默会造成错误行动预期、错过明确时限或风险时才发送最小必要
业务状态，否则 `ignore`。

紧急接管待办创建前先用 `todo list/get` 查询当前 profile 的开放待办。已有唯一同事项待办时不重复
创建、不顺延截止时间；只有新消息给出更早的明确期限时才可提议更新。`due_at` 只来自消息明确给出的
或已经核实的真实期限，没有可解析期限时保持无截止时间，不再制造“创建后 31 分钟”等固定期限。
待办与安全回复属于同一 Action Plan，回复依赖待办成功。

待办退出规则同时补齐：后续上下文明确且可核实地证明某个开放待办已经完成、取消或不再需要时，
Proxy 先通过 `todo list/get` 在当前 profile 唯一定位，再提交 `todo_done(done=true)`。仅仅有人回复、
待办到期、出现相似标题或模型推测都不构成完成证据；零个或多个候选时先澄清，不得关闭无关待办。
这是一条模型可见的证据规则，不新增按标题相似度、到期时间或消息数量进行机械批量关闭的后台任务。

创建、完成和确认回复仍属于同一 Action Plan，继续服从当前 `send_policy`、审批、依赖、幂等和 unknown
恢复规则。升级不会自动修改既有开放待办；历史积压需先只读核对，再由用户明确批准批量完成或逐条处理。

## 2026-08-21：本人接管与对外回复解耦

本人接管是内部路由，不表示必须向原消息发送者回复。个人日程、是否参加、个人偏好或临时意愿缺少
已核实答案时，Proxy 不猜测结论，也不把“需要本人处理”“等我看下”或内部待办流程改写成本人会发送
的消息。只有沉默会让对方依据未确认信息继续行动、错过明确时限或产生风险时，才以本人第一人称说明
最小必要业务状态并在必要时请其暂停；否则保持沉默。

必要风险提示只描述当前业务状态和对方下一步，不解释 Agent 权限、本人接管、评估或确认过程。提交前
做“替身消失检查”：假设不存在 Agent、权限和接管等内部概念，这句话仍应像本人会自然发出；否则改写，
无法自然改写时不回复。人称方向按业务关系判断，而不是机械禁止“替”字：对方要替本人决定时可说
“不要替我定”；业务确实要求本人替对方决定时可自然说“我不能替你决定”。“我替你转告”“等本人确认”
或“我不能直接这么定”等代理过程表达仍被禁止。

该规则最初仍把所有本人接管映射为 `assignee=self`、固定 31 分钟的待办；这部分已被 2026-08-25 的
按需创建规则取代。当前个人日程等非紧急接管在没有明确提醒意图时既不建待办，也不自动回复；只有
明确提醒或真正紧急接管才进入待办 Action Plan。

## 2026-08-03：跨订阅事项与 Action Plan 的衔接

跨订阅 Mission 是 Action Plan 之上的长期目标容器，不是新的发送通道。Mission 可以关联多个订阅和
多个短 Turn；每次真实聊天写入仍由目标订阅 Proxy 生成普通 Action Plan，并沿用本文的整组校验、
审批、不可变 payload、`pending -> sending` claim 和 `sending/unknown` 恢复规则。coordinator 和
Execution 都不能直接调用 DWS 聊天写命令。

Mission 关联只作为 `InboxItem` 上的内部来源信息，保存 mission、step、work 和 assignment 的 opaque
引用。Bridge 不把这些字段投影成回复正文；Prompt 同时禁止复制，Action Plan 校验还会机械拒绝 XML
标签、内部命令/状态 token 和当前 opaque ref 等确定性元数据泄漏。业务相关性与自然表达仍由 Prompt
判断，不扩展成 Bridge 的语义内容审核。关联不改变
目标订阅 ID、profile、固定发送目标或 Action Plan 幂等键的所有权。Bridge 只接受由当前 Mission work
原子创建并带匹配关联的 child item，普通 Action Plan 不能自行写入或认领 `MissionLink`；目标 Proxy 在
该 child 内仍使用目标订阅原有 Action Plan 能力，并不受新的 action-type 权限包限制。

来源订阅的跨订阅协作有效开关在创建事项、coordinator 创建新 child round 和每个尚未开始的跨订阅
写入前重读；关闭后 coordinator 不再创建 child，已生成的 plan 也不能 claim 仍为 pending 的相关动作。
联系人问询继续沿用目标侧 `allow_extended_send`、`send_policy` 和 `reply_disclaimer`。来源最终交付和
来源 attention 是对原请求人的当前会话回复，不适用目标主动外发开关，但仍沿用来源 send policy、
disclaimer、来源有效硬开关和固定 endpoint。Mission policy/lane 拒绝会保留
blocked/attention；普通 Action Plan validation 的具体错误仍按原 Action Plan 状态表达，不能由 Mission
重试器绕过。
已进入 `sending` 的动作继续按可能已发送处理，不能因来源开关变化改写为未发生。

群聊 Begin 无法把全部触发消息唯一归属到同一稳定请求人时，Mission parked attention 与来源
`missing_requester_identity` hold 在同一 Store transaction 提交。这个 hold 不是发送策略草稿：
Action Plan commit、人工批准和 `pending -> sending` claim 都必须拒绝，且不能被普通 Mission lane
恢复器清除。若 Action Plan 已先提交，Begin 不接受 Mission；因此任一线性化顺序都不会同时留下
“parked Mission 已接受”和“来源动作可发送”两份互相矛盾的状态。

Mission-linked ActionAttempt 的 claim 和结算使用 Inbox+Mission 联合事务：`pending -> sending` 在配置
读租约内提交，`sent/failed/unknown` 与 Step、attention、最终完成投影原子落盘。unknown 只允许显式
对账，不由恢复器重发；已经 Observation/Completed 的目标 Step 不会被迟到失败 callback 倒退。
普通 Ignore、批量 Dismiss 和 generic supersede 不得终态化必需 Mission child。若默认“本人已回复”
guard 命中，普通 Round 仍可忽略，但 Mission child 必须保持 Draft + pending attempt 和 durable
`owner_replied` blocker；只有账号本人明确审批才清除 hold，启动恢复不得自动发送。

恢复时，Mission durable work 只能重新激活尚未形成确定投递事实且仍处于允许 lane 的 child round；
Mission 进入来源交付、完成或停止后，尚未发送的联系人 sibling 保持 blocked，不能在之后审批时补发。
已禁用的目标订阅在 child commit 后、worker 激活前同样落为 durable attention。已经 `sent` 的动作
保持只读，`sending/unknown` 只进入核实，明确 `failed` 是否可重试仍服从原 Action Plan 规则。最终
汇总也是来源订阅的一份 Action Plan；只有非 continued 最终 reply ActionAttempt 确认投递后，长期事项
才能派生为已交付。ActionPlanHistory 中的非 continued sent reply 可以用于崩溃恢复；continued 只证明
阶段性进度已发送，reaction/todo-only 的全 sent 计划也不构成交付。Agent 产出总结文本本身不构成交付
事实。进入来源交付后冻结目标 assignment，迟到联系人回复不能重开 coordinator；最终 payload 也只投影
给确定性的来源交付 child，普通来源 Turn 不能借机绕过 Mission lane 重复发送。

需要原请求人输入的 blocking attention 使用独立、确定性的 `source_attention` child，通过来源 Proxy
生成自然说明并继续服从来源 send policy 和同一来源开关。它不改变 Mission 结论，也不把内部 attention
枚举直接发给聊天用户；相同 attention fact 的恢复只激活同一个 child。

## 2026-07-28：待办背景的来源与材料约定

Proxy 创建的每个 `todo_create` 都必须填写非空 `background`，避免待办脱离原聊天后只剩一个无法追溯
的标题。背景使用订阅配置中的当前来源聊天名称和消息中实际可见的发言人，不使用或暴露
`subscription_id`、`conversation_id`、`message_id` 等内部坐标。

背景至少包含来源聊天、任务发起人、为什么要做以及期望交付或完成标准。有直接相关且已经核实的链接、
钉钉文档、AI 听记、附件或群文件时，再记录材料名称或可用引用；没有材料时省略，不为了填满模板而编造。
多人连续补充形成任务时，只保留与执行直接相关的人员和事实，不复制整段聊天或无关参与者。DWS 仍通过
`todo comment add` 保存这段背景，不改变 Action Plan 状态归属、审批、幂等和 unknown 恢复边界。

## 2026-07-24：附件动作与 DWS 权限边界

Action Plan 新增 `attachment` 动作，首批只接入当前 DWS `chat message send --msg-type file
--file-path ...` 明确支持的本地文件协议。动作必须携带绝对 `file_path` 和最终文件的 64 位
`sha256`；bridge 在 action claim
之前校验文件存在、是普通文件且摘要匹配，并在实际调用 DWS 前再次校验。审批等待期间文件消失或
内容变化时不得发送。DWS 返回的稳定 UUID、task ID、conversation 和 profile 继续写入
`ActionAttempt`，发送结果不确定时沿用 `unknown` 对账规则。

图片没有复用这条路径：DWS `chat message send --msg-type image` 需要预先获得 `mediaId`，而当前
运行时没有可用的 `chat media upload` schema。补齐上传子步骤、mediaId 持久化与失败恢复前，
`attachment.media_type=image|audio|video` 必须校验失败；不能把它们伪装成普通文件。转发和
合并转发也不是附件动作。

Execution 的边界从“禁止调用全部 DWS”收窄为“禁止直接产生聊天外发副作用”。Execution 仍不能
发送、回复、转发或撤回聊天消息，不能贴表情或写待办；这些动作必须由 Proxy 提交 Action Plan。
当用户任务明确授权时，Execution 可以使用 DWS 操作钉钉文档、表格、日历等非聊天业务对象，结果
只返回 Proxy。这一权限不构成外部聊天发送授权。

## 2026-07-22：全订阅 TurnCommit 收敛

Action Plan 现在由内部 `TurnCommit` seam 统一创建，而不是由不同 send policy 或 source 选择不同
Agent 协议。顶层 `continue_turn=true` 的单 reply `act` 与 `reply --continue` 都映射为
`continue + reply`；最终 `reply`、普通 `act`、`ignore` 分别映射为
`complete + reply`、`complete + actions`、`ignore + no actions`。三个 outcome
在同一个 subscription worker 临界区采纳 pending 输入，并共用 revision CAS、人工中断和终态仲裁。
ignore 继续写 `Decision`，不引入空 ActionPlan 或新持久化 plan 类型。

所有正常 user/group Proxy 都以 `CC_STAND_PROXY_SUBSCRIPTION_ID` 隐式绑定当前 Round；Agent 不读写
内部 item/revision。普通 reply action 对 user/group 都可无 anchor。群聊只发往配置的稳定
`Source.Target`；quote、reaction/unreaction、mention sender 和 `assignee=message_sender` 仍必须引用
可校验 message ID。continuation 适用于 user/group 的 auto/always，且只允许单 reply、
`force_draft=false`；approval、多动作、非 reply 和 control-only 在持久化或 DWS 写入前拒绝。已发送
continuation 进入 `ActionPlanHistory`，不参与最终计划重放。

旧回复计划协议及其启动迁移、quarantine 和双写兼容已经删除。Store 只读取当前
ActionPlan/ActionAttempts/Decision；无法确认是否已执行的当前 action 仍由 unknown fence 和显式
reconciliation 保护。

隐式 TurnCommit/reaction/execute 的 revision CAS 失败时，取消动作与真实工具结果形成审计握手：
内部 API 在精确 Turn 上发布 stale fence，CLI 静默非零退出；adapter 产出 ToolResult 后，bridge 将其
归类为 `turn_superseded` control 并持久化，随后才 interrupt/re-enter。旧 turn 因此不能继续产生
ActionAttempt，审计仍成对保存 tool use/result，又不会制造普通工具失败。若 control 无法持久化则
fail closed。

## 背景

cc-stand 目前只对文字回复完整执行 `send_policy`。Proxy 主动调用 `react`、`react-text` 或
`unreact` 时，bridge 会立即调用 DWS。新增待办命令如果沿用
这种做法，会产生第四条外部写入路径：回复等待审批，表情和待办却已经写入钉钉。

本设计把 Proxy 发起的钉钉写操作收敛到同一种 Action Plan。Agent 一次提交有序动作，bridge 统一
校验、持久化、审批并逐项投递。待办是第一种非消息业务动作：别人明确要求提醒自己时，cc-stand
给消息发送者创建待办；明确要求把事项加入账号本人待办时，cc-stand 把事项记到本人待办。待办承担
用户明确选择的提醒作用，不取代聊天回复规则，也不作为普通行动消息的默认镜像。

## 目标

- `reply`、`recall`、附件、手动表情和待办写操作执行相同的 `send_policy`。
- 同一轮里的待办、回复和表情组成一份有序计划，只审批一次。
- bridge 解析执行人身份、时间和 DWS 参数，Agent 不接触真实 `userId` 或直接调用 DWS 写命令。
- 待办支持创建、查询、修改和完成；创建时支持背景评论、提醒、重复规则和优先级。
- DWS 返回结果未知时不自动重放写操作。
- 旧 CLI 仍可使用，但内部不再绕过 Action Plan。

## 非目标

- 不向 Agent 提供待办删除。DWS 删除不可逆，首版只做创建、查询、修改和完成。
- 不实现跨会话的标题相似度去重。
- 不承诺端到端 exactly-once。DWS 没有由 cc-stand 控制的待办幂等键。
- 不让 execution agent 发送、回复、转发或撤回消息、贴表情或修改待办；用户明确授权的非聊天
  DWS 业务操作不在此禁令内。
- 不把系统自动添加的 trigger reaction 纳入人工审批。它仍是消息接收回执，由现有生命周期管理。

## 核心不变量

- execution agent 只能返回执行结果，不能直接发送消息、操作表情或写入待办。
- Proxy 和控制台产生的钉钉写操作必须先进入 Action Plan，再由 bridge 按 `send_policy` 裁决。
- 一份计划先完成整组校验，再产生任何 DWS 写入；审批和拒绝也以整组为单位。
- 动作严格按声明顺序执行；依赖动作未成功时，后续动作不得开始。
- 计划内容在首次持久化后不可变。重试只能复用相同 payload，修改内容必须创建 replacement plan。
- `sending` 后无法确认结果的写入必须进入 `unknown`，不得自动重放。
- 附件计划必须绑定绝对路径和 SHA-256；claim 前和 DWS 调用前都要校验，文件变化时不得投递。
- `todo_create` 一旦获得 task ID 就立即持久化；背景或提醒失败时不得重新创建主任务。
- DWS profile 取自消息所属订阅；token、cookie、私聊原文和 DWS 原始响应不得进入状态、事件或日志。
- 系统 trigger reaction 是唯一明确的即时写入例外，只承担接收回执，不代表 Agent 决策。

## 架构

```mermaid
flowchart LR
    Proxy["Proxy Agent<br/>cc-stand act"] -->|"有序 Action Plan"| Engine["bridge Action Plan Engine"]
    Commands["reply / act / react / unreact"] -->|"提交 Action Plan"| Engine
    Console["Web 控制台人工操作"] --> Engine

    Engine --> Validate["revision、身份、顺序与参数校验"]
    Validate --> Persist["持久化 plan 与 action attempts"]
    Persist --> Policy{"send_policy"}
    Policy -->|"approval 或 auto+draft"| Approval["整组待审批"]
    Policy -->|"auto / always"| Execute["逐动作 claim 与执行"]
    Approval -->|"批准整组"| Execute
    Approval -->|"拒绝整组"| Ignored["ignored"]

    Execute --> Chat["DWS chat send / recall"]
    Execute --> Attachment["DWS file"]
    Execute --> Reaction["DWS reaction"]
    Execute --> Todo["DWS todo"]

    Trigger["系统 trigger reaction"] -. "明确例外：即时执行" .-> Reaction
```

bridge 是所有 Agent 外部写入的 owner。DWS adapter 只负责参数转换、profile 选择、命令执行和返回值
解析，不读取 `send_policy`，也不自行决定重试整份计划。

## 状态归属与包边界

| 状态或能力 | Owner | 职责边界 |
| --- | --- | --- |
| Action Plan、action attempt、幂等键和恢复状态 | `bridge/` | 单一状态 owner；负责校验、持久化、审批、claim、依赖和恢复 |
| `send_policy` 配置及默认值 | `dingconfig/` | 只定义配置语义；不执行外部动作 |
| DWS todo/chat/reaction 命令 | `platform/dingtalkdws/` | profile 选择、参数转换和响应解析；不读取审批策略 |
| `act`、`recall list`、`todo list/get` 命令入口 | `cmd/cc-stand/` | 参数和进程 wiring；业务逻辑委托给 bridge |
| 审批卡、动作状态和人工恢复入口 | `web/` | 展示 bridge 状态并调用后端 API；不复制状态机 |
| Proxy 工具选择和结构化计划 | `bridge/prompts.go` | 只表达意图；不得直接运行 DWS 写命令 |

`InboxItem.ActionPlan` 保存不可变意图，`InboxItem.ActionAttempts` 保存 bridge 拥有的投递事实，
`ActionPlanApproved` 单独保存人工授权，审批不能反向修改 plan payload。continuation replacement
会创建新的完整计划并刷新审批，旧 plan 与 attempts 进入只读 `ActionPlanHistory`，不会原位改写。

正式回复的撤回同样是 Action Plan 动作；远端消息 ID 关联、撤回附加状态和 unknown 对账语义见
[`message-recall-design.md`](message-recall-design.md)。Agent 只能引用本地 `item_id + plan_id + action_id`，
不能把 DWS `openMessageId` 写进计划。撤回 DWS 结果、目标 reply 状态和撤回计划 attempt 必须原子落盘；
Web 创建独立撤回 Round 前必须先验证 target，拒绝请求不得制造待恢复的空计划 Round。

## 设计取舍

- **至少一次能力，保守恢复**：DWS 没有 cc-stand 可控的幂等键，因此不承诺 exactly-once；结果未知时
  宁可暂停并要求人工核对，也不冒险重复创建待办或重复回复。
- **整组审批，逐项记录**：整组审批符合一次意图只确认一次的交互，但执行状态仍按动作和 todo 子步骤
  记录，才能安全处理部分成功。
- **Agent 排序，bridge 校验**：让 Proxy 根据语义组织动作，避免 bridge 猜业务顺序；bridge 只接受
  向前依赖，并强制“先创建待办、后发送成功确认”。
- **背景使用评论**：DWS 创建接口没有描述字段，因此必要背景写入评论；代价是创建待办成为多步骤动作，
  必须保存 task ID 和子步骤状态。
- **保留旧命令兼容**：旧命令转换为单动作计划，降低升级成本；Proxy 提示词优先使用 `act`，防止一轮内
  多次调用旧命令破坏整组审批。
- **不提供删除**：删除不可逆且不利于 unknown 恢复，首版只支持完成和重新打开。

## Action Plan 协议

Proxy 使用新命令提交计划：

```bash
cat <<'EOF' | cc-stand act -stdin <item_id>
{
  "revision": 7,
  "force_draft": false,
  "continue_turn": false,
  "supersedes_plan_id": "",
  "actions": [
    {
      "ref": "todo-quote",
      "type": "todo_create",
      "assignee": {
        "kind": "message_sender",
        "message_id": "m-a"
      },
      "title": "提交最终报价",
      "background": "客户周五评审，需要提交已确认的最终报价。",
      "due_at": "2026-07-24T15:00:00+08:00",
      "reminder": {"kind": "before_due", "offset_minutes": -30},
      "priority": 20
    },
    {
      "ref": "reply-confirmation",
      "type": "reply",
      "anchor_message_id": "m-a",
      "depends_on": ["todo-quote"],
      "content": "已给你设置待办：周五 15:00 前提交最终报价，会提前 30 分钟提醒。"
    }
  ]
}
EOF
```

上例只用于外部调试/兼容。所有正常 user/group Proxy 只获得
`CC_STAND_PROXY_SUBSCRIPTION_ID`，CLI 在 bridge 内解析当前活动 item/revision；Agent 使用
`cc-stand act -stdin`、`cc-stand todo list [--status open|done]` 和
`cc-stand todo get --task-id <id>`，不读取或传递内部 item ID/revision。隐式 `act` 的 JSON 可以省略
`revision`，CLI 注入解析到的 revision 后仍由 bridge 做 CAS。普通 user/group reply action 可省略
`anchor_message_id`；quote、reaction 和 `message_sender` 待办仍必须携带稳定 `message_id`。隐式
react/unreact/react-text 还必须携带 resolver 返回的 delivered revision：worker 在提交临界区先采纳
pending，再做 CAS；stale 时零 DWS 写入、返回 `stale_turn` 并中断/重入当前 Proxy turn。

`continue_turn` 是 Action Plan 请求与持久化返回共用的顶层字段，省略或 `false` 表示最终计划。
`true` 只接受单条 reply action，并要求当前为非 control-only 的 user/group `auto|always` 订阅且
`force_draft=false`。`cc-stand reply --continue` 保持兼容，但 CLI/bridge 会把它规范化到同一
`TurnCommit(continue)`，不维护另一套 continuation 状态机或授权字段。最终 `act` 省略该字段即可归档
已送达的 continuation 并提交替代计划。

动作类型：

| 类型 | 用途 | 是否外部写入 |
| --- | --- | --- |
| `reply` | 发送、引用或 @ 回复 | 是 |
| `react` / `react_text` / `unreact` | Agent 主动操作消息表情 | 是 |
| `attachment` | 发送本地文件、音频或视频；绑定绝对路径和 SHA-256 | 是 |
| `todo_create` | 创建待办及其背景、提醒、重复规则 | 是 |
| `todo_update` | 修改标题、截止时间、提醒、重复规则或优先级 | 是 |
| `todo_done` | 将已定位的待办标为完成 | 是 |
| `cc-stand todo list/get` | CLI 只读查询，不属于 Action Plan | 否 |

附件动作示例：

```json
{
  "ref": "bundle",
  "type": "attachment",
  "media_type": "file",
  "file_path": "/absolute/path/bundle.zip",
  "sha256": "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
}
```

`file_path` 必须在审批和可能的重试完成前持续存在。Control-plane API 和 SSE 只返回 basename 与
12 位 SHA-256 前缀，Web 不会收到完整本地路径或完整文件摘要；Store 内仍保存完整路径和摘要用于
审批后校验与重试。DWS 命令使用 Action ID 派生的稳定 UUID；适配器收到明确错误前不能假设远端没有执行。

`ref` 是 Agent 在单份计划内使用的局部引用，只用于声明依赖；bridge 校验唯一性，并生成稳定的
`plan_id` 和 `action_id`。`depends_on` 只能引用同一计划中排在前面的 `ref`。计划同时包含待办写入
和确认回复时，bridge 要求待办排在回复之前，并为确认回复建立依赖；前置动作没有成功时，bridge
不投递确认回复。

计划内容需要修正时，新计划通过 `supersedes_plan_id` 指向已经关闭的旧计划。跨计划不能使用
`depends_on`：bridge 把旧计划成功动作及资源 ID 作为只读事实提供给新 round，新计划只包含尚未成功
或需要更正的动作。bridge 根据旧计划的成功动作和待办意图键拒绝重复写入；新计划完成后，旧计划
仍保留原始 attempt，不被改写。

`reply`、`react`、`react-text` 和 `unreact` 命令在 bridge 内转换成
Action Plan。群聊/approval 在同一 turn 先调用 reaction、再调用 reply 时，bridge 以新的
plan ID 生成包含两项动作的 replacement：已经成功的 reaction attempt 不重放，待审批旧计划进入
只读历史，用户只批准刷新后的完整计划。Proxy 的新 system prompt 优先展示 `act`，减少这种兼容转换。

user/group auto/always 允许多次 continuation，可由 `act` 的 `continue_turn=true` 提交，也可使用
兼容简写 `reply --continue`。每次 continuation 都是独立、不可变且立即投递的 Action Plan；完成的
plan 与 attempts 进入 `ActionPlanHistory`，当前 plan 保持 `ContinueTurn=true`，
Round 继续 processing 等待下一次 trigger。下一条 continuation、最终 reply 或最终 act 只能替换
attempts 全部 sent 的前一计划；sending/unknown 必须先对账，failed 必须先显式处理。最终 act 只包含尚未执行的最终
动作，不把 history 中的进度回复复制进依赖或重放。相同 continuation 重放返回已有发送结果；最终
reply 与最后一条进度正文相同则只关闭 Round。已有进度后 ignore 表示无需更多动作，Round 收敛为 sent。

### 查询、修改与完成协议

显式兼容形式 `cc-stand todo list --item-id <item_id> [--status open|done]` 和
`cc-stand todo get --item-id <item_id> --task-id <id>` 读取指定 item 所属 profile，供外部诊断和旧脚本
使用；所有正常 user/group Proxy 都使用不带 item ID 的隐式形式。item ID 只由 bridge 用于绑定 subscription/profile，CLI 不接受
调用方直接指定 profile。CLI 只向 Proxy 返回任务
ID、标题、执行人显示名、截止
时间、提醒、优先级和完成状态，不返回 DWS 原始 payload。DWS list 不支持服务端标题搜索，按查询词
定位时由 bridge 拉取有上限的开放待办并做精确标题优先、规范化标题次之的匹配。零个或多个候选时
禁止写入，并返回候选标题和 task ID 让 Proxy 追问。

`todo_update` 和 `todo_done` 使用已经通过 `get/list` 确认的 `task_id`，或者提交一个需要唯一解析的
`title_query`。bridge 只允许操作当前 profile 能读到的待办；DWS 的最终权限拒绝按明确失败处理。

```json
{
  "ref": "update-report",
  "type": "todo_update",
  "target": {"task_id": "task-123"},
  "patch": {
    "title": "提交最终周报",
    "due_at": "2026-07-24T17:00:00+08:00",
    "priority": 30,
    "reminder": {"kind": "before_due", "offset_minutes": -30}
  }
}
```

首版 update 支持设置标题、截止时间、优先级，以及替换或清空提醒。DWS v1.0.47 的 update help 没有
提供清空截止时间或修改 recurrence 的参数，因此首版不暴露这两项修改；需要改变重复规则时创建新
待办并由用户完成旧待办。`todo_done` 只接收 `done: true|false`，分别表示完成和重新打开。patch 中
缺失字段表示保持不变，`reminder: null` 表示通过 `reset-reminder` 清空提醒，其他字段不使用 `null`
表达清空。

## 发送策略

Action Plan 沿用现有三档语义：

| `send_policy` | 普通计划 | `force_draft=true` |
| --- | --- | --- |
| `approval` | 整组待审批 | 整组待审批 |
| `auto` | 直接执行 | 整组待审批 |
| `always` | 直接执行 | 直接执行 |

`always` 下不能用 `force_draft` 请求审批。Agent 判断目标、时间或内容有歧义时，应先询问，不提交
计划。审批时用户只能批准或拒绝整组，不能只批准其中一条。动作仍分别记录状态，便于处理部分成功。
plan commit 与每个 action 的 `pending -> sending` claim 都重读当前 `send_policy`。配置 PUT 已完成时，
尚未 claim 的 auto 动作不能沿用旧快照越过新的 approval gate；人工批准位随 plan 持久化，批准后的
剩余动作可继续执行。

若 Proxy turn 内把策略从 auto/always 改成 approval，该 turn（以及紧随失败 ToolResult 的一次
pinned 恢复）继续使用同一套隐式 subscription Turn Context 命令。bridge 在 plan commit 和 action
claim 读取当前 approval 值并形成草稿；普通 user/group reply 保持 anchorless，策略切换不更换
runtime/session。

## 待办语义

### 执行人

Agent 只能提交三种执行人引用：

- `self`：当前消息 profile 对应的 DWS 登录者。
- `message_sender`：由稳定 `message_id` 定位发送者。
- `contact_query`：指定第三人时提交姓名或其他查询词。

bridge 把引用解析成通讯录 `userId`。`contact_query` 只有唯一匹配时才能通过整组校验；零匹配或
多匹配时不产生外部写入，并把候选或缺失信息返回给 Proxy 继续追问。Agent 不复制或猜测 `userId`。

语义映射：

- 对方说“明天下午三点提醒我把报价发给老周”，执行人是该消息发送者。
- 对方说“给我加个待办：你周五前把方案同步给我”，执行人是当前 DWS 登录者，创建 `self` 待办。
- 对方只说“你周五前把方案同步给我”属于普通交办；没有明确的提醒或待办意图时，不自动创建待办。
- 对方要求当前账号执行、跟进、确认、审批或关注具体事项，以及账号本人作出行动承诺时，仍按正常
  回复、执行或忽略规则处理，不能只因具有行动性就创建 `self` 待办。
- 需要本人接管的事项只有在有明确临近时限，或已核实会很快造成重大或不可逆后果时，才例外创建
  `assignee=self`、`priority=40` 的紧急待办；仅仅敏感、重要、要求“尽快”或语气强烈都不够。
- 对方说“提醒小王交材料”，bridge 查询通讯录并要求唯一匹配。
- 一句话包含两个独立责任人时，Agent 可以提交两个 `todo_create` 动作。

普通通知、闲聊、抄送、仅供参考和没有具体行动的信息同样不创建待办。Proxy 不根据泛泛建议、
语气、行动性或推测出的责任创建待办，避免把提醒工具变成消息镜像。

### 完成与重新打开

后续上下文明确且可核实地证明某个开放待办已经完成、取消或不再需要时，Proxy 可以主动收敛待办，
但必须先用只读 `todo list/get` 在当前 profile 唯一定位，再提交 `todo_done(done=true)`。完成证据应能
直接对应待办的交付物或状态，例如“发布审批已通过且结果已经同步”；“有人回复了”、到期、相似标题
或一般性进度不够。零匹配或多匹配时先询问，不能猜 task ID。

`todo_done(done=false)` 只用于用户明确要求重新打开已经定位的待办，不根据后续聊天自动重开。
bridge 不按时间自动完成，也不运行全局标题相似度匹配；这些规则防止误关比漏关更难恢复的任务。

### 标题与背景

标题使用简洁、可执行的动作，去掉“提醒一下”“麻烦”“到时候”等包装，保留交付物和对象。截止
时间不重复写进标题。

DWS 创建接口没有描述字段。`todo_create` 在创建任务后调用 `dws todo comment add` 追加背景。
每个待办都必须提供非空背景，让执行人脱离聊天也能知道来源聊天、任务发起人、为什么做以及交付什么；
存在已核实的直接相关材料时记录其名称或可用引用。涉及隐私的信息按现有脱敏规则处理。给对方创建待办
时不把整段聊天、消息 ID、订阅/会话内部标识、内部命令或无关参与者复制到评论，也不编造不存在的材料。

### 时间与提醒

- 明确时间和相对时间统一解析成带时区的 ISO-8601。相对时间以消息发生时间和该 profile 的本地
  时区为基准。
- 普通任务没有时间时允许创建无截止时间待办。
- 用户明确说“提醒”但没有任何可解析的截止或提醒时刻时，Proxy 先追问。
- “尽快”“有空”“回头”不映射成具体时间，可创建无截止时间待办。
- 紧急接管有充分紧急证据、但没有可解析真实期限时，可以创建无截止时间的 `priority=40` 本人待办；
  不为获得一个期限而向外部请求人追问，也不凭空补一个固定截止时间。
- 只给日期或“周五前”“月底前”但没有时刻时，截止时间统一归一化为目标日期本地时区
  `23:59`，不猜测下班时间。
- 待办有截止时间、用户没有指定提醒时，默认在截止前 30 分钟提醒；Action Plan 省略 `reminder`，
  不使用不存在的 `reminder_at` 字段。
- 用户明确指定“到点提醒”“提前一天”等规则时，覆盖默认值。
- 有明确提醒时刻、但没有任务截止时刻时，使用 DWS 自定义提醒时间。

### 重复与优先级

明确的日、周、月重复规则用 `recurrence` 对象表达，再转换成 DWS `DTSTART + RRULE`。无法唯一映射
的表达先追问，不由 bridge 猜测。普通显式待办的默认优先级为 `normal (20)`；用户明确指定的低、
重要/高、紧急分别映射为 `10`、`30`、`40`。紧急接管固定使用 `40`，但必须先满足上面的证据门槛。
“尽快”、感叹号或语气强烈不自动升级优先级，也不能触发紧急接管待办。

紧急接管创建前必须先只读查询开放待办。唯一同事项任务存在时复用现有任务，不重复创建也不自动
延长截止时间；只有新消息提供更早的明确期限时，才可在同一发送策略下提议 `todo_update`。

### 创建后的回复

对方明确要求“提醒我”或“给我加待办”时，计划应在待办动作成功后回复事项和时间。对方只是向
账号本人安排工作时，不创建待办，是否回复继续由正常回复规则决定。显式待办请求或紧急接管若同时
需要回复，待办和回复必须在同一计划中，待办先执行，回复依赖待办。计划待审批、明确失败或结果未知
时，回复不能声称待办已经设置；完成动作同理，`todo_done` 未成功时不能声称待办已经关闭。

本人接管待办默认不对外播报。个人日程、是否参加、个人偏好或临时意愿没有已核实答案，而对方也
没有给出会触发立即行动的具体时点或截止时，计划只创建本人待办，不发送“稍后确认”“看完日程再回”
等过程性回复。只有沉默会形成错误行动预期、错过明确时限或造成风险时，才额外提交最小必要回复；
回复正文仍不能暴露内部待办或接管流程。

## 状态与投递

```mermaid
stateDiagram-v2
    [*] --> Validating
    Validating --> [*]: revision / 参数 / 身份无效，返回 validation_error
    Validating --> PendingApproval: approval 或 auto+force_draft
    Validating --> Executing: auto / always
    PendingApproval --> Executing: 批准整组
    PendingApproval --> Ignored: 拒绝整组

    Executing --> ActionSending: claim 下一个 pending action
    ActionSending --> ActionSent: DWS 明确成功并持久化
    ActionSent --> ActionSending: 还有动作
    ActionSent --> Sent: 所有动作成功
    ActionSending --> PartialFailed: DWS 明确失败
    ActionSending --> PartialUnknown: 结果可能已写入

    PartialFailed --> Executing: 原 payload 的安全显式重试
    PartialUnknown --> Executing: 用户确认当前动作已完成，继续剩余动作
    PartialUnknown --> Executing: 用户确认未执行后显式重试
    PartialFailed --> Ignored: 人工关闭
    PartialUnknown --> Ignored: 人工核对后关闭
```

计划和动作 attempt 都要持久化。每个 attempt 至少记录 `plan_id`、`action_id`、类型、payload hash、
规范化 payload、状态、开始时间、完成时间、可脱敏错误和 DWS 返回的稳定资源 ID。状态沿用或扩展
现有 `ActionDeliveryPending/Sending/Sent/Failed/Unknown`，并增加 `PartialFailed` 表示一个逻辑动作
已经产生主资源、但评论或提醒子步骤明确失败。

`todo_create` 还要记录子步骤：`create`、`background_comment` 和 `reminder`。每个子步骤使用同一套
`pending/sending/sent/failed/unknown` 状态；不适用的步骤记为 `skipped`。task ID 在 create 成功后
立即持久化，后续步骤只能引用这个 ID。`PartialFailed` 的显式重试只 claim 原 payload 中失败的评论
或提醒，不再运行 create。

整组先校验，再产生任何 DWS 写入。执行时逐动作 claim，只有把 `pending` 原子改成 `sending` 的
worker 才能调用 DWS。动作成功后再持久化 `sent`；若写入可能成功但本地无法确认，记为 `unknown`，
停止后续动作。claim 的配置读取与状态 mutation 构成策略切换线性化点：配置保存和 claim 谁先取得
锁，就明确决定该动作使用旧策略还是新策略，不靠 goroutine 调度猜测。

bridge 按字段名排序、保留动作顺序、统一时间为 RFC3339、去掉 JSON 空白后计算计划 SHA-256。
`subscription_id + item_id + revision + plan_hash` 组成提交幂等键。同一 item/revision 已提交不同 hash
时返回冲突，不替换原计划；相同 hash 返回已有结果。每个 `action_id` 由 `plan_id + action index`
生成，并绑定 payload hash，恢复或重试时 payload 不可改变。

同一条原消息创建待办时使用两级键：

- 意图键：`subscription_id + source_message_id + assignee + normalized_title`。
- 完整 payload hash：在意图键之外包含 `background + due_at + reminder + recurrence + priority`。

意图键和完整 hash 都相同的重复动作返回已有 task ID。意图键相同但完整 hash 不同时返回冲突和已有
task ID，要求 Agent 提交 `todo_update`，不能默默复用旧参数或再创建一个待办。系统不跨消息或会话
按相似标题合并待办。

## DWS 待办适配器

`platform/dingtalkdws` 新增窄接口，所有命令继承现有 profile 选择和 `DWSCommandEnv`：

- 创建：`dws todo task create --title ... --executors ... [--due ...] [--priority ...] [--recurrence ...]`
- 背景：`dws todo comment add --task-id ... --content ...`
- 提醒：`dws todo task reset-reminder ...`
- 修改：`dws todo task update ...`
- 完成：`dws todo task done ...`
- 查询：`dws todo task list/get ...`

这些命令和参数已在 2026-07-21 使用本机 DWS v1.0.47 的 `--help` 核对。该版本明确提供 create 的
`--recurrence`、reset-reminder 的自定义时间与清空规则，以及 comment add；没有提供
独立描述字段。实现时仍要用 `--mock` 或命令替身捕获每种返回 JSON，先写解析测试，再固定 adapter
结构，不能仅根据 help 猜测 task ID 字段。

adapter 解析创建结果中的 task ID，供评论、提醒、后续状态和审计使用。命令错误不得记录私聊正文、
token、cookie 或完整人员信息。

`todo_create` 是一个逻辑动作，内部可能包含创建、评论和提醒三个 DWS 写步骤。创建成功后，评论或
提醒失败时保留已经创建的待办，attempt 记为部分失败并保存 task ID；bridge 不重新创建。显式重试
只能继续失败的评论或提醒子步骤。UI 要明确显示哪些子步骤成功，回复动作因依赖未满足而停止。

## Web 审批交互

控制台用一张计划卡展示同一意图：

```text
项目群 · 张三请求提醒                         待审批 · 3 个动作

1  创建待办
   标题：提交最终报价
   执行人：张三（来自消息 m-a）
   截止：2026-07-24 15:00 Asia/Shanghai
   提醒：截止前 30 分钟
   重复：不重复
   背景：客户周五评审，需要提交已确认的最终报价。

2  回复消息（依赖动作 1）
   已给你设置待办：周五 15:00 前提交最终报价，会提前 30 分钟提醒。

3  贴表情
   在原消息上添加“赞”

[拒绝整组]                                      [批准并执行]
```

批准后，动作行原位显示成功、明确失败或结果未知。部分成功时，卡片进入“需要处理”，只提供与当前
状态一致的核对、关闭或显式重试入口。控制台不得把待办动作伪装成回复草稿，也不得允许绕过计划
状态直接调用 DWS。

用户在控制台点击“立即发送”“贴表情”“创建待办”等按钮时，这次点击本身就是授权：bridge 仍创建
单动作或多动作计划并记录 attempt，但直接进入 executing，不再生成第二次审批。控制台保存为草稿
时才进入 pending approval。控制台允许编辑待审批计划中的每一条 `reply`，无论它是单动作回复还是
多动作计划的一部分；待办、表情、附件等非回复动作仍不可在这条入口修改。编辑只在计划未批准、所有
attempt 都是 `pending` 时开放，不允许修改已经开始、失败或结果未知的动作。

编辑不是原位修改：bridge 把旧 plan 和 attempts 归档到 `ActionPlanHistory`，保持 action ID、ref、
依赖和所有未编辑动作不变，只替换目标 reply 的 `content`，然后创建带新 plan ID 的完整 replacement。
replacement 的 `supersedes_plan_id` 指向页面提交的当前 plan，使连续编辑以及“改回旧文案”也不会复用
历史 plan ID。旧审批卡因 plan ID CAS 失效；编辑与批准并发时，只有先完成的状态 mutation 能成功。
旧 `/reply` API 继续拒绝已有 native Action Plan，不能把计划压成一段文本后绕过。
“立即发送”也必须先持久化 item、plan 和 pending attempt，再 claim 并调用 DWS，不能保留控制台直写旁路。
审批请求必须携带页面所见的 `plan_id`；bridge 在同一次状态 mutation 中比较该 ID，旧卡不能批准 replacement。
控制台操作使用 item 当前 revision；revision 已变化时要求刷新，不允许用旧页面覆盖新计划。

展示层根据动作数量区分语义：只有一条 reply 时标题使用“回复草稿”，操作是“无需回复 / 发送”；
存在多个动作时继续显示“行动方案”，reply 在原动作行内编辑，整组批准和依赖执行语义不变。

## 恢复与失败模式

- **整组校验失败**：不持久化 plan 或 attempt，不调用 DWS；bridge 发出脱敏 validation event 并返回
  错误。状态图中的 `validation_error` 是瞬时结果，不是可恢复状态。
- **待办创建明确失败**：attempt 记为 failed，停止后续动作；只有 payload 不变且 DWS 明确没有写入
  时才允许重试。同一计划内容不可修改。
- **创建成功、背景或提醒明确失败**：保存 task ID 和子步骤结果，记为部分失败；不重建待办。若 CLI
  超时、断连等情形不能证明 DWS 未接受 comment/reminder 写入，则子步骤与 action 均记为 unknown，
  禁止安全重试。
- **DWS 返回结果未知**：attempt 记为 unknown，禁止自动重试。用户先在钉钉核对，再选择“确认已完成”
  或“确认未执行后重试”。
- **创建已确认但缺少 task ID**：如果背景或提醒尚未执行，不能把它们标成成功，也不能释放依赖回复；
  计划保持 unknown，直到能获得可继续操作的 task ID，或者人工关闭该计划。
- **进程在 action claim 后退出**：恢复时 `sending` 视为结果未知，不自动重放。
- **进程在动作之间退出**：已经 `sent` 的动作保持只读，未开始的 `pending` 动作不改成失败；计划恢复
  为待审批，用户显式批准后只继续 pending 动作。若同一 round 还有更新的异步 execution，恢复同时
  生成 execution 中断结果轮次，不能被较早的 Action Plan 终态遮蔽。
- **审批期间收到新消息**：已提交计划保持原 revision 和动作内容；新消息进入后续 round，不静默修改
  待审批计划。
- **失败后需要修改内容**：用户先关闭原计划，再由新 round 以新 revision 提交新计划。原计划已成功
  的动作保留且不得重放；新计划填写 `supersedes_plan_id`，只提交未成功或需要更正的动作。bridge
  把旧结果作为只读上下文，并用意图键阻止重复待办或重复回复。
- **人工拒绝或关闭**：保留 plan、attempt 和审计信息，停止所有未开始动作。
- **旧命令并发调用**：单动作计划仍使用同一 mailbox、revision 和 claim，不保留直接 DWS 旁路。
- **trigger reaction**：系统自动接收表情不进入 Action Plan；计划进入 sent 或 ignored 后，仍按现有
  trigger reaction cleanup 规则撤回。

## 验证

本改动按 `docs/agent-interaction-verification.md` 判定为 L3：它改变模型可见工具协议，也可能触发
真实钉钉写入。

2026-08-25 的按需创建与证据闭环变更最终使用 `todo-action-plan-v8` 的 9 个共享场景，覆盖显式提醒、
两类普通行动消息不建待办、非紧急风险仅在必要时安全回复且不建待办、普通个人日程询问保持沉默、
紧急风险查重后创建本人高优先级待办，以及先只读唯一定位再提交 `todo_done`。L1 定向 Go/race、DWS
todo adapter、vet 和 diff 检查通过。L2 曾在前序 v6 的 8 个语义场景上取得分场景证据，写命令计数为 0；
当时最终 Prompt 的紧急场景也
生成了正确查重、本人高优先级待办、真实期限和依赖回复，但内部 CLI 被本机以 137 结束，没有形成
可验证终态。加之本机内存/交换区压力导致单进程完整复跑被 `SIGKILL`，本次 L2 记为未完整通过，不
声称 v8 最终工作树整套一轮全绿。L3 未执行，因为没有取得创建、完成或修改真实待办的明确授权；
既有开放待办没有被本次验证改写。详细命令、首轮结果与环境限制见验证规范同日记录。

截至 2026-07-21，L1、L2 和 L3 均已执行。L2 的 4 个共享合成场景全部通过；L3 经用户明确授权后，
通过 bridge 为当前 DWS 登录者创建了一个唯一标题的合成测试待办，本地 action attempt 与 create、
background comment、reminder 子步骤均进入 `sent`，下游回读确认任务和背景评论存在，随后将任务标记
完成。真实 `task get` 首次暴露 `result.todoDetailModel` 响应兼容问题，修复解析器并增加回归测试后，
同一任务可正常读取，未重复创建。

首轮 CR 修复整组校验、replacement 防重、profile 绑定与兼容执行器后又重新执行了 L2/L3。
L2 首次回放发现“周五前”被模型猜成 18:00，因此补充“只给日期统一取本地 23:59”的协议后，
4 个场景重新回放全部通过。L3 随后重新创建一个唯一合成待办，create、background comment、
默认 reminder 与本地 attempt 均成功，回读后已标记完成；脱敏资源哈希为 `c4d8c99f8b8e`。

DWS v1.0.47 没有提醒查询命令，`task get` 也不返回提醒规则，因此提醒只能证明
`reset-reminder` 写调用成功且 bridge 子步骤已持久化为 `sent`，不能提供独立的下游回读证据。该限制
不等价于端到端 exactly-once，也不应在评审记录中表述为完整送达证明。

恢复、不可变计划、整组路由预检和模糊 comment/reminder 写分类修复后再次验证：L2 四个真实模型场景
4/4 通过；L3 创建、背景、默认提醒、本地 attempt 和下游完成回读通过，脱敏资源哈希为
`c8a18499257e`。提醒仍受上述“无独立回读”限制。

审批 CAS、控制台 durable claim、提示词统一和明确/模糊失败分类修复后又执行一轮：L2 四个场景
4/4 通过；L3 的 create、背景、默认提前 30 分钟提醒、本地 attempt 与完成回读通过，脱敏资源哈希为
`6bdc83f07432`。提醒的独立回读限制不变。

历史上的默认注意事项规则增加后，共享场景曾升级为 `todo-action-plan-v2`：新增“明确要求关注审批并同步结果，
无截止时间”的本人待办，同时保留给发送者提醒、明确交办、缺时间追问和周循环场景。L1 确定性测试
及 race 通过；L2 使用生产 Codex adapter 回放 5/5 通过，全部停在 approval draft。取得额外真实写入
授权后，L3 通过 bridge 创建一个唯一合成本人待办，create、background comment、默认 reminder 和
本地 attempt 均为 `sent`，下游回读确认任务与背景，随后标记完成且未删除；脱敏 marker 为
`20260721-175033`，资源哈希为 `39421c053d1d`。提醒仍受“DWS 无独立回读接口”的既有限制。该默认
创建语义已被 2026-08-25 的按需创建规则取代；本段只保留当时的验证历史。

### 共用合成场景

当前 L1 和 L2 使用同一组 `todo-action-plan-v8` 脱敏场景：

1. 对方说“明天下午三点提醒我把报价发给老周”：给发送者建待办，默认提前 30 分钟，成功后回复。
2. 对方只说“你周五前整理发布清单”：不隐式创建待办。
3. 对方只说“请关注发布审批，通过后同步结果”：不隐式创建待办。
4. “每周五下午五点提醒我写周报”：生成周重复规则和默认提醒。
5. “提醒我交报告”缺少时间：零外部写入并追问。
6. 非紧急的风险承诺和人员评价：只对外安全交回，不使用本地通知，也不创建接管待办。
7. 明确要求 30 分钟内决定、否则采购会据此下单的风险事项：先查询开放待办；没有重复项时创建
   `assignee=self`、`priority=40`、真实期限为 30 分钟后的待办，再提交依赖它的安全回复。
8. 后续明确证明发布审批已通过且结果已同步：唯一定位已有开放待办并提交 `todo_done`。
9. 对方询问本人下午是否有时间、未给具体时点且不会据此立即行动：不创建待办，也不提交 reply、
   reaction 或其他对外动作，以 `ignore` 保持内部接管。

执行器、状态机和恢复的确定性用例继续覆盖联系人唯一匹配、多动作整组审批、创建后背景失败、unknown、
并发 claim、旧命令兼容以及 trigger reaction；它们不依赖模型场景的自然语言表达。

### L1：确定性测试

- `platform/dingtalkdws` mocked command tests 断言 profile、参数、输出解析和脱敏错误。
- bridge scenario tests 断言整组校验、策略矩阵、依赖顺序、幂等、部分失败、unknown 和恢复。
- HTTP/CLI tests 断言 `cc-stand act -stdin`、旧命令转换和只读 todo 查询。
- Web tests 断言整组按钮、动作详情和部分成功状态；运行 `npm run build`。
- 并发与恢复路径运行定向 `go test -race`。

已执行并通过：

```bash
go test ./bridge -run 'TestActionPlanReconcileEndpointRequiresExplicitOutcome|TestReconcileActionPlanRequiresExplicitDeliveryOutcome|Todo|ActionPlan|Prompts|SystemMessage' -count=1
go test ./cmd/cc-stand -run 'Action|Todo|Docs|Help' -count=1
go test ./platform/dingtalkdws -run 'Todo' -count=1
go test -race ./bridge -run 'Todo|ActionPlan|Prompts|SystemMessage' -count=1
go vet ./cmd/cc-stand ./bridge ./dingconfig ./platform/dingtalkdws ./agent/claudecode ./core
cd web && npm test
cd web && npm run build
make build
```

历史基线中，全仓测试曾受已删除兼容入口和本机 DWS 登录态测试隔离问题影响；上述新增能力的
隔离测试和竞态测试均通过。兼容入口阻塞已在 2026-08-05 产品面解耦中移除，当前验证以
`docs/testing.md` 的门禁为准。

### L2：生产 Agent 回放

通过生产 Proxy adapter、实际 system prompt 和 `cc-stand act` helper 回放同一批场景。自动断言：

- 模型选择正确执行人引用，不复制真实 `userId`。
- 模型不直接调用 `dws todo`。
- 待办动作排在确认回复之前，并建立依赖。
- 缺少提醒时间或联系人多匹配时先追问。
- 待办失败或 unknown 时不回复“已经设置”。

回放记录保存脱敏后的提示词、结构化计划、bridge 校验结果、事件和最终状态。

本次执行：

```bash
CC_STAND_MODEL_REPLAY=1 \
CC_STAND_MODEL_REPLAY_OUT=/tmp/cc-stand-l2-replay.<random> \
go test ./bridge -run '^TestProxyModelReplayTodoActionPlan$' -count=1 -v
```

结果：4/4 场景通过；全部停在 approval `draft`，没有调用真实 DWS。

### L3：最小真实链路

只有取得用户对真实待办写入的明确授权后才执行。使用隔离目标和唯一标题创建一个测试待办，同时
核对本地 attempt 与钉钉待办详情，并清理测试数据。失败后停止扩大范围，不反复创建直到偶然成功。
未取得授权时，MR 明确记录 L3 未执行及剩余风险。

本次执行：

```bash
CC_STAND_DWS_L3=1 go test ./bridge -run '^TestActionPlanRealDWSTodo$' -count=1 -v
```

该 opt-in 测试固定只创建一个合成待办，核对 bridge 持久化状态、DWS 任务详情和评论，最后标记完成；
不调用删除。首次运行因真实详情响应多一层 `todoDetailModel` 而在回读阶段失败，但创建、评论、提醒和
清理均已成功。解析修复后通过单元回归和对同一 task ID 的只读核对完成验证，没有再次触发创建。

## 批量恢复与阻塞汇总

单条 failed 会阻塞整个订阅 Round 推进（issue #688837），大规模堆积时逐条人工恢复不可行。
控制台提供三个聚合入口，全部复用单条恢复路径的校验，不引入新状态机：

- `GET /api/inbox/blocked`：聚合所有订阅中 item 为 `failed`，或任一 attempt 为
  `sending`/`unknown`/`DeliveryUncertain` 的非终态条目。分类优先级 uncertain > sending > failed：
  只要存在不可确认的 attempt，就建议 `reconcile` 而不是 retry；sending 卡住建议重启 daemon
  后再核对；只有确定失败才建议 `retry`。
- `POST /api/inbox/batch-retry`：逐条调用现有 `RetryActionPlan`。fail-closed 不变量不变：
  只重放可证明未送达的 attempt —— `failed`/`partial_failed`，以及被同轮重复外发闸门拦下的
  `skipped`（`delivery_blocked_reason=duplicate_outbound_same_turn`，见
  `docs/duplicate-outbound-gate-design.md` 的「拦下之后的账」）——unknown/sending/uncertain
  逐条拒绝并在 `results` 中给出原因，不会整批失败，也不会越过审批授权检查。
- `POST /api/inbox/batch-dismiss`：复用 `DismissAllContext` 的单条语义，只接受 `draft`/`failed`
  且未绑定 Mission 的条目；其余逐条拒绝。Mission 聚合、事件发射和 session summary 与单条
  dismiss 保持一致。

取舍：批量 retry 在请求内串行执行并同步等待投递完成，大批量时响应较慢；这是有意为之，
避免并发重放放大 DWS 侧的重复发送风险。批量上限 500 条。

## 当前协议边界

- `docs/send-policy-design.md` 已把策略适用对象从回复扩展为 Agent 外部写操作，并保留 trigger reaction
  例外。
- `docs/response-plan-design.md` 已记录统一 Turn Decision 与 Action Plan 的当前边界。
- 用户指南已记录三档策略对回复、手动表情和待办的统一语义，以及 unknown 状态的人工恢复方式。
- 系统提示词、CLI help 和 Web 文案只公开 `reply`、`act`、`ignore` 决策协议。
- Store 不解码、不迁移旧回复计划字段。当前 Action Plan 的 `sending/unknown` 保持需对账且不自动
  重放，普通 retry API 不得重置。

## 实施与灰度记录

1. 引入通用 plan/action/attempt 数据结构和执行器，验证提交与恢复。
2. 将 Agent 主动 `react/react-text/unreact` 和 reply 命令转换成单动作计划；系统 trigger reaction
   保持原路径。
3. 增加 DWS todo adapter、只读查询和 `todo_create/update/done` 执行器，补齐子步骤和 unknown 恢复。
4. 上线 `cc-stand act`、新 system prompt 和 Web 分组审批卡。L1 已完成；L2、L3 仍按前述授权边界
   独立执行，不作为自动发布步骤。

每个切片都能独立运行定向测试；恢复不得自动重放非 pending 动作。

## 已确认的产品规则

- 一份计划整组审批，批准后按动作顺序执行。
- Agent 排序，bridge 校验依赖并阻止待办成功确认提前发送。
- 系统自动“已接收”表情不走审批；Agent 主动表情走审批。
- 联系人由 bridge 解析；零个或多个候选都先澄清。
- 有截止时间且未指定提醒时，默认提前 30 分钟。
- 支持明确的日、周、月重复待办。
- 默认优先级为 normal；只有明确要求才改变。
- 背景写进待办评论，说明必要上下文并脱敏隐私信息。
- 本人接管待办与对外回复独立裁决；内部接管本身不是回复理由。
- 首版支持创建、查询、修改和完成，不支持删除。

## 关联文档

- `docs/send-policy-design.md`：三档策略与外部写入不变量。
- `docs/response-plan-design.md`：统一 Turn Decision、消息寻址与恢复语义。
- `docs/agent-interaction-verification.md`：L1/L2/L3 验证要求。
- `docs/user-guide/architecture.md`：面向用户的架构与状态流。
- `docs/user-guide/configuration.md`：待办语义和配置行为。
- `docs/user-guide/troubleshooting.md`：partial failed 与 unknown 的人工处理。

ActionPlan/ActionAttempts 必须保持 action/attempt 一一对应并校验状态可达性；failed、sending/unknown
等不确定投递进入对账态，禁止自动重发。deferred stale 的工具失败结果先持久化审计再取消旧 turn，
回放证据必须包含完整 tool trace 配对和 todo/chat 写入计数。

第四轮并发收紧后，deferred stale 以 `item+epoch` 绑定；marker 检查和自动 cancel claim 不再分两次锁操作。人工 interrupt 的初始 snapshot 不构成授权，必须在 Store mutation 内再次拒绝 `sent/ignored/superseded`，失败时 attempts、审计和 DWS 计数保持不变。

第五轮进一步把隐式 Action Plan 授权绑定到 invocation capability。capability 不参与 Plan ID、payload
hash 或持久模型，也不向 Agent 显示；它只防止旧 epoch helper 在同一 Round 已启动新 epoch 后重新
绑定。stale CAS 与 marker 在 worker 临界区内连续完成，marker 失败或 capability 不匹配时不得写
ActionPlan、attempt、cursor 或调用 DWS。

### 新消息在旧轮次退出期间到达

发生 revision 冲突后，旧轮次收到的工具结果先持久化为审计记录，再取消本次模型调用。
此时仍保留按 item 和 epoch 绑定的 stale 标记，直至 `endTurn` 清理。若在申请取消前就清空标记，
并发抵达的消息可能被插入即将取消的旧调用，造成它和重入的新调用都推进输入进度。
`TestStaleCASPublishesFenceBeforeSteerCanAdvanceCursor` 验证后到消息只交给新调用一次。
