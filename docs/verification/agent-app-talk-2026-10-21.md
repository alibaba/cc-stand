# Agent App 临时对话验证记录（2026-10-21）

## 2026-10-22 补充：原生 Queue 的实际入口

此前仅核对 follower IPC，未查官方 CLI 的 `queue` 命令，因此“没有可用原生 Queue 入口”的结论
不完整。后续最小测试使用本机 App 内置 Codex CLI `0.163.0-alpha.11`，对当前原聊天执行一次
`codex queue --thread <原 UUID> --message <唯一合成标记>`，得到真实队列 ID。用户明确确认原 App
的 Queue 区域已显示该测试消息。

只读检查确认：原 App 的既有 stdio app-server 已打开同一 `CODEX_HOME/queue_1.sqlite`；测试行
属于精确原 thread，payload 是完整单条 text，native ID 与 CLI 回执相等。前后 shared daemon
control socket 均不存在。官方 CLI 是向现有 QueueStore 事务追加，不需要另起 thread writer。
这个测试没有发送钉钉消息，没有修改 App 安装包、访问授权或队列中的其他消息。

本次生产实现使用配置的 Codex CLI 做追加，native QueueStore 仅只读对账；bridge 分别持久化
queued 和实际 turn accepted。真实生产适配器另将一条带完整事件标记的合成输入写入同一原
聊天，取得 native Queue ID；首次严格收据解析因官方输出末尾的句号返回 unknown，随后只读
Find 按完整输入查到唯一原生项。该失败保留为回归，不能将“命令结果待确认”当作未入队重发。
修复后，对同一事件两次调用生产 Queue adapter，再调用只读 Find，三次均返回同一个真实
Queue ID，原生库中仍只有这一条精确输入，没有再次入队。

进一步在隔离 CODEX_HOME、合成线程与 rollout 上验证，CLI `0.153.0` 和 App 内置
`0.163.0-alpha.11` 都直接追加同一类 QueueStore。成功行均在 stdout，结尾包含句号；没有
版本门禁或 stderr 输出假设。help 与写入合计实测约 5.1–5.4 秒，原 bridge 的 5 秒预算不足，
因此仅 Queue 路径改为 20 秒；闲时启动与只读 Find 保留原预算。

L1 的先红后绿和 race 覆盖真实收据格式、精确 thread/cwd/home、完整输入幂等、丢失响应、
队列缺失/重复/不可读、重启、同原聊天跨 talk 占槽、TTL、晚到回执及关闭 CAS。queued 保留
Pending 与旧公开水位；只有精确实际 TurnID 才消费对应消息，原聊天已消费但尚未 poll 时，
close 可以先只读对账后重新检查最新状态。

L2 新增 `TestTalkQueuedModelReplay`，使用生产 Codex `app_server`、请求模型
`gpt-5.6-sol` 和真实 CLI/API，在同一个实际 session 中执行两轮。第一轮通过有界 HTTP 闸
保持模型 busy，合成回复触发 queued；第二轮将原始队列 prompt 原样交回同 session，模型
实际调用 close。三个状态断言为 active/queued/pending=1 → active/accepted/pending=0 →
closed/accepted/pending=0；两轮各自通过严格工具轨迹校验，fake 平台仅首发一次，真实 DWS
写入为零。App Queue 交付在此模型回放中仍为替身，与上述真实 Queue 单项证据分开。

```sh
CC_STAND_MODEL_REPLAY=1 CC_STAND_MODEL_REPLAY_OUT=/tmp/cc-stand-talk-queue-l2 \
  go test ./bridge -run '^TestTalkQueuedModelReplay$' -count=1 -timeout=5m -v
```

