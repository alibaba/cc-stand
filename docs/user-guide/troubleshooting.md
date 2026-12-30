# 故障排查

## 消息事件连接降级为轮询

日志中的 `message event consumer ready` 表示个人 Stream 消费者已就绪；
`polling fallback active` 表示当前使用 5 秒未读轮询，低频历史补偿仍会运行。
事件连接需要当前 DWS 版本及账号支持，命令存在不代表已经获得订阅权限。

为避免订阅创建失败后随进程重启反复请求，daemon 在连接 ready 前会保留
data-dir 下 `message-event-holds/` 的保护文件。遇到 `startup held` 时，先通过官方
DWS 的 `auth status` 和 `event status` 核对相同 profile 的登录与订阅状态，按返回的
retryable、cooldown 和 next_retry_at 排障。修复后由管理员确认并清理对应保护文件，
再重启 daemon。不要自动清空目录或循环重启；期间消息同步由轮询继续承担。

如需恢复原来的每轮未读查询，可设置 DWS 平台 `options.message_events: false`，
配置示例见[配置指南](configuration.md)。

从无副作用的状态检查开始，再检查日志；不要通过删除 data dir、强杀进程或复制认证文件来试错。

## 先运行 doctor

```bash
cc-stand doctor
cc-stand status
```

`doctor` 会检查本地依赖、server、daemon、DWS 和 schedule 状态。server 不可达时，先确认启动方式
和监听地址；server 正常但 daemon 未运行时，通过 WebUI 或 `/api/daemon/start` 启动轮询。

`doctor` 还会报两件容易漏掉的事：

```text
build: ok (cli v2.5.3 (2e2f43484abc) / server v2.5.3 (2e2f43484abc))
config warning: subscriptions[sub_x].trigger_scope: trigger_scope "keywords" 不是有效值，已回落为 "others"…
```

- **CLI 与 server 构建配对**（`build_pairing.result`，`--json` 可见）：`mismatch` 表示两边
  不是同一构建，`unknown` 表示至少一边缺少版本戳（构建时未注入 version/commit）因而无法
  自证。碰到 `428`、`412`、`409` 这类协议性错误时先看这一行：典型原因是 CLI 早于 server
  的接口契约。`make restart` 或重装 CLI 后重试。
- **软配置告警**（`config_warnings`）：值仍可用但几乎肯定不是本意，例如未知
  `trigger_scope` 会静默回落为 `others`。server 启动日志会记同一批告警。

## 单聊突然全部不回（同账号多实例）

Inbox 里大量轮次直接 `ignored`、零 agent token，reasoning 是
`pre-round: 本人已回复，跳过 agent session（证据: self 消息 …）`，但你本人并没有手动回复：
这通常是**同一个钉钉账号还有另一个消费方**（云端数字员工实例、另一台机器上的
cc-stand）先回了。DWS 历史消息不带发送来源实例标识，本机无法把它与你本人的手动回复
区分开。

处理：关掉 pre-round 闸、保留发送前防重复，轮次就会照常进 Inbox 并留下真实 decision：

```bash
cc-stand subs edit <id> -skip-pre-round-if-owner-replied false
```

完整语义与取舍见 [`../owner-reply-skip-design.md`](../owner-reply-skip-design.md)。

## 自聊已读后收不到消息

自聊发出后可能直接显示已读，不出现在 DWS 未读会话列表。cc-stand 为自聊保留优先扫描位，
在全账号历史补偿之前按会话游标读取新消息，因此已读状态不影响采集。
同一会话两次扫描至少间隔一分钟；轮询耗时、DWS 限流和失败退避仍会增加延迟。

如果消息已进入本地记录，但没有处理轮次，检查自聊订阅是否启用，触发范围是否为 `all` 或
`me`，以及是否配置了未命中的关键词。`none` 只同步消息，不唤醒 Agent。
已处理过的消息继续按 message ID 去重，不会因优先扫描而重新执行。
采集顺序和游标约束见 [`../poll-cursor-design.md`](../poll-cursor-design.md)。

## DWS 未安装或未登录

```bash
dws version --format json
dws auth status --format json
cc-stand dws status
```

未安装时按 WebUI 或 npx 启动器提示安装官方 DWS CLI；未登录时运行 `dws auth login`。
不要手工复制 token。如果终端已登录但 launchd 中未登录，在同一个终端执行 `make restart`，
让 LaunchAgent 重新获得 DWS 路径和渠道环境。

Windows 发布产物内嵌固定版本的官方 DWS。WebUI“一键安装”由 cc-stand 后台把内嵌
`dws.exe` 写入配置路径（默认 `~/.local/bin/dws.exe`）：先校验 SHA256 与版本，再原子替换；
失败保留旧版本。它不执行 PowerShell、不下载，因此不受 ConstrainedLanguage 影响；但落盘的
`dws.exe` 仍须被企业 AppLocker/WDAC/EDR 允许执行，被阻止时请联系 IT，不要修改执行策略或
注册表绕过。页面会显示 installing/success/failed、实际版本与路径，成功后回到 WebUI 点击
“重新检测”。macOS 和 Linux 继续使用官方 `install.sh`。

开发构建或未内嵌的产物会明确报“未内嵌 Windows DWS”；请改用 Windows 发布产物，不要手工
复制 DWS token 或认证目录。

cc-stand 最低要求 DWS `1.0.55`。版本过低时 WebUI 会明确显示版本问题；点击「一键升级并修复」会
升级官方实二进制，同时保留 `~/.local/bin/dws` wrapper 和运行中后台进程继承的认证环境。完成后
cc-stand 会刷新缓存与 profile、重启 daemon，并复检人员搜索和消息拉取。升级过程不复制或改写
DWS token；若复检失败，按页面错误检查安装器网络和 cc-stand 日志。

## 公共账号能拉到消息，但 @ 后不响应

公共账号可能无法调用 DWS 的本人通讯录接口，但消息读取和发送仍然可用。`PUBLIC-ACCOUNT`
是占位值，不能代替本账号的 `openDingTalkId`。`doctor` 的 `dws.authorization.profile_count`
表示组织数，`dws.identity_count` 表示已确认身份数；`identity_profiles` 会说明每个组织是否
就绪，以及使用了 DWS、单聊自动识别或人工保存的身份。二者不同不等于没有登录。

v2.6.1 还存在一处组织标识传递错误，普通账号也可能受影响：状态显示身份就绪、消息能进
history，但真实入站没有 Inbox 轮次，日志提示 `self identity missing for DWS profile`。
修复后的版本会让主组织的扫描、触发和身份修复使用同一缓存，无需清空订阅组织或手改
`state.db`。已标记为处理过的旧消息不会自动重放，应使用一条新消息验证。

