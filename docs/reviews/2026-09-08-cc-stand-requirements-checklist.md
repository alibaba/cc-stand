<!-- ============================================================
  cc-stand → task-intake：**要求与验收清单**（v3 形状：一次性交接，不回投）

  来源仓库：/Users/ukyo/workspace/alidingtalk-dws/cc-stand（分支 feat/collaberate-with-taskintake @ e7e9fad1d）
  授权来源：cc-stand `docs/peer-handoff-epic.md` v3（裁决 R12/R13/R15，裁决人 秦粤 2026-09-08）
  前置通告：`docs/reviews/2026-09-08-cc-stand-handoff-shape-v3-no-reply-back.md`（本仓库已提交）
  本文核查基线：**本仓库 HEAD `66ae6e34`**（分支 feat/ccstand-replace-dws），核查时间 2026-09-08 21:00
  性质：**可执行核查清单**。每一项都给出检查命令与验收判据，可在本仓库直接跑。
  复核纪律：**不要转述本文的「现状」结论**——请重跑检查命令。锚点行号会漂移，
           以 §8 的符号名为准。
  已确认的处置：本仓库附录 C-20 / C-19、`8ad234bd`（P3′）、`8a549f04`（P4′ + MVP 基线勘误）、
           `17fc25a3`（编排者收口）已按前置通告动手；本文据此把要求收敛为**只剩 1 项待做**。
============================================================ -->

# cc-stand 对 task-intake 的要求与验收清单

## 0. 怎么用这份文档

- **§1 是一屏汇总**；§2 是必须保持不变的契约面（cc-stand 的调用形状依赖它们）；
  **§3 是唯一仍未满足的要求**；§4 是待你们人审裁决的两件事；§5 是**已取消、不要做**的申请；
  §6 是 cc-stand 侧对你们的保证（你们可以依赖）；§7 是联调（L3）前置。
- 状态标记：✅ 已满足 · ⚠️ 部分满足或待裁决 · ❌ 待做 · 🔒 已取消（不要做）
- 检查命令全部**只读**（grep / pytest / git log）。任何会写库的命令都显式标注
  「⚠️ 写操作，只在联调时跑」。

## 1. 现状汇总（基线 `66ae6e34`）

| # | 要求 | 状态 | 证据 / 缺口 |
|---|---|---|---|
| R1 | `cc-stand` ∈ `SourceType` 冻结闭集，且拒绝近似拼写 | ✅ | `server/contracts/common.py` `SourceType.cc_stand = "cc-stand"`；`8ad234bd` |
| R2 | `--title` 空白 fail-closed（拒绝，不截断） | ✅ | `CollectWorkItemRequest._title_not_blank`；CLI 退出 2（`work_item_lifecycle.py:73-74`） |
| R3 | 幂等三元组 + 同 `--request-id` 重放短接 | ✅ | `uq_work_item_source_identity`（`models/work_item.py:135`）；`work_item_lifecycle.py` 的 `existing_cli_action` |
| R4 | `--request-id` ≤128，`--format json`/非 TTY 下必填 | ✅ | `REQUEST_ID_MAX_LENGTH = 128`（`_shared.py:52`） |
| R5 | `source_item_id` 接受 `direct:<item>:<exec>`（含冒号，实测 74 字符） | ✅ | 契约是裸 `str`，无长度/字符集约束 |
| R6 | 退出码语义 0/1/2/3/4/5 不变 | ✅ | `scaffold/render.py:84-89`；`validation_error → 2` |
| R7 | `AdmitResultView` 保留 `work_item_id` / `task_ids` / `created` | ✅ | `server/contracts/api.py:1788-1793` |
| R8 | admit **不 drain**（受理后由 worker 推进） | ✅ | `work_item_admit` docstring「Does not drain; worker picks up」 |
| R9 | `--source-tenant` 原样落库（它同时是路由匹配键） | ✅ | 契约必填 `str`，无归一化 |
| R10 | 不带 origin 不得报错/阻塞受理 | ✅ | `extra="ignore"`，docstring 明写「no origin field; cancelled P1」 |
| R11 | `--description` 多行原样落库（我们按**单个 argv 元素**传多行） | ⚠️ 未见约束，**请确认**无换行归一化 | 见 §2 R11 的检查命令 |
| R12 | CLI 与 HTTP 共用同一入站闸门 | ✅ | 两者都走 `CollectWorkItemRequest`；附录 C-20 已登记「内部直调 `pipeline.admit` 的旁路仍未闭」——**我们不依赖它** |
| **P2** | **CLI admit 的 cc-stand 单能被路由，失配不得静默** | ❌ **待做（唯一阻塞项）** | 见 §3 |
| 决定① | A4/A5（及 A6/A7）retire 还是 re-park | ⚠️ 冻结投入待裁决（**2026-09-09 勘误**：对端 §5.13 已写 Q3=retire 已实施；勿再用行号 `:838`） | `docs/ARCHITECTURE.md` §5.13 |
| 决定② | P2 还是接受 P2′（运维路由） | ❌ 未回复 | 见 §3 |
| 决定③ | MVP epic 的「对端事实基线」勘误 | ✅ | `docs/epic-cc-stand-mvp.md`；`8a549f04` |
| P4′ | 通道口径（旧称「第二条入站路径」） | ✅（**2026-09-09 勘误**：对端 §5.13 现为「唯一路径是通用 work-item admit」，没有「第二条入站路径」字样；勿再用行号 `:842`） | `docs/ARCHITECTURE.md` §5.13 |

