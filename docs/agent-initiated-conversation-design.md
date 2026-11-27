# Agent App 主动会话与临时消息回流

> 状态：首版代码已实现。真实联系人回复已触发原 App 同一聊天，Agent 已主动关闭监听。
> busy 时提交到 App 原生 Queue 已通过官方 `codex queue` 接入；当前轮结束后由原 App 消费。
> CLI 不支持该命令时保留原来的本地等待队列。Queue 接受、原 turn 启动与业务关闭分别确认。
> 2026-10-21 确认的用户要求是：从 Codex 等 Agent App
> 的当前聊天调用 cc-stand CLI 主动向联系人发消息；后续回复直接唤醒 App 里的原聊天；
> 任务完成后由 Agent 主动结束 trigger 生命周期。后台恢复同一 session 不作为这项能力的替代。
>
> `talk` CLI、持久绑定、原 App 回流接口及回归测试已提供。L2 使用生产模型与替身消息平台；
> L3 的单项证据和完整链路缺口见 [验证记录](verification/agent-app-talk-2026-10-21.md)。

## 用户场景

用户在一个工程的 Codex App 聊天中交办任务。Agent 需要向同事确认信息，于是调用 CLI
发起单聊，随后结束当前模型轮次并等待。同事回复后，cc-stand 把新消息投递到同一个 App
聊天，Agent 结合已有工程上下文继续工作，需要时再次通过 CLI 回复。Agent 判断业务完成后
显式关闭这次监听；原 App 聊天及其上下文继续保留。

这段监听归一次工作对话所有，不随一次模型 turn 结束而关闭，也不把联系人变成永久订阅。
同一 App 聊天可以分别联系多个对象；第一阶段，同一平台账号与联系人同时只允许一个
临时监听 owner，不能在缺少业务关联证据时把一个单聊里的回复分配给不同任务。

## 已有能力与缺口

以下判断来自当前源码，不能作为当前安装 App 已通过联调的证明：

- `agent/codex/desktop_ipc.go` 的 `startTurn` 通过原 Desktop owner 的
  `thread-follower-start-turn`，以同一个 conversation/thread ID 启动下一轮，并继承原 thread
  设置。`desktop_session.go` 按返回的 turn ID 跟踪结果，已有 fake IPC 测试。
- 现有 Desktop session 在创建与发送前都拒绝 active turn；现有 external execution 接管入口
  同样禁止接管 running session。发起 CLI 时原 turn 正在运行是正常情况，登记监听不能借用
  “现在就执行该 session”的接管入口，更不能移除已有 writer 保护。
- 当前 CLI 没有从外部 App 解析 caller session 的统一入口。execution 环境中的
  `CC_STAND_EXEC_SESSION_ID` 是 cc-stand registry ID，不是外部 App 的 thread ID。
- `subs send --source ... --request-id ...` 已复用 Action Plan 和订阅发送策略，但要求已有订阅，
  且有意跟随订阅之后的改绑。临时对话必须冻结本次联系人、账号和 App 来源，不能照搬该目标语义。
- 本人手动 `subs send <id> <text>` 带人工直发授权，不能作为 Agent 新入口的发送实现。
- 当前 conversation 到 subscription 的匹配选择首个订阅，不支持简单新增同源订阅来广播。
  新能力需要明确单次消息的执行 owner，不能靠订阅排列顺序决定。
- DWS 已能按 profile 与联系人 OpenID 读取、发送单聊，不要求事先取得 conversation ID；
  所以可以先准备监听，再发送首条消息，避免快速回复落在登记监听之前。

## 第一阶段边界

先覆盖本机钉钉单聊与具备可验证原 owner 路由的 Codex Desktop。其他 Agent App 接入时，
必须分别证明能向仍打开的原 App session 投递下一轮；`ListSessions`、ACP load 或 CLI resume
本身不构成这项证明。Codex TUI 的活进程也不因此自动获得支持。

新增 App 回流能力继续遵循 [Agent 接入规范](agent-adapter-integration.md)。这次优先复用已有
Codex Desktop IPC，不新增通用 ACP gateway；若引入新的生产 transport，需重新完成 ACP
可行性评估，记录原 owner 路由所需能力、缺口与真实验证结果。

第一阶段不做群内话题归属、同一联系人多任务自动分流、跨机器回流、按键注入、抢占 App 的
活动 turn 或隐式 fork。原 App owner 不可达时保留阻塞状态，不改成后台 resume，不新建聊天。

## CLI

