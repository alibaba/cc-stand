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

能力演进与当前边界：

- 当前已落地：插件底座（`#34`）、官方待办（`#44`）与日历（`#45`）、`runtime.kind: cli` 本地子进程执行器、`runtime.kind: http` 防 SSRF HTTP 动作执行器、脚本探测触发器、独立持久化目录 `plugin-data/<id>/`、第三方 HTML 隔离沙箱页面（`page.kind: html`）与居中弹窗/顶栏固定交互、外发写动作审批流（`plugin_action_approvals`，含超时 `unknown` 人工核对）、后台目录热监听（SSE `plugins_changed`）、待安装/扩权多点提醒、GitHub/本机零 Token 导入与从源更新、开发者 CLI（`plugin init / check --publish / import`），以及基于 GitHub Topic 的静态索引发布（GitHub Pages `plugin-gallery/index.json`）。
- 后续按需扩展：`runtime.kind: mcp` 执行器与插件级 OS Keychain 凭据保管、与 `#41`（`cc-stand://` 资源 URI）打通的产物跳转、非钉钉消息平台（如飞书）的 `Tasks`/`Calendar` 原生实现，以及纯声明式主题风格包。

## 架构总览与基本原则

![cc-stand 4.0 插件体系整体架构与隔离边界](images/plugin-system-architecture.svg)

整套设计遵守 5 条硬原则：

- 白盒目录，改了要确认：每个插件对应数据目录下的一个独立文件夹，所有清单与说明可直接阅读、审计和修改；启动和重载时先做静态校验，不执行外部代码。非官方插件的文件变了就停下，本人重新确认后才继续运行。
- 清单声明与授权状态分离：`plugin.yaml` 只声明插件需要什么能力；是否安装、是否启用、已授权限和 Stand 白名单归控制面 SQLite（`state.db`）所有，避免编辑或升级清单时静默扩权。
- 能力 Seam 复用，不造第二套通道：官方插件消费 `platform/*` 窄接口（`platform.Tasks`、`platform.Calendar`），不直接接触 DWS 凭据或绕过 `bridge` 外发；插件触发器与动作统一接入 CC，不另造触发引擎。动作的审批目前是单独一套，见「已知缺口」。
- 隔离运行，单点故障不拖垮主进程：不引入 Go 动态 `.so`，不在 `bridge` 内嵌第三方 JS 引擎或加载进程内插件模块；单个插件校验失败、运行时超时或崩溃只影响该插件自身。
- 后端把关，不靠提示词：导入、安装、启停、修改授权、调整 Stand 白名单、卸载和批准等写接口在后端拒绝 Agent 轮次的调用，也不放行说不清来源的请求，必须由本人确认（规则见「谁能操作插件」）。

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
- 严禁插件读写主库 `state.db`：`state.db` 由 `bridge` 单进程独占写入，插件不得建表或共享连接，避免写锁竞争和状态污染。需要结构化索引或全文检索的插件，在自己的 `plugin-data/<id>/` 下维护独立 SQLite 文件（文件权限 `0o600`、WAL 模式），宿主运行插件脚本时通过环境变量 `CC_STAND_PLUGIN_DATA_DIR` 注入该目录路径。
- 私有存储对模型不可见：插件私有 SQLite 或本地文件只服务于插件自身逻辑，Agent 循环和模型不得直接读取底层数据库文件；需要让 Stand 使用的摘要或实体信息，必须通过插件声明的动作（如查询动作）或产物（`artifacts`）显式暴露。
- 上面两条靠约定，不是隔离：命令行插件和 Agent 都以本人身份运行，技术上读得到这些文件（见「已知缺口」）。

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
  kind: builtin              # 已支持：builtin | cli | http；后续扩展：mcp
  capability: calendar       # kind=builtin 时绑定的 platform 接口能力
  endpoint: ""               # kind=http 时的默认基础 URL（禁止回环与链路本地地址）
  timeout_sec: 15            # 外部运行时单次调用超时上限（默认 15s，最大 30s）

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
- `permissions[].risk` 收敛为三档面向用户的可读风险分级：`read`（只读平台或本机数据）、`local_write`（读写插件自己的本地数据目录）、`external_write`（创建/修改外部平台对象或发送外部请求）。它决定要不要批准，由作者填写；命令行插件实际做了什么，cc-stand 不核实。
- `actions[].visibility` 区分给 Stand 用的动作（`model`）和给插件页面用的动作（`app`），不写就是两边都给，写了别的值清单校验报错。只写 `app` 的动作不进 Stand 的提示词和 CC 边界选项，轮次调用返回 403；只写 `model` 的动作，页面调用由宿主拒绝。本人在控制台直接调用不受限制。
- `triggers[].requires_permission` 与 `actions[].requires_permission` 引用的权限 ID 必须在顶层 `permissions` 中声明，否则静态校验失败。

### `RECIPE.md` 与静态校验命令

借鉴 Herdr 的白盒协作约定：

