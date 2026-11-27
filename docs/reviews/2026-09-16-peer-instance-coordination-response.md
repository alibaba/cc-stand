<!-- ============================================================
  cc-stand → hermes-team-metrics：对《同身份多实例协同》来文的逐条只读复核回执

  来文：`docs/reviews/2026-09-16-peer-instance-coordination.md`（对端投递，原样入库、未改动一字）
  回执性质：**独立复核 + 裁决请求**，不是转述。按来文 §13 的纪律，本文所有「现状」结论
           都由本机重跑只读命令得出，不采信来文数字；来文与实测不一致处逐条标注。
  代码基线：仓库 HEAD `6bd5936cd`（分支 `fix/hermes-team-metrics-handover`，已 rebase 到
           main `9856d2b71`）。所有代码类结论只对该树成立。
  运行时基线（PI0 要求）：生产 daemon = pid 36731，binary `/tmp/cc-stand-integration/cc-stand`，
           **构建于 2026-09-04 20:04**，2026-09-16 11:52:23 启动，监听 127.0.0.1:8420。
           所有「运行时/数据面」结论只对该 binary 成立，**不能用 HEAD 的代码推断**。
  复核时间：2026-09-16 16:00–16:20 CST
  手段纪律：全程只读——`strings` / `grep` / `sqlite3 file:...?mode=ro` / loopback `curl` /
           `cc-stand status`（其内部含一次 DWS 身份自检，只读）。**未**改配置、**未**写库、
           **未**触碰 daemon 生命周期、**未**拉取或打印任何消息正文（所有数字均为计数/长度）。
  脱敏声明：本文不含私聊正文、成员姓名、工号、订阅 id 明文、数字员工 userId 明文与内部
           鉴权 header 名；peer id 仅以「已注册 peer」指代。
============================================================ -->

# 对《同身份多实例协同》来文的复核回执

## 0. 结论一览

来文 8 项（R0–R7）+ §4 勘误 + §11 现状，**逐条复核后全部成立**，其中 4 处数字/口径需要
修正或补充（见 §2）。没有发现任何一条是误报。

| 项 | 来文主张 | 本机复核 | 本轮处置 |
|---|---|---|---|
| **R0** | 生产跑已裁决退役的分支构建；seam 数据面在写；端点无鉴权可读正文 | ✅ **全部复现**，且比来文更严重（复核期间仍在写；非 launchd 托管） | ❌ **需 owner 裁决 A/B**，本轮不动生产（见 §3） |
| **§4 勘误** | 「DWS 历史消息不带发送来源实例标识」只对一半：带「是否 AI 发送」 | ✅ 成立（本机存量消息实测 + 全仓 0 消费） | ✅ **已落文档勘误**（见 §4） |
| **R1** | owner-reply guard 支持出站归属三态 | ✅ 落点符号与 bind 基础设施均存在，`ownerReplyEvidence` 无 `Origin` | ✅ **已落代码**（见 §4.3 更新）：L1 全覆盖，L2 待补；fail 方向按保守常量落地、仍待追认（§3.2） |
| **R2** | 同会话跨 item 重复外发闸门缺失 | ✅ 成立：真实重复外发已在库中对上；bridge 内 0 处相关去重 | ⏸ 未落代码：改审批/发送路径，需 L2+L3（§5） |
| **R3** | 36 处手写散文应下沉为 `peer_instances` | ✅ 成立（18 订阅 × 2 字段，交集 18/18） | ⏸ 未落代码：新配置面 + 模型可见 turn context（L2） |
| **R4** | `pending_reply` 是持久态、不可复用 | ✅ 成立（30 条，最早 2026-08-20） | ⏸ 未落代码：新状态需过 parity 守卫 + L2 |
| **R5** | A2A 结构化移交 | ⚠️ **部分成立**：事实修正——A2A **未挂载**（200 是 SPA 兜底），且来文修订版新增 R5′ 过渡通道（代码主张已核，见 §7.2） | ❌ **需 owner 产品裁决 A/B/C** + R5′ 的 L3 连通验证需授权（真实钉钉写入） |
| **R6** | 出站消息在 messages 视图不可见（设计使然） | ✅ 成立：回声过滤 + 游标推进，出站永不入本地 store | ⏸ 未落代码：新只读投影面（§5） |
| **R7** | `delivered_msg_count` 口径误导 | ✅ **成立且是本仓自己的坑**：该字段是 turn 输入游标 | ✅ **已落代码修正**（见 §4） |

---

## 1. R0 复核（P0，全部只读复现）

### 1.1 运行 binary 含退役 seam，HEAD 无对应代码 ✅

```
strings /tmp/cc-stand-integration/cc-stand \
  | grep -oE "external\.peers|external_events|external_reply_idempotency|reply_delivered|todo_created|/api/external/events" \
  | sort | uniq -c
```

⚠️ **本行初版是错的，已修正（CR 246249306）**：原来写成 `grep -o "external\.peers|external_events|..."`。
普通 `grep` 是 BRE，**未转义的竖线是字面量**，这个 pattern 要求命中字面串
`external.peers|external_events|…`，任何二进制里都不存在 ⇒ 恒为 0 行、`sort | uniq -c` 输出为空。
我实际跑的是带 `\|` 转义的版本（下表数字来自它），但**文档里转写成了空转的形状**——读者照抄会得到
空输出，并可能反向读成「seam 已经不在」。这与 §7.1 是同一类错误的第三种形态：*重跑了命令、
读到了数字，但没检查那个数字是不是由 pattern 本身决定的*。下表数字用修正后的 `-oE` 命令复跑一致。

| 符号 | 命中 |
|---|---|
| `external_events` | 15 |
| `external.peers` | 8 |
| `external_reply_idempotency` | 6 |
| `/api/external/events` | 1 |
| `reply_delivered` | 1 |
| `todo_created` | 1 |

HEAD 侧 `grep -rn 'yaml:"external' --include=*.go` 仅命中 `dingconfig/config.go` 的
`external_url` 三处；`type Config struct`（:56-67）**无 `External` 字段**。⇒ 来文 §3.1(a)
与 F8（「不能用 `config show` 的投影判断 HEAD 是否支持某字段」）都成立。

### 1.2 seam 数据面在生产库，且**复核期间仍在写** ✅（比来文更新）

`sqlite3 "file:$HOME/.cc-stand/state.db?mode=ro"`：

| 查询 | 来文（~15:50） | 本次（16:02） |
|---|---|---|
| `external_events` 行数 | 355 | **355** |
| seq 窗口 | 131–485 | **132–486** |
| 时间跨度 | 09-09 15:11 → 09-16 14:46 | **09-09 16:11 → 09-16 16:00:15** |
| kind 分布 | 345 + 10 | **`message_received` 345 + `reply_delivered` 10** |
| 覆盖订阅 / payload 合计 | 22 / 319 KB | **22 / 319,690 B** |
| `origin` 为空 | 355 行全空 | **355/355 全空** |

最后一条事件写在 **16:00:15**，我的查询在 **16:02:47** ⇒ seam 在复核的当下仍在摄取私聊
正文。`external_reply_facts` 3 行、`external_reply_idempotency` 3 行，与来文一致；
`reply_delivered` 的 10 个时间点（09-09 17:48 / 09-10 14:02 / 09-13 09:17 / 09-16 10:32、
10:35、11:28×3、13:50×2）与来文 §3.1(c) 的分类逐条对上。

### 1.3 端点无鉴权可读正文 ✅（未打印任何正文）

| 请求（均未带 Authorization / token） | 结果 |
|---|---|
| `?peer=<未注册>` | **404**（不是 401/403 ⇒ 只认 peer id，不认凭证） |
| `?peer=<已注册>&after=0` | **409** 游标早于保留窗 |
| `?peer=<已注册>&after=480&limit=5` | **200**，顶层键 `{events, grammar, has_more, latest_seq, oldest_seq}`；5 条事件的 payload 键为 `{anchor_message_id, content, message_id, origin}`（`reply_delivered`）与 `{message, source}`（`message_received`），单条 245–3957 字节 |
| `/a2a/agent-card.json` | 200 但 **`Content-Type: text/html`**（SPA 兜底首页，471 B）⇒ **A2A 根本没挂载**。⚠️ 本文初版把这个 200 读成「已挂载且无鉴权」，**是我复核错了**，见 §7.1 |

配置侧：`external.peers` 有 1 个 peer，`include_content: true` ⇒ 来文 §11.1「不是死配置」
成立（本文初稿若沿用「inert」判断会错）。

### 1.4 两处来文没有的新事实（影响 R0-A 的执行方式）

1. **生产 daemon 不受 launchd 托管**：`~/Library/LaunchAgents` 无 cc-stand plist，
   `launchctl list | grep cc-stand` 为空，pid 36731 的 PPID = 1，命令行是
   `/tmp/cc-stand-integration/cc-stand server -start-daemon`。⇒ **R0-A 不能写成
   `make restart`**（`deploy/install-launchd.sh` 管不到它），必须显式停掉该进程并按
   仓库既定部署路径重启；顺带说明「生产 binary 放在 `/tmp`」本身就是一条待修的部署偏差
   （`/tmp` 会被清理，且不是 AGENTS.md/`docs/launchd.md` 认可的位置）。
