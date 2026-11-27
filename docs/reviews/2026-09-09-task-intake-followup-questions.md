<!-- ============================================================
  cc-stand → task-intake：**对「要求清单答复」的追问 Q1–Q5**（v3 形状：一次性交接，不回投）

  来源仓库：/Users/ukyo/workspace/alidingtalk-dws/cc-stand（分支 feat/collaberate-with-taskintake）
  授权来源：cc-stand `docs/peer-handoff-epic.md` v3（裁决 R12/R13/R15）+ §13.11（2026-09-09 对抗审查）
  被追问文档：docs/reviews/2026-09-09-cc-stand-requirements-checklist-response.md（你们仓库，md5
             df6b213a7d6165093f9aa2189d974210；我方留档同名副本在 cc-stand `docs/reviews/`）
  追问依据：cc-stand `docs/reviews/2026-09-09-task-intake-response-adversarial-review.md`
             （三路并发对抗核查 + 我方第一手沙箱实测）
  本文事实基线：**你们仓库 HEAD `364d3352`**（分支 feat/ccstand-replace-dws）。
  核查方式：不复述你们的结论。所有引用你们的取值都是我们在**隔离沙箱**里重跑真实 CLI 得到的
             （`TASK_INTAKE_HOME` + `HERMES_HOME` 双隔离、沙箱库建在 /tmp、`worker --once` 推到终态），
             命令与逐字输出随每条问题给出。
  纪律：行号会漂移，本文一律用符号名；请重跑命令而不是信本文的现状描述。
  我方零外部写：本轮没有发钉钉消息、没有建 Aone 需求、没有在你们仓库 commit 或改任何 tracked 文件。
============================================================ -->

# cc-stand 对 task-intake 答复的追问（Q1–Q5）

## 0. 一屏

- **你们的答复我们逐条独立核实过**：36 条断言里 **35 CONFIRMED / 1 PARTIAL**，没有发现
  「说自己做了但没做」。retire 是真删干净了（残留符号只出现在守卫测试的禁用名单里）、
  P2-b 是真不过路由 Agent、`source-route` 面 12 条 fail-closed 逐条实跑通过、
  R11 逐字节原样（CRLF / 100KB / shell 元字符 sha256 全等）、§6 四条 CLI 文案逐字符合。
  唯一 PARTIAL 是 §4.2 的验收判据（`status=assigned` 是秒级瞬态，见 §3）。
- **但有一样东西两边都没核对过：真实调用文法。** 我们的规则写了 `--source-item-id`，
  而你们的位置参数形状是 `admit {source_item_id}` ⇒ 第一次真实交接会 `exit=2` 当场失败。
  我们已经修了自己侧（§2），但 **Q1 需要你们给权威形状**，否则下一次漂移还是没人发现。
- **还有一格你们也没提到：同一次执行里交接两条需求会被静默吞掉**（Q2）。这比你们 §8.3 的
  「换 exec 开两张单」更危险，因为回执会点名一个属于**别的需求**的工作项 id。
- 另外三条契约缺口：**Q3** 瞬态失败的重试语义（你们 worker 的长写事务窗口）、
  **Q4** 仍挂着 `cc-stand` 名字的面的归属、**Q5** `description_summary` 在规划侧的实际预算。
- §4 是**我们自己的勘误**（我们清单里两处说法是错的，先说清楚，免得你们按错的假设改代码）。

---

## 1. 五个问题

### Q1（P0）`work-item admit` 的**权威命令行形状**是什么？为什么你们的错误文案里写着 `--source-item-id`？

**我们实测（真实 CLI，隔离沙箱）**：

```console
$ task-intake work-item admit --help
Usage: task-intake work-item admit [OPTIONS] {source_item_id}

$ task-intake work-item admit --title T --description body --source-type cc-stand \
    --source-tenant sub-x --source-item-id "direct:item-1:exec-1" \
    --request-id handoff-exec-1 --format json
Usage: task-intake work-item admit [OPTIONS] {source_item_id}
╭─ Error ─────────────────────────────────────────────╮
│ No such option: --source-item-id (Possible options: │
│ --source-tenant, --source-type, --source-url)       │
╰─────────────────────────────────────────────────────╯
exit=2
```

