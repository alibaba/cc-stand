# 可行性核验：钉钉「Code助手」CR 邀请 → cc-stand 编排 → task-intake MR Code Review（a1-mr-review）

> 历史诊断记录。当前交接方案见 [CLI 交接](../peer-handoff-epic.md)，本文的旧实现状态和改造建议不作为当前实施要求。

> 类型：只读诊断报告（未修改任何配置、数据、流程状态；未触发任何外部写入）。
> 时间：2026-09-16 21:49 CST。
> 目标流程：cc-stand 监听「Code助手」单聊 → 命中「邀请秦粤评审 `apsaradb-fe/task-intake` 的 CR」→
> 编排执行 → 用 `a1-mr-review` 技能完成 MR Code Review。
> 原诊断参考 task-intake 仓的 `docs/ARCHITECTURE.md` §5.13 与
> `docs/cc-stand-collaborate-use.md`；本文只记录当时实测事实与缺口。

> **⚠️ 勘误与时效（2026-09-17 追加，原文不改）**：本文全部结论建立在**写作时的那台机器**（`/Users/pusongyang`，
> task-intake 0.29.0，cc-stand v2.6.2@`e4a75ea8`，a1 0.2.68，人类本人身份）。
> 在第二台实例（MacMini，task-intake **0.30.0**，cc-stand **v2.6.2@`342b4b3be`** == HEAD，a1 0.2.66，**数字员工身份**）
> 复测后：① §1 的「源码落后运行时」口径警告、P2-10（`:8420` 绑定面）、P2-11（cc-stand 不在 PATH）、
> E27（`subs show <id> --json` 出 YAML）、§2.7 B7（对端回程通道未接管）**均已闭合**；
> ② §4.1「配置已于 2026-09-16 22:53–23:00 执行完毕」是**机器级**事实，第二台实例上 0/5 步存在；
> ③ §1 的「`a1 CLI` 0.2.68」是**那台机器安装的版本**，不是技能绑定版本——技能自述核对基线是 **0.2.66**
> （第二台机器的 a1 正是 0.2.66；对端提案 §T6 写的「技能形态绑定 a1 0.2.68」同样不成立）；
> ④ §8 引用的 `docs/code-review-workflow-improvement-proposal.md`（C1–C14）在第二台实例上**全仓不存在**。
> 当时的逐项勘误和第二台实例记录已从当前文档中移除，需要复核时可读取
> `git show 2e404b8b:docs/reviews/2026-09-17-task-intake-mr-review-handoff-convergence.md`。
> “已配置 / 今天可用”只描述当时实例；当前状态须重新验证。

---

## 0. 一句话结论

| 路径 | 能否跑通（当前版本） | 缺口性质 |
|---|---|---|
| **A. cc-stand 原生编排**（Code助手 → proxy → hermes execution → `a1-mr-review` → `a1 repo mr comment create`） | **配置已于 2026-09-16 补齐**（见 §4.1）；读路径已手工跑通，**proxy→execution→发布闸门这一段尚未实弹验证** | 配置 + 技能安装位置（无需改代码）；产品级缺口见 cc-stand 侧 C1/C4/C6 |
| **B. cc-stand → task-intake 编排**（`work-item admit` → 路由 → `mr-reviewer` 角色 → 平台发布评审） | **跑不通，且不是配置能补的** | 需要 task-intake 新代码（Aone 发布 provider + 生产入口 + 模板/路由/工作空间） |

已有实证：2026-09-14 17:44 的那条「易敛 邀请您评审代码：【fix: 修复 Triage 回报与无人值守重试风暴】仓库：apsaradb-fe/task-intake」
**已被 cc-stand 摄取，但轮次终态是 `ignored`**（E4）—— 这是配置补齐前的状态；补齐后同类消息会带 `trigger_keywords=["邀请您评审"]` 进入判定。

---

## 1. 环境与版本（实测）

| 组件 | 版本 / 状态 | 证据 |
|---|---|---|
| task-intake | `0.29.0`，managed app `healthy`，pid 50430，API `http://127.0.0.1:18790`，Web `:3000` | E1 |
| cc-stand | `v2.6.2`（commit `e4a75ea8`，built 2026-09-15），经 `npm exec @ali/cc-stand` 运行，pid 40251，`http://127.0.0.1:8420` | E2 |
| DWS | `v1.0.58`，`authenticated=true`，self=`秦粤/蒲松洋`（userId 122003） | E2 |
| Hermes（cc-stand 的 proxy + execution agent） | `v0.21.0`，`/Users/pusongyang/.local/bin/hermes`，两个 agent 均 `permission_mode: bypassPermissions`（driver 归一为 `--yolo`） | E3 |
| a1 CLI | `0.2.68`，`a1 auth whoami` = `songyang.psy / 蒲松洋(秦粤) / buc` | E5 |
| 仓库 remote | `git@gitlab.alibaba-inc.com:apsaradb-fe/task-intake.git`（Web 面 `code.alibaba-inc.com`） | E5 |
| task-intake doctor | `Doctor: healthy.`；`a1_cli` OK；`message_channel` = **未配置 transport**；3 runtimes healthy（hermes_cli / **pi_cli** / qoder_cli） | E1 |

