<!-- ============================================================
  hermes-team-metrics → cc-stand：**协同链路现场审计**（第三份投递）
  以一次**成功**样本反推链路残留缺陷，并**撤回来文 §2.4 的一处错误论断**

  来源仓库：/Users/ukyo/workspace/songyang.psy/hermes-team-metrics（Hub 侧）
  前序：来文 `…-peer-instance-coordination.md`（`99112c280` / 修订 `2d364eb19`）
        回执 `…-peer-instance-coordination-response.md`（含 §9 对追加件 v1 的复核）
        追加件 v2 `…-peer-instance-coordination-followup.md`（`9486fb9f8`）
  代码基线：HEAD `9486fb9f8`（含 `8560b1ecd` R1、`92fdfe4af` 勘误+R7）
  运行时基线（PI0）：**CLI 与 daemon 是同一个 binary**——`~/.local/bin/cc-stand` 是
        `/tmp/cc-stand-integration/cc-stand` 的 symlink，**构建于 2026-09-04 20:04**，
        含 seam 符号 12 处；daemon pid 36731（11:52:23 启动，127.0.0.1:8420）。
        **所有运行时结论只对该 binary 成立，不能用 HEAD 代码推断（本文 §2 就是我违反这条的代价）。**
  核查时间：2026-09-16 20:05–20:25 CST
  手段纪律：全程只读（`sqlite3 file:…?mode=ro` / `git show` / `git log -S` / loopback GET /
        `dws chat message list-all` 只读时间窗 / server.log tail）。
        **唯一写操作**：`~/.cc-stand/self.md` 增一条回复纪律（owner 显式放行，已按仓库惯例
        先备份 `self.md.bak.l2-placeholder-20260916-202143`），见 §4.3。
  脱敏声明：不含私聊正文原句、成员姓名、工号、订阅 id 明文、数字员工 userId 明文与内部鉴权
        header 名。消息一律以**长度 + 时间偏移 + 类型**指代。
============================================================ -->

# 协同链路现场审计 —— 一次成功样本的分解、一处撤回、九个残留缺陷

## 0. 结论一览

2026-09-16 19:50:45，owner 本人在自己的单聊里问了一次个人上报数据，**19:56:36 拿到了正确答案**。
这是当天第一次「云端 ⇄ 本机」协同**成功**的完整样本。逐段分解后得到三件事：

| # | 结论 | 性质 |
|---|---|---|
| **C1** | 成功的原因是**三层适配在 10:50–11:51 之间陆续补上**，不是链路本身被修好了；而且这次仍是**降级成功**（ROUND 被 `superseded`，答案从 EXEC 兄弟条出去） | 现场事实 |
| **C2** | **撤回来文 §2.4**：「18 订阅豁免 + 36 处散文 + `self.md` 新节在当前 binary 上全部无效」是**错的**。生产 binary 早于开关拆分，`skip_if_owner_replied: false` **同时关掉两道闸** ⇒ 适配**有效**，而 19:53 那轮就是活证据 | **撤回**（我方错误，见 §2） |
| **C3** | 链路仍有 **9 个缺陷**，其中 **3 个是这次成功样本才暴露的**：模型编造因果并已持久化（L1）、双占位（L2）、P8 双 item 的两种结果只取决于审批时序（L3） | 新增 |

**优先级建议（§9）**：L1 回传 → L2 已落规则 → **R0-A** → L4 定点测量 → L9 配置补齐 → L6/L7 独立开单 → R2 → R5′ 验证 → R3/R4 → R6 → R5。

---

## 1. 成功样本的完整分解（19:50:45 → 19:56:36，全程只读取证）

```bash
# 只读复现：两个 item 的 events / attempts / messages
sqlite3 "file:$HOME/.cc-stand/state.db?mode=ro" \
  "select id, json_extract(data,'$.status'), json_extract(data,'$.created_at'), json_extract(data,'$.sent_at')
   from inbox where json_extract(data,'$.created_at') like '2026-09-16T19:5%';"
# 只读复现：渠道侧真实时序（含 AI 标识）
dws chat message list-all --start <t0> --end <t1> --limit 40 --format json --profile <profile>
```