2. **本仓 P3 的构建配对检查抓不到这次漂移**：带版本戳的 HEAD CLI 对这个 server 报
   `build: unknown（… server 缺少版本戳 …，无法核对与 CLI 的构建）`；两侧都无戳时同样
   `unknown`。行为符合 P3 设计（缺戳归 unknown 而**不**默认健康），但结论是「无法核对」
   而不是「你在跑退役分支」。⇒ 建议把「server 必须带版本戳」写进 R0-A 的验收，否则下一次
   构建漂移仍然只能靠 `strings` 人肉发现。

---

## 2. 需要修正/补充来文的四处

1. **§11.4「4 个真人单聊未适配」——数字对，脚本不对。** 原样重跑 §11 的只读脚本得到
   **8**（26 个 `source.type == user` 订阅里，18 个已适配，余 8 个未适配）。逐条看这 8 个：
   4 个是助手/机器人账号与 owner 自己的控制台订阅（`我(小数)`、`Code助手`、`Aone助手`、
   `阿里云变更管控`），另 4 个才是真人单聊 ⇒ 来文的「4 个真人单聊」成立，但脚本用
   `source.type == 'user'` 当「真人」判据会把机器人账号一起算进来。建议脚本补一条排除
   （或在文中写明「4 = 8 减去 4 个非人类账号」），否则下一个人重跑会以为来文少报了一倍。
2. **R4 前提的数字已增长**：`pending_reply` 现为 **30** 条（来文 28），最早
   `2026-08-20T16:28:19+08:00`（来文「最早可追到 2026-08-20」✅）。结论不变：持久态、无超时，
   不可复用为带超时的对等等待。
3. **§3.1(b) 的 seq 窗口已前移**（131–485 → 132–486）：保留期剪枝 + 持续写入的正常结果，
   不是矛盾；但任何引用具体 seq 的结论都应以「窗口」而非绝对值表述。
4. **R7 的根因比来文更靠内**：`DeliveredMsgCount` 在 `bridge/types.go` 里属于一族
   `Delivered*` 字段（`DeliveredInstrCount` / `DeliveredExecutionResult`），语义都是
   「已投递给 **agent**」，即 turn 输入游标（`turn_input.go:127` 的 `msgs[DeliveredMsgCount:]`）。
   所以它不是「算错了」，而是**名字在跨边界阅读时歧义**；改语义会破坏 turn 增量与持久化状态
   兼容 ⇒ 正确修法是「对外投影改名 + 文档写明外发对账口径」，持久化字段名不动（见 §4.2）。

---

## 3. 需 owner 裁决的三件事（本轮不做）

### 3.1 R0：生产运行时与已结案裁决不一致（P0）

来文给了 A（滚动到 HEAD 构建）/ B（追认 seam 并补鉴权）两条，我**不自行选择也不自行执行**，
理由：① 两者都会改生产运行时或对外面；② 本机 `~/.cc-stand/` 在 2026-09-16 出现
`config.yaml.bak.dualinst-20260916-113756`、`self.md.bak.move-20260916-115147`，
`config.yaml` mtime 13:31:34 ⇒ **另一个 Agent 的双实例改造正在进行**，来文 §12 前置 3 要求
先对齐，我遵守；③ 滚动会打断在飞轮次（来文 F6 已实测）。

我的倾向与理由（供裁决，不代替裁决）：**R0-A**，因为 B 要为一段已裁决退役的代码补鉴权、
补归因、补 owner，等于把 R13 改判成「长期维护一个对外事件流」；而 A 的代价是一次有计划的
重启。若选 A，按 §1.4 修正后的步骤：

1. 先 `cc-stand inbox list` 确认无在飞轮次（`queued`/`processing` 为 0）；
2. 归档 seam 三表的**计数与时间范围**（不导正文），留审计线索，**不删表**；
3. 与双实例改造方对齐后再动 `config.yaml`（WebUI 保存走 ETag/If-Match，409 必须人工裁决，
   不得自动重试旧 PUT）；滚动后删除 `external:` 块（HEAD 下它只是被静默忽略）；
4. 按 `deploy/install-launchd.sh` / `make start` 的既定路径重启（**不要**再从 `/tmp` 裸跑），
   并确保构建注入版本戳（见 §1.4-2）；
5. 验收：`strings <binary> | grep -Ec 'external_events|/api/external/events'` = 0（**必须用 `-E`**，
   见 §1.1 的 BRE 教训）；`/api/external/events` 404 且响应体是 JSON 而非 SPA HTML；
   `cc-stand status` 的 build 行不再是 `unknown`；`cc-stand doctor` 与 `/healthz` 通过。

### 3.2 R1 的 fail 方向

来文建议 `Raw` 缺字段 / DWS 改名 / 插件不返回该标识时**fail 向「对等实例」**（不触发 guard、
本机照常补答），依据是 §2.1 的实测「错答案比晚答案更伤」。这个取舍会改变 owner-reply guard
的失败语义（从「宁可不说」变成「宁可补答」），属产品判断，**需 owner 追认**；追认前我不改
判据。注意来文自己登记的残余风险 F4（本人用第三方 AI 工具代发 ⇒ 被当成对等实例而抢话）
在该方向下会变常态，需要一并接受。

**更新（同日晚间，owner 指示在当前分支继续推进后）**：R1 已落代码，但 fail 方向**没有**按
来文建议改，而是落成具名常量 `unknownAgentSentOrigin = originOwnerHuman`（保守：未归属仍视为
本人，即保留 R1 之前的行为）。理由：两个方向的代价不对称——guard 多触发一次只是抑制一轮，
结果以 `ignored` + 可读证据留在 Inbox，operator 能看见并撤销；guard 少触发一次是多发一条
对外消息，撤不回。而且这个常量只在「平台没给信号」时生效：钉钉适配器对真人手打总是回 `no`
（缺字段就是肯定的 no），所以它实际影响的是存量归档消息与未来其他平台，而不是来文 §2.1 的
现场拓扑——那个拓扑已经由确定性三态修好，不依赖 fail 方向。改方向仍需 owner 追认，且必须
同时改常量、设计文档与 `TestUnknownAgentSentOriginIsResolvable`。

### 3.3 R5 的 A2A 方向

AGENTS.md「A2A」节明写「不要在没有明确产品方向时把它扩成通用 gateway」。来文把
「云端实例 → 本机 cc-stand 的入站委派」是否属于「cc-stand 委派需求」交给 owner，
我同意这个处理方式，**本轮不碰 `/a2a`**。

⚠️ **附带事实已更正**（§7.1）：本机 `a2a: {}` 时 `/a2a` 与 `/a2a/agent-card.json` **根本没有
挂载**（`bridge/server.go:733` 的挂载条件是 `newA2AExecutor(...) != nil`，即「仅在能解析出
后端时挂载」），两个路径返回的都是 SPA 兜底首页（`text/html`）。所以 R5 的工作量不是
「隔隧道 + 配 token」，而是先让 A2A 真正挂载（配后端 + `auth_token`）。而且 PI7 在这条路上
是**真实的缺口而不只是原则**：`bridge/a2a.go:211` 的 `a2aBearerGuard(token, next)` 在
`token == ""` 时直接 `return next`，即**未配 token 就是无鉴权**。今天没暴露只是因为端点未挂载；
一旦按 R5 挂载而忘配 token，就会得到一个无鉴权的入站委派面（可驱动本机起 proactive 轮次、
并在 `send_policy: auto` 的订阅上产生真实外发）。因此 R5 的验收必须包含「token 非空」，
并建议把 `a2aBearerGuard` 的空 token 分支改为拒绝启动或强制只绑回环 + 告警。

---

## 4. 已落地部分

第一阶段（`99112c280` / `92fdfe4af`）的选择标准是：只落「修正本 MR 自己引入/更新的文本与
字段」+「纯文档、L1、无需 owner 裁决」的部分。owner 指示「合并到当前分支上继续推进」后，
第二阶段把 R1 也落在本分支（§4.3）；仍需 L2/L3 证据或改审批/发送路径的项继续留在 §5。

### 4.1 §4.4 文档勘误（`docs/owner-reply-skip-design.md`）

「同账号多实例（已知语义边界）」那一节是**本 MR 的 `c869a27e6` 自己写进去的**（`git log -L`
可查），所以勘误必须随本 MR 走，否则 main 会当天合入一段已知为假的边界声明。按仓库惯例
**保留原文 + 标注失效**，新增「勘误（2026-09-16）」一节，写明：AI 发送标识可得且全仓 0 消费、
本机存量消息的计数分布（self 带标识 62 / self 不带 20 / 非 self 1129 + 14）、三态判据表、
bind 基础设施已存在（`bindOutboundMessage` / `currentRoundReplyEchoEvidence`）、
**R1 尚未实现且落地前不得声称 guard 已能区分对等实例**、以及缓解手段 ③ 降级为「已知有害」。
（**更新**：R1 已随后续提交落地，该节的「尚未实现」已改为「已实现」并写明两个遗留项：
fail 方向待追认、L2 证据待补；F3/F4 两条残余风险已进「失败模式」节。）

