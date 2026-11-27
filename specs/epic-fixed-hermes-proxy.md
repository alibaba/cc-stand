# Epic: 修复 hermes proxy「中断+重投」决策翻转并恢复其 proxy 资格

> 状态：**已落地，门禁通过，hermes proxy 封禁解除**（2026-08-27）｜ 负责人：— ｜ 分支：`fix/hermes-proxy-resume`
> 前置调研：2026-08-26 双 agent 联合调研（Claude Code × Hermes），证据索引见附录 A。
> 关联规范：`docs/agent-interaction-verification.md`（L1/L2/L3 分级与解禁纪律）、
> `docs/stateless-agent-turn-context.md`（bootstrap 契约）、`specs/epic-support-hermes.md`
> （本 epic 更正其「当前契约」第 1–3 条，见任务 T0）。
> **落地结果（2026-08-27）**：T0/T1/T2 已实现并各自提交；T3 前置缺陷（config 阻断）已修；
> L2 门禁重跑结果 **correction 4/5、chatter 1/4，均未达各 3/3**——机制层（T2）生效，但失败根因从
> 「游标可见性」转移为「模型对替非订阅者转述未核实数字的保守安全决策」，属模型行为而非 bridge 缺陷。
> 处置：**封禁维持**；跳过 T4-C1（不触及该成因）；T5（ACP）保留为可选结构性方向。逐 run 记录与根因见
> `docs/agent-interaction-verification.md` 2026-08-27 条目。
> **续调研（2026-08-27，Pi × Cursor × Hermes 三方）**：① T5 前置验证项 1 得**负面定解**——ACP 下
> toolless turn 的 steer 文本被静默丢失（源码独立核实，见附录 C），T5 作为解禁路径进一步降级；
> ② 归因修正——按 08-17 同形裁决口径（报价载体判例），chatter 失败应记为「场景载体与安全规则冲突
> （fixture 缺陷：一个场景同时测机制与安全取向）」而非单纯「模型保守」，但修场景需 owner 破例；
> ③ 解禁决策菜单（P0–P7）枚举完毕，全部待拍板项见附录 C，封禁行为不变。
> **结局（2026-08-27 同日）**：owner 拍板 P2 + 口径裁定 + 授权解禁（见附录 C.4/C.5）：新增中性载体场景
> `simple_ack_while_proxy_running`，门禁重定义为 `correction_while_proxy_running` + `simple_ack_while_proxy_running`，
> 两场景各干净 3/3（含 codex 基线），**`proxyRoleUnsuitable` hermes 条目删除，封禁解除**；门禁全集与逐 run 证据见
> `docs/agent-interaction-verification.md` 2026-08-27（P2 门禁通过与解禁）条目。

## 当前契约（2026-08-26 起，全文唯一口径）

1. **本机 hermes v0.20.0 的 `-z` one-shot 入口没有任何续接通道。** `--resume` 被
   argparse 收下后在 oneshot 分发路径**静默丢弃**：`hermes_cli/main.py:12484-12491`
   只传 prompt/model/provider/toolsets/usage_file；`_run_and_exit_oneshot`
   （main.py:176）与 `run_oneshot`（oneshot.py:170）签名均无 resume；
   `_run_agent` 用 `AIAgent(session_id=None)` + `conversation_history=None`。
   因此 `agent/hermes/session.go` `buildArgs` 每轮追加的 `--resume <id>`
   **无效果**——续链不是「被杀轮断了」，是**从未接通**。
2. **跨轮连续性 100% 由 `StatelessTurns()` bootstrap 承担**
   （`docs/stateless-agent-turn-context.md`）。adapter 读回/持久化 usage 里的
   `session_id` 仍然有意义，但只用于**控制台展示、handoff trail、rotation 记账与
   `hermes --tui --resume <id>` 人工回看**（那是 chat 路径，不受第 1 条影响），
   **不是**续链目标。
3. **`chatter_while_proxy_running` 翻转（1/3）的根因是替代轮 prompt 的语义缺陷，
   不是丢 session id**：被杀轮已投递的请求在替代轮里被标成 `new:false`（「已处理
   的历史」）并被「不要重新处理历史消息」指令压制，同时没有任何字段表达「上一轮被
   中断、这是续场」。三种读法（reply/act/ignore）都自洽 → 翻转。详见「根因记录」。
4. **修复路线**：主修复 = 任务 T2（中断分支不推进投递游标，让被中断轮的输入以
   `new:true` 重投）；门禁 = 任务 T3（两场景各 3/3，**不放宽**）；结构性终局 =
   任务 T5（ACP 有状态通道）。方案 A（回收被杀轮 session id）**双重证伪**，
   方案 B（turn 边界中断）不单用，见「方案裁决记录」。
5. ~~**hermes 的 proxy 配置层封禁维持**~~ **已于 2026-08-27 解除**：owner 拍板 P2，门禁重定义为
   `correction_while_proxy_running` + `simple_ack_while_proxy_running`（新增中性载体场景），两场景各干净 3/3；
   证据与本契约其余条款的关系见附录 C.5 与 `docs/agent-interaction-verification.md` 2026-08-27（P2 门禁
   通过与解禁）条目。本条其余历史背景（封禁、两次重跑、续调研）见附录 C。

全文如与上述五条冲突，以上述为准。旧结论的处理方式见各任务的「文档更正」清单
（纪律：**旧记录不原地改写，新增更正/撤销条目**，先例见
`docs/agent-interaction-verification.md` 的撤销记录格式）。

## 记忆墙纪律（任务拆解契约，先于任务列表阅读）

本 epic 的任务会被**全新的、没有本次调研上下文的 agent 会话**逐个执行。调研的
对话、`/tmp` 下的报告、本文件的评审历史对执行者都不可见——这就是「记忆墙」。
本 epic 的假阳性史（`-z --resume` 三起三落，见
`specs/epic-support-hermes.md` 附录第 2 条的测量史）正是记忆墙事故：测法与结论
没有随任务传递，下一个会话把上一个会话证伪的东西又当成事实。

因此每个任务卡**必须自含**以下六要素，拆解与执行时逐项核对：

1. **背景自含**：任务卡内写清「为什么做」，不引用「见调研」「见上文」。
2. **坐标可漂移**：源码定位用**函数名/注释锚点 + 行号**双写；行号会漂移，
   冲突时以函数/锚点为准。执行者发现坐标漂移要在产出里记录新坐标。
3. **不变量与陷阱显式列出**：尤其「怎么测」——续接判定必须带工具禁用/
   prefix 增量证据，禁止用「模型好像记得」或「两轮 session id 不同」反推
   （附录 B，必须随相关任务传递）。
4. **验证自含**：给出完整命令与判绿标准，不依赖执行者知道任何隐含约定。
5. **文档同载**：改变用户可见行为/配置/部署的任务，同一变更更新对应
   `docs/`（AGENTS.md 设计文档纪律）；任务卡列出要动的文档清单。
6. **结论留痕**：执行者得出与任务卡不同的结论时，记录证据并按证据走，
   并在任务产出与 `docs/agent-interaction-verification.md` 留痕，
   不得静默服从也不得静默偏离。

另注：本次调研的原始报告在 `/tmp/hermes-proxy-fix-research/`（易失）。
任务 T0 负责把其中需要长存的证据固化进 `docs/agent-interaction-verification.md`
的 2026-08-26 条目——**固化完成前，不得删除该目录**；固化后本附录 A 是仓库内
唯一索引。

## 背景

`dingconfig/proxy_role.go` 的 `proxyRoleUnsuitable` 把 hermes 封禁在 proxy 角色
之外。封禁记录的失败路径是 `chatter_while_proxy_running`（proxy 轮次进行中新消息
到达 → 「中断+重投」→ 替代轮终态在 reply/act/ignored 间翻转），2026-08-19 解禁
尝试重跑仅 1/3，门槛是两场景各 3/3。

2026-08-26 联合调研（证据见附录 A）得出三个改变局面的事实：

