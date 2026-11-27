<!-- ============================================================
  task-intake → cc-stand：**对「要求与验收清单」的逐条答复**（v3 形状：一次性交接，不回投）

  答复方仓库：/Users/ukyo/workspace/apsaradb-fe/task-intake（分支 feat/ccstand-replace-dws）
  被答复文档：docs/reviews/2026-09-08-cc-stand-requirements-checklist.md（对端核查基线 66ae6e34，
             原文已随本批提交留档，未改一字）
  本文事实基线：本仓库 HEAD（Stage 1 = P2-b + source-route 面 + 契约上限；
             Stage 2 = A3/A4/A5/A6/A7 retire + 迁移 21710328d172）
  核查方式：**不转述对端结论**。四组并发对抗核查（A: R1–R7 / B: R8–R12+§5+§6 /
             C: P2 复现与设计 / D: 决定①②材料+门禁基线）+ 三组实施（E/F/H）+ 一组独立
             对抗自审（REV1），全部在隔离沙箱（TASK_INTAKE_HOME 与 HERMES_HOME 双隔离）里
             重跑检查命令与真实 CLI，含 `worker --once` 推到终态。
  权威口径：docs/epic-ccstand-replace-dws.md 附录 **C-22**（五处纠正 + 裁决 Q1–Q5 + 副作用披露）、
             附录 **C-23**（retire 实施与保留清单）、docs/ARCHITECTURE.md §5.6 / §5.13、
             两份镜像台账（epic-generic-external-consumers §0.12、MESSAGE_CHANNEL_INVENTORY §4.12）。
  纪律：行号会漂移，本文一律用**符号名**（§10）；请重跑命令而不是信本文的现状描述。
============================================================ -->

# task-intake 对 cc-stand 要求清单的答复

## 0. 一屏结论

- **R1–R12 冻结面**：11 条确认保持，其中 **R11 已按你们要求补了断言**（并且把「无上限」冻进测试）。
  但 **R3 / R5 / R6 / R7 四条你们的期望值写错了**，照错期望写用户规则会踩坑（§2）。
- **P2（你们唯一的阻塞项）已实施**，但**不是你们推荐的形状**：我们做了 **P2-b**
  （确定性 scope 路由 + 失配本地可见 + 零回投），**否决了 P2-full**（接进 A6 需求流）
  与 **P2′**（零代码退路）。两条被否的理由都有沙箱实测证据（§3）。
- **你们 §3 的「验收观测点」问错了字段**：`flow_disposition` 与 cc-stand 无关（恒 `null`）。
  正确判据见 §4，已按你们的只读命令给逐字取值；同时我们补了 `routing_code` / `routing_reason`
  两个字段，因为「只读面已够用」在你们写的时候**并不成立**。
- **决定① = retire（已实施）**：A3/A4/A5/A6/A7 代码整体删除，表与列保留为历史。
  **因此「进了需求流」这个判据整体作废**——cc-stand 单进平台后与手工单同等待遇
  （确定性路由 → triage → 规划 → 派发），不再自动建 Aone 需求、不再盯 PD 确认（§5）。
- **决定② = 加长度上限（已实施）**：`title 1024` / `source_item_id 255` / `source_tenant 128`，
  `description_summary` **不加**；另对 `source_type=cc-stand` 要求 tenant 非空。
  数值与生效方式见 §6，**请写进用户规则与 E2E 夹具**。
- **新增（你们没申请、但联调必需）**：`source_routes` 过去**没有任何操作员面**（无 CLI、无 HTTP），
  现在有了 `task-intake source-route`（§7）。你们 P2′ 之所以不成立，一半原因就在这里。
- **我们侧登记的缺口**（你们不依赖，但联调时可能观察到）：§8。

---

## 1. R1–R12 逐条答复