| T | 时刻 | 事件 | 判读 |
|---|---|---|---|
| +0s | 19:50:45 | owner 提问（**人类**，无 AI 标识，18 字） | 入站摄取正常 |
| **+3s** | 19:50:48 | **云端实例发出 12 字占位**（AI 标识 = DWS） | ✅ **云端侧新指令已生效**：长度 ≤20 字、无数字、无结论、无机制字眼，与云端指令第十三节的标准话术逐字一致。对比同日 10:46–10:48 云端**硬答 4 条全错**，这是当天最大的正向变化 |
| **+135s** | 19:53:00 | 本机 **ROUND item 建立** | ✅ **未被 pre-round 闸杀**（该订阅 `skip_if_owner_replied=false`）；⚠️ 但 135s 无法由 `listen_interval=30s` + `message_process_delay=0s` 解释 → **L4** |
| +244s | 19:54:49 | 本机发出 **15 字进度占位**（plan 正文 15 字，外发 35 字含免责声明） | ⚠️ **第二条占位** → **L2** |
| +275s | 19:55:20 | **EXEC item 建立**；execution 返回 whoami：`member_id` 解析成功，覆盖 4 个 machine_id，数据根只读且已脱敏 | ✅ **多机一人身份解析正确**，符合 AGENTS.md §1.3 身份字段铁律 |
| +338s | 19:56:03 | **ROUND → `superseded`** | ⚠️ 降级路径 → **L3**；且模型对原因的叙述是**假的** → **L1** |
| **+351s** | 19:56:36 | **答案发出**（121 字，从 **EXEC 兄弟条**，`attempt.status=sent`，有 `remote_message_id`） | ✅ 数据准确、口径标注了 UTC 接收日、无机制字眼 |

**对方视角收到 3 条消息**：云端占位（+3s）、本机占位（+244s）、答案（+351s）。

### 1.1 三层适配各自挡住了什么（都有持久化判据，不靠推断）

| 层 | 失败时的原始证据 | 补上的时间窗 | 现在的正例 |
|---|---|---|---|
| **① 确定性闸**（pre-round owner-reply） | 10:47:27 / 10:48:07 / 10:49:31 / 10:49:32 / 10:50:54 五条成员入站轮次全部 `ignored`，`decision.reasoning` 逐字为 `pre-round: 本人已回复，跳过 agent session` ⇒ **说明当时这些订阅的开关还是默认 true** | **10:50–11:26 之间**（11:26 的 `config.yaml.bak.dualinst-*` 快照已含 4 位成员 `skip=false` + 13 处散文）⇒ 是**对事故的响应**，不是事前设计 | 19:53:00 ROUND 正常建立 |
| **② 模型判断** | owner 本人 09:41:37 / 09:58:33 两次被**模型自己**判 `ignore`，`decision.reasoning` 分别为「订阅者已亲自回复（**互动卡片**），无新追问」与「订阅者已亲自回复（owner_reply），对方无新追问，按参与门槛 ignore」⇒ 模型把云端卡片当成了本人回复 | **11:41 / 11:51**（`self.md` 新增「云端占位补答」节；`self.md.bak.move-*` 为证） | 19:53 那次模型未再作此判断 |
| **③ 云端侧** | 10:46:01–10:48:35 云端硬答 4 条，结论全错，其中 1 条泄露数字员工 userId 明文、2 条暴露内部平台名与容器运行细节 | owner 当日下发新指令后 | 19:50:48 标准占位，逐字合规 |

**关键推论**：层①与层②是**两个独立的失败面**，必须分别修。来文 §4/§5-R1 只处理层①的**归属判定**；
层②是模型语义判断，只能靠 `self.md` / 订阅规则约束（或等 R3 的 `peer_instances` 把散文收敛成一处声明）。
**R1 落地不会自动修好层②**，反之亦然。

---

## 2. 【撤回】来文 §2.4 的论断是错的 —— 我方违反了来文自己写的 PI0/F8

### 2.1 原论断

来文 §2.4（修订版，入库 `2d364eb19`）断言：

> 在生产 binary 上，pre-round 闸是无条件、不可关的……18 个订阅的 `skip_if_owner_replied: false`
> 只关掉了**发送时**闸，**对 pre-round 闸无效**；36 处散文与 `self.md` 新节**根本不会被读到**。

并据此把 R0 抬成「§11 所有本地适配从『装饰』变成『生效』的硬前置」。

### 2.2 证伪链（全部只读可复现）