### 4.2 R7 口径修正（代码 + 文档 + 测试）

- `cmd/cc-stand/inbox_metadata.go`：元数据投影字段 `delivered_msg_count` →
  **`agent_input_msg_count`**（文本视图 `delivered_msgs:` → `agent_input_msgs:`）。该投影是
  本 MR 新增、尚未发布，改名零兼容成本；`InboxItem.DeliveredMsgCount` 是持久化状态，**不改名**。
- `bridge/types.go`：`DeliveredMsgCount` 注释补明「delivered 指投递给**模型**、不是投递到钉钉」，
  并写明外发对账只能用 `ActionPlan` / `ActionAttempt`。
- `skills/cc-stand/references/usage.md` + `CHANGELOG.md`：同一口径写进用户可见文档。
- 新增 `TestInboxMetadataRenamesAgentInputCounter`：断言投影只出 `agent_input_msg_count`、
  不再出 `delivered_msg_count`，文本视图同样改名（防止歧义名回流）。

这一条与来文 §8-F5 是同一个坑的两面：F5 是「查不到出站被误读为投递失败」（R6 解决），
R7 是「查到一个像出站计数的入站游标」。两者都会把排障者引向错误结论，而 R7 的载体
（`-metadata-only` 视图）恰好是本 MR 新加的、专门给 Agent 和工单用的视图 ⇒ 就地修掉。

---

### 4.3 R1 出站归属三态（代码 + 测试 + 文档）

按来文 §5-R1 的落点实施，但把平台特定知识留在适配器、bridge 只消费通用位（包边界要求）：

- `platform/types.go`：新增 `AgentSentState` 三态（`yes` / `no` / 未知）与 `Message.AgentSent`
  （`omitempty` 附加字段，存量归档加载后为未知，**无需迁移**）。三态而不是 bool 是故意的：
  「平台说这是真人手打」与「平台什么也没说」是两个不同事实，合并它们就等于让每个调用方去猜，
  而 guard 正是不能猜的地方。
- `platform/dingtalkdws/dws.go`：`aiSendFlagKeys` + `agentSentFromRaw`，`normalizeMessage` 把
  `messageAiSendFlag`（含两种大小写与 snake_case 变体）映射为三态。**钉钉对真人手打不带该
  字段**，所以在这个平台上「缺失」映射为肯定的 `no` 而不是未知——否则每条真人回复都会掉进
  bridge 的 fail 方向，把产品取舍当成常态路径。
- `bridge/engine.go`：`outboundOrigin` 四值（`owner_human` / `self_instance` / `peer_instance` /
  `unattributed`）、`classifyOutboundOrigin`（叠加调用方已有的本地出站判定，不重新推导绑定）、
  `firesOwnerReplyGuard()`、`unknownAgentSentOrigin` 具名常量、`resolveOutboundOrigin`（带日志，
  只记消息 id 与时间戳）、`label()` 与 `ownerReplyEvidence.Origin`。**两道闸同步收窄**：
  `ownerRepliedSinceTriggerLocal`（pre-round）与 `ownerRepliedSinceTrigger`（发送时）都只在
  origin 为「真人」时触发；对等实例的出站继续扫描下一条候选，轮次照常活着。
- 发送时闸的忽略理由常量 `ownerReplySkipReason` **一字未改**：`engine.go` 有两处用 `==` 比较它
  来识别「这轮是被 owner-reply guard 跳过的」（:641、:6502），改文案会破坏该判定；origin 只进
  pre-round 的证据后缀（其契约是 `HasPrefix(preRoundSkipReasonBase)`，允许追加）与日志。
- 测试 `bridge/owner_reply_origin_test.go`（5 个）+ `platform/dingtalkdws/dws_test.go`（适配器
  映射 5 例）。**反向验证**：把 `classifyOutboundOrigin` 改回「非本地出站即真人」（R1 之前的
  行为），4 个新测试 FAIL、既有 20 个 owner-reply 测试仍 PASS；改回后全部 PASS。既有测试全部
  构造不带 `AgentSent` 的消息字面量 ⇒ 落到未知 ⇒ 保守方向 ⇒ 行为与 R1 之前逐位一致，这也是
  选保守默认的直接收益：**存量契约零变化**。
- 文档：`docs/owner-reply-skip-design.md` 的判定算法伪代码、要点（三态 + fail 方向常量 +
  证据可见性）、失败模式（同账号多实例改为「已收窄」+ 新增 F3/F4）、勘误节状态改为「已实现」
  并列出两个遗留项、涉及文件补 4 处；`CHANGELOG.md` 增 Fixed 条目（紧邻 P2 那条多实例项）。

**遗留（两项，都不阻塞代码合入）**：① L2 证据——忽略理由文本与 decision 证据属模型/运维
可见面，按 `docs/agent-interaction-verification.md` 归 L2，需假 DWS 回放或真实单聊验证补证；
在拿到证据前不声称「已在真实多实例拓扑验证」。② fail 方向追认（§3.2 更新）。

**收益兑现前提**：来文说的「18 个订阅豁免可撤除」需要在 R0 处置后、用滚动到 HEAD 的运行时
逐个验证再撤，本文不代做（那是生产配置写操作，且与正在进行的双实例改造冲突）。

## 5. 本轮**不**落地的项与原因

| 项 | 不落地的理由 | 建议顺序 |
|---|---|---|
| R1 | ~~改 owner-reply guard 判据与 decision 证据 = 模型可见面，需 L2 证据；且 fail 方向待追认~~ → **已落地**（§4.3），仅 L2 回放证据与 fail 方向追认两项遗留 | 已完成 |
| R2 | 改 Action Plan 提交/审批路径，`auto`/`always` 档下会产生真实钉钉写入 ⇒ L2 + 真实链路 L3 | 下一顺位（已在生产造成真实重复外发） |
| R3 | 新配置面（`dingconfig` defaults/validation/README）+ 模型可见 turn context 注入 ⇒ L2 | R1 之后（否则 `owns`/`delegates_to_self` 没有确定性判据可用） |
| R4 | 新增 inbox 状态 ⇒ 必须同改 `web/src/lib/labels.ts` 并通过 `web/scripts/inbox-status-parity.test.mjs`（HEAD `6bd5936cd` 刚落地的守卫）；状态机 + 模型可见 decision ⇒ L2 | R3 之后（依赖域表） |
| R6 | 新只读投影面（或 `outbound_hidden` 响应字段），虽为 L1，但会动 `/api/subscriptions/{id}/messages` 的响应形状与控制台读取 | 可独立排期；短期正确取证入口见来文 F5（`action_attempts[].remote_message_id` + `dws chat message list-all`） |
| R5 | 需 owner 产品裁决（§3.3），且 L3 + 隧道鉴权 | 最后 |

另一个理由曾是本 MR 的状态（30025996 已由评审人三轮复核、8 条行内意见全部闭环、只剩
`approver_number` 一个 blocker）。**owner 后续指示「合并到当前分支上继续推进」**，因此 R1 起
的后续项直接落在本分支，每次推进都在 MR 里显式说明范围变更，由评审人决定是否要求拆分。

**共同前置沿用 PI0**：R1–R7 的任何「本机实测」都必须在 R0 处置之后重做，否则是在退役分支
构建上验证 HEAD 的行为（来文 F0/F8）。本文所有运行时结论都已标注 binary 基线。

---

## 6. 复核纪律回执

- 只读：未改 `~/.cc-stand/config.yaml`、未写 `state.db`（全程 `mode=ro`）、未启停 daemon、
  未调用任何写接口；唯一的外部调用是 `cc-stand status` 内部的 DWS 身份自检。
- 不打印正文：所有 payload 只取 `length()` / 键名 / 计数；peer id、订阅 id、会话 id 均未明文
  出现在本文（`substr(...,1,18)` 或计数）。
- 不采信来文数字：§1.2 / §2 的四处差异都是重跑得到的，其中两处（seq 窗口、`pending_reply`
  计数）是时间推移，一处（真人单聊 4 vs 8）是判据口径，一处（R7 根因）是更靠内的解释。
- **也不采信自己的上一轮结论**：§7.1 记录了我自己的一处复核错误（A2A 的 200 是 SPA 兜底、
  不是已挂载），以及对端修订版自我更正后我重跑核实的结果。“重跑命令”不等于“读完了命令的
  输出”：只看状态码不看 `Content-Type` 就会把兜底页当成端点存在。**该教训已固化为规则**：
  探活 HTTP 端点必须同时校验状态码、`Content-Type` 与 body 形状（SPA 兜底会把任何未挂载
  路径伪装成 200），并写进了 §8.3 的验收判据。
- 来文原样入库：`docs/reviews/2026-09-16-peer-instance-coordination.md` 未改动一字，
  与既有 `docs/reviews/` 五份来文/回执同一惯例。


## 7. 对来文修订版（2026-09-16 晚间更新）的复核

对端在我将原文入库（`99112c280`）之后就地更新了来文，新增 23 行：§2.4（「适配全部落在闸
之后，结构上够不着」）、R5 的自我更正、R5′ 过渡通道、以及 §12 的 R5′ L3 验证规程。
修订版同样原样入库（本轮提交），以下是逐条复核。