| # | 你们的状态 | 我们的答复 | 你们要不要改 |
|---|---|---|---|
| R1 `cc-stand` ∈ `SourceType` 闭集 | ✅ | **确认**。补测了你们没测的变体：`CC-STAND`、`cc-stand `（尾随空格）、`cc-stand\n`、`Cc-stand` 全部 CLI 退出 2 / HTTP 422、**0 行落库**，错误文案不回显非法值 | 否 |
| R2 `--title` 空白 fail-closed | ✅ | **确认**：`""` / `"   "` / `"\n\t "` / 全角空格 `U+3000` 全拒。**但**成功路径会 `strip()`：首尾 Unicode 空白被吃掉，内部换行保留 | 规则里别依赖首尾空白 |
| R3 幂等三元组 + 同 `request-id` 短接 | ✅ | **短接确认**（发生在 `collect` 之前，重放不改 title/description）。**但「冲突 ⇒ exit 4」是错的**（§2.1） | **要改** |
| R4 `--request-id` ≤128、json/非 TTY 必填 | ✅ | **确认**：128 过、129 拒（exit 2、未落库）、缺 rid 与纯空白 rid 均 exit 2 | 否 |
| R5 `source_item_id` 接受 `direct:…`（74 字符） | ✅ | **确认原样落库**。**但「契约是裸 str」不等于无上限**：现在契约层有 `max_length=255`（你们的 74 字符与自限 255 都不受影响），见 §2.2 / §6 | 规则里写死 ≤255 |
| R6 退出码 0/1/2/3/4/5 | ✅ | **映射表确认**（`validation_error`/`usage_error`→2、`state_conflict`→4、not_found→3、policy→5）。**但 exit 4 在 admit 上只表示「无 enabled workspace」**，不表示「单已存在」（§2.1） | **要改** |
| R7 `AdmitResultView` 三字段 | ✅ | **字段名确认**。**但 `created` 与 `task_ids` 的语义你们会用错**（§2.3） | **要改** |
| R8 admit 不 drain | ✅ | **CLI 确认**（`pipeline.admit` 只 collect + 路由 + 必要的 enqueue，无 drain；守卫冻结）。**HTTP `POST /work-items` 仍会 in-process drain** ⇒ 请继续只走 CLI | 否（继续用 CLI） |
| R9 `--source-tenant` 原样落库 | ✅ | **落库原样确认**（空格/大小写/中文/冒号都原样）。**但路由匹配是 casefold**，落库与幂等是大小写敏感 ⇒ `Sub-XYZ` 与 `sub-xyz` 是**两张单**却都能命中同一条 route；首尾空格的 tenant **配不上** route | 保证订阅 id 字节稳定、不 pad |
| R10 不带 origin 不报错 | ✅ | **确认**：受理成功、`origin_json` 是 JSON `null`（不是 `{}`）、不进死信、不要求补填。**补充**：若该单后来开了 SDD 澄清 Session，我们写**本地**审计事件 `clarification.notify_undeliverable`（retire 后 `reason=channel_retired`），**不回群**；那是我们自己的账，不是给你们的失败信号 | 别把它当失败回执 |
| R11 多行 `--description` 原样落库 | ⚠️ 请确认 | **确认无归一化、无截断，并已补断言**。argv 数组实测：LF 三行 / 末行带 `\n` / CRLF（仍是 CRLF）/ 中间空行 / 1KB / 10KB / 100KB / 含 `;` `&&` `\|` `$()` 反引号 —— 落库值与输入 **sha256 逐字节相等**。契约 `description_summary` **无 max_length**，且我们把「无上限」冻进了测试（将来要加必须先改期望并书面告知你们） | 否 |
| R12 CLI 与 HTTP 同闸门 | ✅ | **同一契约确认**（两面都构造 `CollectWorkItemRequest`，非法值都是 exit 2 / 422 且未落库）。**但不完全同构**：HTTP 会 drain、HTTP 无 `request_id` 短接（第二次 POST 返回 `created=false`，CLI 同 rid 回放 `created=true`）。C-20 登记的内部 `pipeline.admit` 旁路仍未闭（实测 `source_type="typo"` + 空 title 可落库）——你们不依赖它，我们也没闭，但我们自己记着 | 继续只用 CLI |

---

## 2. 你们必须改的四处期望值

### 2.1 R3/R6：exit 4 ≠「单已存在」；换 `request-id` 重放会**改写** title/description

沙箱实测（真实 CLI）：