## 2. 硬要求：cc-stand 依赖的契约面（**必须保持不变**）

这些不是新申请，是 cc-stand 已经写进用户规则与 E2E 门禁的**调用形状**。任何一条变更都会让
交接在运行时静默失效，因此请把它们当作冻结面；需要改时**先告知**。

### R1 `cc-stand` 留在 `SourceType` 闭集里

- **为什么**：它同时是幂等三元组的一维与 `source_routes` 的匹配键。我们的执行规则要求模型逐字写
  `--source-type cc-stand`；如果该值被移出闭集，受理会以退出码 2 失败（这比静默失效好，但仍需同步改我们的规则）。
- **检查**：
  ```bash
  grep -n 'cc_stand = "cc-stand"' server/contracts/common.py
  .venv/bin/pytest server/tests/test_contracts.py -q          # 冻结值矩阵
  .venv/bin/pytest server/tests/test_cc_stand_origin_admit.py -q
  ```
- **判据**：枚举值逐字是 `cc-stand`（连字符），且 `cc_stand` / `ccstand` / `CC-Stand` 被拒。
- **现状**：✅（`8ad234bd`，附录 C-20）

### R2 `--title` 空白 fail-closed

- **为什么**：我们的用户规则要求 title 非空，但规则是**模型执行**的；契约侧 fail-closed 才是真闸门。
- **检查**：
  ```bash
  grep -n "_title_not_blank" -A 8 server/contracts/api.py
  grep -n "must not be blank" scaffold/product/work_item_lifecycle.py
  .venv/bin/pytest scaffold/tests/test_cli_work_item_write.py -q
  ```
- **判据**：空串/纯空白 → HTTP 422 且**未落库**、CLI 退出 2 且结构化错误；错误 `msg` 不回显用户输入。
- **现状**：✅（并且你们撕掉了三个把缺陷锁绿的旧断言，这一条我们特别认可）

### R3 / R4 幂等与 request-id

- **为什么**：我们的 `--request-id` 由 cc-stand 的 exec id **确定性派生**（`handoff-<exec_id>`），
  重试**复用同值**、绝不换键、绝不随机 UUID。这依赖你们的同键重放短接发生在 `collect` 之前。
- **检查**：
  ```bash
  grep -n "REQUEST_ID_MAX_LENGTH" scaffold/product/_shared.py
  grep -n "existing_cli_action" -B 2 -A 6 scaffold/product/work_item_lifecycle.py
  grep -n "uq_work_item_source_identity" -A 3 server/persistence/models/work_item.py
  ```
- **判据**：上限 128；同 `(work_item.admit, source_item_id, request_id)` 重放返回既有结果、不新建；
  三元组唯一约束仍在。
- **现状**：✅

### R5 `source_item_id` 接受 `direct:` 命名空间

- **我们的实际取值**（E2E 实测逐字）：
  `direct:sub-peer-handoff-delegate-rdl9xxe3jsf0w-21uzo6fze6feb:exec-60eeb5fd`（74 字符）
- **为什么**：`direct:` 前缀保证与钉钉待办 id **不同形**，避免与待办路径的幂等三元组混淆（语义冒充）。
  我们自限总长 ≤255。
- **检查**：
  ```bash
  grep -n "source_item_id" server/contracts/api.py | head -5
  ```
- **判据**：不对 `source_item_id` 施加字符集或长度约束（或约束宽到容纳上述形状）。
  若你们打算加约束，**请先告知上限与字符集**，我们会同步收紧用户规则与夹具。