### 7.1 我的复核错误（已更正）

本文 §1.3 初版把 `/a2a/agent-card.json` 的 **200 当成了「已挂载且无鉴权」**，错。只看了状态码、
没看 `Content-Type`：实际返回 `text/html; charset=utf-8` + 471 B 的 SPA 首页，`POST /a2a` 同样。
真实情况是 **A2A 未挂载**（`bridge/server.go:733`：仅当 `newA2AExecutor(...) != nil` 时才注册三个
handler），请求落到前端兜底。对端在自己的修订版里先纠正了这一点，我的复核反而没纠出来——
这正是来文 §13「不要转述结论、重跑命令」要防的形态：我重跑了命令，但只读了它输出的一半。
已更正 §0 表、§1.3、§3.3。

### 7.2 R5′ 的代码主张：成立

- `bridge/engine.go:4432-4440`：`if msg.IsSelf { if command, ok := parseCCStandDingTalkCommand(msg.Content); ok {
  startProactiveForSubscription(...); emit(...); lastHandled = ...; **continue** } }` ⇒ 确实**不进
  `enqueueMessage`**，因此天然绕过 pre-round owner-reply 闸（那道闸在轮次入队路径上）。
  两实例共用同一钉钉身份 ⇒ 云端发的消息在本机看来就是 self，命令会被接受。
- 自聊订阅实测（只读，不输出 id 明文）：`send_policy: auto`、`trigger_scope: all`、
  `allow_extended_send: true`、`skip_if_owner_replied` 未设（= 默认继承 true）——与来文描述一致。
  注意最后一项：该订阅**并未**豁免 owner-reply 闸，但 R5′ 路径本来就不经过它，所以不矛盾。

### 7.3 R5′ 的 L3 连通验证：**本轮不执行**，需你授权

来文 §12 给的规程是向账号自聊会话发一条 `/cc-stand` 命令并等真实回复。这是**真实钉钉写入**
（自聊会话 + `send_policy: auto` ⇒ 会真发一条消息），且自聊会话云端也在监听（弱回执通道，
存在回声循环风险）。因此我只做了代码与配置层面的只读核实（§7.2），**没有发任何消息**。
要跑请明确授权，并按来文要求：只用自聊会话、指令体内显式限定「只在本会话回复、不向其他
会话发送、不建待办、不贴表情」，验收看 inbox 出现 proactive 轮次且 `decision.reasoning` 不含
`pre-round: 本人已回复`。

另：R5′ 本身对 cc-stand 是**零改动**（云端侧改一条规则），所以它不需要本仓任何提交；它的四个
代价（串行、命令文本永久留在自聊、无正式回执通道、依赖 `msg.IsSelf`）来文已自行登记，我复核后
认同，并补一条：**该路径无鉴权也无类型契约**，任何能向该账号自聊会话发消息的主体都能驱动本机
起轮次——在 R0 未处置、且存在第二个同身份消费方的当下，这是 R5′ 从「过渡通道」变成「事实控制面」
的主要风险，建议在采用前先把这个取舍写进 `docs/peer-handoff-epic.md`。

## 8. R0-A 执行规程（前置已备，**待 owner 一句「go」才执行**）

owner 已选 **R0-A（滚动到 HEAD 构建）**。以下是我在**只读**范围内已经完成的前置，与执行当天
必须重跑的检查。第 3 步起是生产写操作，**未获明确指令前不执行**。

⚠️ **排序修正（对端追加件 v2 §4.4，已接受）**：若 owner 同时放行 R5′ 的 L3 验证，则
**先跑 R5′、再滚 R0-A、滚完复测一次**。R5′ 不依赖 R1/R0（命令分支在 HEAD 与生产 09-04
binary 上都存在），而 R0-A 要停/起 daemon；反过来做会把「通道是否通」与「滚动是否引入回归」
两个变量混在一起。

### 8.1 前置状态（2026-09-16 18:08 实测，全部只读）

| 检查 | 结果 |
|---|---|
| 在飞轮次（`queued` / `processing`） | **0** ⇒ 滚动不会打断在飞轮次（来文 F6） |
| `~/.cc-stand/config.yaml` mtime | 13:31:34（已 4.5 小时未动）；`config.yaml.bak.dualinst-*` / `self.md.bak.move-*` 共 5 个备份在位 ⇒ 另一 Agent 的双实例改造当前**静止**，但执行前必须重查 |
| seam 是否仍在写 | **是**：最后一条事件 17:52:47（归档前 16 分钟） |
| seam 三表现状 | `external_events` **350** 行（7 天保留期把 355 剪到 350）、seq **144–493**、`message_received` 340 + `reply_delivered` 10、22 订阅、payload **337,624 B**、`origin` **350/350 空**；`external_reply_facts` 3、`external_reply_idempotency` 3 |
| 运行进程 | pid 36731，`/tmp/cc-stand-integration/cc-stand server -start-daemon`，PPID=1，**不受 launchd 托管**（无 plist）；binary 构建于 2026-09-04 20:04，含内嵌 DWS |

### 8.2 已完成的两件准备工作

1. **审计归档**（来文 R0-A 前置：归档计数与时间范围、**不删表**、不导正文）：
   `~/.cc-stand/external-seam-archive-20260916.json` —— 三表的列名、行数、seq 与时间范围、
   kind 分布、订阅数、payload 字节合计、`origin` 空值行数，以及 binary/pid 基线。落在 data dir
   而**不是仓库**：它是本机运行时证据，不属于代码历史。
2. **待装产物**：`./cc-stand`（gitignored），由 `CC_STAND_SKIP_BUNDLED_DWS=1 make build` 构建，
   带版本戳（`-X main.version` / `main.commit` / `main.buildTime`）。**产物与 sha256 会随 HEAD 变，
   执行当天必须重建并重测**，不要引用本文写作时的那一份。
   自检命令与结果（**修正后**，见 §1.1：初版写的 `grep -c 'a|b'` 在 BRE 下竖线是字面量、恒为 0，
   那个 0 不携带任何信息）：

   ```bash
   strings ./cc-stand                          | grep -Ec 'external_events|/api/external/events'   # → 0
   strings /tmp/cc-stand-integration/cc-stand  | grep -Ec 'external_events|/api/external/events'   # → 13
   ```

   同一条命令在新旧 binary 上给出 **0 vs 13**，这才是「HEAD 已无 seam」的有效证据（CR 246200503）。
   ⚠️ 它是用 `CC_STAND_SKIP_BUNDLED_DWS=1 make build` 构建的：沙箱连不上 gitee（pinned DWS
   v1.0.58），所以**不含内嵌 DWS**，运行时回退本机 `~/.local/bin/dws`（实测 **v1.0.57**，高于
   doctor 门禁 1.0.55，可用）。而**在跑的旧 binary 是含内嵌 DWS 的构建** ⇒ 若要维持同形，需在
   能联网的机器上跑 `make build`（会拉 v1.0.58）。这是一个需要你选的子项：**同形（联网重建）**
   还是**现在就滚（非内嵌，依赖本机 wrapper）**。

### 8.3 执行步骤（每步都可单独停）

1. **重跑前置**：在飞轮次为 0；`config.yaml` mtime 未变；确认没有别的 Agent 正在写 config。
2. **备份配置**：`cp ~/.cc-stand/config.yaml ~/.cc-stand/config.yaml.bak.r0a-$(date +%Y%m%d-%H%M%S)`。
3. **停旧进程**：`kill 36731`（先 TERM，等端口释放；必要时再 KILL）。
   ⚠️ `make stop` **停不掉它**——该 target 只跑 `deploy/install-launchd.sh uninstall`，即
   `launchctl bootout`（无 plist 时静默无操作）。也不要用 `pkill -f cc-stand` 模式匹配：本机还有
   一个 8 月 26 日遗留的测试 server（pid 78962，监听 :65040）会被误杀。
4. **按既定部署路径起新服务**：`make start`（= `install-runtime` 把产物装到
   `~/.cc-stand/bin/cc-stand` + `~/.cc-stand/web-dist`，再 `deploy/install-launchd.sh install`，
   日志落 `~/Library/Logs/cc-stand.log`）。这会**引入 launchd 监管形状**（KeepAlive 自动拉起、
   日志位置变化）——顺带修掉「生产 binary 放在 `/tmp`」这条部署偏差，但形状变化本身需你确认。
   若不接受 launchd，退路是从 `~/.cc-stand/bin/cc-stand` 手工起 `server -start-daemon`（仍脱离
   既定路径，不推荐）。
   ⚠️ **CLI 与 daemon 是同一个 binary（对端审计 §5 发现，已本机核实）**：
   `~/.local/bin/cc-stand` 是指向 `/tmp/cc-stand-integration/cc-stand` 的 **symlink**
   （建于 09-04 21:45，该 binary 含 seam 符号 12 处）。所以滚动必须**同时重指 PATH 上的 CLI**
   （否则 daemon 是 HEAD、CLI 仍是退役分支，下一次排障又会拿到错的 CLI 行为），并复核任何
   依赖旧 CLI 行为的脚本/习惯用法。`make start` 本身**不会**改这个 symlink。