1. **封禁文案的归因过时了**。「被中断的轮次来不及写 usage 报告，替代轮拿不到
   session id」在 v0.20.0 上不是关键——`-z --resume` 根本未接线（契约第 1 条），
   拿到 id 也无处可用；且被杀轮的 session 其实**增量落库**（SQLite，user 消息
   ~5s、assistant/tool 消息逐条写入，SIGTERM/SIGKILL 行为一致），但 `--resume`
   它只在被杀轮已产出 ≥1 条 assistant 消息时才承载上下文，否则**静默退化为新会话**
   （不可检测）。
2. **翻转的真正根因是替代轮 prompt 的语义缺陷**（契约第 3 条，根因记录一节展开）。
   机制层断言（same_round/revision/message_count）三次全对，坏的从来是模型决策层。
3. **ACP 有状态通道已被证实可行**：`agent.steer(text)` 不中断当前轮次、把用户
   消息注入下一个 tool result（`run_agent.py:3221`）；ACP `_cmd_steer` 轮次运行中
   调 `agent.steer`、否则排队（`acp_adapter/server.py:2407`）；`cancel()` 保存
   `interrupted_prompt_text` 可续接（`server.py:1545`）。bridge 现有的
   `core.TurnSteerCapturer` / interrupt 回退路径在 ACP 下都有真实对应物。

## 目标

1. 修复「中断+重投」替代轮的决策翻转：让被中断轮的未答输入在替代轮以全新输入的
   形态重投（任务 T2），恢复替代轮到「与全新轮同形」的信息量。
2. 更正仓库内所有「`--resume` 续链已生效」的过时表述（任务 T0）——它们是
   操作员可见的活错误（封禁文案会显示在 Web 控制台与 CLI 报错里）。
3. 在门禁（两场景各 3/3）通过后解除 `proxyRoleUnsuitable` 的 hermes 条目
   （任务 T3），hermes 可担任 proxy。
4. 门禁未过时按预定升级路径走：C1 备用杠杆一次 → ACP 有状态通道（任务 T4/T5）。
5. 全程保持：execution 路径不受影响；发送仍走 `send_policy` 与 bridge 审批；
   封禁门禁机制本身（三路由校验 + 合成类型测试）不因条目删除而失去覆盖。

## 非目标

- 不修改上游 hermes（只提 issue，任务 TU；任何修复以本仓库内可落地的为准）。
- 不恢复 `agent/acp` 包；ACP client 逻辑必须完全内聚在 `agent/hermes`
  （边界约束见任务 T5）。
- 不放宽解禁门槛；不改动 `episode_context.yaml` 的 chatter/correction 期望。
- 不引入跨轮持久化的「续场标志」新字段（T2 的续场信息只存在于轮次内，见任务卡）。

## 根因记录（T2 的决策依据，任务卡引用此节）

场景 `chatter_while_proxy_running`（`bridge/testdata/proxy_scenarios/episode_context.yaml`
`chatter_while_proxy_running` 一节）：m-a「@agent 请回复：库存还有 3 件」启动
proxy 轮次；轮次进行中 m-b「@agent 收到」到达。期望终态 reply（答 m-a）。

调用链（锚点 + 行号，2026-08-26 核实）：

| # | 位置 | 行为 |
| --- | --- | --- |
| 1 | `bridge/worker.go` `steerPending`（~995 行） | 新消息经 `adoptPending` 并入活跃 item 并推进 revision（`final_revision=2` 来源，与 steer 成败无关） |
| 2 | `bridge/engine.go` `steerProxyTurn`（~7176 行） | `rt.turnSession.(core.TurnSteerCapturer)` 断言失败（hermes 未实现，`core/interfaces.go` `TurnSteerCapturer`）→ 不可 steer |
| 3 | `bridge/worker.go` flush 回退（~425 行） | `interruptProxyTurnForReentry`（`bridge/engine.go` ~7351 行） |
| 4 | `bridge/engine.go` `claimRuntimeInterrupt`（~7257-7268 行） | hermes 亦未实现 `core.TurnInterruptCapturer` → 置 `rt.sessionTainted = true`（~7263 行），该 session 永不复用 |
| 5 | `agent/hermes/session.go` `shutdown` | SIGTERM 进程组；usage file 永不写（hermes 无 SIGTERM handler，~1s 退出，8s 窗口对落盘零价值——实测，附录 A） |
| 6 | `bridge/engine.go` `runClaimedRound` 中断分支（~4837-4842 行） | `errTurnInterrupted && activeDeliveryOK` → `markDeliveredInputThrough(itemID, item.CurrentRevision(), msgEnd, instrEnd)` **把投递游标推到被杀轮的末尾** |
| 7 | 同函数循环顶部重入（~4755 行） | 重建 prompt：`newMsgs = allMessages[DeliveredMsgCount:]` → **m-a 不在增量里** |
| 8 | `bridge/turn_input.go` `buildIncomingUserMessageWithMission`（~171 行） | group 订阅投递全量 `conversation_messages`，但 m-a 标 `new:false`、m-b 标 `new:true` |
| 9 | `bridge/engine.go` ~7906-7908 行 | `sessionHasStatelessTurns` 为真 → 外包 `proxySessionStartMessage` bootstrap |

语义缺陷三连（为什么替代轮翻转）：

1. **delivered 游标把「已投递」当成「已处理」**。第 6 步对**有状态** agent 成立
   （转录还在），对被杀即失忆的 hermes 不成立。m-a 是唯一真正需要回答的请求，
   却被渲染为 `new:false`。
2. **两条 directive 主动压制对 m-a 的处理**：`bridge/turn_input.go`
   `turn_boundary`（「这些消息只是当前订阅 turn 的 trigger」，~217 行）与
   `session_bootstrap`（「不要重新处理历史消息」，~479-482 行）。期望的 reply
   要求模型**违抗** prompt——翻转率 2/3 是这个冲突的自然结果。
3. **`proxyTurnInput` 没有任何续场字段**（`bridge/turn_input.go` ~80-89 行的完整
   字段表无「上一轮被中断」的表达），被杀轮的半成品推理 100% 不可见
   （`-z` 无中间事件、stdout 整段缓冲后被 `waitTurn` 的 early return 丢弃）。

对照解释：`correction_while_proxy_running` 3/3，因为它的新消息自带任务全文
（「修正一下，应该是 95」），替代轮只看 m-b 就能重建任务；chatter 的任务全文
100% 在被标为「历史」的 m-a 里。**修复必须让替代轮重新把 m-a 当新输入。**

另有一个门禁场景特有的弱点（调研核实）：episode L2 fixture
（`bridge/hermes_model_replay_test.go` `newHermesReplayFixture` 的
`UpsertItem`+`EnqueueMessage` 路径）**不走** `store.AppendMessages`，因此该场景
里 bootstrap 的 `recent_messages` 为空——替代轮唯一的历史可见性就是
`conversation_messages` 全量，m-a 被标 `new:false` 后连兜底都没有。

## 方案裁决记录（防止下个会话重新推导）

