# cc-stand 4.0 知识库设计

## 1. 背景与原则

cc-stand 4.0 已具备多 Stand 工作树、SQLite 消息归档（[消息归档设计](message-archive-design.md)）与事件派发能力，但个人工作资料缺少统一的版本管理、Stand 查阅依据、修改确认与文档变更触发机制；同时现有工作区存在普通 `.md` 改名/移动报错与断链拖垮目录列表的缺陷。

本设计遵循「**本地 Git 为底座、先打通主链路、后按需调优**」的原则，定义首版知识库的长期架构、状态归属、不变量与接口边界：

- **引入 Git 并充分利用原生能力**：将 Workspace 初始化为本地 Git 仓库，版本历史、修改审计、文本搜索、Diff、修改建议、三方合并、撤销与变动检查直接复用 Git，同时严格限定自动提交的范围，预合并不接触用户暂存区和正式工作树。
- **宿主 Agent 自主查阅（Agentic Search）**：不引入固定拼接上下文的 RAG 流水线，内核仅提供薄工具原语，由宿主 Agent 自主结合知识文档、历史消息与已有记忆核实信息，无需额外检索服务。
- **用户控制知识变更**：本人直接编辑；Stand 的新增与修改统一提交修改建议（`KnowledgeProposal`），经预合并校验与本人确认 Diff 后写入并提交。
- **复用已有底座**：文档变化接入统一调度框架（[Issue #93](https://github.com/alibaba/cc-stand/issues/93)，设计见已合入的 #97 `TriggerSource` + `Wake`），沿用 #82 的每条 CC 独立通道，不另建调度、监听与重试体系。
- **权限与调优解耦**：统一权限模型归口 [Issue #74](https://github.com/alibaba/cc-stand/issues/74)；检索与记忆效果调优另开独立 Issue，不预设形态，通过可插拔插件演进。

![cc-stand 4.0 知识库架构](images/knowledge-base-architecture.svg)

---

## 2. 架构与职责边界

### 2.1 Git 与 SQLite 的分工

| 能力 | 承载方式 | 复用方式与约束 |
| --- | --- | --- |
| 正文与目录树 | Workspace 本地 Markdown 文件树 | 本人可用控制台、VS Code、Obsidian 直接编辑 |
| 版本历史、审计与撤销 | Git commit（`commit_sha` / author / trailer）、`git log --follow`、恢复前复核并发修改 | 省去自建修订表与历史快照目录 |
| 查阅版本溯源 | 查阅前先提交目标文件的未提交修改，再从该提交读出正文，记录 `commit_sha + rel_path` | 草稿依据就是 Stand 当时读到的内容，不另存快照 |
| 文本搜索 | `git grep --untracked` | 不建索引；直接搜当前正文，`.gitignore` 命中的文件自动不参与 |
| 修改建议的保存、Diff 与合并 | 每条建议是一个 Git 提交，由 `refs/cc-stand/proposals/<id>` 引用；`git diff` 生成 Patch，`git merge-tree` 预合并 | 预合并不接触工作树和暂存区，冲突标记不会写进正文；不另存 Patch 文件 |
| 改名追踪与运行态排除 | 应用内 `git mv` 同步更新引用；`.gitignore` + 代码层双重排除运行态文件 | 外部移动或路径复用时显式标为待确认重绑 |
| 变动发现与远端协作 | 路径限定 `git status` / 有效正文修订 SHA；后续可复用 `git remote` / `pull` / `push` | 无需 `fsnotify`；远端只同步知识正文和历史，不含 `AGENTS.md`、`.stand/` 与 SQLite 中的资料引用 |
| 轻量业务状态 | SQLite `state.db`（基于 `dev/4.0` schema v12 顺延） | 存资料引用、查阅记录与修改建议状态，不把表数量写死为架构约束 |

### 2.2 技术架构流程图

```mermaid
flowchart TB
    subgraph INPUT["1. 工作事件"]
        direction LR
        IM["群聊 / 单聊"]
        CMD["本人指令"]
        DOC_EVENT["单篇文档变化"]
        TIMER["定时 / 插件"]
    end

    BRIDGE["Bridge · 统一调度（#93/#97 TriggerSource）· Event Inbox · 独立通道（#82）"]

    IM --> BRIDGE
    CMD --> BRIDGE
    DOC_EVENT --> BRIDGE
    TIMER --> BRIDGE

    subgraph AGENT["2. 宿主 Agent · Stand（Agentic Search）"]
        direction LR
        UNDERSTAND["1. 理解任务"]
        DECIDE["2. 自主查证与核实（证据不足继续查）"]
        ANSWER["3. 产出草稿 / 提修改建议"]
        UNDERSTAND --> DECIDE --> ANSWER
    end

    BRIDGE --> UNDERSTAND

    subgraph CTX["3A. 其他上下文与可选插件扩展"]
        direction TB
        HISTORY["History · 原始消息与对话（SQLite 归档）"]
        MEMORY["Memory · 已有记忆（.gitignore 排除）"]
        EXT["可选插件扩展 · 独立 Issue（Plugin / MCP · 不预设形态）"]
    end

    subgraph KB["3B. cc-stand 知识库内核 · Git 原生"]
        direction TB
        TOOLS["知识查阅工具（list / search / read）"]
        REFS["Stand 资料引用（应用内改名同步更新 · 目录动态包含 · 排除运行态）"]
        DB[("SQLite · state.db（资料引用 / 查阅记录 / 修改建议状态）")]
        GIT["Workspace · 本地 Git 仓库（Markdown · 搜索 · 历史与撤销 · 修改建议 · 预合并 · 路径隔离提交）"]

        TOOLS --> REFS --> GIT
        TOOLS --> DB
        DB -.-> GIT
    end

    DECIDE <-->|按需查证| HISTORY
    DECIDE <-->|按需查证| MEMORY
    DECIDE <-.->|按需增强| EXT
    DECIDE <-->|受控查阅与证据返回| TOOLS

    subgraph REVIEW["4. 本人审批与知识维护"]
        direction TB
        SEND["Bridge 审批与发送策略（展示实际查阅版本与片段）"]
        PROPOSE["KnowledgeProposal（存为 Git 提交 · 展示 Patch）"]
        APPROVE["merge-tree 预合并 · 本人确认 Diff"]
        OWNER_EDIT["本人直接编辑 / 导入（控制台 · VS Code · Obsidian）"]

        SEND -.->|本人手动点同时更新知识| PROPOSE
        PROPOSE --> APPROVE
    end

    ANSWER -->|提交草稿| SEND
    ANSWER -->|提交修改建议（propose）| PROPOSE
    DB -->|查阅记录| SEND
    APPROVE -->|复核版本后写入并路径隔离 commit| GIT
    OWNER_EDIT -->|保存 / commit| GIT

    GIT -->|单篇有效正文修订 SHA → #93/#97 TriggerSource · 应用内保存 Wake| DOC_EVENT

    PERM["权限归口 Issue #74（首版仅约束工具返回范围，不构成磁盘强隔离）"]
    PERM -.-> BRIDGE
    PERM -.-> KB

    style AGENT fill:#f5f3ff,stroke:#7c3aed,color:#5b21b6
    style KB fill:#f0fdf4,stroke:#16a34a,color:#166534
    style EXT fill:#fff7ed,stroke:#ea580c,color:#9a3412
    style BRIDGE fill:#eff6ff,stroke:#2563eb,color:#1e3a8a
    style GIT fill:#183654,stroke:#183654,color:#ffffff
    style SEND fill:#ecfdf5,stroke:#059669,color:#065f46
    style APPROVE fill:#fef3c7,stroke:#d97706,color:#92400e
    style PERM fill:#f8fafc,stroke:#64748b,color:#334155
```

### 2.3 现有代码基础与前置修复

现有 `bridge/tree` 存在两类必须先修的缺陷：普通 `.md` 执行 `Rename` / `Move` 时会误入目录 Stand 标记修复逻辑并返回 `not a directory`；操作目录软链会移动真实目标，且 `List` 遇到单个断链或越界链接会导致整个父目录请求失败。[文件操作](../bridge/tree/workspace.go) · [HTTP 路径](../bridge/tree_api.go) · [工作区不变量](workspace-tree-design.md)

---

## 3. Git 工作区、路径排除与资料引用

### 3.1 Git 仓库约束与路径隔离提交

```text
<data_dir>/
  workspace/                     本地 Git 仓库（知识正文与版本库）
    .git/                        Git 版本数据
    .gitignore                   排除运行态文件、工作子目录与临时产物
    .stand/stand.yaml            根 Stand 身份
    公共排查/登录失败.md          共享知识文档
    项目组/.stand/stand.yaml     子 Stand 身份
    项目组/当前进展.md            项目文档
  state.db                       轻量业务状态（v12 顺延）
```

- **系统 Git 依赖**：调用本机 `git` CLI，最低版本 2.38（`git merge-tree --write-tree` 从该版本起提供）。由 `cc-stand doctor` 与启动诊断检查；未安装或版本过低时在控制台给出安装引导。
- **路径隔离提交（保护用户暂存区）**：用户与其他本地工具可能同时操作 Workspace 的 Git 暂存区。cc-stand 的每次自动提交都用 `git commit --only -- <路径>`，只包含本次操作涉及的合法知识文件，用户已暂存的其他文件保持原样；未跟踪的新文件先执行 `git add -N -- <路径>`。同一文件若被用户部分暂存，按磁盘上的完整正文提交。
- **不用临时索引提交**：用 `GIT_INDEX_FILE` 提交后推进 `HEAD`，主暂存区仍是该文件的旧内容，用户下一次 `git commit` 会把刚写入的正文改回去。临时索引只用于生成修改建议（第 4.3 节），不推进 `HEAD`。
- **串行化**：仓库级互斥锁串行化 cc-stand 自身发起的 Git 写操作，避免进程内 `.git/index.lock` 竞争。
- **已有仓库与已跟踪运行态文件**：`.gitignore` 不会自动停止跟踪此前已被 Git 纳入历史的文件。初始化已有 Git 仓库时须检查是否存在已跟踪的运行态文件（如 `MEMORY.md`、`AGENTS.md`、`.stand/` 等），在控制台提示处理方案（例如 `git rm --cached` 解除跟踪并保留磁盘文件），并在提交前再次按排除规则过滤路径。
- **提交失败与恢复**：用户正在合并或变基、提交钩子拒绝、`index.lock` 被占用时，自动提交会失败。此时磁盘正文保持不变，控制台显示「尚未记录版本」和原因，不跳过用户的钩子，也不结束用户的合并。未提交的修改由 `git status` 就能查出，下一次提交时补上，不另记待恢复操作。修改建议的恢复见第 4.3 节。
- **外部编辑的版本记录与 CC 订阅解耦**：对工作区内所有符合资料规则的 Markdown 文件，定期以及在应用打开、知识工具查阅之前，按路径隔离提交外部编辑。没有订阅 CC 的普通文档同样有完整版本历史。
- **导入与嵌套仓库**：导入本地 Markdown 文件夹时跳过源目录的 `.git/`，保留相对路径并生成导入 commit；若后续把某共享子目录挂为独立团队仓库，将其加入根 `.gitignore` 并对该子目录单独操作，不做 Git Submodule。

### 3.2 软链容错与运行态文件排除

- **软链边界**：`List` 先识别符号链接并逐项标记断链、循环或越界，单个异常链接不影响同目录其他条目；树内合法链接显示为只读跳转。写入、改名、移动、新建子项和选作 CC 工作目录时校验各级路径，拒绝经软链操作。只有真实目录才进入 Stand 标记修复。
- **双重排除规则**：以下路径（不区分大小写）同时写入工作区根 `.gitignore` 并在 `bridge/tree` 公共判断函数中排除，作用于文档发现、搜索、导入、提交、历史管理与文档 CC：
  - 任意层级的 `MEMORY.md`、`memory/`
  - 任意层级的 `AGENTS.md`、`skills/`、`.stand/`
  - 根目录 `USER.md`（映射到 `<data_dir>/self.md`）
  - CC 工作子目录（CC 的 `folder` 或直接包含 `MEMORY.md` 的目录；本人仍可浏览编辑，也可显式把单篇移入知识目录）

### 3.3 资料引用与失联重绑语义

| 引用方式 | 行为与身份边界 |
| --- | --- |
| 单篇文档（以 `ref_id` 为稳定引用标识） | 绑定规范化相对路径与最近已知内容指纹；应用内改名/移动走 `git mv` 并同步更新资料引用与文档 CC。Git 本身不提供永久文件 ID，`git log --follow` 依赖内容相似度；若外部移动、删除或「移走旧文件后在原路径新建同名文件」导致身份无法确认，将单篇引用标为**待确认失联**并暂停自动提供，Git rename 检测仅给出重绑候选由本人核对 |
| 整个目录 | 动态包含目录下符合第 3.2 节规则的普通 Markdown；新增自动纳入，移出自动退出；遇到独立子 Stand 与系统保留目录停止向下遍历 |

挂载目录时界面明确提示「当前目录及后续新增的知识文档均可被此 Stand 查阅」。Stand 默认可查阅自己目录下的普通文档（排除运行态与工作子目录）；其他文档须显式引用（支持快捷设为「所有对话可用」）。移除引用后，后续知识工具调用立即停止返回该资料。

**权限与风险边界（权限归口 [Issue #74](https://github.com/alibaba/cc-stand/issues/74)）**：

1. 首版不引入独立权限矩阵或敏感资料传播拦截，只守一条规则：**知识工具只返回交给当前 Stand 的资料**。
2. **这不是安全边界**：Agent 与服务运行在同一系统用户下，具备本机文件或 Shell 工具的 Agent 仍可直接读盘绕过工具；强制文件隔离与统一轮次权限由 #74 负责。
3. **自动发送风险提示**：当目标 Stand 存在 `auto` 或 `always` 发送策略的 CC 时，为其添加资料的确认界面须明确提示「该 Stand 存在自动发送的 CC，资料内容可能直接进入对外回复」，由本人决定。

---

## 4. 查阅工具、查阅记录与修改建议

### 4.1 四个基础工具

服务端根据当前活动轮次上下文解析 `stand_id`、`cc_id` 与 `round_id`，忽略调用方自报身份：

| 工具 | 职责 | 约束 |
| --- | --- | --- |
| `knowledge.list` | 列出交给当前 Stand 的资料目录与文件 | 限定当前 Stand 引用范围，排除运行态文件 |
| `knowledge.search` | 在当前 Stand 资料范围内搜索文本 | 用 `git grep --untracked` 按固定字符串搜当前正文，多词用 `--all-match` 要求同一文件全部命中，服务端把标题命中的排在前面；搜索范围由资料引用换算成路径传入，路径按字面匹配，返回前再按排除规则过滤一次。底层实现通过接口解耦，后续可替换或走插件 |
| `knowledge.read` | 读取指定文档章节或完整正文 | 先提交该文件的未提交修改，再从该提交读出正文；返回前记录版本与交付片段，`commit_sha` 一并返回给 Agent |
| `knowledge.propose` | 提交新建或候选修改建议 | 模型提交候选内容、理由与所依据的 `commit_sha`，服务端在该版本上生成建议提交，不直接改主工作树 |

### 4.2 查阅记录的精确追溯原则

草稿审批展示的依据必须与 Stand 当时真正获得的内容一致。做法是**先提交，再从提交里读**：`search` 命中的文件和 `read` 的目标文件有未提交修改时，先按第 3.1 节提交，再用 `git show <commit_sha>:<rel_path>` 取正文返回给 Agent。这样记录的版本与返回的内容必然相同，读取期间文件再被修改也不影响。

| 情况 | 记录方式与回看行为 |
| --- | --- |
| 正常查阅 | 记录 `commit_sha + rel_path + locator` 与返回的片段，用 `git show` 精确回看 |
| 查阅前提交失败 | 查阅照常进行，读磁盘正文；`commit_sha` 留空，只记返回的片段，界面提示「完整版本无法回看」 |
| 用户改写历史后该提交已不存在 | 展示当时返回的片段，同样提示「完整版本无法回看」 |
| 本轮无工具查阅记录 | 界面显示 **「没有通过知识工具查阅的记录」**（不写「本轮没有查阅知识库」），避免本人因 Agent 直接读盘而误判 |

不用 `git hash-object -w` 保存未提交的正文：没有引用指向的对象会被 `git gc` 清理（默认约两周），届时无法回看。代价是查阅可能把本人写到一半的内容记成一个版本，历史会更细，正文不受影响。

若起草后文档已有更新提交，审批卡片同步提示本人核对最新正文。

### 4.3 本人编辑、修改建议与手动改稿沉淀

- **本人编辑与历史恢复**：控制台、VS Code 或 Obsidian 保存后，Stand 下次查阅即时生效；控制台保存校验 ETag 后写入并通过路径隔离 commit 提交，同时调用 #93/#97 的 `Scheduler.Wake`。恢复历史版本（`revert`）同样须先校验当前正文是否存在并发修改或未提交改动，确认后再写入并生成新 commit。
- **修改建议存为 Git 提交**：Stand 提交候选修改时须带上所依据的 `commit_sha`（来自 `read` 的返回值）。服务端以该提交为父提交，用临时索引生成一个只改目标文件的提交，由 `refs/cc-stand/proposals/<id>` 引用；新建内容以 `HEAD` 为父提交，按 create-only 校验。
  - 父提交必须是 Stand 查阅的版本，不能换成提交建议时的 `HEAD`：否则本人在此期间的修改会被三方合并当作「建议要删除的内容」而丢失。没有可用版本时（查阅前提交失败、历史已被改写）拒绝生成建议，要求重新查阅。
  - 建议提交不在任何分支上，不改变 `HEAD`、工作树和主暂存区；有引用指向，所以不会被 `git gc` 清理。`git push` 默认不带上它，但 `git log --all` 和部分图形工具会显示。展示给本人的 Patch 由 `git diff` 现算。
- **确认时用 `git merge-tree` 预合并（绝不污染主工作树）**：不在主工作区执行 `git apply --3way`，它冲突时会把 `<<<<<<<` 标记写进正式 Markdown，并让主暂存区进入 `UU` 状态。确认按以下顺序进行，全程持写锁：
  1. 提交目标文件的未提交修改；提交失败则不继续，返回原因。
  2. 执行 `git merge-tree --write-tree HEAD refs/cc-stand/proposals/<id>`。有冲突、目标文件已改名或删除、新建路径已被占用时，返回 `409` 及细节，正文与暂存区保持原状，由本人解决或重新生成建议。
  3. 从合并结果取出目标文件，复核磁盘正文仍与 `HEAD` 一致后原子替换（沿用 [文件原子替换](../dingconfig/config.go)），再做路径隔离提交，trailer 写入 `CC-Stand-Proposal: <id>`。
  4. 更新建议状态并删除该引用。拒绝建议时同样删除引用。
- **中断恢复**：重启后仍为 `pending` 的建议，若历史中已有对应 trailer 的提交，补记为 `applied`；否则保持 `pending`。若写入正文后、提交前退出，本人再次确认时合并结果与 `HEAD` 相同，直接记为 `applied`，不会重复写入。没有对应记录的建议引用在启动时清理。
- **手动从改稿沉淀知识**：本人修改回复草稿后，草稿操作栏提供一个安静的手动入口（「同时更新知识」）；点击后复用同一 `KnowledgeProposal` 流程，由 Stand 基于改稿差异生成修改建议供本人确认，不点击不调用模型（自动分析每次改稿是否值得沉淀留待后续 Issue）。

---

## 5. SQLite 轻量业务状态（基于 `state.db` schema v12 顺延）

复用现有 Store 单写者与迁移机制，不新建独立检索数据库；表结构随真实业务演进，首版核心状态包括：

| 表名 | 关键字段 | 用途 |
| --- | --- | --- |
| `knowledge_refs` | `ref_id, subject_kind, stand_id, target_kind, rel_path, last_blob_hash, include_new, status, policy_rev` | Stand 单篇/目录引用及「所有对话可用」；支持外部移动失联检测与重绑 |
| `knowledge_reads` | `round_id, cc_id, stand_id, rel_path, commit_sha, excerpt, locator, delivered_at` | 返回工具内容前落库；`commit_sha` 为空表示查阅前提交失败 |
| `knowledge_proposals` | `id, target_path, is_create, proposal_commit, status, reason, origin_round_id, applied_commit, created_at` | 修改建议状态机（`pending` / `conflict` / `applied` / `rejected`）；基础版本就是 `proposal_commit` 的父提交，不重复存 |

正文、检索词与私有来源不写入运行日志（`slog` 仅记录操作 ID、状态、耗时与计数）。

---

## 6. 文档变化触发 CC（Git + #93 统一调度 + #82 独立通道）

文档变化接入[统一调度框架](plugin-heartbeat-design.md)，运行时实施依赖 [Issue #93](https://github.com/alibaba/cc-stand/issues/93) 的代码落地。周期检查、去重、入箱与失败降频由框架负责，不另建 `fsnotify` 监听或独立重试表。[事件架构](event-pipeline-design.md) · [通道与处理键](../bridge/lane.go) · [CC 校验](../bridge/cc.go) · [派发器](../bridge/dispatch/dispatcher.go)

文档 CC 不是插件：没有插件清单和插件授权，插件一侧的对账不会读到它。因此它与插件**共用调度内核和受理命中的流程，登记与授权各走各的**：

| 环节 | 文档 CC 的做法 |
| --- | --- |
| 登记 | 单独使用 `owner = "document"`。对账时读取启用的文档 CC，整组 `Sync` 为一个条目，一次检查匹配全部文档 CC；对账时机与插件相同（启动、CC 变化、每分钟） |
| 检查 | 实现 `TriggerSource`。`TriggerWatch` 的 `PluginID` 为空，`TriggerID` 为 `changed`，`Params` 带 `ref_id` |
| 受理 | 复用去重、`PutOnce` / `PutAgain`、按事件状态记「已触发」和单次最多 10 条的规则。去重键为 `CC ID \| document:changed \| EntityID \| Occurrence` |
| 再次授权 | 不调用 `AuthorizeTrigger`，改为确认 CC 仍启用、资料引用仍有效且未失联、文档仍在该 Stand 的资料范围内 |
| 事件与轮次 | 以 `document` 为事件来源提交，不冒用 `plugin/proactive`；文档内容标为外部内容，不当作本人指令 |

为此，框架受理命中的部分需要支持非插件来源：再次授权由来源一侧提供，去重记录和事件来源不限定为插件。调度内核不用改。

- **CC 来源**：新增 `CCSourceDoc`（`source.kind=document`、`source.ref=<ref_id 或 rel_path>`），仅允许叠加规则，目标 `folder` 限本 Stand；首版仅支持单篇文件（对目录返回 `400`）。`normalizeCC` 放行 `document` 并禁止接管；`loadCCs` 载入文档 CC；文档 CC 仅通过资料绑定接口管理，`/api/cc` 拒绝写入或修改 `document` 来源。
- **文件级有效修订语义与去重键**：
  - `EntityID` 为目标文档标识，`Occurrence` 为**目标文档最近一次有效正文变化的 Commit SHA**（而非仓库全局 `HEAD`）：其他文档提交不触发本文档 CC；纯改名默认不触发正文变化 CC。
  - 文档静默一段时间后才报告命中，连续保存合并为最新的有效修订。同一文档先后两次稳定修改 A → B → A，各自触发。静默窗口内改回原文且中间没有产生提交的，不触发；中间因查阅等原因已提交过的，按最新修订触发一次。
  - 基线使用 `TriggerWatch.CreatedAt`：绑定时先提交目标文档的未提交修改，再创建 CC，提交时间不晚于 `CreatedAt` 的修订不算命中，避免刚建 CC 就触发。停机期间同一文档产生多个提交，合并为最新有效修订。
- **及时唤醒与独立通道**：应用内保存或确认修改建议并提交后，调用调度内核的 `Wake("document", <条目键>)` 提前检查一次，周期检查负责最终发现变化；沿用 #82 每条 CC 独立处理通道，与本人控制台对话互不阻塞。

---

## 7. HTTP 接口草案

沿用 `/api/tree`、`/api/tree/file`、`/api/tree/recent`、`/api/tree/rename` 与 `/api/tree/move` 供本人管理文件（应用内保存、改名与移动同步执行路径隔离提交或 `git mv`，并在保存后调用 `Wake`）。

| 方法及路径 | 说明 |
| --- | --- |
| `POST /api/knowledge/imports` | 预览或导入本地 Markdown 文件夹（跳过源 `.git/` 并生成导入 commit） |
| `GET /api/knowledge/history` | 查询单篇文档 `git log --follow` 历史及指定 `commit_sha` 差异/正文 |
| `POST /api/knowledge/revert` | 校验并发修改后，将单篇文档恢复到指定历史 `commit_sha` 并生成新 commit |
| `POST /api/knowledge/search` | 在当前 Stand 资料范围内执行本地文本匹配，返回可定位片段 |
| `PUT /api/knowledge/bindings` | 配置 Stand 资料引用与单篇文档变化 CC（写入文档 CC 唯一入口）；返回目标 Stand 是否含自动发送 CC 的提示标记 |
| `GET /api/knowledge/rounds/{round_id}/reads` | 返回本轮通过知识工具查阅过的实际版本、片段与文档更新状态 |
| `POST /api/knowledge/proposals` | Stand 或本人手动从改稿提交新建或候选修改建议（存为建议提交，返回 Patch） |
| `POST /api/knowledge/proposals/{id}/decision` | 预合并并确认写入提交，或拒绝建议；对已处理的建议重复请求返回原结果 |

错误码：`400` 参数或路径非法、`403` 超出当前 Stand 资料范围或操作主体不符、`404` 资源不存在、`409` 预合并冲突、ETag 并发冲突、失联待重绑或新建路径已存在。

---

## 8. 后续独立演进（另开 Issue）

- **统一权限模型（[Issue #74](https://github.com/alibaba/cc-stand/issues/74)）**：轮次权限统一裁决、权限分级、敏感资料约束与事前工具硬隔离。
- **检索与记忆效果调优（独立 Issue，可插拔形态）**：不预设范式，基于主链路真实使用效果通过可插拔插件评估与引入增强能力（如 FTS5、分级读取、语义/混合检索、专业记忆服务、外部知识源）。
- **协作与沉淀扩展（各自独立 Issue）**：利用 Git 远端同步知识正文（Stand 身份、`AGENTS.md` 与资料引用的同步需另行设计）、自动改稿学习、缺资料提问并记住、按批准结果统计资料效果、定期整理、目录级变化 CC、归档与发布模式。
