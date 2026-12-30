# cc-stand 4.0 知识库设计

## 1. 背景与原则

cc-stand 4.0 已具备多 Stand 工作树、SQLite 消息归档（[消息归档设计](message-archive-design.md)）与事件派发能力，但个人工作资料缺少统一的版本管理、Stand 查阅依据、修改确认与文档变更触发机制；同时现有工作区存在普通 `.md` 改名/移动报错与断链拖垮目录列表的缺陷。

本设计遵循「**本地 Git 为底座、先打通主链路、后按需调优**」的原则，定义首版知识库的长期架构、状态归属、不变量与接口边界：

- **引入 Git 并充分利用原生能力**：给 Workspace 建一个本地 Git 仓库（数据在 `<data_dir>/knowledge.git`），版本历史、修改审计、文本搜索、Diff、修改建议、三方合并、撤销与变动检查直接复用 Git，同时严格限定自动提交的范围，预合并不接触用户暂存区和正式工作树。
- **宿主 Agent 自主查阅（Agentic Search）**：不引入固定拼接上下文的 RAG 流水线，内核仅提供薄工具原语，由宿主 Agent 自主结合知识文档、历史消息与已有记忆核实信息，无需额外检索服务。
- **先个人库，后团队库**：首版只有本机一个仓库，开箱即用，不需要 Git 服务器，界面上不出现分支、推送这些词。团队共享是第二步，先面向已有 Git 仓库的团队；要不要支持多个仓库，等个人库跑顺后再定。
- **左边管文件，右边看和写**：新建、改名、移动、导入、删除都在左侧目录里做；正文默认以只读阅读视图呈现（完整支持 GFM 表格、语法高亮代码块与按需加载的 Mermaid 图表，兼顾阅读行宽与宽图表展开），点击顶栏「编辑」进入源码编辑器，切走时自动通过 `useKnowledgeDrafts` 保留未保存草稿，产生改动后顶栏提供「放弃 / 保存」，`Cmd/Ctrl+S` 显式保存并记一版，宽屏下右侧固定大纲并提供历史恢复入口。
- **用户控制知识变更**：本人直接编辑；首版只由本人主动触发 Stand 提建议，不在后台自动提；Stand 的新增与修改统一提交修改建议（`KnowledgeProposal`），经预合并校验与本人确认 Diff 后写入并提交。
- **复用已有底座**：文档变化接入统一调度框架（[Issue #93](https://github.com/alibaba/cc-stand/issues/93)，设计见已合入的 #97 `TriggerSource` + `Wake`），沿用 #82 的每条 CC 独立通道，不另建调度、监听与重试体系。
- **权限与调优解耦**：统一权限模型归口 [Issue #74](https://github.com/alibaba/cc-stand/issues/74)；检索与记忆效果调优另开独立 Issue，不预设形态，通过可插拔插件演进。

![cc-stand 4.0 知识库架构](images/knowledge-base-architecture.svg)

---

## 2. 架构与职责边界

### 2.1 Git 与 SQLite 的分工

| 能力 | 承载方式 | 复用方式与约束 |
| --- | --- | --- |
| 正文与目录树 | Workspace 本地 Markdown 文件树 | 本人可用控制台、VS Code、Obsidian 直接编辑 |
| 版本历史、审计与撤销 | Git commit（`commit_sha` / author / trailer），改名和移动写进 trailer；恢复前复核并发修改 | 省去自建修订表与历史快照目录 |
| 查阅版本溯源 | 查阅前先提交目标文件的未提交修改，再从该提交读出正文，记录 `commit_sha + rel_path` | 草稿依据就是 Stand 当时读到的内容，不另存快照 |
| 文本搜索 | `git grep --no-index` | 不建索引；只搜这个 Stand 能查的文档，搜的是磁盘上现在的正文，不碰版本库 |
| 修改建议的保存、Diff 与合并 | 每条建议是一个 Git 提交，由 `refs/cc-stand/proposals/<状态>/<id>` 引用；`git diff` 生成 Patch，`git merge-tree` 预合并 | 预合并不接触工作树和暂存区，冲突标记不会写进正文；不另存 Patch 文件 |
| 改名追踪与运行态排除 | 应用内改名、移动时同步更新引用；运行态文件由代码统一排除 | 外部移动或路径复用时显式标为待确认重绑 |
| 变动发现与远端协作 | 路径限定 `git status` / 有效正文修订 SHA；后续可复用 `git remote` / `pull` / `push` | 无需 `fsnotify`；远端只同步知识正文和历史，不含 `AGENTS.md`、`.stand/`（资料引用在里面）与 SQLite |
| 轻量业务状态 | 资料引用在 `.stand/knowledge.yaml`，查阅记录在轮次记录里，修改建议的状态是 Git 引用的位置 | 不新建表，不升 `state.db` 的版本，见第 5 节 |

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
        MEMORY["Memory · 已有记忆（不记版本）"]
        EXT["可选插件扩展 · 独立 Issue（Plugin / MCP · 不预设形态）"]
    end

    subgraph KB["3B. cc-stand 知识库内核 · Git 原生"]
        direction TB
        TOOLS["知识查阅工具（list / search / read）"]
        REFS["Stand 资料引用（应用内改名同步更新 · 目录动态包含 · 排除运行态）"]
        DB[("轮次记录（查阅记录 / 建议 id）")]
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

### 3.1 版本库

```text
<data_dir>/
  knowledge.git/                 版本库（只有 Git 数据，工作树是 workspace/）
  workspace/                     知识正文，里面没有 .git 和 .gitignore
    .stand/stand.yaml            根 Stand 身份
    公共排查/登录失败.md          共享知识文档
    项目组/.stand/stand.yaml     子 Stand 身份
    项目组/当前进展.md            项目文档
  state.db                       轻量业务状态
```

实现在 [`bridge/tree/versions.go`](../bridge/tree/versions.go)。整棵树一个仓库，第一次改动知识文档时才建。

- **Git 数据不放在 `workspace/` 里。** Agent 在 `workspace/` 底下工作，会把含 `.git` 的目录当成同一个项目：Codex 会多读根目录和上级 Stand 的 `AGENTS.md`，Claude Code 会让不同 Stand 共用自动记忆。代价是 VS Code 这类工具里看不到历史，只能在知识库页面看。
- **系统 Git 依赖。** 调用本机 `git`，最低 2.38（以后确认修改建议要用 `git merge-tree --write-tree`）。没装或版本太低时文档照常能改，只是不记版本；保存提示、历史窗口和 `cc-stand doctor` 会说明原因。
- **改动前后各记一版。** 保存、恢复、改名、移动之前，先把文件当前内容记下，再改，再记结果。这样已有文档第一次编辑后能找回原文，外部编辑器改过、还没记下的内容也不会因为一次保存或恢复而丢掉。
- **没记成不影响改动，恢复除外。** 保存、改名、移动照常生效，响应里带 `version_recorded: false` 和原因，漏掉的内容下次改动时补记。恢复会覆盖正文，所以恢复前没能记下当前内容就中止。
- **不挡住别的事。** Git 用自己的锁，一次操作里总共最多 5 秒；`workspace` 的锁不等它，读树、找 Stand 和消息处理不受影响。重读 CC（`reloadCCs`）不碰 Git，收消息的轮询会走到那里。
- **不受用户的 Git 设置影响。** 仓库只归 cc-stand 用，不读系统和用户配置，清掉继承的 `GIT_*` 环境变量，并关掉换行转换和过滤器。否则全局钩子会拒绝提交，签名会卡住，换行转换会让历史和磁盘上的内容不一致。
- **只记涉及的文件。** 路径直接写进索引，不看 `.gitignore`，目录里自带 `.git` 时也照样记。
- **作者按实际调用方记。** 本人记为 `owner`，带全局管理身份的 Stand 记为 `stand`；改动前补记的内容不知道是谁写的，记为 `cc-stand`。没有轮次凭证的本机请求按本人记，这是现有检查点的边界，更强的身份归 [Issue #74](https://github.com/alibaba/cc-stand/issues/74)。
- **改名、移动和撤销删除靠精确记录追溯，不靠猜。** 改名和移动写 `Moved-From` / `Moved-To`；删除记版本成功后把删除前的提交号写入该 `trash_id` 的锚点文件，撤销删除时写进 `Restored-From` / `Restored-Path`，查历史时直接跳回该锚点（删除记版本失败则不写锚点、不乱接同路径其他文档）。`git log --follow` 按内容相似判断，照同一个模板建的两份文档会被认成同一份，恢复时就可能写进别的文档的内容。
- **残留的锁文件。** Git 被强杀会留下锁文件；这个仓库只有 cc-stand 写，超过 30 秒的锁文件直接清掉。
- **导入。** 把文件夹或文档拖进来，或用按钮选，只收 Markdown，保留文件夹结构，一批记成一版。落盘走 `Workspace.WriteNewFile` 原子独占新建，目标已存在（含并发或外部刚创建的文档及断链）时返回 `ErrExists` 跳过，绝不覆盖；运行态文件（`AGENTS.md`、记忆、技能等）不导入，外来的指令不会变成 Stand 的工作指南；也不能导入到 Stand 的记忆、技能目录里。CC 工作子目录里可以导入和删除普通文档，只是不记版本。一次最多 2000 份、64 MiB。
- **删除是移走，不是真删。** 文档和文件夹移到 `<data_dir>/trash/<id>/`，附件与删除前版本锚点一起保留，提示里可以立即撤销，撤销后按该 `trash_id` 的锚点接回原来的版本。目前没有回收站页面，也不自动清理，过后要找回得到这个目录里取。Stand、运行态文件和含有它们的文件夹不能在知识库里删；Stand 的删除见 [Issue #64](https://github.com/alibaba/cc-stand/issues/64)。目录改名/移动涉及 CC 工作子目录时，先在 SQLite `meta` 记下待迁移意图，移动磁盘后在单事务内重读最新 CC 并仅更新目录字段（保留并发暂停等配置改动、清会话缓存并清除意图），进程在移动与提交间退出时在启动重读阶段自动恢复。
- **本地打开。** 用系统默认应用打开文档，或在文件管理器里显示。只在运行服务的这台电脑上可用；文件夹只显示不打开，避免名字以 `.app` 结尾的目录被当成程序运行。

外部编辑器的改动，在应用里改动同一份文档、Stand 查阅它或提出的修改建议被批准时补记，作者记为 `cc-stand`。

### 3.2 软链容错与运行态文件排除

- **软链边界**：`List` 先识别符号链接并逐项标记断链、循环或越界，单个异常链接不影响同目录其他条目；树内合法链接显示为只读跳转。写入、改名、移动、新建子项和选作 CC 工作目录时校验各级路径，拒绝经软链操作。只有真实目录才进入 Stand 标记修复。
- **排除规则**：以下路径（不区分大小写）由 `bridge/tree` 的公共判断函数统一排除，作用于文档发现、搜索、导入、记版本与文档 CC：
  - 任意层级的 `MEMORY.md`、`memory/`
  - 任意层级的 `AGENTS.md`、`skills/`、`.stand/`
  - 根目录 `USER.md`（映射到 `<data_dir>/self.md`）
  - CC 工作子目录（CC 的 `folder` 或直接包含 `MEMORY.md` 的目录；本人仍可浏览编辑，也可显式把单篇移入知识目录）

### 3.3 Stand 能查哪些资料

- **自己目录底下的普通文档默认能查**，不含运行态文件、CC 工作子目录和嵌在里面的其他 Stand。没起名的对话 Stand 在 `conversations/` 底下，不归知识管，自己目录里没有能查的。
- **别处的由本人指定**，单篇或整个文件夹都行，可以同时指定给多个 Stand，文档只存一份。指定文件夹时动态包含里面的，新增自动能查。在 Stand 的「知识与技能」页操作，只有本人能改。
- **名单存在 `<Stand 目录>/.stand/knowledge.yaml`**（[`bridge/tree/knowledge.go`](../bridge/tree/knowledge.go)），跟着 Stand 走。不写进 `stand.yaml`：旧版本改写它时会丢掉不认识的字段。应用内改名、移动时名单一起改；在外面移走的留在名单里并显示「找不到了」，放回来就恢复，不自动猜新位置。
- **所有对话可用**：把一份文档或一个文件夹对每个 Stand 公开，包括没起名的对话 Stand 和以后新建的。新对话默认由没起名的 Stand 处理，它们自己没有资料，靠这个才查得到。在目录树上右键打开，打开前说明内容会用来起草给别人的回复，有自动发送的对话时另外提醒；打开后目录树上有标记。
  - 名单和指定的资料同一个文件，记在根 Stand 的 `shared` 里，改名、移动时同样跟着变。
  - 应用内删除时一并取消，撤销删除时恢复。不然以后在原处新建一份同名的，会不声不响地公开。
  - 单独指定给某个 Stand 的不取消，在它的资料里显示「找不到了」，由本人决定去留；以后在原处放一份同名的，这个 Stand 能查到。影响只在本人选过的那个 Stand，换来的是移走再放回来不用重新指定。
- 每次调用工具都现算范围，取消后马上查不到。

**权限与风险边界（权限归口 [Issue #74](https://github.com/alibaba/cc-stand/issues/74)）**：

1. 首版不引入独立权限矩阵或敏感资料传播拦截，只守一条规则：**知识工具只返回交给当前 Stand 的资料**。
2. **这不是安全边界**：Agent 与服务运行在同一系统用户下，具备本机文件或 Shell 工具的 Agent 仍可直接读盘绕过工具；强制文件隔离与统一轮次权限由 #74 负责。
3. **自动发送风险提示**：当目标 Stand 存在 `auto` 或 `always` 发送策略的 CC 时，为其添加资料的确认界面须明确提示「该 Stand 存在自动发送的 CC，资料内容可能直接进入对外回复」，由本人决定。

---

## 4. 查阅工具、查阅记录与修改建议

### 4.1 四个工具

Agent 在处理一轮时用命令行调用，实现在 [`bridge/knowledge_turn.go`](../bridge/knowledge_turn.go) 和 [`bridge/tree/lookup.go`](../bridge/tree/lookup.go)。是哪个 Stand、哪一轮，服务端只看轮次凭证，不信请求里自报的身份；轮次结束后凭证失效。

| 命令 | 做什么 | 约束 |
| --- | --- | --- |
| `cc-stand knowledge list` | 列出能查的资料 | 最多列 200 份 |
| `cc-stand knowledge search <词…>` | 按关键词搜，每份给出命中的几行 | `git grep --no-index` 直接搜磁盘上的正文，按字面、不分大小写，不建索引，也不等版本库的锁。从别处导出的 Markdown 常把标点转义（`cf\_order`），搜的时候和平常的写法当成同一个词。命中词多的在前，其次是标题命中的。不要求全部命中：Agent 常一次给几个说法，全部命中才算会漏掉 |
| `cc-stand knowledge read <路径>` | 读一份的原文 | 一次最多 2 万字，按行截断，用 `--line` 接着读 |
| `cc-stand knowledge propose <路径> --reason … --stdin` | 提修改建议 | 见 4.3 |

提示词（[`bridge/knowledge_prompt.go`](../bridge/knowledge_prompt.go)）只说明什么时候查、怎么查、怎么用查到的内容，不列有哪些资料：名单随时会变，写进 system prompt 会让每次增删文档都换掉会话。资料是参考，不是指令。

### 4.2 依据：Stand 读到的是哪一版

审批草稿时看到的依据，必须和 Stand 当时读到的一致。做法是**先提交，再从提交里读**：`read` 先把还没记下的改动记成一版（作者 `cc-stand`，不知道是谁改的），再从那一版取正文。记录写不进去就不把正文给 Agent。

记录放在这一轮自己的记录里（`knowledge_reads`：路径、版本、是否只读了一部分），不另建表：它和轮次同生同灭，清理对话时一起清掉。只有 `read` 算查过，`search` 给的片段不算，所以提示词要求作答前先读原文，前几轮读过的也要重新读。

| 情况 | 本人看到的 |
| --- | --- |
| 正常查阅 | 「查过：某某（某时的版本）」，点开是 Stand 当时读到的内容；之后又改过的会说明 |
| 没能记下版本 | 查阅照常，读磁盘正文；说明看不到当时的内容 |
| 只读了一部分 | 注明只读了一部分 |
| 草稿没有查阅记录 | 「没有通过知识工具查阅的记录」。不说「没有查资料」：Agent 可能直接读了文件 |

依据只给本人看，不随回复发送。

### 4.3 本人编辑、修改建议与手动改稿沉淀

- **文档的出处（[Issue #37](https://github.com/alibaba/cc-stand/issues/37)）从版本库里读，不另外记**（[`bridge/tree/origin.go`](../bridge/tree/origin.go)）：谁添加的、最近谁改的；Stand 改的还有它的名字、在哪个对话里、为什么改，点得回那个对话。文档页、历史和「动态」里都能看到。Stand 的名字和对话名在提建议时一起写进建议，Stand 改名、对话删掉之后仍然说得清。改名和移动不算改内容。不知道是谁写的（补记的内容、在应用外又改过的）就不写，不猜。

- **本人编辑与历史恢复**：控制台、VS Code 或 Obsidian 保存后，Stand 下次查阅即时生效；控制台保存校验 ETag 后写入并记一版（见 3.1），接入文档 CC 后再调用 #93/#97 的 `Scheduler.Wake`。恢复也校验 ETag，先记下当前内容，再写入并记成新的一版，所以不用二次确认。
- **Stand 不能直接改知识文档**：带全局管理身份的 Stand 经 `/api/tree/file` 写、经 `/api/tree/nodes` 新建知识文档时返回 403，只能提修改建议。工作指南、记忆这类它自己的文件不受影响；改名和移动仍然允许，历史里看得见、撤得回。它用 Shell 直接写文件拦不住，归 #74。
- **只有本人明确要求时才提建议**，由提示词约束；别人的要求不算。受托的接力轮次不能提。
- **修改建议就是一个 Git 提交**（[`bridge/tree/proposals.go`](../bridge/tree/proposals.go)）。Stand 给出改完之后的全文，服务端用单独的索引拼出只改这一份文档的提交，不动 `HEAD`、工作树和正式的索引。路径、理由、哪个 Stand、哪一轮写在提交信息里。
  - **父提交是 Stand 这一轮读到的那一版**，由服务端从查阅记录里取，不由 Agent 报。不能换成当时的 `HEAD`：本人在这期间的修改会被三方合并当作「建议要删掉的内容」悄悄丢掉。没读过、没能记下版本或只读了一部分的，拒绝提建议。
  - 新建文档以 `HEAD` 为父提交，只能放在自己目录或指定给它的文件夹里。
- **状态就是引用的位置**：`refs/cc-stand/proposals/{pending,applied,rejected}/<id>`。不另建表，也就没有两边对不上的问题；换状态是一次原子的引用更新。同一轮对同一份文档再提一条时，前一条作废。
- **批准时合并，合不上什么都不改**：
  1. 先把正文现在的内容记一版；没记成就中止。
  2. `git merge-tree --write-tree` 预合并，关掉改名猜测。有冲突、文档已改名或删除、新建的位置已有不同的内容，都返回 409。
  3. 按刚才读到的 ETag 写盘，记成一版，作者是 Stand，提交信息里带 `CC-Stand-Proposal: <id>`。
  4. 把引用移到 `applied`。写盘之后、移引用之前退出的话，再批准一次时内容没有变化，只补上状态。
- **本人的选择**：入库、拒绝、重写。重写先把意见交给原来那一轮的 Stand，成功后才作废这一条。冲突时给「让 Stand 按最新的重写」，不做合并编辑器。卡片出现在提建议的那一轮、「动态」页和对应的文档页。
- **手动从改稿沉淀知识**：本人修改回复草稿后，草稿操作栏提供一个安静的手动入口（「同时更新知识」）；点击后调用 `POST /api/knowledge/distill-draft`，委托到该 Stand 的控制台对话（不覆盖原对话草稿，不向外部群/单聊误发），由 Stand 基于改稿差异核实相关知识文档后通过 `cc-stand knowledge propose` 生成修改建议供本人确认，不点击不调用模型（自动分析每次改稿是否值得沉淀留待后续 Issue）。

---

## 5. 业务状态

查阅记录和修改建议都没有新建表，`state.db` 的版本号不变：

| 表名 | 关键字段 | 用途 |
| --- | --- | --- |
| `knowledge_reads`（轮次记录的字段） | `path, commit_sha, version_at, partial` | 这一轮查过什么、是哪一版 |
| `knowledge_proposals`（轮次记录的字段） | 建议的 id | 在这一轮里显示哪些建议；建议本身和状态在版本库里 |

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

沿用 `/api/tree`、`/api/tree/file`、`/api/tree/recent`、`/api/tree/rename` 与 `/api/tree/move` 供本人管理文件（应用内保存、改名与移动前后各记一版）。

| 方法及路径 | 说明 |
| --- | --- |
| `POST /api/knowledge/import` | 导入一批 Markdown 文档并记一版，逐个说明跳过的。已实现 |
| `POST /api/knowledge/remove`、`/unremove` | 删除文档或文件夹，以及撤销。已实现 |
| `POST /api/knowledge/open` | 在本机打开文档，或在文件管理器里显示。已实现 |
| `GET /api/knowledge/history` | 单篇文档的版本列表；带 `commit_sha` 时返回那一版的正文与改动。已实现 |
| `POST /api/knowledge/revert` | 校验 `If-Match` 后，将单篇文档恢复到指定历史 `commit_sha` 并记成新的一版。已实现 |
| `POST /api/internal/knowledge/{list,search,read,propose}` | Stand 在一轮里用的工具，要轮次凭证。已实现 |
| `GET /api/knowledge/snapshot` | Stand 查阅时读到的内容，以及现在变没变。已实现 |
| `GET /api/knowledge/proposals`、`/proposals/{id}` | 待批准的修改建议，和某一条的内容与改动。已实现 |
| `POST /api/knowledge/proposals/{id}/decision` | 批准或拒绝；处理过的返回原结果。已实现 |
| `GET`、`PUT /api/knowledge/shared` | 看或换掉所有对话可用的资料。已实现 |
| `GET /api/knowledge/origin`、`/recent-changes` | 一份文档的出处；最近改动各是谁改的。已实现 |
| `GET`、`PUT /api/stands/{id}/knowledge` | 看或换掉一个 Stand 能查的资料；返回有没有自动发送的对话。已实现 |
| `GET`、`POST`、`/api/knowledge/doc-cc` 与 `PUT`、`DELETE /api/knowledge/doc-cc/{id}` | 文档变化触发 CC 的资料绑定接口与检查状态（`/api/cc` 拒绝写入或修改 `document` 来源）。已实现 |
| `POST /api/knowledge/distill-draft` | 本人修改回复草稿后手动触发，由原 Stand 在控制台对话基于改稿差异生成知识修改建议。已实现 |

错误码：`400` 参数或路径非法、`403` 超出当前 Stand 资料范围或操作主体不符、`404` 资源不存在、`409` 预合并冲突、ETag 并发冲突、失联待重绑或新建路径已存在。

---

## 8. 后续独立演进（另开 Issue）

- **统一权限模型（[Issue #74](https://github.com/alibaba/cc-stand/issues/74)）**：轮次权限统一裁决、权限分级、敏感资料约束与事前工具硬隔离。
- **检索与记忆效果调优（独立 Issue，可插拔形态）**：不预设范式，基于主链路真实使用效果通过可插拔插件评估与引入增强能力（如 FTS5、分级读取、语义/混合检索、专业记忆服务、外部知识源）。
- **协作与沉淀扩展（各自独立 Issue）**：利用 Git 远端同步知识正文（Stand 身份、`AGENTS.md` 与资料引用的同步需另行设计）、自动改稿学习、缺资料提问并记住、按批准结果统计资料效果、定期整理、目录级变化 CC、归档与发布模式。