**版本口径差异（必须记住）**：本机 cc-stand 源码 checkout 是 `v2.5.5-9-gcfc85d869`
（`/Users/pusongyang/Workspace/alidingtalk-dws/cc-stand`），**低于运行的 v2.6.2**。
本文所有 Go 源码结论都来自 v2.5.5，涉及运行版本处已单独用二进制字符串复核（E8）。

---

## 2. 链路逐段核验

### 2.1 摄取（钉钉 → cc-stand）✅ 通

- 「Code助手」订阅已存在：`sub_0689786c274481568efef871e5ff9f3d5fcd9c7e2d1c6c23e19ba0ddbfe6e650`，
  `source.type=user`、`target_open_id=DR2v4hI4DJ7rmCotxvucciPrSQZqTNzg6n`、`created_by=default_subscription`（E6）。
- 消息文件已存 116 条，含完整 CR 通知族：`邀请您评审代码` / `CR中有新增commits` / `CR已通过` / `CR已合并`，
  正文含 `仓库：apsaradb-fe/task-intake` 与 `https://code.alibaba-inc.com/apsaradb-fe/task-intake/codereview/<mr-id>`（E4）。
- 消息里**没有**「秦粤」字样：这是发给本人的单聊，机器人写的是「邀请**您**评审代码」。
  「评审人 = 秦粤」由**通道归属**隐含，不是正文可匹配字段。
  `a1 repo mr view 29982395` 的 `assignees` 里确实有 `秦粤/songyang.psy`（E5），可用于二次校验。

### 2.2 触发与判定（proxy 决策）❌ 断在这里

- 订阅 `rules` / `execution_rules` / `reply_rules` **全为空**，无 `trigger_keywords`，`execution_policy=auto`，
  `mode=translate_private`（E6）。
- 实证：`cc-stand inbox list` 中 Code助手 的 `邀请您评审代码` 轮次状态 = **`ignored`**；
  同族「CR已通过」「新增commits」也是 `ignored`，另有一条 `pending_reply`（E4）。
- 语义提醒：`translate_private` = 「把消息转成执行任务，**不要让执行代理感知发送方、钉钉、回复对象或发送场景**」
  （cc-stand 内置 prompt 原文，E7）。执行体拿到的只有任务正文，没有「谁发的/发到哪」。
  因此**过滤条件必须写在 proxy 侧规则里**，不能指望 execution 自己判断来源。

### 2.3 执行体能否看到 `a1-mr-review` ❌ 看不到

- `a1-mr-review` / `a1-codereview` **只存在于 `~/.pi/agent/skills/`**（pi 的技能目录）（E9）。
- `hermes skills list` 无 `a1-*`；`hermes skills search a1-mr-review` → `No skills found matching your query`（E9）。
- **安装后的验证手段不可靠**（E32）：软链建好后 `hermes skills list` 已显示
  `a1-mr-review │ devops │ local │ local │ enabled`，但 `hermes skills inspect a1-mr-review` 仍报
  `No skill named 'a1-mr-review' found in any source`（inspect 只解析 registry/hub 源，不解析本地目录），
  且 `hermes skills list --json` **输出为空**（不支持）。后果：运维无法用单一命令机器化地证明
  「执行体真的能加载到这个技能」，只能靠表格输出目测。
- cc-stand 的 hermes `SkillDirs()` = `<work_dir>/.hermes/skills` + `$HOME/.hermes/skills`（v2.5.5 源码，E10）；
  v2.6.2 二进制里同族目录串为 `.agents/skills`、`.claude/skills`、`.cursor/skills`、`.gemini/skills`、
  `.github/skills`、`.hermes/skills` — **两版都不含 `.pi/agent/skills`**（E8）。
- cc-stand v2.6.2 注册的 agent 类型：`opencode, qoder, claudecode, codex, hermes, loopat, openclaw` —
  **没有 `pi`**（E2）。所以也不能靠「换个 agent 类型」让 pi 技能生效。
- 反证（说明这条链路本身是通的）：`~/.hermes/skills/devops/` 下已有 `cc-stand-cr-proxy-workflow`、
  `cc-stand-cr-comment-handling` 两个自写技能，且历史 execution session `fix-cr-29958032`、`fix-cr-29961305`
  确实在 Code助手 订阅上跑过仓库级 CR 任务（E11）。**跑过的是「修自己 MR 的评审意见」（a1-codereview 语义），
  不是「评审别人的 MR」（a1-mr-review 语义）**。