点击右上角「刷新连接」。cc-stand 会复用已保存的身份；没有缓存时，尝试从未读单聊自动
补全：需要至少两个不同单聊都包含双方发言，且只有一个共同参与者。群消息、只有收到的
消息、单个会话或冲突证据都不足以识别本人。没有未读单聊时无法依靠这条路径自动确认。

如果弹窗显示“账号身份待补全”，直接在弹窗选择对应组织并填写本账号的 `openDingTalkId`，
名称可选，公共账号无需工号。设置页「DWS 可用性」和首次引导页也有相同入口。保存成功后
立即用于真实消息触发，并在重启后保留；保存失败可以重试。同一次服务运行期间每个账号
只能成功保存一次，填错时重启服务后修改。不要填写来信人的标识或 `PUBLIC-ACCOUNT`。

身份还没有补全时，DWS 已验证的真实 `@我` 仍可触发默认 `others` 范围、含 `{me}` 的订阅，
继续遵守原审批/发送策略。普通文本 `@昵称` 不等同于平台确认的提及；自定义关键词、只读
订阅和仅本人触发的规则仍生效。本次不新增历史补发，验证时请使用一条新的真实 @。

## 集团版 DWS 前台可用、launchd 返回 CHANNEL_NOT_AUTHORIZED

先确认 `dws version` 的 edition 为 `ali`，并核对前台与后台实际调用的副本和环境。
登录态正常不代表后台调用已经获得集团版可信应用接入许可。若同一查询在可信应用会话
正常、launchd 中返回 `CHANNEL_NOT_AUTHORIZED`，应核对集团版的可信应用、可信设备与
渠道接入要求，不重复个人授权或扩大超时，不复制认证文件，也不强行跳过配置校验。

可使用独立临时 data-dir、不启动 daemon 的前台实例对照身份查询，验证后关闭临时实例。
需要先恢复使用时，经用户确认后执行 `make stop`，再从已验证可用的可信应用会话运行
已安装二进制的 `server --start-daemon`，继续使用原配置和 data-dir。前台方式依赖该
会话，不能再宣称具备 launchd 登录自启；长期后台运行仍需完成对应集团版接入要求。

## DWS 行为授权不足

### 单聊提示网关超时，但日志是 ID 格式错误

若 DWS 返回 `current_d_openDingTalkId`、`execution_started=false` 和退出码 3，
实际是单聊身份参数被本地校验拒绝。旧版本把命令中的 `--timeout` 误识别为网关超时。
修复版会显示身份不兼容，不自动改绑或重试。不要猜测或转换 openDingTalkId，也不要
删除订阅重建丢失历史。先用官方 get-self 与同组织精确通讯录确认本人 userId 和 openId，
并验证正确标识可读。若手工本人身份和自订阅都缺少 userId，先通过身份补全入口保留
旧 openId、补写已验证的 userId；按每次服务运行仅可补全一次的规则正常重启，再保存
正确 openId。现有自订阅会按同组织 userId 更新，保留 ID 与历史。操作前备份配置；
不能确认账号时停止。重复登录或放大超时不会修复 ID 格式问题。

全局设置「DWS 可用性」保留原有 DWS 登录/重新登录状态行，并在下方展示 DWS profile。每行显示
真实组织名、账号名、exact selector、Current/Primary 和失效状态；这里不检测或显示“已授权”、
“待处理”和具体 scope。

active profile 可以点击「一键授权」。页面会先说明：cc-stand 不预先检测具体 scope，DWS 将按当前
服务端推荐计划授予该 profile 的全部长期能力；这可能读取、创建或修改相关业务数据。阅读免责声明、
确认组织和账号后才能执行。建议持续监控并合理约束 Agent 行为。健康检查、刷新页面和 daemon 轮询
都不会授权。

每个 profile 也可以单独删除。删除只清除该账号的本地 DWS 登录态，不删除 cc-stand 本地消息；仍被
订阅引用时必须先迁移或删除订阅。后端始终使用 exact `--profile`，不会执行退出全部账号的 logout。
新增或重新登录 profile 继续使用上方现有 DWS 登录入口。

DWS v1.0.56 和 v1.0.57 的公开 dry-run 仍无法返回只读授权计划，因此一次授权成功不代表系统已证明
“全部授权”。业务命令再次报告 `PAT_*_NO_PERMISSION` 时，回到对应 profile 重新授权或检查组织策略、
应用权限和 `DINGTALK_DWS_AGENTCODE`。

业务命令出现 `exit=4` 时，cc-stand 会显示可操作的授权提示，但不会记录 DWS 原始 stderr、token、
cookie、client secret、私聊正文或 flow ID。

## Agent 不可用

确认所选 Agent CLI 已安装、完成自身登录并位于 server 进程的 PATH：

```bash
command -v claude
command -v codex
command -v dsh
command -v qodercli
command -v hermes
command -v opencode
command -v openclaw
command -v pi
cc-stand doctor
```

切换 Agent 后，新 session 会按新类型创建；不要用 Claude Code 的 session ID 恢复 Codex，反之亦然。

### Pi 无法启动或恢复

先运行 `pi --version` 并确认 provider 认证可用。server 由桌面 App 或 launchd 启动时，
交互 shell 的 PATH 不一定生效，可在 Agent 配置中设置绝对 `options.cli_path`。
Node.js 版本需满足所选 Pi 版本要求；Pi 1.5.0 要求 22.19.0 或更新版本。

恢复失败时核对原会话的绝对 cwd 和 `session_root`，不要改用默认 Pi store 或猜测 transcript
路径。cc-stand 会拒绝目录不符、身份损坏或存在歧义的历史，且不会自动重放已经投递的任务。
终端续聊与 daemon 不要同时写入同一 Pi 会话。详细配置见 [Pi](pi.md)。

### Codex 恢复会话时报 token too long

`message not delivered to agent: bufio.Scanner: token too long` 中的 token 指一条待解析数据。
如果 Codex 旧会话包含较多工具结果或截图，恢复时回传的整份历史可能超过旧版 cc-stand 的
10 MiB 单条消息上限，导致新消息尚未投递就失败。旧版读取执行中的大工具结果也会受此影响。