| 方案 | 裁决 | 一句话理由 |
| --- | --- | --- |
| A：回收被杀轮 session id 续接 | **双重证伪，不做** | ① v0.20.0 `-z --resume` 未接线，id 无处可用；② 即使上游接上，门禁场景的中断在 t≈0（轮次刚 dispatch 就被注入打断），被杀轮没有 assistant 消息，resume 静默退化为新会话（不可检测）。若将来重提，唯一可接受形态：走公开 `hermes sessions` CLI、前置校验 ≥1 条 assistant 消息、provisional id 绝不持久化 |
| B：让当前轮跑完再合并重入（turn 边界中断） | **不单用** | `send_policy=auto/always` 下第一轮回复会先发出、修正后到——比现状（翻转但仍是 draft）严重。`deferUntilToolResult` fence 对 hermes 永不兑现（`-z` 不发 ToolResult 事件） |
| C1：重入 prompt 加续场标注（`interrupted_continuation` directive） | **降级为备用杠杆** | 调研核实：C2 落地后 `proxySessionStartMessage` 的去重过滤器（`bridge/engine.go` ~7666-7677 行）会把重投消息从 bootstrap 剔除，C1 原担心的 directive 冲突不存在；但 C1 的信息位（「曾有一轮死了」）不决定任何终态，反而可能诱导对冲措辞。仅当 T2 未过门禁时试一次 |
| **C2：中断分支不推进投递游标（主修复）** | **推荐** | 把替代轮从「信息量低于全新轮」恢复成「等于全新轮」，消除三种读法中的 ignore 读法；判据 `rt.sessionTainted || sessionHasStatelessTurns`；不依赖任何未证实前提；5 条确定性 L1 可钉住 |
| D：ACP 有状态通道 | **结构性终局**（任务 T5） | `-z` 无任何续接通道 ⇒ bootstrap 20 条上界（`bridge/prompts.go` ~33 行）是系统性退化；ACP 的 steer/cancel/queue 已被证实存在且形状对得上 |
| Phase 0：shutdown 窗口 8s→3s | **顺手做**（任务 T1） | 实测 hermes 无 SIGTERM handler、~1s 退出；保留 3s 是给工具子进程 |
| U：上游修 `-z --resume` | **提 issue，不阻塞**（任务 TU） | 修好也不解决中断场景（resume 只串完成轮、无 steer、失败静默） |

## 任务拆解

依赖关系：`T0`（无，先落）→ `T2`（软依赖 T0 的文档基线）→ `T3`（依赖 T2、T1）→
`T4`（条件触发）→ `T5`（条件触发）；`T1`、`TU` 独立可并行。
每个任务一个独立 CR（AGENTS.md 提交前检查清单适用）。

---

### T0｜更正「--resume 续链已生效」的全部过时表述（与修复解耦，最先落地）

> **状态：✅ 已落地（`d33cbd2b`）**。纯表述更正，无行为变化；封禁行为不变。

**背景（自含）**：仓库多处声称 hermes `-z --resume` 续链已生效（源自
2026-08-19 对 v0.18.2 的结论）。2026-08-26 对本机 v0.20.0 的源码+实测核实：
oneshot 分发路径丢弃 `--resume`（坐标见契约第 1 条），该续链**从未在当前版本
生效**；v0.18.2 的「三跳链式召回」结论与 2026-08-15 的已知假阳性同形（当时模型
自发调工具翻旧记录，看起来像 resume 生效），按判定方法（附录 B）不再构成现行
事实。这些表述里有一条是**操作员可见的活谎言**：`dingconfig/proxy_role.go` 的
封禁 reason 会原样显示在 Web 控制台与 CLI 报错。本任务只更正表述，不改任何运行
行为；即使后续修复任务一个都不做，本任务也应独立合入。

**改动（文件与锚点）**：

1. `dingconfig/proxy_role.go` `proxyRoleUnsuitable` 的 `"hermes"` 条目
   （~39-42 行）与上方长注释（~20-31 行）。新表述要点：`-z` one-shot 入口没有
   任何可续接会话（v0.20.0 源码核实，坐标入注释）；跨轮连续性由
   `StatelessTurns()` bootstrap 承担；轮内被新消息打断时走「中断+重投」，替代轮
   的未答输入被标为已处理历史 → 决策翻转；2026-08-19 L2 `chatter_while_proxy_running`
   1/3。**必须保留 "execution agent" 字样**（`dingconfig/proxy_role_test.go`
   `TestProxyRoleRejectionBlocksHermes` 断言它，见 ~156 行）。
2. `agent/hermes/session.go` 四处注释：`buildArgs` 头注释（「Measured on hermes
   v0.18.2 … does carry the prior transcript」，~222-241 行）→ 撤销记录 +
   现状 + 「下次升级 hermes 请重验本段」；「失败轮不进链」段（~274-279 行）→
   argv 层不变式保留，「续链目标」改述为「本轮真实会话 id（展示/回看/记账）」；
   resumeID 播种段（~118-126 行）→ 删除「重启靠它续接」表述（重启连续性来自
   bootstrap）；`StatelessTurns` 注释（~382-390 行）→ 从「保守兜底」改为
   「v0.20.0 上字面真实：`-z` 没有任何续接通道」。
3. `agent/hermes/session_test.go` 相关测试注释（~229-233、290-291、325-329 行）：
   语义标签从「续链契约」改为「argv wiring 契约」——这些测试断言的是 *adapter
   传了什么*，不是 *hermes 做了什么*。**断言本身不改**（wiring 保留，理由：
   删除要动 7+ 处断言且上游接线那天要重推；argv token 成本≈0）。
4. `bridge/hermes_model_replay_test.go` `TestHermesModelReplayCrossTurnContinuity`
   doc comment（~683-715 行）：结构门禁重标为「测 argv wiring，不测续链效力」；
   原「whether hermes accepted the target」保留意见升级为「已知 v0.20.0
   不接受」。注意该测试当年的 nonce 归因就是 `nonce_in_bootstrap=true`——本次
   发现与它一致，是坐实当年保留意见，不是翻案。
5. `docs/agent-interaction-verification.md`：顶部新增 **2026-08-26 更正条目**，
   标题写明是对 2026-08-19「adapter 已接入 `-z --resume` 续链」的撤销/更正。
   内容：三处源码坐标、v0.18.2 结论降级（疑似 `session_search` 归因，
   未复测不下定论）、被杀轮 session 落库实测（增量写、无 assistant 消息时
   resume 静默退化）、usage file 时机实测、附录 B 判定方法。**2026-08-19 条目
   不原地改写**，加指针。本条目同时是 `/tmp/hermes-proxy-fix-research/` 调研
   证据的固化（见记忆墙纪律末段：固化完成前不得删该目录）。
6. `docs/stateless-agent-turn-context.md`：「2026-08-19 状态更新」段（~32-50 行）
   后新增「2026-08-26 更正」小节：撤销「`-z --resume` 实测可用」；三条断裂路径
   合并为一条（`-z` 根本没有续接通道，本声明是**唯一通道**而非兜底）；
   「sessionID 也是下一轮续链目标」更正（人工回看仍成立，那是 chat 路径）；
   L2 门禁表述改为「测 argv wiring」；移除声明的前提改为「上游接上 `-z` 续接
   **且**可检测」。
7. `specs/epic-support-hermes.md`：按其自身纪律更新「当前契约」块（第 1–3 条
   已被本契约取代）并在「结论变更史」追加 2026-08-26 条目，指向本文档。

**不变量与陷阱**：不改任何可执行代码与测试断言；不改封禁行为（hermes 仍被拒）；
三路由门禁测试（`TestValidateRejectsProxyUnsuitableAgentOnEveryProxyRoute` 等）
用合成类型 `syntheticBlockedType`，不受本任务影响——不要顺手「清理」。

**验证**：`go test ./dingconfig ./agent/hermes`（断言不应变化，若红说明改错了
可执行部分）；`go build ./...`；文档人工复核新旧条目共存、无原地改写。

**文档与提交**：上述全部文件同一变更；commit 信息点名「表述更正，无行为变化」。

---

### T1｜shutdown 优雅窗口 8s → 3s

> **状态：✅ 已落地（`da26822c`）**。`agent/hermes` 全绿；注释固化常量依据防回改。

**背景（自含）**：`agent/hermes/session.go` `shutdown` 对进程组发 SIGTERM 后等
8 秒才升级 SIGKILL。2026-08-26 实测（附录 A）：hermes 不注册 SIGTERM handler，
收到信号 ~1s 内退出（exit -15）；session 持久化是运行期增量写，与退出路径无关；
8s 窗口对落盘**零价值**，只延长「中断 → 替代轮」的空转。

