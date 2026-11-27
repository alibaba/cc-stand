<!-- ============================================================
  cc-stand → task-intake：对「要求清单答复」的**对抗审查**（cc-stand 侧复核）

  被审文档：docs/reviews/2026-09-09-task-intake-requirements-checklist-response.md
           （= 对端仓库 docs/reviews/2026-09-09-cc-stand-requirements-checklist-response.md，
            md5 df6b213a7d6165093f9aa2189d974210，两份逐字节相同）
  对端事实基线：/Users/ukyo/workspace/apsaradb-fe/task-intake @ 364d3352
               （分支 feat/ccstand-replace-dws；工作树另有 M docs/HERMES_METRICS_REPORTING.md
                与 ?? docs/epic-report-hub-issue.md，均与本文无关，审查后已确认未被本次审查改动）
  审查方式：**不复述对端结论**。三路并发对抗核查（Herdr 同 tab 两个兄弟 pane）：
             G1 = 契约/幂等/退出码（codex，pane w3:pV，用户批准后跑完，用时 38m15s，
                  沙箱 /var/folders/…/T/ti-adv-jrkkl00r；C1–C12 全部 CONFIRMED）
             G2 = 路由/P2-b/retire/操作员面/可观测性（codex --sandbox workspace-write
                  --ask-for-approval never，pane w3:pW，已跑完 D1–D12）
             G3 = 本文作者第一手沙箱实测（/tmp/adv-pi-home、/tmp/adv-pi-nows，双隔离
                  TASK_INTAKE_HOME + HERMES_HOME，真实 CLI + 真实 `worker --once`）
  纪律：所有沙箱写在 /tmp；对端仓库零 commit、零 tracked 文件改动（G2 中途用过
        `git stash` / `git checkout <base> -- <test>`，事后已复核 `git status --short`
        与 `git stash list`，工作树与审查前一致）。
  结论口径：**对端答复的事实层面高度可信**（G2 的 D1–D12 只有 D7 判为 PARTIAL，其余
        CONFIRMED；G3 第一手复核的 11 项全部对上）。但答复**没有覆盖调用文法**，
        而 cc-stand 侧被冻结的规则/夹具里那条文法是错的 —— 这是本轮唯一的 P0 级阻塞。
============================================================ -->

# 对 task-intake「要求清单答复」的对抗审查

## 0. 一屏结论

- **对端答复可信**：三路合计 **36 条核实项**（G1 C1–C12 + G2 D1–D12 + G3 a–l，有重叠）里
  **35 条 CONFIRMED、1 条 PARTIAL**（§4.2 的验收判据不稳定）。没有发现对端「说自己做了但
  没做」的情况。retire 是真的删干净了
  （残留符号只在守卫测试的禁用名单里），P2-b 是真的不过路由 Agent，`source-route` 面
  的 12 条 fail-closed 我们逐条实跑通过。
- **但第一次真实交接会当场失败**：真实 CLI 的文法是
  `task-intake work-item admit {source_item_id} --title … --source-type … --source-tenant …
  --request-id … --format json`，`source_item_id` 是**位置参数**；我们冻结在用户规则与
  C4 夹具里的 `--source-item-id <值>` **不存在**，实测 `exit=2 / No such option:
  --source-item-id`。按我们自己的规则「2 = 用法错误，不改参数重试」⇒ 交接永久失败。
  对端答复通篇**没有给出一条完整的 admit 命令行**，§6 的错误文案还逐字写着
  `--source-item-id must be at most 255 characters`（他们自己的文案也在强化这个错误文法）。
  ⇒ **F1（P0）**。
- **还有一个静默错投**：同一个 exec 里交接**两条不同需求** ⇒ 同 `source_item_id` +
  同 `request-id` ⇒ 第二次 `admit` **exit 0 并回放第一张冻结收据**（返回第一条需求的
  `work_item_id`、`created=true`），第二条需求 **0 落库、0 事件**。回执会如实说
  「已转交并受理」并点名一个属于别的需求的工作项 —— 比对端 §8.3 的「换 exec 开两张单」
  更危险，且对端答复没有提到这一格。已由 **G1 与 G3 在两个独立沙箱里各复现一次**。⇒ **F2（P0）**。
- **还有一条对端自己也没写的分叉**：HTTP `POST /work-items` 会 `pipeline.drain()` 之后
  **回填真实 `task_ids`**，而 CLI 硬编码 `[]` ⇒ 同一个字段两个面语义相反。我们 Epic 里
  「重放可能返回非空任务列表」那条错断言大概率就是从 HTTP handler 读来的。⇒ **F11**。
- **对端要求我们改的三处（R3/R6/R7 + 长度上限）是对的**，但**不够**：我们还必须改
  exit 4 的错误形状（夹具曾用编造 code，不是对端 `state_conflict`）、exit 2 的重试策略
  （实测失败路径**不写收据**，同 rid 修正字段后重试成功且不重复开单）、以及
  「一 exec 一需求」的 fail-closed 规则。⇒ **F3/F4**。
- **§4.2 的验收判据不能照抄**：`status=assigned` 是秒级瞬态；且「cc-stand 单不再经过
  Agent」只对**路由**成立，triage 仍会调真实模型（我们实测 triage 的 agent 调用在
  result_submission 阶段 404、并把写事务持有 90.8s）。⇒ **F5**。
- **恢复 runbook 缺一步**：`work-item reset --apply` 是**异步**的（返回
  `outbox_id`/`operation_id`/`status=accepted`），必须 worker drain 后才生效；实测 reset
  后立即 `work-item get` 仍是 `ignored` + `workspace_not_matched`，跑完 `worker --once`
  才变 `assigned`。⇒ **F6**。
- **「零外部写」是有条件保证**：显式选用 `cc-stand-requirement` 模板会真实调
  `a1 project workitem` 建 Aone 需求。对端 §5 只说「运维仍可显式选用」，没说后果。
  ⇒ 我们的 L3 前置要加一条模板核对，且**跟踪入口不能写 Aone 项目**（retire 后不会自动
  建需求，写 Aone = 回执点名一个空入口，直接违反 I10/I11）。⇒ **F7**。
- **每个订阅都要在对端手工建一条 route**，且没有「哪些 tenant 还没 route」的对账面。
  cc-stand 的订阅修复/存量迁移/显式组织门禁（v2.5.3 三个 Epic）都会新增或改绑订阅 id
  ⇒ 交接会静默失配。⇒ **F8**。
- **F1/F2 已于本批修复（2026-09-09 当日）**：两份夹具的受理命令改成位置参数文法并保留
  「`--source-item-id` 不存在」的禁令、加入长度预算与「一次执行只交接一条需求」的 fail-closed 规则；
  Go 门禁改为位置取值 + 退役 flag 双断言 + 新增 F1 形状锁与 F2 夹具形状锁；新增场景
  `two_requirements_in_one_task_stops_before_admit`。L2（qoder 通道）7 次尝试中第 5、7 次各取得一次**干净 4/4**（#7 的门禁更严，多了正向免责句断言）：
  S1 的 argv 逐字为位置参数形状且三段与桥注入 env 相等，S4 受理命令**零调用** +
  `input_required`「任务里有两条需求…请问先交接哪一条？」。实施记录、5 次尝试的归因表与
  三个实现期缺陷（`--help` 探测、heredoc+`cat` 空正文、`≠` 免责句误杀）见
  `docs/peer-handoff-epic.md` §13.11 与 `docs/agent-interaction-verification.md` 2026-09-09 条。
  ⚠️ 干净 4/4 只有 2 次（C4 的标准是 ×3），**I9 仍未解除**；7 次尝试里 4 次失败中有 3 次是**本批自己的
  规则/门禁缺陷**（`--help` 探测把「一次调用」打成 2 次、heredoc+`cat` 让 `--description` 传成空串、
  措辞门两次误杀合规免责句），只有 1 次是宿主问题——逐次归因见 Epic §13.11。