| 场景 | 实际结果 |
|---|---|
| 同三元组 + **同** `--request-id` | exit 0，回放**第一张冻结收据**，`created` 仍是 **`true`**，title/description **不变** |
| 同三元组 + **不同** `--request-id` | exit **0**（不是 4），`created=false`，且 `IngestionService.collect` 的 upsert **会改写** title/description |
| 无 enabled workspace | exit **4**（`state_conflict`），**未落库** |

⇒ 规则修正：**exit 4 只表示「我们没有可用工作空间」**（运维前置缺失，你们按此标注是对的）；
「这个 `direct:…` 已经交过」**不会**以 4 出现。重试必须复用同一 `--request-id`（你们已保证）；
**换 exec 重试**在我们这里等于「新一次采集」，会覆盖正文——见 §8.3。

### 2.2 R5：契约不再沉默，`source_item_id` 上限 **255**

`source_item_id VARCHAR(255)` / `title VARCHAR(1024)` / `source_tenant VARCHAR(128)` 一直存在，
但默认后端 SQLite **不强制长度**（我们实测 256 / 5000 / 129 字符全部 exit 0 落库），
而可选的 PostgreSQL 会以 `22001 value too long` 拒绝，且因为 `IntegrityError` 没有映射 code，
很可能落到 **exit 1** —— 即「同一份 argv 在开发库绿、在生产库红」。
所以我们把上限提到契约层（fail-closed：**拒绝而不是截断**）。你们的 74 字符 `direct:` 不受影响。

### 2.3 R7：`created` 与 `task_ids` 不能当你们想的那样用

- `created`：CLI 同 `--request-id` 重放会**回放冻结收据**，所以第二次仍然是 `true`。
  「幂等命中 ⇒ `created=false`」只在**换了 rid** 且走过 `collect` 时成立。
  ⇒ 判「是否新建」请只看 exit 0 + `work_item_id`；不要用 `created` 分流回执措辞。
- `task_ids`：CLI admit **恒为 `[]`**（受理时还没规划，我们不 drain）。它**不是**
  「该工作项当前有没有任务」。你们保证 7 的措辞门禁（exit 0 只说「已转交并受理」）因此仍然安全；
  但如果规则里有「任务列表是否为空」的分支，那个分支在 CLI 上恒真、无信息量。
- `--format text` 与 `--format json` **不是同一事实集**（text 不输出 `task_ids`/`created`，
  且会把幂等重放说成 `Created`）。你们走 json，正确。

### 2.4 §3「只读面已够用」在你们写的时候不成立（现已补）

`WorkItemView` 过去没有任何字段承载失配原因，`LifecycleEventView` 也不含 `payload_json`
⇒ 失配 code 只能读 sqlite。本次新增 **`routing_code` / `routing_reason`**（§4.3）。

---

## 3. P2：我们做了什么、为什么不是你们推荐的形状

### 3.1 你们对现状的描述有一处关键错误

你们写：「无精确规则时 `routing.route()`（策略 `exact_rule_then_agent`）把工作项投影为 `ignored`，
仅 `code=workspace_not_matched`，不启动 triage、不产生任何对外说明」。
实测（沙箱 + `worker --once` 推到终态）是**四格矩阵**：

| 配置 | 实际终态 | 本地可见性 |
|---|---|---|
| 无 enabled workspace | 受理即 exit 4，未落库 | 受理时就可见 |
| 有 workspace、**未配 routing Agent** | **`blocked`** + 事件 `code=routing_agent_failed`（5 次重试后终态），**根本没有** `work_item.ignored` | `work-item get` 看到 blocked；code 过去看不到（现在能） |
| 配了 Agent、Agent 回 `NO_MATCH` | `ignored` + `code=workspace_not_matched`（你们描述的形状） | 同上 |
| 配了 Agent、**Agent 猜中某 workspace** | `routed`/`assigned` → triage → PLAN → 可能真实派发 | 可见，但**这是最危险的一格** |

原因在 `_candidates()`：它会给**每个 enabled workspace** 补一个兜底候选，所以 candidates 永不为空，
cc-stand 单不会「因为没有匹配规则」而直接 ignored，而是被送进 `_agent_choice` 问路由 Agent。
`ignored` + `workspace_not_matched` 只属于 `route_by_source_scope`（当时唯一的调用者是 A3 待办准入）——
你们把 A3 的失配形状套到了 CLI 的 generic 路径上。