- `<data_dir>/plugins/AGENTS.md` 由 `bridge` 在启动时自动维护，记录当前版本 `cc-stand.plugin/v1` 的格式、目录规范与安装审计纪律，供全局 Stand 阅读。
- 社区插件推荐附带 `RECIPE.md`，用简洁纯文本写清功能、依赖、是否访问网络或本机文件、如何配置。全局 Stand 收到安装请求时先读 `RECIPE.md` 和 `plugin.yaml` 并向用户汇总风险；若原文件假设与本机环境有细微差异，也可据此协助调整。
- 提供统一静态校验与脚手架入口：
  - `cc-stand plugin init <id> [--with-page]`：在指定目录生成可发布的插件脚手架（`plugin.yaml`、`RECIPE.md`、示例 CLI 动作脚本与可选沙箱 HTML 页面），开箱即通过静态校验。
  - `cc-stand plugin check <dir> [--publish]`（与 `bridge` 内部 `PluginManager` 复用同一套校验函数）：校验 `plugin.yaml` 语法、ID 与目录匹配、权限引用完整性、路径无穿越、`command` / `http endpoint` 合法性与超时上限（<= 30s）；附带 `--publish` 时额外核验发布必需项（非空 `RECIPE.md`/`README.md`、`summary`/`author`、保留 ID 防冒用，以及禁止目录内混入 `.env` / 私钥等敏感文件）。
  - `cc-stand plugin import <github:owner/repo[/subdir] | local-dir>`：CLI 端直接静态校验并导入到 `<data_dir>/plugins/<id>/` 待确认安装态（不执行脚本、不自动授权）。

## 授权模型与生命周期

![插件安装审批、扩权拦截与运行时四层权限收紧](images/plugin-lifecycle-and-auth.svg)

### 生命周期状态机