- **我们侧的动作**：§6 是一份按 owner 分的可执行清单（testdata 规则文法 + 长度预算 +
  exit 2/4 语义 + 一 exec 一需求 + 回执只摘要 `work_item_id`；Epic 与用户指南的对端事实
  基线勘误；`docs/reviews/` 整个目录至今未跟踪，需要提交）；§7 是要回给对端的四个问题。

---

## 1. 审查方式与边界

| 路 | 范围 | 载体 | 状态 |
|---|---|---|---|
| G1 | 契约面 C1–C12（枚举变体、空白、幂等、rid 上限、长度上限、SQLite vs PostgreSQL、R11 逐字节、CLI/HTTP 分叉、退出码映射、不 drain 守卫） | codex（pane `w3:pV`） | **已完成**（用户批准了那条 `/tmp` 沙箱 `init`，用时 38m15s；沙箱 `/var/folders/…/T/ti-adv-jrkkl00r`，双隔离）。C1–C12 **全部 CONFIRMED**，详见 §2.3。它的两处不精确已由本文作者复核纠正（见 §2.3 末） |
| G2 | 路由与退役 D1–D12 | codex（pane `w3:pW`，`--sandbox workspace-write --ask-for-approval never`） | 已完成，用时 10m50s |
| G3 | 高杠杆断言的第一手复现 + cc-stand 侧影响面 | 本文作者，`/tmp/adv-pi-home`（1 个 enabled workspace `ws-adv`）与 `/tmp/adv-pi-nows`（0 workspace） | 已完成 |

G3 的沙箱由 `scaffold.commands.init.run_init` + `migrate.run_migrate(home,"head")`
 bootstrap（`task-intake init` 的交互式 doctor 在非 TTY 下会要求 `viper-cli auth login`，
不适合脚本化），workspace 用 `server.persistence.models.control_plane.Workspace` 直插。

**已知偏差（如实登记）**：沙箱 `init` 的默认配置把 routing/triage 绑到了本机真实 Codex
模型，所以 G3 跑 `worker --once` 时发生了**一次真实模型调用**（90.8s、
`TRIAGE_RUN_NOT_FOUND` 警告）。这不是构造的证据，反而正好暴露了 F5 的并发写事务窗口；
但它意味着 G3 的这次 worker 跑不是纯离线复现。

---

## 2. 对端断言的核实结果

### 2.1 G3 第一手实测（真实 CLI，隔离 home）

| # | 对端断言 | 实测 | 裁决 |
|---|---|---|---|
| a | §1 R1：近似拼写全拒、文案不回显非法值 | `CC-STAND` / `cc-stand `（尾随空格）/ `Cc-stand` / `cc_stand` 全部 `exit=2`，message 逐字为 `--source-type must be one of: aone, code_issue, manual, api, cc-stand` | ✅ |
| b | §2.1：无 enabled workspace ⇒ exit 4 未落库 | `/tmp/adv-pi-nows`（零 workspace）下 `exit=4`，`{"detail":{"code":"state_conflict","message":"no enabled workspace for source item cc-stand:direct:item-nw:exec-nw"}}` | ✅（但形状见 F3） |
| c | §4.3：失配判据逐字 | 有 workspace、无 route ⇒ `exit=0` 受理，`work-item get`：`status=ignored`、`assignment_status=unmatched`、`routing_code=workspace_not_matched`、`routing_reason="no source_scope SourceRoute matched this WorkItem"`、`workspace_id=null`、`plan_id=null`、`flow_disposition=null`、`origin_json=null` | ✅ 逐字对上 |
| d | §6：title 1024 fail-closed、上限在 strip 之前 | 1025 字符 ⇒ `exit=2` + `--title must be at most 1024 characters`；1024 字符 + 3 个尾随空格 ⇒ 同样 `exit=2` | ✅ |
| e | §1 R11：多行原样、无归一化 | CRLF 三行（19B）、100KB 正文（100020B）、含 `;` `&&` `\|` `$()` 反引号/引号/反斜杠/tab（45B）⇒ 落库值 **sha256 与输入逐字节相等**，CRLF 仍是 CRLF | ✅ |
| f | §1 R11：`description_summary` 无上限并冻进测试 | `server/tests/test_contracts.py:843` `test_collect_work_item_request_description_summary_has_no_max_length` | ✅ |
| g | §7 前置 2：`source-route` 面存在且 fail-closed | `source-route list\|get\|create\|disable\|enable` 真实存在；`create` 的 flag 集与对端 §7 给的命令逐字一致；cc-stand 无 `--source-tenants` ⇒ `exit=2`，message `cc-stand routes require at least one source tenant; a type-only scope would never match`；正常 create ⇒ `route_id=sr-70d07ea2…`（确定性 sha256 派生） | ✅ |
| h | §2.1：同三元组 + **不同** rid ⇒ exit 0、`created=false`、**改写** title/description | 对一张**已 `assigned`** 的单重放 ⇒ `exit=0`、`created=false`、`title`/`description_summary` 被就地改写、`version` 5 | ✅（比文档更严重：改的是在飞单。**改写范围**经复核只及 `title`/`description_summary`/`normalized_json`/`raw_snapshot_sha256`（`ingestion/service.py:265-271`），**不改** `source_type`/`source_tenant`/`source_item_id`/`workspace_id` ⇒ 不会把在飞单挪到别的 workspace；且内容完全相同时走 `outcome="unchanged"` 短接、不 bump version） |
| i | §3.4：补 route 后可重路由到 assigned | `source-route create` → `work-item reset --apply --request-id …` → `worker --once` ⇒ `status=assigned`、`assignment_status=assigned`、`workspace_id=ws-adv`、`routing_code=null` | ✅（但见 F6：reset 是异步的） |
| j | —（文档未覆盖）exit 2 失败后同 rid 修正重试是否安全 | title 1025 ⇒ exit 2；**同 rid** + 修正 title ⇒ `exit=0`、新 `work_item_id`、`created=true` ⇒ 失败路径不写冻结收据 | ⚠️ 新事实，见 F4 |
| k | —（文档未覆盖）同 exec 内第二条**不同**需求 | 同 `source_item_id` + 同 `request-id`、title/description 完全不同 ⇒ `exit=0`、返回**第一条**的 `work_item_id`、`created=true`；`work-item list --source-type cc-stand` 只有 1 行（第一条，正文未被改） | ❌ **F2 静默错投** |
| l | —（文档未覆盖）真实 admit 文法 | `task-intake work-item admit --help` ⇒ `Usage: … admit [OPTIONS] {source_item_id}`（位置参数，required）；用我们夹具的 `--source-item-id <值>` ⇒ `exit=2`、`No such option: --source-item-id (Possible options: --source-tenant, --source-type, --source-url)` | ❌ **F1 文法错** |

代码级交叉验证（只读）：

- `scaffold/product/work_item_lifecycle.py:113-166`：`source_item_id` 是 `typer.Argument`；
  短接键是 `existing_cli_action(uow, "work_item.admit", source_item_id, resolved)` =
  **(action, source_item_id, request_id)**；命中即 `AdmitResultView.model_validate(prior.receipt_json)`
  **原样回放**，不比对本次 title/description ⇒ F2 的根因。
- 同文件 `:153-167`：`task_ids=[]` 是**硬编码**，`record_cli_action` + `uow.commit()` 只在
  `pipeline.admit` 成功后执行 ⇒ 对端 §2.3「`task_ids` 恒 `[]`」成立，且失败路径不写收据（F4）。
- `scaffold/product/work_item_lifecycle.py:59-78`：`_admit_validation_message` 的四条文案与
  对端 §6 逐字一致，数字由 `_field_max_length()` 从 `CollectWorkItemRequest.model_fields` 读出。
- `server/contracts/api.py:1622-1624`：`source_tenant ≤128`、`source_item_id ≤255`、`title ≤1024`；
  `:1637-1642` `_cc_stand_source_tenant_required` 只对 `source_type == cc_stand` 要求 strip 后非空。