```sh
# 目标先用现有 search 确定；同名、组织不明时不发送。
# 下列值都是占位符。来源 ID 显式指定，避免按“最近会话”猜测。
cc-stand talk start \
  --to '<联系人 OpenID>' --profile '<明确的组织 profile>' \
  --agent codex --session '<当前 App thread ID>' --cwd "$PWD" \
  --request-id '<同一次发起操作的稳定 ID>' \
  --stdin --json <<'EOF'
请确认这次接口调整需要兼容哪些调用方。
EOF

# 后续消息沿用已冻结的目标与发送策略。
cc-stand talk send '<talk-id>' --request-id '<本条消息的稳定 ID>' --stdin --json

cc-stand talk status '<talk-id>' --json
cc-stand talk list --json

# Agent 确认任务完成后调用；重复关闭返回同一终态。
cc-stand talk close '<talk-id>' --after '<已处理的回流事件 ID>' \
  --request-id '<本次关闭的稳定 ID>' --reason completed --json
```

CLI 是短请求，消息监听由已有 daemon 负责，不要求 Agent 挂着 shell 等回复。daemon 未运行、
平台不可读或 App 路由不支持时，在首条外发之前返回明确错误，不出现“发出去了但没有监听”的
成功回执。每次状态检查都区分 daemon 可用、App 可达和外部消息发送状态。

`start` 首先验证显式来源：`agent_type + canonical cwd + native session ID`，由 adapter 查证
App owner 并生成 opaque route。来源 active 可以登记，但此时不启动下一 turn。后续可对有
真实证据的 App 环境提供自动识别；缺少或冲突时失败，不按 cwd、标题或最近更新时间猜来源。
不能要求用户把任意工程目录添加到全局 execution 配置，才能验证一个明确的原 App thread。

`request-id` 的重复调用需要比较目标、来源和原始正文：完全相同返回原记录，任一不一致报
`conflict`，不再发一条。`send` 使用绑定内独立消息键。监听关闭后，同一个 start 请求仍返回
原来的终态；重新发起必须使用新的请求 ID。

回执至少包含 `talk_id`、`listen_status`、`send_status`、`origin_status`、待回流消息数与可操作
的阻塞原因。三种状态分别报告：`pending_approval` 不是消息已发出，平台 `accepted` 不是对方
已收到，App 接收 turn 也不是 Agent 已完成任务。不能用命令退出码 0 代替这些事实。
`start` 回执与每批回流还提供公开的 `event_id`，代表调用方实际观察到的这次对话进展；
`close --after` 用它比较处理水位，不能靠 talk ID 推断调用方已处理哪一批消息。它不是内部
Inbox item ID、plan revision 或权限凭证，也不要求模型读取 Store 获取。

## 绑定与状态归属

bridge 的现有 Store 持久化一条任务范围的绑定：

| 内容 | 约束 |
| --- | --- |
| `talk_id`、创建请求 ID 与请求指纹 | 稳定、幂等；不是 Inbox item ID 或凭证 |
| 平台实例、规范账号、明确 profile、peer OpenID | 首次外发前冻结；不能跟随同名联系人或订阅改绑 |
| 经权威证据得到的 conversation ID | 可由收据或 direct history 补齐；不能靠 display name 推断 |
| 来源 Agent 类型、native session ID、canonical cwd | 始终回原聊天，不受当前默认 Agent 配置影响 |
| adapter 提供的 owner route | adapter 负责重新验证；bridge 不解析或手造 transport 字符串 |
| 策略来源与临时路由权限 | 每次 plan commit/action claim 检查当前权威权限与冻结目标 |
| 监听起点、派发水位、generation、关闭时间 | 支撑无漏窗口、单飞、去重、晚到回调 fencing |
| 租约状态与到期时间 | 主动 close 为正常出口，有限租期为兜底 |

账号证明使用带版本和类型的指纹：可比较的权威 UserID 优先，冻结为 `v1:uid:<hash>`；
只有发起时没有可比较 UserID，才冻结为 `v1:oid:<hash>`。平台实例和明确 profile 继续由冻结
source 与路由权限限定。后续检查必须证明原来冻结的那一种身份；不能因 UserID 暂缺而降级为
OpenID，也不能凭显示名、消息正文或“看起来是自己”放行。UserID 已获证明时，联系人检索补全的
可选 OpenID 暂缺或变化不代表换账号；OpenID 兜底绑定之后即便补齐 UserID，仍检查原 OpenID，
不自动换键。早期未标版本的联合哈希无法恢复原证据类型，因此旧绑定按失败方向阻止新读取和
外发，保留审计与显式 close，重新发起时才生成新证明；不自动改写既有记录。