包含此修复的 cc-stand 在恢复时固定使用 `excludeTurns: true`，保留原会话上下文，省略
回传的历史轮次，无需配置 YAML。更新后从失败条目的重跑入口继续，不需要删除会话历史。
实时工具展示数据也改为流式读取：大字段只保留有界预览，并显示「展示内容过大，后续已省略」，
继续接收工具状态、最终回复和完成通知。省略展示不删除 Codex 的工具结果或会话上下文。
若更新后仍报连接读取错误，应检查具体错误与运行版本；不能据此认定模型额度不足，
也不要通过反复重跑来确认有副作用任务的执行结果。

### DeepSeek Harness 启动或模型设置失败

先检查 `options.dsh_bin` 指向的 CLI、server PATH 中的 Node（要求 24.9.0+）以及实际 `DSH_HOME`。
在同一原生状态目录确认 dsh 自身能认证和运行；不要读取或复制 `.credentials.yaml` 到 cc-stand。
managed credentials 优先于 `DEEPSEEK_API_KEY`，只更换环境 key 不会覆盖已有原生凭据。
模型下拉为空时，查看日志中 `deepseek: ACP model discovery failed` 的 `error` 字段；它只保留
本地操作、超时/取消、协议错误码等安全摘要，不记录 provider 原始错误、认证内容或私有路径。

模型留空使用原生选择；显式值必须与本次 ACP 目录的完整 value 逐字一致，例如 JSON 数组形状的
字符串不是 API 模型名。`set model` 阶段失败表示本次 prompt 尚未投递，先修正目录或配置，不切换
到 legacy 方法。关闭恢复的异常需要核对原生 session 和 CLI 版本，不删除历史或自动重放任务。