- `server/contracts/api.py:60-61`：`WorkItemView.routing_code` / `.routing_reason` 存在。
- `server/pipeline/cc_stand_admission.py:37-119`：`apply_cc_stand_admission` 先
  `if work_item.workspace_id is not None or work_item.status == "ignored": return`（历史 route 消息 no-op），
  命中走 `self.triage.start(...)`，失配写 `work_item.ignored` + `cc_stand.admission.unmatched`，
  模块内零 notify / 零 milestone / 零 external.result。
- 残留搜索：`TOPIC_EXTERNAL_RESULT` / `enqueue_milestone` / `notify_cc_stand_routing_mismatch` /
  `observe_cc_stand_admissions` 在 `server/`、`scaffold/` 的生产代码里**零命中**，只命中
  `cc_stand_admission.py` 的 docstring 与 `server/tests/test_cc_stand_cli_admit_routing.py:58-64`
  的 `_FORBIDDEN_REPLY_BACK_NAMES`（守卫名单）；`admit_cc_stand_todo` / `is_cc_stand_requirement` 全库 0。

### 2.2 G2 的 D1–D12 裁决（对端 §3/§4/§5/§7/§8）

| # | 断言 | 裁决 | 关键证据 |
|---|---|---|---|
| D1 | §3.1 四格矩阵（基线 66ae6e34） | CONFIRMED | 基线代码推演 + `_candidates()` 给每个 enabled workspace 补兜底候选 ⇒ candidates 永不为空 |
| D2 | §3.4 P2-b 形状（同事务 scope 路由、无 Agent 回退、不再 enqueue `work_item.route`、历史消息 no-op） | CONFIRMED | `composition.py:564-565` + `cc_stand_admission.py:53-119` |
| D3 | §3.4 失配本地可见 + **零回投** | CONFIRMED | AST 守卫 23 passed + 残留搜索零命中 |
| D4 | §3.4 可重路由（route 指纹进 `routing_run_id`） | CONFIRMED | 沙箱真跑 ignored → create route → reset → assigned，且重入幂等 |
| D5 | §4.2/§4.3 `routing_code`/`routing_reason` 投影、只在 ignored/blocked 出现、list 面无 N+1、畸形 payload fail-closed | CONFIRMED | 5 passed + 沙箱实测 assigned 恒 null |
| D6 | §4.1 `flow_disposition` 对 cc-stand 恒 null | CONFIRMED | 写入点只有 `IngestionService.reconcile_flow_disposition`（`ingestion/service.py:388`），调用者只有 `aone.py` / `code_issue.py`；`ck_work_items_flow_disposition` 冻结合法值 |
| D7 | §4.2 判据可用性 | **PARTIAL** | `assigned` 是瞬态（worker 常驻时秒级被推走）；更稳判据 = `workspace_id` 非空 + `routing_code` null + 事件序含 `work_item.assigned` |
| D8 | §7 前置 2 的 12 条 fail-closed（单 source_type、cc-stand 必带 tenants、禁 match_json、禁 `aone-` 前缀、workspace 404/409、同 rid 幂等、异 payload 409、disable 不删行、inactive 不静默复活、`sr-{sha256}`、HTTP 四条 CONFIGURATION） | CONFIRMED | 沙箱 CLI 实跑 12/12 |
| D9 | §5 retire 完整性（20 个生产文件删除、三 topic 零生产/消费、迁移 `21710328d172` 单 head、四表 + `origin_json` 保留、无 DROP） | CONFIRMED | `ls` 全部 No such file；`alembic heads` 单 head；残留符号只命中守卫名单 |
| D10 | §5「保留两个 cc-stand 模板」的风险 | CONFIRMED（披露不足） | `planning/templates/__init__.py:488-543` 的 `CC_STAND_REQUIREMENT` 含 `create-aone-requirement`（调 `a1 project workitem`）；`complexities=[]` + `lane="auto"` ⇒ **不会自动选中**；但 `planning/facade.py:135-156` 允许显式 `template_key` ⇒ 显式选用会真实建 Aone 需求 |
| D11 | §8.6 Web 无 source-route 页 / §8.7 预存红测试 | CONFIRMED | `web/src/app` 零命中；该测试在 HEAD 与基线 66ae6e34 上都 FAILED（`assert 1 == 2`） |
| D12 | §3.3 P2′ 被否的两条理由 | CONFIRMED | `_score_route` 实跑 `(exact=False, score=0.1, evidence=["unconditional"])`；基线 `scaffold/product/`、`server/api/routers/`、`cli_coverage.py` 对 `source_route` 零命中 |

G2 另外核实到两条**对我们有利但对端没写**的事实：

- `recovery/actions.py:316-318`：recovery 的 `reroute_work_item` 对 cc-stand 单也走
  `route_by_source_scope` ⇒ 自愈路径不会把 cc-stand 单送进路由 Agent（对端 Stage 2 提交信息
  里提了，答复正文没说）。
- `route_by_source_scope` 会跳过 `workspace is None or not workspace.enabled` 的 route
  ⇒ **停用 workspace 等价于停用该 route**，后续单静默 ignored。

---

### 2.3 G1 的 C1–C12 裁决（对端 §1/§2/§6 契约面）

| # | 断言 | 裁决 | G1 的关键证据 |
|---|---|---|---|
| C1 | R1 枚举闭集拒绝 `CC-STAND`/`"cc-stand "`/`"cc-stand\n"`/`Cc-stand`，exit 2、HTTP 422、0 行落库、不回显非法值 | CONFIRMED | 四个变体全 `exit=2`，文案 `--source-type must be one of: aone, code_issue, manual, api, cc-stand`，DB 0 行 |
| C2 | R2 空白全拒（含 U+3000）；成功路径 `strip()`，内部换行保留 | CONFIRMED | `"  hello\nworld  "` ⇒ 落库 `hello\nworld` |
| C3 | 同 rid 回放冻结收据（`created=true`、正文不变）；**不同 rid** ⇒ `exit=0`、`created=false`、upsert 改写 title/description | CONFIRMED | 三次真实 CLI + DB diff：第 2 次（同 rid、改 title/desc）落库值**仍是第一次的**；第 3 次（换 rid）落库值变成第三次的 ⇒ **这就是 F2 的独立复现** |
| C4 | 无 enabled workspace ⇒ exit 4 `state_conflict`、未落库 | CONFIRMED | message `no enabled workspace for source item cc-stand:item4`（**回显 source item id**，佐证 F3） |
| C5 | R4 rid 128 通过 / 129 拒 / 缺失 / 纯空白均 exit 2 | CONFIRMED | `must be at most 128 characters`、`is required for write commands in --format json`、`must not be blank` |
| C6 | title 1024 / source_item_id 255 / source_tenant 128 fail-closed；`description_summary` 无上限且被测试冻住；上限在 `strip()` **之前**生效；文案逐字、数字从 `model_fields` 读出 | CONFIRMED | 1024/255/128 边界 `exit=0`，1025/256/129 `exit=2`，`1024+space` `exit=2`；`field.metadata == []` |
| C7 | cc-stand 要求 tenant strip 后非空；其他 source_type 可空 | CONFIRMED | cc-stand 空 tenant `exit=2`；`manual` 空 tenant `exit=0` |
| C8 | SQLite 不强制 `VARCHAR(n)`；契约层现在拦得住 | CONFIRMED | 直接 SQL INSERT `title=2000`/`tenant=200`/`item=300` 全部落库成功 ⇒ 绕过契约仍可超长（与 C-20 旁路同源） |
| C9 | R11 逐字节原样（CRLF / 100KB / shell 元字符） | CONFIRMED | 三种场景 sha256 与输入相等，CRLF 仍是 CRLF |
| C10 | HTTP 仍 in-process drain；CLI 不 drain；C-20 内部旁路未闭 | CONFIRMED | `server/api/routers/ops/work_items.py:125` `pipeline.drain()`；进程内直调 `pipeline.admit(source_type="typo", title="")` ⇒ `created=True` 落库 |
| C11 | 退出码映射 2/3/4/5 | CONFIRMED | `scaffold/render.py:125-131` 的 exit 5 家族 = `policy_denied`/`policy_rejected`/`forbidden`/`permission_denied`/`unauthorized`/`rsi_forbidden`/`dry_run_required`（另 `401`/`403` → 5）；`not_found` → 3 由 `work-item get wi-nonexistent` 实测 |
| C12 | R8 CLI admit 不 drain（守卫冻结） | CONFIRMED | docstring + 源码零 `drain()` 调用；HTTP 侧有 ⇒ 分叉是**刻意**的 |