```bash
# ① 开关拆分是什么时候发生的
git log --oneline -S "SkipPreRoundIfOwnerReplied" -- dingconfig/config.go
#   → 唯一命中 c869a27e6（2026-09-15 19:12）
# ② 拆分之前，pre-round 闸读的是哪个开关
git show c869a27e6 -- bridge/engine.go | grep -E "^[-+].*ShouldSkip(PreRound)?OwnerReplied"
#   → -  if !sub.ShouldSkipOwnerReplied() {
#   → +  if !sub.ShouldSkipPreRoundOwnerReplied() {
git show c869a27e6^:bridge/engine.go | grep -n "func (e \*Engine) skipRoundIfOwnerReplied" -A 4
#   → 10385:  if !sub.ShouldSkipOwnerReplied() { return false }
# ③ 生产 binary 的构建日
ls -la /tmp/cc-stand-integration/cc-stand      # → 2026-09-04 20:04
```

⇒ **生产 binary 早于开关拆分 11 天**，它的 `skipRoundIfOwnerReplied` 读的就是
`ShouldSkipOwnerReplied()` 这**同一个**开关 ⇒ `skip_if_owner_replied: false`
在生产上**同时关掉两道闸**。适配**有效**。

### 2.3 我犯的推理错误（建议作为 F8 的第二个实例登记）

`strings <binary> | grep -c skip_pre_round` = **0**，我把它单向解读为「闸存在但不可配」。
**符号缺失有两个相反解释：尚未引入 / 已被移除**，必须用 `git log -S` 定位时间点再与构建日比对才能定方向。
我跳过了这一步 —— 而这正是来文 **PI0/F8** 明写禁止的推理方式（「不能用 HEAD 代码推断本机行为」）。
**我违反了自己写进投递文档的不变量。**

第二个错误：断言「适配无效」前**没有去找正例**，而正例当时就在同一个库里（19:53 那轮未被杀、19:56 答案发出）。

### 2.4 撤回后，哪些结论需要跟着改

| 原结论 | 撤回后 |
|---|---|
| §2.4「36 处散文 + `self.md` 新节根本不会被读到」 | **错**。层② 确实读到了并生效（§1.1 正例） |
| §2.4「18 订阅豁免只关掉发送时闸」 | **错**。生产 binary 上两道闸一起关 |
| §1 R0 行「R0 是 §11 全部本地适配生效的硬前置」 | **降级**：R0 仍是 P0，但理由是 **seam 无鉴权暴露面 + 裁决一致性**（来文 §3.3），**不是**「适配无效」 |
| §11 第 2/3/3b 条的「⚠️ 当前 binary 上无效」标注 | **删除**，改为「有效；但升级到 HEAD 后需复测（§8）」 |
| §2.4 的「升级后可能零配置自动生效」 | **保留且更强**：`ShouldSkipPreRoundOwnerReplied()` 在字段 nil 时**继承** `ShouldSkipOwnerReplied()`（`dingconfig/config.go:786-791`），18 订阅已是 false ⇒ 升级后两道闸仍都关 |

**方法论教训（与回执 §7.1 同源，可合并成一条）**：*状态码、时间戳、计数、符号缺失都是「某个特定问题的答案」；
拿它回答另一个问题就是误判。* 回执 §7.1 是「把 SPA 兜底的 200 当成端点已挂载」，本文 §2.3 是
「把符号缺失当成不可配」—— **同一类错误的两个实例**。

---

## 3. L1 —— 模型编造因果，且已持久化进 item events（本次最严重的新发现）

ROUND item 的 proxy 结果事件里逐字写着（转述，非原文全引）：

> 本轮已被取代 —— **`owner_reply` 卡片导致 bridge 在我进行最终回复前提前关闭了该轮次**。
> 我的后续消息（进度占位）已发出，但最终的数据回复未被接受。

**这个因果是假的。** 实测：

```bash
rg -n "StatusSuperseded" --type go -g '!*_test.go'
#   → bridge/execution_progress.go:213 / :377 / :394
#     bridge/turn_helpers.go:35   bridge/engine.go:770
sed -n '386,400p' bridge/execution_progress.go
#   func supersedeExecutionProgressRounds(related map[string]*InboxItem, keepKind ExecutionProgressKind) {
#       … if round.Status == StatusQueued || StatusProcessing || StatusDraft { round.Status = StatusSuperseded } }
```

- 真实原因：**execution-progress 轮次接管**（P8 双 item 机制的一部分），与 owner-reply 无关。
- 而且该订阅 `skip_if_owner_replied = false`，owner-reply 两道闸**本来就是关的**，不可能触发。
- item 的 `decision` 字段为 **null**、`error` 为空 ⇒ **库里没有任何支持「owner_reply」这个说法的证据**。

**为什么这条比「一次错误回复」严重**：