- **现状**：✅（裸 `str`）

### R6 退出码语义

- **为什么**：我们的执行规则**按码分流**：`0` = 已受理（只摘要事实、不推断进度）；
  `2` = 用法错误（**不改参数重试**）；`4` = 冲突/无可用工作空间（原样返回，标注为运维前置缺失）；
  `3/5/1` = 原样返回不猜测。
- **检查**：`grep -n "EXIT_OK\|EXIT_USAGE\|EXIT_CONFLICT\|EXIT_POLICY" scaffold/render.py`
- **判据**：0/1/2/3/4/5 语义不变；`validation_error` 仍映射 2；无可用 workspace 仍映射 4。
- **现状**：✅

### R7 `AdmitResultView` 的三个字段

- **为什么**：我们的执行规则只摘要**这三个事实**（工作项 id、是否新建、任务列表是否为空），
  并据此写回执；回执措辞被真实模型门禁钉住（不得说「已被接手 / 有人在做了 / 已排期」）。
- **检查**：`grep -n "class AdmitResultView" -A 8 server/contracts/api.py`
- **判据**：`work_item_id` / `task_ids` / `created` 保留且语义不变（`created=false` 表示幂等命中既有单）。
- **现状**：✅

### R8 不 drain

- **为什么**：我们**不等待**、不轮询、不查询后续状态（cc-stand 裁决 R4/R15：生命周期归你们）。
  受理返回即结束，交接是一次性动作。
- **检查**：`grep -n "Does not drain" scaffold/product/work_item_lifecycle.py`
- **判据**：admit 不引入 drain；不要为我们提供「受理后同步等结果」的模式。
- **现状**：✅

### R9 / R10 tenant 原样落库、无 origin 不报错

- **为什么**：`--source-tenant` 我们传 cc-stand 的**订阅 id**，它是你们按来源路由的匹配键；
  我们**不带 origin**，因此 `origin_json` 为 NULL、`is_deliverable` 恒假——这是**预期语义**，
  你们已在 `docs/ARCHITECTURE.md` §5.13 写明，请保持。
- **检查**：
  ```bash
  grep -n "no origin field; cancelled P1" server/contracts/api.py
  grep -n "work-item admit" docs/ARCHITECTURE.md
  ```
- **判据**：不带 origin 的受理不得报错、不得进死信、不得要求补填。
- **现状**：✅

### R11 多行 `--description` 原样落库（**请确认**）

- **我们的实际行为**（E2E 实测）：body 三行作为**单个 argv 元素**传入，含 `\n`：
  `--description "背景：…\n范围：…\n已核实事实：…"`
- **检查**：
  ```bash
  grep -rn "description_summary" server/contracts/api.py | head -5
  grep -rn "strip()\|splitlines()\|replace(" server/ingestion/service.py | grep -i description | head -5
  ```
- **判据**：不做换行归一化/截断（或截断上限 ≥ 我们声明的预算）。若要加 `max_length`，请告知数值。
- **现状**：⚠️ 我们只读到「无约束」，未找到显式测试；**请补一条多行原样落库的断言**，或回复确认无归一化。

### R12 CLI 与 HTTP 同一闸门

- **为什么**：我们走 CLI；你们附录 C-20 已登记「内部直调 `pipeline.admit(source_type="typo", title="")`
  的旁路未闭」。**我们不依赖该旁路，也不要求你们闭它**——只要求 CLI 与 HTTP 两个面语义一致，
  不要出现「HTTP 收紧、CLI 宽松」的分叉。
- **检查**：`grep -n "CollectWorkItemRequest" scaffold/product/work_item_lifecycle.py server/api/routers/*.py | head`
- **现状**：✅

## 3. ❌ 唯一仍未满足的要求：P2 或 P2′（路由）

### 要求

带 `--source-type cc-stand` 的 **CLI admit** 工作项必须能被路由到某个 workspace，
且**失配不得静默**。

### 现状（❌，基线 `66ae6e34`）

```bash
grep -rn "route_by_source_scope" server/ --include=*.py | grep -v tests
# 实测：定义在 server/routing/service.py:148；**唯一调用点**是
# server/external_consumers/admission.py:146（A3 待办准入路径）；
# 另一处 server/pipeline/cc_stand_ticket_flow.py:46 只是 docstring 提及。
grep -rn "admission_observer" server/pipeline/composition.py # 仍只绑事件流消费者
grep -n "workspace_not_matched" server/routing/service.py
```

