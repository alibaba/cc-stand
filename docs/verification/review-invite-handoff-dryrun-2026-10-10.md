# 交接预演真机演练：真实卡片 → 只读 dry-run（2026-10-10）

演练目标：用一张**真实邀请卡片**走交接规则的「写入前预览」，得到 routing / planning / notification
三段结论，验证零写入与可重放，并记录偏差。

方法：卡片取自本机 Code助手订阅的**收件箱存档**（真实消息，非注入）；规则文本取自 live 配置；
执行与独立复核由两个只读 Agent 完成（qodercli 1.1.67 `bypass_permissions`、cursor-agent 2026.10.01 `--yolo`）。
证据原始文件在 `/tmp/handoff-drill/qoder/`、`/tmp/handoff-drill/cursor/`。

状态：dry-run 段完成；真实卡片按规则停在第 3 步（`state=merged`），Proxy 全链路未跑（见 §6）；
发现 1 条 preview 规划段保真缺口（见 §5 F1）。

## 0. 环境

| 组件 | 值 |
| --- | --- |
| task-intake CLI / 运行中 app | `0.40.0`（`task-intake status` = healthy；`migration-status` current = head = `a9dae8f10733`） |
| cc-stand | `v2.6.6`，commit `1c95ee63`（= `main` = `origin/main`） |
| a1 身份 | `account=xs00002605`，`name=小数`，`emp_id=AI00002605` |
| 订阅 | `sub_c5753731883fc404481573df16ae0cbe9257e1fa550eafdb319ff0e5bbe392c6`（Code助手） |
| 规则来源 | `~/.cc-stand/config.yaml` 该订阅 `rules` / `execution_rules`（执行者逐字读取，14 010 字节） |

## 1. 演练对象（真实卡片）

- inbox item：`sub_c5753731883fc404481573df16ae0cbe9257e1fa550eafdb319ff0e5bbe392c6-rdllntcnac20o-1lh3oz8cv9ak9`
- 接收时间：`2026-09-22 15:17:01 +08:00`，状态 `ignored`（当时订阅尚未配置触发词与规则）
- 消息文本（逐字）：

```text
新建CR：【feat(acp): 接入 ACP v1 客户端，新增 acp_agent 运行时】 
仓库：apsaradb-fe/task-intake
分支： feat-acp -> master 
创建人：空想 
评审人：易敛,琉年,小数 
关注人：
https://code.alibaba-inc.com/apsaradb-fe/task-intake/codereview/30172070
```

- MR：`apsaradb-fe/task-intake` #`30172070`（`iid=268`，URL 里的 number 与 `mergeRequest.id` 相等）。
- 机器事实（`a1 repo mr view`，退出码 0）：`state=merged`；`sourceBranch=feat-acp`、`targetBranch=master`；
  `assignees[].username` = `yilian.wj`、`liuninggang.lng`、`xs00002605`。

## 2. 规则闸门（真实卡片逐条复跑）

| 规则步骤 | 判据 | 原始值 | 结论 |
| --- | --- | --- | --- |
| 0 能力预检 | `handoff-capabilities/v1` 且 `intents.mr_review_admit.available=true` | `schema_version=handoff-capabilities/v1`，`version=0.40.0`，三个 intent 全 `available=true`；`cc-stand handoff-id --help` 文本含 `stable-key` | 通过（但见 F4） |
| 1 URL | 正文恰好一条 `codereview/<id>` | `url_count=1` → `(apsaradb-fe, task-intake, 30172070)` | 通过 |
| 2 邀请族 | 含「新建CR」且含「评审人：」，且不含排除短语 | `has_new_cr=True`、`has_reviewer_label=True`；`CR评论/Re评论/CR中有新增commits/CR已通过/CR已合并` 全 `False` | 通过 |
| 3 身份 | `a1 auth whoami` 的 `account` 精确等于某个 `assignees[].username` | `xs00002605` ∈ assignees | 通过 |
| 3 状态 | `mergeRequest.state == opened` | `merged` | **不通过 → 停** |
| 5 事实（按规则顺序不发生） | toSha 非空、diff 可拼接 | `toSha=88fcfb1bf7c715303ad465541aeb8663fc0f129b`；`diffs` 32 项、拼接 247 047 字节、sha256 `8b89e11646bdaea035544f5d7cd8511ea88c4fd7100550879626875dc345cc18` | 事实可得，但规则第 3 步已停 |