1. 它**已持久化**在 `inbox.events` 里，看起来像权威诊断；后续任何 operator 或 agent 读这条记录都会被带偏。
2. 它把一个**产品机制问题**（P8 双 item / execution-progress 接管）伪装成一个**已被 R1 修掉的问题**（owner-reply 误判）⇒ 会导致 R2 的优先级被错误地降低。
3. 它违反云端指令铁律 #2（证据契约）与反模式 #2（凭推测回答技术问题）—— 而**同一套铁律在本机侧的 prompt 里没有等价条款**。

**要求（L1）**：
- **R8（新）**：`superseded` 必须带**机器可读的原因**（`superseded_by` + `reason` 枚举），不得留空让模型自行叙述。落点 `bridge/execution_progress.go` `supersedeExecutionProgressRounds` / `clearWaitingExecutionProgressForSession`、`bridge/types.go` `InboxItem`。这与回执已登记的 **P13**（daemon 重启把轮次落 `failed` 且 `decision=null`、`events=[]`，零诊断信息）是**同一类缺陷**，建议合并成一个 Story：「**终态转移必须携带机器可读原因**」。
- **R9（新，prompt 层）**：在本机侧规则里加一条与云端铁律 #2 等价的约束：**不得对 bridge/系统行为的原因作未经核实的断言**；不确定时写「原因未知，需查 `<字段>`」而不是编一个 plausible 的因果。落点 = `self.md` 或 `global_reply_rules`（owner 裁决层级）。⚠️ 本轮**未落**，因为 owner 只放行了 L2 那一条（§4.3）；此处仅登记为待裁。

---

## 4. L2 —— 双占位（已落规则）

### 4.1 事实

同一个事项，对方在 4 分钟内收到**两条占位**：云端 +3s 发 12 字占位，本机 +244s 又发 15 字进度占位，
最后 +351s 才是答案 ⇒ **3 条消息里 2 条是占位**。

### 4.2 缺口

`self.md`「云端占位补答」节原有 4 条纪律（占位不算已答复 / 只补本机域 / 补答纪律 / 不出站猜测），
**没有任何一条阻止本机在云端已发占位后再发自己的占位**。云端指令第十三节约束了云端「同一事项最多一条占位」，
但**本机侧没有对等条款** ⇒ 两端各自合规，合起来仍然吵。

### 4.3 已落地的修改（owner 显式放行；`~/.cc-stand/self.md`，唯一写操作）

已按仓库惯例先备份 `self.md.bak.l2-placeholder-20260916-202143`，然后在「云端占位补答」节
第 1 条之后插入 1 条（+605 B，7 个章节结构不变）：

> - **一个事项最多一条占位**：占位只是让对方知道"正在核"，不是进度汇报。若本次提问之后
>   **该会话里已经存在任何一条以本人身份发出的占位或进度消息**（不论出自云端还是本机），
>   **不再发第二条**，直接取真值后一次性给出最终答案。判据是**会话里已有的自发消息**，
>   不是"我这一轮有没有发过"；拿不准就不发占位，直接给答案。（附本次实测反面例的时间线）

设计取舍：判据写成「**会话里已有的自发消息**」而不是「云端发过占位」——后者要求模型区分
消息来自哪个实例（做不到，见来文 §4），前者只需读会话历史，是**模型可稳定执行的判据**。

### 4.4 ⚠️ 生效范围（必须说清，否则会误判「规则没用」）

`self.md` 只在 **session bootstrap** 时注入（`bridge/prompts.go:508-511` `writeFile("global self.md", …)`），
且 `bridge/memory.go:1729` 明写「**session 建立后直接使用已注入的上下文，不要每轮例行重读**」。
⇒ 本条规则**只对新建/重建的 session 生效**；热 session 要等 `session_idle_retention = 30m` 回收后重建
（server.log 可见 `reaped idle agent session; next message resumes it`）。
`runtime.session_rotate` 是**按字节阈值**（4 MB）轮换，不因 `self.md` 变化而触发。
**要立即生效只能重启 daemon 或显式轮换 session（属生产写操作，未获放行，本轮未做）。**

验收方式（下一次真实提问后只读核对）：渠道里该事项**只出现一条占位**（云端的），本机直接给答案。

---

## 5. L3 —— P8 双 item：同一机制的两种结果只取决于审批时序