### 2.4 执行工作目录 ⚠️ 不是 task-intake 仓库

- 全局 `agents.execution.work_dir: '.'`，Code助手 订阅 `execution.work_dir: ''`（E3/E6）。
- 订阅未配 `execution.work_dir` 时，workspace = `~/.cc-stand/execution-workspaces/<YYYY-MM-DD>`（临时目录），
  session cwd 再下一层（v2.5.5 `bridge/execution_sessions.go:130-148`，E10）。
- cc-stand server 进程 cwd = `/Users/pusongyang/Workspace/dbaas/swarm`（E12）——即便按 `'.'` 解析也不是本仓库。
- 历史做法是把仓库绝对路径写进任务正文（E11 的 session summary 里就是 `在仓库 ~/Workspace/apsaradb-fe/task-intake…`）。
- `a1-mr-review` 需要 `git fetch origin <source-branch>`、`git worktree add`、`uv sync --extra dev`，
  **必须有一个 task-intake 本地 clone 作为工作根**，`--repo` 只解决 a1 侧寻址，不解决 git/测试。

### 2.5 执行超时与并发 ⚠️ 已知失败模式

- `defaultExecutionTimeout = 60 * time.Minute`，可用 `agents.execution.options.timeout_mins` 覆盖；当前 `options: {}`（E10/E3）。
- 历史 session 终态：`execution timed out at 2026-09-13T09:57:35+08:00`、`execution session interrupted`、
  `waiting_input`（原因：检测到另一个 pi 会话在同一仓库并发改动）（E11）。
- `a1-mr-review` 的「worktree 实跑定向测试 + Ruff/Pyright + 与 master 对照复跑」在本仓库量级下
  **很可能吃掉整个 60 分钟预算**。

### 2.6 发布评审（外部写入）❗ 没有任何人工闸门

- `send_policy: approval` 只裁决**钉钉 Action Plan**（回复/附件/表情/撤回/待办）。
  execution Agent 的副作用（git、`a1 repo mr comment create`）**不进 Action Plan、不受 `send_policy` 约束**
  （cc-stand 产品模型，E7）。
- 组合现状 = hermes `--yolo` + `bypassPermissions` + `a1` 已认证为**秦粤本人** ⇒
  一旦触发，评审总评与行内评论会以**本人身份直接发到同事的 MR 上**，事前无审批。
- 唯一可用的软闸门：execution 侧 `cc-stand progress -kind input_required` 让 session 进 `waiting_input`
  等人裁决（E13）。这是 prompt 约定，**不是硬边界**。

### 2.7 task-intake 侧（路径 B）❌ 四处硬缺口

平台确实**有** MR 评审的一等公民：`RoleKey.mr_reviewer="mr-reviewer"`（active）、`default-mr-reviewer` Profile
（固定快照 `head_commit`/`diff_digest`、`findings`、`verdict`、`publish_mr_review_comment`）、
`server/mr_review/{service,providers}.py`。但生产链路上：

| # | 缺口 | 证据 |
|---|---|---|
| B1 | **没有生产入口**：`MRReviewService()` / `MRReviewPublicationService()` 的构造点**只在 `server/tests/test_mr_review.py`**；`capture_snapshot` 无生产调用方；OpenAPI 238 条路径里**没有任何 mr/merge-request 操作**（只有 `tasks/{id}/gate-review`） | E14 |
| B2 | **没有 Aone 发布 provider**：`SUPPORTED_PROVIDERS = frozenset({"mock","gitlab"})`；`GitLabMRProvider` 在渠道台账里标注「生产零构造点」（O11）。`publish_mr_review_comment` 只在 `mr_review/service.py:421` 被**解析**，无人执行 ⇒ 即使 agent 请求发布也没人发 | E14 |
| B3 | **没有工作流模板含 `mr-reviewer` 节点**：`coding-auto v6`(coder/reviewer/user-tester)、`coding-gate v11`、`research v5`、`lightweight v5`、`config-change`、`self-improve`、`cc-stand-requirement v2`、`cc-stand-ticket v2` 全部不含该角色 | E15 |
| B4 | **路由必然失配**：7 条 source_route 全是 `source_types=['aone']` + `source_tenants=['aone-intake']`；交接契约要求 `--source-type cc-stand` + `--source-tenant <subscription_id>`。失配 ⇒ `status=ignored` + `assignment_status=unmatched` + `routing_code=workspace_not_matched` + 本地事件 `cc_stand.admission.unmatched`，**且零回投**（cc-stand 永远不知道失败） | E16 / E17 |
| B5 | **没有 task-intake 自己的 Workspace**：7 个 workspace 分别是 dms-ai-studio / idb-style / little-red-flower / mongodb / polarclaw-opc / polardbnext / sailorstar，**无 `apsaradb-fe/task-intake`**。`work-item admit` 在无 enabled workspace 时直接 exit 4 | E16 |
| B6 | **Profile 与技能错位**：`default-mr-reviewer` 绑的是 **Hermes** adapter（`adapter-4125476b0f7c30c4f73c3cca34783588`）；Hermes 看不到 `~/.pi/agent/skills/a1-mr-review`。child executor 白名单只有 `codex-cli`(unavailable)/`qodercli`/`qodercli-workflow`，**不含 pi**。Pi 虽已注册为 runtime 且 healthy（且是 default/routing/triage 绑定），但 `epic-support-pi-agent` §1.4 自述「AdapterResolution/Pipeline 全链路与 Profile 契约未覆盖」 | E18 / E19 |
| B7 | **回程通知未接管**：`task-intake channel status` → `channel_blocked=true`、`probed_daemon=false`、transport `fail`（`undeliverable(no_transport)`）。对端接口本身兼容：cc-stand v2.6.2 `GET /api/health` = 200、`POST /api/subscriptions/{id}/send` OPTIONS = 204，与 `server/cc_stand/client.py` 契约一致 | E20 / E21 |