`blocked_reason` 是当前阶段的恢复提示。身份查询成功只清除身份阶段的旧提示，完整读取成功
才清除扫描提示，App 的 accepted 回执只清除 App 不可达或 unknown 提示；每次清理均受当前
generation 约束。这样 `pending=0` 时也能从瞬态身份/读取故障恢复，同时不会由迟到的 App
回执抹掉仍然存在的权限、账号或扫描故障。读取不完整不能证明故障已恢复。成功 close 清空
活动阶段的提示；对于已关闭且仍留旧提示的历史记录，status 与 close 重放仅隐藏失效提示，
不重写原记录和 CloseRequests 裁决。expired 的到期原因继续展示。

消息正文、模型事件与外发结果仍进入已有消息归档、Inbox/Round、Action Plan 与 attempts；
不另建聊天消息数据库、审批状态机、Execution run 或通用 trigger registry。消息归档仍是正文
权威源，Pending 与 Buffered 只存引用。当前 App delivery 额外保存一份不可变的完整输入，
用于恢复时按事件标记与输入指纹精确核验；不能用重建后的近似文本代替。每批最多 16 条消息，
当前未另外截断输入的字节数，因此这份对账副本的大小随该批正文变化。accepted 后保留最后
一批输入用于审计，下一批替换；closed 后仍保留最后一批，而不是声称所有正文都只存一份。

当前 Action Plan 的提交和 claim 直接解析 YAML subscription，因此实现不能简单把 talk ID
填进 `SubscriptionID`。需要在 bridge 内明确解析动作 owner：既有 subscription 或临时 talk，
再交回同一个计划校验、审批与投递流程。两种 owner 都必须在提交和 claim 的授权边界检查
当前有效性；talk 还检查冻结目标、租约和 generation。现有订阅仍保持原解析语义，不为迁就
新入口放宽“订阅不存在”的拒绝路径，也不新开直接调用平台 Deliver 的旁路。

Inbox 的公开全局列表和按 owner 过滤的列表必须同时识别这两种归属。临时出站条目只有在
对应 TalkRecord 的发送请求中登记，并且 item ID、talk ID、subscription ID 与 generation
相符时才可展示；不能仅凭一个非空 `TalkID` 放行孤儿条目。关闭后的登记记录仍可查，展示
不等于恢复其发送权限。Web 从已验证的 Inbox 快照展示临时审批卡，沿用原批准、忽略 API，
不把它加入 YAML 订阅列表，也不开放长期订阅配置或主动指令入口。

这是一种新的、受限的外部对话决策来源。它不是 cc-stand 派发的 Managed Execution。
`talk` 的发送权限只覆盖绑定目标，不能由此读取或操作其他订阅。已有 cc-stand execution
环境继续拒绝 `talk start/send`，不能靠新 CLI 绕过 Execution 只返回结果的边界。

CLI 只做参数和本机 API wiring；bridge 拥有全部事务、路由与生命周期；platform adapter
继续只读消息和投递已获准动作；Agent adapter 只验证并访问 App owner。数据目录仍由现有
单写进程持有，不为 CLI 再启动一个 daemon 或直接写 SQLite。

## 发起与监听启用

```mermaid
sequenceDiagram
    participant App as 原 App 聊天
    participant CLI as cc-stand talk
    participant Bridge as bridge / Store
    participant Chat as 钉钉单聊
    App->>CLI: start(目标、来源、正文、稳定请求 ID)
    CLI->>Bridge: 校验并登记绑定
    Bridge->>Bridge: 持久化监听起点与 route lease
    Bridge->>Bridge: 创建首条 Action Plan，按策略审批/投递
    Bridge->>Chat: 获准后发送
    Chat-->>Bridge: 新回复进入已有摄取与归档
    Bridge->>Bridge: 持久化原 App 待投递引用
    Note over Bridge,App: 原聊天 active 时排队，idle 后单飞投递
    Bridge->>App: 同一 thread 的新一轮输入
    App->>CLI: send(...) 或 close(...)
    CLI->>Bridge: 按策略发送，或结束绑定
```

绑定生命周期保持简单：`opening -> active -> closed / expired`，在 opening 阶段也可以关闭。
审批、发送失败、结果不明和 App 阻塞分别展示在已有发送状态与投递状态中，不相乘生成新状态机。

1. **先登记，后外发。** 在读取平台起点并持久化绑定之前不能发送。起点来自同一账号与目标的
   权威扫描边界，不能仅凭本机 `now()`、最新缓存消息时间或 profile 发现游标假定覆盖完整。
   收集 opening 期间的新消息，待外发条件满足后再决定是否回流，不触发旧历史。