结论：这条真实卡片今天**不会被交出去**；停在第 3 步的 `state` 闸。身份闸本身是过的
（`xs00002605` 精确命中），这也第一次在真机上验证了「AI 账号确实是可被指派、可被匹配的评审人」。

## 3. dry-run 段（三段结论）

规则第 6 步的预览命令（`--request-id` 是规则给的 `preview-` 前缀值；dry-run 不消耗它）：

```sh
task-intake work-item admit --dry-run preview-mr-30172070-88fcfb1bf7c7 \
  --title "评审 apsaradb-fe/task-intake 30172070" \
  --description "repository=apsaradb-fe/task-intake
number=30172070
state=merged
source_branch=feat-acp
target_branch=master
head_commit=88fcfb1bf7c715303ad465541aeb8663fc0f129b
policy_version=1
provider=aone
connector_id=a1
detail_url=https://code.alibaba-inc.com/apsaradb-fe/task-intake/codereview/30172070
diff_file=/tmp/handoff-drill/qoder/05-diff-file
assignee_username=xs00002605" \
  --source-type cc-stand \
  --source-tenant sub_c5753731883fc404481573df16ae0cbe9257e1fa550eafdb319ff0e5bbe392c6 \
  --request-id preview-mr-30172070-88fcfb1bf7c7 \
  --format json \
  --mr-review-connector-id a1 --mr-review-provider aone \
  --mr-review-repository apsaradb-fe/task-intake --mr-review-number 30172070 \
  --mr-review-source-branch feat-acp --mr-review-target-branch master \
  --mr-review-head-commit 88fcfb1bf7c715303ad465541aeb8663fc0f129b --mr-review-policy-version 1 \
  --mr-review-diff-file /tmp/handoff-drill/qoder/05-diff-file
```

回执（退出码 0，stderr 空；sha256 `770a1423ddc7ee476ffbfe2f71a320ab4074dce4c9d2dbb9c5783fdc34337ca6`）：

```json
{
  "schema_version": "work-item-admit-preview/v1",
  "routing": {
    "outcome": "matched",
    "workspace_id": "ws-cr-code-022d45c144",
    "routing_code": null,
    "reason": "Matched an unambiguous source_scope SourceRoute 'cc-stand-code-assistant-cr-review'",
    "candidates": [
      {"workspace_id": "ws-cr-code-022d45c144", "route_id": "cc-stand-code-assistant-cr-review",
       "exact": true, "score": 10.0, "evidence": ["source_scope"]}
    ],
    "conflicts": []
  },
  "planning": {
    "outcome": "needs_human",
    "template_key": null,
    "template_version": null,
    "match_mode": "fixed_workflow_template",
    "tasks": [],
    "reason": "task_type and complexity have not been triaged"
  },
  "notification": {
    "target_subscription": "sub_c5753731883fc404481573df16ae0cbe9257e1fa550eafdb319ff0e5bbe392c6",
    "blocking_step": "none",
    "keys": [
      {"key": "coder.blocked", "verdict": "would_send", "reason": "…门禁 / 目标 / 白名单 / 频次四腿全部通过"},
      {"key": "coder.ready", "verdict": "would_send", "reason": "…"},
      {"key": "delivery.landed", "verdict": "would_send", "reason": "…"},
      {"key": "reviewer.blocked", "verdict": "would_send", "reason": "…"},
      {"key": "reviewer.ready", "verdict": "would_send", "reason": "…"},
      {"key": "user-tester.blocked", "verdict": "would_send", "reason": "…"},
      {"key": "user-tester.ready", "verdict": "would_send", "reason": "…"}
    ],
    "fix_command": null
  }
}
```

（`keys[].reason` 原文为「…会发出：门禁 / 目标 / 白名单 / 频次四腿全部通过」，此处省略重复前缀。完整原文在
`/tmp/handoff-drill/qoder/06-dryrun.json`。）

三段读法：

- **routing = matched**：命中 `ws-cr-code-022d45c144`（CR 评审（Code助手）），唯一来源域路由
  `cc-stand-code-assistant-cr-review`，无冲突。67 天前的 `MULTIPLE_SOURCE_SCOPE_MATCHES` 问题不再出现。