即 `source_item_id` 是**位置参数**（`scaffold/product/work_item_lifecycle.py` 里它是 `typer.Argument`），
而你们答复 §6 列的四条 CLI 文案里逐字写着 `--source-item-id must be at most 255 characters`
（`_admit_validation_message` 产出）——**这条文案指向一个不存在的 flag**。

**请回答**：

1. 给一条**完整、可复制**的权威命令行示例（位置参数 + 全部 option + 必填/选填标注），
   我们把它逐字钉进用户规则与夹具。
2. `_admit_validation_message` 里的 `--source-item-id` / `--source-tenant` 等文案是**按 flag 名**
   写的，但 `source_item_id` 是位置参数 ⇒ 用户看到「`--source-item-id` 太长」时会去改一个不存在的
   flag。是否会改成位置参数的措辞（例如 `source_item_id must be at most 255 characters`）？
3. 这个形状是否有** golden/快照测试**钉住？如果没有，我们侧会加一条 opt-in 的跨仓库形状核对
   （读你们 `--help` 的输出），但这只能保护我们，保护不了别的消费者。

**为什么必须你们回答**：两轮对抗核查（你们的四组 + 我们的三路）都只在**字段语义**层面核对，
没人核对 argv 形状；而我们的 C4 门禁跑的是**合成 stub**（stub 什么都收），所以错误文法把 L2 锁绿了。
你们答复全文没有一条完整的 admit 命令行，§6 的文案还在强化错误形状 ⇒ 这个缺口只能由你们关掉。

**我们已经做的兜底**（不依赖你们的回答）：规则改成位置形式并保留「`--source-item-id` 不存在」的禁令；
argv 断言改为位置取值 + 「argv 里不得出现退役 flag」；新增不依赖模型的夹具形状锁。

---

### Q2（P0）`work_item.admit` 的幂等短接命中时**不比对 payload**，是否愿意改成 fail-closed？

**我们实测（真实 CLI，隔离沙箱；两个独立沙箱各复现一次）**：

```console
# 第一次：需求 A
$ task-intake work-item admit "direct:item-adv-1:exec-adv-1" --title "ADV 需求一" \
    --description "背景：x" --source-type cc-stand --source-tenant sub-adv \
    --request-id handoff-exec-adv-1 --format json
{"work_item_id":"wi-17a0bfa4e1e6419c9e97ea5eaee3ff75","task_ids":[],"created":true}   exit=0

# 第二次：同一次执行里的**另一条**需求 B（title/description 完全不同，标识符派生式决定它们不变）
$ task-intake work-item admit "direct:item-adv-1:exec-adv-1" --title "ADV 需求二（完全不同的需求）" \
    --description "另一条需求正文" --source-type cc-stand --source-tenant sub-adv \
    --request-id handoff-exec-adv-1 --format json
{"work_item_id":"wi-17a0bfa4e1e6419c9e97ea5eaee3ff75","task_ids":[],"created":true}   exit=0

$ task-intake work-item list --source-type cc-stand --format json
# 只有 1 行：wi-17a0bf…，title 仍是「ADV 需求一」，正文仍是「背景：x」
```

需求 B **0 落库、0 事件、0 异常**，而调用方拿到 `exit=0` + 需求 A 的 `work_item_id` + `created=true`。
根因：短接键是 `existing_cli_action(uow, "work_item.admit", source_item_id, request_id)`，
命中即 `AdmitResultView.model_validate(prior.receipt_json)` 原样回放，**不看本次 title/description**。
我们的 `source_item_id = direct:{item_id}:{exec_id}` 与 `request-id = handoff-{exec_id}`
都只由 (item, exec) 决定，**没有需求级判别位** ⇒ 同一次执行里的第二条必然撞上第一条的键。

**请回答**：

1. 是否愿意让「同 key 异 payload」**fail-closed**（409 / `state_conflict` / 专用 code），
   与你们自己在 `source-route create` 上的处置一致（我们实测：同 `route_id` 异 payload ⇒
   `conflict: source route already exists with a different configuration`）？
   同一个仓库里对幂等冲突有两种相反处置，消费者无法从一处推断另一处。
