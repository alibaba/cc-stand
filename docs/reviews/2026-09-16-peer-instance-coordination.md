<!-- ============================================================
  hermes-team-metrics → cc-stand：**同身份多实例协同**现状勘误 + 要求与验收清单

  来源仓库：/Users/ukyo/workspace/songyang.psy/hermes-team-metrics（Hub 侧，团队度量）
  投递方式：沿用 `docs/peer-handoff-epic.md` §13.8 的跨仓投递先例
           （对端先例：`docs/reviews/2026-09-08-cc-stand-handoff-shape-v3-no-reply-back.md`）
  本文核查基线：**cc-stand HEAD `a3b731c7d`**（分支 `fix/hermes-team-metrics-handover`）
  ⚠️ 写作期间 HEAD 前进到 **`6bd5936cd`**（`test(web): 用派生守卫钉住 inbox 开放状态的
     Go/TS 两侧口径`，15:51），新增 `web/scripts/inbox-status-parity.test.mjs`。
     本文 §5-R4 已把该守卫纳入落点约束；其余结论未受该提交影响（未触碰 owner-reply
     guard / 出站归属 / external seam）。
  运行时基线：本机 daemon = `/tmp/cc-stand-integration/cc-stand`（**构建于 2026-09-04 20:04**），
     2026-09-16 11:52:23 重启过一次（旧 pid 2420 → 新 pid 36731）。
     **该 binary 不是 HEAD 构建，见 §3。**
  核查时间：2026-09-16 11:40–15:50 CST
  性质：**P0 运行时告警 + 勘误 + 可执行核查清单**。
  复核纪律：**不要转述本文的「现状」结论**——请重跑 §3.1 / §4.2 / §11 的检查命令。
           锚点行号会漂移，以符号名为准。
  脱敏声明：本文不含私聊正文、成员姓名、工号、订阅 id 明文、数字员工 userId 明文与
           内部鉴权 header 名；事故与证据均为**归类转述 + 计数**（AGENTS.md 提交前检查清单 #7）。
           原始证据只在受控会话内按本文命令现场只读复现，不落盘、不进 git。
============================================================ -->

# 同身份多实例协同（Peer Instance Coordination）—— P0 告警、现状勘误与需求清单

## 0. 怎么用这份文档

- **§1 一屏汇总**。**§3 是 P0**：本机生产运行时是**已裁决退役的分支构建**，且被裁决「不复活」的回投腿**正在跑并已产生 10 次外发事实**、对外暴露一个**无鉴权的含正文事件流端点**。这条不处置，下面所有协同设计都建在流沙上。
- **§4 是勘误**：`docs/owner-reply-skip-design.md` 的一条前提被实测推翻。不修这条，§5-R1 会被当成新特性排期，且文档仍在推荐一个已被证明有害的默认。
- §5 是要求本体（R1–R7）；§6–§9 是不变量 / 状态归属 / 失败模式 / 取舍；§10 是**已结案、不要做**；§11 是 Hub 侧已落地的临时适配（**应随 R1/R3 撤除**，不是目标态）。
- 状态标记：✅ 已满足 · ⚠️ 部分满足或待裁决 · ❌ 待做 · 🔒 已结案不要做
- 检查命令全部**只读**（grep / sqlite3 ro / loopback GET / dws 只读查询）。任何写操作都显式标注。
- **本能力与既有两个协同能力的边界**（不要混为一谈）：

| 能力 | 形状 | 现状 |
|---|---|---|
| Mission / `allow_cross_subscription_coordination` | 一个实例、**跨会话** | 已有；本机 runtime 默认 `false` |
| Peer Handoff（`docs/peer-handoff-epic.md` v4） | 把长程任务一次性交给**另一个系统**、不回投 | C0/C2/C3/C4 ✅；P2 仍阻塞 |
| **Peer Instance Coordination（本文）** | **同一钉钉身份、同一会话、多个实例**，按真值域分工、互为感知 | **不存在**；只有 §11 的用户层钝器适配 |
| ~~external-consumer-seam~~ | 外部 consumer 拉事件流 + 回投腿 | 🔒 已裁决退役（epic R13），**但生产在跑，见 §3** |

---

## 1. 一屏汇总（核查基线 HEAD `a3b731c7d`，写作期间前进到 `6bd5936cd` / 运行时 = 2026-09-04 构建）

| # | 要求 | 状态 | 量级 | 验证等级 | 证据 / 缺口 |
|---|---|---|---|---|---|
| **R0** | **处置生产运行时与已结案裁决的不一致**：滚动到 ≥ `c869a27e6` 的构建，或显式追认 seam 并补鉴权 | ❌ **P0** | 运维 0.5 人日（滚构建）/ 若追认则另计 | **L3** | §3：`/api/external/events` 活着且**无鉴权**、`external_events` 355 行 / 22 会话 / 319 KB 正文、`reply_delivered` **10 条**、HEAD 无对应代码。**另：R0 还是 §11 全部本地适配生效的硬前置（§2.4：生产 binary 不认 pre-round opt-out 开关，18 订阅豁免 + 36 处散文 + `self.md` 新节均无效）** |
| **R1** | owner-reply guard 支持**出站归属三态**（人类本人 / 本实例 / 对等实例） | ❌ **前提已被推翻，见 §4** | ~0.5 人日 + 回放夹具 | **L2** | `ownerRepliedSinceTriggerLocal`；判据字段已在 `platform.Message.Raw` 里，全仓 0 处读取 |
| **R2** | 同会话跨 item **重复外发闸门** | ❌ | ~1 人日 | **L2**（真实链路 L3） | 2026-09-16 已实测一次真实重复外发（§2.2），与多实例无关，独立必修 |
| **R3** | `peer_instances` 声明式注册 + 真值域路由表 | ❌ | ~1.5 人日 | **L2** | 现在靠 18 订阅 × 2 字段的手写散文承载（§11），改一次口径要改 36 处 |
| **R4** | `awaiting_peer` 轮次态 | ❌ | ~2 人日 | **L2** | 把「参与门槛」的概率判断变成状态机；**新增守卫**：必须同改 `web/src/lib/labels.ts` 并通过 `web/scripts/inbox-status-parity.test.mjs` |
| **R5** | 用 A2A 做**结构化移交**，取代渠道内自然语言占位 | ⚠️ **需 owner 产品裁决**；且 **A2A 当前未挂载** | ~3 人日（含挂载 + 隧道 + 鉴权） | **L3** | 实测 `POST /a2a` 返回 SPA 首页（`text/html`）而非 JSON-RPC ⇒ `a2a: {}` 时无后端可解析，`bridge/server.go` 的挂载条件不成立。AGENTS.md「A2A」节明写**不要在没有明确产品方向时把它扩成通用 gateway** ⇒ 见 §5-R5 |
| **R5′** | **过渡通道（零基建，今天可用）**：云端往账号自聊会话发 `/cc-stand <任务>`，本机起 proactive 轮次承接 | ⚠️ **未验证**（需一次 L3 连通性测试） | 云端侧改一条规则；cc-stand **零改动** | **L3** | `bridge/engine.go:4432-4440`：判据是 `msg.IsSelf`，两实例共用身份 ⇒ 命令被接受；且该分支 **`continue` 不进 `enqueueMessage`**，天然绕过 pre-round 闸（§2.4）。详 §5-R5′ |
| **R6** | 出站消息**只读投影**（或显式 `outbound_hidden`） | ❌ | ~0.5 人日 | **L1** | `/api/subscriptions/{id}/messages` 结构上看不到本实例自己发出的回复（§8 F5），已实测把一个 Agent 拖进 20 分钟假警报取证 |
| **R7** | `delivered_msg_count` 口径修正 | ❌ | ~0.25 人日 | **L1** | 实测某 `sent` item 计数 = 3，而钉钉侧实际 1 条、`action_attempts` 1 条 |

