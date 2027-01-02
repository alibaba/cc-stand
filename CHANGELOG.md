# Changelog

## v3.1.0 (2026-12-07)

### Public Open-Source Release
- **公开开源基线**：切换 Go module 为 `github.com/alibaba/cc-stand`，默认 `distribution: oss`，剥离内网端点、Aone Issue 通道与遥测上报，新增 `check-public-boundary.sh` 与 GitHub Actions CI/Release 工作流。
- **公开分发通道**：提供 GitHub Releases 多平台 CLI + 内嵌 Web 控制台归档、公开 npm 包 `cc-stand` 与 `go install github.com/alibaba/cc-stand/cmd/cc-stand@v3.1.0`。
- **15 类 Agent CLI 接入**：在原有基础上完成声明式多 CLI 底座对齐，补齐 `antigravity`、`deepseek`、`kimi`、`pi`、`qwen`、`qoderclicn`、`traecli` 等适配器。
- **主干稳定性与安全加固**：合入按订阅分类清理本地记录、群聊缺 anchor 时按 mention 锚定提问人、cleanup 失败 runtime 有界自愈、Windows 进程树级回收与 Proxy 续发提示词对齐修复。

## Unreleased

### 事项归建立它的那条 CC，可以长期跟进

- **别的 CC 不能再改**：同一个对话里，只有建立事项的那条 CC 能更新和结束它，别的 CC 只读。这条 CC 换了 Stand，
  事项先停住，等你确认。升级之前建的事项不受影响。
- **经过只增不改**：新增 `mission note`、`mission expect`、`mission reopen`；目标、背景和进展每次被覆盖，旧版都留下。
- **长期跟进**：在事项详情里打开。开着时只有你能结束；太久没有新记录，会列进动态的「待你处理」。
- 用法见[跟一件几周的事](docs/user-guide/long-running.md)。