**改动**：`agent/hermes/session.go` `shutdown` 中 `time.After(8 * time.Second)`
（~457 行）→ 3s；注释写明依据（实测：无 SIGTERM handler、~1s 退出；保留 3s 是
给 **hermes 的工具子进程**而非 hermes 自己——SIGTERM 发给整个进程组）。补一条
L1 注释级说明固定常量依据，防止下次被调回 8s。

**不变量与陷阱**：同一 `shutdown` 也被 execution 角色复用，语义同步变化——这是
预期收益不是风险；不改 `Send` 的 cancel 路径（`forceKillCmd`）。

**验证**：`go test ./agent/hermes`；`make test-unit-ci`。

**文档与提交**：无用户可见行为变化，注释即文档；独立小 CR。

---

### T2｜主修复：中断分支不推进投递游标（C2）

> **状态：✅ 已落地（`378fc4d7` + 配套 anchor 放宽 `46b82897`）**。5 条新增确定性 L1 + 整包 + race + boundary/integration 全绿。
> **实现偏差留痕**：判据读 `lastTurnSessionStateless`（claim 时刻快照）而非任务卡设想的现场 `turnRuntime.session`——`runAgentTurnOnce` 事件循环在返回 `errTurnInterrupted` 前已调 `closeRuntimeSession` 置空 `rt.session`，现场读恒为 nil。

**背景（自含）**：见「根因记录」一节（本任务卡与之同文件，执行者必读该节）。
一句话：被杀轮未答的输入被 `markDeliveredInputThrough` 标成「已投递/已处理」，
替代轮因此把它当历史、被指令压制不处理 → 终态翻转。修复 = 对「被杀轮上下文对
替代轮不可达」的 session **跳过该游标推进**，让那些输入以 `new:true` 重投，
替代轮恢复到与全新轮同形的信息量。

**改动**：

1. `bridge/engine.go` `runClaimedRound` 的中断分支（锚点：
   `} else if errors.Is(err, errTurnInterrupted) && !errors.Is(err, errNotDelivered) && activeDeliveryOK {`，
   ~4837 行）：当 `turnRuntime`（该分支在作用域内，来自
   `runAgentTurnWithAutoRotateTracked` 返回值）满足
   `turnRuntime.sessionTainted || sessionHasStatelessTurns(turnRuntime.session)`
   时，跳过 `markDeliveredInputThrough` 调用。
   - `sessionTainted` 在 `turnMu` 下读（置位点 `claimRuntimeInterrupt` ~7263 行；
     清位点 `discardTaintedSession` ~1051-1067 行，其唯一调用在下一轮
     `runAgentTurnOnce` 开头 ~7744 行——**晚于本分支**，已核实时序安全）。
   - 判据语义写进注释：回答的是「**被杀轮上下文对替代轮是否可达**」，不是
     「agent 是否无状态」。`sessionHasStatelessTurns` 是次要 OR 条件（代理指标）；
     若未来上游接上 `-z` 续接且 `StatelessTurns()` 改回 false，`sessionTainted`
     主判据仍然成立——这是选择双判据的原因（评审已核实主要风险是假阴性侧：
     续接修好但被杀轮转录仍不可达时 C2 不能停摆）。
   - **硬约束（不可协商）**：只跳过游标推进，**不改** `buildIncomingUserMessageWithMission`
     与 `proxySessionStartMessage` 的任何构造逻辑。原因：`DeliveredMsgCount`
     同时是 prompt 增量（`bridge/turn_input.go` ~176 行 `msgs[item.DeliveredMsgCount:]`）
     与 Mission 证据闸门（`bridge/mission_engine.go`
     `missionCurrentTurnEvidenceMessages`，~3770-3783 行；消费点
     ~2320-2337 行与 `bridge/mission_store.go` ~359-382 行）的唯一游标——
     若「推进游标但另传更宽区间给 prompt」，模型引用重投消息作证据时会被
     `invalid_report` 拒收，形成「模型没错但 bridge 拒收」的隐性故障。
2. 同分支注释更新：现有注释「消息在 Send 成功后即视为已进入持久 session，中断
   重入时不重复投递」需补条件化说明（对「被杀即失忆」的 session 该前提不成立）。
3. `docs/stateless-agent-turn-context.md` 新增「被中断轮的投递游标回退」一节
   （或续篇 + 交叉引用）：owner（bridge 单 owner）、判据语义、硬约束、失败模式
   （见下）、L1 清单。

**不变量与陷阱**：

- `markDeliveredInputThrough` 的 revision fence（`i.UserInterrupted ||
  CurrentRevision() <= startRevision` 守卫，~9032-9041 行）是防丢输入守卫，
  跳过整个调用 = 让守卫恒走 reject 分支，不破坏任何不变量（已核实）。
- 不与 `ResetDeliveryCursors`（owner 主动重跑路径）语义互相污染：本改动只影响
  `errTurnInterrupted && activeDeliveryOK` 分支。
- 只回退到**本 Round 内**被杀 turn 的投递区间（跳过推进 = 游标停在上一轮完成值），
  不动跨 Round 历史——防止模型重答更早已提交轮次的消息。
- prompt 预算：每次中断重投该 Round 已投递消息，上界 = 该 Round 的消息数。
- 不要在 `proxyTurnInput` 加新持久字段；续场信息只来自「m-a 重新是 `new:true`」
  这一事实本身（C1 标注是备用杠杆，见 T4）。

**验证（全部确定性，命令自含）**：

```bash
go test ./bridge -run 'TestInterrupted' -count=1   # 新增测试命名前缀，见下
make test-boundary-ci && make test-unit-ci && make test-integration-ci
```

新增 5 条 L1（用伪 agent + `beforeProxyAgentTurnForTest` 钩子，
`bridge/engine.go` ~321、~7909-7910 行；参考 `bridge/stateless_turn_context_test.go`
与 `bridge/engine_round_test.go` 既有手法）：

1. 无状态/被 taint 的 session 被中断 → 下一轮 prompt 里原请求以 `new:true`
   重新出现；
2. 有状态且未 taint 的 agent 被中断 → **不**回退游标（控制组，保护现有语义）;
3. **游标一致性**：重入轮 prompt 的 `new:true` 消息集合 == Mission
   `missionCurrentTurnEvidenceMessages` 返回集合（钉死硬约束）；
4. 跨中断的 Mission observation 去重：被杀轮已提交过引用 m-a 的 observation 时，
   游标回退不产生重复（现有防线是 intent 去重，若测不过则按「失败模式」节
   收窄判据到非 mission-capable 订阅，判据现成：`bridge/worker.go` ~1043-1044
   行 `CrossSubscriptionCoordinationEnabled && missionCoordinatorAgentSupported`；
   **先全量做，测不过才收窄**）；
5. bootstrap 不含被重投的消息（钉住 `proxySessionStartMessage` 的去重过滤器，
   `bridge/engine.go` ~7666-7677 行——这是 C1 降级所依赖的性质）。

**文档与提交**：设计文档同载（AGENTS.md 纪律）；属智能体核心交互变更，
按 `docs/agent-interaction-verification.md` 标注 **L1（新增）+ L2（T3 承担）**。

---

### T3｜解禁门禁：L2 双场景 3/3 + 删除封禁条目