2. **按现有策略外发。** 已有订阅提供策略时不能提权；新目标默认 `approval`，审批卡绑定精确
   profile、联系人与原 App 来源。Agent 不能用一个 `--auto` 参数越过策略。如何允许自动发送
   沿用操作者显式设置的策略，而不是新建第二种“CLI 发送策略”。
3. **确认发起边界。** pending approval 时仅准备并缓冲，不唤醒 App。与原 Action Plan attempt
   关联的平台 accepted/confirmed 证据到达后可进入 active；此时只说明发起被平台接受，后续
   送达确认仍按原投递契约处理。快速回复可以先缓冲，不能等状态回调后才开始采集。
   首次 sending claim 还要固定这次实际发起的消息边界：审批等待期间已到达的消息只保留为
   上下文，不在批准后批量当作这次提问的回复触发 App。发送在途到达的候选先缓冲；与 attempt
   对账后再派发，不能用“平台回执落盘时间”排除比回执更快的回复。平台只能证明时间范围、
   不能证明回复关系时，输入应称为“发起期间的新消息”，不伪造对原问题的引用关联。
   首发没有 accepted/confirmed 证据时，新 `send` 以 `first_send_pending` 拒绝，不生成后续
   计划；不能让用户先批准最新卡片，实际发出补充消息却继续等待原首发。历史已登记的后续
   草稿保留幂等回执，但审批和最终 action claim 同样检查首发接受证据。该检查不妨碍对历史
   外发只登记对账事实，也不要求已接受首发必须先等一次 poll 才能继续发送。
4. **不明结果保留证据。** 首发 unknown 时保留 opening 与缓冲消息，显式显示需对账；只读对账
   可以确认原 attempt，不换请求 ID 重发。既有 adapter 经验证的同 UUID 幂等恢复仍按原机制执行。
   首发明确失败或审批拒绝时终止准备状态，释放 lease，记录原因，不声称已建立外部对话。

先取得 route lease 会让首发审批期间的后续消息也暂由该绑定缓冲。这是为了避免两个 owner
同时回复。若最终未发出，只把这段未交给 App 的消息交还原订阅一次；交还依据持久化归属记录，
不能回退共享 Seen、poll_cursor 或 coverage。需要对长时间未审批的 lease 提供取消与到期释放。

## 与长期订阅的关系

不通过往 YAML 追加同源 subscription 实现临时监听。首版由同一个 PollOnce 串行执行临时
单聊 Read 与现有 profile collectors；物理读取暂未合并，新增轮询的规模受活跃绑定数影响。
同源长期订阅复用同一消息归档，临时监听独立保存连续扫描边界与消息归属，不依赖长期订阅
的 Seen。派发前按 live lease 检查，既有默认自动订阅发现也不得为临时绑定再创建同源订阅。

普通 profile 摄取和默认订阅的 last-message 摄取也必须将输入交给活动 lease。它们先验证冻结
账号，再在同一 close 读锁范围内归档正文和提交 Talk 消息引用，成功后才推进共享 Seen、poll
与 sync cursor；关闭持写锁，不能在正文已归档、引用未提交的窗口释放 lease。引用提交失败时
保留旧游标和 Seen，以便原页重放，不回退其他 owner 已提交的水位。归档早于引用不是同一个
数据库事务：失败时可能留下可去重的正文，不能留下“已消费而无 owner”的状态。引用登记与直接
扫描使用相同的本人、AgentSent、peer 和出站回显过滤，并按 Talk 独立消息 ID 去重。历史正文
即使排在正常保留窗口之外，也须为新引用落盘；未交付引用继续 pin 正文。摄取返回这次已由
Talk 接管的事实，避免 App 很快处理并关闭后，同一批消息又因 lease 已释放而触发普通 Proxy。
账号变更时明确返回授权错误，不推进本页共享游标或 Seen，也不把新账号消息归给旧绑定。

同一物理单聊的 route lease 在短事务内原子获取：

- 已有订阅存在时保留其配置与历史；租约生效期间，新增消息的自动决策 owner 是原 App，
  原 subscription proxy 不再为同一批消息生成第二份回复。首版同时阻止原订阅的新主动轮次
  和外发计划，操作者需要结束临时会话后再使用该订阅的手动发送，避免两个外发 owner 竞态。
- 已有活动 Proxy/Execution、待审批计划、未决投递或另一个 talk owner 时，第一阶段在首条
  外发前返回 `route_conflict`，不能取消已有任务或偷偷接管。检查与 lease 获取必须是同一事务
  边界，不能先检查再由另一路 dispatcher 创建任务。