- `route_by_source_scope` 只在 `server/external_consumers/admission.py`（A3 **待办**准入路径）被调用；
- `observe_cc_stand_admissions` 仍只挂在事件流消费者的唯一 `admission_observer` 槽
  （`server/pipeline/composition.py`），而该事件流在 cc-stand v3 下**永不会有输入**；
- 无精确规则时 `routing.route()`（策略 `exact_rule_then_agent`）把工作项投影为 `ignored`，
  仅 `code=workspace_not_matched`，不启动 triage、不产生任何对外说明。

**后果（这是本清单里唯一有产品风险的一项）**：cc-stand 的回执会如实说「已转交并受理」
（受理是真的），而工作项躺在 `ignored` 里，**两边都看不出来**。cc-stand 侧已按裁决不做超时对账、
不建进度读路径，所以没有任何机制会发现它。你们附录 C-20 自己也写到了这个失败形状。

### 二选一

| 方案 | 内容 | 代价 | 局限 |
|---|---|---|---|
| **P2（推荐）** | 把带 `source_type == cc-stand` 的 CLI admit 接进同一准入观察者与 `route_by_source_scope`，使其真正进需求流（写 `flow_type`、入队 `TOPIC_PLAN`），失配时产生可见信号 | 约 +1 人日 | 无 |
| **P2′（退路，零代码）** | 由**我们**配 tenant 级唯一 `source_routes`（同时限定 `source_type=cc-stand` 与 `source_tenants=[订阅 id]`），让 `routing.route()` 精确命中 | 运维配置 | 命中后仍走 generic triage、**不是**需求流、无 PLAN、失配仍无说明 → 需要你们**登记为已接受缺口** |

⚠️ 只配 `subscriptions[].workspace_route` **不够**——CLI admit 不读它（它是 A4/A6 的操作员意图，
不是第二张路由表）。

### 验收观测点（**需要你们给出期望值域**）

我们发现只读面已经够用，不需要新增字段：

```bash
task-intake work-item get <work_item_id> --format json   # 只读
```

`WorkItemView` 已暴露 `flow_disposition` / `status` / `assignment_status` / `workspace_id` / `plan_id`。
**请回复**：

1. 「进了需求流」对应的 `flow_disposition` / `plan_id` 期望值是什么？
2. 「被路由忽略」对应的取值是什么（`ignored` + `workspace_not_matched` 在哪一个字段可见）？
3. P2 落地后，是否有一个**审计事件或里程碑**可作为验收证据（我们的 L3 需要取证，
   但不希望在运行时轮询）？

> 说明：cc-stand **运行时永不查询**工作项状态（R4/R15）。`work-item get` 只用于
> **联调取证**，由人或 agent 手动执行一次，不进任何自动路径。

## 4. ⚠️ 待你们人审裁决的两件事

| # | 事项 | 现状 | 我们的建议 |
|---|---|---|---|
| ① | A4/A5（及依赖它们的 A6/A7）**retire 还是 re-park** | `docs/ARCHITECTURE.md` §5.13（**2026-09-09 勘误**：对端已写 Q3=retire 已实施；旧行号 `:838` 的「待裁决」已过期） | re-park 即可（冻结投入已经足够，不需要删代码）；只需在裁决后把状态行从「待裁决」改成结论，避免后续会话重新投入 |
| ② | `title` 是否加 `max_length`（你们 C-20 留给裁决） | 未加；ORM 是 `String(1024)`，`UpdateWorkItemTitleRequest` 已有 `max_length=1024` | 若加，请**告知数值**：我们的 title 由模型撰写，今天没有长度上限，我们会把上限写进用户规则与 E2E 夹具。同理，若要给 `source_item_id` / `description_summary` 加约束，请一并告知 |

## 5. 🔒 已取消的申请（**不要做**）

| 取消项 | 说明 |
|---|---|
| ~~P1：给 admit 加可选 origin 字段~~ | 回投腿取消后无消费者。你们已在 `CollectWorkItemRequest` docstring 明写「no origin field; cancelled P1」✅ |
| ~~`AdmitResultView` 增加 origin 观测字段~~ | 同上 |
| ~~D2③「cc-stand origin 但无回群坐标」的处置~~ | 不会再有 origin |
| ~~放宽 `seq` / `todo_id` 占位值契约~~ | origin 契约整体取消 |
| ~~为 cc-stand 新增专用/专名 admit 命令~~ | 我们只用现有通用 `work-item admit` |
| ~~为 cc-stand 复活事件流 / 回投腿~~ | cc-stand 侧不会实现（R13）；`external:` 前缀的冻结约束随之失去对象，你们不需要为此改任何代码 |