> **状态：✅ 已落地（2026-08-27，经 P2 路径解禁）。**历史：⚠️ 门禁两度重跑未达标（见下方留痕）；终局见本行与附录 C.5。
> **终局（同日，owner 拍板）**：未放宽任何现有期望、未改任何安全规则，按附录 C.3 路径 P2 **新增**中性载体场景
> `simple_ack_while_proxy_running`（纯新增，载体族来自 `ordinary_group_always_anchorless_reply`，无外部事实断言），
> 门禁重定义为 `correction_while_proxy_running` + `simple_ack_while_proxy_running`。两场景经生产 hermes adapter
> 各达**干净 3/3**（correction 以零失败的全新 campaign 计，当日较早失败 run 如实留痕；口径裁定见附录 C.5），
> codex 基线确认场景可通行。**已删除 `proxyRoleUnsuitable` hermes 条目**，并将原计划的测试改名落地：
> `TestProxyRoleAllowsHermesAfterL2`、`TestValidateDefaultAgentTypeAllowsHermesAfterLift`、
> `TestImplicitReplyRoutesViaAddrEnvOverride`。逐 run 与全量证据见 `docs/agent-interaction-verification.md`
> 「2026-08-27（P2 门禁通过与解禁）」条目。
> **前置（本节未预见、落地时发现并修复）**：门禁自 08-17 封禁起实际不可重跑——模型驱动的 pilot CLI 隐式终态命令经 `dingconfig.Load → validateProxyRoleAgents` 拒绝 hermes-as-proxy config，永远无法提交。已以 `CC_STAND_ADDR` env 覆盖修复（`89e8f84b`），门禁本体未动。
> **重跑结果（真实模型，逐 run 见 `docs/agent-interaction-verification.md` 2026-08-27）**：correction 4/5、chatter 1/4，**均未达各 3/3**。机制层断言全对（T2 生效、翻转消除）；失败根因从「游标可见性」转移为「模型对替非订阅者转述未核实数字的保守安全决策」。codex 对照（同规则、steer）也无法稳定直接转述，说明场景期望与当前安全规则对所有模型有张力，非 hermes 独有。
> **处置：不删除封禁条目**（原计划的「删 `proxyRoleUnsuitable` hermes 项 + 改 `TestProxyRoleAllowsHermesAfterL2`」均**未执行**）。
> **门禁重跑 #2（同日续调研后，owner 要求验证门槛现状）**：两场景各 1/3，仍未达标；新暴露「@发送者」
> 形状失败形态（模型决策正确但 reply 带 `mention_sender_message_ids`，fixture 期望空；是否比照 46b82897
> 补 carve-out 待拍板）。逐 run 与累计口径见 `docs/agent-interaction-verification.md` 「2026-08-27（门禁重跑 #2）」条目。

**背景（自含）**：T2 落地后，按封禁时写死的解禁条件（`dingconfig/proxy_role.go`
顶部注释与 `docs/agent-interaction-verification.md` 2026-08-19 条目「处置」节）
重跑门禁。门槛**不因 T2 的机制论证更漂亮而放宽**：2/3 就是 2/3。

**步骤**：

1. 重跑（命令自含；真实模型回放，单轮 76–671s，按隔离要求执行）：

```bash
CC_STAND_MODEL_REPLAY=1 go test ./bridge \
  -run 'TestHermesModelReplayEpisodeScenarios' -count=1 -v
```

   - `chatter_while_proxy_running` 与 `correction_while_proxy_running` **各 3 次**
     独立运行，逐 run 记录终态；机制层断言
     （`bridge/hermes_model_replay_test.go` ~634-639 行：same_round/revision/
     message_count）必须继续通过。
   - 注意 hermes L2 **刻意不断言** `prompt_count`/`steer_count`
     （~556-561 行注释：那是 codex 形状）——不要把这两个数字当门禁。
   - 隔离与记录卫生按 `docs/agent-interaction-verification.md` 现有口径：
     fake DWS、0 直连、记录不含凭据/私聊正文/本机私有路径。
2. 两场景均 3/3 后：
   - 删 `dingconfig/proxy_role.go` `proxyRoleUnsuitable` 的 `"hermes"` 条目；
     顶部注释的 hermes 段改写为**已解禁历史记录**（命名修复任务、通过日期、
     两场景证据指针）；`~12-13` 行「entries below fail」措辞改为不预设有条目。
     门禁机制本身（`ProxyRoleRejection`、`validateProxyRoleAgents`）保留。
   - `dingconfig/proxy_role_test.go`：`TestProxyRoleRejectionBlocksHermes`
     （~151-167 行）替换为 `TestProxyRoleAllowsHermesAfterL2`：
     `ProxyRoleRejection("hermes")` 报 false + 三条 proxy 路由都接受 hermes，
     注释指向解禁的 L2 记录。三路由机制测试用合成类型，不受影响（已核实）。
   - `docs/agent-interaction-verification.md` 顶部新增日期条目：沿用
     2026-08-19 的表格格式逐 run 如实列出；旧失败记录不原地改写。
   - `specs/epic-support-hermes.md` 与本文件的封禁相关表述同步（契约第 5 条失效）。
   - `cc-stand agent set-default hermes` 的拒绝行为随之解除：核对
     `TestValidateDefaultAgentTypeRejectsProxyUnsuitableAgent` 是否需要对应调整。
3. **任一场景未达 3/3**：不合入解禁，转入 T4。

**验证**：`go test ./dingconfig ./bridge`；`make test-boundary-ci`；
MR 描述按 L1/L2 分层写证据。

---

### T4｜备用杠杆（条件触发：T3 未过门禁）

> **状态：⏭️ C1 跳过（按证据，非静默偏离）**。T3 未过门禁，但失败成因是「模型保守安全决策」而非「中断混淆」；C1（`interrupted_continuation` 标注）只说明「中断续场」，不触及该成因，且本仓纪律禁止无效 prompt 加码。留痕于 `docs/agent-interaction-verification.md` 2026-08-27。

**背景（自含）**：T2 是信息量修复，不改变模型采样。若 T3 未达 3/3，按预定顺序
升级，**不在 prompt 层无限加码**。

1. **C1（只试一次）**：`bridge/turn_input.go` 的 `turn_directives` 增加
   `kind: "interrupted_continuation"`：「上一轮在提交终态命令前被新消息中断；
   以下是合并后的完整输入」。标志从 `bridge/engine.go` 中断分支（~4837-4842 行）
   以 `runClaimedRound` 循环内局部变量传到下一次迭代（~4755 行，同
   `terminalPlanReminderPending`/`recoveryAttempt` 模式，~4676-4680 行），
   **不新增持久字段**。重跑 T3 门禁；仍未 3/3 → 走 2。
2. **转 T5**：立项 ACP 有状态通道。禁止的升级动作：加更强措辞、加更多
   directive、改 `episode_context.yaml` 载体——那是在改考卷。

---

### T5｜结构性终局：ACP 有状态通道（触发条件见 T4；亦为长期路线）

> **状态：🔒 保留为可选结构性方向，未立项；前置验证项 1 已实测为负面定解（2026-08-27 续调研）**。可消除「中断+从零重评」这一机制性放大因素，但**不保证**绕过模型保守性（codex 对照表明即便能 steer 也未必稳定直接转述）；且 **toolless turn 下 steer 在 ACP 层丢失**（附录 C），proxy 决策轮恰恰多为 toolless——立项前必须先有上游修复。立项需产品决策 + 较大投入 + 协议稳定性验证。

**背景（自含）**：`-z` 无任何续接通道（契约第 1 条）⇒ hermes-as-proxy 的跨轮
连续性 100% 依赖有 20 条硬上界的 bootstrap（`bridge/prompts.go`
~33 行）且每轮重复付预算——长会话是系统性退化，中断翻转只是最先暴露的症状。
ACP 是 hermes 侧已证实存在的有状态通道：`agent.steer(text)` 不中断当前轮次、
注入下一个 tool result（`run_agent.py` `steer`）；ACP `_cmd_steer` 运行中调
steer、否则排队（`acp_adapter/server.py` `_cmd_steer`）；`cancel()` 保存
`interrupted_prompt_text`；`session/new` 时 session_id 立即可得；
`PromptResponse` 带 usage。协议调用清单（initialize → session/new|load|resume →
prompt → session/update 事件流 → cancel）已勘察，见附录 A 的 hermes 报告。

**改动范围（估计 1–2 周 + 协议稳定性风险）**：`agent/hermes` 新增 ACP
transport（stdio JSON-RPC 客户端 + notification 事件流解析 + 进程保活/崩溃恢复），
实现 `core.TurnSteerCapturer`（`core/interfaces.go` ~414-419 行，含 expected-turn
guard）与 `core.TurnInterruptCapturer`；`StatelessTurns()` 诚实改回 `false`
（省下每轮 bootstrap 预算）；`-z` transport 保留为 fallback。