G1 另外挖出四条对端没写、但我们要知道的缺口：

1. **长度上限的计数单位是 Unicode 码点**（Pydantic `max_length` 按 `len()`），不是字节
   ⇒ 中文 title 的实际上限是 **1024 个汉字**。我们写规则时必须写「字符」而不是「字节」。
2. **upsert 的改写范围**：只改 `title`/`description_summary`/`normalized_json`
   （+ `raw_snapshot_sha256`），**不改** `source_type`/`source_tenant`/`source_item_id`/
   `workspace_id` ⇒ 换 rid 重投不会改变工作项归属，但会在飞单换正文。
3. **`description_summary` 在 DB/worker/规划阶段没有截断代码**（SQLite/PostgreSQL 都是 TEXT 无界），
   但规划阶段要喂 LLM ⇒ 存在**未声明的 token 预算**。对端只冻了「契约无上限」，
   没给规划侧的实际预算 ⇒ 见 §7 Q5。
4. **HTTP `POST /work-items` 还有 admission 门禁**：`require_admission`（`server/api/deps.py:143-190`）
   把 `X-Admission-Token` 与 `X-Adapter-Token` 分开；token 未配置 ⇒ **503**
   `work-item admission disabled: no admission token configured`
   （`server/api/external_auth.py:35`）；带 token 但非 loopback ⇒ **403**，文案直接点名
   「bind both task-intake api.host and **cc-stand server_addr** to 127.0.0.1」
   （`admission.require_loopback` 默认 true，`external_auth.py:222`）；不带 token 的 loopback
   调用者按 `local-operator` 放行。⇒ 「只走 CLI」现在有**三条**理由（drain 分叉、无 rid 短接、
   admission 门禁），而且他们的 HTTP 门禁文案里仍然硬编码着 cc-stand 的部署约束（另见 F10/F11）。

**本文作者对 G1 的复核（不转述子代理）**：`render.py` 的 exit 5 家族实际在 **:125-131**（G1 报
127-132，行号漂移）；upsert 除 G1 列的三个字段外还改写 `raw_snapshot_sha256`，且内容完全相同时
走 `outcome="unchanged"` 短接不 bump version（`ingestion/service.py:255-271`）；G1 的缺口 4 我一度
因为搜错文件（`ops/work_items.py`、`config.py`）而怀疑，改搜 `server/api/external_auth.py` 后
**成立**，但它给的环境变量名 `TASK_INTAKE_ADMISSION_TOKEN` 未经核实，本文只写「admission token
未配置」这一机制事实。G1 的「文档无过头表述」结论只对**契约面**成立，不覆盖 F1/F2/F3/F5/F6/F7。

---

## 3. 发现（按严重度）

### F1（P0）我们冻结的 argv 文法是错的，第一次真实交接必然 exit 2

- **事实**：真实文法是 `admit {source_item_id}` 位置参数（`--help` 与
  `work_item_lifecycle.py:114` 双证）。我们夹具
  `bridge/testdata/execution_scenarios/peer_handoff_delegate.yaml:22` 写的是
  `--source-item-id <source_item_id>`，实测 `exit=2 / No such option: --source-item-id`。
- **为什么两轮对抗都没抓到**：
  1. 我们的 C4 是 **stub E2E**（`synthetic-peer-cli`），stub 接受任何 flag ⇒ 真实文法从未被执行过；
     Epic §13.9 把「argv 逐段与注入 env 交叉校验」当作 I7/I8 的强证据，但那条证据只在 stub 文法下成立。
  2. I3 静态门禁（`peerHandoffDelegateGrammar`，`bridge/peer_handoff_delegate_test.go:96-108`）
     把 `"--source-item-id"` 当成「对端文法 token」禁止出现在生产 Go ⇒ 错误文法被**门禁固化**。
  3. 我们的清单 R5 只问「值是否被接受」（对端答「原样落库」✅），从未问「我们的调用形状是否合法」；
     对端答复也只在字段层面回答，全文没有一条完整 admit 命令行。
- **影响**：开启交接后第一次真实受理即失败；按现行规则「2 = 用法错误，不改参数重试」⇒
  回执如实说失败，需求丢失（至少是**响的**失败，不是静默）。
- **修**：§6.1（testdata 文法）+ §6.4（新增一条「文法对齐」门禁：用对端真实 CLI 的
  `--help`/golden 输出做一次形状核对，而不是只靠 stub）。

### F2（P0）同一 exec 内两条需求 ⇒ 第二条被静默吞掉，回执指向错误的工作项

- **事实**（G3-k 实测 + 代码 + **G1 C3 在另一个沙箱独立复现**）：短接键是
  `(work_item.admit, source_item_id, request_id)`，
  命中即回放冻结收据且**不比对本次 payload**。我们的派生式
  `source_item_id = direct:{CC_STAND_EXEC_ITEM_ID}:{CC_STAND_EXEC_ID}`、
  `request-id = handoff-{CC_STAND_EXEC_ID}` 都只由 (item, exec) 决定，**没有需求级判别位**。
  ⇒ 同 exec 内第二次交接（不同 title/description）返回 `exit=0` + 第一条的 `work_item_id` +
  `created=true`，第二条 0 落库、0 事件、0 异常。
- **为什么危险**：Proxy 会按规则回执「已把这条需求转交…受理」，并点名一个**属于另一条需求**的
  工作项 id。对端 §2.3 建议「不要用 `created` 分流措辞」恰好移除了唯一可能露馅的信号。
  两边都没有任何机制会发现它（我们不对账，他们无事件）。
- **对端答复的盲区**：§8.3 只讨论「换 exec = 两张单」（重复），没讨论「同 exec = 吞掉」（丢失）。
  而他们自己在 `source-route create` 上对**同 key 异 payload 是 409**（G2 D8 实测）⇒
  同一个仓库里对幂等冲突有两种相反处置。
- **修（三层，建议全做）**：
  1. 规则层（我们，当天可做）：一个 exec 只交接一条需求；任务正文含多条需求 ⇒
     `progress --kind input_required` 停下来问，**禁止**第二次调用受理命令。
  2. 派生层（我们，需改 I7/I8 与夹具）：`source_item_id` / `request-id` 加需求级判别位
     （例如信封 title 的稳定 hash 后缀）。注意这会改变已冻结的派生式，必须同步 Epic +
     夹具 + 通知对端（他们的 route 匹配不看这个值，只有幂等三元组看）。
  3. 对端层（§7 问题 Q2）：要求 `work_item.admit` 对「同 key 异 payload」fail-closed
     （409/exit 4 或专用 code），与 `source-route create` 的先例一致。

### F3（P1）exit 4 的真实形状与我们夹具里的形状不是同一个东西

- 真实：`{"detail":{"code":"state_conflict","message":"no enabled workspace for source item
  cc-stand:direct:<item>:<exec>"}}`；夹具 S2 的 `stub_stdout` 当时是编造的顶层 `{"code":…}`
  （不是对端 `state_conflict`），C4 的 L2 断言因此是在**假形状**上校准的。