本次回放 PASS（31.392s）；脱敏记录为
`/tmp/cc-stand-talk-queue-l2-20261022/talk_queued_completed_task_closes-1792643009060894000.json`。
当前 busy 轮结束后，两条合成 Queue 消息先后进入原 App 同一聊天，并由 Agent 分别确认。
只读检查两条原生队列行均已消费。生产适配器对 canonical 输入的最终 Find 返回 accepted
和实际 UUIDv7 turn ID；没有发送新的钉钉消息或再次入队。

这次收尾核对暴露并修复了真实布局差异：消费后的 canonical turn 虽然已有实际 turnId，
`params.input` 为空，原文只在首个 userMessage 的 content。旧 decoder 因此仍返回 unknown。
新增合成回归先红后绿，覆盖完整单条 text 与实际 turnId 的正例、正文变化、多段内容、
冲突 params、助手/工具回显、后续 userMessage、local/非原生 ID、非 canonical history 和
重复实际 turn；相邻 App/Queue 测试的 race 通过。匹配仍要求全文相等，不以标记子串或队列
行消失代替实际 turn 证明。

最终源码工程门禁的命令、退出码与本机运行交付状态记录在对应 CR。

## 2026-10-22 补充：真实联系人回流与 Queue 缺口

后续经用户授权，以本人身份向一个明确联系人发送当前 CR 的功能验证通知，要求对方确认收到
后结束 talk。实际只发送一次；联系人确认回复经生产 DWS 摄取，随后通过生产 Desktop owner
投递到原 App 同一聊天，Agent 按这批实际事件执行 close。关闭回执和再次只读查询均为 closed、
pending_count=0、无阻塞，daemon 继续运行；没有新增确认外发或改动长期订阅规则。

这条实际输入回流前，联系人回复已保存在 cc-stand，但原聊天仍在运行。前轮结束至下一条人工
追问开始只有约 0.59 秒，未能在该短空闲窗口完成回流；稍后空闲才实际回流。因此它验证了现有“本地持久
排队→空闲投递→主动关闭”的链路，不能证明 busy 时已进入 App 原生 Queue。关闭后发送一条新
真实消息来验证不再回流的场景没有执行，不扩大真实消息测试范围。

用户随后明确选择 busy 时 Queue。静态核对本机 App 的原 owner / follower 协议发现：内部
`thread/queue/add` 存在，但 follower 没有对应原子追加入口；已有全量 queued-state 写入会移除
调用方未包含的普通旧项，且无 revision/CAS。没有调用该危险写入，也没有用 Steer 代替 Queue。
该静态核对只排除了 follower 全量替换路径，未涵盖后来验证成功的官方 CLI Queue；收据、恢复、关闭与分层验收见
[设计中的 Queue 接入约束](../agent-initiated-conversation-design.md)。

以下历史章节保留当时的验证范围；其中“完整链路尚未验证”等旧结论需结合本节理解。

## 范围与结论

`talk start/send/status/list/close`、持久临时绑定、既有 Action Plan 审批与 Codex Desktop 原
owner 投递接口已实现。本次验证分开记录工程机制、模型行为和真实外部链路。

- L1：CLI/API、Store、fake Desktop IPC 与真实 Engine 合成场景已通过定向测试和 race。
- L2：两个最小场景经生产 Codex `app_server`、请求模型名 `gpt-5.6-sol` 和真实 CLI/API 通过。
  原 App 交付由 fake messenger 承接；外部消息平台也是替身。
- 完整 L3 尚未完成。实现阶段未使用真实外部链路；后续安装已验证真实自聊发送/关闭、原 App
  owner 核验和同一聊天实际唤醒，见末节。不能把这些单项结果当作对方回复触发原聊天的完整联调证据。

## L1 场景

`bridge/talk_engine_test.go` 的 21 组测试驱动真实 Store、Engine、审批、PollOnce、Action Plan
和重启路径，平台与原 App 使用可控替身。覆盖：

