# 插件体系设计（格式、安装、授权与发现）

> 对应 Issue：[alibaba/cc-stand#35](https://github.com/alibaba/cc-stand/issues/35)（设计），为 [#34](https://github.com/alibaba/cc-stand/issues/34)（插件底座实现）、[#44](https://github.com/alibaba/cc-stand/issues/44)（待办插件）与 [#45](https://github.com/alibaba/cc-stand/issues/45)（日历插件）提供统一契约。

## 受托轮次的动作限制

带 Proxy 绑定的插件动作先验证当前轮次。受托 Stand 通过内部接力回传结果，不能使用 `plugin act` 写入外部系统，也不能在请求里另填一条宽松的 CC。普通接力回传轮次的 Stand 和 CC 取自真实轮次。参见[接力设计](stand-continuation-design.md)。

## 背景与范围

cc-stand 4.0 底座已经确立 Stand（workspace 目录树）与 CC（事件订阅）模型，见 [Workspace 树与 CC 设计](workspace-tree-design.md)。仓库现有两类编译期扩展（见 [Agent 与平台插件边界](platform-plugin-design.md)）：

- `agent/*` 负责接入不同的 Agent 运行时（ACP 或原生协议）。
- `platform/*` 负责消息平台连接、账号身份与底层能力接口（如 `Tasks`、`Calendar`、`Resources`），凭据只在这一层消费。

本设计定义位于这两层之上的用户级插件体系（`plugins/`），目标是在不修改主程序代码的前提下，为 Stand 和工作台扩展 IM 消息之外的工作能力，具体覆盖 4 个扩展点：

- 触发器：向 CC 提供消息之外的事件来源（如待办快到期、日程开始前）。
- 动作：向 Stand 和工作台页面提供业务动作，外部写操作仍受 CC 边界与发送策略约束。
- 产物：登记插件产出的数据类型，供动态与知识库关联。
- 页面：在主导航分隔线后挂载独立页面，停用或卸载时立即移出。

分期边界：

- 一期落地聚焦插件底座（`#34`）、官方待办插件（`#44`）、官方日历插件（`#45`），以及基于 GitHub Topic 的插件发现与 Gallery 索引规范。
- 后续阶段预留三类扩展口，本文明确其边界与约束，一期不提前实现重型基础设施：外部隔离运行时（CLI / HTTP / MCP Server）、有状态插件的独立持久化（例如人际图谱的独立 SQLite）、第三方沙箱页面与纯声明式主题风格包。其中 CLI 只先支持脚本触发器，动作仍只有内置的。

## 架构总览与基本原则

![cc-stand 4.0 插件体系整体架构与隔离边界](images/plugin-system-architecture.svg)

整套设计遵守 5 条硬原则：

- 白盒目录，改完即生效：每个插件对应数据目录下的一个独立文件夹，所有清单与说明可直接阅读、审计和修改；启动和重载时先做静态校验，不执行外部代码。
- 清单声明与授权状态分离：`plugin.yaml` 只声明插件需要什么能力；是否安装、是否启用、已授权限和 Stand 白名单归控制面 SQLite（`state.db`）所有，避免编辑或升级清单时静默扩权。
- 能力 Seam 复用，不造第二套通道：官方插件消费 `platform/*` 窄接口（`platform.Tasks`、`platform.Calendar`），不直接接触 DWS 凭据或绕过 `bridge` 外发；插件触发器与动作统一接入 CC，不另造触发引擎或第二套审批流。
- 隔离运行，单点故障不拖垮主进程：不引入 Go 动态 `.so`，不在 `bridge` 内嵌第三方 JS 引擎或加载进程内插件模块；单个插件校验失败、运行时超时或崩溃只影响该插件自身。
- 后端硬门禁，不靠提示词防注入：安装、启停、修改授权、调整 Stand 白名单和卸载等写接口在后端鉴权层直接拒绝来自 Agent 会话的调用，必须由本人在控制台显式确认。

## 安装目录与数据隔离

### 目录布局

```text
<data_dir>/
├── state.db                    # bridge 控制面主库（含 plugins 状态表，禁止插件直连）
├── plugins/                    # 插件代码与静态声明目录（升级或重装可整体替换）
│   ├── AGENTS.md               # 系统自动维护的插件开发/审计指南，供全局 Stand 阅读
│   └── <plugin_id>/
│       ├── plugin.yaml         # 必填：静态清单
│       ├── RECIPE.md           # 推荐：给全局 Stand 审计与重建的规格说明
│       ├── preview.png         # 可选：Gallery 预览图
│       ├── skills/             # 可选：标准 SKILL.md，按 Stand 白名单注入
│       │   └── SKILL.md
│       └── ...                 # 后续阶段可选：CLI 脚本、ui/index.html 等
└── plugin-data/                # 预留：有状态插件的独立持久化目录（升级/卸载默认保留）
    └── <plugin_id>/
        └── ...                 # 例如人际图谱插件的独立 graph.db
```

### 目录与持久化不变量

- 标识与路径约束：`<plugin_id>` 仅允许 `^[a-z0-9][a-z0-9-]{0,31}$`，目录名必须与 `plugin.yaml` 内的 `id` 一致；读取插件内任何文件时做符号链接解析（`EvalSymlinks`），拒绝路径穿越和目录逃逸。
- 代码与数据物理拆开：`<data_dir>/plugins/<id>/` 只放代码、说明和静态声明，升级覆盖或卸载插件时可直接替换或删除该目录；有状态插件（如未来的人际图谱、客户跟进记录）的业务数据单独落在 `<data_dir>/plugin-data/<id>/`，卸载插件时默认保留数据目录，由用户勾选决定是否一并清除。
- 严禁插件读写主库 `state.db`：`state.db` 由 `bridge` 单进程独占写入，插件不得建表或共享连接，避免写锁竞争和状态污染。需要结构化索引或全文检索的插件，在自己的 `plugin-data/<id>/` 下维护独立 SQLite 文件（文件权限 `0o600`、WAL 模式），宿主仅在运行隔离进程时通过环境变量 `CC_STAND_PLUGIN_DATA_DIR` 注入该目录路径（前提是清单声明了本地存储权限）。
- 私有存储对模型不可见：插件私有 SQLite 或本地文件只服务于插件自身逻辑，Agent 循环和模型不得直接读取底层数据库文件；需要让 Stand 使用的摘要或实体信息，必须通过插件声明的动作（如查询动作）或产物（`artifacts`）显式暴露。

## 插件说明格式

### `plugin.yaml` 清单规范

`plugin.yaml` 是唯一静态入口。以下以日历插件（`#45`）为例列出完整字段规范：

```yaml
api_version: cc-stand.plugin/v1
id: calendar
name: 日历
version: 1.0.0
summary: 按日程触发 Stand，也让它替你约会议。
author: cc-stand 官方
source: 钉钉 / 飞书
homepage: https://github.com/alibaba/cc-stand
category: 办公协同
tags: [日历, 日程, 官方]

runtime:
  kind: builtin              # 一期：builtin；后续扩展：cli | http | mcp
  capability: calendar       # kind=builtin 时绑定的 platform 接口能力
  timeout_sec: 15            # 单次运行时限的缺省值（最多 30 秒）
  interval_sec: 60           # 触发器多久检查一次，10～3600，缺省 60

permissions:
  - id: calendar.read
    label: 读取你的日程列表与详情
    risk: read               # read | local_write | external_write
  - id: calendar.write
    label: 创建、修改或取消你的日程
    risk: external_write

skills:
  - ./skills/SKILL.md

triggers:
  - id: before_event
    name: 日程开始前
    description: 在日程开始前指定分钟数触发 Stand 准备材料
    requires_permission: calendar.read
    when_schema:
      lead_minutes:
        type: integer
        default: 30
        min: 5
        max: 1440
      title_keywords:
        type: string_list

actions:
  - id: event_create
    name: 建日程
    description: 在平台日历创建日程或会议
    requires_permission: calendar.write
    visibility: [model, app]       # model=Stand可调用，app=插件页面按钮可调用
    side_effect: external_write    # read | local_write | external_write
    params:
      - name: title
        label: 日程主题
        type: string
        required: true
      - name: start
        label: 开始时间
        type: string
        required: true
      - name: end
        label: 结束时间
        type: string
        required: true
  - id: event_update
    name: 改时间
    requires_permission: calendar.write
    visibility: [model, app]
    side_effect: external_write

artifacts:
  - id: calendar_event
    name: 日程

page:
  kind: builtin              # 一期：builtin；后续扩展：html（沙箱 iframe / MCP Apps）
  route: /calendar           # builtin 路由；html 自动映射到 /plugins/app/<id>
  entry: ui/index.html       # kind=html 时的静态入口文件
  nav_label: 日历
  nav_icon: calendar
```

关键字段约束：

- `api_version` 固定为 `cc-stand.plugin/v1`，遇到不识别的未来主版本时拒绝加载并提示升级 cc-stand。
- `permissions[].risk` 收敛为三档面向用户的可读风险分级：`read`（只读平台或本机数据）、`local_write`（读写插件自己的本地数据目录）、`external_write`（创建/修改外部平台对象或发送外部请求）。
- `actions[].visibility` 区分模型可调用动作（`model`）与仅插件页面用户手点可调动作（`app`），减少纯界面操作对模型上下文的干扰。
- `triggers[].requires_permission` 与 `actions[].requires_permission` 引用的权限 ID 必须在顶层 `permissions` 中声明，否则静态校验失败。

### `RECIPE.md` 与静态校验命令

借鉴 Herdr 的白盒协作约定：

- `<data_dir>/plugins/AGENTS.md` 由 `bridge` 在启动时自动维护，记录当前版本 `cc-stand.plugin/v1` 的格式、目录规范与安装审计纪律，供全局 Stand 阅读。
- 社区插件推荐附带 `RECIPE.md`，用简洁纯文本写清功能、依赖、是否访问网络或本机文件、如何配置。全局 Stand 收到安装请求时先读 `RECIPE.md` 和 `plugin.yaml` 并向用户汇总风险；若原文件假设与本机环境有细微差异，也可据此协助调整。
- 提供统一静态校验入口 `cc-stand plugin check <dir>`（与 `bridge` 内部 `PluginManager` 复用同一套校验函数）：校验 `plugin.yaml` 语法、ID 与目录匹配、权限引用完整性、路径无穿越、平台能力兼容性。全局 Stand 协助准备插件目录后，必须先通过 `check` 再交由本人在界面确认安装。面向开发者的脚手架命令 `cc-stand plugin init` 留到二期外部运行时（`cli` / `http` / `html`）可执行后再配对提供，避免一期在界面或 CLI 产出无法运行的空壳插件。

## 授权模型与生命周期

![插件安装审批、扩权拦截与运行时四层权限收紧](images/plugin-lifecycle-and-auth.svg)

### 生命周期状态机

```mermaid
stateDiagram-v2
    [*] --> available : 发现于内置目录或磁盘未安装目录
    available --> active : 本人点击「同意并安装」写入 granted_permissions
    active --> disabled : 本人关闭启用开关（回收入口与触发器）
    disabled --> active : 本人重新启用
    active --> pending_reapproval : 热改/升级 plugin.yaml 新增未授权限
    disabled --> pending_reapproval : 热改/升级 plugin.yaml 新增未授权限
    pending_reapproval --> active : 本人重新确认授权
    active --> error : 热改 plugin.yaml 语法或约束非法
    disabled --> error : 热改 plugin.yaml 语法或约束非法
    error --> active : 修复清单且权限未膨胀
    error --> pending_reapproval : 修复清单但包含新权限
    active --> available : 本人卸载（官方目录插件可重装）
    disabled --> available : 本人卸载（官方目录插件可重装）
    active --> [*] : 本人卸载（纯本地/社区插件目录移除）
```

### 控制面状态表（SQLite `state.db`）

插件的安装与授权状态存入 `state.db` 的 `plugins` 表，由 `bridge` 单写：

- `id TEXT PRIMARY KEY`：插件稳定标识。
- `installed INTEGER NOT NULL`：是否已安装（0/1）。
- `enabled INTEGER NOT NULL`：是否启用（0/1）。
- `granted_permissions_json TEXT NOT NULL`：用户最后一次显式同意的权限 ID 列表。
- `stand_ids_json TEXT`：`NULL` 表示允许全部 Stand；非 `NULL` JSON 数组表示仅允许列表内的 Stand（空数组表示暂不授权任何 Stand）。
- `source_url TEXT`：安装来源（内置或 GitHub 仓库 URL，用于展示与追踪）。
- `updated_at INTEGER NOT NULL`：最后修改时间戳。

### 安装、重审与硬门禁规则

- 安装前二次核对：控制台点击「同意并安装」时，请求体携带页面展示给用户看的 `granted_permissions` 快照；后端在加锁后重新解析磁盘上的 `plugin.yaml`，校验两者覆盖关系，防止展示后到点击前文件被篡改。
- 权限膨胀自动暂停：文件监听或列表刷新发现 `plugin.yaml` 声明了不在 `granted_permissions` 里的权限时，立即将插件置为 `pending_reapproval`、停止触发器与动作执行、从导航移除入口，并在插件页提示重新确认。
- 后端硬拒绝 Agent 写操作：`POST /api/plugins/{id}/install`、`PUT /api/plugins/{id}`、`DELETE /api/plugins/{id}` 统一走人工控制鉴权，拒绝来自 Proxy / Execution / Stand 对话等 Agent 轮次的直接调用（返回 403）。全局 Stand 只能读取说明、写草稿文件或提交安装建议，不能替用户点同意。
- 官方插件的卸载语义：官方预装插件（待办、日历）允许停用也允许卸载；卸载会移除 `<data_dir>/plugins/<id>/` 与授权记录，插件回到「插件库」列表中可随时重新安装；外部平台已创建的待办与日程不会被删除。

### 运行时四层权限收紧检查

任何 Stand 轮次或页面调用插件能力前，`bridge` 按顺序执行四层检查（只收紧，不放宽）：

1. 插件必须满足 `installed && enabled && status == "active"`。
2. `granted_permissions` 必须包含该触发器或动作声明的 `requires_permission`。
3. 调用方属于某个 Stand 时，`stand_ids` 必须为 `NULL` 或包含该 `stand_id`（`skills/` 也仅注入给白名单内的 Stand）。
4. 属于 CC 触发或 Stand 调用动作时，必须通过该 CC 的 `boundary.allowed_actions` 检查；对外写入的动作遵守 CC 的 `send_policy`：`auto` / `always` 直接执行，`approval` 时拒绝并说明原因。

第 4 层的 CC 和 Stand 取自当前轮次，请求里填了别的就拒绝，没填的按轮次补上。是不是对外写入，看动作的 `side_effect` 和所用权限的 `risk`，任一个是 `external_write` 就算，没写 `side_effect` 也算。

**已知缺口**：插件动作还没有「提交后等本人批准再执行」的流程，也不进 Action Plan，结果不明时没有记录可核对，等 [#74](https://github.com/alibaba/cc-stand/issues/74)。Stand 对话的发送策略固定为请求批准，所以在对话里不能让 Stand 执行对外写入的插件动作。

## 扩展点设计

### 1. 页面扩展与主界面保护

- 导航挂载规则：声明了 `page` 且处于 `active` 的插件，按 `GET /api/plugins` 返回的顺序挂载在主导航分隔线之后（顶栏与左侧导航栏共用）；停用、报错、待重审或卸载时通过 SSE 事件 `plugins_changed` 实时移出。无 `page` 字段的插件不占导航位。
- 一期页面载体（`kind: builtin`）：待办（`/plugins/todos`）与日历（`/plugins/calendar`）由主控制台提供原生页面以保证交互质量（同时兼容 `/todos`、`/calendar` 重定向）；后端业务接口在每次请求入口先校验对应插件处于 `active`，未启用时返回 403。
- 禁止修改主页面 DOM：功能型插件不允许修改主控制台的既有页面结构、审批弹窗或权限确认界面，避免伪造授权交互或随前端升级崩溃。
- 后续扩展边界（不在一期实现）：
  - 第三方带界面插件采用 `kind: html`（对齐 MCP Apps SEP-1865），挂载在 `/plugins/app/<id>`，运行于不带 `allow-same-origin` 的 `sandbox="allow-scripts allow-forms"` iframe，静态资源经 `/api/plugin-assets/<id>/<path>` 下发严格 `Content-Security-Policy`（`connect-src 'none'`），通过 `postMessage` 由宿主核权后代调动作接口。
  - 主控制台可以预留少数固定位置（例如 Stand 页底部）给插件放面板，沙箱规则和第三方页面相同。位置由主控制台定，插件只能选；审批、授权和安装界面不开放。
  - 页面整体风格定制（类似 Herdr 的主题）单独留作纯声明式主题包扩展，仅允许覆盖配色、字体、圆角等 CSS 变量 Token，不运行脚本、不改 DOM 结构，放到后续阶段评估。

#### 工作区页面插件

「工作区」使用 `workspace` 注册为内置页面，默认未安装。客户端按路由加载页面。导航和直接访问 `/workspace` 都检查插件的安装、启用和运行状态。插件本身没有触发器、动作或额外授权，窗格里的 Stand、对话与知识库复用原有视图及权限检查。

浏览器以工作区、标签、分屏树三层保存布局。每个叶子引用一个窗格，窗格只记录资源类型、标识和显示名称。渲染时将分屏树换算成矩形，按窗格 ID 复用已挂载的编辑器。调整布局与跨标签移动保留输入，更换资源时重新建立编辑上下文。停用或卸载保留本机布局，正文和消息草稿不写入布局。操作示例见[工作区插件](user-guide/plugins.md#工作区插件)。

### 2. 触发器扩展与 CC 对接

插件触发器统一复用 CC 模型（[bridge/cc.go](../bridge/cc.go)），不另建第二套触发与外发流程：

- `CCSource.Kind` 新增常量 `CCSourcePlugin = "plugin"`，`CCSource.Ref` 格式为 `<plugin_id>:<trigger_id>`（例如 `calendar:before_event`、`todos:due_soon`）。
- 插件来源的 CC 不允许设 `takeover = true`（接管 CC 只属于对话）。
- `CCWhen` 扩展 `plugin_params map[string]any`，按 `plugin.yaml` 里对应触发器的 `when_schema` 做类型和边界校验（如 `lead_minutes` 限制在 5～1440 分钟）。
- 触发后的轮次归这条 CC：由它选的 Stand 在它的工作子目录里处理，受它的允许动作和发送策略约束，不和本人与这个 Stand 的对话排队。触发带来的正文只当资料，不形成授权（见[事件收件箱](event-pipeline-design.md)「Stand 对话的范围」）。
- 什么时候检查、去重、入箱、重试和状态展示由[统一调度框架](plugin-heartbeat-design.md)负责，插件只回答「现在有哪些命中」。日历、待办各查询一次平台、匹配全部 CC；`triggers[].command` 声明的脚本每条 CC 运行一次。
- 按去重键 `(CC, 触发器, 外部对象, occurrence_time)` 只触发一次；日程改期时 `occurrence_time` 变化，旧时间点失效、按新时间重新触发。

```mermaid
sequenceDiagram
    participant Platform as 平台日历（DWS / 飞书）
    participant Source as 日历来源
    participant Engine as Engine 调度框架
    participant Stand as 目标 Stand
    participant User as 用户（动态 / 审批）

    Engine->>Source: 到期检查（当前有效的日历 CC）
    Source->>Platform: 拉取窗口内日程（platform.Calendar）
    Platform-->>Source: 返回日程列表（含修改后的最新时间）
    Source-->>Engine: 满足条件的全部命中
    Engine->>Engine: 去重，复核授权与 CC，写入事件收件箱
    Engine->>Stand: 为触发它的 CC 开一轮（日程内容、交办说明与 CC 边界）
    Stand-->>Engine: 产出准备材料 / 草稿动作
    Engine->>User: 写入动态；对外动作按发送策略进审批
```

### 3. 动作与产物扩展

- CC 边界兼容：`CCBoundary.AllowedActions` 保留既有内置动作名（如 `reply`、`react`、`todo_create` 等）兼容存量数据；新增插件动作统一使用 `plugin:<plugin_id>:<action_id>` 格式（如 `plugin:calendar:event_create`），由 `PluginManager` 动态并入合法动作集合。
- 存量待办动作归口：`todo_create`、`todo_update`、`todo_done` 归口受 `todos` 插件的 `todo.write` 权限与 `stand_ids` 约束；3.x 升级上来的存量用户默认启用 `todos` 插件，避免既有规则升级后中断。
- 执行载体与 Stand 调用入口：
  - Stand 侧通过统一受控接口 `POST /api/plugins/{id}/actions/{action}` 与 CLI `cc-stand plugin act <plugin>:<action> --params '<json>'` 调用插件动作（CLI 先换到当前轮次的凭证，`--stand`、`--cc` 不用填；执行会话不能调用）；后端先按 CC `boundary.allowed_actions` 做第四层边界核验，再过 `AuthorizeAction`（插件激活 ∩ 权限已授 ∩ `stand_ids` 白名单）。
  - `Engine.SetPluginManager` 装配后，Stand 提示词上下文会自动按当前 Stand 与 CC 边界注入允许调用的插件动作说明及 `skills/` 文档（只读且防目录逃逸）。
  - 一期支持 `runtime.kind: builtin`，由 `bridge` 从 `plugins/runtime` 的注册表找到编译进程序的插件来执行，见[插件契约](#插件契约动作出口与官方插件归位)。
  - 后续阶段按同一动作协议（输入 `params` + `stand_id`，输出结构化结果）平滑扩展 `cli`（独立子进程、最小环境变量、JSON stdin/stdout、超时上限 30s）、`http`（受控 HTTP 请求）与 `mcp`（`bridge` 作为客户端托管 MCP Server，按 `stand_ids` 过滤暴露工具、写工具过审批、外部凭据走 OS Keychain）。
- 产物登记：`artifacts` 声明插件产出类型（如 `todo`、`calendar_event`），供动态流归类与后续知识库出处关联。

## 插件契约：动作出口与官方插件归位

触发器这一侧已经有统一契约 `TriggerSource`（抽到中性包 `internal/trigger`，由 `bridge` 与 `plugins/runtime` 平级别名复用，见[统一调度框架](plugin-heartbeat-design.md)），本节补上动作这一侧，并把日历、待办与工作区从 `bridge` 移到各自的包里。

| 步骤 | 内容 | 状态 |
| --- | --- | --- |
| 1 | 建 `plugins/runtime` 与 `internal/trigger`，日历、待办、工作区移出 `bridge`，非轮次动作入口接入检查点 | 已实现 |
| 2 | `platform.IsUnknownMutation` 映射 `unknown`（504 + `outcome: unknown`）、`params[].type` 静/动态校验；官方清单随程序更新 | 部分已实现（清单自动同步待补） |
| 3 | 批准后执行、读动作、`visibility`、对话里的旧待办并入插件 | 等 [#74](https://github.com/alibaba/cc-stand/issues/74) |

### 要解决的问题

1. 动作写死在 `bridge` 的一个 `switch` 里，加一个动作就要改核心；插件页面的新建、修改接口又各写了一遍。（第 1 步）
2. 平台已经能区分「确定失败」和「结果不明」（`platform.IsUnknownMutation`），动作接口却一律返回普通错误，Stand 可能重试出重复的日程。（第 2 步）
3. 参数类型只写在清单里，后端没有检查。（第 2 步）
4. 官方插件的清单在安装时写到磁盘，之后不随程序更新，已安装的用户看不到新加的内容。（第 2 步）
5. 待办有两套实现。钉钉对话里的旧待办（`cc-stand todo` 和 Action Plan 的待办动作）不经过待办插件，停用插件也关不掉。（第 3 步）

### 不变量

1. **插件只管怎么做，框架管能不能做。** 授权、CC 边界、发送策略、批准和记录都在框架，插件不自己判断。
2. **声明了触发器或动作，就必须走 CC。** 只有页面的插件可以没有这两项，但不能另开通道触发或外发。
3. **`Prepare` 只做本地检查，`Execute` 才访问外部。** 以后批准放在两者之间。
4. **框架不自动重试写动作。**
5. **核心不依赖具体插件。** `bridge` 不导入插件包，也不写死插件的 id。过渡期的例外：旧待办实现、旧动作名 `todo`、页面地址的转发表（`bridge/plugins_builtin.go`），以及检查点的 `plugin.todo.write`、`plugin.calendar.write`。

### 一次动作怎么走

```mermaid
flowchart LR
    S["Stand 轮次<br/>plugin act"] --> G
    U["插件页面<br/>本人点击"] --> G
    G["框架<br/>授权、CC 边界、发送策略"] --> P["插件 Prepare<br/>本地检查参数"]
    P --> K["预留给 #74<br/>批准、记录"]
    K --> X["插件 Execute<br/>访问平台"]
    X --> R["框架<br/>返回结果"]

    classDef fw fill:#fff1bd,stroke:#bb8a19,color:#513a00
    classDef ad fill:#eee5fc,stroke:#9264bc,color:#402264
    classDef old fill:#e2efff,stroke:#5087c8,color:#153d70
    classDef later fill:#f5f6f8,stroke:#8b95a5,stroke-dasharray:5 4,color:#354358
    class G,R fw
    class P,X ad
    class S,U old
    class K later
```

页面写入由检查点的「只给本人」策略把关，代替 CC 边界和发送策略；非 Proxy 轮次直接调用 `POST /api/plugins/{id}/actions/{action}` 同样走 `OwnerOnly` 检查点（`plugin.action.execute`），执行轮次一律拒绝，防止运行中的 Agent 剥离轮次头绕过鉴权、白名单和发送策略。页面和 Stand 用同一个 `Prepare` 和 `Execute`。

### 接口

契约在 `plugins/runtime`，和 `agent/runtime` 对应。主要类型如下，完整说明见代码：

```go
type Definition struct {
	Manifest []byte // plugin.yaml
	Recipe   string // RECIPE.md
	Order    int    // 在插件列表和导航里的先后
	Triggers func(EnvFunc) map[string]TriggerSource
	Actions  map[string]Action
	Queries  map[string]Query // 插件页面用的查询，不写进清单，Stand 调不到
}

type Action struct {
	Prepare func(params map[string]any) (Prepared, error)
	Execute func(ctx context.Context, env Env, prepared Prepared) (any, error)
}

type Prepared struct{ Params map[string]any } // 能存成 JSON

type Env struct {
	Profile    string // 平台账号；空表示默认账号
	SelfUserID string
	Tasks      platform.Tasks
	Calendar   platform.Calendar
}
```

- **插件包在 `init` 里登记**，由 `cmd/cc-stand` 导入，和 Agent 一样。登记时核对清单：触发器和动作声明了没实现，或实现了没声明，程序直接起不来。
- **账号和平台能力每次调用时传入**，现在都是默认账号，以后支持多个账号不用改插件。触发器来源拿到的是 `EnvFunc`，每次检查时取：平台配置会热更新，存下来会一直用旧的。
- **`Prepare` 不访问平台**，不拖慢自动执行，也少一个会失败的地方。给本人看的摘要等 #74 一起加，到时按 id 向平台查真实标题：Stand 传来的标题可能和 id 对不上，会让本人批准错对象。
- **建日程时的视频会议**：Stand 没写时不加；页面没选时传 `null`，由平台决定。

### 动作结果（第 2 步）

| 结果 | 含义 | Stand 该怎么做 |
| --- | --- | --- |
| `rejected` | 没有执行：没通过检查，或参数不对 | 按说明改参数，或告诉本人 |
| `succeeded` | 已完成 | 继续 |
| `failed` | 确定没有生效 | 可以重试 |
| `unknown` | 可能已经生效 | 不重试，告诉本人去平台核对 |

`unknown` 对应 HTTP `504` 与 `{"ok": false, "outcome": "unknown", "retryable": false, ...}`（与确定失败的 `502` + `outcome: "failed"` 及参数拒绝的 `400` + `outcome: "rejected"` 区分）；CLI 没有成功时以非零码退出。动作时限（`runtime.timeout_sec`）与脱离调用方取消的写动作上下文保护待后续步骤补齐。

### 官方插件归位

```text
internal/trigger/    # 跨来源中性的事件触发契约（插件与文档变化共用）
plugins/
├── runtime/         # 插件契约与注册表
├── calendar/        # plugin.yaml、RECIPE.md、触发器、动作、查询
├── todos/           # plugin.yaml、RECIPE.md、触发器、动作、查询
└── workspace/       # 纯页面插件：plugin.yaml、RECIPE.md（无触发器、无动作）
```

换一个插件也用得上的留在框架：调度、去重、授权、CC 边界、发送策略、选择平台和账号。只和具体插件有关的留在各自的包里。

依赖方向：`cmd/cc-stand → plugins/calendar、plugins/todos、plugins/workspace → plugins/runtime → platform、internal/trigger`，`bridge → internal/trigger、plugins/runtime`（且非插件的 `bridge/trigger_source.go`、`bridge/doc_triggers.go` 只依赖 `internal/trigger`，不反向依赖 `plugins/runtime`）。插件包不能导入 `bridge`，也不能互相导入，由 `scripts/check-cc-stand-boundary.sh` 检查。它们仍随程序编译和发布；原生页面留在 `web/`。`Engine.pluginEnv(ctx, platform, profile)` 已留出平台与账号参数扩展点，未指定时暂默认 `"dingtalkdws"`，等 [#94](https://github.com/alibaba/cc-stand/issues/94) 去掉默认硬编码。

**清单以程序内置的为准（第 2 步）。** 启动时更新磁盘上的官方清单，只保留用户改过的 `runtime.interval_sec` 和 `runtime.timeout_sec`，其他改动先备份再覆盖。新版本增加了权限时，照旧进入 `pending_reapproval`。

两个插件都不需要自己的数据库，实时读平台。人际图谱这类有状态的插件，数据放 `plugin-data/<id>/`。

### 等 #74 的部分（第 3 步）

在那之前现有行为不变：需要批准的写动作仍然拒绝，不另做一套插件审批；CC 没写 `allowed_actions` 仍表示全部允许；`visibility` 还没有检查，目前也没有插件用到。

**读动作也要等。** 按现有规则加上「查日程」，自动发送的 CC 就能查到本人的日程，别人在群里一问就可能发出去，所以要先定「谁能查」。代价是 Stand 查不到日程的 id，不能按要求改或取消某个日程，约会议（[#45](https://github.com/alibaba/cc-stand/issues/45)）也要等。

插件这一侧需要 #74：把 `Prepared` 存下来等本人批准、批准后原样执行；执行前再查一次授权；重启后把没执行完的按 `unknown` 处理；能区分「本人要求」和「别人触发」。

旧待办带着批准、去重、失败恢复和动作间的先后关系，都在 Action Plan 里，所以也放在这一步。并入时，待办插件停用不能连带拒绝同一轮里的回复。

### 验证

- **第 1 步**：`TestOfficialPluginRequests` 逐条核对动作和页面接口的状态码、返回内容和发给平台的参数，对照的记录是移动之前生成的。`TestSourceFollowsThePlatform` 核对平台热更新后来源用的是新平台，`TestRegisterChecksTheManifestAgainstTheCode` 核对清单与实现不一致时登记失败。
- **第 2 步**要覆盖：超时返回 `unknown` 且只写一次；清单更新后已安装的用户能看到变化，改过的检查周期还在。给 Stand 的结果说明变了，要按[智能体交互验证规范](agent-interaction-verification.md)做 L2。

## 插件发现与 Gallery 机制

![基于 GitHub Topics 的去中心化插件发现与 Star Credit 机制](images/plugin-gallery-discovery.svg)

参照 `herdr.dev/gallery/` 的轻量化去中心化思路，不自建重型插件商店后端和账号体系：

- 发布约定
  - 社区作者在公开 GitHub 仓库中按目录放置插件（单个仓库可包含多个插件子目录），至少提供 `plugin.yaml` 与 `RECIPE.md`（可选 `preview.png`）。
  - 为仓库添加约定 GitHub Topic **`cc-stand-plugin`**（未来若支持纯声明式主题包，另用 `cc-stand-theme`）。
- 定时扫描与质量过滤
  - 仓库提供 `.github/workflows/plugin-gallery.yml`（每小时定时执行 `scripts/build-plugin-gallery.mjs`），检索 `topic:cc-stand-plugin` 的公开仓库。
  - 扫描脚本对每个候选目录执行与 `cc-stand plugin check` 同源的静态清单校验，过滤掉没有合法 `plugin.yaml` 的空壳或误标仓库。
  - 同步采集原仓库的权威元数据：`stargazers_count`（Star 数）、`pushed_at` / `updated_at`（最近更新时间）、`owner.login` 与头像、`html_url`（精确到插件目录）、`recipe_url` 及可选 `preview_url`（`preview.png` / `preview.webp` / `preview.jpg`，社区预览图在公网展示前可加审核白名单），生成静态 `index.json`。
- 双端复用、画廊交互与贡献者 Credit
  - **官网公网 `/gallery`（后续接入 Pages）与本地控制台 `/plugins`「插件库」消费同一份 `index.json`**：外部贡献者发布后可在公网页面看到自己的卡片、头像与 Star 排名，本地控制台则带缓存读取同一份索引（断网可降级）。
  - 页面分为 **社区（Community）** 与 **官方示例（Official）** 两个页签（带计数），支持搜索以及 **按 Star 排序（热门）** / **按最近更新** 两项排序，以三列预览卡片网格展示（预览图或简介摘要 + 作者头像 + 插件名 + 作者名 + `★ Star`）。
  - **Star 即 Credit**：卡片与详情弹窗展示贡献者头像、名称与原仓库 Star 数；点击 Star 或作者链接直接跳转贡献者的 GitHub 原仓库点 Star，不维护第二套封闭点赞库，把社区声誉直接归还给贡献者本人。
- 详情弹窗、本地安装与 3 步免注册分享
  - 点击任意画廊卡片弹出详情窗：展示预览、能力与三档权限清单、实时 `RECIPE.md`（本地通过 `GET /api/plugins/{id}/recipe` 读取，社区直链仓库），官方插件可直接进授权确认安装，社区插件提供一键复制提示词与一键「交给全局 Stand」审计准备安装（附明确风险提示：社区插件不由官方背书，全局 Stand 先通读全部源码再由本人点击「同意并安装」）。
  - 控制台插件库底部提供对标 Herdr 的「发布你的插件（3 步，免注册）」引导：第 1 步一键复制或直接交给全局 Stand 生成 `plugin.yaml` 与 `RECIPE.md` 并跑 `cc-stand plugin check`；第 2 步推送到公开 GitHub 仓库并加 Topic `cc-stand-plugin`；第 3 步等待定时索引自动收录并同步 Star 排名。

## 后端接口契约与原型对齐

对齐北极星原型（`roadmap-web/src/demo/roadmap/session-triggers/PluginsPage.tsx`）并补齐授权与校验字段，正式实现 `#34` 时同步更新原型 mock 契约与 `specs/backend-api-contract.md`：

- `GET /api/plugins`：返回已安装插件与目录列表，每项包含 `id`、`name`、`version`、`summary`、`author`、`author_avatar`、`source`、`homepage`、`repo_url`、`recipe_url`、`preview_url`、`install_prompt`、`official`、`stars`、`updated_at`、`installed`、`enabled`、`status`（`available | active | disabled | pending_reapproval | error`）、`error`、`permissions`、`granted_permissions`、`triggers`、`actions`、`artifacts`、`page`、`stand_ids`、`manifest_path`。
- `GET /api/plugins/{id}/recipe`：读取插件的 `RECIPE.md` 正文（支持已安装插件与官方内置目录）。
- `POST /api/plugins/{id}/actions/{action}`：Stand 受控执行插件动作入口（对应 CLI `cc-stand plugin act`），后端强制校验四层权限闸门（插件激活 ∩ 权限已授 ∩ `stand_ids` ∩ CC `boundary.allowed_actions`）。
- `POST /api/plugins/{id}/install`（仅本人）：传入 `{ "granted_permissions": [...] }`，校验权限快照与当前 `plugin.yaml` 一致后落盘清单与官方 `RECIPE.md` 并激活，广播 `plugins_changed`。
- `PUT /api/plugins/{id}`（仅本人）：修改 `enabled`、`stand_ids`（或重置为全部允许）、`granted_permissions`（重审确认），广播 `plugins_changed`。
- `DELETE /api/plugins/{id}`（仅本人）：卸载插件，移除 `<data_dir>/plugins/<id>/` 与状态行（保留 `plugin-data/<id>/` 除非显式传 `purge_data=true`），广播 `plugins_changed`。
- `GET /api/plugins/watches`：每条有效插件 CC 的检查状态，说明它为什么没有触发。
- `POST /api/plugins/check`：对指定目录或清单内容做无副作用静态校验，供控制台与全局 Stand 复用。

## 首批插件落地约束（待办 #44 与日历 #45）

- 待办插件（`id: todos`，对应 `#44`）
  - 运行时：`builtin`，绑定 `platform.Tasks`（钉钉 DWS 复用既有待办能力，后续飞书按同一接口补实现）。
  - 权限：`todo.read`（只读）、`todo.write`（外发写）。
  - 页面：`/plugins/todos`（兼容 `/todos` 重定向），列表直接从平台实时读取，不把用户自己在钉钉建的待办复制到本地数据库；Stand 代建待办记录平台侧 ID 复用既有待办去重。
  - 触发器：`due_soon`（待办快到期时）、`overdue`（待办已逾期时；只管 CC 建立之后才到期、且逾期不超过 24 小时的）。
  - 动作：`todo_create`、`todo_done`（`visibility: [model, app]`）。
- 日历插件（`id: calendar`，对应 `#45`）
  - 平台契约扩展：在 `platform/capabilities.go` 新增窄接口 `platform.Calendar`（`ListCalendarEvents`、`CreateCalendarEvent`、`UpdateCalendarEvent`、`DeleteCalendarEvent`），先由 `platform/dingtalkdws` 实现，后续其他平台按能力可选实现。
  - 权限：`calendar.read`（只读）、`calendar.write`（外发写）。
  - 页面：`/plugins/calendar`（兼容 `/calendar` 重定向），实时拉取平台日程。
  - 触发器：`before_event`（日程开始前 `lead_minutes` 分钟触发，日程改期时触发时间随之重算）、`after_event`（日程结束后 `delay_minutes` 分钟触发；CC 建立之前就结束的不触发）。
  - 动作：`event_create`、`event_update`、`event_delete`（`visibility: [model, app]`）。

## 失败模式与降级

| 场景 | 行为与不变量 |
| --- | --- |
| 停用插件 | 立即移出导航入口、停止触发器调度、取消在途触发；引用该插件触发器的 CC 保留并标记为停用/受阻（提示「插件已停用」），不静默删除用户配置；重新启用后恢复。 |
| 卸载插件 | 删除 `<data_dir>/plugins/<id>/` 与控制面授权行；若存在 `<data_dir>/plugin-data/<id>/` 默认保留；关联 CC 保留并标记为失效原因「插件已卸载」；钉钉/飞书已创建的待办与日程不受影响。 |
| 手改 `plugin.yaml` 格式或字段错误 | 仅该插件进入 `status: error`（fail-closed），插件页展示脱敏校验错误，不影响 daemon 与其他插件。 |
| 升级或编辑清单新增未授权限 | 自动转为 `status: pending_reapproval` 并暂停运行，移出导航入口，等本人重新确认后恢复。 |
| Agent 尝试直接调用安装/授权/卸载接口 | 后端鉴权层直接返回 403，不改状态、不落盘。 |
| 当前消息平台未实现 `Tasks` 或 `Calendar` | 插件页与 CC 明确展示平台不支持，不空转、不伪造成功结果。 |
| 待办或日历平台写入超时/结果不明 | 对话里的建待办进入 Action Plan 既有 `unknown` 人工核对状态。插件动作目前只返回普通错误，改为返回 `unknown` 的设计见[插件契约](#插件契约动作出口与官方插件归位)。两者都不自动重放。 |
| 官网 Gallery 静态索引不可达 | 控制台降级为仅展示本地已安装插件与内置官方插件（待办、日历），不影响任何本地功能。 |

## 外部参考与取舍

- Herdr App 与 Gallery（`herdrdev/herdr-app`、`herdr.dev/gallery/`）：吸收其白盒目录、面向 Agent 自动维护的规范指南、`RECIPE.md`、`check` 静态校验，以及基于 GitHub Topic 的零后端 Gallery 发现与 Star 排序机制；不照搬其「mod 是完全受信脚本且无权限确认」的假设，因为 cc-stand 挂载个人真实工作 IM 账号。
- DeepSeek Harness（`deepseek-ai/deepseek-harness`）：吸收其双层清单分离（声明与本地启停分离）、能力 Seam 三角色解耦、可逆副作用回收，以及「非会话数据独立持久化且对模型不可见」原则；不照搬其进程内加载 Node/Cordis 模块的做法，cc-stand 保持 Go 单二进制重内核与进程外隔离。
- Magpie（`yetone/magpie`）：吸收其「内核固定、只开放指定扩展点」的做法，包括内置插件各自成包并用测试禁止核心反向依赖、页面只能读声明过的数据、主界面只开放固定位置的面板；不照搬其社区插件后台代码拥有用户全部权限、以及插件页面可以替换内置页面的做法。
- Antigravity / MCP Apps（SEP-1865）：吸收其后端硬拒绝 Agent 写插件权限接口、`visibility: [model, app]` 分离，以及后续第三方界面走 opaque-origin iframe + `postMessage` 的沙箱路线。

## 后续实现拆分与验证分级

按 `dev/4.0` 短分支协作规范，本设计评审通过后拆为 4 个独立短 PR 依次合入：

1. `#34` 插件底座：SQLite `plugins` 表、`PluginManager`（扫描、静态校验、`pending_reapproval`、生命周期回收）、`/api/plugins*` API 与 SSE、`cc-stand plugin check` CLI、`CCSourcePlugin` 与动态动作校验、控制台插件页与动态导航（同步更新 `roadmap-web` 原型契约与 `specs/backend-api-contract.md`）。
2. `#44` 待办插件：封装 `todos` 官方插件清单与动作权限归口、待办页、待办到期触发器源。
3. `#45` 日历插件：补齐 `platform.Calendar` 契约与 DWS 实现、`calendar` 官方插件清单、日历页、日程改期动态触发源。
4. Gallery 索引流水线：官网 GitHub Actions 扫描 `topic:cc-stand-plugin` 生成静态 `index.json`（含 Star、更新时间与校验过滤）并接入插件页社区区。

验证分级（遵循 [智能体交互验证规范](agent-interaction-verification.md)）：

- L1（确定性单测与集成测试）：清单静态校验、路径逃逸拒绝、权限膨胀 `pending_reapproval`、Agent 写接口 403 硬拒绝、四层权限交集检查、停用/卸载时 CC 降级、`platform.Calendar` 与 `platform.Tasks` mocked DWS 契约测试、日程改期触发重算测试，以及前端 `PluginsPage` 与导航动态显隐测试。
- L2（真实模型回放）：启用插件后验证 `skills/` 按 `stand_ids` 白名单注入、Stand 仅在授权范围内调用插件动作、外部写动作按 CC `send_policy` 进入草稿审批而非直发。
- L3（真实链路验收）：在测试账号下完成真实 DWS 待办与日程的读取、创建、修改时间后触发会前准备，以及卸载后导航移出与平台数据保留验收。