### 2.8 契约/文档漂移（会直接坑到实现方）

- task-intake 仓中已废弃的 `docs/specs/CC_STAND_WORKITEM_ADMISSION.md` §2 仍写
  「cc-stand **必须显式传** `api`」；当前代码权威值是 `CC_STAND_SOURCE_TYPE = "cc-stand"`
  （`server/contracts/external_consumers.py:49`），`cc-stand-collaborate-use.md` §5.1 也已用 `--source-type cc-stand`。
  按废弃文档配置 route 会得到**静默失配**（E17/E22）。
- cc-stand 内置交接规则要求 proxy 的任务正文含语义信封五项（`handoff_kind=direct`、`peer_id`、`title`、
  `body/background`、受理来源类型逐字 `cc-stand`），且**「外部执行体登记」未填 ⇒ 一律不交接**。
  当前 `prompt_profile.source` 只有 392 字符的角色/风险 Markdown，**没有任何 peer 登记** ⇒
  路径 B 在 cc-stand 侧同样是被规则明令禁止的状态（E23）。

---

## 3. 问题清单

### P0（阻断流程）

1. **CR 评审邀请被 `ignore`**：Code助手 订阅无任何 `rules/execution_rules/reply_rules`，proxy 没有判据把
   「邀请我评审 task-intake 的 CR」变成动作。实证轮次终态 `ignored`（E4）。
2. **执行体看不到 `a1-mr-review`**：技能只在 `~/.pi/agent/skills/`，cc-stand 两版的 hermes SkillDirs 都不扫这里，
   且 cc-stand 没有 `pi` agent 类型（E8/E9）。
3. **task-intake 平台侧 MR 评审腿没有生产入口也没有 Aone 发布器**（B1/B2）。
   ⇒「用 task-intake 编排 + 由平台发布评审」在 0.29.0 上**不可能**，只能由 Agent 自己调 `a1` 发布。
4. **cc-stand → task-intake 交接当前被规则禁止 + 路由必然失配**（B4/B5/E23）。

### P1（会咬人，但可绕）

5. **发布评审没有人工闸门**：`send_policy` 不管 execution 副作用；hermes `--yolo` + a1 已认证为本人 ⇒
   会以本人身份自动在同事 MR 上发评论（§2.6）。**建议：execution_rules 强制「先 `progress -kind input_required`
   提交待发布全文，拿到明确批准后才允许 `a1 repo mr comment create`」**。
6. **触发关键词只能 OR**：`matchesTriggerKeyword` 是「任一关键词 `strings.Contains` 命中即触发」（E24）。
   无法表达「`邀请您评审代码` **且** `apsaradb-fe/task-intake`」；而 Code助手 会为**所有**仓库发邀请。
   ⇒ 仓库收窄只能落在 proxy 规则（概率性），或触发后用 `a1 repo mr view` 复核（确定性）。
7. **60 分钟执行预算 vs 本仓库门禁时长**：历史已有 `execution timed out`（E11/E10）。
8. **并发写冲突**：本人习惯多会话（pi / 小数）并行改同一仓库；历史 session 因此进 `waiting_input`（E11）。
   评审是只读的，但 `git fetch` / `git worktree add` 仍会与并发会话争用索引 —— 建议用**独立只读 clone**，
   不要用主 checkout。
9. **`mode=translate_private` 抹掉来源上下文**（E7）：执行体无法自行判断「这是发给我的评审邀请」，
   过滤必须在 proxy 侧完成。

### P2（观测/卫生）