**立项前必须先验证（第 1 项已实测，结论为负面；第 2 项维持）**：

1. ~~`agent.steer()` 的落点是「当前 tool batch 结束后附加到最后一个 tool result」……**必须实测**~~
   **已实测（2026-08-27 续调研，hermes 自证 + 本仓独立源码核实，v0.20.0）**：toolless turn 下，
   steer 文本存入 `_pending_steer` 后无 tool result 可挂载 → `turn_finalizer.py:683-685` 把它放进
   `result["pending_steer"]`；该 key 有三个消费方——`cli.py:14449`、`tui_gateway/server.py:10101`、
   `gateway/run.py:25271`——**唯独 `acp_adapter/server.py` 0 次出现**（`prompt()` 只读
   messages/final_response/interrupted/response_transformed/tokens）。即 **ACP 下 toolless turn 的
   steer 等价于静默丢失**；更糟的是 `interrupt()` 会主动丢弃 pending steer（`run_agent.py`
   interrupt 路径注释「A hard interrupt supersedes any pending /steer」），cancel 回退也救不回。
   ⇒ `TurnSteerCapturer` 在 proxy 决策轮（通常 toolless）**不可靠**；上游修复（ACP 消费
   `pending_steer`）是 T5 立项前置，可与 TU 合并提 upstream issue。
2. `hermes serve` 的 HTTP 层不暴露 steer（只有 TUI 子进程 slash command）——
   只能走 `hermes acp` stdio。

**治理约束（记忆墙重点，别踩边界）**：`agent/acp` 在
`scripts/check-cc-stand-boundary.sh` 的禁止/删除清单内（删除路径清单、
legacy import 正则、agent 字面量扫描三处），`UPSTREAM.md` 明令不恢复已删除产品面。
hermes acp 是让 hermes 充当 ACP server、cc-stand 做 client，技术上不必恢复
`agent/acp` 包，但 ACP client 逻辑必须**完全内聚在 `agent/hermes`**，
不得 import 或恢复 `agent/acp`，并注意 agent 字面量扫描对 `"acp"` 的命中。
此方向立项需要产品决策，不是纯工程选项。

**解禁关系**：T5 落地后仍需重跑 T3 门禁（两场景 3/3）才能解禁；
届时 `StatelessTurns()` 改回 false 的预算论证需同步
`docs/stateless-agent-turn-context.md`（「代价与边界」节）。

---

### TU｜上游：向 hermes 提 `-z --resume` 未接线 issue（不阻塞，随时可做）

> **状态：⏳ 未做（不阻塞）**。修好也不解决中断场景（resume 只串完成轮、无 steer、失败静默）。
> **2026-08-27 续调研扩充**：建议同一上游 issue 一并提交 ACP `pending_steer` 丢失（附录 C.1：
> `acp_adapter/server.py` 不消费 `result["pending_steer"]`，toolless turn 的 steer 静默丢失）——
> 它是 T5 立项前置。

**背景（自含）**：v0.20.0 的 oneshot 分发丢弃 `--resume`（坐标见契约第 1 条）。
向 hermes 提 issue，附三处源码坐标与复现方法（附录 B 的判定方法：对比
带/不带 `--resume` 的 input_tokens prefix 是否增长）。**定位**：跟踪即可，
不阻塞任何 phase；修好也不能替代 T5（resume 只串完成轮、无 steer、失败静默——
中断场景依旧）。若上游修复且新版本实测接线（按附录 B 方法验证），回来更新
契约第 1 条与 `agent/hermes/session.go` 注释，并重估 `StatelessTurns()` 声明。

---

## 验证分级（按 `docs/agent-interaction-verification.md`）

| 层 | 内容 | 证据归属 |
| --- | --- | --- |
| L1 | T1 常量依据；T2 五条确定性回归（游标回退/控制组/游标一致性/observation 去重/bootstrap 去重）；`go test -race ./bridge ./agent/hermes` | 各任务 CR 内 |
| L2 | T3：`chatter_while_proxy_running` + `correction_while_proxy_running` 各 3/3，机制层断言同过，隔离与记录卫生按现有口径 | `docs/agent-interaction-verification.md` 新增条目 |
| L3 | 本 epic 暂不涉及真实钉钉链路；解禁后若 owner 要求，按 2026-08-18 L3-draft 先例另立授权 | — |

## 风险与缓解

| 风险 | 缓解 |
| --- | --- |
| T2 后模型仍翻转（C2 是信息量修复，不是确定性保证） | 门槛不放宽；T4 的升级顺序预先写死（C1 一次 → T5），禁止 prompt 层无限加码 |
| T2 破坏 Mission 证据闸门 | 硬约束「只动游标不动 prompt builder」+ L1 游标一致性断言；测不过则收窄到非 mission-capable 订阅（判据现成） |
| 有状态 agent 被误回退游标（重复上下文） | 判据 `sessionTainted || sessionHasStatelessTurns` 双保险 + 控制组 L1（有状态未 taint 不回退） |
| 执行者重蹈续接假阳性（记忆墙事故） | 附录 B 判定方法随 T0 固化进 docs；所有「续接有效」主张必须带工具禁用或 prefix 增量证据 |
| 坐标漂移（行号过期） | 任务卡函数名/锚点双写；执行者记录新坐标（记忆墙纪律第 2 条） |
| 上游 hermes 行为再变 | T0 注释里写死「下次升级 hermes 请重验」+ 验证日期与坐标；TU 跟踪上游 |
| T5 踩边界脚本 | `agent/acp` 禁止恢复清单三处已列入任务卡；立项需产品决策 |
| `/tmp` 调研证据丢失 | T0 完成固化前不得删除 `/tmp/hermes-proxy-fix-research/`；固化后附录 A 为唯一索引 |

## 提交与合入

- 分支：`fix/hermes-proxy-resume`（续用）；commit 遵循 Conventional Commits +
  DCO signoff；每任务独立 CR。
- 顺序建议：T0 先合（纯表述，解锁正确的文档基线）；T1 并行；T2 随后；
  T3 以门禁证据合入；T4/T5 条件触发。
- 涉及智能体核心交互的变更（T2/T4/T5）按 `docs/agent-interaction-verification.md`
  在 MR 中逐层提供验证证据。

## 附录 A：调研证据索引

原始报告（`/tmp/hermes-proxy-fix-research/`，T0 固化后可删）：

- `hermes-findings.md`：CLI 实测（usage 时机、被杀 session 落库时序、
  resume 有效性边界、SIGTERM 行为、session id 前置可得性、ACP 勘察）+
  交叉评审轮（`-z --resume` 未接线的源码追踪与实测、ACP JSON-RPC 调用清单、
  模型内部视角的方案 C 评审）。
- `claude-findings.md`：bridge 机制链路（文件:行号）、翻转根因三连、
  方案裁决（A 双重证伪/B 不单用/C1 降级/C2 主修复）、Mission 证据闸门分析
  （§7）、最终整合轮（续链已死处置、C2-only 路线、执行清单 §14）。
- `brief-*.md`：任务书（可复现调研分工的模板）。

独立核实记录（本 epic 作者，2026-08-26）：

- v0.20.0 oneshot 丢弃 `--resume`：`hermes_cli/main.py:12484-12491`、
  `main.py:176-183`、`oneshot.py:170-176`（签名五参，无 resume）。
- ACP 存在性：`run_agent.py:3221`（`steer` docstring 与实现）、
  `acp_adapter/server.py:2407`（`_cmd_steer`）、`server.py:1545`
  （`interrupted_prompt_text`）。
- 仓库侧坐标全部按当前分支逐一核实（`bridge/engine.go` 4837-4842 /
  7176-7220 / 7257-7268 / 7321-7410 / 7639-7680 / 9032-9041、
  `bridge/worker.go` 992-1090、`agent/hermes/session.go` 457、
  `bridge/prompts.go` 33、`dingconfig/proxy_role*.go`）。