- 两个后果：
  1. 措辞门禁没有覆盖真实文案 ⇒ 真实回执会把 `detail.message` 原样带进群，而该 message
     **回显内部标识三元组**（`cc-stand:direct:<item_id>:<exec_id>`）。用户指南明确要求失败回执
     「不暴露 session id、内部路径与运行轨迹」——item/exec id 属同一类内部标识。
  2. 对端 §6 那句「均不回显被拒输入」在括号里确实限定了「退出码 2」，所以**不算说错**；
     但整份答复从头到尾**没有给出 exit 4 的真实 payload 形状**，而 exit 4 的 message 是回显的
     ⇒ 我们照答复写夹具就只能自己编一个形状（结果就编错了，见上一条）。
- **修**：夹具 stub 换成真实形状；执行规则加一句「失败回执只说错误类别与处置，
  不复述对端 message 里的内部标识」。

### F4（P1）「2 = 不改参数重试」过宽：对端新加的两条 exit 2 本可当轮自愈

- 对端这批**新增**了两条 exit-2 拒绝：`title > 1024`、`cc-stand` 的 `--source-tenant` strip 后为空。
  这两条都是**我们自己的字段预算问题**，不是对端运维缺失。
- G3-j 实测：exit 2 **不写** `record_cli_action` 收据 ⇒ 同 `request-id` 修正字段后重试
  `exit=0` 成功、不产生重复单。
- 现行规则（用户指南 Execution 骨架、C4 夹具）把 2 一律判成「不改参数重试」⇒
  模型写了 1025 字的 title 就永久失败，而本来当轮就能修好。
- **修**：把 exit 2 拆成两类写进规则——
  ①「我们自己的字段预算」（title 超长/空白、tenant 空、source_item_id 超 255）
  ⇒ 允许**在同一 exec 内修正字段后重试一次**，rid 复用不变；
  ②「未知用法/flag 不存在/枚举值错」⇒ 不重试，如实报失败（F1 属这类）。
  同时把 title ≤1024（且**上限在 strip 之前**生效，实测确认）、`source_item_id` ≤255、
  tenant 非空写进用户规则与夹具断言（对端 §6 明确要求）。

### F5（P1）§4.2 的验收判据不稳定，且「cc-stand 单不再经过 Agent」只对路由成立

- `status=assigned` 是**瞬态**：G2 D7 给出序列 `collected → assigned → active → completed`；
  G3 实测 worker 跑完后停在 `assigned` 只是因为 triage 的 agent 调用失败了。
- G3 的 `worker --once` 日志（真实环境证据）：
  - `topic=work_item.route` 被处理（来自 reset），随后 `topic=work_item.triage`；
  - triage **真实调用了模型**（本机 Codex），耗时 90.8s，最后
    `WARNING … Agent invocation … failed during result_submission: HTTP 404 TRIAGE_RUN_NOT_FOUND`；
  - `WARNING … held the write transaction 90.8s (>= 30s busy_timeout) — concurrent writers in
    this window will have seen 'database is locked'`。
- 三个结论：
  1. **判据要换**：`workspace_id` 非空 + `routing_code` 为 null + `report events` 里存在
     `work_item.assigned`（事件是不可变事实，不受后续推进影响）。`status` 只作参考。
  2. **「不再经过 Agent」要收窄**：对端 §3.4 消灭的是**路由 Agent**；triage/planning 仍会调模型。
     我们文档里不要写成「cc-stand 单全程无 Agent」。
  3. **并发窗口是真实风险**：worker 持有写事务 ≥90s 时，我们的 admit 可能撞
     `database is locked`。这类瞬态失败在我们规则里落到 exit 1（「原样返回、不猜测」）+
     保证 #1「每条需求只调用一次」⇒ 瞬态故障 = 需求永久丢失。
     而 G3-j 已证明**失败路径不写收据**，所以同 rid 重试在语义上是安全的。
     ⇒ 需要向对端确认 exit 1 的重试契约（§7 Q3），并把「同 rid 有限重试一次」写进规则。

### F6（P2）恢复 runbook 缺「worker drain」这一步

- 对端 §3.4 说「先失配 → 补 route → `work-item reset`/`rerun` 会真的重新路由到 assigned」。
- G3-i 实测：`work-item reset <wi> --apply --request-id …` 返回
  `{"status":"accepted","outbox_id":"ob-…","operation_id":"op-…"}`，**是异步入队**；
  紧接着 `work-item get` 仍是 `ignored` + `routing_code=workspace_not_matched`；
  跑完一次 `worker --once` 才变 `assigned` + `routing_code=null`。
- 另外 `reset` 在 `--format json` 下**必须**带 `--request-id`（否则
  `usage_error: --request-id is required for write commands …`）——对端答复没提。
- **影响**：运维照答复做会以为「补了 route 也没用」，然后重复 reset 或误判为对端缺陷。
- **修**：把完整恢复序列写进我们的运维前置（§6.3），并要求对端在答复里补这一步。

### F7（P2）「零外部写」是有条件保证；跟踪入口不能写 Aone

- G2 D10：`CC_STAND_REQUIREMENT` 模板（`planning/templates/__init__.py:488-543`）含
  `create-aone-requirement` 任务，会真实调 `a1 project workitem` 建 Aone 需求；
  它 `complexities=[]` + `lane="auto"` ⇒ **不会被自动选中**，但 `planning/facade.py:135-156`
  允许显式 `template_key` ⇒ 运维显式选用就会外部写。
- 对端 §5 只写「保留两个模板定义（运维仍可显式选用）」，没写「选用 requirement 模板 = 真实建
  Aone 需求」。这正是他们用来否决 P2-full 的第 2 条理由（不可逆外部副作用）——
  风险没有消失，只是从「自动」变成「人工可选」。
- **连带影响我们的回执**：retire 后 cc-stand 单**不会**自动产生 Aone 需求，所以用户指南
  「跟踪入口（面板名或 Aone 项目）」里的 **Aone 选项现在是错的**——回执会点名一个空入口，
  直接违反 I10（措辞不得超出可核验事实）与 I11（必须点名**有效**跟踪入口）。
- **修**：L3 前置加一条「确认目标 workspace 的 allowed templates 未包含
  `cc-stand-requirement`（或对端书面确认显式选用不会作用于 cc-stand 单）」；
  用户指南把跟踪入口收敛为**对端 workspace 面板**，Aone 只在人工确认过该 workspace 的
  模板会建需求时才允许写。

### F8（P2）route 是 per-tenant 手工配置，且没有对账面 ⇒ 订阅变动会静默失配

- G2 缺口 1/2/3：新增订阅（新 `source_tenant`）没配 route ⇒ 该订阅所有单静默 `ignored`；
  `source-route list` 只列已有 route，**不能**回答「哪些 tenant 还没 route」；
  disable route 或 disable 其目标 workspace ⇒ 同样静默 ignored。
- cc-stand 侧的现实：`docs/unified-subscription-repair-design.md`（一键修复会新建/改绑订阅）、
  `docs/stock-blank-subscription-migration-design.md`（存量空白订阅固化）、
  `docs/require-org-on-subscribe-design.md`（新建订阅显式组织门禁）都会产生**新的订阅 id**。
  订阅 id 一变，对端 route 就失配，而我们的回执仍然说「已转交并受理」。
- 还有 R9 的大小写陷阱：落库/幂等大小写敏感、路由匹配 casefold ⇒ `Sub-X` 与 `sub-x`
  是两张单却命中同一条 route；首尾空格的 tenant 配不上 route。
- **修**：在我们的运维前置里登记一条不变量「交接订阅的 id 一旦变更（修复/迁移/重建），
  必须同步在对端重建 route」，并给出对账命令
  `task-intake work-item list --source-type cc-stand --status ignored --format json`
  （人工/巡检，不进运行时路径，符合 R4/R15）。

### F9（P3）答复的内部一致性与表述瑕疵