10. **cc-stand server 绑定 `:8420`（全接口，IPv6 `*`）**，而技能文档口径是「WebUI 默认只绑回环」。
    本次从 LAN IP `192.168.1.18:8420` 探测**超时**（macOS 应用防火墙 State=1），未证实可外部访问；
    仍建议显式改 `runtime.server_addr: 127.0.0.1:8420`（E25）。
11. **cc-stand 未在 PATH**：只能走 `npm exec @ali/cc-stand` 或 npx 缓存绝对路径
    （`~/.npm/_npx/6a36c270320b0e56/...`）。缓存路径会随 npx 失效，写进 execution_rules 的命令必须用
    `npx`/`npm exec` 形式，不能钉绝对路径（E2）。
12. **doctor 报两条 `blank_profile_unresolved`**（`sub_9fe3ff50…`「我(蒲松洋·秦粤)」、`sub_9cde7274…`「云知道」）
    — 不影响 Code助手 订阅（其 `source.profile=dingd8e1123006514592` 已绑定），但会持续出现在健康面（E2）。
13. **契约漂移**：见 §2.8（E22）。
14. **执行 Agent 的本地状态会污染主 checkout**（E33）：在主仓库 cwd 下起一个 opencode Agent（本次是对抗审查子 Agent），
    它会在仓库根创建未跟踪的 `.omo/run-continuation/*.json`，且 `.gitignore` 里没有该条目。
    对无人值守流程的含义：**任何以仓库为 cwd 的执行体都可能往工作树里落非交付物**，
    会把 `git status --short` 弄脏、干扰并发会话的「工作区是否干净」判定（cc-stand 侧
    `cc-stand-cr-comment-handling` 技能正是靠该判定让位）。路径 A 用专用只读 clone 可避开主 checkout，
    但 clone 本身仍需 `.gitignore` 条目或独立目录隔离。
15. **技能安装无权威验证入口**：见 §2.3 的 E32。建议 `cc-stand doctor` 把「执行体可见技能清单」
    做成可读的结构化输出（已写入 cc-stand 侧提案 C6 的验收）。

---

## 4. 最小可跑方案（路径 A）—— **已于 2026-09-16 22:53–23:00 CST 执行完毕**

> 目标：Code助手 邀请 → 一次**可人工闸门**的 a1-mr-review 评审。不改 task-intake 代码。
> 执行结果逐项复核见 §4.1；配置备份 `/tmp/cc-stand-config.backup-20260916-225735.yaml`。

1. **让执行体能看到技能**（二选一）
   - 全局：把 `~/.pi/agent/skills/a1-mr-review` 复制/软链到 `~/.hermes/skills/devops/a1-mr-review`
     （与既有 `cc-stand-cr-*` 同层，hermes 与 cc-stand SkillDirs 都会命中）；
   - 或项目级：在评审专用 clone 下放 `.hermes/skills/a1-mr-review`（cc-stand 扫 `<work_dir>/.hermes/skills`）。
2. **准备独立只读 clone**（避开主 checkout 与并发会话）：例如 `~/Workspace/mr-review/task-intake`，
   `remote` 指向同一仓库，专用作 `git fetch` + `git worktree add` 根。
3. **订阅级配置**（`cc-stand subs edit sub_0689786c…`）
   - `--execution-work-dir ~/Workspace/mr-review/task-intake`
   - `--trigger-keyword 邀请您评审代码`（**OR 语义**，只用于降噪，不作为仓库判据）
   - `--execution-rules`：命中条件（正文含 `仓库：apsaradb-fe/task-intake` 且为「邀请您评审代码」）、
     必须先用 `a1 repo mr view <id> --repo apsaradb-fe/task-intake --format json` 复核 `assignees` 含
     `songyang.psy`/`秦粤` 与 `state=opened`、按 `a1-mr-review` 技能执行、
     **发布前必须 `cc-stand progress -kind input_required` 提交待发布全文等批准**、
     全程不 checkout/不 commit/不 push、worktree 用完即 `git worktree remove` + `prune`。
   - `--reply-rules`：Code助手 是机器人，默认不回复（终态通报一律 ignore），评审结论只回给本人会话。
4. **执行预算**：`agents.execution.options.timeout_mins` 提到 120–180，否则本仓库门禁跑不完（P1-7）。
5. **验证顺序（不要直接上真单）**：先拿一条**历史已合并**的 MR（如 29982395）做只读演练，
   规则里显式禁止发布，确认走查/实跑/置信度产出后，再放开 `state=opened` 的真实邀请。

### 4.1 执行记录与复核结果