| 场景 | ROUND | EXEC | 对方收到 |
|---|---|---|---|
| 19:53（本次，`auto` 档） | `superseded` @19:56:03 | `sent` @19:56:36 | **1 条答案** ✅ |
| 11:07/11:09（成员，`approval` 档） | `draft` → 批量审批 → `sent` @11:27:38 | `draft` → 批量审批 → `sent` @11:27:32 | **2 条几乎相同的答案** ❌ |

⇒ **差别不在机制，在于 `auto` 档下 EXEC 接管发生在 ROUND 提交 plan 之前，而 `approval` 档下两份 plan
同时挂在审批面上等人一起批。** 这不是"偶发"，是 `approval` 档的**稳定行为** —— 而 `approval`
恰恰是多数已适配订阅的档位（实测：18 个已适配订阅中 **12 个是 `approval`、6 个是 `auto`**，
4 位成员订阅全在 `approval` 一侧）。

**这把 R2 的优先级抬高了**：来文把 R2 定为「独立必修」，本次证据表明它在**最常用档位下必然触发**，
只要有人用「批量审批」这个最自然的运维动作。建议 R2 排到 R3/R4 之前（§9）。

补充：`auto` 档下 ROUND 的 15 字进度占位仍然发出去了（19:54:49）⇒ **`auto` 档不能靠 supersede 消掉中间态外发**，
L2 的规则（§4.3）是必要的，不能只靠 R2。

---

## 6. L4 —— 补答延迟 5 分 51 秒，其中 135 秒无解释

| 段 | 耗时 | 能否解释 |
|---|---|---|
| trigger → ROUND 建立 | **135s** | ❌ `listen_interval=30s` + `message_process_delay=0s` ⇒ 期望 ≤ ~30s |
| ROUND 建立 → 本机进度占位发出 | 109s | 部分（proxy 冷启动 + 决策） |
| 进度占位 → EXEC 建立 | 31s | ✅ `execute --detach` 委派开销 |
| EXEC 建立 → 答案发出 | 76s | ✅ execution 取数 + 生成 |

**135s 的候选原因（未证实，不要当结论）**：
- proxy session 冷启动 —— `session_idle_retention=30m`，server.log 里同一订阅出现 **6 次**
  `reaped idle agent session; next message resumes it … idle_for=30m…`；
- `max_concurrent_sessions=4` 排队；
- unread/conversation scan 的长期失败重试拖慢整轮（**L6**：两个订阅的 failure 计数已到 **70 / 40+**）。

**要求（L4）**：做一次定点测量而不是猜 —— 同一订阅、session 热/冷两种状态各发一条测试消息，
比较 `trigger.create_time` → `item.created_at` 的差值。**属 L3（真实轮次），需 owner 放行。**
在测出来之前，不要把任何单一原因写进文档。

---

## 7. L5–L9 其余残留

| # | 事实（只读实测） | 归属 |
|---|---|---|
| **L5** | **退役 seam 正在记录本次真实外发**：`reply_delivered` 从 10 → **11**（19:56:47，正是本次给 owner 的答案）；`external_events` 现 **361 行 / seq 146–506 / 最新 20:05:35**，仍在写 | **R0 未处置**（owner 已选 R0-A，对端 §8 规程已备）。本次新增证据说明：**它不只是历史遗留，它在持续镜像当前出站正文** |
| **L6** | 两个订阅的 `unread conversation scan failed … did not observe required boundary message` **持续 17:18→20:05**，failure 计数 **70** 与 **40+** | 独立健康缺陷；每轮扫描都在为它付代价，且可能是 L4 的贡献项 |
| **L7** | `dws profile discovery failed using_last_known=true error="DWS profile list has no stable active primary"` **连续 7 次** | profile 发现问题域（`docs/profile-repair-engine-design.md`）；靠 last-known 兜底意味着**身份判定在降级运行** |
| **L8** | 两个 item 的 `delivered_msg_count` 都是 **2**，而各自只有 **1 个 attempt**、渠道侧只有 **1 条**对应消息 | R7 口径修正**已落代码但生产 binary 未升级** ⇒ 现场仍在误导。随 R0-A 消失 |
| **L9** | **4 个真人单聊**既无 `skip_if_owner_replied=false` 也无云端协同散文（另有 4 个 bot 单聊同样未适配，但风险不同） | 他们若问个人上报会**完整复现 10:47 的失败**（层① + 层②双失效），且**无人会发现**。配置写操作，需 owner 放行 |

---

## 8. 升级到 HEAD 的安全性论证（R0-A 的前置结论）