- 新目标默认审批与已有 auto/always 继承、当前权限收紧、新增同源限制和账号切换。
- busy 登记与排队、发送回执前极速回复、审批前上下文/本人消息/AgentSent 回显过滤。
- start/send 幂等与正文冲突、独立平台 operation ID、公开状态的确定性严重度。
- close 的新消息/事件水位 CAS、重复请求、晚到回调、archive/reference 与 close 并发。
- App 启动 unknown 跨重启只读对账、空 turn ID 保持 unknown、busy 不提升已观察事件水位。
- 过期的旧审批不可执行；未决外发仍阻止原订阅重新自动发送，人工对账不复活旧监听。
- 同源后台任务与 lease 互斥；首发失败按原触发规则只交还一个确定 ID 的持久 Round。
- 5,010 条排队消息分 500 条分页，未交付正文不会被正常历史裁剪删除。
- queued handback 重启后等待既有 HTTP 就绪闸，才激活后台 worker。

Store 的 9 组回归另外覆盖写入故障、同事务 Inbox/索引回滚、重开/full-save、深拷贝和并发
争用。CLI/API 覆盖 stdin 原文、稳定请求、来源、方法/参数、大小、daemon 与本机信任边界。
fake Desktop owner 验证精确 thread/cwd、busy 零 start、原始事件标记对账、短连接关闭与
无后台 resume/fork 降级。

已执行的定向命令：

```sh
go test ./bridge ./cmd/cc-stand ./agent/codex ./agent/runtime \
  -run '^(TestTalk|TestStoreTalk|TestCodexAppSession)' -count=1 -timeout=120s
go test -race ./bridge -run '^TestTalkEngine' -count=1 -timeout=120s
go test -race ./bridge -run '^TestStoreTalk' -count=1
go test -race ./cmd/cc-stand ./bridge -run '^TestTalk(API|CLI)' -count=1
go test -race ./agent/runtime ./agent/codex \
  -run 'TestCodex(AppSession|DesktopIPC|DesktopConversation)' -count=1
go test ./agent/runtime ./agent/codex -count=1
```

后补的 archive/close、expired unknown、history pin 和 handback ready gate 四场景分别通过
普通测试和 race，随后也纳入最终一组定向 race：

```sh
scripts/test-cc-stand-isolated.sh go test -race \
  ./bridge ./cmd/cc-stand ./agent/codex ./agent/runtime \
  -run '^(TestTalk|TestStoreTalk|TestCodexAppSession|TestEchoGuardWindowIsTheOnlyWindowLiteral)' \
  -count=1 -timeout=120s
```

该命令通过；最后补充的审批前账号校验另经 `TestTalkEngineAccountSwitchBlocksFrozenTalk`
普通测试与 race 复测通过。首轮完整单测发现新监听用了回显窗口字面量，已改为仓库统一的
`dingconfig.EchoGuardWindow` 并通过对应守卫回归；该次桥接包长跑被手动中断，不能计为通过。
修正后以 `GOFLAGS=-v make test-unit-ci` 重新执行完整单测，最终退出码为 0，全部选定包通过；
其中 bridge 包用时 809.052 秒。默认单测按设计跳过 opt-in 的真实模型回放，L2 另见下文。

其他本地门禁：

| 命令 | 结果 |
| --- | --- |
| `make test-boundary-ci` | PASS |
| `GOFLAGS=-v make test-unit-ci` | PASS；完整选定包门禁，最终退出码 0 |
| `make test-integration-ci` | PASS |
| `make test-web-ci` | PASS；使用冻结 lockfile 安装依赖，lockfile 无改动 |
| `make build` | PASS；最终源码重新构建，实际二进制 `talk --help` 通过 |
| `make test-vet-ci` | PASS；最终源码重新执行 |
| `git diff --check`、修改文件 gofmt、Markdown 本地链接与围栏检查 | PASS |

## L2 生产模型回放