**优先级理由**：R0 是安全与裁决一致性问题，先处置；R1 是杠杆点（0.5 人日换掉 §11 的 18 个订阅豁免 + 让两个实例不再互踩）；R2 已在生产造成真实重复外发；R3/R4 把散文下沉为确定性代码；R5 才真正消灭占位话术，但依赖网络、鉴权与产品裁决，放最后。

---

## 2. 背景：三次真实事故（脱敏归类）

### 2.1 云端实例抢答且全错，本机实例 40 分钟后才补上

2026-09-16 10:45–10:50，四位团队成员在各自单聊里问**自己的个人上报数据**（真值只在 Tech Lead 本机 Hub）。

| 时刻 | 谁 | 做了什么 |
|---|---|---|
| 10:45:59–10:49:32 | 四位成员 | 各自提问「我的数据上报成功了吗」 |
| 10:46:01–10:48:35 | **云端实例** | 秒级抢答 4 条，`messageAiSendFlag = DWS`。**四条结论全部错误**，错误类型归类为：声称未接入该系统 / 声称名下查不到该任务 / 声称该任务从未运行 / 查了另一个系统后报 0。其中一条把**数字员工 userId 明文**写进对外消息，两条暴露内部平台名与容器运行细节 |
| 10:47:27–10:50:54 | 本机 cc-stand | 入站轮次建了，**但 5/5 全部被 pre-round 闸在 agent 启动前判死**：`decision.action = ignore`、`reasoning = "pre-round: 本人已回复，跳过 agent session"`（把云端那张互动卡片当成了「本人已回复」）。详见 §2.4 |
| 11:07–11:54 | 本机 Agent | **只能用 `subs proactive` 人工另起轮次**（绕过入站触发），才把正确答案做出来 |
| 11:27:32–11:27:46 / 13:50:07–13:50:17 | 本机 cc-stand | owner 审批后发出正确答案 |

**后果**：每位成员先收到一个自信的错答案，约 40 分钟后再收到一个自相矛盾的正确答案。云端侧**零学习**——它无法知道自己被补答过，下次同样抢答。

### 2.2 同轮双 item 造成一次真实重复外发

同一批审批里，某成员收到**两条内容几乎相同的回复**，间隔 6 秒、同一 `remote_conversation_id`：

```
11:27:32  remote_message_id = <msg-id-1>   来源 item = …-exec-<hash>   （execution 兄弟条）
11:27:38  remote_message_id = <msg-id-2>   来源 item = …-rdl<…>        （轮次条）
```

两条 item 各携带一份独立 `action_plan`，owner 批量审批时**双双放行**。cc-stand 侧没有「同会话 + 同轮 + 短时间窗」的跨 item 去重 ⇒ **R2** 的直接证据，与多实例无关。

### 2.3 取证被可观测性缺口带偏（R6 的证据）

本机 Agent 为核实 §2.1 的 11:27 三条是否真的送达，先后查了 `/api/inbox`、`/api/subscriptions/{id}/messages`、`~/.cc-stand/messages/*.json`、`cc-stand poll`，全部看不到出站消息，于是怀疑「status=sent 但静默失败」，投入约 20 分钟。**实际三条都已送达**（`action_attempts[].remote_message_id` 与钉钉侧 `openMessageId` 逐一对上）。根因见 §8 F5。

---

### 2.4 【本文初稿曾写错、已更正】适配全部落在闸之后，结构上够不着

本文初稿曾断言「本机正常建轮次、未被 guard 静默跳过」。**实测推翻：**5 条入站轮次全部被 **pre-round 闸**在 agent 启动前丢掉。

```bash
# 只读：看 decision.reasoning
sqlite3 "file:$HOME/.cc-stand/state.db?mode=ro" \
  "select id, json_extract(data,'$.status'), json_extract(data,'$.decision.reasoning') from inbox \
   where json_extract(data,'$.created_at') like '2026-09-16T10:%' order by rowid desc;"
```

关键在于 **两道闸是两个独立开关**，而生产 binary 只有其中一道可配：

| 闸 | 开关 | 引入时间 | 生产 binary（2026-09-04 构建）是否认得 |
|---|---|---|---|
| 发送时闸 | `skip_if_owner_replied` | 早期 | ✅ 认得（`strings` 命中 2 次） |
| **pre-round 闸**（agent 启动前就丢轮次） | `skip_pre_round_if_owner_replied` | 闸本体 `674d11c8c` @ **2026-08-05**；**opt-out 开关 `c869a27e6` @ 2026-09-15 19:12** | ❌ **不认得**（`strings` 命中 **0** 次） |

⇒ **在生产 binary 上，pre-round 闸是无条件、不可关的。** 于是：

1. 18 个订阅的 `skip_if_owner_replied: false` 只关掉了**发送时**闸，**对 pre-round 闸无效**；
2. 36 处「参与门槛的事实前提」散文、以及 `self.md` 新增的「云端占位补答（2026-09-16 接入）」节，**全部不会被读到**——轮次在 agent 启动前就已终结，prompt / self.md / 订阅规则根本没进入执行路径；
3. 今天四位成员能拿到正确答案，**唯一原因是 Agent 手工跑了 `subs proactive`**（它绕过入站触发，不受 pre-round 闸管）。

这条直接抬高了 R0 的优先级：**R0（滚到 ≥ `c869a27e6` 的构建）不只是安全清理，它是 §11 所有本地适配从「装饰」变成「生效」的硬前置。** 也是 PI2（归属判定必须是确定性代码、不能靠 prompt）的反面教材：闸在代码层，任何 prompt 层的适配都拦不住它。