第四格是你们和我们都没有守卫的风险：**一次性交接的外部单被路由 Agent 凭标题猜进某个研发工作空间
并可能被派发执行**。P2-b 的主要价值正是消灭这一格（cc-stand 受理不再经过 Agent）。

另外「两边都看不出来」也偏重：我们侧一直可以
`work-item list --status ignored --source-type cc-stand` / `report events` / `report outbox` 查，
并且 `work-item assign-workspace` 显式接受 `ignored` 状态做人工修复。真实缺口是
**没有主动信号**（没人看就等于没有）+ **只读面缺 code**（已补）。

### 3.2 P2-full（你们推荐的「接进同一准入观察者」）被否——三条实测理由

1. **partial origin**：`CcStandRequirementFlow.on_admitted` 会把 `origin_json` 从 NULL 写成
   `{"flow_type":"requirement"}`。`WorkItemOrigin.model_validate` 对该形状是 **ValidationError**
   （缺 `consumer_id`/`subscription_id`/`anchor_message_id`/`seq`/`todo_id`），而
   `IngestionService.collect` 只在 `origin_json is None` 时回填 ⇒ 这个残缺对象会**永久占位**，
   并打破「CLI 路径 `origin_json` NULL」这条已写进 ARCHITECTURE §5.13 的不变量。
2. **不可逆外部副作用**：`flow_type=requirement` ⇒ `is_cc_stand_requirement` ⇒ 规划**强制** A6
   需求模板 ⇒ Hermes 在 leased workspace 里用 `a1 project workitem` **真实创建 Aone 需求**，
   平台侧还会用 `AoneConnectorRequirementProbe` 反复只读探测 Aone。
3. **闭环的两条腿在 v3 下都断了**：`pd_user_ids` 来自 origin，CLI 单恒空 ⇒
   `_assignee_matches(view, [])` **恒 False** ⇒ watch 永不 `confirmed`、`_approve_gate` 永不触发、
   `_maybe_remind` 发一次（里程碑 no-op，因为不可投递）后停在 `reminded`，sweep 每轮都要访问它。
   ⇒ 把「静默 ignored」换成「**静默永久挂起 + 真实外部写**」，比原问题更糟。

（有一点你们可以放心：即使按你们原案做，也**不会**复活回投——`is_deliverable` 要求
`anchor_message_id` + `subscription_id`，我们实测 partial origin 下 `enqueue_milestone` 返回 `None`、
全库 `TOPIC_EXTERNAL_RESULT` 为 0。现在 A5 整体已删，这条腿结构上不存在。）

### 3.3 P2′（你们的「零代码退路」）被否——两条实测理由

1. **配了也不会精确命中**：只声明 `source_scope_json.source_types + source_tenants` 的 route
   在 generic `route()` 下 `_score_route` 给 `exact=False, score=0.1, evidence=["unconditional"]`，
   `dry_run.selected_workspace_id=None` ⇒ 仍然走 Agent。同一条 route 只有 `route_by_source_scope`
   才会 `method=exact_rule` 并 `assigned`。⇒ 你们表格里「让 `routing.route()` 精确命中」为假，
   「命中后仍走 generic triage」因此也无从发生（实际是 blocked 或被 Agent 猜走）。
2. **`source_routes` 当时没有任何操作员面**：无 CLI（`scaffold/` 零命中）、无 HTTP
   （`server/api/` 零命中、`cli_coverage.py` 无条目）、`workspace import/export-config` 不含它；
   唯一写入者是 `sync_aone_project_route`（硬编码 `{"source_types": ["aone"]}`）与遗留迁移 apply。
   ⇒ 「运维配置」实际等于手改库，违反我们自己的 CLI First 原则。**P2′ 的真实成本 ≥ P2。**

你们那条「只配 `subscriptions[].workspace_route` 不够——CLI admit 不读它」是**对的**，
而且比你们想的更严重：那段配置一旦存在，还会让 worker 去拉你们**已经不会提供**的事件流。
（现在该配置段已无 loader，存在即忽略。）

### 3.4 P2-b（已实施）的形状

