# 钉钉内置插件解耦设计（#94）

**状态**：设计阶段（对应 [Issue #94](https://github.com/alibaba/cc-stand/issues/94)）。本 PR 落盘经评审修订后的设计文档，并在 `scripts/check-cc-stand-boundary.sh` 中启用三层 DWS 耦合棘轮守卫；`bridge/` 业务代码按本文第 5 节拆为 7 个独立小 PR 渐进迁移。

相关设计：

- [Agent 与平台插件边界](platform-plugin-design.md)：编译期插件注册、窄能力接口与状态归属总原则。
- [事件收件箱、派发器与处理键](event-pipeline-design.md)：`EventInbox` / `Dispatcher` / 处理键，事件源不直接开轮次。
- [统一调度框架与事件源契约（#93）](plugin-heartbeat-design.md)：`bridge/heartbeat` 调度内核与 `Wake` 机制。
- [PollOnce Cursor 设计](poll-cursor-design.md)：四类游标、profile 隔离、事件提示降级与 `pollCycleMu -> pollMu` 锁序。
- [D1 profile 绑定修复引擎](profile-repair-engine-design.md)、[统一订阅问题修复](unified-subscription-repair-design.md)、[存量空白单聊订阅固化](stock-blank-subscription-migration-design.md)、[新建单聊订阅显式组织门禁](require-org-on-subscribe-design.md)：当前钉钉账号与授权治理逻辑的业务不变量。

---

## 1. 背景、目标与范围边界

`#79` 统一了外部触发到轮次的事件收件箱入口，`#93` 落地了共用调度内核，但 `bridge/` 内仍残留大量直接依赖 `platform/dingtalkdws` 的实现：

- 接入第二个消息平台（例如飞书、Slack 或合成测试平台）时，仍绕不开 `bridge/engine.go` 与 `bridge/server.go` 里写死的 DWS 分支；
- 钉钉的未读发现、`@我` 补偿、历史分片、Stream 事件监听、账号修复、跨组织授权以及 `dws` CLI 安装升级全部堆在 `bridge/`，与核心对话/轮次/审批编排混在一起。

### 目标

1. 把 `bridge/` 中所有钉钉专用逻辑收口到 `platform/dingtalkdws/`，通过 `platform/` 中的窄可选接口向 `bridge` 提供能力。
2. 钉钉继续作为**编译期内置插件**随 `cc-stand` 二进制发布（不改成动态 `.so` 或独立下载安装包）。
3. 拆开 `PollOnce`：采集/发现/错误分类/事件监听迁到平台能力与 `#93` 调度内核驱动，补 CC、默认订阅、群命令、送达核对、退避状态与事件入箱留在核心。
4. 用一个假平台在**零修改 `bridge/` 非测试代码**的前提下跑通「收消息 -> 入箱 -> 开轮次 -> 草稿/审批 -> 回复投递」端到端链路（测试文件本身仍落在 `bridge/` 包内）。
5. 对现有用户保持**零迁移成本**：既有 `config.yaml`、`sub_<hash>` 订阅 ID、默认 DWS 的四类游标、SQLite 归档消息、未决隔离行和 `/api/dws/*` HTTP 契约升级后照常工作，同时确保其他命名平台实例严格隔离。

### 与 Issue #94 建议分栏的实质偏离与理由

Issue `#94` 原文建议把「写收件箱」与「限流退避」都划到钉钉一侧。结合当前代码边界与事务模型，本设计对这两处做显式调整（供维护者评审确认）：

| 原文建议（`#94`） | 本设计调整 | 理由 |
|---|---|---|
| 钉钉一侧负责拉取并写入收件箱 | 平台只返回消息页与发现线索；`Store` 写库与 `eventinbox.PutTx` 留在核心 | 维持「单写者 `Store`」与 `platform/*` 不得依赖 `bridge/` 的包边界，并让「消息归档 + Seen + `poll_cursor` + `eventinbox.PutTx`」保持在同一 SQLite 短事务内原子提交。 |
| 限流退避划到钉钉一侧 | 平台负责把协议错误映射为标准哨兵错误（`ErrRateLimited`、`ErrCrossOrgDenied`、`ErrPaginationLimit`）；退避冷却计时与持久化隔离行留在核心 | 避免平台与 `heartbeat` / 核心各维护一套退避状态导致冲突或重复冷却，让所有平台共享同一套可观测冷却策略，且不让平台包持有持久化状态。 |

### 与相关议题的边界

| 议题 | 边界与衔接 |
|---|---|
| `#93` 统一调度框架 | IM 周期拉取以单一调度条目 `owner = "im", key = "all"` 注册到 `Engine.heartbeat`（`MaxBackoff: 0`，见 §3.3），实时事件线索经有界 Hint Buffer 后调用 `Wake("im", "all")`，不改 `bridge/heartbeat` 内核。 |
| `#33` 平台账号与多平台对话汇聚 | 本文**不**引入全局账号实体表或跨平台对话汇聚模型。本文所有账号标识均作为平台内不透明句柄（`account` / `profile` 字符串）透传，确保 `#33` 后续引入独立账号实体时可以直接映射到同一句柄。 |
| `#142` 双模连接器协议（`platform/pluginrpc`） | 4.0 `#94` 先在编译期 Go 包 `platform/*` 内收口窄接口，不阻塞于跨进程 JSON-RPC 协议；进程内接口与未来 RPC 之间的映射关系见 §4.5。 |
| `#34 / #35 / #44 / #45` 插件体系 | 待办、日历等官方内置插件在 `bridge/plugins_api.go` 与 `bridge/action_plan_todo.go` 中不再写死查找 `"dingtalkdws"`，改为通过 `resolveCapability` 解析目标平台实例，严禁跨平台回退。 |

---

## 2. 现状盘点（基线 `origin/main` `e838800`）

基于 `origin/main` `e838800`（相对 `3d415db` 在 `bridge/` 与 `platform/` 无代码差异），对 `bridge/` 非测试 `.go` 文件（排除 `*_test.go` 与 `bridge/testdata/**`）做三层扫描，结果如下：

1. **15 个文件**直接 `import "github.com/alibaba/cc-stand/platform/dingtalkdws"`（子包 `bridge/checkpoint`、`bridge/dispatch`、`bridge/eventinbox`、`bridge/heartbeat`、`bridge/tree` 均为 0）；
2. **23 个文件、共 110 行**在非注释代码中出现 `"dingtalkdws"` 字符串字面量；
3. **11 个文件、共 28 行**在非注释代码中调用 `dwsAdapterFor(` 或 `newDWSAdapter(`（间接耦合 `*dingtalkdws.Adapter`，其中 `bridge/platform_prompt.go` 既无 import 也无字面量，`bridge/platform_identity.go` 在保留 C 类历史兼容的同时也直接调用了 `dwsAdapterFor`）。

### 2.1 直接 import `platform/dingtalkdws` 的 15 个文件清单

| 文件 | 当前依赖的 DWS 符号 / 职责 | 目标归属 | 迁出 PR |
|---|---|---|---|
| `bridge/message_events.go` | `*dingtalkdws.Adapter`、`MessageEvent`、`MessageEventProfile`、`ListenMessageEvents` | 迁入平台 `EventStream` 能力；通用 Hint Buffer 与 `Wake("im", "all")` 留核心 | PR 4 |
| `bridge/engine.go` | `dwsAdapterFor`、`*dingtalkdws.Adapter`、未读/`@我`/`list-all` 分片、`ErrPaginationLimit`、`FormatOutboundContent`、profile 发现/身份/限流 | 采集/发现/格式化/错误分类迁入平台能力；补 CC/默认订阅/送达核对/入箱/退避留核心 | PR 3（轮询）/ PR 5（账号与格式化）/ PR 7（删 `dwsAdapterFor`） |
| `bridge/platform_plugins.go` | `bindPlatformIdentity` 与 `pollPlatformSubscriptions` 对 `*dingtalkdws.Adapter` 的类型断言 | 改为断言 `platform` 可选能力接口（`IdentityCacheConsumer` / 发现接口） | PR 3 / PR 5 |
| `bridge/profile_repair.go` | `*dingtalkdws.Adapter`、`ActiveProfileSelectors`、`ActiveProfiles`、`ProbeDirectChatEvidence`、`dingtalkdws.New` | 通过 `AccountCatalog` + `AccountResolver` + `AccountEvidenceProber` 调用；修复编排与配置窄增量留核心 | PR 5 |
| `bridge/stock_migration.go` | `*dingtalkdws.Adapter`、`ActiveProfiles`、`dingtalkdws.New` | 通过 `AccountCatalog` 查组织名与主组织；归档证据统计与落盘留核心 | PR 5 |
| `bridge/subscription_merge.go` | `*dingtalkdws.Adapter`、`ActiveProfileSelectors`、`dingtalkdws.New` | 通过 `AccountCatalog` 取活跃账号清单；状态合并与清理前置闸留核心 | PR 5 |
| `bridge/require_org_on_subscribe.go` | `dingtalkdws.New`、`ActiveProfileSelectors`、`ActiveProfiles` | `primaryProfileSelector` 复用 `platform.SourceResolver` / `AccountCatalog`；`/api/dws/active-profiles` 委托 `AccountCatalog` | PR 5 |
| `bridge/dws_authorization.go` | `newDWSAdapter`、`ManagedProfile`、`AuthorizationItem`、`GrantRecommendedAuthorization`、`DeleteProfile`、`GrantCrossOrgDataAuth`、`NormalizeCrossOrgTTL`、版本/认证检查 | 账号/授权调用迁入 `AccountCatalog` + `AccountManager` + `AuthorizationManager`；版本/认证前置检查在 PR 5 保留并在 PR 7 改调 `RuntimeDiagnostics`（棘轮白名单保持至 PR 7 移除） | PR 5（主体）/ PR 7（清零移出白名单） |
| `bridge/unified_repair.go` | `ManagedProfile`、`CrossOrgGrantTypeTimed`、`newDWSAdapter(...).GrantCrossOrgDataAuth` | 改用 `platform.ManagedAccount` 与 `AuthorizationManager` | PR 5 |
| `bridge/types.go` | `DWSAuthorizationProfile.Items []dingtalkdws.AuthorizationItem` | 保持 HTTP 响应字段模型不变（见 §4.2）；平台接口返回通用结构后由 `bridge` 显式映射 | PR 5 |
| `bridge/dws_availability.go` | `*dingtalkdws.InvalidDirectOpenIDError`、`*dingtalkdws.AuthorizationError` 及 DWS 错误文案分类 | 错误分类迁入 `platform/dingtalkdws`（实现 `RuntimeDiagnostics.ClassifyAvailabilityError`） | PR 7 |
| `bridge/dws_bundled.go` | `BundledDWSInstall`、`EnsureBundled`、`WindowsInstallResult`、`InstallBundledWindowsDWS` | 迁入 `RuntimeInstaller`（内嵌二进制由平台包或启动装配注入 payload） | PR 7 |
| `bridge/dws_install.go` | `InstallCommandForOS` 及 Windows 后台安装器回调 | 通过 `RuntimeInstaller` 执行安装与命令查询 | PR 7 |
| `bridge/dws_status.go` | `ResolveBinPath`、`InstallCommandForOS`、`LoginCommand`、`MinimumVersion`、`ExecutableExists`、`AuthStatus`、`Version*`、`RefreshCache`、`OfficialInstaller`、`Upgrade`、`dingtalkdws.New` | 迁入 `RuntimeDiagnostics` / `RuntimeLogin` / `RuntimeInstaller` | PR 7 |
| `bridge/server.go` | `WindowsInstallResult`、`dingtalkdws.New`（profile 校验、options 探测、self/device login、timeline media）、`LoginCommand*`、`MinimumVersion` | 分别改为 `AccountResolver`、`RuntimeDiagnostics`、`RuntimeLogin`、`RuntimeInstaller`、`platformapi.MediaReader` | PR 5 / PR 7 |

### 2.2 23 个含 `"dingtalkdws"` 字面量文件的精确归类（110 行）

按最终归宿分为 **A（迁入平台侧）**、**B（留在核心、消除硬编码）**、**C（长期保留的合法例外）** 三类：

| 类别 | 文件 | 基线行数 | 具体用途与处理方式 |
|---|---|---:|---|
| **A. 迁入平台侧** | `bridge/dws_authorization.go` | 2 | 读取 `"dingtalkdws"` 配置构造 adapter 与统计 profile 引用数 -> PR 5 改为按平台实例参数与账号能力，PR 7 完成前置检查解耦并移出 import 白名单。 |
| | `bridge/dws_status.go` | 3 | 读取 `"dingtalkdws"` 配置解析 `dws_bin` 与构造临时 adapter -> PR 7 迁入 `RuntimeDiagnostics` / `RuntimeInstaller`。 |
| | `bridge/profile_repair.go` | 6 | 仅扫描/修复 `"dingtalkdws"` 的空 profile 订阅 -> PR 5 改为按实现 `AccountEvidenceProber` 的平台实例筛选。 |
| | `bridge/require_org_on_subscribe.go` | 3 | 默认实例与读取 `"dingtalkdws"` 选项构造 adapter -> PR 5 改为查已注册平台实例的 `SourceResolver` / `AccountCatalog`。 |
| | `bridge/stock_migration.go` | 6 | 仅针对 `"dingtalkdws"` 生成存量固化预览与改绑 -> PR 5 改为按平台实例能力与 `AllowsBlankAccount` 判定。 |
| | `bridge/subscription_merge.go` | 4 | 仅针对 `"dingtalkdws"` 合并重复会话订阅 -> PR 5 改为按平台实例与 `AccountCatalog` 判定。 |
| **B. 留核心、去硬编码** | `bridge/plugins_api.go` | 6 | `CreateSelfTodo`、`SetTodoDoneDirect`、`*CalendarEvent*` 写死查 `"dingtalkdws"` -> PR 6 改为 `resolveCapability[platformapi.Tasks/Calendar]`。 |
| | `bridge/action_plan_todo.go` | 4 | `ListTodos`、`GetTodo` 写死查 `"dingtalkdws"`（另 1 处 `dwsAdapterFor`） -> PR 6 改为统一能力解析；`todoProfileFor` 改为判断账号归一能力。 |
| | `bridge/prompts.go` | 2 | `buildExecutionSystemMessage` 按 `"dingtalkdws"` 拼接非聊天工具提示与替换「钉钉」 -> PR 6 改为 `DisplayName` + `ExecutionPromptHintProvider`。 |
| | `bridge/subscription_commands.go` | 3 | 群快捷命令（`/cc-stand create` / `fork`）写死只处理 `"dingtalkdws"` -> PR 3 改为使用当前发现批次携带的 `platform` 实例名。 |
| | `bridge/talk.go` | 5 | 临时对话写死使用 `"dingtalkdws"` -> PR 5 改为读取请求/默认消息平台实例，通过 `AccountResolver` 规范化账号。 |
| | `bridge/engine.go` | 27 | 轮询默认订阅发现/限流/群命令/自订阅/回显格式/身份读取等改为按平台实例参数和可选能力接口分派；仅保留历史默认实例归一化助手（收敛到 `bridge/platform_identity.go`）。 |
| | `bridge/server.go` | 11 | profile 校验、options 探测、self/device login、timeline media、`platformReactionEmojis`、prompt 预览默认订阅按平台能力/请求实例分派；仅保留历史 ID 兼容与 `/api/dws/*` 兼容路由入口（见 C 类）。 |
| **C. 合法例外（长期保留）** | `bridge/platform_plugins.go` | 12 | 平台注册与保留实例名：空 `platforms` 回退创建 `"dingtalkdws"`；禁止 `"dingtalkdws"` 实例绑定非 DWS 类型；缺省 `type` 视为 `"dingtalkdws"`；兼容旧配置顶层 delivery retry 透传。 |
| | `bridge/platform_identity.go` | 2 | 历史身份存储兼容：空实例或 `"dingtalkdws"` 读写旧 `self_info` / `profile_self_info`，其他平台实例隔离在 `platform_self_info`。（注：该文件 `:15`、`:35` 的 `dwsAdapterFor` 间接调用在 **PR 5** 迁为 `AccountResolver.CachedAccountTag`，不在 C 类长期保留范围内。） |
| | `bridge/platform_capabilities.go` | 2 | 历史空平台兼容：`pinPlatform` / `platformForContext` 在调用方未传实例名时将空值归属默认 `"dingtalkdws"` 实例，显式传入其他实例名时严格隔离。 |
| | `bridge/message_archive.go` | 2 | 历史归档身份兼容：旧订阅空 `Platform` 视为 `"dingtalkdws"`；历史无 profile 且无 `conversation_id` 的 DWS 单聊保持 `pending:` 隔离直至修复。 |
| | `bridge/message_migration.go` | 1 | 历史消息迁移校验：旧配置空 `Platform` 视为 `"dingtalkdws"`。 |
| | `bridge/semantic_context.go` | 1 | 历史消息补齐：旧 DWS 历史页缺失 `msg.Platform` 时仅在已绑定的默认 DWS 会话上补齐。 |
| | `bridge/store.go` | 1 | 孤儿轮次归属迁移只覆盖默认 DWS 命名空间，不触碰其他平台实例。 |
| | `bridge/attachments.go` | 1 | 历史消息缺 `msg.Platform` 时附件落盘路径回退到 `"dingtalkdws"`，保证旧路径可读。 |
| | `bridge/trigger_reaction.go` | 1 | 历史消息缺 `msg.Platform` 时触发表情锁键回退到 `"dingtalkdws"`。 |
| | `bridge/rich.go` | 5 | 兼容旧 CLI/HTTP 未显式传 `platform` 参数时的默认实例与缓存键空间（新调用方传具体实例名时严格隔离）。 |
| | `bridge/server.go`（局部） | （计入上表） | 仅保留：① `derivePlatformSubscriptionID` 维持默认 DWS 的 `sub_<hash>` 历史格式；② `migrateSubscriptionIDs` / `preservesPreProfileSubscriptionID` 仅对默认 DWS 生效；③ 兼容旧前端 `/api/dws/*` 入口默认定向到 `"dingtalkdws"` 实例。 |

### 2.3 11 个调用 `dwsAdapterFor` / `newDWSAdapter` 的间接耦合文件（28 行）

棘轮守卫的第 3 层专门追踪以下文件，最终在 **PR 7** 全部清零并删除 `dwsAdapterFor` / `newDWSAdapter` 定义：

| 文件 | 基线行数 | 迁出 PR |
|---|---:|---|
| `bridge/action_plan_todo.go` | 1 | PR 6（改用 `resolveCapability` / 账号归一能力） |
| `bridge/dws_authorization.go` | 5 | PR 5 / PR 7（含 `newDWSAdapter` 定义） |
| `bridge/engine.go` | 11 | PR 3 / PR 5 / PR 7（含 `dwsAdapterFor` 定义） |
| `bridge/platform_identity.go` | 2 | PR 5（`:15`、`:35` 改用 `AccountResolver.CachedAccountTag`） |
| `bridge/platform_prompt.go` | 1 | PR 6（改用 `platformCatalog().Lookup(typ)` 取 `DisplayName`） |
| `bridge/profile_repair.go` | 1 | PR 5 |
| `bridge/server.go` | 1 | PR 7 |
| `bridge/subscription_commands.go` | 1 | PR 3 |
| `bridge/subscription_merge.go` | 1 | PR 5 |
| `bridge/talk.go` | 2 | PR 5 |
| `bridge/unified_repair.go` | 2 | PR 5 |

### 2.4 合法例外的硬性边界

PR 7 完成后，`bridge/` 非测试代码必须满足以下终态不变量：

1. **0 个** `bridge/` 非测试 `.go` 文件直接 `import "github.com/alibaba/cc-stand/platform/dingtalkdws"`。
2. **0 处** `dwsAdapterFor` / `newDWSAdapter` 定义或调用。
3. 仅允许上述 **C 类**文件保留 `"dingtalkdws"` 字面量（严格限定在平台注册/默认配置、历史数据兼容、`/api/dws/*` 兼容路由入口三类原因；后续不得通过新建 `defaultPlatformInstance` 常量绕过守卫在业务代码中滥用）。
4. 任何新增功能不得向合法例外列表追加新文件。

---

## 3. `PollOnce` 拆分方案

当前 `Engine.pollOnce`（`bridge/engine.go`）把「DWS 协议采集」与「核心业务编排」缠在同一个函数里：

- 一边做 DWS profile 发现、身份探测、未读列表、`@我` 搜索、`list-all` 分片、限流退避、`message_events` Stream 消费；
- 另一边做补齐接管 CC、默认自动订阅、群内 `/cc-stand create|fork` 命令、归档落库、事件入箱和出站送达核对。

拆分后严格遵守 `docs/platform-plugin-design.md` 与 `docs/event-pipeline-design.md` 的状态归属不变量：**平台只产出发现线索与消息页，绝不直接写 `bridge` 的 `state.db`、游标或 `config.yaml`；核心负责事务提交、退避状态与事件入箱。**

### 3.1 拆分后的链路与两层游标提交边界

```mermaid
flowchart LR
    subgraph PLAT["平台侧（platform/dingtalkdws 等）"]
        EV["EventStream 监听（可选）"]
        DISC["Unread / Mention / History<br/>Discoverer（可选）"]
        READ["Transport.Read<br/>权威分页拉取 + CoveredThrough"]
    end

    subgraph SCHED["统一调度（bridge/heartbeat · #93）"]
        HB["单一 IM 条目<br/>owner='im', key='all', MaxBackoff=0"]
    end

    subgraph CORE["核心编排（bridge）"]
        HINT["按实例隔离的 Hint Buffer"]
        ING["通用 IM 摄取协调器<br/>全局 PollOnce 单飞 / 退避 / 隔离"]
        PAGE["第一层：单订阅消息页事务<br/>归档 + Seen + poll_cursor + EventInbox"]
        ACCT["第二层：账号级分片游标推进<br/>仅当分片内全部会话成功"]
        HOOK["核心业务流程<br/>补 CC / 默认订阅 / 群命令 / 送达核对"]
        DISP["Dispatcher -> Worker -> Stand"]
    end

    EV -->|"无正文线索"| HINT
    HINT -->|"Wake('im','all')"| HB
    HB -->|"到期 / Wake"| ING
    ING -->|"发现线索（若支持）"| DISC
    ING -->|"权威补拉（全部平台统一）"| READ
    READ -->|"ReadPage + CoveredThrough"| PAGE
    PAGE --> ACCT
    ING --> HOOK
    PAGE -->|"EventInbox (im/message, im/proactive)"| DISP
```

四类游标的真实提交边界必须如实区分（**并非在单个 SQLite 事务中同时推进**）：

| 游标 / 状态 | 实际推进边界 | 失败语义 |
|---|---|---|
| `poll_cursor` | 第一层：`commitLivePage` 单订阅消息页事务（与归档、`Seen`、`eventinbox.PutTx` 同事务提交） | 单会话失败回滚该页，不影响其他会话 |
| `sync_cursor` | 历史同步确认完整覆盖范围后推进 | 分页截断或出错时不推进 |
| `conversation_scan_cursor` | 单会话扫描确认完整覆盖后推进 | 扫描中断时不推进 |
| `profile_ingest_cursor` | 第二层：账号级时间分片内**全部会话均处理成功**后独立推进 | 任一会话失败或 `ListHistoryWindow` 截断/超时则保留旧游标，下轮重拉并依赖消息 ID 去重 |

### 3.2 左右职责边界

| 职责 | 归属 | 说明 |
|---|---|---|
| 账号发现与活跃账号枚举 | 平台侧（`AccountCatalog`） | 平台返回可用账号标签与显示名；核心合并配置中的显式账号并维护每个 `(instance, account)` 的调度状态。 |
| 账号身份识别与缓存读取 | 平台侧（`IdentityReader` / `BatchIdentityReader`） | 平台拉取并规范化 `SelfInfo`；持久化存储归核心 `Store`。 |
| 未读会话、`@我`、历史补漏分片拉取 | 平台侧（`UnreadDiscoverer` / `MentionDiscoverer` / `HistoryDiscoverer`） | 平台只负责拉取与返回标准错误分类；时间窗、分片推进与游标持久化归核心。 |
| 实时事件流监听 | 平台侧（`EventStream`） | 平台只建连接并在回调中输出无正文 `MessageEvent` 线索和 `onReady` 信号；启动保护、256 条有界提示表、每轮 16 会话预算与 `Wake` 归核心通用 `eventStreamLifecycle`。 |
| 错误分类 | 平台侧 | 平台把私有错误文本映射为 `ErrPaginationLimit`、`ErrRateLimited`、`ErrCrossOrgDenied`。 |
| 限流退避与跨组织隔离 | 核心通用策略 | 核心按统一退避表（普通 5s×2 封顶 1m、限流前 3 次 5s 后升级 1m、跨组织 10m 持久隔离行）调度，不再匹配 DWS 私有错误文案。 |
| 给每个对话补齐接管 CC | 核心（`ensureConversationCCs`） | 在周期开始基于配置快照执行，与具体平台无关。 |
| 按默认规则新建对话 | 核心（`default_subscriptions`） | 消费发现产出的未配置会话候选，经 `commitConfigIncrement` 窄增量（persist-before-publish）与 live 门禁落盘，不写死 `"dingtalkdws"`。 |
| 处理本人在群里发的订阅命令 | 核心（`processGroupSubscriptionCommands`） | 从发现批次识别 `/cc-stand create` 与 `/cc-stand fork`，按当前 `instance` 创建订阅、落盘控制消息并在释放 `pollCycleMu` 后发送回执。 |
| 归档、Seen、游标与写入 `EventInbox` | 核心（`Store.commitLivePage` + `eventinbox.PutTx`） | 唯一写者。所有平台走同一事务提交与 `Dispatcher.DispatchStored`。 |
| 出站送达核对 | 核心（`reconcileUnconfirmedDeliveries`） | 在任一采集器观察到真实历史后触发，通过 `platform.ReceiptReader` 与本地归档核对未确认送达。 |

### 3.3 接入 `#93` 调度内核的精确语义（关键）

`bridge/heartbeat/heartbeat.go` 的实际行为有两个约束必须在设计期写死：
- `heartbeat.go:227`：`Wake` 在条目处于降频期（`backingOff()`）时会被**直接丢弃**；
- `heartbeat.go:432`：执行失败后，即使期间有 `Wake` 挂起了 `again`，只要进入降频，`again` 也会被清空。

同时 `bridge/poll_scheduler.go:12` 是**全局单飞**（只有一组 `active/pending` 状态）。如果给每个平台实例各注册一个 `heartbeat` 条目去调全量 `PollOnce`，会产生重复全扫或合并遗漏。

因此第一阶段锁定以下调度契约（不修改 `bridge/heartbeat` 内核）：

1. **单一 IM 调度条目**：`owner = "im"`、`key = "all"`。各平台实例的事件线索先写入按 `(instance, account, conversation)` 隔离的 Hint Buffer，再统一调用 `heartbeat.Wake("im", "all")`。后续确实需要实例级并行时，再单独立项拆调度隔离与请求合并。
2. **禁止叠加第二套退避**：
   - `owner = "im"` 条目固定配置 **`MaxBackoff: 0`**；
   - `Run` 回调函数内采集失败时**只记录日志并返回 `nil`**，绝不把 `poll error` 返给 `heartbeat`；
   - 退避冷却状态单一归核心（如 `profileRateLimitReady` 与订阅级隔离行），确保 `heartbeat` 永远不进入降频期、实时事件的 `Wake` 永不被丢弃。
3. **完整继承 `bridge/server.go:5079-5110` 既有生命周期与超时行为**：
   - 单轮轮询 **2 分钟** `context.WithTimeout` 预算；
   - `ListenInterval` 配置热更新通过 `heartbeat.Sync` 更新 `Schedule` 复刻（替代原循环每轮重读 `runtimeConfig.ListenInterval`）；
   - Dream（**10 分钟**独立 `context.WithTimeout`）与 `EvictArchivedInbox` / `PruneEvents` 从 IM 采集条目拆出，挂到独立维护条目或计时器，避免慢 Dream 阻塞消息 `Wake`；
   - daemon 停止或重启时，注销并取消 `owner = "im"` 条目，等待正在执行的采集周期退出后再清理本代 daemon 状态。
4. **手动/一次性入口保持不变**：
   - `POST /api/poll-once`、`cc-stand poll-once`、`SchedulePostGrantReplay` 继续调用 `Engine.PollOnce(ctx)`，仍由 `pollScheduler` 与 `pollCycleMu` 做单飞与请求合并，锁序 `pollCycleMu -> pollMu` 保持不变。
   - `PollOnce` 内部按实例能力分流：支持发现接口的实例走「发现 -> 事件提示补拉 -> 未读 -> 自聊优先 -> `@我` -> 历史分片 -> 公平单会话兜底」；仅实现基础 `Transport` 的实例直接按已启用订阅调用 `Transport.Read`。

### 3.4 零用户迁移与多平台实例状态隔离

原方案要求所有状态键格式一字不改，但 `PendingDefaultGroupMention`（`bridge/types.go:475`）当前缺少平台实例字段，`message-event-holds`（`bridge/message_events.go:171`）当前仅按 `sha256(selector)` 命名。多个平台实例若使用相同 `account` 或 `conversation_id` 会互相串用或误清。

调整为**「默认 DWS 保留旧键实现零迁移，其他命名实例采用带命名空间的新键」**：

| 状态 | 默认 `"dingtalkdws"` 实例（兼容存量） | 其他命名平台实例 |
|---|---|---|
| 订阅 ID | 保留 `sub_<hash>` 历史格式 | 包含平台实例名 |
| `profile_ingest_cursors` | 保留历史格式 | `<instance>` + `<account>` 命名空间 |
| `pending_default_group_mentions` | 结构新增 `Platform string`；旧记录空值默认归属 `"dingtalkdws"` | 按 `(instance, conversation_id)` 隔离存储与重试/清除 |
| `message-event-holds` | 保留 `sha256(selector)` 原文件路径 | `sha256(instance + "\x00" + selector)` |
| 身份缓存 | 兼容旧 `self_info` / `profile_self_info` | 隔离在 `platform_self_info[AccountKey(instance, account)]` |

---

## 4. `platform` 能力接口草案

沿用 `platform/transport.go` 与 `platform/capabilities.go` 的窄可选接口风格：**按真实调用方拆分，标准是新平台实现某接口后能自然提供其全部方法，无需写大量 `ErrUnsupported` 空实现。** 基础 `Transport` 只要求 `Read` / `Prepare` / `Deliver`。

### 4.1 域一：发现、事件流与出站格式化

```go
package platform

import (
	"context"
	"errors"
	"time"
)

var (
	ErrPaginationLimit = errors.New("platform pagination limit reached")
	ErrRateLimited     = errors.New("platform rate limited")
	ErrCrossOrgDenied  = errors.New("platform cross-organization access denied")
)

// UnreadDiscoverer 由支持账号级未读会话列表的平台可选实现。
// 方法名避开 dingtalkdws.Adapter 既有无 account 参数的 UnreadConversations（Go 不支持重载）。
// PR 2 把既有 UnreadConversationsProfile（dws.go:1271，仅 engine.go:3264 一处非测试调用方）
// 直接重命名为本方法，适配器即天然满足接口；不新增第三个同义名或薄包装。
type UnreadDiscoverer interface {
	UnreadConversationsForAccount(ctx context.Context, account string, limit int, excludeMuted bool) ([]ActiveConversation, error)
}

// MentionDiscoverer 由支持拉取 @我 消息线索的平台可选实现。
type MentionDiscoverer interface {
	ListMentions(ctx context.Context, account string, start, end time.Time, limit int) ([]ConversationMessages, error)
}

// HistoryDiscoverer 由支持按账号时间分片补漏的平台可选实现。
// 契约：返回 nil error 必须证明 [start, end] 已完整覆盖；
// 遇到分页截断（返回 ErrPaginationLimit）、部分成功或超时必须返回非 nil error，
// 防止核心错误推进账号级 profile_ingest_cursor。
type HistoryDiscoverer interface {
	ListHistoryWindow(ctx context.Context, account string, start, end time.Time, limit int) ([]ConversationMessages, error)
}

// MessageEvent 是实时事件流产出的无正文发现线索（严禁携带正文、原始信封或凭据）。
type MessageEvent struct {
	ConversationID string
	MessageID      string
	SingleChat     bool
	CreatedAt      time.Time
}

// EventStream 由支持实时推送线索的平台可选实现。
// ListenEvents 阻塞直到 ctx 取消或连接终止；收到事件后调用 onEvent。
type EventStream interface {
	EventStreamEnabled() bool
	EventStreamFingerprint() string
	ResolveEventAccount(ctx context.Context, account string) (string, error)
	ListenEvents(ctx context.Context, selector string, onReady func(), onEvent func(MessageEvent)) error
}

// OutboundFormatter 由对出站正文做平台特定包装（如 @ 前缀、AI 水印）的平台可选实现。
// 注：dingtalkdws.FormatOutboundContent（plugin.go:49）当前为包级函数且忽略 original，
// 适配器用薄包装方法完成类型转换后复用原实现。
type OutboundFormatter interface {
	FormatOutboundContent(source Source, original Message, content string, mentions []string, disclosure string) string
}
```

### 4.2 域二：账号、身份归一、证据探测与授权

将原草案的 11 方法胖接口 `AccountCatalog` 拆为 3 个职责单一的接口：

```go
package platform

import (
	"context"
	"time"
)

type AccountSummary struct {
	Account      string `json:"profile"`
	CorpID       string `json:"corp_id,omitempty"`
	Organization string `json:"organization,omitempty"`
	Primary      bool   `json:"primary,omitempty"`
	Current      bool   `json:"current,omitempty"`
}

type ManagedAccount struct {
	Selector     string `json:"profile"`
	CorpID       string `json:"corp_id,omitempty"`
	Organization string `json:"organization,omitempty"`
	Account      string `json:"account,omitempty"`
	Status       string `json:"status,omitempty"`
	Primary      bool   `json:"primary,omitempty"`
	Current      bool   `json:"current,omitempty"`
	Exact        bool   `json:"exact,omitempty"`
	Deletable    bool   `json:"deletable,omitempty"`
}

// AccountCatalog 仅负责枚举可用账号与空白账号策略。
type AccountCatalog interface {
	AccountTags(ctx context.Context) ([]string, error)
	ActiveAccounts(ctx context.Context) ([]AccountSummary, error)
	ActiveAccountSelectors(ctx context.Context) ([]string, error)
	ManagedAccounts(ctx context.Context) ([]ManagedAccount, error)
	AllowsBlankAccount() bool
}

// AccountResolver 负责平台内账号标签/selector 的归一化与校验。
// bridge/platform_identity.go（:15, :35）改调 CachedAccountTag。
type AccountResolver interface {
	CanonicalAccountTag(ctx context.Context, raw string) (string, error)
	CachedAccountTag(raw string) string
	CanonicalAccountSelector(ctx context.Context, raw string) (string, error)
	VerifyAccountSelector(ctx context.Context, raw string) (string, error)
}

// AccountManager 负责可写账号管理操作（删除、刷新缓存）。
type AccountManager interface {
	DeleteAccount(ctx context.Context, selector string) error
	RefreshAccounts()
}

// IdentityCacheConsumer 允许核心向适配器注入只读缓存身份回调。
type IdentityCacheConsumer interface {
	SetCachedIdentityReader(fn func(account string) *SelfInfo)
}

// BatchIdentityReader 供启动检测与状态诊断批量读取各账号身份（优先复用缓存）。
type BatchIdentityReader interface {
	ResolveIdentities(ctx context.Context, cached map[string]*SelfInfo) (map[string]*SelfInfo, error)
}

// AccountEvidenceProber 供 D1 空账号修复与重复合并探测单聊/群会话归属。
type AccountEvidenceProber interface {
	ProbeDirectEvidence(ctx context.Context, account string, source Source) (bool, error)
	ProbeGroupReadable(ctx context.Context, account string, source Source, since, until time.Time) (bool, error)
}

// AuthorizationItem 与 AuthorizationGrantResult 表达平台侧通用授权结果。
// 兼容性要求：bridge 既有 HTTP 契约（bridge/types.go:628、web/src/types/api.ts:618）依赖
// product_code / product_name / display_name / risk_level / current_status / grantable / plan_status。
// 第一阶段保留 bridge HTTP 响应结构不变，由 bridge 显式转换层把平台返回值映射回既有字段，
// 避免强迫其他平台沿用 DWS 授权界面的字段模型。
type AuthorizationItem struct {
	Scope         string `json:"scope"`
	ProductCode   string `json:"product_code,omitempty"`
	ProductName   string `json:"product_name,omitempty"`
	DisplayName   string `json:"display_name,omitempty"`
	RiskLevel     string `json:"risk_level,omitempty"`
	CurrentStatus string `json:"current_status,omitempty"`
	Grantable     bool   `json:"grantable"`
	PlanStatus    string `json:"plan_status,omitempty"`
	GrantType     string `json:"grant_type,omitempty"`
}

type AuthorizationGrantResult struct {
	Status           string `json:"status"`
	Code             string `json:"code,omitempty"`
	Message          string `json:"message,omitempty"`
	AuthorizationURL string `json:"authorization_url,omitempty"`
}

type CrossOrgGrantResult struct {
	Status    string `json:"status"`
	GrantType string `json:"grant_type"`
	TTL       string `json:"ttl,omitempty"`
	ExpiresAt string `json:"expires_at,omitempty"`
	Message   string `json:"message,omitempty"`
}

// AuthorizationManager 提供显式 POST 触发的账号级授权（GET/状态检查永远只读）。
type AuthorizationManager interface {
	GrantRecommendedAuthorization(ctx context.Context, selector string) (AuthorizationGrantResult, error)
	GrantCrossOrgDataAuth(ctx context.Context, selector, grantType, ttl string) (CrossOrgGrantResult, error)
	NormalizeCrossOrgTTL(raw string) (normalized string, ttl time.Duration, err error)
}
```

### 4.3 域三：CLI 运行时诊断、登录与安装升级

拆分为 3 个职责单一的接口，并明确 `RuntimeStatus` 是**平台侧部分 DTO**：

```go
package platform

import "context"

type AvailabilityIssue struct {
	Kind           string `json:"kind"`
	Message        string `json:"message"`
	Hint           string `json:"hint,omitempty"`
	Action         string `json:"action,omitempty"`
	SubscriptionID string `json:"subscription_id,omitempty"`
}

// RuntimeStatus 仅承载平台运行时自身状态，不含 bridge 业务状态。
// DWSStatusResponse（bridge/types.go:560）中的 self_source（dws_status.go:160）、
// subscription_issues（server.go:1794 blankProfileIssues）和 authorization
// （dwsAuthorizationPrerequisiteSummary）仍由 bridge 组装；
// ProfileCount 由 bridge 映射回 identity_count。
type RuntimeStatus struct {
	Installed        bool
	Bin              string
	Authenticated    bool
	AuthError        *AvailabilityIssue
	VersionOK        bool
	Version          map[string]any
	VersionError     *AvailabilityIssue
	MinimumVersion   string
	SelfOK           bool
	SelfDegraded     bool
	Self             *SelfInfo
	SelfError        *AvailabilityIssue
	PrimarySelf      bool
	ProfileSelfInfo  map[string]*SelfInfo
	ProfileCount     int
	IdentityProfiles []RuntimeIdentityProfile
	InstallCommand   string
	LoginCommand     string
}

type RuntimeIdentityProfile struct {
	Organization string
	Profile      string
	Ready        bool
	Source       string
	Cached       bool
	Message      string
}

type BundledInstallResult struct {
	Action  string
	Bin     string
	Version string
	Source  string
}

// RuntimeDiagnostics 覆盖只读运行环境检查、错误分类与配置保存前验证。
type RuntimeDiagnostics interface {
	RuntimeStatus(ctx context.Context, cached map[string]*SelfInfo) RuntimeStatus
	ClassifyAvailabilityError(err error) *AvailabilityIssue
	VerifyReads(ctx context.Context, self *SelfInfo) error
	ValidateConnection(ctx context.Context) error
	MinimumVersion() string
}

// RuntimeLogin 覆盖登录命令展示与设备码登录流程。
type RuntimeLogin interface {
	LoginCommand(goos string) string
	RunDeviceLogin(ctx context.Context, onCode func(userCode, verifyURL string)) error
}

// RuntimeInstaller 覆盖 CLI 路径解析、缓存刷新、在线升级与内嵌包落盘。
// 迁移时须在 platform/dingtalkdws 侧保留官方安装器注入缝，
// 替代 bridge/dws_status.go:272 的 runDWSOfficialInstaller，确保 PR 7 回归测试可离线执行。
type RuntimeInstaller interface {
	ResolvedBin() string
	InstallCommand(goos string) string
	RefreshCache(ctx context.Context) error
	Upgrade(ctx context.Context) error
	EnsureBundled(ctx context.Context) (*BundledInstallResult, error)
	InstallBundledWindows(ctx context.Context, target string) (*BundledInstallResult, error)
}
```

### 4.4 域四：插件层与核心层的能力解析（严禁跨平台回退）

当前 `bridge/plugins_api.go`（6 处）与 `bridge/action_plan_todo.go`（4 处）写死了 `capabilityForContext[platformapi.Tasks/Calendar](ctx, e, "dingtalkdws")`。统一改为：

```go
func resolveCapability[T any](
	ctx context.Context,
	e *Engine,
	preferredInstance string,
) (cap T, instance string, err error)
```

确定性解析矩阵（涉及真实外部写入副作用，**严禁跨平台静默回退**）：

| 调用上下文 | 能力情况 | 返回结果 |
|---|---|---|
| 显式指定 `preferredInstance` | 该实例支持 `T` | `(cap, preferredInstance, nil)` |
| 显式指定 `preferredInstance` | 实例不存在 | `(zero, preferredInstance, ErrPlatformNotFound)` |
| 显式指定 `preferredInstance` | 该实例不支持 `T` | `(zero, preferredInstance, platform.ErrUnsupported)` |
| 无显式参数，`ctx` 已通过 `pinPlatform` 固定实例 | 固定实例支持 `T` | `(cap, pinned, nil)` |
| 无显式参数，`ctx` 已固定实例 | 固定实例不支持 `T` | `(zero, pinned, platform.ErrUnsupported)`（绝不转向其他平台） |
| 无上下文，已配置实例中恰有 1 个支持 `T` | 唯一候选 | `(cap, onlyInstance, nil)` |
| 无上下文，多个实例支持 `T` | 有明确默认绑定 | 使用绑定实例 |
| 无上下文，多个实例支持 `T` | 无明确默认绑定 | 返回需显式选择实例的错误（不按字典序暗选） |
| 无上下文，0 个实例支持 `T` | 无候选 | `(zero, "", platform.ErrUnsupported)` |

Prompt 与平台展示元信息同步去 DWS 化：

- `bridge/platform_prompt.go` 改为从 `platformCatalog().Lookup(typ)` 取 `DisplayName`，删除 `platformPromptContext.DWS` 与 `e.dwsAdapterFor(sub.Platform) != nil`；
- 对「Execution 允许使用非聊天 CLI 工具」的提示词补充，新增可选接口 `ExecutionPromptHintProvider`（`ExecutionNonChatHint() string`），仅 DWS 返回原有说明，消除 `bridge/prompts.go` 对 `"dingtalkdws"` 的特判。

### 4.5 与未来跨进程 `pluginrpc`（`#142`）的映射边界

本文接口面向 Go 进程内调用，允许使用少量回调函数与 `context.Context`。若后续评估将部分平台接入跨进程 JSON-RPC 协议，按如下方式映射（无需反向污染进程内接口）：

| 进程内语义 | 未来跨进程 RPC 映射 |
|---|---|
| `onEvent(MessageEvent)` | 服务端事件通知（Server -> Host notification） |
| `onReady()` | 连接状态就绪通知 |
| `context.Context` | 请求取消通知与截止超时字段 |
| `SetCachedIdentityReader` 回调 | 显式身份查询或只读缓存快照下发 |
| `errors.Is` 哨兵错误 | 稳定的结构化错误码（`rate_limited` / `cross_org_denied` / `pagination_limit` / `unsupported`） |

---

## 5. 分步实施路线（7 个独立可验证、可回滚小 PR）

为降低单个 PR 的回归定位成本，拆为 7 个边界清晰的小 PR，并支持 PR 5 与 PR 3/4 并行推进：

```mermaid
flowchart TD
    P1["PR 1 设计文档与三层棘轮守卫"] --> P2["PR 2 发现/错误接口与基础假平台测试"]
    P2 --> P3["PR 3 PollOnce 拆分与多实例状态隔离"]
    P3 --> P4["PR 4 EventStream 通用化与 heartbeat 接管"]
    P2 --> P5["PR 5 账号/身份/修复/授权迁移"]
    P5 --> P6["PR 6 插件与 Prompt 能力路由"]
    P4 --> P7["PR 7 运行时诊断/安装/兼容入口与清零"]
    P6 --> P7
    P7 --> V["真实钉钉全链路 L3 验收"]
```

### PR 1（本 PR）：设计文档、基线盘点与三层棘轮守卫

- **改动范围**：本设计文档、`AGENTS.md` 索引、`scripts/check-cc-stand-boundary.sh` 中的 `check_bridge_dws_coupling`（同时锁定 import 15 文件、`"dingtalkdws"` 字面量 23 文件/110 行、`dwsAdapterFor`/`newDWSAdapter` 11 文件/28 行）。
- **验证（L1）**：`make test-boundary-ci test-public-boundary test-release-placeholders` 及负向拦截探针。

### PR 2：通用发现/错误分类接口与基础假平台 E2E

- **改动范围**：在 `platform/` 新增 `UnreadDiscoverer`、`MentionDiscoverer`、`HistoryDiscoverer`、`OutboundFormatter`、`ErrPaginationLimit`、`ErrRateLimited`、`ErrCrossOrgDenied`；`platform/dingtalkdws` 实现并映射错误，其中把既有 `UnreadConversationsProfile` 重命名为 `UnreadConversationsForAccount`（同步 `engine.go:3264` 与两处适配器测试调用方，纯机械改名、行为不变）；新增基础假平台测试（测试文件放在 `bridge/`）跑通「仅实现 `Transport` -> `EventInbox` -> 开轮次 -> 草稿/审批 -> `Deliver` 回复」，**该假平台链路本身不需要任何 `bridge/` 非测试代码改动**。
- **验证（L1）**：`make test-boundary-ci test-unit-ci test-integration-ci`、假平台基础测试。

### PR 3：拆分 `PollOnce`、默认订阅与多平台实例状态隔离

- **改动范围**：`bridge/engine.go` 的 `pollOnce` 按能力分流，明确两层游标提交边界；`bridge/subscription_commands.go` 传递当前 `instance`；落实 §3.4 状态隔离矩阵（`PendingDefaultGroupMention.Platform`、命名实例新 cursor 键）。收紧棘轮：移出 `subscription_commands.go` 字面量与 `dwsAdapterFor` 白名单。
- **回滚**：独立 revert，无破坏性 schema 变更。
- **验证（L1 + L3）**：fake DWS 游标/限流/跨组织隔离/分页截断回归、克隆旧库升级测试、§5.1 多实例隔离矩阵。

### PR 4：`EventStream` 通用化与 `heartbeat` 接管 daemon 调度

- **改动范围**：`platform/` 新增 `EventStream`；`bridge/message_events.go` 通用化并按 `(instance, selector)` 隔离 `message-event-holds`；`runInProcessDaemon` 迁入 `Engine.heartbeat`（单一 `owner = "im", key = "all", MaxBackoff: 0`，`Run` 失败只记日志返 `nil`，2 分钟 poll 超时、10 分钟 Dream 独立超时、`ListenInterval` 经 `heartbeat.Sync` 热更新、停机注销等待退出）。收紧棘轮：移出 `bridge/message_events.go` import 白名单。
- **验证（L1 + L3）**：事件流 `Wake`、崩溃 hold 阻塞重连与 5s 降级、热更新周期测试、真实账号断线补漏确认。

### PR 5：账号发现、身份归一、修复与授权迁移

- **改动范围**：`platform/` 新增 `AccountCatalog`、`AccountResolver`、`AccountManager`、`IdentityCacheConsumer`、`BatchIdentityReader`、`AccountEvidenceProber`、`AuthorizationManager` 及相关 DTO；迁移 `profile_repair.go`、`stock_migration.go`、`subscription_merge.go`、`require_org_on_subscribe.go`、`unified_repair.go`、`dws_authorization.go`（主体）、`talk.go`、`platform_identity.go`（`:15`、`:35` 改用 `CachedAccountTag`）、`platform_plugins.go` 与 `engine.go` 对应部分；保留 `bridge/types.go` 的 HTTP 授权字段并用转换层映射。
- **棘轮收紧**：移出 `profile_repair.go`、`stock_migration.go`、`subscription_merge.go`、`require_org_on_subscribe.go`、`unified_repair.go`、`talk.go`、`platform_identity.go`（`dwsAdapterFor` 层）；`dws_authorization.go` 因前置版本/认证检查留待 PR 7，继续保留在 import 白名单。
- **验证（L1）**：D1 修复、孪生冲突、统一修复、存量固化、重复合并、授权 JSON 契约快照测试。

### PR 6：待办/日历插件与 Prompt 能力路由

- **改动范围**：在 `bridge/platform_capabilities.go` 落地 `resolveCapability[T]`（严格遵守 §4.4 解析矩阵）；改造 `bridge/plugins_api.go`、`bridge/action_plan_todo.go`、`bridge/platform_prompt.go`、`bridge/prompts.go`（含 `ExecutionPromptHintProvider`）。
- **棘轮收紧**：移出 `plugins_api.go`、`action_plan_todo.go`、`prompts.go` 字面量白名单及 `action_plan_todo.go`、`platform_prompt.go` 的 `dwsAdapterFor` 白名单。
- **验证（L1 + L2）**：无上下文/固定飞书无 `Tasks` 不跨平台创建待办测试、DWS prompt 逐字节快照对比；若调整非 DWS 平台 prompt 则补 L2 回放。

### PR 7：CLI 运行时安装/登录/诊断、兼容入口与守卫清零

- **改动范围**：`platform/` 新增 `RuntimeDiagnostics`、`RuntimeLogin`、`RuntimeInstaller`；`platform/dingtalkdws` 实现并保留官方安装器注入缝；迁移 `dws_availability.go`、`dws_bundled.go`、`dws_install.go`、`dws_status.go`、`dws_authorization.go`（尾项）与 `server.go`；`/api/dws/status` 在 `bridge` 侧补齐 `self_source`、`subscription_issues`、`authorization` 并将 `ProfileCount` 映射为 `identity_count`；删除 `dwsAdapterFor`、`newDWSAdapter`。
- **棘轮终态**：`import` 白名单清零（0 文件），`dwsAdapterFor`/`newDWSAdapter` 白名单清零（0 文件），字面量白名单收紧至 §2.2 C 类合法例外。
- **验证（L1 + L3）**：全量边界/单测/集成/Web 测试、Windows 交叉 `go vet`、真实环境 `status`/`doctor`/刷新修复及钉钉全链路收发、审批、多账号、断线补漏验收。

### 5.1 假平台多实例必测矩阵

| 测试场景 | 验证目标 |
|---|---|
| Fake 仅实现 `Transport` | 基础收消息、入箱、开轮次、审批与回复完整可用（零修改 `bridge/` 非测试代码） |
| Fake 与 DWS 同时启用 | 两个平台独立摄取与投递，互不干扰 |
| 两个 Fake 实例使用相同账号 ID | 身份缓存、游标、隔离状态互不串用 |
| 两个平台出现相同消息 ID | 消息去重互不误吞 |
| 两个平台出现相同会话 ID | 归档、订阅与轮次严格隔离 |
| 对话平台缺少 `Tasks`（另配 DWS 有 `Tasks`） | `resolveCapability` 返回 `ErrUnsupported`，严禁跨平台创建待办 |
| 单个实例持续触发 `ErrRateLimited` | 仅冷却该 `(instance, account)`，其他实例与插件/定时 CC 照常 |
| 实例配置热更新 | 已开始处理的请求继续使用已固定的实例，不半途漂移 |
| 克隆旧版 `state.db` 升级 | 历史 `sub_<hash>`、默认 DWS 游标与身份记录无损恢复 |
| 轮询中途崩溃重启 | 未完成的账号级游标不推进，重启后补拉并去重，不漏消息也不重复开轮次 |

---

## 6. 状态归属、失败模式与关键取舍

| 状态 | 归属 | 说明 |
|---|---|---|
| `config.yaml`（平台实例、订阅、默认规则、CC） | `bridge` / `dingconfig` | 单写者通过 `commitConfigIncrement` 持久化。 |
| 四类游标、`Seen`、归档消息、`EventInbox`、隔离行、`PendingDefaultGroupMentions` | `bridge`（`Store` / `state.db`） | 平台层只返回结果、绝不直接写库。 |
| 调度周期、退避表、限流冷却、Hint Buffer（256 槽）、`message-event-holds` | `bridge`（内存 + `<data_dir>/message-event-holds/`） | 跨平台复用同一套防护上限；命名实例使用带命名空间的新键。 |
| 账号列表内存缓存、CLI 二进制路径、DWS 协议编解码与错误分类 | `platform/dingtalkdws` | 生命周期绑定在适配器实例与带超时的 `context.Context` 内。 |
| 登录凭据与授权 token | 外部 `dws` CLI 自身 | `cc-stand` 与适配器永不读取、复制、记录或迁移 token。 |

### 关键取舍

1. **为什么保留 `/api/dws/*` HTTP 路由？** 前端控制台、桌面壳与 `cc-stand status` CLI 均依赖 `/api/dws/*` 契约，改名与后端解耦绑在一起会放大回归面；先让这些路由内部委托给通用能力接口，待 `#33` 确定多平台统一连接页交互后再演进新 API。
2. **为什么采用三层棘轮守卫？** 7 个 PR 横跨多个迭代，期间其他功能仍在向 `bridge/` 合入代码；同时锁定 `import`、`"dingtalkdws"` 字面量与 `dwsAdapterFor`/`newDWSAdapter` 间接调用（只准减不准增），才能真实挡住隐式耦合反弹。