⚠️ **升级后可能零配置自动生效**：`c869a27e6` 里 `ShouldSkipPreRoundOwnerReplied()` 的语义是「字段为 nil 时**继承** `ShouldSkipOwnerReplied()`」（`dingconfig/config.go`）。这 18 个订阅已设 `skip_if_owner_replied: false` ⇒ 升级后 pre-round 闸应跟着关。**需升级后实测验证**（发一条测试入站，看 `decision.reasoning` 是否仍为 `pre-round: 本人已回复`），验证不通过再显式补：

```bash
cc-stand subs edit <subscription_id> --skip-pre-round-if-owner-replied false
```

---

## 3. 【P0】生产运行时是已裁决退役的分支构建，回投腿在跑，且端点无鉴权

### 3.1 事实（全部可只读复现）

**(a) 运行中的 binary 含 seam 代码，而 HEAD 没有。**

```bash
# 运行 binary 含 retired seam 的校验串与表名（期望：多条命中）
strings /tmp/cc-stand-integration/cc-stand | grep -o "external.peers\|external_events\|reply_delivered\|todo_created\|/api/external/events" | sort -u

# HEAD 的 Config 结构体没有 External 字段（期望：只有 external_url）
rg -n 'yaml:"external' --type go                 # → 仅 dingconfig/config.go 的 external_url 三处
rg -n "^type Config struct" -A 14 dingconfig/config.go

# 该字段只存在于已放弃分支
git grep -n 'yaml:"external' origin/feat/external-consumer-seam -- dingconfig
```

实测：运行 binary 命中 `external.peers: id %q must match %s`、`external.peers %q wakeup_url must be http or https`、`bridge: external reply idempotency requires peer id and key`、`SELECT MAX(seq) FROM external_events` 等；`origin/feat/external-consumer-seam:dingconfig/config.go:69` 有 `External *ExternalConfig \`yaml:"external,omitempty"\``，HEAD 无。

⇒ **`cc-stand config show` 会投影出 `external:` 块**（因为它 marshal 的是**运行 server** 的 `dingconfig.Config`，不是 HEAD 的结构体）。这一点极易误判为「HEAD 支持该字段」——本文初稿就曾误判为「inert 死配置」，实测推翻。

**(b) seam 的数据面在生产库里，且仍在写。**

```bash
sqlite3 "file:$HOME/.cc-stand/state.db?mode=ro" \
  "select count(*), min(seq), max(seq) from external_events;"
```

实测：`external_events` **355 行**，seq 131–485（1–130 已按 7 天保留期剪枝），时间跨度 **2026-09-09 15:11 → 2026-09-16 14:46**（最后一条距核查时刻 < 1 小时，**仍在写**）。
kind 分布：`message_received` **345** + `reply_delivered` **10**。
覆盖 **22 个订阅**，其中含 **4 个群聊**（最大两个群各 159 / 79 条）；`payload` 合计 **319 KB 消息正文**（因 peer 配了 `include_content: true`）。

**(c) 被裁决「不复活」的回投腿已经真实外发过。**

`external_reply_facts` **3 行**、`external_reply_idempotency` **3 行**，`peer_id` 均为已注册 peer，`status = sent`；`external_events` 里 `reply_delivered` **10 条**，跨度 09-09 → 09-16，内容归类：

- 1 条含**内部鉴权 header 名与某接口鉴权顺序**的技术细节（09-09）；
- 1 条联调连通性测试消息（09-13）；
- 2 条 owner 本人的个人上报数据（09-16 10:32 / 10:35）；
- 5 条即 §2.1/§2.2 那批成员回复（09-16 11:28 / 13:50）；
- 1 条其他。

⇒ 该事实流**镜像了本实例的出站正文**，不只是 peer 主动发起的回投。

**(d) 端点活着，且只认 peer id、不认凭证。**

```bash
# 只读。未注册 peer → 404；已注册 peer + 陈旧游标 → 409 业务错误（不是 401/403）
curl -s -o /dev/null -w '%{http_code}\n' 'http://127.0.0.1:8420/api/external/events?peer=<unregistered>'
curl -s 'http://127.0.0.1:8420/api/external/events?peer=<registered>&after=0'
# 用合法游标即取到含正文的事件流（本文只计数，不打印正文）
curl -s 'http://127.0.0.1:8420/api/external/events?peer=<registered>&after=131&limit=5'
```

实测：`404 unknown peer` / `409 external event cursor 0 is before the retained window [131, 485]` / **`200`，返回 `{events, grammar, has_more, latest_seq, oldest_seq}`，事件 payload 内含消息正文**。**全程未带任何 Bearer 或 token。**

### 3.2 与已结案裁决的冲突

`docs/peer-handoff-epic.md` §10（P0 通告，2026-09-08 已投递）与 R13 明确写：

> cc-stand 不采用异步回投形状，且不会实现它：无 `cc-stand reply --origin`、**无 `external.peers` peer 注册表**、**无 `GET /api/external/events` + SSE**、**无 `todo_created` / `reply_delivered` 事实**、无 `Origin` 持久化、无订阅级 `external_reply_mode`。
> 这些实现只存在于已放弃分支 `origin/feat/external-consumer-seam`，**main 上一个文件都没有**，且按 R13 **不会复活**。

**「main 上一个文件都没有」是对的；「生产上不存在」是错的。** 本机生产 daemon 跑的正是那个分支的构建，四项被点名的事实（peer 注册表、事件流端点、`reply_delivered`、回投幂等键）**全部在跑**。

### 3.3 暴露面（为什么这是 P0 而不是清理项）

| 面 | 事实 | 影响 |
|---|---|---|
| **无鉴权内容读取** | 任何能连 `127.0.0.1:8420` 的本地进程，只要知道/猜到 peer id，即可读 **7 天 / 22 会话 / 319 KB 私聊与群聊正文** | 与 AGENTS.md 提交前检查清单 #7「不得记录 private message payloads」冲突；WebUI 默认只绑回环缓解了远程面，但**同机任意进程**（含任何 Agent 的 shell 工具）都在信任边界内 |
| **裁决与运行时不一致** | owner 于 2026-09-08 裁决 R13「不复活」，生产却一直在跑 | 任何基于 HEAD 读代码得出的结论都**不能**用来推断本机行为——本文 §2.3 的假警报、以及 Hub 侧多次误判都与此同源 |
| **无人拥有的写路径** | `reply_delivered` 10 条含真实外发；`origin` 字段 355 行**全为空** | 出站归因缺失 ⇒ 无法审计「这条是谁发的」，正好是 §4 要解决的问题在 seam 侧的翻版 |
| **构建漂移** | 运行 binary 构建于 2026-09-04，HEAD 已到 `a3b731c7d`（含 09-08/09-09/09-11/09-14/09-15 多轮修复） | 本机缺失近两周全部修复；任何「本机实测」都需注明 binary 基线 |