```mermaid
stateDiagram-v2
    [*] --> available : 发现于内置目录或磁盘未安装目录
    available --> active : 本人点击「同意并安装」写入 granted_permissions
    active --> disabled : 本人关闭启用开关（回收入口与触发器）
    disabled --> active : 本人重新启用
    active --> pending_reapproval : 新增未授权限，或文件和上次确认时不同
    disabled --> pending_reapproval : 新增未授权限，或文件和上次确认时不同
    pending_reapproval --> active : 本人重新确认，或文件改回确认过的内容
    active --> error : 热改 plugin.yaml 语法或约束非法
    disabled --> error : 热改 plugin.yaml 语法或约束非法
    error --> active : 改回确认过的内容
    error --> pending_reapproval : 修复清单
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
- `approved_digest TEXT NOT NULL`：用户最后一次显式同意时插件目录的内容摘要。
- `stand_ids_json TEXT`：`NULL` 表示允许全部 Stand；非 `NULL` JSON 数组表示仅允许列表内的 Stand（空数组表示暂不授权任何 Stand）。
- `source_url TEXT`：安装来源（内置或 GitHub 仓库 URL，用于展示与追踪）。
- `updated_at INTEGER NOT NULL`：最后修改时间戳。

### 安装、重审与硬门禁规则

- 安装前二次核对：授权弹窗列出权限、会在本机执行的命令（`run_commands`）和会请求的地址（`request_urls`）；重新确认权限时用同一个弹窗。控制台点击「同意并安装」时，请求体携带页面展示给用户看的 `granted_permissions` 快照；后端在加锁后重新解析磁盘上的 `plugin.yaml`，声明的权限比快照多就拒绝。弹窗打开之后、点击之前又改了别的文件，以点击那一刻的文件为准。
- 权限膨胀自动暂停：文件监听或列表刷新发现 `plugin.yaml` 声明了不在 `granted_permissions` 里的权限时，立即将插件置为 `pending_reapproval`、停止触发器与动作执行、从导航移除入口，并在插件页提示重新确认。
- 文件变了自动暂停（`bridge/plugins_digest.go`）：安装和重新确认时记下插件目录的摘要，之后脚本、命令、技能、页面或任何其他文件和记录不同，就进 `pending_reapproval`。每次执行动作、检查触发器、注入技能、打开页面之前都会核对，不依赖文件监听。
  - 原因：权限只是名字，更新可以不加权限就换掉整个脚本。本人同意的是那一份代码，换了就要再同意一次。
  - 从源更新时内容没变不用确认；改回确认过的内容会自动恢复；只切开关或改 Stand 范围不算确认。
  - 范围和导入时复制的文件一致，`.git`、`node_modules`、`__pycache__`、`.DS_Store` 不算。插件运行时产生的文件要写进 `CC_STAND_PLUGIN_DATA_DIR`，写在自己目录里会被当成改了代码，每次运行后都要重新确认。
  - 官方插件的实现编在程序里，不核对文件；清单被改成运行命令、请求外部地址、加载自己的页面或技能时才核对。
  - 代价：让 Stand 改本地插件，每改一次都要点一次确认。升级到这一版时，已装的非官方插件没有摘要，要确认一次。
  - 不防直接改 `state.db`：能写数据目录的本机程序不在这条规则的防范范围内。
- 谁能操作插件：插件会在本机运行程序，所以比其他管理接口更严，由 `bridge/checkpoint` 的两条策略判定。
  - `OwnerVerified`（安装、启停、改授权、卸载、批准、改索引源、待办和日历的写接口、不在轮次里执行动作）：每次都要带本机 owner 凭据，或来自同源的控制台页面。没有 Agent 在跑时也不放行匿名请求；只读和本地写动作同样要求，因为它们也会运行插件的程序；请求里填了 `cc_id` 不能代替身份。
  - `OwnerOrLocalCLI`（导入、从源更新）：放行条件同 `OwnerVerified`，不限制控制台是从哪台设备打开的，因为 cc-stand 常部署在另一台机器或云端。引入的代码还要本人确认才会运行，所以没有 Agent 在跑时，本机命令行 `plugin import` 不配凭据也能用。
  - 带轮次身份的 Agent 一律返回 403。全局 Stand 只能读取说明、写草稿文件或提交安装建议，不能替用户点同意。
  - 防不住刻意冒充控制台的本机进程，那需要操作系统级的隔离。
- 官方插件的卸载语义：官方预装插件（待办、日历）允许停用也允许卸载；卸载会移除 `<data_dir>/plugins/<id>/` 与授权，插件回到「插件库」列表中可随时重新安装；外部平台已创建的待办与日程不会被删除。`plugins` 表里保留一行 `installed=0`，用来区分「本人卸载了」和「从没装过」（见「存量待办动作归口」）。
- 导入时以清单里的 `id` 为准，不要求来源目录同名（GitHub 归档的顶层目录是 `owner-repo-sha`），落盘时放进 `plugins/<id>/`；清单没写 `id`、或 `id` 是官方保留的 `todos` / `calendar` 时拒绝导入。

### 运行时四层权限收紧检查

任何 Stand 轮次或页面调用插件能力前，`bridge` 按顺序执行四层检查（只收紧，不放宽）：

1. 插件必须满足 `installed && enabled && status == "active"`。
2. `granted_permissions` 必须包含该触发器或动作声明的 `requires_permission`。
3. 调用方属于某个 Stand 时，`stand_ids` 必须为 `NULL` 或包含该 `stand_id`（`skills/` 也仅注入给白名单内的 Stand）。
4. 属于 CC 触发或 Stand 调用动作时，必须通过该 CC 的 `boundary.allowed_actions` 检查；对外写的动作一律遵守 CC 的 `send_policy`（`approval` / `auto` / `always`）与 unknown 核对机制。

是不是对外写，取动作 `side_effect` 和所引用权限 `risk` 中较高的一档：漏填 `side_effect` 时跟随权限；写得比权限低，清单校验报错；写得比权限高，只警告（批准按较高的一档走，但授权时本人看到的是权限的风险）。

## 扩展点设计

### 1. 页面扩展、导航收口与主界面保护

- 导航固定制与插件快捷菜单（防 N 个插件撑爆顶栏）：声明了 `page` 且处于 `active` 的插件不再无条件全部平铺到顶栏。官方插件（待办、日历）安装后默认固定在主导航分隔线之后，第三方插件默认收进顶栏/侧栏的「插件快捷菜单」按钮中；用户可在菜单或插件页随时通过图钉切换任意页面插件是否固定到导航栏（偏好保存在本地，不改控制面 schema）。无 `page` 字段的插件不占导航位；停用、报错、待重审或卸载时通过 SSE `plugins_changed` 实时移出。
- 轻弹窗展开与整页切换：从插件快捷菜单或对话中点开未固定的第三方 HTML 插件时，默认以居中宽弹窗（`PluginOverlayHost`）在当前页面上方打开，按 `Esc` 关闭无缝回到当前对话上下文，右上角支持「固定导航 / 重载 / 整页打开 / 插件设置」；已固定插件或点击「整页打开」走完整路由 `/plugins/app/<id>`。
- 待安装与扩权多点提醒：为了兼顾「Agent 禁止自授权」的安全边界与开箱体验，凡本地就绪待安装或 `pending_reapproval` 待重审的插件，在三处同步提示并支持原地弹窗确认——全局 Stand 浮标对话窗底部操作条（收起态浮标亮角标）、顶栏/侧栏插件快捷菜单（数字角标）以及首页「动态 → 待你处理」卡片区；非官方插件在详情与授权弹窗中均展示琥珀色未审核风险提示框。
- `/plugins` 管理页分栏：页面拆为「发现」与「已安装」两个主视图（有待确认项时自动切入「已安装」并置顶），紧接顶栏提供智能识别的单行输入条（输入 `github:owner/repo` / 本机路径直接「导入校验」或「让 Stand 审计」，输入自然语言「交给 Stand」编写）；「已安装」采用紧凑行列表（点击整行弹居中详情窗含 Stand 白名单、「从源更新」与骨架屏直出的 `RECIPE.md`），「发现」在统一视图下按插件 `category` 分组展示紧凑卡片，并支持来源筛选、关键词搜索与 Star/更新排序。
- 后台目录热感知：`Server` 在生命周期内周期汇总 `<data_dir>/plugins/<id>/` 下各文件的元数据，检测到新增、修改或删除时主动广播 SSE `plugins_changed`，让导航栏与待安装/待重新确认提醒无需手动刷新即可同步。
- 内置页面载体（`kind: builtin`）：待办（`/plugins/todos`）与日历（`/plugins/calendar`）由主控制台提供原生页面以保证交互质量（同时兼容 `/todos`、`/calendar` 重定向）；后端业务接口在每次请求入口先校验对应插件处于 `active`，未启用时返回 403。
- 第三方自定义页面沙箱（`kind: html`）：第三方带界面插件强制挂载在 `/plugins/app/<id>`（清单无法劫持 `/settings`、`/stands` 等核心路由），运行于不带 `allow-same-origin` 的 `<iframe sandbox="allow-scripts">` 中；静态资源经 `GET /api/plugin-pages/<id>[/<path>]` 下发严格 `Content-Security-Policy`（`sandbox allow-scripts; connect-src 'none'; frame-ancestors 'self'; object-src 'none'; base-uri 'none'`；其中 `sandbox` 指令保证在标签页里直接打开页面地址时，脚本也拿不到控制台的同源身份）、`X-Content-Type-Options: nosniff`、`X-Frame-Options: SAMEORIGIN` 与路径逃逸拦截；页面只能通过 `postMessage`（`cc-stand:plugin-ready` / `cc-stand:host-init` 透传主题色 / `cc-stand:plugin-call` / `cc-stand:plugin-result`）经宿主校验来源与清单声明动作后代调 `/api/plugins/{id}/actions/{action}`。对外写入的动作由宿主弹窗、本人确认后才执行，因为页面加载时就能发消息，不能只凭页面请求；等确认期间再来的请求直接拒绝。
- 禁止修改主页面 DOM：功能型插件不允许修改主控制台的既有页面结构、审批弹窗或权限确认界面，避免伪造授权交互或随前端升级崩溃。
- 后续评估项：页面整体风格定制（类似 Herdr 的主题）单独留作纯声明式主题包扩展，仅允许覆盖配色、字体、圆角等 CSS 变量 Token，不运行脚本、不改 DOM 结构，放到后续阶段评估。

### 2. 触发器扩展与 CC 对接

插件触发器统一复用 CC 模型（[bridge/cc.go](../bridge/cc.go)），不另建第二套触发与外发流程：

- `CCSource.Kind` 新增常量 `CCSourcePlugin = "plugin"`，`CCSource.Ref` 格式为 `<plugin_id>:<trigger_id>`（例如 `calendar:before_event`、`todos:due_soon`）。
- 插件来源的 CC 不允许设 `takeover = true`（接管 CC 只属于对话）。
- `CCWhen` 扩展 `plugin_params map[string]any`，按 `plugin.yaml` 里对应触发器的 `when_schema` 做类型和边界校验（如 `lead_minutes` 限制在 5～1440 分钟）。
- 触发后的轮次归这条 CC：由它选的 Stand 在它的工作子目录里处理，受它的允许动作和发送策略约束，不和本人与这个 Stand 的对话排队。触发带来的正文以 `plugin_event` 角色给 Agent，只当资料，不形成授权（见 [事件收件箱](event-pipeline-design.md)「Stand 对话的范围」）。
- 动态触发对账（针对日历改时间等场景）：插件触发器不简单等价于固定 cron。由插件对应的触发源周期对账平台实时状态，按去重键 `(cc_id, external_entity_id, occurrence_time)` 计算是否命中触发窗口；当日程改期时，`occurrence_time` 变化，旧未触发计划自动失效、新时间窗口重新生效。
- 触发器检查的调度（`bridge/plugins_trigger_runner.go`）：由 Engine 每分钟心跳一次，独立于收消息的循环。
  - 每个检查在自己的协程里执行，各有时限（40 秒），同时最多 4 个；上一次没结束，这一次就跳过。一个检查卡住或出错，不影响心跳、其他插件和收消息。
  - 官方日历、待办按插件合成一次检查，共用一次平台查询；脚本触发器每条 CC 各跑一次。
  - 每次心跳现查生效中的 Watch，CC 暂停、插件停用或撤销授权后不再检查，不需要单独撤销登记。
  - 先写事件收件箱，收下之后才在 `plugin_trigger_runs` 记「已触发」。两步之间退出时，下次检查会再提交一次，由收件箱的去重键挡住；收件箱没收下的，下次检查重试。
  - 避免一次开出一堆轮次：`todos:overdue` 只管 CC 建立之后才逾期、且逾期不超过 24 小时的待办；脚本没返回 `occurrence_time` 时，同一对象只触发一次。单次触发数量的通用上限由 #93 设计。
  - 按插件声明检查间隔、连续失败降频，以及常驻事件源的契约，由 [#93](https://github.com/alibaba/cc-stand/issues/93) 设计。

```mermaid
sequenceDiagram
    participant Platform as 平台日历（DWS / 飞书）
    participant Source as 日历插件触发源
    participant Bridge as bridge / CC Engine
    participant Stand as 目标 Stand
    participant User as 用户（动态 / 审批）

    Source->>Platform: 周期拉取窗口内日程（platform.Calendar）
    Platform-->>Source: 返回日程列表（含修改后的最新开始时间）
    Source->>Source: 对比 lead_minutes 与已触发去重键
    Note over Source: 日程改期后 occurrence_time 变更，按新时间窗口重算
    Source->>Bridge: 发出插件触发事件（source=plugin:calendar:before_event）
    Bridge->>Bridge: 四层权限检查 + 匹配 active CC
    Bridge->>Stand: 派发一轮处理（携带日程上下文、prompt 与 CC 边界）
    Stand-->>Bridge: 产出准备材料 / 草稿动作
    Bridge->>User: 写入动态；若含 external_write 按 send_policy 进审批