- **planning = needs_human**：`template_key=null`，原因是「未分诊」。这不是「会落到默认模板」，是 preview 的
  已知缺口 —— 见 F1。
- **notification = 不会拦**：`blocking_step=none`，七个键全部 `would_send`，`fix_command=null`。
  9-30 时代的 `undeliverable(not_whitelisted)` 已不存在。

## 4. 零写入与可重放（独立复核）

零写入 —— 复核 Agent 用自己的只读连接在重放前后计数（`file:…?mode=ro`），七表完全一致：

| 表 | before | after | 相等 |
| --- | --- | --- | --- |
| `work_items` | 17 | 17 | yes |
| `routing_runs` | 11 | 11 | yes |
| `tasks` | 47 | 47 | yes |
| `workflow_template_selections` | 15 | 15 | yes |
| `outbox_messages` | 2865 | 2865 | yes |
| `operator_actions` | 46 | 46 | yes |
| `lifecycle_events` | 2151 | 2151 | yes |

可重放 —— 执行者与复核者各自独立跑同一条命令（复核者逐字重放 `06-dryrun.cmd`），两份回执
**逐字节相同**：`cmp` 退出码 0、差异字节 0，sha256 两边都是
`770a1423ddc7ee476ffbfe2f71a320ab4074dce4c9d2dbb9c5783fdc34337ca6`。

契约核对（对照 `docs/sdd/2026-09-30-admit-dry-run.md` §3 与 0.40.0 `WorkItemAdmitPreviewView`）：
`schema_version`、三段键名、`routing.outcome` 枚举、`planning.template_key`（允许 `null`）、
`notification.blocking_step`、`keys[].verdict` 枚举、`fix_command`（允许 `null`）全部符合；
回执比 SDD 示例多 `planning.outcome` / `planning.reason` 两个键（0.40.0 契约里有）——见 F5。

## 5. Findings

### F1（重要）preview 的 planning 段跳过分诊，给不出真实模板

dry-run 报 `needs_human` / `template_key=null`，但同一输入走真实 admit 时会选到固定的
`mr-review@2`。这是 preview 与真实路径的**保真缺口**：

- preview 侧：`server/work_items/preview.py:253-278` 的 `_planning_segment` 直接调
  `plan_work_item(dry_run=True)`，**不调用 `triage.start`**。
- 真实侧：`server/pipeline/cc_stand_admission.py:156` 在 source_scope 命中后调用 `triage.start`；
  `server/triage/service.py:252-282` 对带 `mr_review` / `mr_review_target` 事实的卡套用确定性的
  `review_default` 规则（不调 Agent），`server/triage/result_finalization.py:200-214` 写入
  `task_type=research` / `complexity=C0` 并 enqueue plan；随后 `plan_work_item` 读到 triage，
  `server/planning/facade.py:356-370` 选中工作区固定模板 `mr-review`。
- 而 `facade.py:326-337` 在「有固定模板但 triage 为空」时正是返回此回执里的
  `needs_human` + `task_type and complexity have not been triaged`。

也就是：preview 事实上调用的是「分诊后的 plan 函数」，却没有做分诊。SDD §7 写的是
「同输入 → 预览的 workspace/template 与真实 admit 的结论逐字相等」，这一条对 MR 评审卡不成立，
而「落到哪个工作空间、用哪个模板、通知会不会响」里的第二问正是本次要回答的问题。本机工作区
`ws-cr-code-022d45c144` 的 `fixed_workflow_template_key=mr-review`、`environment_json` 无
`triage_policy`（`explicit_mode` 为空 ⇒ 确定性规则会生效），所以这不是配置特例。

补充（同一轮复核）：仓库里已有
`tests/server/work_items/test_admit_preview.py::test_preview_planning_is_honest_while_triage_has_not_decided`，
断言「预览 = 未分诊行上直接调 `plan_work_item` 的结论」，其 docstring 给出的理由是
「模板由预览不能问的 Triage Agent 决定」。这条理由对 MR 评审卡在 0.40.0 之后不再成立：
`speedup/mr-review-triage-skip`（`d6a1eacc`）已把评审邀请的分类改成确定性规则
（`review_default` → research/C0，不调 Agent），预览本可以只读复算，却仍按「要问 Agent」处理。
那条 parity 测试也只对未分诊行调 `plan_work_item`，没有跑 pipeline 的 triage→plan 全序，
所以端到端差异不会被它发现。