## 6. cc-stand 侧的保证（你们可以依赖）

以下每一条都有 cc-stand 侧的门禁或真实模型回放证据（记录见 cc-stand
`docs/peer-handoff-epic.md` §13.6 / §13.9 与 `docs/agent-interaction-verification.md` 2026-09-08 两条）：

1. **一次调用**：每条需求只调用一次 admit；退出码 4 **不改参数重试**（真实模型回放已验证）。
2. **argv 数组方式**，不拼 shell 字符串；多行 body 作为**单个** `--description` 参数原样传入。
3. **幂等键派生且稳定**：`--request-id = handoff-<CC_STAND_EXEC_ID>`，重试复用同值，
   **绝不生成随机 UUID**；`source_item_id = direct:<CC_STAND_EXEC_ITEM_ID>:<CC_STAND_EXEC_ID>`。
   我们的 E2E 用 stub 捕获桥注入的 env 与 argv 逐段比对，证明是**派生**而不是编造。
4. **不轮询、不查询**工作项后续状态；交接是一次性动作，受理返回即结束。
5. **不回投、不期待回投**；cc-stand 侧没有 `reply --origin`、没有事件流、没有 `Origin` 持久化。
6. **同订阅单路径**：启用直连交接的订阅不再建钉钉待办（我们的门禁断言 `todo task create` 调用数为 0），
   因此不会出现双开单。
7. **回执措辞被门禁钉住**：`exit 0` 只能说「已转交并受理」，**不得**说「已被接手 / 有人在做了 /
   已排期 / 已完成」，**不得承诺结论回群**，且必须点名跟踪入口；失败必须当轮说失败。
8. **bridge 从不构造你们的 argv**：cc-stand 生产代码（`bridge` / `dingconfig` / `cmd`，103 个非测试
   `.go` 文件）里你们的命令文法 **0 命中**，这是一条常跑的静态门禁。命令只存在于用户自撰的规则文本里。

## 7. 联调（L3）前置与规程

P2 或 P2′ 落地后，按下列顺序联调。**每一步都需要两侧显式授权**：真实受理会在你们库里建真实工作项。

| # | 前置 | 归属 |
|---|---|---|
| 1 | P2 已合入，或 P2′ 的 tenant 级唯一 `source_routes` 已配（同时限定 `source_type` 与 `source_tenants`） | 你们 / 我们（P2′） |
| 2 | 至少 1 个 enabled workspace（否则受理即退出码 4） | 你们 |
| 3 | worker 常驻（**受理不等于派发**） | 你们 |
| 4 | 你们的 CLI 在 cc-stand 的 launchd PATH 里；后装需 `make restart`，或我们在规则里写绝对路径 | 我们 |
| 5 | 跟踪入口（面板名或 Aone 项目）可写进回执，且发起人有权访问 | 我们 |
| 6 | 联调订阅设为 `approval` 档 + mock 发送优先；真实钉钉发送须显式授权 | 我们 |
| 7 | 取证：受理后由人手动跑一次 `work-item get <id> --format json`，核对 §3 的期望值域 | 双方 |
| 8 | （可选）固定审计身份环境变量，避免 launchd 与桌面部署下 actor 漂移 | 我们 |

**判据**：`work-item get` 显示工作项**未被投影为 `ignored`**，且 `flow_disposition` / `plan_id`
符合 §3 中你们给出的「进了需求流」取值。**不能把 cc-stand 本地的 `sent` 当成送达证明**，
也不能把「受理成功」当成「已派发」。

## 8. 符号名清单（行号漂移时以此为准）

`SourceType`（`server/contracts/common.py`）· `CollectWorkItemRequest` · `AdmitResultView` ·
`WorkItemView.flow_disposition`（`server/contracts/api.py`）· `work_item_admit` ·
`require_request_id` / `REQUEST_ID_MAX_LENGTH`（`scaffold/product/`）·
`uq_work_item_source_identity`（`server/persistence/models/work_item.py`）·
`route_by_source_scope`（`server/external_consumers/admission.py`）·
`observe_cc_stand_admissions` / `admission_observer`（`server/pipeline/`）·
`workspace_not_matched`（`server/routing/service.py`）· `work_item_get`（`scaffold/product/work_items.py`）·
`EXIT_OK/EXIT_USAGE/EXIT_CONFLICT/EXIT_POLICY`（`scaffold/render.py`）
