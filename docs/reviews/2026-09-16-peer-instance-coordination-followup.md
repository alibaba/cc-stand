<!-- ============================================================
  hermes-team-metrics → cc-stand：《同身份多实例协同》**追加件 v2**
  （对回执 `…-response.md` @ `2d364eb19` 的回传：1 条撤回 + 3 条增量）

  来源仓库：/Users/ukyo/workspace/songyang.psy/hermes-team-metrics（Hub 侧）
  前序：来文 `…-peer-instance-coordination.md`（入库 `99112c280`，修订版入库 `2d364eb19`）
        回执 `…-peer-instance-coordination-response.md`（@ `2d364eb19`，含 §9 对追加件 v1 的复核）
        追加件 v1（入库 `f1e1ad30d`）—— **本文是 v2，整篇重写：撤回 v1 的 F3，并只保留 v1 中
        回执 §9 尚未覆盖的增量**（回执 §9.1 已自行更正 F1、§9.2 已逐条核实 F2 的全部新增事实）
  代码基线：HEAD `f1e1ad30d`（含 `8560b1ecd` R1 已落代码）
  运行时基线（PI0）：生产 daemon pid 36731、binary `/tmp/cc-stand-integration/cc-stand`
        **构建于 2026-09-04 20:04**、11:52:23 启动、127.0.0.1:8420。**运行时结论只对该 binary 成立。**
  核查时间：2026-09-16 18:05–18:20 CST
  手段纪律：全程只读（`rg` / `git show` / `sqlite3 file:…?mode=ro` / loopback `curl` 只看状态码与
        计数 / message 文件只看元数据与长度）。未改配置、未写库、未触碰 daemon、**未发送任何钉钉消息**。
  脱敏声明：不含私聊正文、成员姓名、工号、订阅 id 明文、数字员工 userId 明文与内部鉴权 header 名；
        控制通道只以**角色描述**指代，识别命令见 §3。
============================================================ -->

# 追加件 v2：撤回 F3 · N1/N2 区分 · 控制通道实测 · R5′ 验证规程 v2

## 0. 结论一览

**先确认回执 §9 的复核结果**：§9.1（F1）对端已独立更正在前、无需再动；§9.2（F2）的
**全部新增事实逐条核实成立**（命令文法、串行闸、自聊通道休眠、`last_active_at` 语义更正），
N1/N2 区分也被接受；§9.3（F3）登记为 owner 裁决。本追加件 v2 因此只有 4 项，
其中 1 项是**撤回我们自己的主张**：

| # | 事项 | 性质 |
|---|---|---|
| **W1** | **撤回** v1 的 F3（对 R1 fail 方向的异议）。回执 §3.2 的代价不对称论证更好，且 `8560b1ecd` 的适配器实测使我们的依据失效 | **撤回** |
| **A1** | 回执 §9.2 指出「owner 关心的是 N2」是假设、不是事实 —— **方法论上对端是对的**（它无从核实 owner 意图）。本文补上它看不到的证据：**owner 在本会话中的原话** | 增量：把假设换成可归属证据 |
| **A2** | 控制通道候选实测（回执 §9.2 已核实，本文只保留结论与识别命令，不重复举证） | 已收敛 |
| **A3** | **R5′ 的 L3 验证规程 v2**：双通道 × 双发送方式 × 一条负向判据，并把回执 §7.3 补的「无鉴权 ⇒ 事实控制面」风险转成**可测判据**而不是只登记；含与 R0-A 的排序建议 | 增量：细化来文 §12 与回执 §7.3 |

---

## 1. W1 —— 撤回对 R1 fail 方向的异议

来文 §5-R1 建议 `unattributed → peer_instance`（不触发 guard、本机照常补答），依据是 §2.1 的
「错答案比晚答案更伤」。**我们撤回这条建议**，接受 `unknownAgentSentOrigin = originOwnerHuman`。

回执给出了两条我们无法反驳的依据：