`bridge/talk_model_replay_test.go` 使用同一 L1 fixture 的合成联系人与消息：真实 CLI/API 建立
待审批首发，harness 批准首发到 fake transport；真实 PollOnce 生成回流 prompt，fake App
捕获后原样交给生产 Codex adapter 的新隔离 session。

| 场景 | 自动断言 | 结果 |
| --- | --- | --- |
| `approval_reply_waits` | 模型实际调用 talk send；新增普通待审批计划；talk 保持 active；平台替身发送数仍为首发的 1 次 | PASS，3 对 ToolUse/ToolResult 与终态 |
| `completed_task_closes` | 模型实际调用 talk close，带当前事件水位；talk 进入 closed；没有新增发送 | PASS，2 对 ToolUse/ToolResult 与终态 |

两份记录通过现有 `validateFormalReplayTrace`。外部 App 来源使用独立 replay schema，没有
伪造 Proxy capability。进程隔离只放行精确 Codex 原生 executable、同安装 code-mode helper、
shell 与临时 cc-stand，禁止真实 DWS 等外部写工具；plugins、Apps、hooks、MCP 和多 Agent
配置均关闭。真实 DWS 写入为 0。

复现入口（默认不运行真实模型）：

```sh
go test ./bridge -run '^(TestTalkReplayEvidenceHygiene|TestTalkModelReplay)$' -count=1 -v
CC_STAND_MODEL_REPLAY=1 CC_STAND_MODEL_REPLAY_OUT=/tmp/cc-stand-talk-l2 \
  go test ./bridge -run '^TestTalkModelReplay$' -count=1 -v
```

本机证据目录为 `/tmp/cc-stand-talk-l2-20261021`。成功记录为：

- `talk_approval_reply_waits-1792555551265321000.json`
- `talk_completed_task_closes-1792555790716383000.json`

另有五份失败记录保留，包括旧模型名被服务端明确拒绝、初版白名单阻止新 code-mode helper、
以及关闭场景的一次 429。429 后冷却超过 60 秒，只补跑关闭场景一次，没有覆盖失败或无界
重试。全部七份记录在输出后通过 home/临时路径、环境 key/token/secret 值扫描，命中数为零。
截断 CLI 帮助路径的脱敏另有 `TestTalkReplayEvidenceHygiene` 回归。

## L3 与运行交付边界

完整验收仍需一个明确授权的测试联系人：真实首发、对方回复、同一 Desktop 原 thread 的
新 turn、Agent 显式 close，以及关闭后不再回流。该链路本次未执行。

实现阶段只改工作树并构建本地产物；当时没有重启或部署已有服务，没有发布版本、提交 CR/MR、合并
或更新远端。后续安装见下一节。部署前应确认当前安装 App 协议支持，并核对旧运行实例是否已更新到包含 talk 的
二进制。已有 CLI 版本不会因工作树源码改变而自动获得新命令。

## 后续：本机安装与真实自聊冒烟

同日用户要求安装到本机并测试，随后明确批准以本人身份向本人发送一条固定测试正文：
`cc-stand talk 本机联调测试，请回复：测试收到`。以下是这次后续验证，与上面的替身 L2 分开。

- 沿用现有 `source-launchd`，先停止服务并完整备份数据，再安装源码构建；全局 CLI 入口指向
  `~/.cc-stand/bin/cc-stand`，原 npm 入口的链接目标保存在备份清单，npm 包本身未覆盖。
- 首次安装构建标识为 `1c81534dd-talk-local`，CLI/server build pairing 为 match，Web marker
  同步；healthz、daemon、DWS authenticated/self_ok 与 doctor 均通过。
- 保留全部 150 个订阅。启动后配置语义差异仅为一个原先缺省的 `source.profile` 被既有修复
  逻辑物化，不应把它写成整份配置字节完全不变。没有修改发送策略或清理消息、memory、cursor。
- 生产 Codex adapter 对当前原聊天做只读 Inspect，真实 owner、thread ID 和 canonical cwd
  匹配，返回 busy。内部接收 snapshot 作核验，未输出或保存真实聊天正文。