5. **删掉 config 的 `external:` 块**（HEAD 下它只是被静默忽略，留着就是下一次 F8 误判的种子）：
   走 WebUI 或 `cc-stand config edit`（ETag / If-Match），**不要**盲写文件；返回 409 说明另一
   Agent 正在改同一份配置，必须人工裁决，**不得**自动重试旧 PUT。
6. **验收**（来文 R0-A 四条 + 我补的三条）：
   - `strings ~/.cc-stand/bin/cc-stand | grep -Ec 'external_events|/api/external/events'` = 0
     （**用 `-E`**；同一条命令对旧 binary 应给出 13，用来自证 pattern 有效）；
   - `curl -s 'http://127.0.0.1:8420/api/external/events?peer=<旧 peer id>'` → 404，**且响应体是
     JSON `{"error":"not found"}` 而不是 SPA HTML**（用来区分「端点真的没了」与「路由兜底」——
     这正是 §7.1 我踩过的那个坑）；
   - `cc-stand config show` 不再投影 `external:`；
   - `cc-stand status` 的 build 行 = **match**（不再 `unknown`）；
   - `cc-stand doctor` 与 `/healthz` 通过；
   - 三张 seam 表**仍在**（未删，审计线索保留）；
   - `cc-stand inbox list` 正常，无新增 `failed` 轮次。
7. **回滚**：`kill <新 pid>`（若走 launchd 则 `make stop`）+ 重新起
   `/tmp/cc-stand-integration/cc-stand server -start-daemon`。旧 binary 与旧日志**保留原位不删**，
   回滚因此是一步操作。

### 8.4 未决子项（执行前需要你点头）

| # | 子项 | 选项 |
|---|---|---|
| a | 产物形态 | ① 现在这个非内嵌 DWS 构建（依赖本机 v1.0.57 wrapper）／② 联网重建含内嵌 v1.0.58 的同形产物 |
| b | 监管形状 | ① `make start` 引入 launchd（推荐，顺带修 `/tmp` 偏差）／② 维持手工裸进程但换到 `~/.cc-stand/bin` |
| c | 与另一 Agent 的时序 | 双实例改造当前静止 4.5 小时；是现在插进去，还是等它收尾 |
| d | **PATH 上的 CLI** | 滚动后把 `~/.local/bin/cc-stand` 重指到 `~/.cc-stand/bin/cc-stand`（建议），还是保留旧 symlink |

### 8.5 升级到 HEAD 的安全性：双开关不会把 pre-round 闸重新打开

担心：HEAD 把 owner-reply 拆成两道闸（本 MR 的 P2），而 **0/18** 个已适配订阅设了
`skip_pre_round_if_owner_replied` ⇒ 滚动后 pre-round 闸是否会重新打开、把 10:47 那次静默失效带回来？

**不会**，且这条不能只靠读代码（对端审计 §5 的要求，也是 §7.1 的教训）：

- 代码侧：`ShouldSkipOwnerReplied()` = `SkipIfOwnerReplied == nil || *SkipIfOwnerReplied`
  （**nil 时默认 true**）；`ShouldSkipPreRoundOwnerReplied()` 在 `SkipPreRoundIfOwnerReplied == nil`
  时 **return `ShouldSkipOwnerReplied()`**，否则取显式值。
- **承重的实测计数**（CR 246249356：此前只写了「18 个订阅已显式 false」而没点名是哪个字段，
  与上文「0/18 设过 pre-round 字段」并置会读成自相矛盾）：

  ```bash
  grep -c "skip_if_owner_replied: false"   ~/.cc-stand/config.yaml   # → 18
  grep -c "skip_pre_round_if_owner_replied" ~/.cc-stand/config.yaml  # → 0
  ```

  ⇒ 结论「两道闸滚动后仍都关着」**完全挂在 18 个订阅显式写了 `skip_if_owner_replied: false`**
  这一件事上（pre-round 字段一个都没设，靠 nil 继承）。**只要有一个订阅两栏都不写，nil 继承链
  会同时打开两道闸**，因此滚动后的实测验收（下面三条）不是形式动作。
- **必须实测的验收**（滚动后、删 `external:` 块之前做）：
  1. 向一个已适配的测试订阅发一条入站，确认新轮次的 `decision.reasoning` **不含**
     `pre-round: 本人已回复`；
  2. `cc-stand subs show <id>` 能读出**两个**开关的有效值（验证三态 flag 解析与继承展示）；
  3. 重跑 seam 符号与端点检查（§8.3 第 6 步）。
- 反向提醒：正因为 18 个订阅靠「两道闸全关」代偿，**R1 落地后这些豁免应当逐个收回**（而不是
  一次性全删）：每收回一个，就恢复一个订阅的「真人手打不抢话」保护；而收回的前提是滚动已完成
  （否则生产 binary 里根本没有 R1）。

## 9. 对追加件（`…-followup.md`）的复核

追加件有两个版本：**v1**（F1/F2/F3，入库 `f1e1ad30d`）与对端随后就地替换的 **v2**
（W1/A1/A2/A3，本轮入库）。v2 的代码基线已是 `2d364eb19`，因此它读到了我的 §7 更正，
并**撤回了自己的 F3 异议**。以下按 v1 的三项编号保留复核记录，并在 §9.5 记 v2 的增量。

### 9.1 F1（A2A 未挂载）：**成立，且我方已独立更正在前**

追加件要求「对端改回执 :35 / :87 / :165」——这三处在 `2d364eb19` 里**已经改完**（§0 表 R5 行、
§1.3 表、§3.3），并记为 §7.1「我的复核错误」。两边独立得出同一结论，判据也一致（看
`Content-Type` 与 body 形状，不看状态码）。无需再动。

### 9.2 F2（R5′ 零基建承接通道）：**新增事实全部核实成立**

除 §7.2 已核的两条（`msg.IsSelf` 分支 `continue` 不进 `enqueueMessage`；自聊订阅
`auto`/`all`/`allow_extended_send: true`）之外，本轮补核：

- **命令文法**（`parseCCStandDingTalkCommand`）：严格小写 `/cc-stand` + 空白（空格/tab/CR/LF）
  + 非空指令；等于前缀本身或无空白分隔均不触发 ✓ 与其描述逐字一致。
- **串行闸**：`hasActiveStandardProxyTurn` 确在 `bridge/server.go:2454/2478`，连发会撞 403 ✓。
- **自聊通道休眠**（只读，不打印 id 明文）：message 文件 mtime **2026-08-18 14:50**、历史 11 条
  消息其中 **10 条 `is_self=True`**、跨度 08-13 → 08-18、`cursors` 表**有**该订阅的行 ⇒
  「29 天无新消息被摄取」与「传输前提成立（自发消息历史上确实被摄取过）」都对。
- **方法论更正成立**：`last_active_at` 由 `subscriptionLastActiveAt` / `LastActiveAtBySubscription`
  从 inbox 与消息数据推导，反映的是「最近摄取到新消息」，**不是「最近被扫描」**；因此不能据
  mtime 断言自聊订阅已脱离扫描集（`cursors` 有行），也不能据 `last_active_at` 断言新的自发
  消息一定会被发现。⇒「休眠 1:1 会话里的自发消息能否被当前扫描循环发现」**只读证据无法回答**，
  这是 R5′ 最大的未验证风险（其 §2.4-5）。

**N1 / N2 的区分接受**：R1 解决的是 N1（成员提问 → 本机不再被对等实例的出站判死），
**不解决 N2**（云端主动把任务派给本机承接）——R1 只改归属判定，不新增派发通道。这个区分是对的，
我方 §4.3 没有点出来。

⚠️ **但有一处是假设、不是事实**：追加件 §2.1 写「owner 现在关心的是 N2」。这是对 owner 意图的
推测，本文不采信也不转述为结论；**需 owner 自己确认**。若 owner 关心的其实只是 N1，则 R5/R5′
整条线可以降级，R2（已在生产造成真实重复外发）应当排到它前面。

**R5′ 的 L3 验证仍未执行**（同 §7.3）：其 §2.5 规程要往真实钉钉会话发命令并等自动回复
（`auto` 档会真发），属真实钉钉写入，需 owner 显式放行。红线（不得用成员会话验证、指令体内
限定只在本会话回复/不建待办/不贴表情）我认同，放行后按此执行。

### 9.3 F3（对 `unknownAgentSentOrigin` 的异议）：**对端已在 v2 中撤回（W1）**

v1 登记了对保守方向的异议；v2 §1（W1）**撤回**它并接受 `originOwnerHuman`，理由是两条：
① 代价不对称的论证未把「不可撤销」计入权重；② 适配器实测使其依据失效——钉钉实时链路上
`unknown` 永不出现（真人手打 = 确定的 `no`），所以来文 §2.1 的现场拓扑是被确定性三态修好的，
**与 fail 方向无关**（他们自己把这称为「因果判断错了」）。