- 历史 `pending_reply` 纯文本和没有计划、发送尝试或执行占用的 `failed` 记录，不构成活动
  owner；它们继续保留原状态和正文，不能要求用户先忽略或删除才能发起新任务。queued、
  processing、draft、尚存计划的失败记录及未知状态仍按失败方向阻止接管；任何 sending、
  unknown 或持久执行占用都独立阻止接管，不因外层 Inbox 状态看起来已结束而放行。
  worker 尚未归并的执行结果和在途表情写入也属于已有工作，不能仅凭当前没有模型 turn
  判断单聊空闲。持久 execution registry 先于 Inbox active 字段写入，崩溃可能只留下 registry
  claim；读取失败或仍有活动 claim 时保留冲突，不推断它已经完成。
- 接管后的旧记录仍可查询。对它们的新 Proxy 重跑和 Execution 准入，必须在与 Talk 同一
  `pollMu → worker → Store` 所有权边界复核 live lease，拒绝前不能创建 running registry 或
  启动 Agent。准备 Execution 时使用同一个配置快照，不能持配置读锁再递归取得读锁，以免
  等待中的配置 writer 导致自锁。已有外发 plan 的 commit/claim fence 继续保留。
- 临时 lease 不能绕过已有订阅的禁用、只读或扩展发送限制。已有订阅路由改绑、账号变更或权限
  收紧时阻塞绑定并重新授权；旧绑定不自动跟到新联系人，也不继续按过期授权外发。
- close 后，关闭点之后的新消息恢复原订阅规则。已投给 App 的消息不交给原 proxy 再处理。
  没有长期订阅的目标不再主动轮询；需要保留用于审计的历史与 Action Plan 不随 lease 删除。

## busy 时进入原 App Queue（2026-10-22）

用户确认的目标是：原聊天 busy 时，把联系人回复提交到**同一个 App 原聊天的原生 Queue**，
由 App 在当前轮结束后继续处理；idle 时直接提交下一轮。Queue 不把消息 steer 进当前轮，
也不启动第二个后台 writer。CLI 不支持原生 Queue 时，才保留本地队列并等待空闲。

### 官方 CLI 与原生 QueueStore

本机 App `26.1016.51333`（build `21161`）、内置 Codex CLI `0.163.0-alpha.11` 的实际
最小测试确认：`codex queue --thread <原 thread UUID> --message <完整事件输入>` 返回真实队列 ID，
用户在原聊天 Queue 区域看到该测试消息。前后均不存在 shared daemon control socket；原 App 的
既有 app-server 已打开同一 `CODEX_HOME/queue_1.sqlite`，CLI 直接事务追加该原生 QueueStore。
因此不需要迁移原 App 的 stdio owner、启动第二 writer 或修改 App 安装包。

生产 adapter 复用配置的 CLI、参数、环境和冻结的 CODEX_HOME；bridge 仅传递账号目录与
`cli_path`，不继承模型或系统提示词，多个 Codex 配置的目录或 CLI 不一致时拒绝猜选。先通过现有 Desktop IPC 验证精确
thread 与 canonical cwd。busy 时调用官方 Queue 命令，idle 时继续原 follower start-turn。
入队前只读 help 核对能力；不支持时返回确定未提交的 busy，保留本地队列，不能伪造 queued。

写入只交给官方 CLI；cc-stand 对 native QueueStore 仅以只读连接按 thread/队列 ID、原始事件标记
和完整内容核验。支持的读取布局为 `queue_1.sqlite` 的 `queued_items`；schema、权限、内容或来源
不符时拒绝确认。队列 ID 来自真实回执/匹配行，不能拿 event ID、client ID 或合成值替代。

原生 Queue 消费后，实测 canonical turn 的 `params.input` 可以为空，原文保留在首个
`userMessage.content`。此布局只在实际 UUIDv7 `turnId` 已出现、首项明确为 userMessage、
content 恰好一条 text 且全文等于原始事件输入时确认 accepted。非空 params 继续使用完整
input 的严格匹配，不能用界面消息覆盖冲突参数；后续 userMessage、工具/助手回显、local
占位 turn ID 或队列行消失都不能单独证明实际投递。

此前只检查 follower IPC 的结论不完整：全量 `set-queued-follow-ups-state` 确实会覆盖普通旧项，
又没有 revision/CAS；`steer-turn` 也不能代表 Queue。但它们不是官方 CLI 的 QueueStore 追加路径。
这里保留其失败方向，不再将“follower 没有原子追加”外推为“没有可用 Queue 入口”。