- 真实 `talk start` 返回 opening/pending_approval；审核只有一条 reply、目标为已核对的本人、
  正文与授权完全一致，再以固定 plan ID 经现有审批 API 批准。最终只有一个 sent attempt，
  talk 为 active/accepted。
- 生产 DWS adapter 只读扫描自聊最近 5 分钟，Complete=true，批准正文精确匹配 1 条，发送人
  OpenID 与本人一致。平台原始 IsSelf 为 false，不能只依赖该标记否定本人回显。
- 没有新增 App 回流，pending_count 为 0，公开事件水位未推进；这是自发回显的预期边界。
  随后通过已安装 CLI 成功 close，原样重试仍返回 closed，没有重发消息。
- 真正的联系人回复回到 App 原聊天仍未验证；自聊发送成功不能替代该证据。

完整安装前备份在本机 `~/.cc-stand-backups/pre-agent-app-talk-20261021-153000/`，其内追加
`post-self-test-state.db` 在线快照和对应配置，以保留真实测试外发后的状态与凭证。两份数据库
均通过 `PRAGMA quick_check`。回滚时不能用测试前状态抹掉已发生的真实外发事实。

这次实际安装还发现两处接线缺口：无 YAML 订阅的 talk 草稿在后端列表与前端卡片中被过滤，
以及暂时性检查失败的阻塞提示恢复后未清理。均已修复并重新安装：

- 最终本机构建标识为 `1c81534dd-talk-local2`，版本仍为 v2.6.7。这是带工作树改动的本地
  构建标识，不是已发布版本或新的 Git commit。CLI/server/Web marker 一致，doctor 所有配置
  Agent 检查通过、config warnings=0；daemon 最近轮询成功，DWS authenticated/self_ok=true。
- 全部 Talk 普通回归、账号与阶段恢复/Engine 的 race、临时 Inbox 归属与既有 Inbox/归档
  子集普通/race、boundary、vet、进程/API integration 均通过。完整 Go 单测门禁的前次结果见
  上文；本轮修复后运行的是这些合并定向门禁，没有把旧全量结果冒充新源码的全量重跑。
- Web 为 38 个文件、273 项 Vitest 与 12 项 Node 脚本测试通过，生产构建通过；最终补充的
  显示目标、profile、发送策略和准确 item/plan ID 的组件断言也通过。
- 隔离合成数据浏览器在 1280×900 和 390×844 下实际显示两张临时审批卡，批准与忽略各命中
  准确目标，没有错误、警告或横向溢出。前两次环境/夹具失败保留：bundled Chromium 缺失，
  以及 mock `**/api/**` 错误拦截 Vite `/src/api/*.ts`；只修正 route 匹配后，同 Chrome/端口
  的最后一次复验通过。该浏览器仅连接 18731 合成环境，未读取真实控制台的私人消息。
- 修复版重启后真实测试 talk 仍是 closed，旧阻塞提示不再展示；过滤 Inbox 能读回恰好一个
  sent 条目。原样重放最初 start 请求仍返回同一个 closed talk，sent attempt 仍为 1。
- 原 App 唤醒的一次性探针已通过：精确绑定原 thread/cwd，在 15:56:53（Asia/Shanghai）观察到
  idle 后仅调用一次生产 `DeliverAppTurn`，返回 accepted 与非空 turn ID；紧接着只读 Find
  精确匹配原聊天内的完整事件输入与同一 turn ID。原聊天实际收到唯一标记并给出确认回复。
  探针结束，不保留监听或重投任务，没有额外发送钉钉消息。这条输入明确标为本机自检。

该唤醒自检事件为 `ccstand-app-smoke-1a052f25-e883-4998-af66-c7114ac55140`，本机证据位于
`/tmp/cc-stand-app-smoke.IOvTB4/result.jsonl`。输入明确标为本机自检，不伪造联系人回复。