```

### 3. 动作与产物扩展

- CC 边界兼容：`CCBoundary.AllowedActions` 保留既有内置动作名（如 `reply`、`react`、`todo_create` 等）兼容存量数据；新增插件动作统一使用 `plugin:<plugin_id>:<action_id>` 格式（如 `plugin:calendar:event_create`），由 `PluginManager` 动态并入合法动作集合。
- 存量待办动作归口：CC 轮次里的 `todo_create`、`todo_update`、`todo_done` 早于插件存在，在 `bridge/cc_engine.go` 的 `ccActionAllowed` 中按下面的规则归口到 `todos` 插件：
  - 从没装过 `todos`（`plugins` 表没有这一行）：沿用原有行为放行，仍受 CC 边界和发送策略约束。升级不改变存量用户的能力，也不替用户安装或授权。
  - 装过之后：按 `todo.write` 权限与 `stand_ids` 判断；停用、卸载、待重审或移出白名单后立即拒绝。读不到状态时拒绝。
  - 被拒绝时整份行动计划返回 `plan_rejected`，指出是哪个动作、什么原因，由 Agent 去掉后重新提交。后端不替它删掉待办再照发，否则可能发出「已加待办」而实际没建。
  - 代价：没装插件的用户，这几个动作不受插件授权约束。等统一权限模型（[#74](https://github.com/alibaba/cc-stand/issues/74)）落地后收掉这条兼容规则。
- 执行载体与 Stand 调用入口：
  - Stand 侧通过统一受控接口 `POST /api/plugins/{id}/actions/{action}` 与 CLI `cc-stand plugin act <plugin>:<action> --params '<json>'` 调用插件动作（提示词里给的是程序完整路径，要靠文件传身份的 Agent 还带 `--context-file`；轮次身份由凭证带入，不用填 `--stand` 和 `--cc`）；后端先按 CC `boundary.allowed_actions`（复用 `checkpoint.ActionAllowed`）核验动作边界，再过 `AuthorizeAction`（插件激活 ∩ 权限已授 ∩ `stand_ids` 白名单），并按 `side_effect` 执行发送策略检查：
    - `read` 与 `local_write` 动作在权限通过后可直接执行；
    - 凡 `external_write` 动作在绑定 CC 且发送策略为 `auto`/`always` 时直接执行；为默认 `approval` 时写入 SQLite `plugin_action_approvals` 表（`status=pending`），广播 `plugin_approvals_changed` 进入「动态 → 待你处理」卡片，展示操作参数摘要并由本人点击「批准执行」或「拒绝」（批准前重新校验权限与边界，原子 `pending → executing` 防双击重入；结果不明时转为 `unknown` 留在「待你处理」，由本人核对外部平台后点击「已核对生效」或「确认未生效」手动归档，避免盲目重放）；不属于任何 CC 的轮次一律拒绝。
    - 没带轮次凭证的请求按 `OwnerVerified` 判定（`checkpoint.OpPluginActionRun`），不论动作是只读还是写入、填没填 `cc_id`。
    - 请求带轮次凭证时，`cc_id`、`stand_id`、`item_id` 必须与当前轮次一致，没填的按当前轮次补上；凭证对不上正在跑的轮次时返回 403。Agent 不能借用另一条自动发送的 CC 绕过批准。
    - 批准后的执行不跟着请求走：刷新或关闭页面不会取消动作（总时限 1 分钟）。请求已经发出、但证明不了有没有生效的，一律记 `unknown`：超时、连接中断、HTTP 5xx、脚本被信号结束，以及平台没有明确拒绝的错误。脚本自己以非零码退出、HTTP 4xx、请求没发出去，记 `failed`。执行期间服务退出的，下次启动转为 `unknown`。
  - `Engine.SetPluginManager` 装配后，Stand 提示词上下文会自动按当前 Stand 与 CC 边界注入允许调用的插件动作说明及 `skills/` 文档（只读且防目录逃逸）。
  - 当前已支持 `runtime.kind: builtin`（在 `bridge` 内路由到已注册的 `platform.Tasks` 与 `platform.Calendar` 能力）、`runtime.kind: cli`（独立子进程执行 `actions[].command`，自动创建并注入 `CC_STAND_PLUGIN_DATA_DIR`、最小白名单环境变量不透传宿主凭据、JSON stdin/stdout、单次超时上限 30s、输出 64 KiB 上限；超时结束整个进程组，脚本退出后留下的子进程一并结束，不允许常驻）和 `runtime.kind: http`（通过 `actions[].endpoint` / `runtime.endpoint` 发起受限 HTTP JSON 请求，自定义 `DialContext` 与静态校验双重拒绝回环、链路本地与云元数据地址（含 `100.100.100.200`）防自我 SSRF；内网网段有意放行，因为公司内的插件多半要访问内网服务，代价是插件能请求内网，所以授权弹窗会列出请求地址；禁止自动跟随重定向、超时上限 30s、响应 64 KiB 上限）。
  - 触发器统一通过 `ResolveActivePluginWatches` 解析当前生效的 `PluginWatch` 列表（可通过 `GET /api/plugins/watches` 自省），同时支持内置动态对账与自定义脚本探测型触发器（`triggers[].command`）：命中项按 `plugin_trigger_runs` 去重后通过 `submitPluginTrigger` 写入 `bridge/eventinbox`（`plugin/proactive`），重放时再次校验 CC 未暂停且插件仍激活；Stand 管理页的「CC 给它的事」同步展示这些插件 CC 规则。
  - 后续按同一动作与权限协议继续平滑扩展 `mcp`（`bridge` 作为客户端托管 MCP Server，按 `stand_ids` 过滤暴露工具、写工具过审批、外部凭据走 OS Keychain）。
- 产物登记：`artifacts` 声明插件产出类型（如 `todo`、`calendar_event`）。目前只登记和随清单返回，动态流归类和知识库出处还没有接上。

## 插件发现与 Gallery 机制

![基于 GitHub Topics 的去中心化插件发现与 Star Credit 机制](images/plugin-gallery-discovery.svg)

参照 `herdr.dev/gallery/` 的轻量化去中心化思路，不自建重型插件商店后端和账号体系：

- 发布约定
  - 社区作者在公开 GitHub 仓库中按目录放置插件（单个仓库可包含多个插件子目录），至少提供 `plugin.yaml` 与 `RECIPE.md`（可选 `preview.png`）。
  - 为仓库添加约定 GitHub Topic **`cc-stand-plugin`**（未来若支持纯声明式主题包，另用 `cc-stand-theme`）。
- 定时扫描、Pages 托管与客户端缓存
  - `.github/workflows/pages.yml`（随站点构建及每 6 小时定时执行）与 `.github/workflows/plugin-gallery.yml` 调用 `scripts/build-plugin-gallery.mjs` 扫描 `topic:cc-stand-plugin` 公开仓库，输出静态索引到 GitHub Pages `plugin-gallery/index.json`（若单次扫描限流则回退为空索引，不阻塞主站发布）。
  - 扫描脚本对每个候选目录解析完整元数据（`category`、`tags`、`permissions`、`triggers`、`actions`、`artifacts`、`page`），过滤非法 `plugin.yaml` 与冒用官方保留 ID（`todos`/`calendar`）的仓库，重复 ID 按高 Star 去重，并采集原仓库的 `stargazers_count`、`pushed_at`、`owner` 头像、`repo_url`、`RECIPE.md`（或 `README.md` 回退）与可选 `preview_url`。
  - 服务端 `PluginManager` 默认从 `https://alibaba.github.io/cc-stand/plugin-gallery/index.json` 拉取索引（可通过环境变量 `CC_STAND_PLUGIN_GALLERY_URL` 或 `/api/plugins/source` 覆盖，设为 `off`/`none` 关闭；单测下默认关闭以避免外部网络依赖）。成功拉取后缓存 10 分钟并落盘到 `<data_dir>/plugins/.gallery-index.json`；读取时立即返回手上的缓存，过期由后台刷新，不占用插件列表和动作鉴权共用的锁，刷新到新内容后广播 `plugins_changed`；拉取失败时短退避 2 分钟。