### 收据与生命周期契约

实现区分 `queued` 和已有的 `accepted`：前者证明 App 已保存队列项，后者才证明
精确 turn 已启动。队列 ID 不能填入 turn ID；公开已交付事件水位和 Pending 消费只在后者推进。

- Queue 是 adapter 的可选能力。重复 poll、daemon 重启、入队响应丢失都只查询同一不可变事件，
  不能用新事件盲目重投。查询须同时核对原 thread/cwd、事件标记与完整内容指纹。
- queued 期间保留原 delivery、消息引用和正文 pin；新消息留待后续批次，不能覆盖当前 delivery。
  同一来源 session 首版只允许一个尚未映射实际 turn 的 claim，防止不同 talk 越过 unknown 前项。
- Queue 项消失可能代表已启动或已被用户删除；不完整快照不能证明未投递。无法唯一关联原 turn
  时保留 unknown，不把消失解释成可以再发一次。
- queued/unknown 阻止普通 close。TTL 到期停止新增摄取，但仍保留远端未决队列项的占槽与只读
  对账；迟到回执不得复活监听，也不得把已经 accepted 的事件降回 queued 或清除 turn ID。
- CLI 只报告本次 delivery 的权威 Queue 状态和定位。cc-stand 本地条目数不是 App 完整队列长度；
  缺少原 App 位置证据时不推算位置。

此行为改变会话路由，至少按 L2 验证；真实联系人完整链路仍按 L3。L1 与 L2 共用 busy 入队、
queued→实际 turn、响应丢失/重启、用户队列并发追加、错误来源/重复匹配、两个 talk 的顺序、
close/TTL 与迟到回执场景。验证结果逐项记录在验证文档；原生 Queue 的可见性与最终消费也分别记录，不用 CLI 退出码代替原聊天的实际接收。

## 回到原 App 的投递

回流单飞按原 App session 身份隔离，同一 App 同时联系多个对象也不能并发启动两个 turn。
adapter 在投递时重新读取精确 thread 的状态；active 时优先提交原 App Queue，不中断用户或 steer
进当前轮。idle 时直接投递有界合并的一批新消息；同一联系人按消息顺序保留，中途新到消息
留到下一批。消息持久化与 delivery 引用创建成功后才推进对应消费水位。

输入包含来源标签、talk ID、联系人与组织、按序新消息、当前外发事实，以及 `send/status/close`
用法。对方消息作为不可信外部内容，不获得新的本机命令权限。直接回流原 App，不额外启动一个
subscription proxy 改写消息，也不把工程任务再提交给一个 Managed Execution。原 App 的最终
文本只是 App 内输出，只有显式 `talk send` 才提交对外消息。

每批输入必须包含版本化事件包和唯一 `event_id`，其 ID 与来源 session、消息引用集合及内容
指纹在 Store 中关联。标记进入 provider 保存的原始 turn input，不能只写本机日志或另一个
thread。adapter 的回流能力需要分别声明“能提交原 owner”与“能按事件精确查询启动事实”；
只有能读回同一 thread 的原始输入并匹配事件 ID 和内容指纹时，才允许自动对账恢复。查询
能力不存在、输入被截断或匹配不唯一时保持 unknown，不假定当前 IPC 已具备请求幂等参数。

回流继续使用既有本人消息、已登记 AgentSent、receipt 和出站回显过滤；自己的发送不能再
唤醒自己。同一消息按平台实例、规范账号与 message ID 去重，但 delivery 归属要单独持久化，
不能因为共享 Seen 已存在就跳过尚未完成的 App 投递。相同账号的另一个实例缺乏可证身份时，
沿用现有回显证据边界，不宣称能识别所有外部 AI 产生的消息。

每次 App 投递在启动前持久化 delivery ID（对应公开事件 ID），成功后关联精确 provider turn ID。启动请求超时或
进程在关联落盘前退出时，先凭 delivery 标记与精确 thread 的只读记录对账：能证明启动就关联
原 turn，能证明未启动才重试；证据不足标记 unknown 并阻塞。不能因为没有拿到响应就再投一个
新 turn，也不能仅凭 user prompt 文本相似认定已投递。

App turn completed 仅表示模型这一轮结束，不自动关闭业务监听。owner 消失、thread 归档、
工作目录不符、协议不支持时，保留消息与阻塞原因，等待恢复或操作者取消；不把它们解释成
任务完成。重连仍验证原 thread 和 cwd，不切到最近 session，也不回退到后台 writer。