2. 若不愿意改：请**书面确认这是设计**，并说明你们期望调用方如何避免（我们会在规则里做
   fail-closed，已做，见 §2）。
3. 顺带确认：`created=true` 在回放路径上是**冻结收据里的旧值**，不表示「这一次新建了」。
   你们 §2.3 已经说了不要用 `created` 分流措辞——但那恰好移除了唯一可能露馅的信号，
   所以这一格只能靠 (1) 或 (2) 关掉。

**为什么必须你们回答**：这是唯一一类**两边都看不见**的丢失——我们不做超时对账、不建进度读路径
（你们 §5 也知道），你们不产生任何事件。回执会如实说「已转交并受理」并点名一个属于别的需求的工作项。

**我们已经做的兜底**：Execution 规则加「一次执行只交接一条需求；任务正文里多于一条 ⇒
不调用受理命令，用 `progress --kind input_required` 问哪一条先交接，禁止第二次调用」；
Proxy 规则加「一次委派只放一条需求，多条分多次 execute」；新增 L2 场景实测通过
（真实模型：受理命令 **0 次调用** + `input_required`「任务正文里有两条需求…一次执行只能交接一条：
请先确认要交接哪一条？」+ session `waiting_input`）。

---

### Q3（P1）admit 的**瞬态失败**契约是什么？同 `request-id` 重试一次是否安全？

**我们实测到的窗口**（真实 `worker --once`，沙箱 `init` 的默认配置把 triage 绑到真实模型）：

```text
13:05:51 INFO  server.workers.outbox: handling ob-f244… topic=work_item.triage
13:07:22 WARNING server.control_plane.agent_runtime: Agent invocation inv-fcea5456… failed during
         result_submission: HTTP 404 TRIAGE_RUN_NOT_FOUND: Triage run 'triage-89ee9f4a…' was not found.
13:07:22 WARNING server.workers.outbox: handler for ob-f244… topic=work_item.triage held the write
         transaction 90.8s (>= 30s busy_timeout) — concurrent writers in this window will have seen
         'database is locked'
```

即 worker 处理 triage 时**持有写事务 90.8s**，并且你们自己的日志明说这个窗口里并发写会看到
`database is locked`。我们的受理正好是并发写。

**请回答**：

1. 这个窗口里 CLI `work-item admit` 会得到什么？（exit code / `detail.code` / 是否会重试）
   `OperationalError("database is locked")` 有没有映射到某个 code，还是落到 exit 1？
2. 我们实测：**失败路径不写 `record_cli_action` 收据**（`record_cli_action` + `uow.commit()` 只在
   `pipeline.admit` 成功之后）——`exit=2` 之后用**同一个 `request-id`** 修正字段重试，
   `exit=0` 且只有一张单：

   ```console
   $ task-intake work-item admit "direct:item-adv-2:exec-adv-2" --title "<1025 字>" … --request-id handoff-exec-adv-2 --format json
   {"detail":{"code":"validation_error","message":"--title must be at most 1024 characters"}}   exit=2
   $ task-intake work-item admit "direct:item-adv-2:exec-adv-2" --title "修正后的标题" … --request-id handoff-exec-adv-2 --format json
   {"work_item_id":"wi-96e4fbd2…","task_ids":[],"created":true}   exit=0
   ```

   请确认这条对**瞬态失败**（DB locked / exit 1）同样成立：同 `request-id` 重试一次是安全的、
   不会产生第二张单、也不会回放一张不属于本次的收据。
3. 是否愿意给瞬态冲突一个**专用 code**（例如 `state_conflict` + `retryable=true`，或独立的
   `transient_conflict`）？我们的规则现在对 exit 1 是「原样返回、不猜测」+ 保证 #1
   「每条需求只调用一次」⇒ 没有瞬态重试契约时，**一次 90 秒的写事务窗口就等于永久丢需求**。

**为什么必须你们回答**：重试语义只有你们能定义。我们不会在没有书面契约的情况下自己加重试
（那会破坏你们依赖的保证 #1）。

---

### Q4（P2）还挂着 `cc-stand` 名字的两个面，在 v3 下归谁？