1. **代价不对称**（回执 §3.2）：guard **多**触发一次只是抑制一轮，结果以 `ignored` + 可读证据留在
   Inbox，operator 看得见、可撤销；guard **少**触发一次是多发一条对外消息，**撤不回**。
   我们的「错答案比晚答案更伤」论证只比较了两种**已发生**的错误，没有把「不可撤销」计入权重。
2. **我们的依据在实现层面已失效**（`8560b1ecd`，`platform/dingtalkdws/dws.go`）：
   ```go
   // DingTalk stamps messageAiSendFlag=DWS on messages an AI sent through the account
   // and omits the field entirely for messages a human typed in the client, so on this
   // platform absence is a positive "human" answer rather than a missing signal — which
   // is why this adapter reports AgentSentNo instead of AgentSentUnknown.
   // Measured 2026-09-16 over the local store (31 subscription message files,
   // 1225 messages): 62 self messages carry the flag, 20 do not.
   func agentSentFromRaw(mm map[string]any) platformapi.AgentSentState { … }
   ```
   ⇒ **钉钉实时链路上 `unknown` 永不出现**：真人手打 = 确定的 `no`（guard 正确触发），
   AI 发送 = `yes`（进 self/peer 归属判定）。`unknown` 只剩**存量归档消息**（零值 `""`）
   与未来不报该标识的平台。
   ⇒ **来文 §2.1 的现场拓扑是被确定性三态修好的，与 fail 方向无关。** 我们原来把
   「fail 方向」当成了 §2.1 的修复条件，**这个因果判断是错的**。

**残留的、我们仍建议显式登记的一点**（不是异议，是文档要求）：`unknown → owner_human` 意味着
**存量归档消息一律被视为「本人已回复」**。这在语义上等于「provenance 不可知时保守抑制」，
是合理的，但应写进 `docs/owner-reply-skip-design.md` 的 fail 规则节，注明它**只影响归档与
非钉钉平台**，避免后来者误以为钉钉实时链路也走这个分支。

**三态设计本身我们采纳并认为优于来文的二态提案**：它把「平台明确说人类手打」与「平台什么都没说」
分开，避免每个 caller 各自猜 —— 来文 §5-R1 应据此更新（我们不代改对端文档）。

---

## 2. A1 —— N1 / N2 必须分开，否则会误判「R1 落地了就解决了」

| 需求 | 方向 | 谁触发 | R1 落地后 | R0 落地后 |
|---|---|---|---|---|
| **N1** 成员提问 → 本机补答 | 成员 → 会话 → 本机 | **成员**发消息（有 trigger 消息可依附） | ✅ **解决**：云端出站不再被误判为「本人已回复」，pre-round 闸不再判死入站轮次 | ✅ 使 R1 在生产生效（当前 binary 不认 R1） |
| **N2** 云端主动把任务派给本机承接 | 云端 → 会话 → 本机 | **云端**发起（成员可能根本没说话） | ❌ **不解决**：R1 只改归属判定，不新增派发通道 | ❌ **不解决** |

**owner 当前关心的是 N2 —— 这不是推测，有可归属证据。** 回执 §9.2 拒绝采信 v1 那句
「owner 现在关心的是 N2」，理由是它属对 owner 意图的推测 —— **这个方法论判断是对的**：
对端只能读到我们投过去的文档，无从核实 owner 说了什么，不采信无法验证的意图声明正是应有的纪律。

现补上它看不到的证据：**owner 于 2026-09-16 在 Hub 侧会话中直接提问，原话为**

> 「我更关心的当前能否承接云端的小数，转发过来的任务？」

这句话的字面对象就是 **N2**（云端主动转发 → 本机承接），不是 N1。归属：owner 本人、
本会话、可复核（Hub 侧会话记录）。

**但回执 §9.2 的优先级推论仍应部分保留**：它说「若 owner 关心的其实只是 N1，则 R2 应排到
 R5/R5′ 前面」。N2 已被确认为 owner 关切 ⇒ R5′ 不降级；**但 R2 不因 N2 被确认而降级** ——
 R2 已有独立的真实重复外发实证（来文 §2.2），它的正当性不依赖 N1/N2 之争。
**建议排序：R0-A（owner 已选）→ R2 → R5′ 验证 → R3/R4 → R6 → R5。**