⚠️ 状态库迁移到第 15 版，升级前请先停服并备份完整数据目录，
详见[部署指南](docs/user-guide/deployment.md#升级到事项台账-schema-15)。

### 处理入口改为事件收件箱；Stand 对话不再依赖「我自己」对话

所有会开出新轮次的外部触发（对话消息、控制台指令、和 Stand 说话、手动与定时的主动发起）现在先写入
`state.db` 的事件收件箱，再由派发器交给处理链。设计见 `docs/event-pipeline-design.md`。

可见的变化：

- **和 Stand 的对话是独立的**：没有连接钉钉（没有「我自己」对话）时也能和 Stand 对话；不同 Stand 的对话、
  和各个钉钉对话之间不再互相排队；新会话不再读到「我自己」单聊的画像和风格。轮次的 `subscription_id`
  为 `standchat_<stand id>`。升级前的 Stand 对话记录仍在对话页里。
- **叠加 CC 不再等对话自己的轮次**：每条叠加 CC 各自排队，和对话自己的处理并行；整体并发仍受
  `runtime.max_concurrent_sessions` 约束。
- **已接收、还没处理的消息不再因重启丢失**：消息在聚合窗或等待触发的上下文里时进程退出，下次启动会
  重新交给对话处理（6 小时内接收的）。

⚠️ **升级前请先停服并备份完整数据目录**。状态库会依次迁移到第 14 版，包含第 10 版新增的 `events` 表。
旧版无法直接打开升级后的 `state.db`。回退时需一起恢复升级前的数据、二进制和 Web 资源，
详见[部署指南](docs/user-guide/deployment.md#升级到语义匹配-schema-14)。

对 Agent 适配器的影响：叠加 CC 会话的 `CC_STAND_PROXY_SUBSCRIPTION_ID` 带通道后缀
（`<对话 id>~cc:<CC id>`），绑定文件为 `tool-context.<CC id>.json`；`cc-stand` 命令原样带回即可，
不需要解析。对话自己的会话不变。

### ⚠️ Antigravity 迁移至官方 `agy acp`，不再支持仅提供 `agy -p` 的旧版 CLI

Antigravity 适配器现在通过 `agy acp` 在标准输入输出上运行 ACP v1，移除旧的 `agy -p` + `--conversation` 调用方式。升级前请先确认本机 CLI 支持 `agy acp`（执行 `agy acp --help` 检查）；旧版仅支持 `agy -p` 的 CLI 升级后将无法运行，且出错时不会回退到打印模式。升级后旧托管会话首次运行会建立新的模型上下文，订阅历史、记忆与业务执行记录保持不变。

### 修复 SSE 经反向代理被缓冲

`GET /api/events` 现在连接建立时立即发出响应头，并返回 `X-Accel-Buffering: no`。此前经云桌面流网关
访问时响应被缓冲，控制台收不到实时事件，只能靠轮询刷新。

### ⚠️ 触发关键词匹配改为大小写不敏感

订阅的 `trigger_keywords` 现在统一做大小写折叠后匹配：配置 `task-intake` 会同时命中
`Task-Intake` 与 `TASK-INTAKE`。此前只有大小写完全一致才命中，英文与混合关键词会静默
漏触发（中文关键词不受影响，所以自测很难发现）。

这是**放宽**方向的行为变更：原本能命中的消息仍然命中，但一个订阅可能开始对以前不触发的
消息起轮次。若你依赖大小写来区分关键词，请把触发范围改用 `trigger_scope` 或补充更具体的
关键词。空白与标点仍然有意义：`task intake`（空格）**不会**命中 `task-intake`（连字符），
需要覆盖时把变体分别写进 `trigger_keywords`。

另外，空白关键词（`""` 或纯空格）不再命中所有消息。此前它会让包含判断恒为真，等于把该订阅
悄悄放宽成 `trigger_scope: all`。

### Fixed
- **Windows 一键安装不再依赖 PowerShell 脚本**：Windows 发布产物内嵌官方 `dws.exe`，WebUI 从内嵌 payload 校验 SHA256 与版本后原子落盘，失败保留旧版本；安装状态（installing/success/failed、实际版本与路径）回传控制台。此前 `install.ps1` 在 ConstrainedLanguage 下报 `ConversionSupportedOnlyToCoreTypes`，且后端只返回 `opened`。Windows 登录入口同时改用解析后的绝对 `dws.exe` 并注入渠道/应用环境变量。
- **A2A 未配 token 时可能成为无鉴权控制面**：`a2aBearerGuard` 在 `auth_token` 为空时直接放行（这是文档化的本地委派用法），因此一旦 `runtime.server_addr` 绑到非回环地址（`0.0.0.0:8420`、`:8420` 这种空 host 形式也是绑全部网卡），`/a2a` 与 `/a2a/agent-card.json` 就是一个无鉴权的 JSON-RPC 入口，可驱动一次 agent 轮次——在 `send_policy: auto` 的订阅上意味着真实外发。现在 `a2aMountDecision` 只在「有 token」或「只绑回环」时挂载，否则拒绍并记 Error（含修法提示）；回环下无 token 仍挂载但记 Warn。已有行为（配了 token 就要 Bearer）不变。**同笔修掉一处会让这道闸门失效的取值错误**：判据此前读的是配置里的 `runtime.server_addr`，而 `cc-stand server --addr` 在 `net.Listen` 之前就覆盖了它 ⇒ 「配置写 `127.0.0.1:8420`、启动带 `--addr 0.0.0.0:8420`」这个**正是闸门要拒的组合**会照常挂载，agent-card 里公布的 endpoint 也会指向一个没在监听的地址。现在挂载判据与公布的 endpoint 都取进程实际绑定的地址（`Server.serverAddr()`：`--addr` 覆盖后的 `listenAddr` 优先、config 兜底，与 `/api/status` 和更新流程同一口径），Error 日志同时打印生效地址与配置地址，两者不一致即说明被 `--addr` 覆盖。
- **`cc-stand status` 把「拿不到数据」渲染成否定事实**：`dws` 与 `schedule` 两个块的 `apiGet` 错误被 `_ =` 丢掉，于是请求失败时零值响应会渲染成 `dws: not installed` 与 `schedule: disabled, 0 active / 0 total`——调用方（人、脚本、其他 Agent）无法区分「服务没答」与「真的没装/真的关着」。这与 P3「缺版本戳归 `unknown` 而不默认健康」同构，现在两个块失败时都渲染 `unknown (无法读取…: 原因)`。同时把**身份退化**从「authenticated」里拆出来：`SelfOK=false && SelfDegraded=true`（get-self 失败但 fallback 已验证认证）时渲染 `degraded — 已登录但身份不可用…`，因为它会静默拖垮 `isSelfMessage` ⇒ owner-reply guard 与出站归属都不参与判定，而旧文案对此零提示。**JSON 面同步修好**：`--json` 分支此前只输出 `dws`/`schedule` 结构体与 `inbox_count`，四个 `apiGet` 错误全被丢弃 ⇒ 拿不到数据时输出 `installed:false / authenticated:false / schedule_enabled:false / total:0 / inbox_count:0`，而这条修复点名的调用方（脚本、其他 Agent）读的正是 JSON 面。现在每个块多一个同级错误字段（`dws_error` / `schedule_error` / `inbox_error` / `daemon_error`，数据可信时为 `null`），纯附加、不改既有字段；文本面的 `inbox:` 行在拉取失败时也改为 `0 item(s) (unknown: 无法读取 inbox: …)`，不再让「读不到」长得像「没有积压」。另外 `dwsSummary` 里 `SelfDegraded` 的 case 此前排在 `len(IdentityProfiles) > 0` 之后，而两者可以同时成立（`IdentityProfiles` 按配置的 profile 逐个 append，与身份是否解析出来无关；`SelfDegraded` 恰在一个身份都没解析出来时置起，身份修复路径保存 primary 失败时也会）⇒ 降级事实被较轻的「账号身份待补全」文案吞掉，运维看不到 owner-reply guard 与出站归属已退出回路，现已把 degraded 提前。
- **同一轮的两份回复会被批量审批双双放行**：2026-09-16 实测一次真实重复外发——同一会话 6 秒内收到两条几乎相同的回复，分别来自轮次条（`…-rdl…`）与它的 execution 兄弟条（`…-exec-…`），两个 item 各带一份独立 Action Plan，owner 批量审批时双双放行。本机 18 个已适配订阅里 **12 个是 `approval`**，所以「批量审批」这个最自然的运维动作在最常用档位下**必然**双发（`auto` 档没双发只是接管时序的巧合）。现在投递前多一道**同源重复闸**（G3）：同源判据以 P8 的 `OriginItemID` 链接为主（确定性、无需启发式），无链接时回退到「同会话 + 同锚点或触发消息交集 + 10 分钟窗口」（窗口取值有 L4 实测**观测**支撑：整轮外发 106/120s ⇒ 600s 是它的 5.0×；建轮次 18/43/46s 属另一个量纲。**不是「覆盖」关系**——被采样的「触发 → 建轮次」是滚动静默窗，代码不设上界）；命中则 attempt 置 `skipped` 并写**机器可读原因** `delivery_blocked_reason=duplicate_outbound_same_turn` + `delivery_blocked_ref=<item>#<action>`（已进 `inbox` 的元数据视图）。同源扫描同时覆盖**当前 attempts 与 `ActionPlanHistory`**：兄弟项那条已发的 reply 一旦被 re-plan 归档，只看当前视图就会放过第二次外发，而全仓另外 9 处同类判定都扫 history。命中归档时日志带 `duplicate_archived=true`（`blocked_ref` 指向的 action 不在当前视图里，元数据视图只投影当前 plan）。三条不变量：**只拦 `reply`**（react/todo/recall 不拦）；**已审批不等于 override**（批量审批正是事故本身，`RetryActionPlan` 也不能绕过——它从不重试 skipped）；**不做事后撤回**。拦下后该轮**不会**被置 `ignored`（它确实产出了答案，只是不该成为第二个声音）。
  ⚠️ **两条已按实测收窄的承诺**（2026-09-18 评审复现 + 我方按代码链核实，详见设计文档）：
  ① **operator 的重发路径比原先写的窄**——原文写「`cc-stand reply <id> <text>` / 控制台直发」，但被拦的轮次仍会被 finalize 成 `sent`（finalize 只看有没有 reply action，不看那条 attempt 是否 `skipped`），于是 `cc-stand reply` 返 `already_sent`、控制台 reply 报 already sent、`RetryActionPlan` 在 item 层就短路（且报错文本指向「未审批」这个错误方向）、`recoverActionPlan` 落回 `draft` 后重批又被 `continue` 掉 ⇒ **只有控制台直发（DirectSend）真的走得通，而它落成一条不挂 origin 的新条**。P3 的审批面因此不只是「暴露冲突」，它是唯一能恢复本轮外发的入口；要不要改终态语义属 owner 取舍，已在 MR 上提问。
  ② **G3 不是「最后一道确定性防线」**——它是 check-then-claim：同源扫描在事务之外，`MutateItem` 只原子地写自己那一条 attempt，`ExecuteActionPlan` 入口无锁、claim 只取读锁，审批是按 item 的单个 HTTP 请求并在该请求内联跑完 ⇒ 同一订阅两个 item 并发时双方都扫不到对方未落地的 attempt，**双发可复现**。当前保证是「依次投递时确定性成立；并发时只把窗口收窄到一次扫描 + 一次 `preflightReplyAction`（含平台适配器调用）的长度」。真正闭窗需要锁内同源发现 + claim 哨兵（新的 store 读法），排期归 owner；P2 的 G1 能覆盖其中一部分并发面。设计、失败模式与分期见 `docs/duplicate-outbound-gate-design.md`。
- **自己发出的回复被当成新入站消息（平台改写了正文）**：实测真实轮次（引用口径统一到**带 build 签名**的那一次：2026-09-17、生产 build `636c8f008`，发出 123 字含 `1)` ⇒ 回读 142 字、`1.` 开头 + 19 字签名；另有 275→293 一组数字是同日一次已授权 R5′ L3 探针上、自聊另一个轮次的同类改写观测，原始记录留在 `docs/bug-outbound-echo-reprocess.md`；两处数字曾并存于文档与代码注释，容易被读成同一次实测的两个版本）——markdown 有序列表被重编号（`1)` → `1.`）且末尾追加了签名行，于是内容指纹必然对不上、回显过滤放过它，**自己的回复建了一个新轮次**、花掉一次 proxy turn，最后靠模型自己判断「自聊回显消息」才停下（违反「归属判定必须是确定性代码」）。现在摄取侧的回显判定改为 `outboundEchoFilter`：**ID 级证据**（发送回执绑定的 `RemoteMessageID`）**或**内容指纹，任一命中即视为回显；`syncMessages` 与 profile ingest 两条路径共用同一份判定，且两腿由**一次** inbox 扫描产出（此前每 tick 每订阅要扫两次，而该读法持 store 写锁并逐条拷贝+排序）。被丢弃的回显会留一行**生产可见**的归因日志（`skipping outbound echo`，**Info** 级——非测试代码没有任何 level 开关，默认 handler 是 Info，Debug 在线上永不输出；带 `evidence=remote_id|content` 与 `path=sync|profile_ingest`，只有标识符不含正文），并按 `(订阅, 消息 id, 证据腿)` 去重：`sync_cursor` 只在真的写入消息时推进，所以一条被丢弃、又恰好是最新的回显会在每个 tick 被重新拉回并重新丢弃，不去重就是每 tick 一行。⚠️ **该修复是必要的但不充分，已上生产后实测证伪了自己的时序假设**：`RemoteMessageID` 在发送后拿不到，而原因比初版写的更硬——绑定器**确实**在发送路径上被同步调用（`sendReplyAction` 里 `State == DeliveryConfirmed && MessageID != ""` 那一支），但 DWS 适配器的 `Deliver` 只返回 `DeliveryAccepted`/`Rejected`、**永不返回 Confirmed 也永不带消息 id**（非测试代码里 `DeliveryConfirmed` 的唯一生产者是 `NormalizeDeliveryStatus`，只经 `ObserveDelivery`/`QuerySendStatus` 可达）⇒ 那一支对 DWS 恒为死分支，id 只能来自一次回执**查询**；而查询腿被 `age > 15min` 的迟到确认门挡着，两条内容哈希腿又被平台改写打穿。可判的表述是：**正文被改写时，ID 腿在发送后 15 分钟内不存在任何可能的输入源**。实测：22:30:07 发出 123 字正文（含 `1)`），22:32:10 仍建了一个回显轮次（入库 142 字、`1.` 开头 + 19 字签名，attempt 的 `remote_message_id` 为 None）。补完已按 owner 选定的 **A+B** 落地：**A** 在每轮询对账里加一道**及时绑定 pass**（`needsPromptReceiptBinding`：`sent` 且未绑定且有 `RemoteTaskID` 且 age ≤ 3 分钟 ⇒ 立即查回执绑定，不给发送路径加延时；成本按**符号界**记：每 attempt 每 poll cycle 至多一次查询，上界 = 窗口 ÷（`listen_interval` + 该 cycle 自身耗时），1s 默认档理想上界约 180 次、`listen_interval ≥ 3min` 的部署为 0 次——原先写的「最多 ~6 次」只在 30s 档且 cycle 耗时可忽略时近似成立）。A 有一个**同轮次顺序前提**：对账在采集/摄取循环之后才跑，所以只有回执早到至少一个 cycle 时才抢得到；**B** `enqueueMessage` 里 **AI 标识的 self 消息不再触发轮次**（仍入库进上下文；`trigger_scope: me` 作为 owner 的显式选择保留旧行为；`/cc-stand` 命令路径不受影响，它在 enqueue 之前就被接走）。**B 的真达面只有 `trigger_scope: all`**：`none` 在规则前早返回、`others`（默认档）在 `shouldTrigger = !isSelf` 就挡住 self、`me` 被规则自己排除 ⇒ 本机 33 个订阅条目里显式 `all` 只有 2 个，改动面是 2/33（已按档位钉进测试）。B 把「回显不建轮次」从**模型判断**变成**确定性代码**，且不依赖任何绑定时序。证据、边界与测试见 `docs/bug-outbound-echo-reprocess.md` 的「ID 级回显证据」。
- **headless 整份配置编辑必然失败**：`cc-stand config edit` 此前从不携带 `If-Match`，而 server 对整份配置写入强制要求该前置条件，因此这条 WebUI 之外唯一的 headless 改配置路径对当前 server 100% 失败，且失败发生在编辑器关闭之后（用户以为已改成功）。现在读取时保留版本戳、写入时自动携带；遇到其他客户端并发修改会重新拉取最新配置并重开编辑器（有界重试），不静默重放陈旧文档，编辑内容在任何失败分支都落盘并给出真实路径。
- **同账号多实例下单聊静默失效**：同一个钉钉账号被多个消费方共用时（例如云端数字员工实例秒级先回、本机 cc-stand 30s 轮询），另一个实例发出的消息在 DWS 层与本人手动回复不可区分，pre-round 闸会把本机实例对所有单聊静默关掉——不报错、不告警，Inbox 里只有一行 `ignored`。pre-round 闸现在由独立的 `skip_pre_round_if_owner_replied` 控制（缺省继承 `skip_if_owner_replied`，存量配置行为不变），可以只关 pre-round、保留发送前防重复；被跳过时忽略理由会带上触发判定的那条 self 消息 id 与时间，不再需要读源码定位。
- **owner-reply 归属判定改用正向证据**：R1 落地后「对等实例」一度是**排除法**得到的结论（非本地内容指纹 + 带 AI 标识），而本实例自己的出站能逃出内容指纹有三条口子——投递对账把 attempt 降级出 `sent`、echo 窗（10 分钟）与 `replyBindingWindow`（15 分钟）之间的间隙、发出与回读之间改过 AI 披露文案或 @ 目标。这三种情况下自己的消息会被记成「对等实例（同账号的另一个 AI 消费方）」：结论安全（自己发的本就不应触发 guard），但归因是猜的，而 operator 看到的文案把它写成已确认的事实。现在归属由正向证据给出，并**分两档**：**ID 级确证**（本实例记录过的 `RemoteMessageID`，任何投递状态；或本轮已发 reply attempt 的 remote id）与**内容级或然**（仅指纹相同，回答「同文」而不是「同发送者」）。两档对要不要发的结论等价，但只有 ID 级能支撑「平台标识已移动」的告警；日志带 `local_outbound_evidence` 字段点名是哪一档，内容级命中另有一条 Info 明说「非 ID 级」。三条口子（对账降级出 `sent`、echo 窗 10 分钟与 `replyBindingWindow` 15 分钟的间隙、发出与回读之间改过披露文案/@ 目标）由 ID 级那条腿覆盖。已知边界：remote id 集合只扫**内存驻留**轮次，重启/逐出后早期轮次的 id 会退出集合（影响观测面、不影响判定）。附带修好一个检测面：钉钉把「标识改名/缺失」映射为肯定的 `no`，所以 F3 在钉钉侧与真人手打完全同形、无日志——现在一条**能归属本实例**却被报成「非 AI 发送」的消息会触发 `slog.Warn`（`outboundProvenanceConflict`），这是钉钉侧唯一可观测的 F3 信号。
- **对等实例的回复被当成「本人已回复」**：owner-reply guard 原判据是「trigger 之后出现 self 消息且不是本实例的回显」，于是同账号的另一个 AI 消费方（云端数字员工、另一台机器的 cc-stand）先回一句，就会被当成「本人已回复」，本机对该单聊从此静默失效（Inbox 里只有一行 `ignored`，无报错、无告警）。DWS 历史消息确实不带「哪个实例」，但**带「是否 AI 发送」**（`messageAiSendFlag`，此前全仓零消费），而「是不是本实例发的」本来就能由出站绑定回答，所以归属可以确定性推导而不需模型猜。新增 `platformapi.Message.AgentSent` 三态（由 dingtalkdws 适配器映射；钉钉对真人手打不带该字段，因此「缺失」在该平台是肯定的 no），guard 判据收窄为「非 AI 发送」才触发，两道闸（pre-round 与发送时）同步；对等实例的出站不再抑制本轮。命中证据新增 origin（`本人手打` / `未见 AI 发送标识，按保守方向视为本人`），日志只记消息 id 与时间戳、不记正文。存量归档消息无该字段属正常（附加字段、无需迁移）。⚠️ **平台无信号时的 fail 方向是一个具名常量 `unknownAgentSentOrigin`**，当前保守地视为本人（即保留旧行为：宁可不发也不抢话），对端来文主张改为「视为对等实例、本机照常补答」——属产品取舍，**待 owner 追认**。
- **CLI 与 server 构建不配对无法自证**：`cc-stand doctor` 与 `cc-stand status` 现在比对 CLI 与运行中 server 的构建戳，给出 `match` / `mismatch` / `unknown` 三种结论；缺版本戳与 server 不可达都归为 `unknown` 而不默认健康。428/412/409 这类协议性错误的报错会附上「可能构建不配对，跑 doctor」提示。
- **flag 写在位置参数之后被静默忽略**：`subs show <id> --json` 此前会输出 YAML 且无任何告警（Go 的 flag 解析遇到首个非 flag 参数即停止），脚本按习惯把 flag 写在末尾就会拿到错格式。取 ID 类命令现在支持 flag 写在位置参数前后任一位置；未定义或缺值的 flag 仍然报错而非吞掉。接受自由文本的命令（如 `subs proactive <id> <text…>`）保持原约定，以 `-` 开头的正文仍按正文处理。
- **文档教错 `trigger_scope` 取值**：用户指南与技能参考都写着 `trigger_scope: keywords`，而实现只接受 `all` / `others` / `me` / `none`，照文档配置会静默回落为 `others`，实际触发范围与预期完全不同。两份文档已修正；未知取值现在会在 `cc-stand doctor` 与 server 启动日志中显式告警（仍保持回落，以免已落盘的旧配置起不来）。
- **执行代理拿不到来源上下文**：execution 子进程此前只有 item id / exec id / session id，需要「按发送人授权」的工作流只能靠解析 item id 前缀反推订阅——那是轮次 ID 构造的实现细节而非契约，格式一变身份链就静默断裂。现在注入 `CC_STAND_EXEC_SUBSCRIPTION_ID`、`CC_STAND_EXEC_SOURCE_TYPE` 与 `CC_STAND_EXEC_SENDER_REF`（订阅内作用域、不可逆的稳定发送人句柄，不是 openId）；无法归因到唯一对端时句柄为空，按人授权必须 fail closed。

- **`delivered_msg_count` 被读成「外发条数」**：该字段是**已投递给 agent 的入站消息数**（turn 输入游标，`msgs[DeliveredMsgCount:]`），与发到钉钉几条无关：一个只发出 1 条钉钉消息的 `sent` 轮次完全可能是 3（该轮聚合了 3 条入站消息）。对端团队据此误判过「status=sent 但静默失败」，花掉 20 分钟取证（实际三条均已送达）。`inbox` 的元数据投影已把它改名为 `agent_input_msg_count`（文本视图 `agent_input_msgs`），`bridge/types.go` 与该视图的文档都写明「外发对账只能用 `action_attempts`」；**持久化字段名不变**，旧状态文件照常读取。

- **hermes session id 回读与展示**：hermes 会话从 usage 报告回读每轮真实会话 id（非零退出、`usage.failed` 且无输出、usage 解析失败都保留最后一条已完成 session 的 id），用于控制台展示、handoff 记录与 `hermes --tui --resume <id>` 人工回看；daemon 重启后从持久化的 id 恢复展示。**更正（2026-08-26）**：此条原描述「从第二轮起用 `--resume` 续接上一轮上下文」已撤销——在已核实的 hermes v0.20.0 上 `-z` oneshot 路径丢弃 `--resume`，跨轮连续性实际由每轮重建的 session bootstrap 承担，见 `docs/agent-interaction-verification.md` 2026-08-26 条目。hermes 仍只能用于 `execution` 角色，`subscription_proxy` 封禁维持。
- **qoder agent SDK entrypoint 调用报错**：qodercli 的 "Agent SDK entrypoint" 校验要求 `--print`/`--input-format`/`--output-format` 三个 flag 同时显式存在，但 qoder session 每轮只传了 `-p`（print）和 `-f`（output-format），从未传 `--input-format`，导致 qoder agent 类型一律以 `sdk_invalid_args: ... inputFormat=undefined` 报错。现在每轮调用都补上 `--input-format stream-json`，与 claudecode agent 一致地同时声明输入/输出格式。（issue #680486）
- **cc-stand execution 失败通知**：detached/foreground execution 启动或运行失败时会回写 internal result，触发 `failed` 浏览器通知，并把 execution session run 标记为 failed，避免报错后停在 running 状态。
- **cc-stand execution 状态目录**：execution registry、run 记录和 memory 现在写入 `runtime.data_dir/execution-workspaces/...`，不再在代码仓库根目录创建 `.cc-stand-execution.json` 或 session 状态目录；agent cwd 仍使用配置的代码仓库目录。
- **cc-stand execution 恢复命令**：execution session 记录 `agent_type` 和 `agent_work_dir`，Web 控制台按创建该 session 的 agent 类型生成恢复命令，例如 Codex 使用 `codex exec resume`，Claude Code 使用 `claude --resume`。
- **cc-stand agent 类型配置**：订阅高级配置中的 `proxy_agent` / `execution_agent` 可以直接写已注册 agent 类型（如 `codex`），bridge 会继承对应角色默认 agent 模板并覆盖 `type`。
- **cc-stand runtime 缓存刷新**：全量配置更新和单个订阅更新都会停止旧 agent runtime，下一轮消息按最新 `proxy_agent` / `execution_agent` 配置重新启动，避免 Web 切换 agent 后继续使用旧会话。
- **cc-stand runtime execution 展示**：`/runtime` 现在用 `agent_work_dir` 作为本地代码目录和分组依据，execution state workspace 只作为内部状态目录；execution session 列表也会返回关联订阅和最近 item，确保中间事件能归到正确 thread。
- **cc-stand execution 中断**：用户中断外部 detached execution 后会清除 `async_exec`，后续 event/result 回调不再重新注入中间过程或创建结果轮次，避免已中断任务又回到运行时视图。
- **cc-stand detached execution 中断**：`cc-stand execute --detach` 启动后会向 server 登记子进程 PID；用户中断时 bridge 会向该 detached 进程组发送中断信号，避免只改 UI 状态但后台任务继续跑。

### New Features
- **Inbox 元数据视图**：`cc-stand inbox list` / `inbox show` 新增 `-metadata-only`，输出不含消息正文、raw DWS 载荷（`openConversationId`、`senderOpenDingTalkId` 等）、发送人显示名与任何 agent 文本，只保留 ID、状态、时间、来源、计数、decision action 与投递状态，可安全落日志或交给 agent。采用白名单投影，后续新增字段默认不进入该视图。`inbox show` 的**文本**与 JSON 两种元数据视图读同一份投影，安全边界不取决于有没有加 `-json`；两者都带出关联轮次。
- **Inbox 待处理口径与 Web 对齐**：`cc-stand inbox list -open` 采用与控制台 badge 相同的开放条目规则。`pending_reply` 是「Agent 对你说」而非等待清理的待办，控制台早已如此处理，CLI 此前却把它当普通开放行展示，使已结束的控制台轮次看起来像长期积压。
- **轮次互链**：一次 detached execution 产生的两条记录（承载终态 decision 的执行结果轮次、承载原始消息的原始轮次）此前只能靠解析 ID 前缀关联，运维核对「这轮到底有没有外发」时两个视图互相矛盾。现在结果轮次与进度轮次带 `origin_item_id` 显式回指，`cc-stand inbox show` 会顺链列出关联轮次及各自 decision。
- **订阅级 owner-reply 双开关**：`subs edit` 新增 `-skip-if-owner-replied` 与 `-skip-pre-round-if-owner-replied`（后者支持 `inherit` 恢复继承），Web 控制台单聊高级配置里两个开关并排展示。此前这两个字段没有 CLI flag，只能走整份配置写入。

- **全局规则全屏编辑与预览**：设置页「补充规则」的「全局执行规则」「全局回复规则」输入框支持点击右上角图标展开全屏，全屏内可在「源码」和「预览」之间切换，按 Markdown 渲染当前编辑内容，按 Esc 退出。规则写长后不再挤在五行小输入框里，排版和结构可以边写边核对；保存方式不变。
- **发版自带 DWS 二进制**：linux/amd64 与 darwin/arm64 发布产物内嵌钉住版本（当前 v1.0.57）的官方 DWS 二进制，SHA256 校验后按 `internal/bundledws/pinned.json` 钉住。本机无 dws 或低于门禁 1.0.55 时，npx 启动器、`cc-stand doctor`、daemon 启动与 `cc-stand dws install-bundled` 会离线落盘 `~/.local/bin/dws-official` 并安装现有 wrapper，解决沙箱无法访问 GitHub/Gitee 附件的一键升级失败问题；未内置时回退原有在线安装与「一键升级并修复」。
- **QQ Bot inline keyboard**: add support for inline keyboard buttons and INTERACTION_CREATE events. Permission requests now render as clickable buttons instead of text replies. Requires enabling the INTERACTION capability (bit 26) in the QQ Open Platform bot settings.

### ⚠️ QQ Bot Intent Configuration Change
The default intents for QQ Bot now include `INTERACTION_CREATE` (bit 26, value `1<<26`). If you previously set a custom `intents` value without this bit, inline keyboard buttons will not work — update your `intents` to include bit 26. If you use the default intents, no action is needed. See `config.example.toml` for the new `intents` option.

## v1.4.0-beta.2 (2026-06-16)

### New Features
- **独立的 `a2a:` 配置段**：A2A 行为不再只能从 loopat agent 自动派生，可在 `~/.cc-stand/config.yaml` 顶层 `a2a:` 段显式配置：
  - `enabled`：是否挂载本地 A2A server（缺省 = 能解析出后端就挂）
  - `backend_agent`：A2A server 桥接到 `agents` 里的哪个 agent（按 key 名；留空自动选第一个 `type: loopat`）
  - `card_name` / `card_description`：覆盖 agent card 展示信息
  - `auth_token`：非空时，本地 `/a2a` 端点与 agent card 需带 `Authorization: Bearer <token>`
  - `targets`：注册命名的外部 A2A agent（`name`/`url`/`card_url`/`auth_token`），供 `cc-stand a2a --target <name>` 使用
  - `cc-stand a2a` 客户端新增 `--target <name>`（按配置解析），默认本地桥会自动带 `a2a.auth_token`
  - 完全向后兼容：不写 `a2a:` 段时行为与 v1.4.0-beta.1 一致（自动暴露 loopat）。
  ```yaml
  a2a:
    enabled: true
    backend_agent: custom_agent      # 留空则自动找 loopat
    card_name: my-loopat-bridge
    auth_token: "<可选-本地端点鉴权>"
    targets:
      - name: local
        url: http://localhost:8420/a2a
        auth_token: "<同上>"
      - name: some-external-agent
        url: https://other.example.com/a2a
        card_url: https://other.example.com/.well-known/agent-card.json
        auth_token: "<对方-token>"
  ```

## v1.4.0-beta.1 (2026-06-16)

### New Features
- **A2A (Agent2Agent) 调用能力**：新增 `a2a/` 包，实现 A2A 协议的最小可用子集（JSON-RPC 2.0 `message/send` + agent-card 发现）。cc-stand server 自动把配置的 loopat agent 暴露成一个 A2A agent（agent card 位于 `/.well-known/agent-card.json`，JSON-RPC 端点位于 `/a2a`）。新增 `cc-stand a2a "<task>"` CLI 客户端，proxy/execution agent（qodercli、claude 等）可通过它按需把子任务委托给 loopat 并取回结果。proxy 系统提示已加入该命令说明。仅在配置了 loopat agent 时挂载 A2A 端点。
- **loopat agent 接入**：新增 `loopat` agent（基于其 v1 REST + SSE API），可作为 proxy/execution/A2A 后端。

### Fixed
- **qoder 不读 system prompt**：qoder agent 此前完全忽略 `system_prompt`，导致作 proxy 时认不出身份、不调决策工具。现通过 `--append-system-prompt` 注入；并且因 qodercli 在 `-r` resume 时会丢弃该参数，注入系统提示时改为每轮全新会话。
- **qoder `normalizeMode` 不识别 `bypassPermissions`**：只匹配 `"bypass"`，导致退回 default 权限模式、Bash 工具被拒。现正确映射到 yolo。
- **qoder 会话 context 绑定单轮 turn**：turn 超时后整个会话失效（`context canceled`）；改为独立的会话级 context。
- **轮次卡死 / 投递游标**：空消息批次不再把状态卡在「处理中」；投递前失败不再错误推进游标；`重跑` 会重置游标以重新投递。

## v1.3.3-beta.4 (2026-05-28)

### New Features
- **`max_turn_time_mins`**: new config option — absolute wall-clock cap per agent turn that does NOT reset on tool-call events. Prevents long-running bash commands from permanently locking the session (#1091). Uses a two-phase shutdown: soft stop (10s grace) then force-kill. Session is preserved and resumed via `--resume` on the next message.

### Fixed
- **Web console 404 regression**: `make release-all` did not depend on `make web`, so release binaries were built without frontend assets when `web/dist/` was empty (gitignored). All routes on the management port returned `404`. Fixed by adding `web` as a prerequisite of `release-all` (#1136)
- **Slack @mention without space**: `stripAppMentionText` only matched `"> "` (with trailing space), so `@Bot/command` (no space) was forwarded verbatim to Claude instead of being parsed as a command
- **DingTalk `msgtype="picture"` dropped**: image messages delivered as `"picture"` (instead of `"image"`) were silently dropped. Both types now route to the image handler (#1128)
- **Feishu `require_mention = false` ignored**: the platform read `group_reply_all` but users set `require_mention = false`; now both are treated as equivalent (#1141)
- **AskUserQuestion resolved with empty answer**: delivery receipts and read-notifications (empty messages) were accepted as valid answers to `AskUserQuestion`, resolving it within ~500ms before the user could respond. Empty/whitespace content is now rejected (#1086)

## v1.3.3-beta.3 (2026-05-24)

Beta release with blackbox testing infrastructure, cursor/opencode agent support, and bug fixes.

### New Features
- **Blackbox testing framework**: Phase 1-2 blackbox testing with P0/P1/P2 coverage, config-switch, and NewEnvWithSetup infrastructure
- **Cursor/OpenCode agents**: add cursor and opencode agent support in blackbox tests

### Fixed
- **Core italic wrapping**: restore italic wrapping on reply footer
- **Feishu footer asterisks**: strip asterisks from footer to prevent Feishu markdown italic rendering
- **Kimi session UUID**: capture session UUID from stderr instead of stdout
- **Codex stdio sentinel**: add stdio sentinel for Codex app_server backend
- **Windows cross-compile**: add missing `CheckLinger` stub to `daemon/windows.go` and `daemon/unsupported.go` so `make release-all` succeeds for all target platforms

## v1.3.3-beta.2 (2026-05-09)

Beta release with Slack Assistant API, DingTalk improvements, MAX platform webhook mode, and numerous platform fixes. No breaking changes.

### New Features
- **Slack Assistant API**: support Slack Assistant API (Agent toggle) with natural on/off switching (#844)
- **DingTalk richText**: support richText message type for DingTalk platform (#828)
- **DingTalk image handling**: add DingTalk image message support (#828)
- **MAX webhook delivery mode**: add webhook delivery mode for MAX messenger platform with deployment docs (#818)
- **Claude Code env vars**: support project-level environment variables via `env` config section (#812)
- **display_mode enum**: add `display_mode` enum to replace boolean `quiet` config, with quiet/compact/normal/full options (#655)
- **Core reset_on_idle_mins default**: default to 30 minutes to prevent context drift (#494)
- **Claude Code custom system prompt**: add support for custom system prompt configuration via `system_prompt` option (#534)

### Fixed
- **Bridge security**: require token when Bridge is enabled to prevent unauthorized access (#408)
- **Feishu recalled messages**: handle recalled messages gracefully (#841)
- **Feishu media download failure**: notify user when media download fails instead of silent drop (#815)
- **WeChat video messages**: send video files as proper video messages in WeChat (#813)
- **WeChat incomplete delivery**: notify user on incomplete message delivery and enhance retry logging (#771)
- **Telegram private topics**: preserve private topic session keys (#804)
- **Kimi session UUID**: capture session UUID from stderr instead of stdout (#766)
- **Codex app_server config**: app_server backend should honor model/effort/provider config + add stdio sentinel (#837)
- **Codex progress rendering**: render progress in rich Card 2.0 format (#838)
- **Core ellipsis events**: suppress ellipsis-only events and handle context indicator in footer
- **Core Markdown table**: render inline formatting inside GFM table cells (#675)
- **Feishu user id resolution**: guard user id resolution against edge cases
- **Feishu thread topics**: skip quote injection in thread-isolated topics (#767)
- **Config display mode**: honor project display mode setting
- **Daemon restart**: add --force flag to daemon restart command (#736)
- **AskUserQuestion**: use question text as answers key for proper answer routing (#822)

## v1.3.3-beta.1 (2026-04-25)

Beta release with new agents, new features, and broad platform fixes. No breaking changes.

### New Features
- **Devin agent**: add Devin CLI as a first-class agent with full `/list`, `/mode`, and session management (#672)
- **`/ps` command** (replaces `/btw`): send a message to a busy session mid-turn; `/btw` kept as alias for backward compatibility (#620)
- **`!` shell shortcut**: use `!ls -la` as shorthand for `/shell ls -la`, with optional `--timeout` parameter (#658)
- **NO_REPLY suppression**: agents can return `NO_REPLY` to silently skip platform delivery, useful for cron/analysis tasks (#682)
- **Feishu shared WebSocket**: multiple projects sharing the same `app_id` now share one WebSocket connection with per-project `allow_chat` / `group_only` filtering (#613)
- **Message queue depth configurable**: new `[queue] max_depth` config option (default 5) (#690)
- **Claude Code opus[1m]**: add 1M-context Opus model option with shorthand descriptions (#660)
- **QQ Bot file send/receive**: full file attachment support with robustness checks (#685)
- **Bridge ImageSender/FileSender**: `cc-connect send --image/--file` now works through bridge protocol (#712)
- **Provider presets**: add NekoCode, VisionCoder, and AIHubMix to provider presets; add Trae CLI ACP and COCO ACP config examples (#739)

### Fixed
- **OpenCode image handling**: inbound images from WeChat/WeCom are now correctly passed to OpenCode CLI via `--file` flags (#717)
- **Slack Markdown**: convert standard Markdown to Slack mrkdwn format (bold, italic, strike, links, headings) (#680)
- **QQ Bot reconnect**: cancel stale goroutines on WebSocket reconnect to prevent race conditions (#678)
- **Gemini multiline prompt**: pass prompt via stdin to preserve newlines (#695)
- **Telegram HTML fallback**: upgrade silent HTML parse failures to Warn-level logs (#674)
- **Telegram /skills**: show Telegram-safe skill command format (#571)
- **Feishu webhook mode**: skip bot open_id fetch in webhook mode for private deployments (#696)
- **Reply footer**: suppress footer when only workdir is known (#701)
- **Web UI add-platform**: fix "project not found" error when adding a new platform to an uncreated project

### Contributors
Thanks to all contributors who made this release possible:
- @YoungShook — Devin agent integration, Telegram HTML fallback
- @Cigarrr — /ps command, NO_REPLY feature
- @vinnyxiong — Feishu shared WebSocket and allow_chat
- @happyTonakai — Shell `!` prefix and `--timeout`
- @AaronZ345 — Claude Code opus[1m] model
- @ferocknew — QQ Bot file support
- @soaringk — OpenCode image fix
- @Zx55 — Telegram /skills fix
- @zhaomoran — Feishu webhook mode fix
- @LyInfi — Reply footer suppression
- @meloalright — Trae/COCO ACP config examples

## v1.3.2 (2026-04-21)

Hotfix release: session filtering is now configurable and defaults to showing all sessions.

### Fixed
- **`/list` shows all sessions by default**: the session filter introduced in v1.3.0 (which hid sessions not created by cc-connect) was accidentally merged and caused confusion. The filter is now **off by default** — `/list`, `/switch`, and `/delete` show all agent sessions regardless of origin.

### Added
- **`filter_external_sessions` config option**: users who *do* want to hide externally-created sessions can set `filter_external_sessions = true` in `[[projects]]` to restore the old filtering behavior.
- **Comprehensive integration tests**: real-agent E2E tests for both Codex and Claude Code covering the full `/list` → `/new` → conversation → `/list` lifecycle with provider-based authentication (no env-var API keys required). Plus 9 adapter-level filter tests using real Codex/Claude Code session file fixtures.

## v1.3.1 (2026-04-20)

Patch release with critical bug fixes for session management, config preservation, and Weibo media support.

### Fixed
- **Session visibility (`/list`)**: historical Codex sessions disappeared after upgrade due to `AgentSessionID` being cleared on `/new` or provider switch without preservation. Added `PastAgentSessionIDs` tracking with legacy data migration so existing sessions remain visible.
- **Session naming (`/new xxx`)**: custom session names from `/new` were not mapped to the agent session ID for agents where the ID is established asynchronously (Codex, Qoder, Kimi, etc.). Added name mapping to all `EventResult` and `EventText` handlers across interactive, relay, and drain paths.
- **Config comment preservation**: `/provider switch`, `/model`, `/lang`, display settings, and TTS changes now use surgical text-level editing instead of full TOML re-serialization, preserving all comments, unknown fields, and formatting.
- **Codex `codex_home` path**: session listing, history, and deletion now consistently use the configured `codex_home` instead of hardcoded `~/.codex`.
- **Feishu card callback hint**: log a reminder when interactive card mode is enabled but `card.action.trigger` may not be subscribed.

### Added
- **Weibo image & file support**: send and receive images and files in Weibo DMs via base64 encoding within the WebSocket `send_message` payload. Implements `ImageSender` and `FileSender` interfaces.
- **Comprehensive session tests**: 12 new `SessionManager` unit tests covering `PastAgentSessionIDs`, legacy data migration, and version-based schema detection. 9 new `Engine` integration tests covering `/list` visibility across `/new`, provider switch, and real-world legacy data scenarios, plus end-to-end session name mapping tests for all three agent ID patterns (immediate, EventText, EventResult).
- **Config preservation tests**: 8 new tests verifying comment and field preservation for `SaveActiveProvider`, `SaveAgentModel`, `SaveProviderModel`, `SaveLanguage`, `SaveDisplayConfig`, `SaveTTSMode`, multi-project config, and global provider refs.

## v1.3.0 (2026-04-19)

First stable release of the 1.3 series. 555 commits since v1.2.1 with major new features, platform improvements, and broad community contributions.

### Highlights

- **Web Admin UI** — Full management dashboard embedded in the binary via `go:embed`. Project CRUD, session monitoring, cron editor, provider management, chat interface, and i18n (en/zh/zh-TW/ja/es). Use `cc-connect web` to open directly in the browser with auto-login.
- **Lifecycle Event Hooks** — New `[[hooks]]` config to trigger shell commands or HTTP webhooks on 7 event types: `message.received`, `message.sent`, `session.started`, `session.ended`, `cron.triggered`, `permission.requested`, `error`. Async by default, fail-open, non-blocking.
- **Skill Management** — New `/skills` page in the web UI with local skill browser (per-project, per-agent) and recommended skill presets fetched from remote.
- **Global Provider Management** — Add, edit, delete providers in the web UI; import from cc-switch config; per-agent-type provider presets with featured/star badges.

### New Features
- `cc-connect web` CLI command: auto-configure web admin, open browser with token-based login
- Feishu: auto-resolve `@name` mentions to clickable at-tags (`resolve_mentions` config)
- Feishu: multi-level reply chain recognition; done-emoji reaction after streaming
- Feishu: configurable progress display styles (compact/card)
- Claude Code: support CLI wrappers via `cli_path`; `/effort` command for reasoning effort; `auto` permission mode; `disallowed_tools` config
- Codex: runtime reply footer; preserve workspace app-server options
- Kimi CLI: new agent support
- Pi: new agent support
- Discord: preserve table formatting; proxy support; `@everyone`/`@here` broadcast
- Telegram: forum topic support; markdown table monospace rendering; command menu adaptation
- WeCom: configurable `api_base_url` for private deployments; file receiving via HTTP callback
- Weixin (ilink): personal chat platform with CDN media, QR setup, image/file/audio send
- Config: support `${ENV_VAR}` placeholders in TOML values
- Core: `/workspace init` with local directory paths; `/dir` directory history; `agent-sid` command; auto-compress context on token threshold; outgoing rate limiting
- Daemon: preserve proxy env in systemd service

### Bug Fixes
- Fix Windows cross-compilation (duplicate runas stub file)
- Fix web footer double 'v' prefix in version display
- Fix web modal overlay not covering full viewport (portal rendering)
- Fix provider preset cards: action buttons pinned to card bottom
- Fix web page content overlapping footer (global layout restructure)
- Fix Gemini image handling: save to workspace, prompt-based file references
- Fix Claude Code: unblock readLoop when child subprocesses hold stdout pipe
- Fix Codex: multiline prompt on resume; force-kill process group on stop
- Fix core: race condition during session cleanup; follow symlinked skill directories; persist agent_session_id; filter `/list` to cc-connect owned sessions
- Fix Feishu: slash commands in thread/reply context; user/chat name resolution in async goroutine
- Fix Telegram: UTF-8-safe command menu descriptions
- Fix TTS: don't send empty language_type to Qwen TTS API
- Fix config: `formatTOML` no longer strips user-set zero values
- Security: mask bridge token in `/api/v1/status`; path traversal protection for static files

### Contributors

Thanks to all contributors who made this release possible:

- [@leoliang1997](https://github.com/leoliang1997) — Feishu card rendering, auto-resolve @mentions
- [@xukp20](https://github.com/xukp20) — Provider env handling, skill discovery, Codex options
- [@boyu-zhu](https://github.com/boyu-zhu) — Telegram markdown table rendering
- [@RukawaKaede](https://github.com/RukawaKaede) — Claude Code CLI wrapper support
- [@meishaoqing](https://github.com/meishaoqing) — Feishu multi-level reply chain
- [@Zx55](https://github.com/Zx55) — Telegram command menu, symlinked skill dirs
- [@leighstillard](https://github.com/leighstillard) — Claude Code `/effort` command
- [@ht290](https://github.com/ht290) — inject_sender display name
- [@Sentixxx](https://github.com/Sentixxx) — Claude Code readLoop subprocess fix
- [@bugwz](https://github.com/bugwz) — WeCom private deployment API base URL
- [@cold2600438-lgtm](https://github.com/cold2600438-lgtm) — Kimi CLI agent
- [@MeteorSkyOne](https://github.com/MeteorSkyOne) — Discord table formatting
- [@happyTonakai](https://github.com/happyTonakai) — Feishu done-emoji reaction
- [@xxb](https://github.com/xxb) — Codex reply footer, Discord session routing
- [@q107580018](https://github.com/q107580018) — Feishu delete/model card flows
- [@Cigarrr](https://github.com/Cigarrr) — Workspace binding parsing
- [@g1f9](https://github.com/g1f9) — Local directory workspace init
- [@0xsegfaulted](https://github.com/0xsegfaulted) — agent-sid command
- [@yzlu0917](https://github.com/yzlu0917) — Env var config placeholders
- [@sidney061212-ai](https://github.com/sidney061212-ai) — Agent session ID persistence
- [@zkunzhu](https://github.com/zkunzhu) — Daemon proxy env preservation
- [@Yuri0314](https://github.com/Yuri0314) — TTS language type fix

## v1.2.2-beta.5 (2026-03-31)

Beta release with embedded web admin, Discord proxy support, multimodal fixes, and major platform improvements.

### New Features
- **Embedded Web Admin**: Web frontend is now compiled into the binary via `go:embed` — no separate `npm install` needed. Use `/web setup` to configure, or build with `no_web` tag to exclude. Binary size increases ~1MB (#356)
- **Web Admin Dashboard**: Full-featured management UI with project CRUD, session management, cron job editor, global settings, chat interface with bridge WebSocket, slash commands, and i18n (en/zh/zh-TW/ja/es) (#316)
- **Discord Proxy Support**: Discord platform now supports `proxy`, `proxy_username`, `proxy_password` options for HTTP API and WebSocket Gateway connections
- **Feishu Progress Styles**: Configurable progress display styles (compact/card) to reduce message spam
- **Claude Code Auto-Permission Mode**: New `auto` permission mode for Claude Code agent (#329)
- **WeCom File Receiving**: WeCom HTTP callback now supports receiving files and forwarding them to the agent (#330)
- **Outgoing Rate Limiting**: Per-platform outgoing message rate limiting
- **Telegram Forum Topics**: Migrated to `go-telegram/bot` library with forum topic support (#321)
- **Global Settings UI**: Expose global configurations (language, quiet, display, stream preview, rate limit, log) in the web admin

### Bug Fixes
- **Gemini Image Handling**: Save attachments to workspace directory instead of `/tmp` so Gemini CLI tools can access them; use prompt-based file references instead of unsupported `--image` flag
- **Security**: Mask bridge token in `/api/v1/status` endpoint; add path traversal protection for static file serving
- **Codex**: Fix multiline prompt preservation on resume (#341); force kill session process group on stop (#340)
- **Session Recycling**: Wait for old session to close before creating new one (#352)
- **Discord**: Harden session routing and remove implicit continue bridge (#322); execute slash commands when defer fails (#300)
- **Slack**: Pass file uploads to agent (#296)
- **Telegram**: UTF-8-safe command menu descriptions (#301)
- **WeCom**: Strip @bot mentions from inbound text (#303)
- **Daemon**: macOS launchd do not respawn on clean exit (#304)
- **Core**: Route workspace model changes through session context (#339); outgoing rate limit refinements and i18n tightening
- **Config**: `formatTOML` no longer strips user-set zero values (e.g. `quiet = false`)

### Improvements
- **CI**: Add Node.js setup for web frontend build in CI pipeline; use `no_web` tag for e2e/smoke tests
- **Tests**: Expanded coverage across agents, config, and core packages
- **Selective Compilation**: Added `no_web` build tag to exclude web assets from binary

### Contributors

Special thanks to all contributors who made this release possible:

- **cg33** — Embedded web admin, Discord proxy, Gemini fix, security hardening
- **xxb** — Discord session routing fix, codex process kill, workspace reconnect (#322, #340, #315)
- **dev-null-sec** — Codex multiline prompt fix (#341)
- **xukp20** — Workspace model routing (#339)
- **zhengbuqian** — Telegram go-telegram/bot migration and forum topics (#321)
- **huangdijia** — Claude Code auto permission mode (#329)
- **buddhism5080** — Discord file sending (#307)

## v1.2.2-beta.4 (2026-03-22)

Beta release with Weixin (ilink) personal chat support, session/continue improvements, and platform fixes.

### New Features
- **Weixin Personal (ilink)**: New platform with long-poll `getUpdates` / `sendMessage`, QR `weixin setup`, CDN decrypt for inbound media and `ImageSender`/`FileSender` outbound (#257)
- **Telegram**: Voice/audio reply support (#225) and async startup recovery
- **Discord**: `@everyone` / `@here` broadcast support (#132)
- **Cron**: Optional new session per run and per-job timeout (#236)
- **Claude Code**: `disallowed_tools` configuration option (#232)
- **Auto-Compress**: Compress context when estimated tokens exceed threshold (#231)
- **Continue / Sessions**: Fork session on `--continue` to avoid context contamination (#244); replace persisted `ContinueSession` sentinel with real agent session id; reserve CLI `--continue` bridge for real user traffic
- **Core**: `/dir` directory history; `/model` switching aligned with provider flow (#246)
- **Providers**: MiniMax M2.7 high-speed model added to example configs (#217)

### Bug Fixes
- **Weixin**: Harden send path (empty body skip, response body cap, dedup keys, multi-voice segments); treat `sendMessage` JSON `ret != 0` as failure so quota/API errors surface correctly
- **Feishu**: Always reply to the original message; dispatch message handling asynchronously (#57)
- **Codex**: Mode switch and `--json` flag position fixes (#240, #239)
- **Multi-Workspace**: Workspace command prefix missing leading slash (#135)
- **Non-Claude Agents**: Ignore `ContinueSession` sentinel where inappropriate (#244 follow-up)
- **npm / Update**: Version sync after update; pre-release version comparison normalization

### Improvements
- **Tests**: Expanded coverage across `config`, `core`, agents, and platforms
- **Logging / Errors**: Additional error logging in several code paths

### Contributors

Special thanks to all contributors who made this release possible:

- **cg33** — Weixin ilink platform, setup CLI, and CDN media (#257)
- **Shawn** — Feishu async dispatch and reply-to-original fixes (#57)
- **quabug** — Discord broadcast and non-Claude ContinueSession handling (#132, #244)
- **huluma1314** — Auto-compress when token threshold exceeded (#231)
- **Leigh Stillard** — Fork session on `--continue` (#244)
- **Deeka Wong** — Telegram audio replies and core `/model` provider flow (#225, #246)
- **q107580018** — Telegram async startup recovery
- **just4zeroq** — Codex mode and JSON flag fixes (#240)
- **术士木星** — Cron session-per-run and job timeout (#236)
- **hushicai** — Claude `disallowed_tools` (#232)
- **Octopus** — MiniMax M2.7 high-speed in examples (#217)
- **alinnb** — `/dir` directory history
- **Claude** — Continue-session bridge fixes, auto-compress/cron edge cases, Weixin send hardening and API error handling, and broad test improvements

## v1.2.2-beta.3 (2026-03-19)

Beta release with major multi-user mode, improved workspace stability, and platform enhancements.

### New Features
- **Multi-User Mode**: Per-user rate limits, role-based ACL (allow_from/admin_from), and audit logging
- **ImageSender**: Unified image sending support for 6 platforms (Feishu, Telegram, Discord, Slack, DingTalk, QQ)
- **MiniMax M2.7**: Upgraded default model from M2.5 to M2.7 for improved reasoning
- **/whoami Command**: Display user ID for allow_from/admin_from configuration
- **/btw Command**: Inject messages into busy sessions without interrupting
- **/dir Command**: Dynamic runtime work directory switching
- **Cron Muting**: Mute/unmute cron jobs with platform wrapper and UI integration
- **Interrupt Support**: Send interrupt signal to agent sessions (Ctrl+C equivalent)
- **CORS Support**: Cross-origin requests enabled for Bridge API
- **Message Queuing**: Queue messages when agent is busy instead of discarding
- **QQ Bot Markdown**: Full Markdown message support for QQ Bot

### Bug Fixes
- **Workspace Session Persistence**: Sessions now persist to disk in multi-workspace mode
- **Race Conditions**: Multiple data race fixes (adminFrom, degraded field, userRolesMu)
- **Memory Leaks**: Fixed pendingAcks leak on WeCom WebSocket disconnect, goroutine leaks
- **i18n**: Complete translation coverage for error messages
- **Relay Timeout**: Return partial text after timeout instead of error
- **QQ Bot Reconnect**: Handle nil wsConn on failed reconnect

### Improvements
- **Message Queue**: Extracted message queue handling into dedicated method
- **Cron UX**: Improved human-readable cron expressions
- **Slack**: Typing indicator, file download error handling, auth diagnostics
- **Provider Config**: `models` list for per-provider model selection via alias
- **Build**: Test infrastructure with P0/P1分层测试targets

### Contributors

Special thanks to all contributors who made this release possible:

- **sean2077** - Multi-user mode, ACL, and audit logging
- **0xsegfaulted** - Multi-workspace fixes and interrupt support
- **octo-patch** - MiniMax M2.7 upgrade
- **windli2018** - Bridge CORS support
- **jenvan** - CORS fixes

## v1.2.2-beta.2 (2026-03-16)

Beta release with significant improvements to agent stability, platform onboarding, and user experience.

### New Features
- **Feishu/Lark CLI Onboarding**: New `cc-connect feishu setup` command with QR code terminal display for quick bot configuration, supporting both new bot creation and existing bot binding
- **Pi Agent**: Added support for Pi coding agent with full session management and tool handling
- **Session TUI Browser**: New `cc-connect sessions` subcommand with terminal UI for browsing session history
- **Multi-Workspace Mode**: Channel-based workspace resolution with auto-binding by convention and interactive init flow
- **Design Documentation**: Added comprehensive design plans for multi-workspace and session resilience features
- **Slack Enhancements**: Typing indicator via emoji reactions, mrkdwn formatting guidance in system prompt
- **Session Resilience**: Automatic `--continue` on first connection, resume-failure fallback, and context usage indicators
- **Management API**: HTTP REST API endpoints for external management tools with WebSocket bridge support
- **Cron Setup Command**: `/cron setup` for easy cron job configuration with memory file integration

### Bug Fixes
- **RateLimiter Goroutine Leak**: Fixed cleanup goroutine not stopped on replacement and engine shutdown
- **DrainEvents Infinite Loop**: Fixed infinite loop when channel is closed in `drainEvents`
- **InteractiveKey Consistency**: Fixed `executeCardAction` using wrong key for `interactiveStates` lookup in multi-workspace mode
- **Workspace Command Prefix**: Fixed missing leading slash in workspace command prefix check
- **Agent Session Close**: Always close events channel on session timeout to prevent goroutine leaks
- **Pi Agent Mutex**: Move thinking field read inside mutex in `StartSession` to prevent race condition
- **Session AgentID Protection**: Protect `Session.AgentSessionID` writes with mutex to prevent data races
- **Session Routing Race**: Prevent session routing race when `/new` runs during active turn
- **Discord Duplicate Messages**: Deduplicate gateway `MessageCreate` events causing duplicate responses
- **Codex JSON Lines**: Handle large stdout JSON lines without scanner buffer overflow
- **UTF-8 Safety**: Use rune-based splitting in `splitMessage` to prevent invalid UTF-8 sequences

### Improvements
- **Gemini Display**: Enhanced tool display with diff syntax highlighting and improved Telegram markdown rendering
- **Thread Safety**: Added comprehensive thread-safe accessors for Session fields
- **Test Engine**: Thread safety improvements to test engine and fixed test assertions
- **Input Validation**: Consolidated interactive state cleanup and added input validation
- **i18n**: Updated rate limit messages to mention `/btw` command for adding context during processing

### Contributors

Special thanks to all contributors who made this release possible:

- **kevinWangSheng** - Multiple critical bug fixes (RateLimiter, drainEvents, UTF-8 safety, session routing)
- **q107580018** - Feishu CLI onboarding with QR code integration
- **sean2077** - Session TUI browser and sessions management
- **quabug** - Pi agent implementation and Discord fixes
- **AtticusZeller** - Gemini tool display and Telegram markdown enhancements
- **leighstillard** - Multi-workspace design, session resilience, and Slack improvements
- **Shawn** - Thread safety fixes and test improvements
- **zhuguanqi** - Session management and data race fixes
- **Steve-Rye** - JSON lines handling improvements
- **Xihui He** - iFlow and agent enhancements
- **Mr.QiuW** - Various platform improvements

## v1.2.2-beta.1 (2026-03-12)

Beta release with major new features and security improvements.

### New Features
- **`/usage` Command**: Add a built-in quota usage command with a generic agent usage-reporting interface; Codex now supports ChatGPT OAuth usage lookup via `~/.codex/auth.json`
- **Feishu Interactive Cards**: Beautiful card-based UI for slash commands (/help, /list, /status, etc.) with tabbed navigation and in-place updates
- **Lark Platform Support**: Added support for Lark (飞书国际版) with proper domain handling
- **Codex Reasoning Effort**: New `/reasoning` command to switch reasoning effort levels (low/medium/high)
- **Codex Model Cache Fallback**: `/model` command now falls back to local `~/.codex/models_cache.json` when API is unavailable
- **Gemini Timeout Config**: New `timeout_mins` option to configure per-turn timeout for Gemini agent
- **Batch Session Deletion**: `/delete` now supports comma lists, ranges, and mixed forms for batch deletion
- **TTS Support**: Text-to-speech with Qwen and OpenAI providers
- **Admin Privilege System**: Admin-only commands for privileged operations
- **iFlow Tool Timeout**: Configurable tool timeout and reset timer on partial completion
- **Card-based Permission Prompts**: Permission requests now use interactive cards with callback support
- **Shared Session Support**: Share sessions across all platforms with `share_session_in_channel` option

### Bug Fixes
- **Security Hardening**: Socket permissions tightened (0600), token redaction in logs, warning for open `allow_from`
- **Slack @mention Support**: Fixed AppMentionEvent handling for channel @mentions
- **Update Fallback**: Self-update now falls back to .tar.gz/.zip archive when bare binary returns 404
- **Skill Symlink**: Fixed skill directory scanning to follow symbolic links
- **QQBot Error Handling**: Added error logging for json.Unmarshal and WriteJSON calls
- **Claude Code Path**: Fixed underscore handling in findProjectDir path matching

### Improvements
- **Daemon Config Flag**: Support daemon install with config file path
- **Message Tracing**: Added message tracing and threaded replies
- **Scanner Buffer**: Optimized scanner buffer sizes for large outputs

## v1.2.1 (2026-03-09)

Patch release with bug fixes and minor enhancements.

### Bug Fixes
- **Engine: Idle Timer During Permission Wait** - Stop idle timer while waiting for user permission response to prevent session termination
- **Feishu: Nil Pointer Checks** - Add nil checks for `SenderId.OpenId` and `msg.Content` to prevent panics
- **Feishu: URL Validation** - Validate URLs before creating hyperlinks to prevent rejection of non-HTTP(S) URLs
- **Cron: Error Logging** - Log `json.Unmarshal` errors instead of silently ignoring when cron file is corrupted
- **Engine: Stale Event Prevention** - Add `drainEvents` utility to clear buffered events between turns

### New Features
- **Bind Setup Command** - `/bind setup` writes relay instructions to memory file for better bot-to-bot relay configuration

## v1.2.0 (2026-03-08)

This is the first stable release of cc-connect 1.2.0, consolidating all beta changes and adding new features.

### New Features (since beta.7)
- **Official QQ Bot Platform**: Native integration with Tencent's official QQ Bot Platform via WebSocket, supporting text, image, and document messages
- **iFlow CLI Agent**: Full support for iFlow CLI agent with interactive tool-call handling and mode switching
- **Shell Command Execution**: Custom commands can execute shell commands directly with `exec` field in config
- **Telegram Bot Menu**: Auto-register bot command menu on startup for better discoverability
- **DingTalk Reply Preprocessing**: Improved markdown content preprocessing for reply messages
- **Multi-Bot Relay Persistence**: Relay bindings now persist across restarts with improved binding messages

### Improvements
- **Quiet Mode**: `/quiet` now supports both per-session and global scope modes
- **Compression Command**: Improved `/compress` command handling and code refactoring
- **i18n**: Added new message keys and improved command formatting

### All 1.2.0 Highlights (from beta releases)
- **Bot-to-Bot Relay**: Forward messages between different messaging platforms
- **Streaming Preview**: Real-time message preview on Telegram, Discord, and Feishu
- **Typing Indicators**: Visual processing feedback on supported platforms
- **Session Search**: Search sessions by name, ID prefix, or summary
- **Custom Slash Commands**: Define reusable prompt templates
- **Agent Skills Discovery**: Auto-discover and invoke user-defined skills
- **Daemon Mode**: Run as background service with systemd/launchd support
- **Rate Limiting**: Per-session sliding-window rate limiter
- **Command Aliases**: Define shortcut aliases for commands
- **Self-Update**: In-place binary updates with auto-restart
- And many more improvements and bug fixes...

## v1.2.0-beta.7 (2026-03-07)

### New Features
- **Multi-Bot Relay Binding**: `/bind` now supports binding multiple bots in a group chat; use `/bind <project>` to add, `/bind -<project>` to remove specific project
- **System-level Systemd**: Daemon mode now supports system-level systemd (`/etc/systemd/system/`) when running as root, useful for servers and containers
- **Config Example Command**: `cc-connect config-example` prints embedded config template for quick reference
- **Interactive Command Buttons**: `/lang`, `/model`, `/mode` commands now show interactive button menus for easy selection
- **Exec Commands**: Custom commands can execute shell commands directly with `exec` field in config
- **Configurable Idle Timeout**: Agent idle timeout can be configured via `idle_timeout_mins` in config

### Improvements
- **Daemon Error Messages**: Improved systemd detection and error messages for WSL2, containers, and SSH environments
- **Codex CLI Visibility**: Patched codex session source to make CLI output visible

### Bug Fixes
- **Streaming Preview**: Fixed stale preview messages when streaming degrades

## v1.2.0-beta.6 (2026-03-06)

### New Features
- **Bot-to-Bot Relay**: Forward messages between different messaging platforms via CLI (`cc-connect relay`) and internal API; enables cross-platform bot communication
- **Session Search**: Search sessions by name, ID prefix, or summary with `/search <keyword>` command
- **List Pagination**: `/list` now supports pagination with `--page` and `--page-size` flags for large session counts
- **Per-Platform Streaming Preview Control**: Configure streaming preview per platform via `streaming_preview` setting (Telegram, Discord, Feishu)
- **Silent Cron Mode**: Suppress cron job notification messages with `silent = true` in cron job config
- **Voice Qwen Mode**: Voice function now supports Qwen audio model for speech-to-text
- **Feishu Three-Tier Rendering**: Intelligent markdown rendering strategy — simple text uses plain messages, rich markdown uses Post, code blocks/tables use Card

### Improvements
- **Status Display**: Improved `/status` command output with better formatting and Feishu message rendering fixes
- **Self-Update**: Auto-restart after update; added Gitee mirror support for Chinese users
- **Windows Self-Update**: Full Windows support for in-place binary updates
- **Message Splitting**: Improved boundary checks for cleaner message chunking
- **Platform Startup**: Better error handling and logging during platform initialization
- **Session Switch i18n**: Added translation for session switch success message

### Bug Fixes
- **Idle Session Timeout**: Added timeout for unresponsive agent sessions to prevent hangs
- **Streaming Preview**: Removed `maxChars` check that caused premature preview termination
- **Message Deduplication**: Deduplicate messages by process start time to prevent duplicate processing

## v1.2.0-beta.5 (2026-03-06)

### New Features
- **Streaming Preview**: Real-time message preview that updates in-place as the agent streams output; supported on Telegram, Discord, and Feishu with configurable interval, min delta, and max length
- **Rate Limiting**: Per-session sliding-window rate limiter to prevent message flooding; configurable `max_messages` and `window_secs`
- **Typing Indicators**: Visual processing feedback — Telegram/Discord show native typing action, Feishu adds emoji reaction (auto-removed on completion)
- **Command Aliases**: Define shortcut aliases for commands (`[[aliases]]` in config.toml or `/alias add`); e.g. map "帮助" → "/help"
- **Banned Words Filter**: Block messages containing configured sensitive words (`banned_words` in config.toml)
- **Project-level Command Disabling**: Disable specific commands per project via `disabled_commands` config
- **Session Deletion**: Delete sessions with `/del` command
- **`/switch` Fuzzy Matching**: Switch sessions by name, ID prefix, or summary substring in addition to numeric index

### Improvements
- **Streaming Preview + Tool Messages UX**: In non-quiet mode, when thinking/tool messages are sent, the streaming preview freezes and the final response is delivered as a new message at the bottom of the chat (instead of silently updating an older message above the tool messages)
- **Telegram Markdown→HTML**: Full Markdown-to-HTML conversion with proper escaping, placeholder-based tag nesting, and automatic fallback to plain text on parse errors
- **Discord Code-Fence-Aware Splitting**: Message chunking now respects code block boundaries, closing and re-opening fences across splits
- **Feishu Dual Rendering**: Simple markdown uses Post messages (normal font), code blocks/tables use Card messages (native rendering); matches Claude-to-IM's approach
- **Feishu Permission Interaction**: Confirmed WebSocket mode incompatibility with card button callbacks; uses text-based `/perm` commands (consistent with Claude-to-IM)
- **Session Creation & Naming**: Improved session naming with last user message as summary
- **Graceful Shutdown**: Improved context handling and lock release during shutdown
- **Unit Tests**: Added ~50 new test cases covering markdown conversion, message splitting, session management, and engine logic

### Bug Fixes
- **Telegram HTML Crossed Tags**: Fixed `<b><i>...</b></i>` nesting issues by using placeholder-based formatting pipeline
- **Telegram HTML Attribute Escaping**: Fixed `"` in URLs breaking `<a href>` attributes (escape to `&quot;`)
- **Telegram Duplicate Messages**: Fixed duplicate sends caused by streaming preview optimization skipping final HTML update
- **Streaming Preview Cursor**: Removed trailing `▍` cursor from final messages
- **Feishu Message Recall**: Unified preview and final message types to Card, eliminating unnecessary delete-and-resend
- **Feishu Reaction Cleanup**: Register empty handler for `im.message.reaction.deleted_v1` to suppress error logs
- **`fmt.Sprintf` Warnings**: Remove non-constant format strings flagged by `go vet`

## v1.2.0-beta.2 (2026-03-01)

### New Features
- **`/upgrade` Command**: Check for available updates (including beta) and self-update the binary in-place; queries both GitHub and Gitee releases
- **`/restart` Command**: Restart cc-connect service from chat with post-restart success notification
- **`/config reload` Command**: Hot-reload configuration (display, providers, commands) without restarting
- **`/name` Command**: Set custom display names for sessions (e.g. `/name my-feature`, `/name 3 bugfix`); names persist across restarts and show in `/list`, `/switch`, `/status`
- **Default Quiet Mode**: Configure `quiet = true` globally or per-project in config.toml to suppress thinking/tool progress by default; users can still toggle with `/quiet`
- **Command Prefix Matching**: Type shortened commands like `/pro l` for `/provider list`, `/sw 2` for `/switch 2`; works for all commands and subcommands
- **Numeric Session Switching**: `/list` shows numbered sessions; `/switch 3` switches by number instead of copying long IDs
- **Group Chat Mention Filtering**: Feishu, Discord, and Telegram bots now only respond to @mentions in group chats instead of all messages
- **Claude Code Router Support**: Integration with Claude Code Router for enhanced routing capabilities
- **Third-party Provider Proxy**: Local reverse proxy rewrites incompatible `thinking` parameters for third-party LLM providers (e.g. SiliconFlow)

### Improvements
- **Session History for Claude Code**: `/history` now works after `/switch` by reading from agent JSONL files
- **List Summary**: `/list` now shows the most recent user message as summary instead of the first
- **Session Names in UI**: Custom session names display with 📌 prefix in `/list`, `/switch`, `/status`
- **API Server Shutdown**: Clean shutdown without "use of closed network connection" error
- **Agent Session Timeouts**: 8-second graceful shutdown timeout for all agent sessions with kill fallback
- **Feishu Rich Text**: Use Post (rich text) messages instead of Interactive Cards for normal font size

### Bug Fixes
- **DingTalk Startup**: Fix false startup failure when stream client returns nil error
- **Deadlock on /new and /switch**: Release lock before async agent session close to prevent hangs
- **Provider Command**: Correctly list providers when no active provider is set
- **Unknown Command Handling**: Show i18n-friendly warning and fall through to agent for native commands

### Security & Reliability
- **Race Condition Fixes**: `sync.Once` for channel close, mutex protection for concurrent fields, non-blocking event sends
- **Atomic File Writes**: Config, session, and cron files use temp+rename pattern
- **Message Deduplication**: Platform-level dedup for Feishu and DingTalk webhooks
- **HTTP Client Timeouts**: Shared 30s-timeout HTTP client for all outbound requests
- **Path Traversal Protection**: Validate command file paths
- **Sensitive Data Redaction**: Redact API keys and tokens in logs

## v1.2.0-beta.1 (2026-03-01)

### New Features
- **Custom Slash Commands**: Define reusable prompt templates as global slash commands (`[[commands]]` in config.toml or `/commands add`); supports positional parameters (`{{1}}`), rest parameters (`{{2*}}`), default values (`{{1:default}}`), and runtime add/del/list
- **Agent Skills Discovery**: Auto-discover and invoke user-defined skills from agent directories (e.g. `.claude/skills/<name>/SKILL.md`); list with `/skills`, invoke with `/<skill-name> [args]`; supports all agents (Claude Code, Cursor, Gemini, Codex, Qoder)
- **`/config` Command**: View and modify runtime configuration (e.g. `thinking_max_len`, `tool_max_len`) from chat, with persistent save to `config.toml`
- **`/doctor` Command**: Run system diagnostics covering agent authentication, platform connectivity, system resources, dependencies, and network latency; fully i18n-supported
- **Discord Slash Commands**: Register native Discord Application Commands so typing `/` shows an autocomplete menu; supports per-guild instant registration via `guild_id` config
- **Daemon Mode**: Run cc-connect as a background service (`cc-connect daemon install/start/stop/status/logs`); supports systemd (Linux) and launchd (macOS)
- **Qoder CLI Agent**: Full support for the Qoder coding agent with streaming JSON, mode switching, and model selection
- **Telegram Proxy**: Support HTTP/SOCKS5 proxy for Telegram bot API connections
- **WeChat Work Proxy Auth**: Add `proxy_username` / `proxy_password` for authenticated forward proxies
- **i18n Expansion**: Add Traditional Chinese (zh-TW), Japanese (ja), and Spanish (es) language support
- **`--stdin` Support**: Read prompt from stdin for CLI usage (`echo "hello" | cc-connect send --stdin`)

### Improvements
- **Slow Operation Monitoring**: Warn-level logs for slow platform send (>2s), agent start (>5s), agent close (>3s), agent send (>2s), and agent first event (>15s); turn completion logs now include `turn_duration`
- **`tool_max_len=0` Fix**: Remove hardcoded 200-char truncation in all agent sessions (Claude Code, Cursor, Codex, Gemini, Qoder), making the user-configurable `tool_max_len` setting authoritative
- **Cursor `/list` Improvements**: Parse binary blob structure to show accurate message counts and first user message summary

### Bug Fixes
- **Telegram proxy**: Only override `http.Transport` when proxy is actually configured
- **Discord interaction fallback**: Gracefully fallback to channel messages when interaction token expires

## v1.1.0 (2026-03-02)

### New Features
- **`/compress` Command**: Compress/compact conversation context by forwarding native commands to agents (Claude Code `/compact`, Codex `/compact`, Gemini `/compress`); keeps long sessions manageable
- **Auto-Compress**: Added optional automatic context compression when estimated token usage exceeds a configurable threshold (`[projects.auto_compress]`).
- **Telegram Inline Buttons**: Permission prompts on Telegram now use clickable inline keyboard buttons (Allow / Deny / Allow All) instead of requiring text replies
- **`/model` Command**: View and switch AI models at runtime; supports numbered quick-select and custom model names. Fetches available models from provider API in real-time (Anthropic, OpenAI, Google), with built-in fallback list
- **`/memory` Command**: View and edit agent memory files (CLAUDE.md, AGENTS.md, GEMINI.md) directly from chat; supports both project-level and global-level (`/memory global`)
- **`/status` Command**: Display system status including project, agent, platforms, uptime, language, permission mode, session info, and cron job count

### Improvements
- **Cron list display**: Multi-line card-style formatting with human-readable schedule translations and next execution time
- **Model switch resets session**: Switching model via `/model` now starts a fresh agent session instead of resuming the old one, preventing stale context from affecting the new model
- **Permission modes docs**: README now documents permission modes for all four agents (Claude Code, Codex, Cursor Agent, Gemini CLI)
- **Natural language scheduling docs**: INSTALL.md now explains how to enable cron job creation via natural language for non-Claude agents
- **README revamp**: Redesigned project header with architecture diagram, feature highlights, and multi-agent positioning

### Bug Fixes
- **Gemini `/list` summary**: Fixed session list showing raw JSON (`{"dummy": true}`) instead of actual user message summary
- **GitHub Issue Templates**: Added structured templates for bug reports, feature requests, and platform/agent support requests

## v1.1.0-beta.7 (2026-03-02)

(see v1.1.0 above — beta.7 changes are included in the stable release)

## v1.1.0-beta.6 (2026-02-28)

### New Features
- **QQ Platform** (Beta): Support QQ messaging via OneBot v11 / NapCat WebSocket
- **Cron Scheduling**: Schedule recurring tasks via `/cron` command or CLI (`cc-connect cron add`), with JSON persistence and agent-aware session injection
- **Feishu Emoji Reaction**: Auto-add emoji reaction (default: "OnIt") on incoming messages to confirm receipt; configurable via `reaction_emoji`
- **Display Truncation Config**: New `[display]` config section to control thinking/tool message truncation (`thinking_max_len`, `tool_max_len`); set to 0 to disable truncation
- **`/version` Command**: Check current cc-connect version from within chat

### Bug Fixes
- **Windows `/list` fix**: Claude Code sessions now discoverable on Windows despite drive letter colon in project key paths
- **CLAUDECODE env filter**: Prevent nested Claude Code session crash by filtering CLAUDECODE env var from subprocesses

### Docs
- Clarified global config path `~/.cc-connect/config.toml` in INSTALL.md
- Fixed markdown image syntax in Chinese README

## v1.1.0-beta.5 (2026-03-01)

### New Features
- **Gemini CLI Agent**: Full support for `gemini` CLI with streaming JSON, mode switching, and provider management
- **Cursor Agent**: Integration with Cursor Agent CLI (`agent`) with mode and provider support

## v1.1.0-beta.4 (2026-03-01)

### Bug Fixes
- Fixed npm install: check binary version on install, replace outdated binary instead of skipping
- Added auto-reinstall logic for outdated binaries in `run.js`

## v1.1.0-beta.3 (2026-03-01)

### New Features
- **Voice Messages (STT)**: Transcribe voice messages to text via OpenAI Whisper, Groq Whisper, or SiliconFlow SenseVoice; requires `ffmpeg`
- **Image Support**: Handle image messages across platforms with multimodal content forwarding to agents
- **CLI Send**: `cc-connect send` command and internal Unix socket API for programmatic message sending
- **Message Dedup**: Prevent duplicate processing of WeChat Work messages

## v1.1.0-beta.2 (2026-03-01)

### New Features
- **Provider Management**: `/provider` command for runtime API provider switching; CLI `cc-connect provider add/list`
- **Configurable Data Dir**: Session data stored in `~/.cc-connect/` by default (configurable via `data_dir`)
- **Markdown Stripping**: Plain text fallback for platforms that don't support markdown (e.g. WeChat)

## v1.1.0-beta.1 (2026-03-01)

### New Features
- **Codex Agent**: OpenAI Codex CLI integration
- **Self-Update**: `cc-connect update` and `cc-connect check-update` commands
- **I18n**: Auto-detect language, `/lang` command to switch between English and Chinese
- **Session Persistence**: Sessions saved to disk as JSON, restored on restart

## v1.0.1 (2026-02-28)

- Bug fixes and stability improvements

## v1.0.0 (2026-02-28)

- Initial release
- Claude Code agent support
- Platforms: Feishu, DingTalk, Telegram, Slack, Discord, LINE, WeChat Work
- Commands: `/new`, `/list`, `/switch`, `/history`, `/quiet`, `/mode`, `/allow`, `/stop`, `/help`