- 社区发现与贡献者 Credit
  - 本地控制台 `/plugins`「发现」页在统一视图下按插件 `category` 分区展示紧凑卡片，提供来源筛选（全部 / cc-stand 官方 / 社区 / 本机 / 未安装）、关键词搜索及 **按 Star 排序** / **按最近更新** 排序。
  - **Star 即 Credit**：卡片与详情弹窗展示贡献者头像、名称与原仓库 Star 数；点击 Star 或「源码」链接直达原 GitHub 仓库，不维护封闭点赞库。
- 详情弹窗、零 Token 导入、从源更新与 3 步免注册发布
  - 点击卡片或已安装行项弹出居中详情窗（顶底栏固定、中间正文滚动）：展示 4 格元数据条、外链（`源码` / `RECIPE` / `★ Star`）、三档权限清单、Stand 白名单、骨架屏直出 Markdown 渲染的 `RECIPE.md`/`README.md`；已安装的非官方插件支持「从源更新」（原子替换代码目录，保留 `plugin-data/<id>/` 与既有授权；内容有变化时进入 `pending_reapproval` 并直接弹出重新确认）。
  - 「发现」页底部提供「发布你的插件（3 步，免注册）」折叠引导：使用 `cc-stand plugin init <id>` 或全局 Stand 生成清单与 `RECIPE.md` 并跑通 `cc-stand plugin check --publish` → 推送公开 GitHub 仓库并添加 `cc-stand-plugin` Topic → 等待定时索引自动收录到「发现」列表（推送后他人也可立即通过 `github:<owner>/<repo>` 导入）。