建议（择一）：preview 在 planning 段前跑同一确定性分诊（纯函数、不调 Agent），
或把 §3/§7 的承诺改写成「planning 段是分诊后的规划，预览不含分诊」，并把
`_planning_segment` docstring 里「mirror the plan Outbox handler exactly」的说法收窄
（它镜像的是 plan 调用本身，不是 handler 的前置状态）；同时把上面那条 parity 测试补成
「跑真实 pipeline 的 triage→plan 全序再与预览比对」。

### F2 预览回执本身不会拦住一张已合并的 MR

该回执 `routing=matched`、`notification.blocking_step=none`，规则第 6 步的两个判据都过。
真正拦住它的是规则第 3 步的 `state == opened`，那一步在预览之前。调用方若跳过身份/状态闸、
只读 preview 就继续，会把已合并的 MR 当成可以继续取 `handoff-id`。这是规则顺序的正确性依赖
（第 3 步必须先跑），值得在消费方文档里写死。

### F3 `handoff capabilities.identity.account` 与 `a1 auth whoami` 不是同一字段

能力面回 `identity.account=ukyo`（本机走 config→env→OS 用户链），`a1 auth whoami` 回
`account=xs00002605`。规则的身份闸只用后者，agent 也只用后者，当前无影响；两处同名不同源，
容易被误当成同一个身份值。

### F4 `cc-stand handoff-id --help` 退出码是 1

用法文本写在 stderr、stdout 为空，`-stable-key` 出现在 stderr。规则第 0 步只要求「帮助文本出现
`stable-key`」，所以通过；但退出码 1 对任何按退出码判定的消费方都是假失败。当前是文本检查，未受影响。

### F5 SDD §3 的 planning 示例与实际字段集合不一致

SDD §3 的 planning 对象只有 `template_key` / `template_version` / `match_mode` / `tasks`；
0.40.0 的 `WorkItemAdmitPreviewView`（`server/contracts/api.py:2239` 起）还有 `outcome` / `reason`，
回执也有。契约是「只增不改」，回执没错；SDD 示例该同步。

未发现：dry-run 前后七表行数变化；两次执行的字节差异；`mr_review_admit` 不可用；
URL 多于一条；邀请族判错；whoami 不在 assignees 里。

## 6. 未覆盖 / 遗留

- **Proxy 全链路（真实卡片 → dry-run → handoff-id → admit）未跑**。原因：全量扫描 145 个仓库，
  `a1 repo mr list --mine review --state opened` 命中 **0** —— 本机 a1 身份（`xs00002605`）当前没有
  任何 open MR 评审指派；收件箱里最新的真实邀请卡片就是 §1 这张，其 MR 已在 9-22 之后合并。
  唯一能真正走完的路径是给一张 open MR 把「小数」加为评审人（外部写操作，需要 owner 授权），
  之后规则第 3 步才会放行。本演练没有做这个写操作。
- 新 head 轮次（`round+1`）未触发；同目标折叠未在真实卡上复现（这两项有单测/集成覆盖，
  见 `tests/server/mr_review/test_mr_review_target_rounds.py`、`test_mr_review_derived_target_integration.py`）。
- 本次 dry-run 的三段结论来自生产判定函数；`planning` 段的保真问题（F1）修掉后应重跑本演练。
- **身份口径决定这条链路基本没有流量**：规则第 3 步只认「本机 `a1 auth whoami` 的 account ∈
  MR assignees」。本机 account 是 AI 账号 `xs00002605`（小数），而日常 MR 的评审人多为人类账号
  （`songyang.psy` 等）。结果是：只有明确把「小数」加进评审人的 MR 才会被交接；9-22 之后再无
  此类指派。若期望「邀请我（人类账号）的 MR 也交给 AI」，需要扩展身份口径（接受人类账号，或换
  机器身份 / 加映射），这是产品取舍，不在本演练范围内。

## 7. 复现