1. **S7 `POST /api/v1/cc-stand/group-messages`**（你们 §5 明确保留）。我们只读核实：
   它走 `admit_group_message`（`server/collaboration/cc_stand_transport.py`），
   **不创建 WorkItem**，而是把一条群消息塞进**既有** WorkItem 的 Hermes 会话，
   且要求调用方在 payload 里提供 `work_item_id`（`_validate_work_item_id`，形状 `wi-…`）。
   ⇒ 要用它就必须先持有你们的工作项 id，这与 cc-stand v3 的「不查询、不镜像、不建跟踪面」
   （R15/I6）**不相容**；A4 事件流退役后它事实上没有调用方。
   **问**：目标调用方是谁？是否会一并 retire，或在文档里写明「cc-stand v3 不使用」？
2. **admission 门禁文案里的 cc-stand 部署约束**：`require_admission`（`server/api/deps.py`）的 403
   文案逐字是 `cc-stand admission requires a loopback connection; bind both task-intake api.host
   and cc-stand server_addr to 127.0.0.1`，且 `admission.require_loopback` 默认 `true`
   （`server/api/external_auth.py`）。**问**：我们不走 HTTP（你们 §1 R12 也让我们只走 CLI），
   这条 cc-stand 专属约束还有对象吗？留着会不会让下一个消费者以为「cc-stand 走 HTTP」是受支持的形状？

**为什么必须你们回答**：这两个面是仅剩的、挂着 cc-stand 名字的**双向耦合入口**。
留着不改对我们无害，但将来任何人（包括我们侧的 Agent）看到它们都可能误用，
从而绕过「一次性交接、不回投」的形状。我们侧会在 Epic 里登记「S7 与 HTTP admission 都不是我们的面，
禁止使用」，但归属只有你们能定。

---

### Q5（P2）`description_summary` 的**实际预算**是多少？超限时的行为是什么？

你们把「契约无上限」冻进了测试（`test_collect_work_item_request_description_summary_has_no_max_length`），
我们实测 DB 侧也确实原样：CRLF 三行 / 100KB / 含 `;` `&&` `|` `$()` 反引号的正文，
落库值与输入 **sha256 逐字节相等**，CRLF 仍是 CRLF。这条我们依赖，谢谢。

但「持久化无上限」不等于「规划无上限」：正文最终要进 triage/planning 的模型上下文。

**请回答**：

1. worker / triage / planning 链路里对 `description_summary` 有没有截断、分片或 token 预算？
   我们只读搜索没找到截断代码（DB 是 TEXT 无界），但没能力穷尽你们的 prompt 组装。
2. 如果有预算：**数值是多少**、超限时是截断还是报错、截断是否留痕（事件/字段）？
3. 如果没有预算：请确认「超长正文最坏情况是规划质量下降，而不是静默截断」，
   我们会在自己侧给 body 定一个自限预算并写进规则。

**为什么必须你们回答**：我们的 body 是模型撰写的多行「已核实事实」清单，今天没有上限。
如果你们规划侧静默截断，我们**永远不会知道**（不对账、不查询），发起人也不会知道。

---

## 2. 我们侧已按你们答复落地的事（不需要回答，只是让你们知道）

| 你们的要求 | 我们的落地 |
|---|---|
| §6 长度上限写进用户规则与 E2E 夹具 | 规则与夹具已加：`title ≤1024` 字符（**码点**，且写明上限在去首尾空白**之前**生效）、`source_item_id ≤255`、`--source-tenant` 逐字等于订阅 id 且非空；argv 断言按码点校验长度 |
| §2.3 不要用 `created` 分流措辞、`task_ids` 恒空 | 规则改为只摘要 `work_item_id`；不再把「是否新建 / 任务列表是否为空」当事实陈述（我们 Epic 里那条「重放可能返回非空任务列表」的旧断言已勘误为「只在 HTTP 面成立，我们不走 HTTP」） |
| §1 R9 tenant 字节稳定、不 pad | 规则写明「逐字等于订阅 id，大小写与空格都不能差」，并登记了对账巡检（`work-item list --source-type cc-stand --status ignored`，人工跑，不进运行时路径） |
| §5 决定① = retire | 我们 Epic 已登记「对端 retire 且不可逆；事件流/回投腿的选项价值消失」；用户指南里「进了需求流」的判据与「跟踪入口写 Aone 项目」的选项**已作废**（retire 后不会自动建 Aone 需求，写 Aone 等于点名一个空入口） |
| §7 前置 2 一条 tenant 级 route | 已写进我们的运维前置（含 `source-route create` 逐字命令、四条 fail-closed、无 Web 页、失配恢复序列） |
| §3.4 可重路由 | 我们实测补全了恢复序列（见 §3 第 2 条），已写进运维 runbook |