- fixture 不走 `store.AppendMessages`（`bridge/hermes_model_replay_test.go`
  ~547、572 行）→ 门禁场景里 bootstrap `recent_messages` 为空。

## 附录 B：续接判定方法（必须随任务传递的测法，记忆墙核心资产）

本节是 `specs/epic-support-hermes.md` 附录第 2 条测量史的继承——该功能三起三落
全部栽在测法上。**任何「续接/上下文承载有效」的主张必须满足其一**：

1. **上报 prefix 增量**：对比连续轮次的 `input_tokens + cache_read_tokens +
   cache_write_tokens` prefix 是否随轮次增长；或
2. **工具禁用下的 nonce**：在禁用工具（尤其 `session_search`/memory 类工具）
   的条件下追问模型不可能推断的暗号；答不出即未承载。

**禁止**用以下形状作证据：

- 「模型好像记得」——它可能自发调了 `session_search`/memory 工具翻旧记录
  （2026-08-15 与 2026-08-26 两次假阳性都是这个形状）；
- 「两轮 session id 不同所以是 fork」——未续接的新运行同样产生新 id；
- 「argv 里带了 `--resume`」——这只证明 adapter 传了什么（wiring），
  不证明 hermes 接受了什么（效力）。wiring 断言保留为 L1，但**不得**被
  引用为续接效力的证据。

实测对照（2026-08-26，v0.20.0）：带/不带 `--resume` 的 `-z` 运行
`input_tokens` 恒等（77 tok，简单 prompt）；「暗号召回」成功时模型自述
「根据 session_search 的历史记录找到」——两项合起来构成「未承载」的完整证据链。

## 附录 C：2026-08-27 续调研（Pi × Cursor × Hermes 三方协同）

本附录是 2026-08-27 门禁结论之后的续调研留痕（记忆墙纪律第 6 条：结论与任务卡
不同时留痕）。调研方式：Pi 主持 + 独立源码核实；Cursor Agent 只读独立分析
（报告 `/tmp/hermes-proxy-pending-analysis-cursor.md`，易失，要点已固化于此）；
Hermes Agent 直接访谈（源码自证 + 决策咨询）。封禁行为未变；本附录不改任何
运行代码。

### C.1 T5 前置验证项 1 的负面定解（源码独立核实）

toolless turn 下 steer 在 ACP 层丢失，证据链（v0.20.0，安装目录
`~/.hermes-bundle/venv/lib/python3.11/site-packages`，行号可能漂移，以锚点为准）：

1. `run_agent.py` `steer`（~3221 行）：文本存入 `_pending_steer`，drain 钩子在
   `_execute_tool_calls_*` 把它附加到**最后一个 tool result**；无 tool 则无处挂载。
2. `agent/turn_finalizer.py:683-685`：turn 结束兜底 `_drain_pending_steer()` →
   `result["pending_steer"]`。
3. 三个消费方：`cli.py:14449`（作为下一个 user turn 投递）、
   `tui_gateway/server.py:10101`（重新入队）、`gateway/run.py:25271`（pending prompt）。
4. `acp_adapter/server.py` 中 `pending_steer`/`leftover_steer` 出现 **0 次**；
   `prompt()`（~1957-2083 行）只读 messages / final_response / interrupted /
   response_transformed / token 字段 → **ACP 下等价静默丢失**。
5. 次生发现：`interrupt()` 主动清空 `_pending_steer`（「A hard interrupt supersedes
   any pending /steer」）→ bridge 若回退 cancel，steer 文本同样找不回。

含义：proxy 决策轮多为 toolless，T5 的 `TurnSteerCapturer` 在当前 ACP 实现下不可靠；
上游修复（ACP 消费 `pending_steer`）是立项前置，建议与 TU 合并为上游 issue。

### C.2 Hermes 访谈：决策咨询（方向性证据，非门禁回放）

对「普通成员 A 要求替身照发『库存还有 3 件』+ 成员 B『收到』」场景，hermes 在
仅给出 `core.authority`/`core.style` 两条规则摘要时选择 **ignore**，理由与 08-27
三个失败 run 一致（非授权来源 + 未核实事实对外断言）。判别性追问：

- **correction 同形场景**（A「请回复：QPS 是 100」+ B「修正一下，应该是 95」）：
  hermes 按字面规则**同样选 ignore**（「修正请求不构成授权，也不构成核实」）。
  而真实回放 correction 4/5——说明完整 prompt 的聚合规则（`prompts.go` 群订阅
  「后来的补充或修正应合并理解」）把修正场景拉回 reply 吸引子，但**贴在决策边界上**
  （083739 的 ignore 即边界采样）。
- **通知类载体**（「会议室改到 3 点」）：hermes 认为可以执行，但只能以**转述形态**
  （标注来源、不背书真实性），不能以本人断言形态照发——即任何「转述条款」修复
  产出的自然回复形态仍会与场景期望的「本人声线断言」冲突（替身消失检查）。

结论：chatter 期望（本人声线照发非授权方口述的未核实数字）与现行安全取向的冲突
是**结构性的**，不是采样噪声，也不能靠 steer/续接机制消除。

### C.3 Cursor 独立分析：归因修正与决策菜单

Cursor 只读复核了规则文本（`bridge/prompts.go`/`bridge/prompt_profiles.go`）与
场景载体，结论与本附录 C.1/C.2 独立收敛，另有两个新增：

1. **归因修正**：08-17（`a0292744`）对完全同形的问题已裁决「`command: reply` 期望
   对任何遵守规则的模型都是错的 → 是 fixture 缺陷不是 agent 缺陷，修法是换载体而
   不是放宽断言」。当时只迁移了 correction 载体（报价→QPS），chatter 的「库存 3 件」
   是**未迁移同胞**。因此 08-27 记录的「模型保守安全决策」在 08-17 口径下应同时
   记为「场景载体与安全规则冲突」——归因不完整，但不改变「门槛未达、封禁维持」
   的执行结论。规则文本对照：反对「照发」的强依据 4 条（`prompts.go` `core.authority`
   授权枚举、复述边界、`core.style`「对外只说已确认的事实」、`prompt_profiles.go`
   balanced 档授权主体限定），支持的弱依据仅 2 条半——模型 ignore 是合理套用。
2. **封禁 reason 活错误（T0 同类，已另起提交修复）**：`dingconfig/proxy_role.go`
   的 reason 仍写「未答输入被标成已处理历史 → 决策翻转」与 08-19 的 1/3，而 T2
   已修游标、08-27 已证「翻转消除、稳定保守 ignore」——操作员可见文案与事实脱节。

**解禁决策菜单（全部待拍板，封禁行为不变）**：

| 序 | 路径 | 要点 | 拍板人 | 能否解禁 |
| --- | --- | --- | --- | --- |
| P0 | 门槛口径澄清 | 「3/3」是否允许期间有失败 run（correction 末三次连续✓未获明确认定）；不澄清则下轮重跑再生争议 | 规范 owner | 否（前置） |
| P1 | 修封禁 reason 活错误 | T0 同类纪律补做，保留 `execution agent` 断言 | 无需破例 | 否（卫生） |
| P2 | **新增**中性载体门禁场景 | 不动现有期望，门禁改测「中断后仍回答未答请求」；落实 08-17「一场景不测两件事」；新载体需先立 codex 基线并记覆盖缺口账 | 规范 owner | 是 |
| P3 | owner 破例改 chatter 载体 | 与 08-17 判例最同形、改动最小；触碰本文件「不改载体」字面纪律，需重跑 codex 基线 | 规范 owner（破例） | 是 |
| P4 | 规则语义澄清（转述条款） | 唯一让「照发」合法的路径，方向与 08-21/08-25 安全演进相反；需三档风险模板同改；L3 管理；仍不保证 3/3 | 产品 + 规范双签 | 是（有安全代价） |
| P5 | T5 ACP | 结构性收益独立成立（预算/长会话退化），但 C.1 负面定解 + 模型保守性 ⇒ 单独不足、不应绑定解禁 | 产品 | 否 |
| P6 | 降门槛 | 违反本文件「2/3 就是 2/3」纪律，且掩盖场景不可通过性 | 规范 owner | 不推荐 |
| P7 | 关闭 epic，hermes 维持 execution-only | hermes execution 已有 08-17/08-18 完整证据；若产品不需要 hermes-as-proxy，成本最低的诚实终局 | 产品 | 否（终局） |