### 3.4 要求 R0（P0，需 owner 裁决方向）

**二选一，不得维持现状（现状 = 无人拥有的退役代码在生产处理私聊正文）：**

- **R0-A（推荐）滚动到 HEAD 构建**：用当前 HEAD 重新构建并替换 `/tmp/cc-stand-integration/cc-stand`，重启 daemon。
  - 前置：确认 `external_events` / `external_reply_facts` / `external_reply_idempotency` 三张表在 HEAD 构建下的处置（HEAD 无代码读写 ⇒ 变成孤儿表；**不要删表**，先归档导出计数与时间范围，留审计线索）。
  - 前置：确认 `config.yaml` 的 `external:` 块在 HEAD 下会被静默忽略（`yaml.Unmarshal` 非严格），**滚动后应显式删除该块**，避免下一次误判。
  - 前置：滚动会打断在飞轮次（§8 F6 已实测：跨重启轮次落 `failed`）⇒ 选无在飞轮次时执行，并先 `cc-stand inbox list` 确认。
  - ⚠️ **写操作**，且与另一 Agent 正在进行的「双实例」改造（本机 `~/.cc-stand/` 下 2026-09-16 出现 `config.yaml.bak.dualinst-*`、`self.md.bak.move-*`）**必须先对齐**，否则两边会同时改同一份 config（WebUI 保存走 ETag / If-Match，409 需人工裁决，不要自动重试旧 PUT）。
- **R0-B 显式追认 seam 继续存在**：则必须 ① 给 `external.peers` 补 per-peer token 并在端点强制 Bearer；② 把 `include_content` 降为 `false` 或按订阅收窄；③ 给 `origin` 填上真实归因；④ 在 epic §10 追加改判记录（R13 部分撤销），否则文档与生产继续背离。

**验收（R0-A）**：滚动后 `strings <binary> | grep -c external_events` = 0；`/api/external/events` 返回 404；`cc-stand config show` 不再投影 `external:`；`cc-stand doctor` 与 `/healthz` 通过。

---

## 4. 勘误：`docs/owner-reply-skip-design.md` 的一条前提被实测推翻

### 4.1 文档原话（「已知语义边界」节）

> **同账号多实例（已知语义边界，不是 bug）**：guard 的判据是「trigger 之后出现 self 消息」。
> cc-stand 只能排除**本实例**记录过的出站回显……无法把「真人在钉钉客户端手动回复」与
> 「同账号的另一个消费方（云端数字员工、另一台机器上的 cc-stand）回复」区分开——
> **DWS 历史消息不带发送来源实例标识**。后果是本机实例对单聊静默失效。
> 缓解手段按优先级：① 关掉 `skip_pre_round_if_owner_replied`、保留发送时闸……
> ② 用 reasoning 里的证据消息 id/时间确认到底是谁先回的；③ ……接受「谁先回谁赢」。

### 4.2 实测反证

**「DWS 历史消息不带发送来源实例标识」只对了一半。** 它确实不带「哪个实例」，但**带「是否 AI 发送」**，而这一位恰好足以修掉文档描述的失效模式：

```bash
# 只读。AI 发送的消息带 messageAiSendFlag=DWS；人类在钉钉客户端手打的消息没有该字段。
dws chat message list-all --start <t0> --end <t1> --limit 50 --format json --profile <profile>

# 只读。该字段已被保留在 Message.Raw 里，但全仓零消费
rg -n "func normalizeMessage" -A 20 platform/dingtalkdws/dws.go   # 末尾 Raw: mm
rg -n "Raw " platform/types.go                                    # Message.Raw map[string]any
rg -in "aisend|ai_send|sendflag" --type go                        # 期望：0 命中
```

2026-09-16 实测同批会话：云端实例发出的 4 条 → `messageAiSendFlag: "DWS"`；成员手打的 4 条 → **无该字段**；本实例 11:27 发出的 3 条 → `"DWS"`。

于是三方歧义降为**确定性三态**（剩下的「哪个 AI 实例」由本地 attempt 绑定解决）：

| 消息特征 | 归属 | 应有行为 |
|---|---|---|
| `IsSelf` && `Raw["messageAiSendFlag"] != "DWS"` | **人类本人手打** | owner-reply guard **生效**（正是该 guard 的设计意图） |
| `IsSelf` && `flag == "DWS"` && 能 bind 到本地 `action_attempts` | **本实例** | 自身出站回声，忽略 |
| `IsSelf` && `flag == "DWS"` && **bind 不上** | **对等实例**（云端数字员工 / 另一台机器的 cc-stand） | **不得**触发 owner-reply guard；转 §5-R4 域归属判定 |

第二行的 bind 能力**已存在**：`bridge/action_plan_recall.go` 的 `bindOutboundMessage` 按 `outboundContentHash` + `RemoteConversationID` + `RemoteProfileTag` + `replyBindingWindow` 唯一绑定远端 self 消息到本地 attempt（`len(candidates) != 1` 时不绑）；`currentRoundReplyEchoEvidence` 也已在收集 `RemoteMessageID` / `OutboundContentHash`，覆盖长 continuation 与 daemon 重启。**R1 不需要新基础设施，只需把「非 AI 发送」这一位加进判据。**

### 4.3 对既有缓解手段 ①②③ 的影响

- **① 关 pre-round 闸、保留发送时闸**：仍是有效兜底，但它是**减法**（少一道省 token 的闸），不解决误判。R1 落地后可作为默认值恢复。
- **② 用 reasoning 证据人工确认**：R1 落地后证据应直接带 `origin` 三态，operator 不再需要推断。建议 `ownerReplyEvidence` 增 `Origin` 字段并进 `Decision.Reasoning`。
- **③ 接受「谁先回谁赢」**：**必须撤回**。§2.1 实测结果不是「谁先回谁赢」，而是「**先回的错答案赢，正确答案 40 分钟后自相矛盾地补一刀**」。在两实例真值域不同的拓扑下，③ 是有害默认。

### 4.4 建议的文档动作

在 `docs/owner-reply-skip-design.md`「同账号多实例」节追加勘误段（**不要删原文**，按仓库惯例保留历史判断 + 标注失效），并把 ③ 降级为「已知有害，仅在两实例真值域完全重合时可接受」。

---

## 5. 需求详述

### R1 出站归属三态（P0，杠杆点）