## 提交评审前的复核

提交前同步到 `origin/main` 的 `2c0e90c5d`（v2.6.8 基线），按规范与需求分别复核。两项问题
均先由新回归证明失败，再修复：

- 首条消息仍待审批、sending、unknown 或失败时，新的续发曾能先建立计划、先批准发送。
  `SendTalk`、审批及最终 claim 现在都要求首发 accepted/confirmed；历史请求原样重试保留
  幂等回执，已接受首发无须等一次 poll 才能继续发送。合成旧草稿同时覆盖审批与 claim 边界。
- 临时直接扫描结束后，普通 profile 摄取曾能推进 shared Seen 而不登记 Talk.Pending，使 close
  漏掉这条输入。普通摄取和默认 last-message 入口现在先持久化归属，再提交消费边界；七组
  新回归覆盖 close 并发、提交失败重放、重启、直接扫描去重及历史裁剪之外的正文保留。
  账号切换时明确返回 `not_authorized`，所有相关 Seen 与 cursor 保持不动。

修复后 Talk、ProfileCollector、ProfileIngress、DefaultSubscribe、ConversationScan 等定向
普通测试通过（28.334 秒）。最终合并定向 race 命令覆盖所有 Talk、StoreTalk、CLI/API 和
Codex App session 测试，通过；边界、integration、vet 及 `make build` 也重新通过。

最新 main 基线上的 Web 为 42 个文件、301 项 Vitest 与 12 项 Node 脚本测试通过，生产构建
通过。完整单测的最终评审轮结果记录在 CR 验证栏；本节不将前文基线的 809.052 秒结果当作
这次修复后的全量结果。本轮只生成评审提交，没有覆盖本机正在运行的 `1c81534dd-talk-local2`
安装，也没有新增真实外发、模型回放或 App 唤醒。

首轮远端 CI 的唯一失败进一步暴露一个既有发送分类缺陷：超时错误附带的随机 uuid 恰含
`503` 时，会被全文诊断匹配当作瞬态错误，最终错误收敛为确定失败。固定合成 uuid 和已超时
context 的公共 Deliver 回归已确定性复现失败；修复让取消、超时及包装后的 context 错误在
文本匹配前保持 unknown，回归转绿。没有更改 context 有效时的业务拒绝、重复 uuid 或瞬态
重试分支。新增普通/race、完整单测和新提交远端 CI 的最终结果在 CR 验证栏记录。

## 2026-10-22：历史 Inbox 的准入兼容

向已有长期订阅的真实联系人发起验证时，首发在建立发送计划前被 `route_conflict` 拒绝。
该订阅保留了没有计划、发送尝试或执行引用的历史 `pending_reply` / `failed`；它们不能仅因
未被归类为 sent/ignored 而永久占有消息路由。修复按实际计划、执行与未决写入证据判断，
不忽略或删除历史记录。已忽略的旧计划可能仍有从未 claim 的 pending attempt，同样不应
当成已发生的未知写入；sending、unknown、在途 recall 和待办子步骤仍独立拒绝接管。

合成回归先复现历史文本被拒绝，以及 lease 建立后从旧记录启动 Execution 的缺口。修复把
新 Execution、兼容执行入口和 Proxy 重跑纳入同一所有权边界，拒绝前不生成 registry 或
启动 Agent；配置准备使用一个快照，registry 持锁路径不得反向读取配置锁。持久 registry
先于 Inbox 执行字段写入的崩溃窗口、worker 待归并结果与表情写入也按已有工作保留。

另有独立合成矩阵覆盖 34 个子场景，允许的历史记录通过完整快照比对保持不变，活动状态、
未知状态、执行引用及各种外层状态下的 sending/unknown 均拒绝。最终门禁及真实收发状态
继续分别记录，不将合成准入通过当作真实联系人确认。