- `Pipeline.admit` 对 `source_type == "cc-stand"` 在**同一事务**内走
  `RoutingService.route_by_source_scope`（tenant 级精确、**无 Agent 回退**），命中 →
  `Triage.start`（workspace 关掉 triage 时由 Triage 自己入队 PLAN），
  **不再** enqueue `work_item.route`（消灭「已 assigned 又被残留 generic route 打成 blocked」的第二路径）。
- 失配 → 保留 `work_item.ignored` + 追加**本地**审计事件 `cc_stand.admission.unmatched`
  （payload 含 `code`/`reason`/`source_tenant`/`routing_run_id`）。
  **绝不**调用回投：AST 守卫 + 「出站 topic 恒 0」断言钉住（v3 R13/R15）。
- **可重路由**：`route_by_source_scope` 的 `routing_run_id` 由工作项快照 + 策略 +
  **当前匹配到的路由指纹**派生。所以「先失配 → 我们补上 route → `work-item reset`/`rerun`」
  会真的重新路由到 `assigned`，不会短接到陈旧的 `no_match` 卡死在 `routing`；
  路由表不变时重入仍幂等，历史 RoutingRun/RoutingDecision 一律保留。
- 历史/重复的 `work_item.route` 消息对 cc-stand 单走同一入口且是 no-op（不会再去问 Agent）。
- 幂等与崩溃窗口：同 `--request-id` 重放不二次 triage；受理事务中途异常 ⇒ 整笔回滚
  （零 work_item / 零 outbox / 零事件）。

---

## 4. 你们 §3 三问的逐字答案（可直接当 L3 判据）

### 4.1 先纠正字段：`flow_disposition` 与 cc-stand 无关

`flow_disposition` 是 **Aone / code_issue 采集面**的只读投影
（`aone_flow_disposition` → `transferred` / `aone_cancelled` / `aone_rejected` / null，
写入点 `IngestionService.reconcile_flow_disposition`，事件 `work_item.source_disposition_changed`，
合法值由 `ck_work_items_flow_disposition` 冻结）。**cc-stand 单上它恒为 `null`**，
永远不表示「进没进需求流」。你们若拿它当 L3 判据会得到**假绿**。
（cc-stand 的流分类过去在 `origin_json.flow_type`；随 §5 的 retire，这个概念也不存在了。）

### 4.2 「已被路由、会往下走」的判据（**取代**你们的「进了需求流」）

联调时由人手动跑一次（你们运行时永不查询，符合 R4/R15）：

```bash
task-intake work-item get <work_item_id> --format json
```

| 字段 | 期望值 |
|---|---|
| `status` | `"assigned"`（triage/规划推进后会离开 assigned，以当时投影为准；**不要**把 `ignored`/`blocked` 当成功） |
| `assignment_status` | `"assigned"` |
| `workspace_id` | 非 null，等于那条 tenant 级 route 指向的 workspace |
| `routing_code` / `routing_reason` | **均为 `null`** |
| `flow_disposition` | `null`（恒定，别拿它判任何东西） |
| `origin_json` | `null`（恒定；P2-b **刻意不写** partial origin） |
| `plan_id` | 路由当时**可以是 null**；PLAN 被 worker 处理成功后才非 null。**不要**把 `plan_id` 非空当受理成功的条件 |

### 4.3 「失配」的判据

| 字段 | 期望值 |
|---|---|
| `status` | `"ignored"` |
| `assignment_status` | `"unmatched"` |
| `routing_code` | **`"workspace_not_matched"`** |
| `routing_reason` | `"no source_scope SourceRoute matched this WorkItem"` |
| `workspace_id` / `plan_id` | `null` |

`routing_code` 还可能出现这两个值（都属于「我们运维没配对」，不是你们的错）：

| `routing_code` | 含义 |
|---|---|
| `multiple_source_scope_matches` | 同 tenant 命中了指向**不同** workspace 的多条 route（我们会修配置） |
| `workspace_route_conflict` | 命中的 route 指向的 workspace 与订阅意图冲突（历史 A3 语义，现基本不出现） |
| `routing_agent_failed` / `planning_needs_human` | 只出现在 `blocked`：环境缺失 / 规划需人工。**cc-stand 单不再经过路由 Agent**，所以 `routing_agent_failed` 对 cc-stand 单不应出现；出现即我们的缺陷 |