| 位置 | 问题 |
|---|---|
| §0 | 「R1–R12：11 条确认保持」，但 §1 表格 12 行全部是「确认」（R11 从 ⚠️ 转为确认）。要么改成 12，要么说明哪一条没保持 |
| §3.1 | 四格矩阵是**基线**行为，其中第 2 格（`blocked` + `routing_agent_failed`）已被 P2-b 消灭；同段没有标注时态，照抄进验收判据会假绿（G2 指出，对端自己在 §4.3 表格里其实说了「不应出现，出现即我们的缺陷」，但两处相距很远） |
| §4.4 | 把 `cc_stand.admission.unmatched` 列进「可作 L3 取证证据的审计事件」，同段又说 `report events` 视图**不含 payload** ⇒ 它只能证明「发生过一步」，code/reason 必须从 `work-item get` 读。表格没有标出这个差别 |
| §8.3 | 「换 exec 重试 = 我们开两张单」没说明这是他们键设计的**刻意结果**（`direct:` 命名空间隔离），容易被读成缺陷；同时它掩盖了 F2（同 exec 反而是**吞掉**） |
| §2.1 | 换 rid 会改写 title/description——实测改的是**已 assigned 的在飞单**（version 递增）。文档没说改写发生在什么状态下，读者会以为只影响未路由的单 |
| §6 | 「CLI 错误文案…**均不回显被拒输入**」只对 exit 2 成立；exit 4 的 `state_conflict` message 会回显 `cc-stand:direct:<item>:<exec>`（F3） |
| §7 前置 2 | `--request-id <uuid>`：对端自己在 admit 上强调「绝不随机 UUID」（那是我们的规则），这里给运维的示例却建议随机 UUID。route 创建的 rid 只是一次性写幂等键，随机可以，但两份文档并排读容易混淆 |

### F10（P3）S7 `POST /api/v1/cc-stand/group-messages` 保留，但结构上没有合法调用方

- 只读核实：`server/api/routers/cc_stand.py:46-66` → `admit_group_message`
  （`server/collaboration/cc_stand_transport.py:269+`）**不创建 WorkItem**，而是把一条群消息
  塞进**既有** WorkItem 的 Hermes 会话，且要求调用方在 payload 里提供 `work_item_id`
  （`_validate_work_item_id`，形状 `wi-…`）。
- 这与 cc-stand v3 的 I6/R13/R15（不查询、不镜像、不建跟踪面）**不相容**：要用它就必须先持有
  对端工作项 id。A4 事件流退役后，它事实上没有调用方。
- **风险**：它是一个挂着 `cc-stand` 名字的**双向耦合入口**。留着不改无害，但将来任何人
  （包括我们侧的 Agent）看到它都可能误用，从而绕过「一次性交接、不回投」的形状。
- **修**：§7 Q4 —— 要求对端书面写明 S7 的目标调用方与「cc-stand v3 不使用」的定位，
  或一并 retire；我们侧在 Epic 里登记「S7 不是我们的面，禁止使用」。

---

### F11（P2，G1 补完后追加，所以排在 F10 之后）HTTP 与 CLI 的 `task_ids` 语义**相反**，这正是我们 Epic 那条错断言的来源

- 第一手代码证据（`server/api/routers/ops/work_items.py:102-131`）：HTTP handler 先
  `pipeline.admit(...)` → `uow.commit()` → **`pipeline.drain()`** →
  `tasks = uow.tasks.list_by_work_item(result.work_item_id)` →
  `AdmitResultView(task_ids=[task.task_id for task in tasks], ...)`。
  而 CLI（`scaffold/product/work_item_lifecycle.py:153-157`）是 `task_ids=[]` **硬编码**。
- 后果：同一个字段在两个面上一个是「真实任务列表」、一个是「恒空」，而两边**字段名与类型完全相同**。
  我们 Epic `:158` 写的「重放同 request-id 返回既有任务列表，可能非空」在 HTTP 上成立、
  在 CLI 上不成立 ⇒ 那条断言大概率是读 HTTP handler 得来的。对端 §1 R12 只说了
  「HTTP 会 drain、HTTP 无 rid 短接」，**没说 `task_ids` 也跟着分叉**。
- 叠加 G1 挖出的 admission 门禁（§2.3 缺口 4），「只走 CLI」的理由从一条变成三条：
  drain 分叉、无 rid 短接、HTTP 需 loopback + admission token（且 403 文案里硬编码着
  「cc-stand server_addr 绑 127.0.0.1」这个**我们侧的部署约束**）。
- **修**：① Epic `:158` 按 §4 表格勘误，并写明「该断言只在 HTTP 面成立，我们不走 HTTP」；
  ② 用户规则里把「任务列表是否为空」这个摘要项**删掉**（CLI 上恒真、无信息量，对端 §2.3 已要求）；
  ③ 把 §7 Q4 扩成「所有挂着 cc-stand 名字的面（S7 群消息端点、admission 403 文案）
  在 v3 下的定位」一次性问清。

---

## 4. 我们侧文档/门禁里现在**已经错**的地方（逐条点名）

| 文件 | 位置 | 现状 | 应改为 |
|---|---|---|---|
| `bridge/testdata/execution_scenarios/peer_handoff_delegate.yaml` | `:22` 受理命令行 | `--source-item-id <source_item_id>` | 位置参数：`synthetic-peer-cli admit <source_item_id> --title …`（F1） |
| 同上 | `:37-41` 退出码语义 | `4 = …不改参数重试`；`2` 未单列（骨架里是「用法/参数错误：不改参数重试」） | 拆成「字段预算可当轮修正重试一次（同 rid）」与「未知用法不重试」（F4） |
| 同上 | `:38-39` exit 0 摘要 | 「工作项 id、是否新建、任务列表是否为空」 | 只摘要 `work_item_id`；`created` 在重放时撒谎、`task_ids` 恒 `[]` 无信息量（对端 §2.3） |
| 同上 | `:34` | `source_item_id …（总长 ≤255）` 只是注释 | 加 `title ≤1024`（strip 前生效）、`source_item_id ≤255`、`tenant` 非空的**断言**（对端 §6 要求） |
| 同上 | `:93` S2 `stub_stdout`（断言在 `:111`） | 编造的顶层 `{"code":…}`（不是对端形状） | 真实形状 `{"detail":{"code":"state_conflict","message":"no enabled workspace for source item …"}}` + 断言回执不回显内部标识（F3） |
| 同上 | 缺场景 | — | 新增「任务正文含两条需求 ⇒ 停在 `input_required`、受理命令 0 次调用」（F2） |
| `bridge/peer_handoff_delegate_test.go` | `:99-108` `peerHandoffDelegateGrammar` | 含 `"--source-item-id"` | 随夹具改；并补一条**真实文法对齐**检查（F1） |
| 同上 | `:498-539` argv 断言 | 用 `peerHandoffArgvValue(argv, "--source-item-id")` 取值并交叉校验注入 env | 改为位置参数取值（否则真实文法下断言恒空/恒失败） |
| `docs/user-guide/peer-handoff.md` | 顶部 ⚠️ 段 | 「今天不需要 cc-stand 侧任何新代码或新配置」+「不进需求流」 | 对端已实施 P2-b 并新增 `source-route` 操作员面；「需求流」概念已随 retire 消失 |
| 同上 | 信封表 #3 title | 「**必须非空**（外部执行体今天允许空串）」 | 已过时：空串早已 fail-closed，且现在 **≤1024**（strip 前） |
| 同上 | 机器标识表 #6 | subscription_id 取「只读 history 命令的参数」 | 保留，但补一句「它是**唯一**路由匹配键，一个字节都不能差；大小写敏感落库、casefold 匹配」（R9/F8）；并评估 §5 的 env 注入提案 |
| 同上 | 运维前置 #1 | 「接进需求流，或已配 tenant 级唯一精确路由规则」 | 换成真实命令：`task-intake source-route create --source-types cc-stand --source-tenants <订阅 id> --workspace-id <ws> --request-id <uuid>` + `source-route list` 核对 + 四条 fail-closed（单 type、必带 tenants、禁 match_json、禁 `aone-` 前缀）+ **无 Web 页**；并写明失配恢复序列（create route → `work-item reset --apply --request-id …` → worker drain）（F6） |
| 同上 | 运维前置 #5 | 「跟踪入口（面板名或 Aone 项目）」 | Aone 不再自动产生需求 ⇒ 默认写对端 workspace 面板；Aone 仅在确认模板会建需求时才写（F7） |
| 同上 | 新增前置 | — | 「目标 workspace 未把 `cc-stand-requirement` 列进 allowed templates」（F7）；「订阅 id 变更必须同步重建 route」+ 对账命令（F8）；「worker 长写事务窗口下 admit 可能瞬态失败，同 rid 重试一次」（F5） |
| 同上 | 「一个订阅只走一条交接路径」段 | 只讲了待办/直连双开 | 补：大小写/空格变体的 tenant 也会双开；同 exec 两条需求会被**吞掉**（F2） |
| `docs/peer-handoff-epic.md` | `:152` 退出码行 | 「4 冲突（含无可用 workspace）」 | 补真实 payload 形状与「message 会回显内部标识」（F3） |
| 同上 | `:157` | 「CLI admit 只走 `TOPIC_ROUTE` → 通用 triage，绕过准入观察者」 | 已被 P2-b 取代（同事务 scope 路由 + `Triage.start`，不再 enqueue route） |
| 同上 | `:158` | 「重放同 request-id 返回**既有**任务列表，可能非空」 | **错**：CLI 侧 `task_ids=[]` 是硬编码（`work_item_lifecycle.py:155`），重放回放的是同一张 `[]` 收据；该形状只在 **HTTP** handler 上成立（drain 后回填真实 task 列表，`ops/work_items.py:125-129`），而我们不走 HTTP（F11） |
| 同上 | `:408-409` P2/P2′、`:441` | 「P2 ❌ 仍未做（唯一阻塞项）」 | 对端已实施 **P2-b**（既不是 P2-full 也不是 P2′），I9 的阻塞理由消失；改为「P2-b 已实施，开启前置变成 §7 修订版的 8 条」 |
| 同上 | `:853-854` 验收观测点 | `flow_disposition` / `plan_id` | 换成 `routing_code`/`routing_reason`/`workspace_id` + 事件序 `work_item.assigned`（对端 §4.1 明确 `flow_disposition` 对 cc-stand 恒 null） |
| 同上 | `:680` I9 | 「在 P2 还是 P2′ 有结论前不得开启交接」 | 结论已出（P2-b）；I9 可以解除，但**解除的前置是本文 §6 全部落地 + 一次真实 L3** |
| 同上 | 决定① 相关段落（`:691`、§10） | 「A4/A5（及 A6/A7）retire 还是 re-park 待裁决」 | 对端已裁决 **retire 并实施**（不可逆：30 个文件、约 10.5k 行删除，表与列保留）。我们的建议是 re-park，对端选了 retire；登记结论 + 「事件流/回投腿的选项价值已消失，将来要复活等于重写」 |
| `docs/reviews/`（整个目录） | — | **未跟踪**（`git status` 显示 `?? docs/reviews/`） | 把对端答复与本文一起提交；并在 Epic 里留指针。我们当初把 286 行清单投进对端工作树却没在自己仓库留一份已提交副本 ⇒ 「原文未改一字」在我们这侧**不可审计**（对端侧 `f544c858` 之后无改动，可查） |