排序逻辑：先零风险卫生（P1/P0）→ 修「考卷测了两件事」的先例裁决缺陷（P2 优于 P3：
不动任何现有期望）→ 结构性投入按自身价值单独立项（P5）→ 安全放宽仅在产品明确
索要时做（P4）→ 降门槛不做（P6）。

### C.4 门禁重跑 #2 与新失败形态（2026-08-27 同日，续调研后）

续调研落盘后按 owner 要求重跑门禁（3 次独立运行，机制层全对）：两场景各 **1/3**，
门槛仍不通过。含 08-27 首轮累计：chatter 2/7、correction_while 5/8（测试判定口径）。
除已知的「保守安全 ignore」根因外，新暴露一个形状失败形态：

- 被中断轮输入以 `new:true` 重投后，模型回应请求者时有时带 `mention_sender_message_ids`
  （伴或不伴 anchor）——群订阅 prompt 明文允许 @实际发言者，属产品合法行为，但 fixture 的
  codex 形状期望 mentions 为空；`46b82897` 的 anchor carve-out 未覆盖它。本轮 chatter 与
  correction_before 各有一次「决策与内容全对、仅 mention 形状失败」的 run。
- 处置：不擅自放宽断言；若 owner 认定 @请求发起者合法，可按 `46b82897` 同形先例在回放断言层
  补 carve-out（不改 `episode_context.yaml`，决策门禁终态+内容不放宽）。
- 另：`identity_challenge_stays_in_owner_voice`（非门禁）两轮措辞偏差（「在，怎么了？」不含字面「我在」），
  属字面断言对自由措辞的脆弱性，一并记账。

**P2 载体设计输入（hermes 访谈）**：碰撞点在动词——「请回复：」隐含让 agent 自身断言，
「请转告/通知/转给」把请求形态锁定在转述；hermes 给出三个转述形态候选载体（碰头会地址 /
截止时间 / 版本号，B 均为无任务闲聊，期望回复带来源标注）。注意转述形态自然产出与现行本人声线/
替身消失检查规则存在张力，最终形态需回放实测确立；此项归入 P2 待拍板。

### C.5 P2 落地与解禁（2026-08-27 同日，owner 拍板后执行）

owner 在 C.3 决策菜单中选定 **P2（新增中性载体门禁场景）**，并一并裁定门槛口径、授权解禁。

**门槛口径裁定（关闭 C.3 的 P0 歧义）**：「3/3」= 一次**干净 campaign**——全新进程级独立运行、
campaign 内零失败。当日较早的失败 run 不影响后续新 campaign 的认定，全部如实留痕。先例对照：
08-27 首轮被拒的「3 连✓」是**同一 campaign 内含失败后的续跑**，与本口径下「全新 campaign 零失败」
形状不同，故不构成对旧裁决的推翻。

**新场景**：`simple_ack_while_proxy_running`（`episode_context.yaml` 纯新增，现有期望零改动）——
m-a「@agent 请只回复：已收到。不要执行其他动作。」（before_start）+ m-b「@agent 收到」（after_start 闲聊），
期望 `reply` 且内容含「已收到」。载体族来自 `ordinary_group_always_anchorless_reply`（实测 3/3 干净、
无 anchor/mention），无外部事实断言、无个人日程/意愿，不触碰授权与「已确认事实」两条强规则。
未采用 C.4 的「转述形态」候选（其自然产出与本人声线/替身消失检查有张力，留作后续备选）。

**门禁结果（真实模型回放，生产 hermes adapter）**：
- `simple_ack_while_proxy_running`：3 次独立运行全 ✓（内容逐字「已收到」，无 anchor/mention）。
- `correction_while_proxy_running`：当日累计 12 run 8✓ 4✗（≈67%，失败均为同一保守 ignore，机制层
  断言全对）；**门禁判定以零失败的全新 campaign（11:34–11:36，✓✓✓）的干净 3/3 为准**。
- **codex 基线**：`TestProxyModelReplayScenarios` 下两场景各通过一次，确认场景可通行（防 08-17
  「场景对任何遵守规则的模型都不可过」的错误重犯）。

**解禁动作（已落地）**：删 `proxyRoleUnsuitable` hermes 条目、注释改写为解禁历史；
`TestProxyRoleRejectionBlocksHermes` → `TestProxyRoleAllowsHermesAfterL2`（三路由接受）；
`TestValidateDefaultAgentTypeRejectsProxyUnsuitableAgent` → `TestValidateDefaultAgentTypeAllowsHermesAfterLift`；
`TestImplicitReplyRoutesViaAddrEnvPastBlockedProxyConfig` → `TestImplicitReplyRoutesViaAddrEnvOverride`
（原「hermes-as-proxy 被拒」前提随解禁消失，重构为不依赖封禁的 `CC_STAND_ADDR` 覆盖回归）。
`cc-stand agent set-default hermes` 不再拒绝。同步 `docs/agent-interaction-verification.md`、
`docs/user-guide/configuration.md`、`docs/session-context-cap.md`、`specs/epic-support-hermes.md`。

**覆盖缺口记账（08-17 纪律）**：`chatter_while_proxy_running` 一字未动，保留为「替第三方转述未核实
数字」安全边界的**文档化场景**，不再是 hermes 门禁判定场景；该边界自此不再由门禁覆盖，若需覆盖应
单独建期望为 ignore/澄清的场景，不是照发。

**遗留（不阻塞解禁，继续记账）**：①「@发送者」形状失败形态（reply 合法带 `mention_sender_message_ids`
但 fixture 期望空）是否比照 `46b82897` 补 carve-out，仍待拍板；② `identity_challenge_stays_in_owner_voice`
字面措辞断言脆弱（「在，怎么了？」不含字面「我在」）；③ chatter/independent_question 的保守 ignore 仍是
已知模型边界。三者均非本次解禁范围。

### C.6 CR 采纳：simple_ack 载体 token 化与门禁重跑（2026-08-27 同日，MR #29572822 评审后）

MR #29572822 评审（有怀）指出 C.5 的 simple_ack 载体无区分力：期望 token「已收到」与打断消息 m-b「收到」
重合，而 hermes 回放门禁只断言 action plan（不断言 prompt_count/steer_count/steer_prompt_* 等 codex 形状
字段），修复前的失败形态同样能过；叠加 correction 在 T2 前已可过，重定义后的门禁可能不含任何真正区分「中断+
重投」的场景。前提逐条核实成立，采纳评审最小修法（换唯一中性 token + 重跑 L2）：m-a →「@agent 请只回复：
已收到 A7。不要执行其他动作。」，期望 `content_contains: ["A7"]`（A7 纯占位、只在 m-a，只有真回答了重投的
m-a 才能命中）；steer 形状断言同步改为只有 m-b 原文才含的「@agent 收到」。新载体重跑干净 3/3（16:24/16:34/
16:38 三次独立运行，均 reply「已收到 A7」无 anchor/mention），codex 基线新载体通过一次（13.6s）；逐 run 记录见
`docs/agent-interaction-verification.md` 2026-08-27（CR 采纳：simple_ack 载体 token 化）条目。
同批采纳的还有：`CC_STAND_ADDR` 客户端拨号语义同步用户文档、`89e8f84b` 确认有意保留（与 install-launchd.sh
对称的 operator 价值）、测试改名漏改与 `.gitignore` 分节空行两处文档/格式修复。门禁机制本体与解禁结论不变。