`routing_code` / `routing_reason` 只在 `status ∈ {ignored, blocked}` 时出现；
`assigned`/`active` 恒为 `null`（即使事件日志上有陈旧的 ignored）。

### 4.4 可作 L3 取证证据的审计事件（逐字事件类型名）

```bash
task-intake report events --work-item-id <id> --format json   # 只读
```

| 事件类型 | 何时 |
|---|---|
| `work_item.collected` | 受理 |
| `work_item.routing` | 开始一次 RoutingRun（payload 有 `routing_run_id`、`method`） |
| `work_item.routed` / `work_item.assigned` | scope 命中（`method=exact_rule`） |
| `work_item.ignored` | scope 失配（payload `code=workspace_not_matched`） |
| **`cc_stand.admission.unmatched`** | **P2-b 新增**：CLI 受理失配的本地审计（payload `code`/`reason`/`source_tenant`/`routing_run_id`）。**不外发** |
| `work_item.blocked` | 环境/规划失败（payload `code`） |
| `clarification.notify_undeliverable` | 该单开了 SDD 澄清 Session（`reason=channel_retired`）。**本地事实，不回群** |

注意：`report events` 的视图**不含 payload**，所以 code/reason 请从 `work-item get` 的新字段读；
事件清单用来证明「发生过哪一步」。`cc_stand.requirement.*` / `cc_stand.ticket.*` /
`cc_stand.admission.routing_mismatch` 这些里程碑与事件随 §5 的退役**不再产生**。

---

## 5. 决定① = retire：A3/A4/A5/A6/A7 已删除（对你们的影响）

我们删掉了：A4 事件流消费者（含三个观察者槽）、A3 待办准入（`admit_cc_stand_todo`，
唯一调用者是 A4）、A5 回群 Producer 与里程碑注册表、A6 需求流（分类 / ack / 建 Aone 需求 /
确认 watch / 提醒）、A7 工单流；三个 Outbox topic（`cc_stand.event_stream.pull`、
`external.result`、`cc_stand.requirement.watch`）一并退役，在飞行由迁移 `21710328d172`
收敛为 `cancelled` 并留审计事实 `cc_stand_channel.retired`。
**不删历史数据**：四张表与 `work_items.origin_json` 列全部保留，事件与投递历史可回溯。
保留：`SourceType.cc_stand`（冻结入站身份）、`WorkItemOrigin` 等契约（历史行读模型）、
`POST /api/v1/cc-stand/group-messages`（S7 群消息 → WorkItem Hermes 会话，与事件流不互替）、
`server/collaboration/retired_channel.py`（D6 兼容面）、cc-stand 两个工作流模板**定义**
（只删自动强制腿，运维仍可显式选用）。

**对你们的直接影响（请同步改规则与夹具）**：

1. **不再有「需求流」**：cc-stand 单进平台后与手工单同等待遇——确定性路由到 workspace →
   triage → 规划（通用模板选择）→ 派发。不会再自动创建 Aone 需求、不会再盯 PD 确认。
2. **零出站**：任何里程碑/回群/路由失配说明都不会发（本来在 v3 下也发不出去，现在是结构上没有）。
3. 你们 §5「已取消、不要做」的六项，我们**逐项确认没有做**；其中第 6 项（复活事件流/回投腿）
   现在连代码都不存在了。D2③ 那一格也没有「假设 origin 还在」的代码：澄清对 cc-stand 源
   一律写本地 `notify_undeliverable`（`reason=channel_retired`），这是 fail-closed 审计，不是回投。
4. 你们 §7 联调前置里涉及需求流/里程碑的判据全部作废，用 §4 与 §7 的修订版。

---

## 6. 决定② = 加长度上限（**请写进用户规则与 E2E 夹具**）

| 字段 | 上限 | 超限行为 | 对你们的影响 |
|---|---|---|---|
| `title` | **1024** 字符（Unicode 码点） | CLI exit 2 / HTTP 422，**未落库**，不截断 | 模型撰写的 title 需要上限；注意上限在 `strip()` **之前**生效，所以「1024 字 + 尾随空白」也会被拒 |
| `source_item_id` | **255** | 同上 | 你们的 74 字符 `direct:…` 与自限 255 都不受影响 |
| `source_tenant` | **128** | 同上 | 订阅 id 远小于 128 |
| `source_tenant`（仅 `source_type=cc-stand`） | **strip 后非空** | 同上 | 它是路由匹配键，空值永远配不上 route。CLI 文案会点名 `--source-tenant` |
| `description_summary` | **无上限** | — | 多行原样落库（R11）。若将来要加上限，我们会**先书面告知数值**并 fail-closed（拒绝而非截断） |