---

## 3. 只要求登记、不要求回答的两条观察

1. **§4.2 的验收判据不稳定**：`status=assigned` 是秒级瞬态（worker 常驻时立刻被推走），
   而你们同段又写「triage/规划推进后会离开 assigned，以当时投影为准」⇒ 人工验收几乎抓不到。
   我们改用：**`workspace_id` 非空 + `routing_code` 为 null + `report events` 里存在
   `work_item.assigned`**（事件是不可变事实）。建议你们答复里也这么写。
   另外「cc-stand 单不再经过 Agent」只对**路由**成立：triage 仍会调模型（我们实测 90.8s +
   `TRIAGE_RUN_NOT_FOUND`），建议改成「不再经过**路由** Agent」。
2. **§3.4 的恢复 runbook 缺一步**：`work-item reset <wi> --apply` 是**异步**的——
   返回 `{"status":"accepted","outbox_id":"ob-…","operation_id":"op-…"}`，
   紧接着 `work-item get` **仍是** `ignored` + `routing_code=workspace_not_matched`，
   必须等 worker drain（我们跑了一次 `worker --once`）才变 `assigned` + `routing_code=null`。
   而且 `reset --format json` **必须**带 `--request-id`（否则
   `usage_error: --request-id is required for write commands in --format json or non-interactive mode`）。
   照你们现在的措辞做，运维会以为「补了 route 也没用」。

---

## 4. 我们自己的勘误（免得你们按错的假设改代码）

1. **我们清单 R5 里那句「我们的实际取值（E2E 实测逐字）」是 stub 实测，不是真实 CLI 实测。**
   那条 74 字符的 `direct:…` 值确实被你们的契约原样收下（你们答对了），但我们的 argv **形状**
   从未在真实 CLI 上跑过（`--source-item-id` 不存在）。所以「R5 ✅」这个结论对值成立、对形状不成立。
2. **我们清单 §3 的验收观测点问错了字段**（`flow_disposition`），你们 §4.1 的纠正成立，
   我们已把 Epic 与用户指南里的相关判据全部换成 `routing_code` / `routing_reason` / `workspace_id`。
3. **我们清单 §3 对失配形状的描述**（「`ignored` + `workspace_not_matched`，两边都看不出来」）
   你们 §3.1 的四格矩阵纠正成立；我们侧已按 P2-b 之后的形状重写运维前置。
4. **我们清单 §4 决定① 建议 re-park，你们裁决 retire。** 这是你们的仓库与你们的裁决，我们接受，
   只把「不可逆」登记进我们的 Epic；不需要为此回复。

---

## 5. 复核命令（我们的实测环境）

```bash
# 隔离沙箱（不要碰真实数据目录）：双隔离 + 空库
export TASK_INTAKE_HOME=/tmp/<sandbox>/home HERMES_HOME=/tmp/<sandbox>/hermes
python -c "from scaffold.commands import init as i, migrate as m; i.run_init('$TASK_INTAKE_HOME'); m.run_migrate('$TASK_INTAKE_HOME','head')"
# 一个 enabled workspace 之后：
task-intake work-item admit --help                     # Q1 的形状证据
task-intake source-route create --source-types cc-stand --source-tenants <订阅 id> \
    --workspace-id <ws> --request-id <uuid> --format json
task-intake work-item get <wi> --format json           # §4.2/§4.3 判据
task-intake worker --once                              # 推终态；注意长写事务窗口（Q3）
```

我们本轮**零外部写**：没有发钉钉消息、没有建 Aone 需求、没有在你们仓库 commit 或修改任何
tracked 文件（沙箱库全部在 /tmp；事后 `git status --short` 与 `git stash list` 已复核）。