## 后端接口契约与原型对齐

对齐北极星原型（`roadmap-web/src/demo/roadmap/session-triggers/PluginsPage.tsx`）并补齐授权与校验字段，正式实现 `#34` 时同步更新原型 mock 契约与 `specs/backend-api-contract.md`：

- `GET /api/plugins`：返回已安装插件与目录列表，每项包含 `id`、`name`、`version`、`summary`、`author`、`author_avatar`、`source`、`homepage`、`repo_url`、`recipe_url`、`preview_url`、`install_prompt`、`official`、`stars`、`updated_at`、`installed`、`enabled`、`status`（`available | active | disabled | pending_reapproval | error`）、`error`、`permissions`、`granted_permissions`、`triggers`、`actions`、`artifacts`、`page`、`stand_ids`、`manifest_path`。
- `GET /api/plugins/{id}/recipe`：读取插件的 `RECIPE.md` / `README.md` 正文（支持本地目录、官方内置与远程社区 GitHub 代理缓存），供详情弹窗骨架屏加载后直出 Markdown。
- `POST /api/plugins/import`（仅本人，`checkpoint.OpPluginImport`）：从 `github:owner/repo[/subdir]`、GitHub URL 或本机文件夹静态校验并导入到 `<data_dir>/plugins/<id>/`（不执行脚本、不自动授权），随后弹出权限确认窗由本人确认安装。
- `POST /api/plugins/{id}/update`（仅本人，`checkpoint.OpPluginImport`）：按已记录来源或传入的 `source` 重新拉取并原子替换已安装插件代码目录（强校验 ID 一致，保留 `plugin-data/<id>/` 与原授权；内容有变化时进入 `pending_reapproval`）。
- `GET / PUT /api/plugins/source`（写操作仅本人，`checkpoint.OpPluginSourceWrite`）：查看或修改社区插件索引源 URL（支持自定义内网索引、`off` 关闭或留空恢复默认 GitHub Pages 索引）。
- `POST /api/plugins/{id}/actions/{action}`：Stand 受控执行插件动作入口（对应 CLI `cc-stand plugin act`），后端强制校验插件激活 ∩ 权限已授 ∩ `stand_ids` ∩ CC `boundary.allowed_actions` ∩ `external_write` 的 `send_policy` 门禁，支持 `builtin`、`cli` 子进程与防 SSRF 的 `http` 动作执行；绑定 `send_policy=approval` CC 的对外写动作会写入 `plugin_action_approvals` 并返回 `status: "pending_approval"`。
- `GET /api/plugins/approvals`：列出插件对外写入审批单（支持 `?status=pending|all`），供「待你处理」卡片展示。
- `POST /api/plugins/approvals/{id}/approve`、`POST /api/plugins/approvals/{id}/reject`、`POST /api/plugins/approvals/{id}/resolve`（仅本人，`checkpoint.OpPluginActionApprove`）：批准执行、拒绝或对结果不明（`unknown`）的审批单人工确认核对结果（`outcome: "executed" | "failed"`），广播 `plugin_approvals_changed`。
- `GET /api/plugins/watches`：只读返回当前生效的插件 Watch 登记列表。
- `GET /api/plugin-pages/{id}[/{path}]`：为已激活的 `page.kind: html` 第三方插件下发沙箱页面静态资源（带严格 CSP 与路径逃逸拦截）。不带路径时重定向到 `page.entry` 自己的地址，页面可以用相对路径引用插件目录里的 JS/CSS。沙箱页面是不透明来源，加载自己的文件也算跨源，所以这些静态文件的 CORP 是 `cross-origin`；页面仍然不能直接访问控制台接口（`connect-src 'none'`）。
- `POST /api/plugins/{id}/install`（仅本人）：传入 `{ "granted_permissions": [...] }`，校验权限快照覆盖当前 `plugin.yaml` 声明的权限后落盘清单与官方 `RECIPE.md` 并激活，广播 `plugins_changed`。
- `PUT /api/plugins/{id}`（仅本人）：修改 `enabled`、`stand_ids`（或重置为全部允许）、`granted_permissions`（重审确认），广播 `plugins_changed`。
- `DELETE /api/plugins/{id}`（仅本人）：卸载插件，移除 `<data_dir>/plugins/<id>/` 与授权（官方插件保留一行 `installed=0`；保留 `plugin-data/<id>/` 除非显式传 `purge_data=true`），广播 `plugins_changed`。
- `POST /api/plugins/check`：对指定目录或清单内容做无副作用静态校验，供控制台与全局 Stand 复用。