**担心**：HEAD 把 pre-round 闸拆成独立开关（`c869a27e6`），而 18 个订阅只设了 `skip_if_owner_replied: false`、
**没有任何订阅设 `skip_pre_round_if_owner_replied`**（实测 0/18）⇒ 升级后 pre-round 闸会不会重新打开、
把 10:47 的失败带回来？

**结论：不会。** `dingconfig/config.go:786-791`：

```go
func (s *SubscriptionConfig) ShouldSkipPreRoundOwnerReplied() bool {
    if s.SkipPreRoundIfOwnerReplied == nil {
        return s.ShouldSkipOwnerReplied()      // ← nil 时继承发送时闸
    }
    return *s.SkipPreRoundIfOwnerReplied
}
```

18 个订阅的 `SkipPreRoundIfOwnerReplied` 为 nil ⇒ 继承 `false` ⇒ **两道闸都保持关闭**。

**但这必须实测确认，不能只靠读代码**（本文 §2 就是只读代码推断生产行为的代价）。验收判据：

1. 升级后向一个已适配的**测试**订阅发一条入站消息，确认新轮次的 `decision.reasoning`
   **不含** `pre-round: 本人已回复`；
2. `cc-stand subs show <id>` 能读出两个开关的有效值（确认三态 flag 解析正确）；
3. 升级后**重跑** §3.1(a) 的 seam 符号检查，期望 `strings <new-binary> | grep -c external_events` = **0**，
   且 `/api/external/events` 返回 **404**（来文 §3.4 的 R0-A 验收）。

⚠️ 执行注意（回执 §1.4-1）：生产 daemon **不受 launchd 托管**（PPID=1、无 plist），
R0-A **不能写成 `make restart`**；且 CLI 是 daemon 的 symlink ⇒ 换 binary 会**同时**换掉 CLI，
任何依赖旧 CLI 行为的脚本需一并复核。

---

## 9. 建议排序

| 序 | 动作 | 理由 |
|---|---|---|
| 1 | **回传 L1**（§3）+ 建议把 R8 与回执已登记的 **P13** 合并为「终态转移必须携带机器可读原因」 | 错误归因已进库，R1/R2 的设计讨论会引用它；越晚越难拔 |
| 2 | **L2 已落规则**（§4.3）→ 下一次真实提问后按 §4.4 验收 | 纯 prompt 层、零代码、立即减少 1/3 噪声消息 |
| 3 | **R0-A 执行**（owner 已选，对端 §8 规程已备、前置全绿） | 一次解决 L5 + L8，并让 R1/R7 的代码在生产生效；§8 已给出安全性论证与验收判据 |
| 4 | **L4 定点测量**（L3，需放行） | 135s 无解释；这是「本机永远比云端慢」的量化基础，也是 R3 `takeover_window` 取值的依据 |
| 5 | **L9 补 4 个真人单聊**（配置写操作，需放行） | 已知的、可复现的、无人会发现的失败面 |
| 6 | **L6 / L7 独立开单** | 与协同无关的健康缺陷；L6 可能是 L4 的贡献项 |
| 7 | **R2**（重复外发闸门） | §5 证明它在最常用的 `approval` 档下**必然**触发，不是偶发 |
| 8 | **R5′ L3 连通验证**（追加件 v2 §4） | N2（云端主动派发）目前唯一候选；harness 已就绪 |
| 9 | R3 / R4 → R6 → R5 | 按来文 §1 |

---

## 10. 复核纪律

- 行号会漂移，**以符号名为准**：`skipRoundIfOwnerReplied`、`ShouldSkipPreRoundOwnerReplied`、
  `ShouldSkipOwnerReplied`、`supersedeExecutionProgressRounds`、`clearWaitingExecutionProgressForSession`、
  `globalSelfPathForProxyDir`、`ownerRepliedSinceTriggerLocal`。
- §1 的时间线来自 `inbox.events` / `action_attempts` 与渠道侧时间窗的**交叉对齐**；单看任一侧都会漏
  （来文 §2.3 / R6：渠道侧看不到出站，`events` 里看不到对端占位）。
- §2 的结论依赖 **binary 构建日 vs `git log -S` 引入日**的比对；换 binary 后必须重跑。
- §4.4 的生效范围是**时变的**（取决于各订阅 session 是否已被回收），验收前先看 server.log 的
  `reaped idle agent session`。
- §6 的 135s 候选原因**均未证实**，不得当结论引用。
- 本文不含私聊正文原句、成员姓名、工号、订阅 id 明文、数字员工 userId 明文与内部鉴权 header 名；
  消息以长度 + 时间偏移 + 类型指代。