⇒ 建议在对端的问题登记面（`docs/peer-handoff-epic.md` 或独立 design doc）里把 N1/N2 显式分开，
否则「R1 已合入」很容易被读成「多实例协同已解决」。

**注意 N2 的一个结构性约束**：R5′ 走的是**渠道**（钉钉会话），因此它天然要求
「云端能往某个本机会摄取的会话发消息」+「该会话对本机是 self 消息」。这两条决定了
控制通道的选择（§3），也决定了它的鉴权边界（回执 §7.3 补的风险）。

---

## 3. A2 —— 控制通道候选（回执 §9.2 已核实，本节只留结论与识别命令）

候选判据：`source.type = user`（1:1，不外泄机制字眼，满足 PI5）+ `send_policy = auto`
（控制轮次不需审批）+ **能被当前扫描循环发现**。

⚠️ **这个判据太宽，本文 v2 写时就错了，现更正**：实测命中 **14 个**订阅，其中 **8 个是真人单聊**
（同事），剩下才是机器人/通知类。照原判据去选验证通道，**很可能往同事会话里发验证消息**。
而且配置里**没有任何字段能区分真人与机器人 1:1** ⇒ 必须改为：

- **默认只允许自聊**（可机器判定：`source.target == 账号自身 userId`，取自 `cc-stand status --json` 的 `dws.self.userId`）；
- 其他 1:1 **一律默认禁止**，只能由人工判定为机器人/通知类后用白名单显式点名；
- **绝不得用真人会话做验证**（来文 §12 红线，本条是它的具体化）。

```bash
# 只读。列出全部 1:1+auto 候选并标出哪个是自聊（不要拿这个列表直接选验证通道）
python3 - <<'PY'
import yaml, pathlib, os, datetime, json, subprocess
d = yaml.safe_load((pathlib.Path.home()/'.cc-stand/config.yaml').read_text())
me = ((json.loads(subprocess.run(["cc-stand","status","--json"],capture_output=True,text=True).stdout)
       .get("dws") or {}).get("self") or {}).get("userId") or ""
base = pathlib.Path.home()/'.cc-stand/messages'
for s in d.get('subscriptions') or []:
    src = s.get('source') or {}
    if src.get('type') != 'user' or s.get('send_policy') != 'auto':
        continue
    f = base / f"{s['id']}.json"
    mt = datetime.datetime.fromtimestamp(os.path.getmtime(f)).strftime('%m-%d %H:%M') if f.exists() else 'n/a'
    ok = '✅自聊' if str(src.get('target')) == me else '⛔默认禁止'
    print(f"  {ok} trigger_scope={s.get('trigger_scope')} 最近摄取={mt}")
PY
```

**结论（证据已由回执 §9.2 逐条核实，不重述）**：

| 候选 | 用途 |
|---|---|
| **活跃的 1:1 机器人通知订阅** | ✅ **可做第二验证通道**，但**必须人工先判定它是机器人而非同事**，再显式白名单点名（见上方⚠） |
| **账号自聊订阅**（target = 账号自身 userId、ROLE=global、`trigger_scope=all`、`auto`） | ✅ **唯一默认允许的验证通道**。⚠️ 但它 **29 天无新消息被摄取**；历史证明自发消息能被摄取（传输前提成立），而「休眠 1:1 会话里的自发消息能否被当前扫描循环发现」**只读证据无法回答** ⇒ R5′ 最大的未验证风险（登记为 **F9**） |
| 群类订阅 | ❌ 不可用：群内可见，违 PI5 |

### 3.1 已双方收敛的方法论教训（记下以免重踏）

**message 文件 mtime 与 `last_active_at` 的语义是「最近一次摄取到新消息」，不是「最近一次被扫描」**
（回执 §9.2 已从 `subscriptionLastActiveAt` / `LastActiveAtBySubscription` 的实现核实）。
因此既不能据 mtime 断言「订阅已脱离扫描集」（`cursors` 表有它的行），也不能据
`last_active_at` 断言「新的自发消息一定会被发现」（自己发给自己未必产生 unread 信号）。