## 首批插件落地约束（待办 #44 与日历 #45）

- 待办插件（`id: todos`，对应 `#44`）
  - 运行时：`builtin`，绑定 `platform.Tasks`（钉钉 DWS 复用既有待办能力，后续飞书按同一接口补实现）。
  - 权限：`todo.read`（只读）、`todo.write`（外发写）。
  - 页面：`/plugins/todos`（兼容 `/todos` 重定向），列表直接从平台实时读取，不把用户自己在钉钉建的待办复制到本地数据库；Stand 代建待办记录平台侧 ID 复用既有待办去重。
  - 触发器：`due_soon`（待办快到期时，提前 `lead_minutes` 分钟）、`overdue`（待办已逾期仍未完成时，宽限 `grace_minutes` 分钟）。
  - 动作：`todo_list`（只读）、`todo_create`、`todo_update`、`todo_done`（`visibility: [model, app]`）。
- 日历插件（`id: calendar`，对应 `#45`）
  - 平台契约扩展：在 `platform/capabilities.go` 新增窄接口 `platform.Calendar`（`ListCalendarEvents`、`CreateCalendarEvent`、`UpdateCalendarEvent`、`DeleteCalendarEvent`），先由 `platform/dingtalkdws` 实现，后续其他平台按能力可选实现。
  - 权限：`calendar.read`（只读）、`calendar.write`（外发写）。
  - 页面：`/plugins/calendar`（兼容 `/calendar` 重定向），实时拉取平台日程。
  - 触发器：`before_event`（日程开始前 `lead_minutes` 分钟触发，日程改期时触发时间随之重算）、`after_event`（日程结束后 `delay_minutes` 分钟触发，适合整理会议纪要沉淀知识库，日程改期时随之重算）。
  - 动作：`event_list`（只读）、`event_create`、`event_update`、`event_delete`（`visibility: [model, app]`）。