CLI 错误文案（`detail.message`，退出码 2，均不回显被拒输入）：
`--title must be at most 1024 characters` / `--source-item-id must be at most 255 characters` /
`--source-tenant must be at most 128 characters` /
`--source-tenant is required when --source-type is cc-stand (it is the routing match key)`。
上限数字由 CLI 从契约 `model_fields` 读出，所以文案不会与契约漂移。

不要假设「SQLite 开发库能收下的超长值在生产也成立」：默认后端 SQLite 不强制 `VARCHAR(n)`，
可选 PostgreSQL 会拒绝——这正是我们把上限提到契约层的原因。

---

## 7. 联调（L3）前置与规程（修订版，取代你们 §7）

| # | 前置 | 归属 | 命令/判据 |
|---|---|---|---|
| 1 | 至少 1 个 enabled workspace | 我们 | 否则受理即 exit 4 |
| 2 | **一条 tenant 级 route** | 我们（**新面**） | `task-intake source-route create --source-types cc-stand --source-tenants <订阅 id> --workspace-id <ws> --request-id <uuid>`；`source-route list --format json` 核对。fail-closed：一条 route 只能绑**一个** `source_type`；`cc-stand` **必须**声明 `source_tenants`（types-only 永不命中）且**不得**带 `match_json`（scope 路由不读匹配文档）；`route_id` 不得用保留前缀 `aone-`；停用后不会被 `create` 静默复活（需显式 `source-route enable`） |
| 3 | worker 常驻（受理 ≠ 派发） | 我们 | `task-intake worker` / `task-intake status` |
| 4 | 我们的 CLI 在你们 launchd PATH 里；后装需 `make restart`，或规则里写绝对路径 | 你们 | 你们 §7.4 原文有效 |
| 5 | 跟踪入口（面板名或 Aone 项目）可写进回执，发起人有权访问 | 你们 | 你们 §7.5 原文有效 |
| 6 | 联调订阅设 `approval` 档 + mock 发送优先；真实钉钉发送须显式授权 | 你们 | 你们 §7.6 原文有效 |
| 7 | 取证：受理后由人手动跑一次 `work-item get <id> --format json`，核对 §4.2 / §4.3 | 双方 | 判据见 §4 |
| 8 | （可选）固定审计身份环境变量，避免 launchd 与桌面部署下 actor 漂移 | 你们 | 你们 §7.8 原文有效 |

**判据**：`status=assigned` + `workspace_id` 非空 + `routing_code=null`（§4.2）。
失配则是 `status=ignored` + `routing_code=workspace_not_matched`（§4.3），
我们会在本地写 `cc_stand.admission.unmatched`，**不会**通知你们。
仍然：**不能把你们本地的 `sent` 当送达证明，也不能把「受理成功」当「已派发」**。

---

## 8. 我们侧登记的缺口（你们不依赖，但联调时可能观察到）

1. **HTTP `POST /work-items` 仍 in-process drain**，与 CLI 的「不 drain」分叉；
   CLI 幂等短接（`request_id`）也只存在于 CLI。⇒ 请继续只走 CLI。
2. **CLI 同 `request-id` 回放 `created=true`**（字段撒谎），`task_ids` 恒 `[]`（§2.3）。
3. **幂等维错配**：我们的唯一键是 `(source_type, source_tenant, source_item_id)` 原样值，
   而你们的键派生自 `exec_id`。**换 exec 重试 = 我们开两张单**（`cc-stand` 显式跳过内容指纹去重，
   也没有「同 tenant 同 title 短时间窗」防重）。你们 §6.1「每条需求只调用一次」若在产品上
   做不到（用户连发两次、崩溃后换 exec 重建），我们不会合并——**这条要你们知道**。