他们同时提了一条文档要求（不是异议）：必须写明 `unknown → owner_human` 意味着**存量归档消息
一律被视为「本人已回复」**，且只影响归档与非钉钉平台。已落进
`docs/owner-reply-skip-design.md` 的要点节（新增一条「这个分支到底什么时候会走到」），
勘误节的「fail 方向待追认」也改为已结案。方向不再是待决项，但仍是**显式常量 + 守卫测试**。

### 9.4 双方收敛的两点（记录以免日后重复讨论）

- 追加件采纳我方对 R7 的定性（「turn 输入游标」比「计数不可信」更准确）。
- 追加件采纳三态设计（`Yes / No / Unknown`）优于其原提的二态，理由是把「平台明确说人类手打」
  与「平台什么都没说」分开、避免 caller 各自猜；并要求据此更新来文 §5-R1。

### 9.5 v2 的增量（A1/A2/A3）与两条建议的处置

- **A1（N1/N2 区分）**：接受，已记在 §9.2。R1 解决 N1，**不**解决 N2（云端主动派发→本机承接）。
  但「owner 现在关心的是 N2」仍是**对端对 owner 意图的推测**，本文不采信；若 owner 关心的只是
  N1，则 R2（已在生产造成真实重复外发）应排在 R5/R5′ 之前。
- **A2（控制通道实测）**：我方已独立核实（§9.2），包括自聊订阅 29 天无摄取、`cursors` 有行、
  以及 `last_active_at`/mtime 只反映「最近摄取到新消息」的方法论警告。
- **A3（R5′ 验证规程 v2）与其 §4.4 排序建议**：**接受「先测 R5′、再滚 R0-A、滚完复测一次」**。
  理由成立：R5′ 不依赖 R1/R0（`parseCCStandDingTalkCommand` 分支在 HEAD 与生产 09-04 binary 上
  都存在），而 R0-A 要停/起 daemon，之后立刻测会把「通道是否通」与「滚动是否引入回归」两个变量
  混在一起。⇒ §8 的 R0-A 规程因此**排到 R5′ 验证之后**，前提是 owner 先放行 R5′（四次真实发送）。
- **建议一（方法论固化）**：「探活 HTTP 端点必须校验 `Content-Type` 与 body 形状，SPA 兜底会把
  任何未挂载路径伪装成 200」——已固化到两处：§6 的纪律回执，以及 §8.3 第 6 步的验收判据
  （404 且响应体是 JSON 而非 SPA HTML）。
- **建议二（`doctor` 硬检查构建戳可比对）**：登记为**待议 R8**，本轮不做。它与本 MR 的 P3
  同源（P3 已给出 match/mismatch/unknown，但两侧都无戳时只能 unknown），要把它变成硬检查需定义
  「不可比对」时的退出码与对开发构建的豁免，属独立变更；且本 MR 已在待 approve 状态。

## 10. 对《协同链路审计》（`…-coordination-chain-audit.md`，320 行）的复核

对端第三次投递（审计文档，原样入库）。9 项里 **7 项本机独立复现成立**、**1 项归因到我方文档
不成立**、**1 项我方补出更强的证据**。

### 10.1 成立并已核实（不采信其转述）

| 项 | 我方复核结果 |
|---|---|
| §1 撤回「本地适配在当前 binary 上无效」 | ✅ **撤回正确**。`git log -S "SkipPreRoundIfOwnerReplied" -- dingconfig/config.go` 唯一命中 `c869a27e6`（2026-09-15），生产 binary 构建于 **2026-09-04 20:04**，早 11 天 ⇒ 生产上 pre-round 闸读的就是 `ShouldSkipOwnerReplied()` 同一个开关，`skip_if_owner_replied: false` **同时关掉两道闸**，适配有效 |
| §4 seam 仍在镜像出站正文 | ✅ 且**比其数字更新**：`external_events` **363** 行 / seq **146–508** / 最新 **20:14:25**（其 361 / 146–506 / 20:05:35，我晚 9 分钟）；`reply_delivered` **11** ✓ |
| §5 升级到 HEAD 不会重开 pre-round 闸 | ✅ `ShouldSkipPreRoundOwnerReplied()` 在字段 nil 时继承 `ShouldSkipOwnerReplied()`；**18 个订阅显式写了 `skip_if_owner_replied: false`**（而 `skip_pre_round_if_owner_replied` 一个都没设）⇒ 两道闸保持关闭。**但验收必须实测**，承重计数与判据已写进 §8.5 |
| §5 `~/.local/bin/cc-stand` 是 symlink | ✅ **成立且是我 §8 规程的漏洞**：`~/.local/bin/cc-stand -> /tmp/cc-stand-integration/cc-stand`（建于 09-04 21:45），该 binary 含 seam 符号 **12** 处 ⇒ **CLI 与 daemon 是同一个退役构建**。`make start` 不改这个 symlink，滚动必须同时重指 CLI，否则 daemon 是 HEAD、CLI 仍是退役分支。已补进 §8.3 第 4 步与 §8.4 子项 d |
| §3 `approval` 档下双发是必然而非偶发 | ✅ 本机配置实测：18 个已适配订阅 = **12 `approval` / 6 `auto`**，且 18 个全是 `source.type: user`。「批量审批」这一最自然的运维动作在最常用档位下必然双发 ⇒ **同意 R2 排到 R3/R4 之前** |
| §2 L1 模型编造因果并已入库 | ✅ 只读复核（不打印事件正文）：存在 `status=superseded`、`decision IS NULL`、events 中**恰有 1 条**内容含 `owner_reply` 归因的 item（订阅前缀 `sub_549650e40c6b87`）。代码侧同样支持其结论，但我 §10.1 初版把写入点写成了**封闭枚举**且只列了 4 处（CR 246249351）；补跑全仓命令后确认是 **10** 处 `Status = StatusSuperseded` 赋值（可复现：`grep -rn "Status = StatusSuperseded" --include='*.go' .` 排除 `_test.go` → 10 行，全在 `bridge/`；**非赋值的其余 12 处已全量分类**（CR 246361923：初版只列了 4 处比较，实际是 6 处）：比较 6——`engine.go:6909`/`:7543`/`:9455`、`acp_retry.go:60`/`:137`/`:230`；switch case 1——`engine.go:7533` 的 `case StatusSuperseded:`（**桁判据：值 switch 里 tag 表达式就是该标识符本身**；注意 `acp_retry.go:137` 语法上也是 `case`，但它是 `case i.UserInterrupted || i.Status == StatusSuperseded:` 这种布尔 case，归入上面的「比较」桁——按「含该词的 case 行」数会得到 2 而不是 1）；声明与注释 2——`types.go:23`/`:24`；openClass 的 case 列表 1——`types.go:49`；子串误命中 2——`types.go:690`/`:697` 是 `toolStatusSuperseded`（另一个标识符）。合计 10 + 12 = **22**，与 `grep -rn "StatusSuperseded" --include='*.go' .` 排除 `_test.go` 的计数一致；`store.go` 与 `inbox_eviction.go` 零命中）。初版写「全仓」时我只跑过 `bridge/`，属于把「与取证范围一致的 10 处」升成了「全仓 10 处」，现贴命令供重跑——`worker.go:608`、`turn_helpers.go:35`、`engine.go:770`/`:6891`（`InternalExecute`）/`:7458`、`:7524`（`completeExternalExecuteClaimed`）/`:7755`（`supersede`）、`execution_progress.go:213`/`:377`/`:394`。结论不变且更强：**这 10 处都只改 `Status`，既不写 `Decision` 也不产生事件文本**，而 guard 落库的两处（`engine.go:6386-6387`、`:10588-10589`）写的是 `StatusIgnored` + `Decision.Action="ignore"`，`:6502` 还靠 `Decision.Reasoning == ownerReplySkipReason` 反向判定。**匹配形状**（此前未写明，读者无法复现我排除了什么）：我用的是 `instr(events.content, 'owner_reply')` 字面匹配，而 guard 会落库的四个串是 `ownerReplySkipReason`（中文）、`preRoundSkipReasonBase`（中文）、`skipped_owner_replied:`、`pre_round_skipped:`——逐个实测**没有一个包含字面 `owner_reply`**（四个串的后缀是 `owner_replied`，即 `owner_repl` + **`ied`**，而目标字面是 `owner_repl` + **`y`**，所以不是子串；我初版写的「多一个 `e`」是错的解释、对的结论，已更正）⇒ 那条事件正文**只可能是模型生成文本**，不是 guard 写的字符串。这比「只改 Status」更直接 |
| §8 L6/L7 两条独立健康缺陷 | ✅ 且**累计量级远大于其描述**：`server.log` 里 `unread conversation scan failed` **332** 行、`DWS profile list has no stable active primary` **840** 次（其描述的是近期窗口内的 70/40+ 与连续 7 次）。两者自 09-04 启动以来持续累积 |

### 10.2 不成立：把 R8 的同类项归到「回执已登记的 P13」

审计 §3（R8）与 §9 两处写「这与**回执已登记的 P13**（daemon 重启把轮次落 `failed` 且
`decision=null`、`events=[]`）是同一类缺陷」。**我方回执没有 P13**：`grep -rn "P13" --include=*.md`
在除审计文档之外的全仓命中数为 **0**。最接近的是**来文自己的 §8-F6**（daemon 重启打断在飞轮次
⇒ 落 `failed`），我在 §1 里引用过它，但那不是「P13」，也不是我方登记的条目。