## 失败模式与降级

| 场景 | 行为与不变量 |
| --- | --- |
| 停用插件 | 立即移出导航入口、停止触发器检查，还没开出轮次的触发丢弃；已经开始的轮次照常做完，但再调用这个插件的动作会被拒绝。引用它的 CC 保留，状态显示「未生效」和原因（`GET /api/cc` 的 `blocked_reason`），不改用户配置；重新启用后恢复。待重新确认、清单有误、不给这个 Stand 用时同样处理。 |
| 卸载插件 | 删除 `<data_dir>/plugins/<id>/` 与控制面授权行；若存在 `<data_dir>/plugin-data/<id>/` 默认保留；关联 CC 保留并显示「未生效：插件已卸载」；钉钉/飞书已创建的待办与日程不受影响。 |
| 手改 `plugin.yaml` 格式或字段错误 | 仅该插件进入 `status: error`（fail-closed），插件页展示脱敏校验错误，不影响 daemon 与其他插件。 |
| 升级或编辑清单新增未授权限，或插件文件和上次确认时不同 | 自动转为 `status: pending_reapproval` 并暂停运行，移出导航入口，等本人重新确认后恢复；目录读不出来也按变了处理。 |
| Agent 尝试直接调用安装/授权/卸载接口，或匿名、其他网页的请求调用插件写接口 | 后端直接返回 403，不改状态、不落盘、不运行插件。 |
| 当前消息平台未实现 `Tasks` 或 `Calendar` | 插件页面报平台不支持，不伪造成功结果；CC 上不提示，触发检查失败只写日志。 |
| 待办或日历平台写入超时/结果不明 | 经批准执行的插件动作，审批单转为 `unknown` 等本人核对；CC 轮次里的 `todo_*` 仍走 Action Plan 的 `unknown`。都不盲目重放，避免重复创建。发送策略为自动时见「已知缺口」。 |
| 官网 Gallery 静态索引不可达 | 控制台降级为仅展示本地已安装插件与内置官方插件（待办、日历），不影响任何本地功能。 |

## 已知缺口

下面这些还没做到，或只做了一半，不要按已支持对外描述。

| 缺口 | 现在的表现 |
| --- | --- |
| 命令行插件没有沙箱 | 以本人身份运行，能读写本机任何文件、访问任何网络。权限分级是作者自己填的，cc-stand 不核实。确认安装就等于信任这份代码，授权弹窗会列出要运行的命令 |
| 批准结果不告诉 Agent | 本人批准或拒绝后，结果只在「动态」里，提出动作的那一轮不会继续 |
| 审批有两套 | 插件动作用 `plugin_action_approvals`，回复和待办用 Action Plan，状态和入口各自独立 |
| 自动执行的对外写入不留记录 | 发送策略为 `auto` / `always` 时，结果只返回给 Agent；超时等结果不明的情况没有审批单可核对 |
| 第三方触发器的参数没有界面 | 插件页只认 `lead_minutes`、`delay_minutes`、`grace_minutes`、`title_keywords`，`when_schema` 里的其他字段只能通过接口填 |
| 触发器检查失败看不到 | 脚本报错、平台查询失败只写日志，插件页和 CC 列表不提示；由 [#93](https://github.com/alibaba/cc-stand/issues/93) 设计 |
| 技能文档的影响范围 | 默认注入给所有 Stand，授权弹窗没有列出插件带了哪些技能 |
| HTTP 插件没地方配密钥 | 请求只带插件和动作的标识，需要鉴权的接口调不了；凭据保管见「后续按需扩展」 |
| 官方插件写死在核心代码里 | 待办、日历的清单、动作和触发判断都在 `bridge/`，新增一个官方插件要改核心；由 [#94](https://github.com/alibaba/cc-stand/issues/94) 收拢 |
| 插件 ID 没有命名空间 | 两个作者用了同一个 ID 时，社区索引只收 Star 多的那个，本机也只能装一个 |

## 外部参考与取舍

- Herdr App 与 Gallery（`herdrdev/herdr-app`、`herdr.dev/gallery/`）：吸收其白盒目录、面向 Agent 自动维护的规范指南、`RECIPE.md`、`check` 静态校验，以及基于 GitHub Topic 的零后端 Gallery 发现与 Star 排序机制；不照搬其「mod 是完全受信脚本且无权限确认」的假设，因为 cc-stand 挂载个人真实工作 IM 账号。
- DeepSeek Harness（`deepseek-ai/deepseek-harness`）：吸收其双层清单分离（声明与本地启停分离）、能力 Seam 三角色解耦、可逆副作用回收，以及「非会话数据独立持久化且对模型不可见」原则；不照搬其进程内加载 Node/Cordis 模块的做法，cc-stand 保持 Go 单二进制重内核与进程外隔离。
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