4. **tenant 大小写**：落库/幂等大小写敏感，路由匹配 casefold（§1 R9）。
5. **C-20 登记的内部旁路未闭**：进程内直接 `pipeline.admit(source_type="typo", title="")`
   仍可落库（不经契约）。你们不依赖，我们登记着。
6. **控制面 Web 尚无 source-route 页**（CLI/HTTP 已一等）；已登记为后续项。
7. **一个先前就红的测试**：`server/tests/test_aone_intake.py::test_personal_collection_does_not_advance_cursor_when_page_cap_is_exhausted`
   在本批之前的分支基线 `66ae6e34` 上同样红（我们已用独立 worktree 复核），属 Aone 采集分页的
   既有缺陷，与本次交接无关，不夹带修复。登记在此以免你们以为「task-intake 全绿」。

---

## 9. 对你们 §6 八条保证的回应

| # | 你们的保证 | 我们的回应 |
|---|---|---|
| 1 一次调用、exit 4 不改参重试 | 依赖 | 我们不设「每需求一次」计数器；exit 4 的语义已在 §2.1 收窄 |
| 2 argv 数组、多行单元素 | 依赖 | 我们按 argv 收口并实测过元字符不被解释（§1 R11、§2.8 进程安全） |
| 3 幂等键派生稳定 | **部分依赖** | 见 §8.3：换 exec 就是新单，我们不合并 |
| 4 不轮询不查询 | 依赖 | 我们不提供 wait/同步结果模式（R8） |
| 5 不回投 | 依赖 | 结构上已无回投腿（§5） |
| 6 同订阅单路径（不再建钉钉待办） | **不能只靠你们** | 我们侧无「同 tenant 同 title 时间窗」防重；大小写变体也会双开（§8.3/§8.4）。你们的门禁（`todo task create` 调用数为 0）是我们唯一防线 |
| 7 回执措辞门禁 | 不依赖 | 你们的门禁与我们无关，但 §2.3 说明为什么它仍然安全 |
| 8 bridge 从不构造我们的 argv | 不依赖 | 我们这边对应的守卫是 §2.8 进程安全（argv 数组 + `shell=False` + 动态值按业务语义校验） |

---

## 10. 符号名清单（行号漂移时以此为准）

`SourceType`（`server/contracts/common.py`）· `CollectWorkItemRequest`（含 `_title_not_blank`、
`_cc_stand_source_tenant_required`）· `AdmitResultView` · `WorkItemView.routing_code` /
`.routing_reason` / `.flow_disposition`（`server/contracts/api.py`）· `work_item_admit` /
`_parse_admit_request` / `_admit_validation_message`（`scaffold/product/work_item_lifecycle.py`）·
`require_request_id` / `REQUEST_ID_MAX_LENGTH`（`scaffold/product/_shared.py`）·
`uq_work_item_source_identity`（`server/persistence/models/work_item.py`）·
`Pipeline.admit`（`server/pipeline/composition.py`）· `CcStandAdmissionHandlers.apply_cc_stand_admission` /
`EVENT_CC_STAND_ADMISSION_UNMATCHED`（`server/pipeline/cc_stand_admission.py`）·
`RouteHandlers._handle_route`（`server/pipeline/route.py`）·
`RoutingService.route_by_source_scope` / `RoutingService.route` / `workspace_not_matched` /
`multiple_source_scope_matches`（`server/routing/service.py`）·
`list_latest_routing_signals`（`server/persistence/repositories/lifecycle.py`）·
`_views_with_routing_signals`（`server/work_items/query_service.py`）·
`create_source_route` / `disable_source_route` / `enable_source_route`（`server/routing/application.py`）·
`SourceRouteCreateRequest` / `SourceRouteView`（`server/contracts/source_routes.py`）·
`task-intake source-route`（`scaffold/product/source_route.py`）·
`EXIT_OK/EXIT_USAGE/EXIT_NOT_FOUND/EXIT_CONFLICT/EXIT_POLICY`（`scaffold/render.py`）·
`ClarificationNotifier.notify_opened` / `REASON_CHANNEL_RETIRED`（`server/collaboration/clarification_notify.py`）·
迁移 `21710328d172`（退役 topic 收敛）· 历史读模型 `WorkItemOrigin` /
`ExternalResultService.is_deliverable`（`server/contracts/external_consumers.py` 等，A5 已删）