| 步骤 | 实际动作 | 复核证据 |
|---|---|---|
| 1 技能可见性 | 软链 `~/.hermes/skills/devops/a1-mr-review` → `~/.pi/agent/skills/a1-mr-review`（与既有 `aone-unattended-intake` 软链同形态，单一事实源不复制） | `hermes skills list` 出现 `a1-mr-review │ devops │ local │ local │ enabled`（改前 `hermes skills search a1-mr-review` = No skills found） |
| 2 专用只读 clone | `git clone` 本地仓库 → `~/Workspace/mr-review/task-intake`，`git remote set-url origin git@gitlab.alibaba-inc.com:apsaradb-fe/task-intake.git`，`git fetch origin` | `.git` 53M；`git ls-remote --heads origin master` = `13577b24…`（与主 checkout HEAD 一致）；`git fetch` exit 0 |
| 3 订阅配置 | `cc-stand subs edit sub_0689786c…` 写 `--execution-work-dir`、`--trigger-keyword 邀请您评审`、`--execution-rules`（1622 字符，含发布闸门）、`--reply-rules`（224 字符） | `GET /api/config`：`execution.work_dir=/Users/pusongyang/Workspace/mr-review/task-intake`、`trigger_keywords=["邀请您评审"]`、`rules=""`（legacy 字段未用）、`send_policy=approval` / `execution_policy=auto` 未变 |
| 4 执行预算 | `GET /api/config` → 只改 `subscriptions[sub_0689786c…].execution.options.timeout_mins=150` → `PUT` 带 `If-Match`（200，ETag 变更） | 磁盘 diff **只有该字段**（`options: {}` → `timeout_mins: 150`）；全局 `agents.execution.options` 仍为 `{}`（未影响其它 59 个订阅）；`subs count=60` 未变 |
| 5 只读演练 | **未用 hermes 实弹**（会创建真实轮次 + 可能外部写入）。改为在专用 clone 内**手工跑通技能的读路径**：对当前唯一开放且本人是评审人的 MR `30064033`（`codex/archive-hermes-child-worktrees`）执行 `a1 repo mr view`、`git fetch`、`merge-base`、`rev-list`、`merge-tree`、`worktree add/remove/prune` | `state=opened`、`assignees` 含 `秦粤/songyang.psy`；`merge-base=b0b787e6`，master 领先 19 提交；`merge-tree` exit 0（无冲突）；worktree 建于 `/tmp/ti-mr-30064033`（detached `f9def8da`）并已 `remove --force` + `prune`；clone 仍在 `master`、`git status` 干净、`git worktree list` 只剩自身 |
| 6 健康面 | `cc-stand doctor` | `agents: execution/subscription_proxy (hermes) ok`、`dws ok`、`server ok (:8420)`、`daemon running (40251)`、`dws_api ok — 秦粤 (122003)`、`subscriptions: 60` |

**未做**：`uv sync --extra dev` 与定向测试/门禁未在 worktree 内实跑（耗时且会产生大量本机负载），
因此「150 分钟预算是否够用」仍属推断；`cc-stand progress -kind input_required` 闸门**未经实弹验证**。

**下一步（需另行授权）**：用 `cc-stand subs proactive sub_0689786c… "…"` 做一次受控实弹
（指定 MR 30064033、显式禁止发布、只要求产出草稿与置信度），验证 proxy→execution→闸门这一段。

## 5. 路径 B 要跑通需要的产品工作（task-intake 侧，按依赖排序）

1. **Aone MR provider**：`server/mr_review/providers.py` 增 `aone`（`a1 repo mr comment create` 或 Code OpenAPI），
   纳入 `SUPPORTED_PROVIDERS`，并把 `MRReviewPublicationService` 接到 Outbox/`TOPIC_WRITEBACK` 的真实构造点（B1/B2）。
2. **生产入口**：给出「捕获 MR 快照 → admit `mr-reviewer` Task」的 HTTP/CLI 操作（当前 238 条路径里没有）（B1）。
3. **工作流模板**：新增含 `mr-reviewer` 节点的模板（`task_type` 与 lane 需定义），否则规划器永远不会派发该角色（B3）。
4. **Workspace + source_route**：建 `apsaradb-fe/task-intake` Workspace；
   `task-intake source-route create --workspace-id <ws> --source-types cc-stand --source-tenants sub_0689786c…`（B4/B5）。
5. **Profile 与技能对齐**：`default-mr-reviewer` 要么改绑能看到 `a1-mr-review` 的运行时（Pi 的
   AdapterResolution/Pipeline/Profile 契约需先补齐，见 `epic-support-pi-agent` §1.4），
   要么把技能装进受管 Hermes home（B6）。
6. **回程**：`task-intake channel on` + `notification binding set`，否则评审结论/阻塞只能去控制台看（B7）。
7. **cc-stand 侧**：在全局 Prompt 填「外部执行体登记」（`peer_id` / 适用订阅 / 跟踪入口 / 运维前置），
   并在 `execution_rules` 写死 §5.1 的 `work-item admit` 命令（`--source-type cc-stand`）（E23）。
   注意契约块第 8 条**零回投**：交接成功≠有人在做，跟踪入口必须点名。