- **落点**：`bridge/engine.go` `ownerRepliedSinceTriggerLocal` / `ownerRepliedSinceTrigger` / `isSelfMessage`；`platform.Message.Raw` 读取；`ownerReplyEvidence` 增 `Origin`。
- **改动**：guard 判据从「`IsSelf` && 非本地 echo」收窄为「`IsSelf` && **非 AI 发送** && 非本地 echo」。
- **fail 方向必须显式选定**：`Raw` 缺字段 / DWS 改名 / 平台插件不返回该字段时判为哪一态？**本文建议 fail 向「对等实例」**（不触发 guard、本机照常补答），理由：§2.1 实测证明**错答案比晚答案更伤**。此取舍需 owner 追认。
- **验收**：① self + `flag=DWS` + 不可 bind ⇒ guard **不**命中、轮次继续；② self + 无 flag ⇒ guard 命中且 `Decision.Reasoning` 含 origin 证据；③ self + `flag=DWS` + 可 bind 本 round attempt ⇒ 视为自身回声、不命中；④ `Raw` 缺字段 ⇒ 走选定 fail 方向并留日志。
- **收益**：`skip_if_owner_replied` 可安全恢复默认 `true`，§11 的 18 个订阅豁免全部撤除，同时**恢复「真人手打时不抢话」的保护**（当前被豁免一并关掉）。
- **验证等级**：**L2**（假 DWS 回放可覆盖）；上真实单聊升 **L3**。

### R2 同会话跨 item 重复外发闸门（P0，独立必修）

- **落点**：Action Plan 提交/审批路径（`bridge/turn_commit.go`、`bridge/action_plan_engine.go`）。
- **改动**：同一 `remote_conversation_id` + 同一 anchor（或同一 trigger 消息集）+ N 秒窗口内，第二份含 `reply` 的 plan 需显式 override；审批面必须把「本会话已有同源待发/已发 plan」暴露给 operator。
- **动机**：§2.2 真实重复外发。**与 P8 双 item（轮次条 + `-exec-` 兄弟条）是同一类问题**：两份 plan 语义同源却各自独立走审批。
- **不变量**：只拦 `reply` 类外发，不拦 `react` / `todo` / `recall`；`approval` 档下 override 必须由 operator 显式做出，模型不得自裁；不做事后撤回。
- **验证等级**：**L2**；真实链路 **L3**。

### R3 `peer_instances` 声明式注册 + 真值域路由表（P1）

- **落点**：`dingconfig`（新 config field，补 defaults / validation / README）+ 每轮 typed JSON turn context 注入（复用 `execution_rules` 机制：**全局在前、订阅在后，不写进 system prompt，因此不轮换 session**）。
- **形状建议**：

```yaml
runtime:
  peer_instances:
    - id: <peer-id>
      discovery: channel             # channel = 仅靠渠道观测；a2a = 有直连（见 R5）
      owns: [<域>, …]                # 对等实例能自答的域
      delegates_to_self: [<域>, …]   # 真值只在本实例侧、必须由本实例补答的域
      placeholder_patterns: ["<占位话术 1>", "<占位话术 2>"]
      takeover_window: 10m
```

- **动机**：同一份「参与门槛的事实前提」散文现在在 **18 订阅 × 2 字段 = 36 处**近乎逐字复制（§11）。R3 压成一处声明 + 一处编译，符合「能下沉为确定性代码就不加规则」。
- **约束**：`placeholder_patterns` / `owns` / `delegates_to_self` 都是**用户数据**，bridge 不解释其语义、不据此构造任何对外文案（与 epic I3 同精神：bridge 零对端文法）。
- **命名冲突预警**：`peer_instances` 与被退役的 `external.peers` **语义不同**（前者是「同身份的另一个我」，后者是「外部 consumer」）。若 R0 选 B（追认 seam），两者会并存 ⇒ 必须在文档里显式区分，否则会重演 §3.1(a) 那类误判。
- **验证等级**：**L2**。

### R4 `awaiting_peer` 轮次态（P1）