上游为 developer preview，目前只有 0.1.5-rc.1 的隔离元数据证据，真实模型 L2 未完成。
升级需重新验证；握手成功不能证明 Proxy、Execution 或跨轮记忆可用。详见[配置](configuration.md#deepseek-harness)。

### Hermes ACP 恢复失败

当前入口是 `hermes acp`。如果恢复时报 `agent returned null from session/load`，cc-stand 已停止
本次调用，任务没有继续投递。先确认 Hermes 原生配置和会话是否可恢复。
Hermes v0.20.0 的命名 custom provider 存在已报告的
[恢复凭据丢失问题](https://github.com/NousResearch/hermes-agent/issues/101130)：保存的 session
可能只记下 `custom`，关闭恢复时找不到原命名 provider 的 inline credential。
本机隔离回放已验证 Hermes 原生单一 custom endpoint 配置能恢复；可在 Hermes 自己的配置中使用
这种配置形态，或等待并验证上游修复。不要把 API key 写入 cc-stand prompt、日志或 context file。
旧 `hermes -z` 的 ID 不再作为 ACP 会话续接；订阅 memory 与消息历史仍保留。

### OpenClaw ACP 无法创建会话

CLI 与已运行的 Gateway 都需要正式版 2026.9.2+。只升级 CLI 不足以获得 Gateway 的 sessions.create
和 cwd 能力。确认 OpenClaw 自身能连接选定 Gateway，再检查 `options.openclaw_bin`、原生 profile
和工作目录权限。目录不匹配或 session 缺失会在投递 prompt 前报错，不自动改用默认 workspace。
cc-stand 不负责启动、升级或停止已有 Gateway。

### ACP 工具缺少 cc-stand 环境

已有 OpenClaw Gateway 不会继承新启动 ACP client 的 `CC_STAND_*`。Proxy 保留命令示例里的
`--context-file` 即可；完整环境绑定存在时可以省略。文件只提供当前订阅调用快照，不能手工取出其中
的 capability。提示“没有活动轮次”就等待下一次触发；提示环境不完整则修复启动环境，不通过文件
覆盖残留身份。Execution 按每次任务给出的 `progress --session-id ...` 示例报告进度。

### ACP 初始化重试与执行恢复

若执行中出现 `session/prompt: connection closed (ACP code -32603)`，这条错误本身只能说明
连接已关闭，不能单凭提示认定登录或模型配置错误。先查同一时刻 cc-stand 日志：若有
`acp: notification backlog closed connection` 和 `reason=notification_queue_overflow`，说明
本地输出消费落后，SDK 队列溢出；应检查大量历史查询、磁盘写入和并发负载。
当前实现将文本快照刷新控制在每秒一次，纯显示片段按短窗口合并保存，工具和结束状态及时刷新。
没有该诊断时继续检查 Agent 子进程退出、provider 网络与启动配置，不盲目扩大队列或反复重放
可能已执行工具的原任务。排查无需删除历史或修改 SQLite 同步级别。

Cursor、DeepSeek、Hermes、OpenCode、OpenClaw、Qoder 共用有界恢复机制。初始化超时、断连或返回 ACP `-32603`
时，cc-stand 先回收失败 child，再等待 250 毫秒重试一次。每次初始化最多 45 秒，共两次。
认证、参数、方法、版本以及明确的本地配置错误直接失败。`-32603` 没有细节时显示“内部错误”，不会
被解释为超时。Runtime 会立即显示实际 Agent 名称和“正在重试（2/2）”。

已投递任务返回 ACP `session/prompt` 错误码 `500`，或未分类为断连、超时、取消的内部错误
`-32603` 时，bridge 每次随机等待 1～3 秒，在同一 Round 内最多额外恢复两次（共三次尝试）。
两种错误共用恢复额度，不因错误码改变或服务重启增加次数。先在原会话继续，连接失效时按原
session ID 恢复，并要求 Agent 根据已有工具结果完成剩余工作、不重复已完成操作。这里的 `500`
是 ACP 响应码，不代表 HTTP 500；`-32603` 也不代表已确认 HTTP 429。普通工具错误或模型文字
里的错误码不会触发恢复。持续限流或配额不足仍需检查 Agent 原生诊断和上游服务。

已有审批、发送和忽略结果继续生效；外部写入处于 `sending/unknown` 时停止自动恢复并要求核对。
原会话无法恢复时明确失败，不新建会话重放原任务。人工中断和被后继轮次取代后也不会继续恢复。
等待期间可以取消；新轮次、人工裁决和外部操作结果不明会阻止继续重试。Runtime 把错误码、
等待秒数和尝试序号作为系统状态展示；完成后显示结果，最终失败时显示实际尝试次数和最后一次
安全错误原因。这些提示不会进入思考、回复草稿或工具失败统计。

### guardian startup failed

macOS/Linux 优先通过 guardian 监管 Agent 子进程。若 guardian 启动失败，共享 ACP 会在确认
清理后最多尝试三次；仍不可用时，最后直接启动一次对应 Agent。Codex App Server 同样支持
直接启动兜底。两者会记录降级日志；共享 ACP 的控制台轨迹还会显示“启动监管不可用，正在
直接启动 Agent”，成功后标注当前没有独立进程监管。无需改配置或重发消息。

`阶段=ready，原因=timeout` 只说明未收到启动确认。系统执行检查可能在程序入口前阻塞
进程；有 PID 不等于 guardian 已开始执行。`errno=0` 不代表没有问题，`退出码=-1` 不能据此
判断退出信号。排查应结合该时刻的系统诊断，不把它解释为模型限流。

直接启动沿用原 Agent、工作目录、会话协议及取消/关闭机制。失去独立 guardian 后，server
被强制终止时不再保证自动清理所有 Agent 后代。清理未确认或用户已取消时不会再启动第二份
Agent；Agent 程序本身缺失、拒绝启动或 ACP 初始化失败，仍显示实际错误。

### Qoder ACP 初始化超时

如果看到 `acp: initialize ... context deadline exceeded`，说明 prompt 尚未投递，Qoder session
也尚未创建或恢复。新版 cc-stand 只有只读 `session/list` discovery 在中性目录 initialize；真正
承载 Proxy/Execution 的 child 从启动开始就使用真实 workspace，确保 Qoder shell/tool 不会落进
随机 `cc-stand-acp-*` 空目录。冷启动单次预算为 45 秒，并只在 initialize 阶段自动重启 child
重试一次。已投递 prompt 按上述 ACP 500 / 内部错误 -32603 的有界规则由 bridge 续接原会话。
目标 workspace 不能进入时会在投递前失败，而不是改到临时目录继续。仍然失败时先检查：

```bash
qodercli --version
qodercli status -o json
cc-stand doctor
```

如果任务中的 `pwd` 仍显示 `/private/var/.../T/cc-stand-qoder-acp-*`，说明运行的还是旧二进制；按
当前安装方式重建并正常重启，再从一个新 session 验证。不要重放可能已经执行过工具的旧 Inbox
条目来测试 cwd。

Runtime 中某个 Qoder External 只显示 `Empty conversation` 或 session ID 时，先确认后台进程是否有
读取 `~/.qoder/projects` 及目标 workspace 的权限。短标题补全是 best-effort；读取 transcript 失败
不会让 session 消失。历史 Proxy 的排除由 cc-stand 自己的 Inbox 事件归档兜底，不依赖放宽该目录
权限，也不建议为了标题给整个磁盘授权。

若日志还出现 `Cannot change directory`、`Unknown Error` 或 `possibly due to low max file descriptors`：

- 重新执行 `make restart`，新版 launchd wrapper 会把软文件描述符上限从 macOS 默认的 256 提高到
  65536，并设置 `DISABLE_AUTO_UPDATE=1`；
- workspace 位于 `~/Documents`、`~/Desktop` 等受保护目录时，后台 LaunchAgent 不会自动继承
  Terminal/Codex App 已获得的目录权限。到“系统设置 → 隐私与安全性”给实际安装的
  `~/.cc-stand/bin/cc-stand` 和 `command -v qodercli` 所指向的程序授予对应 Files and Folders 权限；
  系统不提供细粒度条目时再考虑 Full Disk Access。修改后必须 `make restart`；
- 不希望扩大后台权限时，改用 cc-stand Desktop，或从已获该目录权限的前台终端启动 server。

确认已登录、provider 网络和 workspace 权限正常后，使用当前安装方式正常重启 cc-stand（launchd 用 `make restart`，
Desktop 从托盘退出后重开），不要用 `pkill` 或删除 Qoder/cc-stand 数据目录。已经进入 `failed` 的
Inbox 条目不会因服务重启自动重跑；这是为了避免不确定地重复工具或外部动作，应在状态恢复后从
该条目的显式重跑入口重新执行。

## 消息未进入或重复

检查：

1. 订阅是否启用，source target 是否正确。
2. 群聊是否满足 @、关键词或 trigger scope。
3. `/api/daemon/status` 的最近 poll 是否推进。
4. 日志中是否有 DWS 权限、超时或 cursor 错误。
5. 自己发出的消息是否被出站回显过滤；不要把回显再次作为新任务处理。

四个 cursor 用途不同：`poll_cursor` 是处理进度，`sync_cursor` 是本地已见最大时间，
`profile_ingest_cursor` 是 profile 发现器 checkpoint，`conversation_scan_cursor` 是单会话
direct/history 的连续覆盖边界。较新的 `poll_cursor` 或 `sync_cursor` 不能证明中间没有缺口。
日志出现 `conversation scan ... boundary` 时，通常表示 `list-all`/unread 已发现较新消息，但
会话历史接口尚未返回同一消息 ID；系统会保留旧覆盖边界并退避重试。先检查 DWS 权限、限流和该
会话的 history/list-direct 返回，不要手工删除 cursor、SQLite state 或整个 data dir。

升级到带 `conversation_scan_cursor` 的版本不会自动回查升级前 24 小时历史：已有订阅从旧
`poll_cursor` 建立兼容基线，没有旧处理游标时才使用当前冷启动窗口。因此升级前已漏消息需要明确
的人工历史修复流程；不要通过删除状态触发不受控重放。

全新自动订阅是一个窄例外：若 unread 或 mentions 明确指出的消息早于冷启动窗口，首次会话扫描会
从该发现边界附近开始，以免丢掉已知消息；它不会继续扫描该边界以前的历史。

旧版 secondary 群若缺少 `source.profile`，cc-stand 会在唯一、确定的跨组织路由证据出现时自动
补全，并保留原订阅状态。若日志仍显示 `CrossOrgPermissionDenied`，先检查其他 active profile 的
登录与数据权限；超时、认证失败或多个 profile 均可访问时系统会保持原配置，避免猜错组织。

### 外部组织会话拉不到消息

会话页和左侧订阅列表出现【外部组织】标记，说明该会话归属另一个组织。这是 cc-stand 从 DWS 的
跨组织拒绝中学到的事实，授权成功后标记仍会保留。

授权完成后会话页仍会常驻一条提示：**外部组织对话订阅请注意数据安全**。因为轮询会持续把这些
会话的消息内容落到本地消息库并带入 agent 上下文，转述、执行和外发前请确认符合双方组织的数据
管理要求。

如果同时出现「缺少跨组织数据授权，该会话消息暂时拉不到」的提示条，说明 DWS 的跨组织数据授权
已过期或从未授予。点提示条上的「一键授权」即可，有效期可选 24 小时、7 天或永久。

授权前先看清范围和代价：

- 影响面不是一个聊天。DWS 的跨组织授权按 `targetOrgId=*` 下发，一次授权等于该钉钉账号对**所有**
  外部组织的 chat 数据读取权限，覆盖你已订阅、尚未订阅、以及之后新增的外部组织会话，而不是只放行
  当前打开的这一个。命令本身支持按单个组织收窄（`--target-org-id`），但 cc-stand 目前无法从消息或
  会话数据里可靠地拿到对端组织 ID（`dws contact` 查的是本组织通讯录，外部联系人不在其中），
  所以只能用全量形式。
- 权限只读。授权维度是 `scope=chat.data:cross-org`、`grantCategory=data`，只授予 chat 数据读取，
  不包含发送、撤回、群管理，这些动作仍走各自的授权与 cc-stand 的发送策略。
- 授权后会持续拉取。后台轮询会把这些外部组织会话的消息内容落到本地
  `state.db`，并作为上下文交给 agent 处理。外部组织的聊天内容可能属于对方企业数据，请自行确认
  这样处理符合双方组织的数据管理要求。
- 仍有二次确认与审计。DWS 会在钉钉宿主应用弹出授权确认，模型无法静默绕过；同时 DWS 访问企业
  数据的前提是企业管理员已在开发者平台开启 CLI 访问，访问过程经认证与审计。
- 回滚方式有限。`dws` 没有列举或撤销已有授权的子命令，因此**到期自动失效是唯一的自助回滚**：
  优先选 24 小时，别用永久。`dws auth logout` 只删本地账号凭据，不等于撤销授权。

授权提交后先看钉钉客户端：DWS 可能要求在宿主应用里二次确认，命令返回成功并不等于授权已经生效。
确认完成后，隔离期间跳过的消息由会话扫描重放补齐——每个账号每轮只扫一个会话，因此同时被隔离的
会话较多时要等几轮轮询才补完，不是一次就补齐。如果一直补不上，说明授权还没真正生效，该会话会被
重新隔离并再次显示这条提示条。

这类问题只暂停该会话自己的拉取：同一账号的其他订阅照常轮询，全局补偿游标也继续推进。等价的
命令行兜底是 `dws chat data-auth cross-org --all --grant-type timed --ttl 24h --format json`；
若授权后仍失败，检查该组织账号的登录态和组织侧的数据权限策略。

也可以点顶部的「刷新连接」（状态 chip 或右侧刷新图标）：弹窗会对所有存在跨组织隔离的账号批量下发 24 小时授权，
并在完成后原地给出汇总（成功改绑数、已提交授权的账号、仍需手动处理的订阅）。命令成功只是
「已提交」——钉钉宿主可能弹出二次确认，按提示去钉钉客户端确认后，隔离期间跳过的消息会由
会话扫描自动补齐。

没有 profile 标记的旧版群订阅是另一回事：这类跨组织拒绝通常是 profile 路由错了，cc-stand 会先尝试
重新绑定归属账号，不会标成外部组织也不会推荐授权。若日志仍反复出现 `CrossOrgPermissionDenied`，
按上一节检查其他 active profile 的登录与数据权限。

## 草稿没有发送

先查看订阅的 `send_policy`：

- `approval`：所有回复等待人工批准。
- `auto`：普通 `reply` 直发，但 `reply --draft` 仍等待批准。
- `always`：两种 reply 都直发。

如果发送失败，item 不应被标记为 sent。检查 DWS 错误和 inbox 状态，不要让 execution Agent
直接调用 DWS send 绕过 bridge。

## Action Plan 或待办部分失败

先在 Web 计划卡查看每个 action 和待办的创建、背景备注、提醒子步骤：

- `failed` / `partial_failed` 表示 DWS 明确失败。点击“重试失败步骤”只继续失败步骤；已经创建的
  task ID 会保留，不会重新创建待办。
- “结果待核对”表示进程退出或 DWS 返回值无法证明动作是否执行。cc-stand 不会自动重试。先到钉钉
  核对实际结果；确认动作已经发生时选“已核对并继续”，确认没有发生时选“确认未执行后重试”。
- 待办成功确认回复依赖待办 action。待办失败或未知时，后续回复不会声称“已经设置”。

不要通过重新提交相同聊天请求、删除 `state.json` 或手动改 attempt 来碰运气。需要修改标题、时间或
执行人时，先整组忽略原计划，再让新 Round 提交新计划；保留原 task ID 便于审计和去重。

## 待办为什么堆积或没有自动完成

新版本只有两个待办创建入口：聊天明确要求“提醒”“加待办”“记到待办”；或必须本人接管的事项
有明确临近时限，或已核实不马上介入会很快造成重大或不可逆后果。普通交办、跟进、审批、关注和
行动承诺不再自动建待办；敏感、重要、“尽快”或语气强烈本身也不算紧急。非紧急风险不发本地通知，
也不依赖 WebUI Inbox；只有对方必须知道当前业务状态时才安全回复，否则保持沉默。如果升级后仍持续
出现大量新待办，先确认运行中的 server 已
更新并重启，再检查触发消息是否包含明确待办意图或真正的紧急证据。

紧急接管待办会先查询开放任务避免重复，使用本人和优先级 40；截止时间只来自消息或已核实上下文，
不会自动补“31 分钟后”。订阅是 `approval` 时，紧急待办仍会等待整组批准，不会绕过发送策略。
`auto` 默认直接执行，但需要人工复核时仍可能形成草稿；只有 `always` 保证不等待审批，而且它会对
该订阅的其他回复和动作一并取消审批。目前没有“只让紧急待办自动创建、其他动作仍审批”的独立开关。

待办不会因为到期、有人回复或标题相似就机械完成。只有后续上下文明确证明同一事项已完成、取消或
不再需要，并且 Proxy 能用只读查询唯一定位开放待办时，才会提交 `todo_done`；这避免误关同名或仍在
进行的任务。候选为零或多个时需要人工澄清，完成动作也可能因 `approval` 等待批准。

升级不会自动清理历史积压。建议先用 `cc-stand todo list --item-id <item_id> --status open` 或 Web
计划卡只读核对，再由本人明确选择要完成的任务；不要按相似标题、账龄或“看起来应该结束”直接批量
关闭。需要批量处理时，先导出标题、日期和状态供确认，确认范围后再执行可审计的完成动作。

## 批量恢复阻塞条目

如果某个对话不再推进，先在「动态」里按对话筛选，检查以下状态。

- **待核对**。平台可能已经执行了操作。先到消息平台核对，再逐条选择「确认已执行」或
  「确认未执行后重试」。前者会继续后续步骤，后者会立即重试，判断错误可能造成重复发送。
- **进行中**。显示「投递中」时先等待结果。长时间没有变化时检查 daemon 状态和日志，
  不要重复发送或用「全部忽略」清理。诊断接口 `GET /api/inbox/blocked` 可查看投递状态、账龄和建议操作。
- **失败**。先查看失败原因。有行动方案的条目可以重试失败步骤。点「多选」，只勾选明确失败的计划后，
  可以「重试所选」（`POST /api/inbox/batch-retry`）。未审批的计划不会重放。没有行动方案时可单条「重新处理」。
- 无须继续处理的草稿和明确失败项，可用「全部忽略」或「忽略所选」（`POST /api/inbox/batch-dismiss`）。
  确认前检查范围和数量。部分条目未处理时，按刷新后的状态逐条核对。

如果历史记录已经忽略，旧的投递回执仍会显示在「已处理」的详情里。
这些记录不会再增加待核对计数，详情也不会提供重试按钮。

## Agent 工具显示 implicit_turn 错误

Web 运行轨迹和 Agent 工具结果会显示脱敏后的稳定类别：

- `implicit_turn_context_missing`：当前已没有可用的订阅轮次，等待下一次消息触发；
- `implicit_turn_context_expired`：该工具调用所属轮次已经过期，不要在原轮次重复提交；
- `implicit_turn_forbidden`：当前轮次无权执行回复或动作；
- `implicit_turn_delivery_unknown`：动作可能已经发生，先到钉钉核对，禁止直接重试；
- `implicit_turn_service_unavailable` / `implicit_turn_protocol_error`：检查 server、配置和 CLI/server
  版本；
- `implicit_turn_request_invalid`：修正工具请求后重试；
- `implicit_turn_operation_failed`：先查看当前 Inbox / Action Plan 状态，再决定是否重试。

这些错误不会显示内部 item ID、capability、凭据或下游原始错误。排查时记录类别、时间和脱敏后的
操作类型即可，不要尝试从 state 或日志中复制内部标识。

## Dream 没有更新记忆

运行一次 dry-run，先看结构化 `status`：

```bash
cc-stand dream <subscription_id> --dry-run
```

- `no_op` 表示 cursor 后没有新消息，不是失败。
- `blocked_capability` 表示当前订阅的 Agent/后端不支持隔离的 output-only memory session；不会自动降级写文件。
- Codex 订阅先运行 `codex login status` 检查本机 Codex 登录；Dream 不需要 Claude 登录。
- `rejected` 表示模型返回不符合完整文件和审计报告协议。
- `failed` 表示运行或持久化失败，查看该次 memory run 和脱敏日志。

失败或拒绝时 cursor 不推进，已有记忆保持不变。不要通过删除 `dreams/.state.json` 强制重跑；这会
破坏增量位置，严重时会触发 retained-message gap。后台会持久化失败类别、退避和熔断状态：临时错误
最多尝试三次，确定性/未知错误会停止，资源压力会暂停所有 Dream，冷却后仅在健康检查通过时恢复。
Linux 可使用 cgroup memory headroom 做启动前保护；其他平台不会伪造 host OOM 状态。若 cc-stand
进程本身被 OOM kill，日志和状态文件可能没有事后证据，应先检查系统日志和实际资源限制。需要回补时
应显式指定日期执行并先 dry-run。

Claude 日志提示旧 CLI 不支持 `--safe-mode` 时，Dream 会保留其余工具/MCP 隔离参数继续运行，但隔离
语义弱于新版本。升级 Claude CLI 并重启 cc-stand 即会重新探测；不要删除 Dream 状态或改重试次数。

## 多实例或数据目录锁

同一 data dir 只能有一个写进程。启动时报 `.lock` 或 owner PID 时，先使用对应管理方式停止旧进程：

- launchd：`make stop` 或 `make restart`
- 前台 server：正常结束该进程
- 桌面 App：从托盘退出由 App 管理的 sidecar

不要在旧进程仍存活时删除 `.lock`，也不要对 launchd 服务使用 `pkill`。

## 后端已更新但页面还是旧版

先强制刷新页面。仍不一致时检查当前安装方式，不要混用更新入口：

- `make start` / launchd：在仓库目录执行 `git pull && make restart`；
- Desktop：安装新版 Desktop；
- 独立发布二进制：在设置页重新“检查最新版本”后更新；
- 自定义 Web：同时替换自己管理的二进制和 Web 目录。

新版 server 会校验 managed Web 资源的版本和 commit。旧 `make start` 或旧 Desktop 只更新了二进制、
外部页面没有匹配标记时，会自动使用新二进制内嵌页面。可通过 `/api/version/check` 的
`runtime_owner`、`web_source`、`update_action` 和 `update_guidance` 查看后端实际判定；不要手工设置
`CC_STAND_RUNTIME_OWNER=standalone` 绕过更新归属。

## 用量统计排障

先确认使用 Codex App Server，且任务在升级后由本 cc-stand 发起；其他 Agent、Desktop IPC、
历史补录和账号账单不在范围。页面 30 秒刷新，手动刷新可更新当前 Tab；历史筛选选项有
5 分钟缓存。不要删除数据库或重跑真实业务来补计量。

```bash
cc-stand logs --config /path/to/config.yaml --source data --grep 'component=usage' --lines 300
# launchd 部署改用 --source launchd；直接前台启动请检查终端或实际重定向文件。
```

1. 查 `started` 确认采集 worker；通过只读 `/api/usage?view=summary` 的 `collection`
   看 received、pending、oldest_age_ms、failed、dropped、last_success。
2. received 不增长：检查任务类型/传输是否支持、是否有原生计量。未知字段不是零。
   pending 增长且 `deferred reason=business_busy`：等待业务写锁；不需要重跑模型。
3. failed 增长：检查 `deferred` 的错误分类（deadline/write_failed/store_closed），结合
   同时段 SQLite/磁盘日志排查；错误日志按分类限频，总次数看摘要。修复后应看到 recovered。
4. dropped 增长：summary 的 drop_overflow/expired/invalid/conflict/shutdown 区分容量、
   超龄、协议值、归属和退出缺口。该进程数字会在重启后清零，不会修复已少计的账本。
5. `terminal_committed` 表明该轮终态写入成功；按 run_ref、batch_id 和脱敏 turn_ref
   关联日志。若 API 有记录而页面无记录，检查时间、类型/实例、订阅筛选及浏览器请求错误。
6. cleanup 显示截止日期、删除数、批数、耗时与结果；失败保留剩余记录到下一轮。
   `stopped unflushed>0` 表示退出预算内未全部落盘。

slog 默认写 stderr。桌面模式的主要服务日志是 `<data-dir>/logs/server.err`，本版本
`cc-stand logs` 已纳入；stdout 是 server.log。launchd 日志为 `~/Library/Logs/cc-stand.log`。
命令只读取候选文件末尾最多 1 MiB，默认 120 行、最大 1000 行，不能代替完整历史搜索。
项目目前没有统一运行日志轮转；90 天清理仅清用量账本，**不会清日志或其他业务数据**。
用量日志以周期摘要和限频异常控制增长，仍需按实际部署监控日志文件大小。

## 日志与脱敏

- launchd：`make logs` 或 `~/Library/Logs/cc-stand.log`
- 运行中 server：`cc-stand logs`
- data dir：检查 `logs/`

提交 Issue 前移除 token、cookie、认证输出、私聊正文和内部业务数据。可以附带版本、平台、
脱敏后的错误、复现步骤、daemon/DWS 状态及相关时间范围。

## Windows 回复输入

在 Windows PowerShell 中，cc-stand 提示给 Agent 的 reply 命令只使用 Constrained Language
可执行的 `Join-Path`、`Set-Content` 和 `Start-Process` 等核心 cmdlet，不依赖受限的 .NET
临时文件 API。PowerShell 5.1 的 `Set-Content -Encoding UTF8` 可能写入 BOM，PowerShell 7 默认无
BOM；cc-stand 会在读取 stdin 时统一移除 BOM。手工输入时仍建议使用 UTF-8 文件；原生管道如果
发生有损转码，cc-stand 会拒绝该输入，避免误发乱码。GBK 等本地代码页字节也会被拒绝，不会被
静默替换为 `�` 后发送。

`CC_STAND_ALLOW_LOSSY_STDIN=1` 只适用于明确需要发送由问号组成的 ASCII 文本；不要用它绕过普通中文或其他 Unicode 文本的编码检查。

## DWS 状态以运行中的后端为准

使用 `cc-stand dws status --json` 或 WebUI 查看 DWS 状态。这两个入口查询运行中后端实际使用的上下文，因此是权威结果。

单独运行 `dws auth status` 可能检查另一个 profile 或 data directory，不能用它推翻后端报告的状态。

遇到 `CHANNEL_NOT_AUTHORIZED` 时，检查后台实际使用的渠道和应用身份。当前默认值为
`DWS_CHANNEL=7fc02261ecddc57e5e7d9a0616353407aea0b891`、
`DINGTALK_DWS_AGENTCODE=qwenwork`；后台环境中的非空值会覆盖代码默认值，
wrapper 也会保留传入值。只改 wrapper 可能无法修复后台。
launchd 部署需在终端设置正确的两个变量后执行 `make restart`，具体见
[DWS 登录态与 launchd 环境](../launchd.md#dws-登录态与-launchd-环境)。
修复后复测原先失败的接口并确认后台成功完成轮询；登录成功或发送成功不能单独证明消息拉取可用。

## Windows 健康检查

Windows 上可访问 `/api/health` 或规范路径 `/healthz`；两者都返回 JSON 健康状态。

## DWS 离线安装（发版自带二进制）

linux/amd64 与 darwin/arm64 的发布产物（npm 包、release 归档、桌面 App）内置了钉住版本的
官方 DWS 二进制。本机无 `dws` 或版本低于门禁时，npx 启动器、`cc-stand doctor` 与 daemon
启动会优先离线把内置二进制落盘到 `~/.local/bin/dws-official` 并安装现有 wrapper，无需访问
GitHub/Gitee（适用于无法外联的云端沙箱）。Windows 的 release 归档同样内嵌 `dws.exe`
（不安装 wrapper）；WebUI「一键安装」会把它直接落盘到配置的 `dws.exe` 路径，校验
SHA256 与版本后原子替换，失败保留旧版本。也可以手动触发：

```bash
cc-stand dws install-bundled
```

落盘前会校验内置二进制的 SHA256 与钉住值一致，落盘后复检版本达标才启用；达标的现有
`dws` 不会被覆盖，只会被提升为 `dws-official` 并备份为 `dws.before-cc-stand-wrapper`。
产物未内置二进制时（其他平台，或以 `CC_STAND_SKIP_BUNDLED_DWS=1` 构建）：unix 仍回退在线
安装与「一键升级并修复」；Windows 会明确报“未内嵌 Windows DWS”，请改用 Windows 发布产物。
钉住版本记录在 `internal/bundledws/pinned.json`，升级 DWS 门禁时同步更新。

## Agent 处理气泡重复显示指令和思考

旧版控制台在 Agent 只有思考、尚未输出文本或调用工具时，可能把同一条指令和思考显示两遍。
修复后，运行中的指令和事件统一展示一次；等待首个事件时仍显示指令，折叠与展开也不会重复添加。
若升级后仍出现重复，先刷新页面加载新 Web 资源，再核对后台记录，避免仅凭显示重复而重跑任务。

## Agent 聊天过程需要刷新页面才更新

如果刷新后能看到新工具步骤或回复，先区分页面同步与 Agent 执行：这说明后端已有快照，
不能据此判断 Qoder 或其他 Agent 没有输出。连续事件曾会反复取消尚未完成的快照刷新，
Inbox 历史较大时尤其明显；修复版会先显示当前读取的结果，再合并补取期间的新变化。
该机制适用于所有 Agent。贴底浏览时，连续文本即使沿用同一事件时间戳也会继续跟随；
主动上翻查看历史时保留滚动位置。

升级后刷新一次页面以加载新的 Web 资源，后续过程更新不应再依赖手动刷新。若顶部显示
“事件流连接已断开”，检查 `/api/events` 是否保持连接；若仍连接但内容不更新，检查
`/api/inbox?subscription_id=...` 的状态码和请求耗时。排查时记录版本、耗时和错误分类即可，
不要复制聊天正文或凭据。不要用“重跑”任务替代页面刷新，以免重复业务操作。

## 旧 Mission 消息无法忽略

旧版本的 `required cross-conversation work and cannot be ignored` 来自必需子任务限制。
Mission 记录协议移除了该限制，关联事项的消息可在 Inbox 正常忽略或中断。
升级会停止旧执行并收起未发送草稿。发送结果不确定的条目仍保留待核实；先确认真实送达情况，
不要通过重跑猜测是否已发送。归档事项只整理记录，不自动停止或撤回其消息。

若多个订阅同时显示“事项加载失败，点击重试”，且只在后台 Agent 执行期间出现，检查
`/api/missions` 是否返回 403。旧版控制面只识别 `Origin`，会误拒绝没有该请求头的浏览器同源
GET；修复版同时识别 GET 的 `Sec-Fetch-Site: same-origin`。更新后刷新页面，无需重跑消息或
修改订阅配置。没有关联事项时该栏自动隐藏，不应显示加载失败。

## 消息拉取长时间没有进展

先查看 `/healthz` 的 `poll`：`started_at` 是最近周期开始，`finished_at` 是最近结束，
`succeeded_at` 是最近至少一个消息 collector 成功的时间。没有可拉取的来源、失败或空转不会
刷新成功时间；部分来源失败时成功时间只代表有来源成功，并不代表全部来源正常。
`phase` 和 `phase_started_at` 用来判断卡在快照、缓存、拉取还是回显核对，`duration_ms`
记录上个完成周期耗时。健康信息由内存快照提供，状态写入阻塞时仍能读取。

需要区分锁等待、通道等待和正在运行的代码时，可以按需采样。启动 server 前配置已有的
`CC_STAND_OWNER_CONTROL_TOKEN`（至少 32 个字符），由本机请求携带同值的
`X-CC-Stand-Owner-Control` 请求头，向
`POST /api/diagnostics/profile?name=mutex&seconds=10` 发请求并将响应保存为 `mutex.pprof`。
`name` 支持 `mutex`、`block`、`goroutine`；前两种采样时间 1–30 秒，默认 10 秒，
`goroutine` 立即返回。使用 `go tool pprof` 查看文件。

采样默认关闭，全进程同一时刻只允许一个采样请求。客户端取消会关闭本次采样。mutex/block
文件是运行时累计样本，分析某个区间时比较两次采样。采样文件可能包含内部代码路径，应作为
本机诊断材料保管；不要在日志或问题描述中公开 owner token。

轮询请求正在执行时，重复的手动刷新和授权补拉会合并为一个后续周期。排队请求取消后不再
触发工作。每个周期由一个仍在等待的调用者执行；该执行者超时时，共享该周期的调用者会
收到同一次失败，可重新请求。空闲会话回收由 daemon 独立 worker 执行，忙碌会话跳过本轮，
不会在拉取新消息前等待会话 Close。

### 在终端继续 Agent 会话

设置页的「Agent 会话」显示任务名称、来源、Agent 和真实工作目录。点击「继续对话」可在运行 cc-stand 的 Mac 上打开 Terminal 并执行原生恢复命令。请通过 localhost 或本机回环地址访问；远程浏览器、Windows/Linux 暂不支持这个自动启动入口。

支持 Codex、Claude Code、Qoder、千问办公、OpenCode、Hermes 和 OpenClaw。正在执行、缺失原生会话 ID/工作目录、配置已变更或依赖自定义环境的会话会说明不可用原因。展开「详情」可查看完整 ID、工作目录和状态目录；状态目录不是 Agent 的工作目录。

千问办公通过 `cc-stand qwenwork resume` 启动原生 `qoderclicn`，复用该会话的集团凭据并按需续签。
运行时页与订阅详情可复制同一命令；完整参数和人工续聊注意事项见[千问办公](qwenwork.md#终端继续会话)。

“已请求打开终端”仅表示已启动终端，恢复结果以终端内 Agent 提示为准。该入口不转移会话所有权，也不阻止 daemon 后续使用原会话；长时间人工处理前请暂停相关订阅，避免同时续聊。

## 升级时提示消息迁移失败

首次升级会把原有 `messages/*.json` 导入 `state.db`。消息较多时启动需要更长时间和额外磁盘空间。
升级期间不要并行启动另一个服务，也不要手动移动或编辑正在导入的文件。

1. 先保留整个数据目录，确认所有使用该目录的 cc-stand 进程都已正常停止。请勿只复制运行中的
   `state.db`，尚未写回的提交可能在 `-wal` 文件中。
2. 空间不足时先从其他位置释放空间。旧文件损坏、清单变化或链接异常时，按错误中指出的文件名从可信备份恢复原文件。
   账号、会话身份或序号冲突时先核对订阅配置和原备份，不能按展示名合并，也不要靠删除出错的文件跳过校验。
3. 使用相同版本和相同数据目录重启。已提交的文件会复核摘要，未完成的继续导入。
   迁移成功后只使用新库。旧文件保留作备份，手动编辑它们不会改变当前历史。

升级前的数据库快照保存在数据目录的 `backups/before-message-archive-*/state.db`。
如确需回退，必须停服，先保全现状，再在单独目录核对快照、对应的旧消息文件、配置和版本。
切换后已有新消息、审批、投递或清理时，直接覆盖新库会丢失新事实并可能导致重复处理，优先修复现有库。
旧版本已经裁掉的消息只能尝试从仍有权限的平台历史补回。

## Agent 说历史只有一条，但页面有前文

`history` 默认查询最近 24 小时，最多展示 `--limit` 指定的条数。它先检查该范围是否有
完整扫描证据；缺口会触发只读补拉，总预算 20 秒、最多 4 页。补拉不会重跑旧消息。

- `complete`：按平台接口契约完成该查询范围的扫描，不代表整个会话历史。
- `partial`：仍有未确认覆盖的区间；超时、页数上限、分页未完成或平台读取失败都会明确提示。
  Agent 不能据此断言没有前文、附件或文档。
- 展示截断：仅展示范围内最近若干条，用 `--before` 查更早部分；时间参数为 Unix 秒，
  显式范围最多 30 天。更长历史分段查询。

消息时间和入库顺序可能不同，旧前文可以晚于新问题入库。本地已有消息、较新的 sync/poll
cursor 和页面展示都不能单独证明历史完整。旧数据首次查询没有覆盖证据时会尝试补拉。
如果用了 `--local-only`，查询只会读取本机已有的数据。JSONL 退出码 3 表示覆盖不全或输出被截断。
`cleanup_cutoff` 表示所查时段包含已清理的记录。此类缺口不会从平台重新导入。
游标失效时去掉 `--cursor`，保留原来的订阅和时间范围重新查询。
详见[查询和导出方法](configuration.md)及[历史覆盖设计](../history-coverage-design.md)。