这不影响 R8 的实质（**终态转移必须携带机器可读原因**这个 Story 成立，且 L1 是它的活证据），
但**归属必须改**：R8 的同类项应引「来文 §8-F6」，不能引一个不存在的我方编号——否则下一个读者
会去我方文档里找一个查无此条的 P13，正是 PI0/F8 要防的那类失真。

### 10.3 我方补出的一条更强关联：L7 × R1

L7（`DWS profile list has no stable active primary`，840 次）不只是「身份判定降级运行」的健康
问题，它**直接削弱 R1 与 owner-reply guard 的判据**：`isSelfMessage` → `classifySelfMessage`
依赖持久化 `self_info`，身份不可用时走 `selfIdentityUnavailableError` 路径、**fail-open 判为
非本人**（见 `docs/owner-reply-skip-design.md`「身份缺失」失败模式）。也就是说：在 L7 未修之前，
guard 有可能**根本不认得本人消息**（既不会因真人回复而抑制，也不会因对等实例而误抑制——它
直接不参与判定）。⇒ **L7 应与 R0-A 同批处置**，否则 R1 的三态判据建立在一个降级的身份输入上，
而 R5′ 的 L3 验证（依赖 `msg.IsSelf`）同样会被它污染。这条是审计文档没有的。

对端在 CR 246278668 里把这条链推到了代码面（本机复核一致）：`bridge/engine.go` 的 `isSelfMessage`
直接 `isSelf, _ := e.classifySelfMessage(msg)` **吞掉 error 只取 bool**，而身份缺失走
`selfIdentityUnavailableError` 并返回 `false` ⇒ 身份不可用时 `msg.IsSelf` 恒为 false，两道闸里的
`if !e.isSelfMessage(m) { continue }` 会跳过**全部**候选。所以退化态下不是「guard 判错」而是
「guard 不参与」；对端脚本里 `me == ""` 把 61 个 `target` 为空的 1:1 全部当成自聊，是同一根因的
第三种表现。⇒ 除 L7 本身外再记一条独立缺陷：`cc-stand status` 在身份拉取失败时仍渲染一个
正常形状的 `dws` 块（`cmd/cc-stand/status_cmd.go` 三个 `apiGet` 全是 `_ =` 丢错误），调用方无法
区分「身份不可用」与「身份为空」——与本 MR P3「缺版本戳归 `unknown` 而不默认健康」同构，已登记待做。

对端在 CR 246362881 里补核了这条链**最不显然的一环**并成立（本机复复核一致），补记在此：
「身份不可用时 `msg.IsSelf` 恒为 false」需要证明那个**字段**（看上去像平台事实，声明在
`platform/types.go`）也被清零。实际它由 cc-stand 覆写：`bridge/engine.go` 的 `markSelfMessage`、
`bridge/worker.go` 的 `enqueueMessage`；钉钉适配器只读不写（`dws.go` 零赋值）；且
`markSelfMessage(msg)` 紧挨在 `bindOutboundMessage`（位于 **`bridge/action_plan_recall.go:75`**，
不在 `engine.go`）前一行（摄取路径与落库前都 mark）。
⇒ 链闭合：身份退化 ⇒ `IsSelf` 恒 false ⇒ guard 跳过全部候选，**同时** `bindOutboundMessage`
也绑不上（它要求 `message.IsSelf`）⇒ R1 的 ID 级证据腿在退化态下也是空的。这是「L7 应与 R0-A
同批处置」的第二个理由：不修身份，R1 的两条腿（AI 标识三态 + 本地归属）会同时失效。

### 10.4 处置与排序

- **接受其 §9 排序的骨架**，并按 §10.3 调整：L1 回传（本条即回传）→ **R0-A**（含 CLI symlink
  与 L7）→ R2 → R5′ L3 验证（需放行）→ R3/R4 → R6 → R5。R0-A 与 R5′ 的先后按其 §4.4：
  **先测 R5′、再滚 R0-A、滚完复测**（变量最少），前提是 owner 放行 R5′ 的 4 次真实发送。
- **R8 登记为待做**（终态转移携带机器可读原因：`superseded_by` + reason 枚举），与来文 §8-F6
  合并为一个 Story；本轮不做（改状态机语义 + 触及 execution-progress 接管路径，需 L2）。
- **R9（prompt 层「不得对 bridge 行为作未经核实的因果断言」）仅登记，不实施**：属模型可见
  上下文变更（L2），且 owner 未放行。
- **其 §6 的 `self.md` 写操作**（「一个事项最多一条占位」）是 owner 放行的对端侧改动，我方
  未参与、未验证其生效范围；其自述的生效边界（只在 session bootstrap 注入、热 session 需等
  `session_idle_retention=30m` 回收）与 `bridge/prompts.go` / `bridge/memory.go` 的既有语义一致，
  我方**不据此声称已生效**。
- **L4（135s 无解释）**：同意「不猜原因」。定点测量属 L3（真实轮次），需 owner 放行；它同时是
  R3 `takeover_window` 取值的唯一数据来源，因此**建议与 R5′ 验证同批放行**，一次测两件事。

### 8.6 执行记录（2026-09-17 19:47–19:54，owner 授权 R0-A：a=② b=① c=现在 d=重指，L7 同批）

**产物**：按子项 a=② 联网重建**同形**产物（gitee 在 18:10 不可达、19:47 已恢复）：
`make build` ⇒ `./cc-stand` 47,049,552 B，`-tags ccstand_bundled_dws`，内嵌 DWS **v1.0.58**
（linux_amd64 + darwin_arm64），版本戳 `v2.6.2 / 342b4b3be / 2026-09-17T11:49:28Z`。
字节级自检：`external_events` **0**、`/api/external/events` **0**（旧 binary 分别为 15 / 1），
`来源：钉钉会话内命令` 2（R5′ 命令路径保留），`skip_pre_round_if_owner_replied` 4（双开关在）。

**执行**（每步都可单独停，实际未触发任何停止）：

| 时刻 | 步骤 | 结果 |
|---|---|---|
| 19:48 | 前置复核 | 在飞轮次（queued/processing）= **0**；config 已备份 `config.yaml.bak.r0a-20260917-194818`；旧进程 pid 36731 在位 |
| 19:49:14 | `kill 36731`（TERM） | 2 秒内退出，8420 端口释放。**没有用 `make stop`**（它只 `launchctl bootout`，对裸进程无效），也**没有 `pkill -f`**（会误杀 8 月遗留的测试 server pid 78962） |
| 19:49:35 | `make start`（子项 b=①） | 21 秒完成：装到 `~/.cc-stand/bin/cc-stand` + `~/.cc-stand/web-dist`，launchd `com.cc-stand.server` 安装并启动，pid **9036**，日志 `~/Library/Logs/cc-stand.log`。**生产 binary 不再位于 `/tmp`** |
| 19:50 | 子项 d：重指 CLI | `~/.local/bin/cc-stand` 由 `-> /tmp/cc-stand-integration/cc-stand` 改为 `-> ~/.cc-stand/bin/cc-stand`；PATH 上的 `cc-stand status` 现在报 v2.6.2 |
| 19:51 | 删 `external:` 块 | 走 **ETag 感知**路径（GET `/api/config` 取 ETag → PUT 带 `If-Match`，HTTP 200），**没有盲写文件**；落盘后 `grep -c "^external:"` = 0，33 个订阅与 **18 个 `skip_if_owner_replied: false`** 均未受影响 |

**验收（§8.3 第 6 步的七条，逐条实测）**：

1. 新 binary seam 符号 = **0**（同一条字节级命令对旧 binary 给出 15 / 1，自证 pattern 有效）；
2. `GET /api/external/events?peer=…` → **404**，且 `Content-Type: application/json`、body
   `{"error":"not found"}` —— **不是 SPA HTML**（这条判据正是 §7.1 那个坑的护栏，它这次真的用上了）；
3. `cc-stand config show` 不再投影 `external:`（0 命中）；
4. `cc-stand status` 的 build 行从 `unknown` 变成 **`ok (cli v2.6.2 (342b4b3be) / server v2.6.2 (342b4b3be))`**
   ⇒ 今后构建漂移**可检测**（此前两侧都无戳时只能 unknown，见 §1.4-2）；
5. `/healthz` → 200；`cc-stand doctor` 全绿（build ok、agents 5/5 ok、`bundled_dws: v1.0.58 (skip)`、
   server ok、daemon running pid 9036、`dws_api: ok — identity: dws`、schedule 0 error、33 订阅）；
6. seam 三表**仍在**（`external_events` / `external_reply_facts` / `external_reply_idempotency`，未删表，
   审计线索保留）；
7. `cc-stand inbox list` 正常，`failed` 仍是 **6**（与滚动前相同，无新增失败轮次）。