---

## 6. 未验证 / 未知项（不作为结论）

- **未做真实触发复现**：`cc-stand subs message` / `proactive` 会创建真实轮次并可能启动 hermes 执行，
  进而产生 MR 评论等外部写入；按只读纪律**没有执行**。因此「配好规则后 proxy 是否稳定判 `execute`」
  与「`progress -kind input_required` 闸门是否真的挡住发布」两项仍是**未验证**（需一次受控实弹，见 §4.1 下一步）。
- **本机门禁耗时未实测**：`uv sync --extra dev` + 定向测试在 worktree 内的真实耗时未取得，
  `timeout_mins=150` 是否足够属推断（依据：历史 `execution timed out` 于 60 分钟默认值）。
- **v2.6.2 与 v2.5.5 的行为差**：SkillDirs 目录集合已用二进制字符串复核，但 trigger/execution 的
  其余逻辑未逐函数比对；本机源码 checkout 落后运行版本（§1）。
- **`a1-mr-review` 在本仓库的实际耗时**：未实跑（会创建 worktree + 安装依赖 + 跑门禁），
  60 分钟预算是否够属**推断**（依据：历史 `execution timed out`）。
- **`:8420` 是否真能从 LAN 访问**：单次探测超时，未做多次/多接口验证；防火墙规则未逐条读取。
- **Code助手 消息模板稳定性**：仅基于 116 条历史样本，`邀请您评审代码`/`仓库：` 字面量是否随平台改版未知。

---

## 7. 证据索引