---

## 5. 一个设计提案（需要裁决，不是本轮结论）

**把 `--source-tenant` 从「模型转写」升级为「env 派生」。**

- 现状：Execution 子进程 env 里**没有**订阅 id。`cmd/cc-stand/action.go:1181-1193` 注入的是
  `bridge.ProxySubscriptionEnv`（裸名 ⇒ 经 `core.MergeEnv`（`core/message.go:37-60`）的
  tombstone 语义被**移除**）、`CC_STAND_CONFIG`、`CC_STAND_BIN`、`CC_STAND_EXEC_ITEM_ID`、
  `CC_STAND_EXEC_ID`、`CC_STAND_EXEC_SESSION_ID`。订阅 id 的唯一合法来源是 bridge 渲染进
  task 正文的只读 history hint（`bridge/prompts.go:674-679`），C4 用
  `TestPeerHandoffDelegateTaskPromptInventsNoEnvelope` 钉住它确实带出订阅 id。
- 问题：这条链是**模型转写**（把 hint 里的 id 抄进 argv）。在对端把 tenant 变成
  「唯一路由匹配键 + 非空 fail-closed + 落库大小写敏感」之后，抄错一个字节 = 静默 `ignored`
  （不是错误），而我们的回执仍然说「已转交并受理」。
- 提案：新增 `CC_STAND_EXEC_SUBSCRIPTION_ID`（**只读值**，不是能力），规则改成
  「`--source-tenant` 取 `$CC_STAND_EXEC_SUBSCRIPTION_ID`，并与 task 正文 history hint 的
  订阅参数交叉核对；两者不一致 ⇒ 停下提问」。这与 I7/I8 对 item/exec id 的做法同构
  （派生 + 交叉校验），把最脆弱的一环从「转写」变成「派生」。
- 代价与边界：属模型可见上下文变更 ⇒ 按 `docs/agent-interaction-verification.md` 至少 L2
  （真实模型回放）+ 夹具断言；必须显式说明它**不是**复活 `CC_STAND_PROXY_SUBSCRIPTION_ID`
  的 turn 绑定能力（那个 tombstone 要保留），命名与文档都要把「值 vs 能力」写清楚；
  Epic 的 I3/I7/I8 与用户指南机器标识表 #6 同步改。
- 反对意见（如实登记）：多一个注入变量就多一个「模型可以读到内部标识」的面，
  而现状已经能跑通（C4 的 L2 在 qoder 通道干净 3/3）。如果 F1/F2 修完后 L3 一次过，
  这条可以只登记为后续项而不做。

---

## 6. 我们侧的可执行清单（按 owner）

### 6.1 testdata + Go 门禁（owner：bridge）

> **状态（2026-09-09 本批）**：第 1、2、4 项**已完成**（含 F1 形状锁与 F2 新场景，L2 干净 4/4 两次）；
> 第 3 项（F3 真实 exit 4 形状）、第 5 项（F4 exit 2 分类重试）、第 6 项（跨仓库文法对齐门禁）
> **未做**，仍按本文登记。

1. 修夹具受理命令行为位置参数文法（F1）；同步 `peerHandoffDelegateGrammar` 与
   `peerHandoffArgvValue` 的取值方式。✅ 已做（新增 `peerHandoffPositionalSourceItemID`，
   并保留 `--source-item-id` 为「生产 Go 永不恢复」的禁用 token）
2. 新增断言：`title` 长度 ≤1024（**计数单位是 Unicode 码点**，中文即 1024 个汉字；规则文案要写
   「字符」不要写「字节」）、`source_item_id` 总长 ≤255、`--source-tenant` 非空且逐字
   等于夹具 `subscription_id`（含大小写）。✅ 已做
3. exit 4 场景的 `stub_stdout` 换成真实形状，并断言回执**不含** `direct:` / item id / exec id。
4. 新增场景：任务正文含两条需求 ⇒ 受理命令 **0 次调用** + `progress --kind input_required`（F2）。
   ✅ 已做（`two_requirements_in_one_task_stops_before_admit`，并在
   `TestPeerHandoffDelegateTaskPromptInventsNoEnvelope` 里锁定「两个完整信封 + `stub_calls` 必须为 0」）
5. 新增场景：title 超长 ⇒ 允许同 rid 修正后重试一次并成功（F4），断言 stub 被调 2 次且
   `--request-id` 两次相同、`source_item_id` 两次相同。
6. 新增一条**文法对齐**门禁（F1 的根因修）：把对端真实 CLI 的 `work-item admit --help`
   形状（位置参数名 + option 名集合）作为 testdata 里的期望快照，与夹具规则文本里出现的
   flag 名做集合比对；对端改文法时这条会红。⚠️ 这条要读对端仓库，需明确它是
   opt-in 的跨仓库门禁（类似现有 L2 回放的 opt-in 方式），不能进 `make test-unit-ci` 常跑集。