```sh
# 能力面
task-intake handoff capabilities --json

# 机器事实
a1 auth whoami --format json
a1 repo mr view 30172070 --repo apsaradb-fe/task-intake -f json
a1 repo compare master...feat-acp --repo apsaradb-fe/task-intake --include diffs -f json
# diffs[].diff 按序拼接 → 非空 UTF-8 普通文件，sha256 8b89e11646bdaea035544f5d7cd8511ea88c4fd7100550879626875dc345cc18

# 只读预览（第 3 步 dry-run 段；完整命令见 §3）
task-intake work-item admit --dry-run preview-mr-30172070-88fcfb1bf7c7 --title … --description … \
  --source-type cc-stand --source-tenant sub_c575…392c6 --request-id preview-mr-30172070-88fcfb1bf7c7 \
  --format json --mr-review-connector-id a1 --mr-review-provider aone \
  --mr-review-repository apsaradb-fe/task-intake --mr-review-number 30172070 \
  --mr-review-source-branch feat-acp --mr-review-target-branch master \
  --mr-review-head-commit 88fcfb1bf7c715303ad465541aeb8663fc0f129b --mr-review-policy-version 1 \
  --mr-review-diff-file <diff 文件>
```

零写入核对（只读连接）：

```sh
sqlite3 "file:$HOME/.task-intake/data/task-intake.db?mode=ro" \
  "select 'work_items',count(*) from work_items union all select 'routing_runs',count(*) from routing_runs union all select 'tasks',count(*) from tasks union all select 'workflow_template_selections',count(*) from workflow_template_selections union all select 'outbox_messages',count(*) from outbox_messages union all select 'operator_actions',count(*) from operator_actions union all select 'lifecycle_events',count(*) from lifecycle_events;"
# 演练前后的值：17 / 11 / 47 / 15 / 2865 / 46 / 2151
```
---

## 8. 后续：2026-10-14 全链路验收（G2）

前提：task-intake `0.43.0`（含 §5 F1 的预演修复）、cc-stand `v2.6.7`（`1c81534dd`）均已上线；
规则身份口径按 owner 裁决改为「接受人类账号」并导入 live 订阅（`rules`/`execution_rules`
`sha256 37844d5c…`、`reply_rules` `b654326d…`；备份 `~/.cc-stand/config.yaml.bak.human-account-20261014-203742`）。

演练对象：真实 open MR `apsaradb-fe/task-intake` #`30333934`（`state=opened`；assignees
易敛/yilian.wj、秦粤/songyang.psy；17 文件 / 15726 字节；head `5a5592649499e10fd9d25d39fb6723341a58f6cf`）。
卡片按真实格式注入 Code助手 订阅（`send_policy` 临时 `approval`，轮次结束后已恢复 `auto`；
注入走 owner 控制面，见 §8.5）。

### 8.1 Proxy 实跑链（轮次事件原文）

| 规则步 | 实际命令（截断） | 结果 |
| --- | --- | --- |
| 0 | `task-intake handoff capabilities --json` | `0.43.0`，三个 intent 全 `available=true` |
| 0 | `cc-stand handoff-id --help \| grep -i stable-key` | 命中，退出码 0 |
| 3 | `a1 auth whoami --format json` | `xs00002605` |
| 3 | `a1 repo mr view 30333934 …` | `state=opened`；assignees 含 `songyang.psy` → **新口径首次在真机生效** |
| 5 | `a1 repo compare master...task-intake/wi-f1d2b376… --include diffs -f json` | 17 个 diff，按序拼接写入 `/tmp/cc-stand-cr-30333934.diff` |
| 6.5 | `task-intake work-item admit --dry-run preview-mr-30333934-5a5592649499 …` | 见 §8.2 |
| 7 | `cc-stand handoff-id --title … --stable-key mr-30333934-5a5592649499 …` | `request_id=hid_87c11f0f30ed075078cf22cee24dd414` |
| 8 | `task-intake work-item admit hid_87c11f0f… --request-id hid_87c11f0f… --mr-review-*×9` | 见 §8.3 |
| — | `cc-stand subs message --to sub_6c14ae…`（结果回传请求方订阅）→ `cc-stand ignore` | 轮次终态 `ignored`（内部委派已处理，无需对外回复） |