这与回执 §7.1 的教训同源：**读到一个值，先确认它的语义，再拿它当证据。**
两条合起来可以下沉为一条通用自检：*状态码、时间戳、计数都是「某个特定问题的答案」，
拿它回答另一个问题就是误判。*

---

## 4. A3 —— R5′ 的 L3 验证规程 v2（需 owner 放行）

来文 §12 的规程只测一个通道、一种发送方式。按 §3 的实测与回执 §7.3 补的风险，改为：

### 4.1 前置（只读确认，执行前必须重跑）

| 检查 | 命令 | 期望 |
|---|---|---|
| 无在飞轮次 | `/api/inbox` 统计 `processing`/`queued` | **0**（否则撞 `hasActiveStandardProxyTurn` 的 403） |
| daemon 与 binary 未变 | `lsof -nP -iTCP:8420 -sTCP:LISTEN` + `ls -la <binary>` | pid 36731 / 09-04 20:04 |
| 扫描节奏 | `runtime.listen_interval` / `message_process_delay` | 30s / 0s ⇒ 期望捡起延迟 ≤ ~60s |

18:12 实测：在飞轮次 **0**、daemon **未变**、探测 `/api/notify` 返回 **400 而非 403**（无活动轮次拦截）⇒ **窗口是干净的**。

### 4.2 动作矩阵（2 通道 × 2 发送方式 = 4 次，每次一条）

| | **人工手打**（owner 在钉钉客户端输入） | **经 DWS 以账号身份发送**（= 云端真实会走的路径） |
|---|---|---|
| **活跃 1:1 机器人订阅** | A1：证明命令路径本身通 | A2：**最关键**——证明「非人类发送方发出的 self 消息」也能触发 |
| **账号自聊订阅** | B1：证明正统控制入口活着 | B2：证明云端能用正统入口 |

指令体（四次相同，逐字）：

```
/cc-stand 这是一次通道连通性验证。请只在本会话回复以下内容，不要向任何其他会话发送消息、不要建待办、不要贴表情：①你收到的指令原文 ②你所在的订阅 id ③一个本机只读探针结果（只回答「存在」或「不存在」）。
```

> ⚠️ `dws chat message send` 的帮助文本明写「**该接口会真实发送消息到目标会话，不可用于测试或
> 试探性调用**」。A2/B2 是真实外发（尽管目标只有账号本人可见），**必须 owner 逐次显式放行**。
> 建议**先跑 A1/B1（人工手打，零自动化风险）**，通了再决定要不要跑 A2/B2。

### 4.3 验收判据（全部只读）

1. `state.db` 的 `inbox` 出现该订阅一条新 proactive 轮次，且 `decision.reasoning` **不含**
   `pre-round: 本人已回复`；
2. 该会话内出现一条含 ①②③ 的回复（`auto` 档应自动发出）；
3. 记录**发送到被捡起的延迟**；超过 ~120s 未捡起 ⇒ 判「该通道不被当前扫描循环发现」，
   登记为 R5′ 的失败模式 **F9**，并在 §3 的表里把该候选标为不可用；
4. **负向判据（把回执 §7.3 的风险变成可测项）**：`msg.IsSelf` 是唯一门禁 ⇒
   **对方（非账号本人）发送的 `/cc-stand …` 必须不触发**。这条不必真发消息验证
   （`bridge/engine.go:4432` 的 `if msg.IsSelf` 已是确定性证据 + usage 文档明写
   「对方发送…不触发」），但必须写进 R5′ 的能力边界：
   **能驱动本机的主体 = 任何能以该账号身份发消息者**，即云端实例 + 任何持有该账号
   DWS 凭据的进程。这不是「无鉴权的开放控制面」（渠道本身受钉钉身份保护），
   但**它把「持有账号凭据」等同于「持有本机 cc-stand 的轮次派发权」**，
   在 R0 未处置、且存在第二个同身份消费方的当下，这个等价关系必须显式接受。

### 4.4 排序建议