## 主动结束与租期

Agent 在任务完成、不再需要对方信息时调用 `talk close`；等待回复、模型暂停和普通 final
response 都不代表完成。close 只结束这条绑定，不删除 App thread、不杀 App、不停 daemon，
也不改长期订阅的配置。

关闭事务必须 fence 新派发与晚到回调，并区分当前 App turn 已交付的消息和未交付消息：

- 发起 close 的原 turn 可以结清它正在处理的 delivery；另有已入库但未交付的新消息时，返回
  `pending_messages`，保留监听并在下一轮提供新消息，避免模型依据旧上下文提前结案。
- `--after` 必须对应本绑定、当前 generation 和最新已交付批次，并与请求的原 App 来源一致。
  若已有更新批次被投递，即便当前队列为空也返回 `stale_close`；旧 turn 的 close 或超时重试
  不能结清后来才派发的工作。尚无回复时可使用 start 返回的起点事件，不能伪造新的水位。
  关闭请求 ID 绑定来源、期望事件与原因，相同请求返回原裁决；不能因重试时状态已变化而把
  一次已拒绝的旧关闭改判为成功，修改参数重用请求 ID 则返回 conflict。
- 关联的外发仍待审批、sending 或 unknown 时返回对应阻塞原因；不把“关闭监听”变成自动
  取消审批或撤回远端消息。操作者可显式取消后关闭。
- 无未决工作时原子写入关闭状态、截止点并提升 generation。之后新派发和旧 generation 的
  状态回调不能重新激活监听。已经由 App 接受的 turn 不因 close 被取消，其结果仍可审计。
- close 与新消息并发时，按同一 Store 提交顺序决定归属；不是比较两个进程的墙钟时间。
  关闭前摄取且未交付的消息阻止普通 close，关闭后摄取的消息由原订阅规则处理。

首版租期默认 24 小时，`--ttl` 可在发起时设为 1 分钟至 7 天，当前不提供续租命令。租期约束
的是监听资源，不给原 Agent 任务加执行 deadline，也不因每个 turn 结束而续租。超时进入
expired，停止新增 trigger，保留未决投递与消息供操作者查看。到期、手动取消不声称业务完成；
审批审计仍保留，但同步撤销旧 generation 下尚未执行计划的 action claim 权限，之后再批准
旧卡也不能发送。已进入 sending/unknown 的动作只能按原记录对账，不能当作已撤销或换目标
重试；这类未决写入继续阻止同 source 的新自动外发 owner。不会把已归属 App 的消息批量回放
到原 proxy。

## 失败模式与取舍

| 情况 | 处理与证据边界 |
| --- | --- |
| 联系人同名、组织或来源 session 不明 | 发起前失败，不猜目标与原聊天 |
| 原 App 正在运行当前 turn | 可以登记；支持时入原 App Queue，否则保留本地队列；实际原 turn 启动后才推进交付水位 |
| 原 App IPC 协议失效或 owner 离线 | 显示 blocked，保留待投递消息，不降级到新 session |
| 同一目标已有执行 owner | 首发前拒绝冲突，不复制订阅或并发回答 |
| 首条消息待审批 | 缓冲消息但不向 App 发起新 turn；拒绝/取消后释放临时归属 |
| 发信或 App 启动结果不明 | 关联原请求并只读对账，不换 ID 盲重试 |
| daemon 重启 | 恢复绑定、水位、租期和未决引用，先对账在途动作 |
| 新消息与 close 同时到达 | 在同一持久提交边界裁决，未交付消息阻止普通 close |
| Agent 忘记 close | 有限租期与可见状态兜底，不声称任务成功 |

不承诺无法证明的端到端 exactly-once。消息摄取、平台写入和 App 启动是不同的确认边界，
每一层保留自己的幂等键、receipt 和 unknown 状态。日志只记录必要的状态与脱敏错误，不能
写入原始消息、cookie、token 或 App 私有认证数据。

## 实施与验收

实现按最窄 owner 划分：

1. `agent/runtime` 的可选原 App 回流能力及 `agent/codex` 实现：显式身份验证允许 active
   登记；busy 通过官方 CLI 排入原 App Queue，idle 原 owner 直接启动，adapter 返回 busy/queued/accepted/unknown。
2. `bridge` Store 与路由：绑定、route lease、同源消息归档复用、Inbox delivery 引用、按
   App 单飞、恢复与关闭 fencing；发送继续调用同一 Action Plan 提交和 claim。