### 8.2 dry-run 回执（0.43.0 复跑同参，完整 JSON 存证据目录）

```json
{"schema_version": "work-item-admit-preview/v1",
 "routing": {"outcome": "matched", "workspace_id": "ws-cr-code-022d45c144",
             "reason": "Matched an unambiguous source_scope SourceRoute 'cc-stand-code-assistant-cr-review'"},
 "planning": {"outcome": "planned", "template_key": "mr-review", "template_version": 2,
              "match_mode": "fixed_workflow_template",
              "tasks": [{"task_key": "mr-reviewer", "role_key": "mr-reviewer", "profile_id": "default-mr-reviewer"}]},
 "notification": {"blocking_step": "none",
                  "keys": ["coder.blocked","coder.ready","delivery.landed","reviewer.blocked","reviewer.ready","user-tester.blocked","user-tester.ready"],
                  "verdicts": "全部 would_send"}}
```

`planning=planned / mr-review@2` 就是 F1 修复后的预期答案（修复前是 `needs_human` / `template_key=null`）。

### 8.3 admit 回执与落库事实

```json
{"work_item_id": "wi-cfbe1a982d304c30be0d6f483e325f67", "task_ids": [], "created": true,
 "routing_status": "matched", "routing_code": null, "routing_reason": null,
 "review_target_id": "mr-target-8c334b6326a65be4bfc8588e7e93abe9", "round": 1}
```

- `work_items`：`wi-cfbe1a982d304c30be0d6f483e325f67`，`active`，`ws-cr-code-022d45c144`，
  `source_item_id=hid_87c11f0f30ed075078cf22cee24dd414`。
- `normalized_json.mr_review_target`：`target_key=aone:apsaradb-fe/task-intake#30333934`，
  first/current head `5a559264…`，`round=1`；`review_policy.publish_mode=disabled`。
- `work_item_relations`：`review_target` 一行，业务键 `aone:apsaradb-fe/task-intake#30333934`。
- 生命周期：`collected → routing → routed → assigned → triage_started → triage_completed →
  triage_applied → plan_recovery_queued → planned → active → workflow_run.materialized →
  task.ready → task.dispatched → task.running`；`mr-reviewer` 任务已开始执行（只读评审）。

### 8.4 途中 fail-closed 证据（第一张卡）

先用 MR 30461432 注入：`a1 repo compare` 返回 `diffs: []`（其内容已在 master），Proxy 按规则第 5 步
「缺 diff → 不交接」回「未交接：MR 30461432 …拿不到 diff」，**未写任何工作项**（`work_items` 保持 17）。

### 8.5 本轮环境修复（与本仓代码无关，但阻塞过链路）

| 现象 | 根因 | 处置 |
| --- | --- | --- |
| 注入需要 owner 控制而失败 | 10-13 升级重写 launchd plist 时丢了 `CC_STAND_OWNER_CONTROL_TOKEN`，server 端为空 | 补回 plist（备份 `com.cc-stand.server.plist.bak-20261014-204953`），重载 daemon |
| Proxy 轮次卡死 15 分钟 | hermes 发 `reasoning_effort: none`，本地网关只收 `low/high/max`，400 后不重试 | `~/.hermes/config.yaml` 的 `agent.reasoning_effort` 设为 `high`（备份 `config.yaml.bak-20261014-215228`） |
| 第 5 步 `a1 repo compare` 失败 | Proxy 走 `/Users/ukyo/.qoderwork/bin/a1`（v0.2.49，2026-08-18，无 `compare` 子命令） | 该拷贝升级为 `0.2.74`（备份 `a1.bak-0.2.49-20261014-215733`） |

### 8.6 遗留

1. **规则的 a1 前置没有在第 0 步检查**：a1 版本（`repo compare` 可用性）不在能力预检里，本次靠第 5 步
   才暴露；建议并入规则第 0 步，或做成 cc-stand 的自端能力面（Epic S3）。
2. 内部消息（`subs message` 注入）的轮次终态是 `ignored`（Proxy 把结果回传请求方订阅）；验收观察应看
   `work_items` 与轮次事件，而不是聊天回复。
3. S3（自端能力机器可读面）与 Epic 的其它裁决项仍未实施；§7 的复现段仍以 10-10 的 MR 30172070 为例。