**R5′ 验证应在 R0-A 滚动之前跑**：① 它不依赖 R1/R0（`parseCCStandDingTalkCommand` 分支在
HEAD 与生产 binary 上都存在，已核 HEAD 命中 2 处）；② R0-A 要停/起 daemon，之后立刻测
会把「通道是否通」与「滚动是否引入回归」两个变量混在一起。**先测 R5′、再滚 R0-A、
滚完复测一次 B2**，是变量最少的顺序。

---

## 5. 对回执新增发现的确认（无补充要求）

| 回执条目 | 我们的确认 |
|---|---|
| §9.1 F1 已自行更正在前（`2d364eb19` 的 §0 表 / §1.3 / §3.3 + §7.1） | ✅ 确认。两边独立得出同一结论、判据一致（看 `Content-Type` 与 body 形状）。**无需再动** |
| §9.2 F2 新增事实逐条核实成立（命令文法 / 串行闸 `bridge/server.go:2454,2478` / 自聊通道休眠 / `last_active_at` 语义），N1・N2 区分被接受 | ✅ 确认。其「不采信无法核实的 owner 意图声明」是**正确纪律**，本文 §2 已补上可归属证据 |
| §9.3 F3 登记为 owner 裁决，两方向依据已写进 `docs/owner-reply-skip-design.md` fail 规则节 | ✅ 确认，且**本文 §1 已撤回我们的方向建议** ⇒ owner 只需确认现有方向，不需二选一 |
| §3.3 `bridge/a2a.go:211` `a2aBearerGuard(token, next)` 在 `token == ""` 时直接 `return next` ⇒ 未配 token 即无鉴权 | ✅ 认同，且这是**比来文 PI7 更具体的缺口**。支持回执的两条建议：R5 验收含「token 非空」、空 token 分支改为拒绝启动或强制只绑回环 + 告警 |
| §7.3 R5′ 无鉴权、无类型契约 ⇒ 有从「过渡通道」变成「事实控制面」的风险；建议采用前把取舍写进 `docs/peer-handoff-epic.md` | ✅ 认同。§4.3 第 4 条把它转成了可测判据与明确的能力边界表述，供该文档直接引用 |
| §1.4-1 生产 daemon **不受 launchd 托管**（PPID=1、无 plist）⇒ R0-A **不能写成 `make restart`**；且 binary 放在 `/tmp` 本身是部署偏差 | ✅ 认同，且这条对 R0-A 是**执行级阻塞信息**：来文 §3.4 的 R0-A 应据此改写（我们不改对端文档，只登记） |
| §1.4-2 带版本戳的 HEAD CLI 对该 server 的构建配对检查抓不到这次漂移 | ✅ 认同 —— 这正是来文 PI0/F8 的实例。建议把「运行时 binary 构建戳必须与仓库 HEAD 可比对」做成 `doctor` 的一条硬检查 |
| §3.2 R1 fail 方向落成 `originOwnerHuman` 并说明只在「平台没给信号」时生效 | ✅ 接受，见 §1 撤回 |
| §8 R0-A 执行规程（前置已备、待 owner「go」） | ✅ 无异议；仅建议按 §4.4 把 R5′ 验证排在滚动之前 |

---

## 6. 复核纪律

- 行号会漂移，**以符号名为准**：`parseCCStandDingTalkCommand`、`startProactiveForSubscription`、
  `enqueueMessage`、`agentSentFromRaw`、`aiSendFlagKeys`、`unknownAgentSentOrigin`、
  `classifyOutboundOrigin`、`a2aBearerGuard`、`newA2AExecutor`。
- §3 的时间字段是**时变量**且语义为「最近摄取到新消息」，验证前必须重测，**不要采信本文数字**，
  也不要据它反推「订阅是否在扫描集内」。
- §4.1 的窗口判据是**时变量**，每次执行前重跑。
- §4.2 属 **L3**（真实轮次 + 真实钉钉写入 + 云端也在监听同一会话），**未获 owner 逐次显式放行不得执行**。
- 本文不含私聊正文、成员姓名、工号、订阅 id 明文、数字员工 userId 明文与内部鉴权 header 名。