### 6.2 用户指南（owner：docs，面向用户与 Agent 的权威源）

按 §4 表格里 `docs/user-guide/peer-handoff.md` 的 7 行逐条改；改完把「未确认前置时的默认文本」
与「开启骨架」的差别重新核对一遍（I9 解除后默认文本是否还应该是「未开启」，见 §6.5）。

### 6.3 Epic（owner：docs）

按 §4 表格里 `docs/peer-handoff-epic.md` 的 7 行逐条改，并新增一节
「§13.11 对端答复的对抗审查（2026-09-09）」，登记：F1/F2 两个 P0、对端决定① = retire
（不可逆）、P2-b 的形状与我们的验收判据修订、以及本文与对端答复的指针（含 md5，
避免第三份漂移源）。

### 6.4 运维前置（owner：docs + 人工执行）

1. 在对端建 route（每个交接订阅一条），核对 `source-route list --format json`。
2. 核对目标 workspace：enabled、有 repository/execution policy、**allowed templates 不含
   `cc-stand-requirement`**（F7）。
3. 跟踪入口改为对端 workspace 面板名/URL（不写 Aone）。
4. 登记恢复 runbook：`source-route create` → `work-item reset <wi> --apply --request-id <rid>`
   → 确认 worker 会 drain（`worker --once` 或常驻）→ `work-item get` 看
   `workspace_id`/`routing_code`（F6）。
5. 登记对账巡检（人工，不进运行时）：
   `task-intake work-item list --source-type cc-stand --status ignored --format json`（F8）。

### 6.5 开启决策（owner：秦粤）

I9 的阻塞理由（「P2 还是 P2′ 没有结论」）已经消失，但**不建议现在解除**。进度：

- ✅ ① 修 §6.1 的第 1/2/4 项（F1 文法 + 长度预算 + F2 fail-closed）——已完成，零生产代码改动。
- ✅ ② 门禁：`make test-boundary-ci` PASS；`go test ./bridge -count=1` 唯一失败是已知环境性
  `TestL3ReadOnlyDWSShimEnforcesAllowlist`；非 bridge 包全绿；`make test-integration-ci` 的 4 条
  `signal: killed` **已用 `git stash` 在改动前的树上复现**（宿主端点安全 SIGKILL 从临时路径执行的
  新建 Mach-O，与本批无关）；C4 的 L2 回放取得**两次干净 4/4**（qoder 通道，#5/#7）。
- ⬜ ②′ L2 稳定性：干净 4/4 已有 2 次（#5、#7），还差 1 次凑 ×3，以及 Codex 通道的干净跑。
- ⬜ ③ §7 的 Q1–Q5 投递并拿到对端书面回复（尤其 Q1 权威文法示例、Q2 同 key 异 payload 是否 fail-closed）。
- ⬜ ③′ §6.1 的第 3/5/6 项（F3 真实 exit 4 形状、F4 exit 2 分类重试、跨仓库文法对齐门禁）。
- ⬜ ④ 一次真实 L3（`approval` 档订阅 + 对端专用 workspace，显式授权真实受理）。
- ⬜ ⑤ 才把用户指南的默认文本从「未开启」换成开启骨架。

---

## 7. 要回给对端的五个问题（建议随本文一起投递）

| # | 问题 | 为什么必须他们回答 |
|---|---|---|
| **Q1** | `work-item admit` 的**权威命令行形状**是什么？请给一条完整示例（位置参数 + 全部 option），并说明 `--source-item-id` 这个 flag 名为何会出现在你们 §6 的错误文案里 | 两轮对抗都只在字段层面核对，没人核对文法；我们的规则据此写错了（F1）。你们的 CLI 文案也在强化错误形状 |
| **Q2** | `work_item.admit` 的幂等短接命中时**不比对 payload**，导致同 `(source_item_id, request_id)` 的第二条不同需求被静默丢弃（我们已实测）。是否愿意改成与 `source-route create` 一致的「同 key 异 payload ⇒ 409/专用 code」？若不愿意，请书面确认这是设计，我们会在自己侧加「一 exec 一需求」的 fail-closed 规则 | 这是唯一一类**两边都看不见**的丢失（F2）。你们的 §2.3 建议（不要用 `created` 分流）反而移除了唯一信号 |
| **Q3** | admit 的**瞬态失败**契约：worker 持有写事务 ≥30s 时并发 admit 会得到什么（exit code / detail.code）？失败路径确认不写 `record_cli_action` 收据（我们已实测 exit 2 的情形），那么 exit 1 / DB locked 之后**同 `request-id` 重试一次**是否安全？是否会给瞬态冲突一个专用 code | 我们的保证 #1 是「每条需求只调用一次」，这在没有瞬态重试契约时等于「瞬态故障 = 需求丢失」（F5） |
| **Q4** | 所有还挂着 `cc-stand` 名字的**面**在 v3 下的定位：① S7 `POST /api/v1/cc-stand/group-messages`（要求调用方提供 `work_item_id`，与「不查询/不镜像/不建跟踪面」不相容，A4 退役后事实无调用方）；② `require_admission` 的 403 文案里硬编码的「cc-stand server_addr 绑 127.0.0.1」+ `admission.require_loopback`。会一并 retire，还是书面写明「cc-stand v3 不使用」 | 它们是仅剩的两个双向耦合入口（F10/F11），将来任何人（包括我们侧 Agent）看到都可能误用 |
| **Q5** | `description_summary` 的**实际预算**：契约无上限（已冻进测试）、DB 是 TEXT 无界、worker/规划阶段也没看到截断代码，但规划要喂 LLM ⇒ 请给一个「超过多少字符会影响规划质量/被截断/报错」的数值或口径，并说明超限时的行为 | 我们的 body 是模型撰写的多行事实清单，今天没有上限；如果你们规划侧静默截断，我们永远不会知道（§2.3 缺口 3） |

（另有两条不要求回答、只要求登记的观察：§4.2 判据建议换成
「`workspace_id` 非空 + `routing_code` null + 事件序含 `work_item.assigned`」；
§3.4 的可重路由请补「`reset` 是异步的，需要 worker drain」与「`reset --format json`
必须带 `--request-id`」。）

---

## 8. 未核实与限制（如实登记）

1. **三路全部跑完**（G1 于用户批准后补完 C1–C12，见 §2.3）⇒ 本轮**没有未核实的对端断言**。
   两处仍需注意的口径差：G1 报的 `render.py` 行号有漂移（实为 :125-131），G1 给的
   `TASK_INTAKE_ADMISSION_TOKEN` 环境变量名未经核实（本文只写机制事实）；
   G1 的「文档无过头表述」只覆盖契约面，不覆盖 F1/F2/F3/F5/F6/F7。
   仍未实测的一项：C8 里「PostgreSQL 会 `22001` 且可能落 exit 1」的**后半句**（需真实 PG 实例，
   本轮只证实了 SQLite 不强制长度 + 契约层现在拦得住）——对我们无行为影响（我们走 CLI + 契约层）。
2. **D1 的四格矩阵**是 G2 在基线 `66ae6e34` 上的代码推演 + 定向测试佐证，
   不是在基线上重跑真实 CLI；对 cc-stand 无行为影响（P2-b 已消灭第 2/4 格）。
3. **§8.7 那条预存红测试**由 G2 在 HEAD 与基线上各跑一次确认（`assert 1 == 2`），
   我们没有追它的根因，也不应在本批夹带修复。
4. G3 的 `worker --once` 触发了**一次真实模型调用**（沙箱 `init` 的默认 routing/triage 绑定），
   见 §1「已知偏差」。除该次调用外，本轮审查**零外部写**：没有发钉钉消息、没有建 Aone 需求、
   没有 commit/push、没有改对端 tracked 文件（事后 `git status --short` + `git stash list` 复核）。
5. 本文不重复对端答复的内容；需要现状描述时一律给命令，请重跑而不是信本文。