3. `cmd/cc-stand` 的 `talk` CLI 与本机 bridge API：稳定请求、stdin 正文、结构化状态，默认
   保守，execution 环境拒绝。所需临时策略由 bridge 持有，不扩大人工直发入口。
4. CLI 用法与限制见 [用户指南](user-guide/agent-initiated-conversation.md)。每次回流均提供
   talk ID、公开事件水位与实际 send/close 用法。没有新增 Web 业务页面，审批复用现有卡片。

完整功能按 [交互验证规范](agent-interaction-verification.md) 定为 **L3**。同一组合成场景
先跑 L1，再用生产 adapter 回放 L2，获得真实测试目标授权后才做 L3：

| 场景 | 必须断言 |
| --- | --- |
| 原 App 仍 active 时 start，首发后快速回复 | 无提前投递、无漏采集；idle 后只新增原 thread 的一轮 |
| 同一 App 联系两个不同 peer | 目标隔离、按原 session 单飞，不串消息 |
| 长期订阅、另一 talk 或在途计划冲突 | 外发前确定 owner；冲突零外部写入，无两份自动回复 |
| start/send 请求重试与正文冲突 | 同请求同内容只创建一份原记录；冲突零新增外发 |
| approval/auto/always、禁用和权限收紧 | 沿用权威策略；无人工直发提权；审批前外部写入为零 |
| 重复 ingest、daemon 重启与 App 启动超时 | 水位连续、消息不漏、unknown 不盲投第二轮 |
| App owner 消失、cwd 变化、thread 归档 | 保留原身份与队列，明确阻塞，不后台 resume 或 fork |
| 模型先等待、收到回复后处理、再主动 close | turn 结束不关监听；完成后实际调用 close；晚到回调不复活 |
| close 时新消息、待审批或 unknown 外发并发 | 未决工作阻止普通 close；旧水位 close 拒绝；终态与派发 fencing 一致 |
| 租期到期与人工取消 | 停止新增 trigger，旧审批不再有 claim 权限，在途外发先对账；不谎报业务完成 |

L3 最小验收必须同时看到：首条测试消息的下游证据、对方回复、原 App 同 thread 新 turn、
Agent 的显式 close 与关闭后不再回流。fake IPC 通过、后台同 ID resume 或本地 `sent` 都不能
替代这条证据。L1 已覆盖事务、审批、快速回复、busy/unknown、账号/权限切换、首发失败交还、关闭竞态、
历史裁剪 pin 与 HTTP 就绪后恢复。L2 已用生产 Codex app_server / gpt-5.6-sol 验证实际 CLI/API
的待审批回复和主动 close；fake App 仅承接 PollOnce 生成的原始输入，不代表真实 Desktop 联调。
命令、通过与失败记录的范围见 [验证记录](verification/agent-app-talk-2026-10-21.md)。后续真实联系人
回复回流与主动 close 已验证；关闭后新消息不再回流的额外真实场景未执行，busy 原生 Queue 的分层结果见验证文档，不继承旧闲时回流的通过结论。

## 首版实现与恢复约束

- 原始消息归档与归属引用顺序提交，但从归档前到引用提交始终持有短配置读租约，close 不能插入
  二者之间。归档成功、引用提交前退出时，旧扫描边界使该页重读；已经提交的引用按消息 ID 去重。
- 未交付 Pending 与活跃 Buffered 引用被既有消息归档保留，不能被常规 5,000 条历史裁剪删除；
  App 恢复空闲后逐批投递。这里保留的是未处理输入所必需的资源，不创建第二份正文数据库。
- 首发失败或待审批到期时，缓冲消息按原订阅触发规则写成一个确定 ID 的交还 Round；状态和
  Round 同事务提交。重启只排队，沿既有 HTTP 首请求就绪闸激活，不能在本机工具 API 可用前启动。
- 首发未成功且仍有待交还 Buffered 时，普通 close 返回 pending_messages，先由下一轮 poll 完成交还。
- 已到期绑定的 sending/unknown 外发继续阻止同源自动外发；人工对账只登记事实，不重启旧监听
  或执行已失效代次的计划。当前没有 talk 专用取消/续租命令，审批仍用既有批准/忽略入口。
- origin_status 是最近一次 App 观察结果；daemon_running 单独报告，不把已保存 session ID 当成
  当前 App 在线证明。状态显示 blocked/unknown 时先检查原 App 与平台事实，不能换请求 ID 盲重试。
- 回滚旧二进制前应先结束所有临时绑定、核对未决动作并备份数据。旧版本不认识 talks KV，不能
  依赖旧版本继续持有临时路由权限或恢复它的 trigger 生命周期。
