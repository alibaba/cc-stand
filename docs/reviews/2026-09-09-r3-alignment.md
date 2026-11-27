<!-- ============================================================
  cc-stand 内部：R3 对齐轮（轨道 B）台账
  日期：2026-09-09
  不投递给对端。已投递留档（09-08 清单、09-09 对抗审查/追问/对端答复副本）不改 TOKEN 字面量。
  B5：owner 2026-09-09 追认命名豁免、D-A/D-B/D-C、以及本轮不跑 L2。
============================================================ -->

# R3 对齐台账（cc-stand 侧）

## 0. 一屏

- **I-1**：Prompt 工作台新增可选角色 `handoff`（需求交接）。builtin 模板只进 Proxy；
  Execution 仍须用户粘贴。默认仍 `general + balanced`。生产面命名纪律 0 命中。
- **I-2**：v3 一次性交接形状未删窄。入站仍是用户 Execution 规则里的受理命令；
  出站为零。契约块第 9 条把对端通道定位写成「入站 CLI + 可选群消息 HTTP 面（v3 不用）/ 出站无」。
- **FG-2**：夹具 exit 4 从编造 code 换成对端真实 `state_conflict` 形状，并新增
  `idempotency_conflict` 格。stub 什么都收 ⇒ 假形状会把 L2 锁绿。
- **R9**：已改判（epic 留原文 +「已改判，见 §13.13」），不是静默删旧裁决。
- **I9（已裁决）**：默认文本保持未开启，直到订阅级运维前置确认；不得宣称 Available。
  D-A / D-B / D-C **已在对端落地并经 owner 追认**（见 §5）。L2 本轮 **已裁决不跑**。
  开启属 L3，须显式授权。不再写成「依赖对端本轮 / 待对端实现 / 未解除待裁」。

## 1. `TASK_INTAKE_ADMISSION_TOKEN` 勘误（不改写已投递留档）

`docs/reviews/2026-09-09-task-intake-response-adversarial-review.md` 两处写
G1 给出的环境变量名 `TASK_INTAKE_ADMISSION_TOKEN` **未经核实**，正文只采用
「admission token 未配置」这一机制事实。

本轮核对（C-matrix 格 12 / 对端 `require_admission`）：

- 对端真实 HTTP 头是 `X-Admission-Token`（另有 `X-Adapter-Token`），不是这个 env 名。
- 本审计未在对端仓库搜到精确 env `TASK_INTAKE_ADMISSION_TOKEN`（UNVERIFIED）。
- cc-stand v3 一次性交接**不走 HTTP admit / S7**，只走用户规则里的 CLI 受理。
  因此即便该 env 在对端某条 HTTP 路径存在，也**不是**本形状的交接凭据。

**处置**：已投递留档保持原字（它记录的是「G1 给了一个未核实的名字」这一事实）。
本文件登记勘误。命名纪律把该字面量列为 docs 豁免类 1（对端官方 env 引用），
不是把对端标识符引进生产面。

## 2. 对端 Q1–Q5 我方处置

| # | 问题 | 我方处置 |
|---|---|---|
| Q1 | 权威 admit 命令行 / 超长文案仍写不存在的 flag | 本仓 F1 已锁位置参数。**D-A 已在对端真机 CLI 复核**：exit=2、message 逐字 `source_item_id must be at most 255 characters`、`--help` 形状快照测试已加。契约块第 1 条用 `<peer-cli> admit`。 |
| Q2 | 同键异正文是否 fail-closed | 规则仍 fail-closed 先问哪一条。**D-B 已实现** `conflicting fields: <逗号分隔字段名>` + `idempotency_conflict` + exit 4（与夹具 stub 逐字对上），并**新增** exit 3 / `work_item_not_found`（收据指向的工作项已被删除，绝不回放幽灵 id）。**不得依赖对端拒绝**仍成立。 |
| Q3 | 瞬态失败 / 同 rid 重试 | 契约块第 4 条：仅 `transient_conflict` + `retryable=true` 允许同 `--request-id` 重试一次。**D-C 已实现**该 code 且 exit 仍为 1（`test_transient_conflict_stays_exit_1_even_with_status_409` 与 `test_unmapped_code_falls_to_exit_1_but_idempotency_conflict_does_not`）。 |
| Q4 | S7 / admission 403 文案归属 | 契约块第 9 条：可选 HTTP 面 v3 不用；出站为零。D-D 文档自足。 |
| Q5 | `description_summary` 规划侧预算 | 契约块第 2 条写明**无上限**。规划侧 token 预算仍待对端；本仓不编造数值。 |

## 3. 格 11 交叉引用

- `docs/external-agent-consumer-epic.md`：本树不存在。epic 改为「豁免文件已不存在，纪律由自检 grep 承载」。
- 对端 `docs/ARCHITECTURE.md` 旧行号 `:838` / `:842` 双过期。epic / 本仓 09-08 清单副本改为 **§5.13**。
  对端当前口径：Q3=retire 已实施；真值表「唯一路径是通用 work-item admit」。
  ⚠️ 09-08 清单曾与对端投递副本逐字节相同；本轮为修 DRIFT 在**本仓副本**上叠加 §5.13 勘误，
  **没有**回写对端仓库。
- `scripts/check-cc-stand-boundary.sh` 本树 686 行、无对端专名检查函数
  ⇒ **零自动门禁**。`make test-boundary-ci` 绿 ≠ 命名纪律绿。
  **B3 勘误（同日）**：生产面已接入 `check_forbidden_peer_product_naming`（docs 仍排除、人工自检）。
  上句是 B2 当时事实，不再作为当前状态。

## 4. I-1 / I-2 自证

- **I-1**：`dingconfig.PromptRoleHandoff`、catalog 五角色、Web `PromptRole` union 含 `"handoff"`。
  模板禁 `work-item admit` / `--source-` / `--request-id` / `--format json` / 下划线专名。
- **I-2**：用户指南契约第 8/9 条零回投；不实现 `reply --origin`、不建事件流。S7 写明 v3 不用。

## 5. 已裁决 / 残余

- **I9 已裁决**：未确认运维前置前，用户可见文档保持「未开启」，不得宣称 Available。
- **D-A / D-B / D-C 已落地并经 owner 追认**（2026-09-09）：
  - D-A：真机 CLI 复核 exit=2、message 逐字 `source_item_id must be at most 255 characters`；`--help` 形状快照测试已加。
  - D-B：`conflicting fields: <逗号分隔字段名>` + `idempotency_conflict` + exit 4（与夹具 stub 逐字对上）；另有 exit 3 / `work_item_not_found`。
  - D-C：`transient_conflict` + `retryable=true` 且 exit 仍为 1（上述两条守卫）。
- **L2 本轮已裁决不跑**（不是未闭合项）。本轮只跑了确定性 L1 + 夹具（场景 4→5）。开启交接属 L3，
  真实钉钉发送与真实受理都须显式授权。
- 对端仍 **UNVERIFIED**（不阻塞本轮合入）：真 sqlite 锁复现；commit 之后崩溃窗口只做代码时序推理。
- `TestL3ReadOnlyDWSShimEnforcesAllowlist` 本机隔离复现 FAIL（`allowlisted read exited -1`）。
  本机门禁结论有时效，**以 Aone CI 为权威**；不得把「基线也红 / 有时绿」写成豁免，
  也不得据此宣称 test-unit-ci 全绿。
- `pnpm prettier --check src` 非仓库依赖。