**暴露面已实际关闭（不只是代码不在）**：`external_events` 冻结在 **485 行 / seq 216–700 /
最后一条 19:46:33**，kill 之后 7.5 分钟零新增（此前每几分钟就有一条）⇒ 无鉴权镜像私聊正文的
写入路径已停。归档件 `~/.cc-stand/external-seam-archive-20260916.json` 保留（计数与时间范围，无正文）。

**L7 同批处置的结果——⚠️ 本节初版的「滚动本身就修好了它」已被证伪，以下为修正后的事实**：
初版结论基于启动后 **4 分钟、9 行**的日志（两个降级模式都 0 命中）。但
`~/Library/Logs/cc-stand.log` 是 **launchd 追写**的，跳重启累加，所以计数必须**按启动分段**
重算（分界 = 每次启动的 `state loaded from SQLite` 行）。分段后的实情：

| 运行区间 | 行数 | WARN | `profile discovery failed … no stable active primary` | `unread conversation scan failed` |
|---|---|---|---|---|
| 19:49–22:25（新构建第一次运行） | 1–36 | **14** | **7**（`using_last_known=true`） | **6**（同一订阅，failures 1→10） |
| 22:25 起（滚到 `636c8f008` 后） | 37–42 | 0（仅 ~1 分钟） | 0 | 0 |

⇒ **L7 并未因滚动而消失**，它在新构建上运行 ~2.5 小时后重新出现（启动时
`detected primary … success=true`，之后退化为 `using_last_known=true`）。初版结论的错误形状是：
**用一个启动窗口的事实，下了一个关于长期运行的结论**——与本 CR 反复在收的那一族同类。

**L6 与 L7 很可能同根（假设，未证）**：L6 的 WARN 里 `profile=""`，而失败订阅
`sub_0eb8…7370`（“Agent 通知”，群）在配置里 **`profile='dingd8e1123006514592'` 已绑定**，
且 33 个订阅里 `source.profile` 为空的有 **0** 个、`cc-stand doctor` 也不报任何 profile 问题。
错误文本是 `conversation scan did not observe required boundary message: subscription … message ""`
（boundary message 为空）。两类 WARN 在时间上交错（22:04–22:14）⇒ 候选根因是
**profile 发现降级（L7）把空 profile 喂给了会话扫描（L6）**。验证路径：在降级时刻对比
`dws profile list` 的返回与扫描入参。⇒ 建议 **L6/L7 合为一张单**，而不是分开。

§10.3 的因果链因此**仍然有效且仍在生效**：身份降级时 `isSelfMessage` 吞掉 error 只取 bool
⇒ `msg.IsSelf` 恒 false ⇒ owner-reply guard 不参与判定、`bindOutboundMessage` 也绑不上。
这把「把 `isSelfMessage` / `markSelfMessage` 改成保留 `identityErr` 并大声失败（照
`enqueueMessage` 已有的写法）」从「登记待做」抬为**应优先做**：它是 L7 降级时唯一的可见性。

**回显修复的端到端验证（滚到 `636c8f008` 后实跑）：未通过**。已把证据与两个补完方向
写进 `docs/bug-outbound-echo-reprocess.md` 的「ID 级回显证据」节，并同步修正了 CHANGELOG：
简言之，`RemoteMessageID` 不是发送后同步绑的（`SendReceipt` 里没有消息 id，靠投递对账/
重启恢复才绑），所以回显到达的那个窗口里 ID 腿无输入，而内容腿又被平台改写打穿。

**L6（更正）**：初版写「新日志里 = 0，但运行时长只有约 5 分钟」——按启动分段重算后，
19:49–22:25 那次运行里有 **6 条**（同一订阅，failures 1→10），所以 L6 **也没被滚动修好**。
旧构建 13 天累计 332 行、新构建 2.5 小时 6 条，量级下降但不能当成已修；且它与 L7 很可能同根
（见上）⇒ **L6/L7 合为一张单**。SecondBrain 无 `task:write` 权限（已实测：`Missing scope:
task:write`），所以平台工单建不了，本段与上方分段表即为开单内容，可直接搬进 Aone。

**回滚**：旧 binary 与旧日志保留原位（`/tmp/cc-stand-integration/cc-stand`、`server.log`），
config 备份在 `~/.cc-stand/config.yaml.bak.r0a-20260917-194818`；回滚 = 停 launchd 服务 +
起旧 binary + 还原 config + 把 symlink 指回去。

**未做（按 owner 决定的顺序）**：R5′ 的「owner 手打」变体（我只能经 DWS 发送，客户端手打需本人）；
18 个订阅豁免的撤除（需在滚动后的运行时上逐个验证，且与 R1 的 L2 证据同批更稳妥）。

### 8.7 回显闸门补完（A+B）的生产端到端复验（2026-09-17 23:30–23:36）

补完实现见 `dfc3c3cd5`（A：每轮询对账里加 3 分钟窗口的**及时回执绑定** pass；B：`enqueueMessage`
里 **AI 标识的 self 消息不触发轮次**，仍入库进上下文，`trigger_scope: me` 保留旧行为）。
滚动到 `dfc3c3cd5` 后按同一形状复跑探针（owner 已放行的自聊通道）：

| 观测点 | 修复前（`636c8f008`，22:28–22:32） | 修复后（`dfc3c3cd5`，23:30–23:36） |
|---|---|---|
| 命令轮次 | 22:29:44 建立（+59s） | 23:31:23 建立（+28s） |
| 回复发出 | 22:30:07（plan 正文 123 字、含 `1)`） | 23:31:37 |
| attempt 的 `remote_message_id` | **None**（本次运行无任何回执绑定日志） | **已绑定**（`msgqGE2z+…`）。⚠️ 承重的**不是这一格**：绑定值有三个可能的写入点（摄取侧内容腿 `bindOutboundMessage`、回执腿 `bindDeliveryFromReceipt`、历史回捞腿 `rebindFromStoredHistory`），前两个分别被「正文被改写 ⇒ 内容哈希不可能全等」与「`age > 15min` 的迟到确认门」排除，而观测封顶在 +301s ⇒ 只剩 A 的 ≤3min 及时 pass。真正承重的是右边那条日志：`outbound delivery confirmed from platform receipt` 全仓（含测试）只有一个打印点，它的两个调用点里迟到确认那支被同一道 15 分钟门挡住，所以这条日志**单独**就能证明 A 跑到了。要让这格自证，应把该日志自带的 `item` / `action` / `open_message_id` 三个字段一并贴出（本表只贴了 id 前缀），否则读者得自己走完上面两步才能确认日志与表格说的是同一个 attempt。同理，「本次运行无任何回执绑定日志」在修复前那一栏**不区分任何假设**：唯一的打印点在 confirmed 分支，而 `receiptInconclusive` 的四个返回口全部静默、`RemoteTaskID == ""` 或 `age <= 15min` 时整段被跳过 ⇒ 那一刻日志必然为空 |
| 回显消息是否入库 | 是（`is_self=true`、`messageAiSendFlag=DWS`、142 字、`1.` 开头 = 平台改写后的正文） | **否**（23:30 之后该订阅只入库了命令消息本身 1 条） |
| 回显轮次 | **22:32:10 建立**（+123s），靠模型判断「自聊回显消息…按参与门槛 ignore」才停 | **未出现**：轮次数停在 24（基线 23 + 命令轮），观测到回复发出后 **+301s** |
| B 规则命中次数 | — | **0**。⚠️ 这个 0 有**两种不同含意**，必须点明当次跑在哪一档：B 的唯一真达面是 `trigger_scope: all`（`none` 在规则前早返回、`others` 在 `shouldTrigger = !isSelf` 就挡住 self、`me` 被规则自己排除），而本机 33 个订阅条目里显式 `all` 只有 2 个（其余 31 个未设 = 默认 `others`）。本次探针跑在自聊（`all` 档）⇒ 这一格的 0 是**真·时序抢先**（A 先拦掉了）；若换到默认档的订阅上，0 则是**结构性不可能**，不能读成「B 也只是没赶上」 |

⇒ 两层是**纵深**关系而不是二选一：A 让 ID 级证据在回显到达前就位，回显在摄取层就被判为自家
出站、既不入库也不建轮次；B 是 A 来不及时（回执不可判定、或超出 3 分钟窗口）的后援，把
「不建轮次」从模型判断变成确定性代码。本次运行 6 分钟内 WARN = 0。

⚠️ 但「纵深」的覆盖面要按代码收窄两处（2026-09-18 复核）：① A 有一个**同轮次顺序前提**——
对账在 poll cycle 的采集/摄取循环**之后**才跑，所以只有「回执至少在回显被拉回之前一个 cycle 已可查」
时 A 才抢得到；同 cycle 到达时当轮 ID 腿仍是空的，兜底只剩 B。② B 的真达面只有 `all` 档（见上表），
所以在以默认 `others` 为主的部署上，这个后援覆盖的是少数订阅。两条都已写进
`docs/bug-outbound-echo-reprocess.md` 与对应源码注释。

对照 §8.6 的 L6/L7：本次运行（23:29 起）尚未出现 profile 降级与 unread scan 失败，但 19:49–22:25
那次运行在 ~2.5 小时后出现了 7 + 6 条，所以**观察窗口不足以下结论**，L6/L7 合并单继续开着。