| ID | 事实 | 来源（只读命令） |
|---|---|---|
| E1 | task-intake 0.29.0 healthy / doctor 全 OK / message_channel 未配置 / 3 runtimes healthy | `task-intake status`、`task-intake doctor` |
| E2 | cc-stand v2.6.2 运行中、注册 agent 类型无 pi、DWS v1.0.58 已认证、2 条 profile issue | `cc-stand --version`、`cc-stand status --json`、`cc-stand doctor --json`、`GET /api/status` |
| E3 | proxy/execution 均为 hermes + `bypassPermissions`，`work_dir: '.'`，`options: {}` | `~/.cc-stand/config.yaml` 的 `agents:` 段 |
| E4 | Code助手 116 条消息；`邀请您评审代码`（09-14 17:44）轮次终态 `ignored`；另有 `pending_reply` | `~/.cc-stand/messages/sub_0689786c….json`、`cc-stand inbox list` |
| E5 | `a1 auth whoami`=秦粤；`a1 repo mr view 29982395` 可读，`assignees` 含 秦粤，`state=merged`；remote 为 gitlab.alibaba-inc.com | `a1 auth whoami`、`a1 repo mr view … --format json`、`git remote -v` |
| E6 | Code助手 订阅全字段（mode/send_policy/execution_policy/空规则/created_by） | `cc-stand subs show sub_0689786c…`、`config.yaml` 第 287–320 行 |
| E7 | `translate_private` 语义原文；execution 副作用不进 Action Plan | cc-stand 二进制内嵌 prompt（`bridge/prompts.go:829` 同源） |
| E8 | v2.6.2 二进制含 `.agents/.claude/.cursor/.gemini/.github/.hermes` 的 `skills` 目录串，无 `.pi/agent/skills` | 二进制字符串定位 |
| E9 | `a1-mr-review` 仅在 `~/.pi/agent/skills/`；hermes 列不出也搜不到 | `find`、`hermes skills list`、`hermes skills search` |
| E10 | `SkillDirs()`、`defaultExecutionTimeout=60m`、`timeout_mins`、workspace 目录派生 | cc-stand v2.5.5 `agent/hermes/hermes.go:317-328`、`bridge/execution_sessions.go:24,130-148,701-726` |
| E11 | 历史 execution session：fix-cr-29958032 / -r2 / fix-cr-29961305 / -r2，终态 timeout / interrupted / waiting_input（并发 pi） | `cc-stand execution list`、`~/.cc-stand/execution-workspaces/` |
| E12 | cc-stand server cwd = `/Users/pusongyang/Workspace/dbaas/swarm` | `lsof -a -p 40251 -d cwd` |
| E13 | `cc-stand progress -kind input_required` 存在 | `cc-stand progress --help` |
| E14 | `MRReviewService`/`MRReviewPublicationService` 仅测试构造；`SUPPORTED_PROVIDERS={mock,gitlab}`；OpenAPI 无 mr 操作 | `grep -rn`、`server/mr_review/service.py:40,90,421`、`/openapi.json` |
| E15 | 8 个模板的角色节点清单，无 `mr-reviewer` | `list_workflow_templates`、`get_workflow_template_version` |
| E16 | 7 workspace（无 task-intake）、7 route（全 aone/aone-intake） | `list_workspaces…`、`list_source_routes…` |
| E17 | 失配 ⇒ `ignored`+`unmatched`+`workspace_not_matched`+本地审计、零回投；恢复三步 | `server/pipeline/cc_stand_admission.py`、`docs/cc-stand-collaborate-use.md` §5.1–5.2 |
| E18 | `default-mr-reviewer` 绑 Hermes adapter；child executor 无 pi | `list_profiles…`、`get_child_executor_options…` |
| E19 | pi_cli runtime healthy 且为 default/routing/triage 绑定；pi 角色派发全链路未覆盖 | `list_runtimes…`、`list_bindings…`、`docs/epic-support-pi-agent.md` §1 |
| E20 | `channel status`：`channel_blocked=true`、`probed_daemon=false`、transport fail | `task-intake channel status --format json` |
| E21 | cc-stand `GET /api/health`=200、`POST /api/subscriptions/{id}/send` OPTIONS=204，与 `server/cc_stand/client.py` 契约一致 | `curl`、源码 docstring |
| E22 | `CC_STAND_SOURCE_TYPE="cc-stand"` vs 废弃 spec 的 `api` | `server/contracts/external_consumers.py:49`、`docs/specs/CC_STAND_WORKITEM_ADMISSION.md` §2 |
| E23 | 全局 Prompt 无 peer 登记；交接需语义信封五项，未登记不交接 | `config.yaml` `prompt_profile.source`（392 字符）、cc-stand 内置 prompt |
| E24 | 触发关键词为 OR + `strings.Contains`；`{me}` 特殊词；verified self-mention 绕过 | cc-stand v2.5.5 `bridge/engine.go:2401-2418`、`bridge/worker.go:132` |
| E25 | `:8420` 绑全接口；LAN 探测超时；防火墙 State=1 | `lsof -nP -iTCP -sTCP:LISTEN`、`curl`、`socketfilterfw --getglobalstate` |
| E26 | 执行体 PATH 含 `~/.local/bin`（`a1`）与 `/opt/homebrew/bin`（`uv`），技能所需外部命令可达 | `ps eww -p 40251` 的 `PATH` |
| E27 | `subs show --json` 实际输出 YAML（`--json` 被忽略）；`subs list --json` 正常 | `cc-stand subs show <id> --json \| head` |
| E28 | `pilotBinaryPath()` = `CC_STAND_BIN` > `os.Executable()`（即 npx 缓存路径）> 字面量 `cc-stand`，并注入 Prompt | cc-stand v2.5.5 `bridge/prompts.go:17-25`，调用点 `:125`、`:669` |
| E29 | 订阅级 `execution`（含 `options`）按 key 覆盖全局 agent 配置 ⇒ `timeout_mins` 可订阅级生效而不影响其它订阅 | cc-stand v2.5.5 `bridge/engine.go:8854-8888`（`subscriptionAgentOverride` / `mergeSubscriptionAgentOverride`） |
| E30 | 存在配置热写面 `GET/PUT /api/config`（返回 `ETag`，`Access-Control-Allow-Headers` 含 `If-Match`），CLI `config edit` 亦走此面 | `curl -D` 头、cc-stand v2.5.5 `cmd/cc-stand/config_cmd.go:61-113` |
| E31 | 当前唯一开放且本人为评审人的 MR = `30064033`（iid 227，`codex/archive-hermes-child-worktrees` → `master`，作者 易敛，`can_be_merged`） | `a1 repo mr list --mine review --state opened --format json` |
| E32 | 技能装好后 `hermes skills list` 显示 `enabled`，但 `hermes skills inspect a1-mr-review` 报 `No skill named … found in any source`；`hermes skills list --json` 输出为空 | `hermes skills list` / `inspect` / `list --json` |
| E33 | 以仓库为 cwd 起 opencode 子 Agent 后，仓库根出现未跟踪 `.omo/run-continuation/*.json`（`.gitignore` 无该条目） | `git status --short`、`find .omo -type f` |

---

## 8. 配套修改建议（另文）

本文只记录**可行性与缺口**。两个产品的结构性改进建议已分别整理：

- task-intake 侧：该仓的 `docs/reviews/2026-09-16-task-intake-cc-stand-fusion-proposal.md`（T1–T9 + K1–K4）
- cc-stand 侧：`/Users/pusongyang/Workspace/alidingtalk-dws/cc-stand/docs/code-review-workflow-improvement-proposal.md`（C1–C14）

两份建议均为**未实施**提案，且都已经过一轮独立对抗审查后修正（审查记录分别在各自文档的 §5 / §8）；
其中 cc-stand C2/C3 与 task-intake T5/T9 是跨仓库契约，必须两端同批发布。