- **落点**：inbox 状态机 `bridge/types.go`（现有 `queued` / `processing` / `draft` / `pending_reply` / `sent` / `ignored` / `superseded` / `failed`）+ `openClass()`。
- **⚠️ 机器守卫（HEAD `6bd5936cd` 刚落地）**：新增状态**必须同改** `web/src/lib/labels.ts` 的 `isOpenItem` 白名单，并通过 `web/scripts/inbox-status-parity.test.mjs`（它从 `bridge/types.go` 扫出状态声明与 `openClass()` 判为开放的集合，再与 TS 白名单比对，两侧必须相等）；`bridge/types_open_status_test.go` 只钉 Go 侧穷尽性、**不读 web/**。漏改一侧会让 `web/` 的 `npm test` 失败。
- **改动**：命中已注册 peer 的 `placeholder_patterns` ⇒ 轮次进 `awaiting_peer`（**不是** `ignored`）；本实例在 `takeover_window` 内按 R3 域表接管：域属本实例 → 建 proactive round 补答；域不属 → 静默让位并留 decision 证据。
- **为什么不能复用 `pending_reply`**：其既有语义是「Agent 输出文本但没调 CLI」的小纸条，是**持久态、无超时**（本机实测同库 28 条 `pending_reply`，最早可追到 2026-08-20）。把带超时的对等等待塞进去会混淆「等对等实例」与「等你自己」，且任何按状态轮询的外部脚本会被永久卡住——Hub 侧 2026-09-16 已实测踩到：一个把 `pending_reply` 当作「有轮次在跑」的轮询循环恒真，挂满 1800s 工具超时。
- **状态归属**：超时归 bridge 单写者，不归 Agent；超时后转 `ignored` 并在 `Decision.Reasoning` 留证据。
- **验证等级**：**L2**。

### R5 结构化移交（A2A）—— ⚠️ 需 owner 产品裁决，本文不自行认定

- **动机**：R3/R4 仍依赖「云端在渠道里发一句自然语言占位」。占位有三个固有缺陷：① 对外承诺了一次可能兑现不了的补答（**空承诺比不回答更伤**）；② 话术是两端约定俗成的字符串，任一端改写就漏接；③ 为了让占位可信，云端必须**先答或先探**——这正是 §2.1 抢答的诱因。
- **已有能力（⚠️ 本文初稿曾误判，已更正）**：`/a2a` JSON-RPC + agent card 的挂载是**有条件的**（`bridge/server.go`：仅「能解析出后端时挂载」）。**本机实测：`a2a: {}` ⇒ 端点根本没挂载**——`POST /a2a` 与 `GET /a2a/agent-card.json` 返回的都是 `Content-Type: text/html` + WebUI 首页（SPA 兜底），**不是** JSON-RPC / agent card。初稿把那个 HTTP 200 读成了「已挂载」，错误。
  ⇒ R5 的工作量要加上「先让 A2A 真正挂载」（配 `a2a` 后端 + `auth_token`），而不是只需隔隧道。
- **R5′（零基建退路，今天就能通）——渠道内 `/cc-stand` 自发命令**：
  `bridge/engine.go:4432-4440` 的判据是 **`msg.IsSelf`**，而云端与本机**共用同一钉钉身份** ⇒ 云端发的消息在本机看来就是 self，命令被接受：
  ```go
  if msg.IsSelf {
      if command, ok := parseCCStandDingTalkCommand(msg.Content); ok {
          if _, err := e.startProactiveForSubscription(sub, withCCStandDingTalkCommandSource(command), ProactiveOptions{}); err != nil { … }
          …
          continue        // ← 不进 enqueueMessage
      }
  }
  ```
  三个关键性质：
  1. **直接调 `startProactiveForSubscription` 并 `continue`，不进 `enqueueMessage`** ⇒ **天然绕过 pre-round owner-reply 闸**（正是 §2.4 里 5/5 判死入站轮次的那道闸）；
  2. 发到**账号自己的单聊会话**（本机已有该订阅：`source.type=user` + `target` = 账号自身 userId，`send_policy=auto`、`trigger_scope=all`、`allow_extended_send=true`）⇒ **成员看不到任何机制字眼**，满足 PI5；
  3. 该轮次可在本机用 `subs proactive <目标订阅>` / `execute --detach` 取本机真值后再回成员，成员侧仍受其订阅 `send_policy` 裁决。

  **代价与限制（必须登记）**：① 一次命令 = 一轮 proactive，**串行**，连发会撞 `hasActiveStandardProxyTurn` 的 403 闸；② 命令文本永久留在自聊会话里（只有账号本人可见，审计友好但会堆积）；③ **无正式回执通道**（回投腿已裁决不做），但自聊是 `auto` 策略 ⇒ 本机的执行回执会落在自聊里、**云端也能读到**（它监听同一会话）——这是个弱回执通道，但必须在云端侧约束「只读不答」，否则有回声循环风险；④ 依赖 `msg.IsSelf`，若云端改用其他身份发送则立即失效。
  **定位**：R5′ 是 R5 落地前的**过渡通道**，不是终态（它把控制面混进了业务会话，且无鉴权、无类型契约）。验证规程见 §12。
- **必须先解决的约束（AGENTS.md「A2A」节原文）**：
  > A2A 只服务 cc-stand 委派需求。**不要在没有明确产品方向时把它扩成通用 gateway。**

  「云端实例把本机真值域的问题委派给本机 cc-stand」是否属于「cc-stand 委派需求」，**属产品方向判断，应由 owner 裁决**。本文只给事实与选项：
  - **选项 A**：认定属于（委派方向相反：外部实例 → 本机 cc-stand），R5 排期；
  - **选项 B**：认定不属于 ⇒ R5 取消，R3/R4 的渠道占位方案成为终态，并接受其三个固有缺陷；
  - **选项 C**：不走 A2A，另立窄端点（如 `POST /api/peer/handoff`）⇒ 新增一个对外面，需按 §12 走 L3，且必须先过 R0 的教训：**新对外面默认带鉴权**。
- **网络与鉴权前置**（A/B/C 都要）：本机 server 只绑 `127.0.0.1`；`runtime.external_url` **只帮助来源校验，不提供访问鉴权**。需 SSH 反向隧道 / 受控端口映射 / 中继，token 不得写进 YAML、Prompt、日志或 Issue。
- **验证等级**：**L3**。

### R6 出站消息只读投影（P2）

- **落点**：`bridge/server.go` 的 subscription messages 投影；`bridge/engine.go` `syncMessages`。
- **事实**：`syncMessages` 用 `recentOutboundEchoes(sub, 10*time.Minute)` + `isOutboundEcho` **主动过滤本实例出站回声**（设计意图正确：避免自发消息被 poll 回来后重新触发 proxy），且 `sync_cursor` 会推进到发送时刻 ⇒ 该消息**永久不会**进入本地 store，`/api/subscriptions/{id}/messages` 与 `cc-stand poll` 都看不到它。
- **要求**（二选一，倾向①）：① 新增只读投影，把 `action_attempts`（`remote_message_id` / `sent_at` / `status` / `outbound_content_hash`）作为「本实例已发出的消息」暴露给控制台与 API；② 在既有 API 响应显式返回 `outbound_hidden: true` + 指向 `action_attempts`，避免调用方把「查不到」误读为「没发出」。
- **动机**：§2.3 的 20 分钟假警报。**这不是投递失败，是可观测性缺口**，但会持续诱导 Agent 走错误取证路径。
- **验证等级**：**L1**（只读投影）；若投影进入 Prompt / turn context 则升 L2。

### R7 `delivered_msg_count` 口径修正（P2）

- **事实**：某 `sent` item 的 `delivered_msg_count = 3`，而钉钉侧该会话当时只有 **1** 条对应消息、`action_attempts` 也只有 **1** 条。
- **要求**：明确语义（「本 plan 投递的消息条数」还是「本 item 关联的消息条数」），使其与 `action_attempts` 可对账，口径写进设计文档。
- **验证等级**：**L1**。

---

## 6. 不变量

| # | 不变量 | 依据 |
|---|---|---|
| **PI0** | **生产运行时必须与仓库已结案裁决一致**；任何「本机实测」结论必须标注 binary 构建基线 | §3；本文初稿即因未标注而误判 |
| **PI1** | owner-reply guard 只在**人类本人手打**时生效；对等 AI 实例的出站**永不**构成「本人已回复」 | §4.2 三态判据 |
| **PI2** | 归属判定必须是**确定性代码**，不得由模型从消息文本推断「这条是不是另一个我发的」 | 铁律：能下沉为确定性代码就不加规则 |
| **PI3** | 同会话同轮**最多一份** `reply` 外发；第二份需 operator 显式 override | §2.2 |
| **PI4** | `awaiting_peer` 的超时归 bridge 单写者，**不得**复用 `pending_reply`（持久态、无超时） | §5-R4 |
| **PI5** | 对外消息**永不**出现运行形态字眼（实例 / 云端 / 本机 / 分身 / 双实例）与内部标识（数字员工 userId、内部平台名、内部鉴权 header 名、容器运行细节） | §2.1 已实测三类泄露 |
| **PI6** | bridge 不持有、不渲染、不校验对等实例的话术与域语义 | epic I3 同精神 |
| **PI7** | **任何对外面默认带鉴权**；新增端点必须先过 L3，token 不落 YAML / 日志 / Prompt / Issue | §3.1(d) 的反面教材 + AGENTS.md 清单 #7/#9 |
| **PI8** | 事件流若含消息正文（`include_content`），必须按订阅显式 opt-in 且有保留期与审计归属 | §3.1(b)：319 KB 正文覆盖 22 会话含 4 群 |

---

## 7. 状态归属

| 状态 | 归属 | 说明 |
|---|---|---|
| 出站归属三态（`origin`） | bridge（单写者） | 由 `Raw` 标识 + attempt 绑定确定性推导，**不新增表**；随 `ownerReplyEvidence` 进 decision |
| `awaiting_peer` + 超时 | bridge | 超时转 `ignored` 并留证据；Agent 无权推进 |
| 真值域路由表 | 用户配置（`dingconfig`） | bridge 只注入、只按 id 匹配，不解释域语义 |
| 重复外发 conflict 标记 | bridge + 审批面 | operator 裁决 override，模型不得自裁 |
| 对等实例是否活着 | **无人持有** | 本文不要求健康探测（§9 取舍） |
| seam 的 `external_events` / `*_facts` / `*_idempotency` | **当前无人拥有** | R0 必须指派归属：滚动后归档，或追认后补 owner + 鉴权 |

---

## 8. 失败模式

| # | 失败模式 | 证据 / 触发条件 | 缓解 |
|---|---|---|---|
| **F0** | 生产跑退役分支 ⇒ 基于 HEAD 读代码的结论全部失真；无人拥有的端点暴露私聊正文 | §3 | R0；PI0 要求所有实测标注 binary 基线 |
| **F1** | 云端抢答错答案，本机正确答案迟到并自相矛盾 | §2.1 实测 4/4 | R1 + R3/R4；**云端侧**需把移交判据改成关键词前置闸门、禁止先探测（不在本仓范围，Hub 侧已提出） |
| **F2** | 同轮双 item 各带一份 plan，批量审批双双放行 ⇒ 重复外发 | §2.2 实测 | R2；短期人工纪律：审批前先 `ignore` 掉 `-exec-` 兄弟条 |
| **F3** | `Raw` 缺该标识（平台插件差异 / DWS 改名） | 平台插件化后各 adapter 自行 normalize | R1 显式选定 fail 方向并留日志（建议 fail 向「对等实例」） |
| **F4** | 人类本人手打被误判为对等实例 ⇒ 本机抢话 | 本人用第三方 AI 工具代发（带 AI 标识） | 接受为残余风险并登记；R3 的 `owns` 域表可收窄影响面 |
| **F5** | 「查不到出站消息」被误读为「投递失败」 | §2.3 实测 20 分钟假警报 | R6；短期正确取证入口 = inbox item 的 `action_attempts[].remote_message_id` + `dws chat message list-all` |
| **F6** | daemon 重启打断在飞轮次 ⇒ 重发时与遗留 item 撞成双份 | 2026-09-16 11:52:23 重启；某轮次 11:51:33 建、11:52:27 落 `failed`；server.log 有 `recovered stale in-flight rounds from previous process count=1` | R2 窗口去重可覆盖；R0-A 滚动前必须先确认无在飞轮次 |
| **F7** | 两端各自即兴改写占位话术 ⇒ 漏接 | 占位是自然语言约定 | R5 是根治；未落地前话术必须两端逐字一致 |
| **F8** | 把 `config show` 的投影当成 HEAD 支持该字段 | §3.1(a)：`config show` marshal 的是**运行 server** 的结构体 | 判字段是否存在只能读 `dingconfig` 结构体 + `rg 'yaml:"<key>"'`，不能用 `config show` |

---

## 9. 取舍与已考虑但否决的方案

| 方案 | 否决理由 |
|---|---|
| 继续加用户层散文规则（现状） | 36 处复制必然漂移；概率判断无法验收；§2.1 证明它挡不住抢答 |
| 用内容指纹跨实例互相识别 | 两端文案不同（云端出卡片、本机出纯文本），指纹不重合；窗口只有 10 分钟 |
| 把 `skip_if_owner_replied` 全设 false（现状钝器） | 同时取消「真人手打不抢话」保护；F4 从残余风险变常态 |
| 给对等实例做健康探测 / 心跳 | 引入新的分布式状态与超时语义；**本文不要求**——域路由 + 超时让位已足够 |
| 直接删 `external_*` 三张表了事 | 丢审计线索；且表存在只是症状，**运行 binary 才是根因**（R0-A 要求先归档计数与时间范围） |
| 把 R5 直接塞进 A2A 而不做产品裁决 | 违反 AGENTS.md「A2A」节显式约束 ⇒ 改为提交选项 A/B/C 给 owner |
| 复活 `external.peers` 作为 R3 的实现载体 | 🔒 epic R13 已裁决不复活；且其语义是「外部 consumer」而非「同身份的另一个我」，混用会重演 F8 |

---

## 10. 不做清单（与 peer-handoff-epic 已结案裁决保持一致）

- 🔒 不做对等实例 → 本机的**结论回投腿**（epic R12/R13：不复活回投腿、不建事件流、不持久化 `Origin`、不新增事实 kind）。本文 R5 是**入站委派**，不是回投。
  ⚠️ 但请注意：**生产运行时已经在跑回投腿**（§3.1(c)，`reply_delivered` 10 条）⇒ 「不做」指的是 HEAD 不实现，不等于生产不存在。R0 就是消除这个不一致。
- 🔒 不做对等实例的**进度查询读路径**（epic R4/R15：生命周期归对端，不查询、不镜像、不对账）。
- 🔒 不为协同**新增 agent adapter**（epic §2.3：adapter 契约是进程常驻按轮的，协同信号是事件式的）。
- 🔒 不复活 `external.peers` / `GET /api/external/events` / `external_reply_mode`（epic §10）——**除非 owner 选 R0-B 并显式改判 R13**。
- 🔒 不把运行形态字眼写进任何对外消息（PI5）。

---

## 11. Hub 侧已落地的临时适配（**应随 R0/R1/R3 撤除**，不是目标态）

以下为 2026-09-16 本机 `~/.cc-stand/config.yaml` 与 `state.db` 实测。**它们是 R1/R3 缺位时的用户层代偿，不是设计。**

1. **⚠️ 顶层 `external:` 块不是死配置**（本文初稿曾误判，已更正）：它在**当前运行 binary** 里是被解析、被校验、被使用的（§3.1）。它注册了一个 peer 且 `include_content: true`。**处置见 R0，不要直接删**：若选 R0-A，滚动到 HEAD 后该块变为静默忽略，此时再删；若选 R0-B，则需补鉴权。
2. **18 个订阅显式 `skip_if_owner_replied: false`**（另有 8 个单聊订阅未设 = 默认 `true`，其中 4 个是真人）。为绕开 §4 的误判，代价是同时关掉真人保护。
   ⚠️ **但在生产 binary 上它只关掉了发送时闸，对 pre-round 闸无效（§2.4）⇒ 当前实际上没挡住任何东西。**
3. **18 个订阅 × 2 字段的手写「参与门槛的事实前提」散文**，大意：本账号另有一个云端实例在同会话秒级回复；Hub 个人上报真值只在本机；因此就该事项而言本人并未接手，会话里已有的卡片不构成对该事项的回复。与第 2 条**完全重合（18/18）**。
   ⚠️ **同上：轮次在 agent 启动前就被 pre-round 闸丢弃，这 36 处散文根本没被读到（§2.4）。**
3b. **`self.md` 新增「云端占位补答（2026-09-16 接入）」节**（4 条纪律：占位不算已答复 / 只补本机域 / 补答纪律 / 不出站猜测）。
   ⚠️ **同上，对入站轮次无效**；它只在 proactive 轮次里真正生效。
4. **⚠️ 覆盖缺口**：有 **4 个真人单聊**既未设 `skip_if_owner_replied: false`、也无上述散文 ⇒ 他们若问自己的上报数据，会**完整复现 §2.1**（云端抢答错 + 本机被 guard 静默跳过），且**无人会发现**。这是 R1 优先级最高的现实理由。
5. **群聊口径两端不一致**：本机 `global_execution_rules` 已写「群聊一律不回答任何人的个人上报数据，只回请私聊」；云端指令只说「请私聊我查你自己的数据」，未禁止在群里发占位。2026-09-16 10:45 已在某群手工纠正过一次。

**只读核查命令**（脱敏输出，不要贴明文订阅 id 与正文）：

```bash
python3 - <<'PY'
import yaml, pathlib, re
d = yaml.safe_load((pathlib.Path.home()/'.cc-stand/config.yaml').read_text())
subs = d.get('subscriptions') or []
pat = re.compile('云端实例|参与门槛的事实前提')
prose = {s.get('name') for s in subs if pat.search((s.get('execution_rules') or '')+(s.get('reply_rules') or ''))}
off   = {s.get('name') for s in subs if s.get('skip_if_owner_replied') is False}
users = {s.get('name') for s in subs if (s.get('source') or {}).get('type') == 'user'}
print('顶层键含 external:', 'external' in d)          # ⚠️ 见 R0，不是死配置
print('显式 false:', len(off), '| 带散文:', len(prose), '| 交集:', len(off & prose))
print('真人单聊未适配数:', len(users - off - prose))     # 只报数量，不报名单
PY
```

---

## 12. 验证等级与前置

按 `docs/agent-interaction-verification.md`：

| 范围 | 等级 | 依据 |
|---|---|---|
| **R0 运行时滚动 / seam 处置** | **L3** | 改生产运行时 + 真实外发路径 + 数据面归档 |
| R1 出站归属三态 | **L2** | 改 owner-reply guard 判定与 decision 证据（模型可见），假 DWS 回放可覆盖；上真实单聊升 **L3** |
| R2 重复外发闸门 | **L2**，真实链路 **L3** | 改审批/提交路径；`auto`/`always` 订阅下产生真实钉钉写入 |
| R3 `peer_instances` 注入 | **L2** | 改模型可见 turn context |
| R4 `awaiting_peer` | **L2** | 改 inbox 状态机 + 模型可见 decision；**须过 `web/scripts/inbox-status-parity.test.mjs`** |
| R5 结构化移交 | **L3** | 新对外面 + 真实外部写入 + 隧道鉴权 |
| **R5′ 过渡通道连通性验证** | **L3**（真实轮次 + 真实钉钉写入） | 最小规程：向账号**自聊**会话发一条 `/cc-stand` 命令，指令体内显式要求「只在本会话回复、不向任何其他会话发送、不建待办、不贴表情」，并回报 ①收到的指令原文 ②所在订阅 id ③一个本机只读探针结果。验收：本机 inbox 出现该订阅的 proactive 轮次，且 `decision.reasoning` **不含** `pre-round: 本人已回复`；自聊里出现含 ①②③ 的回复。**不得用成员会话做验证**（会外泄机制字眼，违 PI5） |
| R6 出站只读投影 | **L1**（进 turn context 则 L2） | 只读投影 |
| R7 计数口径 | **L1** | 口径与文档 |

**共同前置**：
1. **先做 R0**。在退役分支构建上验证 R1–R7 的任何结论都不可信（PI0 / F0 / F8）。
2. 先落 §4.4 的文档勘误，否则 R1 会被当新特性排期，且 ③「谁先回谁赢」仍是文档推荐默认。
3. R0/R1/R3 都会碰 `config.yaml` ⇒ 与正在进行的双实例改造（本机 2026-09-16 出现 `config.yaml.bak.dualinst-*`、`self.md.bak.move-*`）**必须先对齐**；WebUI 保存走 ETag / If-Match，409 需人工裁决，不要自动重试旧 PUT。
4. 提交前按 AGENTS.md 清单跑 `make test-boundary-ci && make test-unit-ci && make test-integration-ci`；本文自检：`docs/` 不在 boundary 脚本扫描面（脚本只扫 `cmd bridge dingconfig web skills a2a agent platform desktop npm scripts`），但仍按 epic 的 docs 纪律用同款正则自检本文，**结果 0 命中、无需豁免**。

---

## 13. 复核纪律

- 行号锚点会漂移，**以符号名为准**：`ownerRepliedSinceTriggerLocal`、`ownerReplyEvidence`、`bindOutboundMessage`、`currentRoundReplyEchoEvidence`、`recentOutboundEchoes`、`isOutboundEcho`、`syncMessages`、`normalizeMessage`、`a2aEndpointURL`、`openClass`。
- §2 的三次事故是**单次实测**，不是统计结论。复现方式：只读对齐 `~/.cc-stand/state.db` 的 `inbox.action_attempts` 与 `dws chat message list-all` 的时间窗。
- §3 的判定依赖**运行 binary**，不依赖仓库：换 binary 后必须重跑 §3.1(a)(d)。
- §4.2 的 `rg -in "aisend|ai_send|sendflag" --type go` 期望 **0 命中**；若不再为 0，说明 R1 已实施或字段已被消费，§1 需重新核查。
- 本文不含私聊正文、成员姓名、工号、订阅 id 明文、数字员工 userId 明文与内部鉴权 header 名；如需原始证据，只在受控会话内按本文命令现场只读复现，不落盘、不进 git。
