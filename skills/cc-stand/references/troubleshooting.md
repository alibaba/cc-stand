# 故障排查

## 先分清安装、服务和登录问题

- 严格只读时，先用 `curl -fsS http://127.0.0.1:8420/healthz` 检查实际地址，再查看已运行的服务和脱敏日志。不要为诊断启动 Daemon 或轮询。npm 启动器即使只查版本也可能准备主程序或 DWS。若本机已有独立二进制，使用它查询状态。
- npm 安装报错时，用 `npm view cc-stand@4.0.0 version --registry=https://registry.npmjs.org/` 单独检查包。若包可见但脚本下载失败，检查 GitHub Release 的系统、架构与归档访问。若仍运行旧版本，检查命令路径、npm 前缀、服务管理器和已运行服务的构建戳。按[安装说明](install.md)修复，不修改全局 registry。
- 允许正常检查时，在与服务相同的配置和地址下按需执行下列命令。只提取必要字段，禁止回显私聊、组织与员工标识、凭据或认证原文。

```bash
cc-stand status --json
cc-stand daemon status --json
cc-stand dws status --json
cc-stand inbox list --open --metadata-only --json
```

`cc-stand doctor --json` 会确保默认配置存在，内置 DWS 且本机缺失或过旧时还可能安装官方程序。需要严格只读时跳过。报告分别说明服务、Daemon、DWS、Agent、待处理数量与实际数据目录。

## 3.x 升级失败、记忆未出现或旧程序无法启动

先停止重复启动，保留原目录和备份。核对进程归属、目录权限、磁盘空间和服务版本。旧 coordinator 记录可能阻止迁移。多个订阅共用工作目录、空白模板或同名文件会影响记忆复制。查看启动日志的迁移摘要，核对接管 CC 的工作子目录和原订阅目录。不要删除旧数据、手改 schema 或重置游标。恢复方法见[升级与回滚](install.md)。

## DWS 未安装、过旧或后端上下文不一致

cc-stand 最低要求 DWS `1.0.55`。运行中 server 正常时，以 `cc-stand dws status --json` 为准；单独 `dws auth status` 可能指向另一 profile 或 data dir。

无 server 时只做状态级检查：

```bash
dws version --format json
dws auth status --format json
```

修复顺序：

1. 在「全局设置 → 服务与连接 → 钉钉 DWS」核对安装、登录和目标组织。优先使用界面的「一键安装」，确认需要修复的范围。

2. 内置 DWS 可用时：

```bash
cc-stand dws install-bundled
```

3. 无内置产物时：

```bash
cc-stand dws install
cc-stand dws fix
```

linux/amd64、darwin/arm64 与 windows/amd64、windows/arm64 发布产物通常内置钉住版本。落盘前后都会校验哈希与版本；unix 未内置或显式跳过的构建回退在线安装，Windows 未内置会明确报错并需改用发布产物。不要复制已有 DWS token 或认证目录来“修复”。

Windows WebUI 一键安装从发布产物内嵌的官方 payload 落盘 `dws.exe`：校验 SHA256 与版本后原子替换，失败保留旧版本；不执行 PowerShell、不下载。落盘的 `dws.exe` 仍须被 AppLocker/WDAC/EDR 允许执行，被阻止时联系 IT，不要改执行策略/注册表绕过。页面会显示 installing/success/failed、实际版本与路径。开发构建若未内嵌会明确报错，请改用 Windows 发布产物。

## DWS 登录、profile 与行为授权

未登录时优先在 WebUI 登录。无头环境才使用持续终端的设备流：

```bash
dws auth login --device --no-browser
```

进程必须活到授权完成；短超时工具调用会导致浏览器已授权但 CLI 无进程接收结果。

当前授权中心按 active profile 展示真实组织、账号与 exact selector，不检测或列出具体 PAT scope。每个 profile 的「申请授权」会按 DWS 当前服务端推荐计划授予全部长期能力，可能产生真实业务读写权限；必须由用户核对 profile、风险说明与实际命令后确认。刷新、doctor、健康检查和 daemon 不会代替用户授权。

业务命令出现 `PAT_*_NO_PERMISSION` 或 DWS `exit=4`：

1. 确认错误对应的订阅 `source.profile`；
2. 回到该 exact profile 的申请授权，读取风险说明并由用户确认；
3. 若仍失败，检查组织策略、应用权限和运行时 `DINGTALK_DWS_AGENTCODE`；
4. 保留脱敏类别与时间，不记录 DWS 原始 stderr、flow ID 或凭据。

一次授权成功不等于 cc-stand 已证明“所有能力都授权”。DWS 业务命令再次报权限不足时，按具体 profile 重新核对。

删除 profile 前检查订阅引用。后端使用 exact `--profile`，只删除该账号登录态；不要用退出全部账号的命令代替。

`CrossOrgPermissionDenied` 不是普通登录成功即可解决。检查目标订阅的 `source.profile`、该 profile 的组织/数据权限、实际 agentCode 与授权有效期；不要自动替所有 profile 发起或续期跨组织授权。

## Agent 不可用或类型不匹配

```bash
cc-stand status --json
cc-stand doctor --json
```

`status.registered_agents` 是当前二进制实际注册类型；`doctor.agents[]` 按当前全局模板和订阅覆盖逐项检查。不要只看 `claude_ok`，该字段仅为兼容保留。

常见原因：

- server/launchd 的 PATH 与交互终端不同；在能找到 DWS 和 Agent CLI 的终端执行 `make restart`；
- Agent CLI 未完成自身登录；
- 显式 `hermes_bin` 在 PATH 外：若 adapter 构造成功，doctor 会正确标为可用；
- `run_as_user`：当前 operator 无法验证目标用户 PATH，doctor 会标为 unverified；
- Hermes 可用于消息处理和任务执行。确认 CLI 支持 `hermes acp`。Antigravity 要求 `agy acp`。语义判断单独核对 `semantic_matcher`，详见[配置参考](configuration.md)。
- 切换 Agent/model/workdir/Prompt 后手工恢复旧 session ID：runtime fingerprint 不兼容，应启动 fresh session。

## session Close 超时与 leaked processes

OpenCode 等 session Close 已有有界超时、升级终止与 leak registry。`cc-stand doctor --json` 和 `/api/status` 会显示 `leaked_processes`。

看到 leak 时：

1. 核对记录中的 Agent、PID、开始时间与原因，不展示命令中的秘密；
2. 先确认进程是否仍存活、是否属于当前 cc-stand；
3. 使用当前安装方式重启服务，让正常关闭流程再次执行；
4. 只有目标 PID 已被准确确认且正常管理路径无效时，才针对该单一进程处理。

不要使用 `pkill cc-stand` 或模糊进程名清理，尤其不要对 launchd 服务这样做。

## 消息未进入、漏消息或重复

先检查对话是否暂停、目标 CC 是否启用、Stand 和发送人是否正确，再核对规则、语义匹配与「动态 → 语义匹配」里的结果。多条 CC 可能独立命中。同一条 CC 同时选中两种方式时，规则命中会跳过模型。只需回看单个对话时用「拉取消息」，避免用全局「同步消息」做诊断。继续核对以下项目。

1. 订阅启用状态、`source.target`、`source.profile` 与 trigger；
2. daemon 最近一次 poll 与 DWS 权限/限流；
3. 对话历史接口是否能返回发现器已看到的消息 ID；
4. 出站回显是否被过滤；
5. blank profile 是否解析为唯一组织。

四个 cursor 互不替代：

- `poll_cursor`：已进入处理链路的位置；
- `sync_cursor`：本地已见最大消息时间；
- `profile_ingest_cursor`：profile 发现器 checkpoint；
- `conversation_scan_cursor`：单会话 direct/history 的连续覆盖边界。

较新的 poll/sync cursor 不能证明中间无缺口。日志出现 `conversation scan ... boundary` 时，系统会保留旧覆盖边界并退避重试；检查 DWS history/list-direct 权限、限流和分页，不要删除 cursor、SQLite 或 data dir。

升级到新 cursor 模型不会自动回查升级前的全部历史。已有订阅从兼容基线继续；升级前已漏消息需要明确、有界的人工回填方案，不能靠删状态触发不受控重放。

旧 secondary 群缺少 `source.profile` 时，只有唯一、确定的跨组织证据才会自动补全。超时、认证失败或多个 profile 都可访问时会 fail closed。空 profile fallback 失败会直接报错，blank-profile poll 无消息会告警，不再静默带病运行。

重复 subscription ID 或相同路由身份的订阅会在启动装载时被隔离/禁用，不应拖垮整个 server。检查配置中的 ID、source type、target 与 profile，修正冲突项后通过正常配置保存恢复；不要改 SQLite 路由索引。

超大 catch-up 窗口会分页排空。轮询长时间追赶时先观察 cursor 持续推进，不要因一轮未完成就重置。

## 草稿、Action Plan 与投递对账

先看 `send_policy`：

- `approval`：整份计划等待人工批准；
- `auto`：普通动作执行，强制草稿等待批准；
- `always`：两者都执行。

出站成功不再只凭 DWS exit 0，Bridge 还会使用 send-status 回执对账。状态处理：

- `failed` / `partial_failed`：DWS 明确失败，可重试失败步骤；已创建的 todo task ID 会复用，不重建主任务；
- `unknown`：结果无法证明，先到钉钉核对，再选择“已执行并继续”或“确认未执行后重试”；
- `sending`：可能在进程中断点，重启 daemon 后按恢复规则处理，不能直接重复提交；
- `draft`：尚未执行，可编辑回复或整组忽略。

发送层只对瞬态限流、网络抖动和暂时不可用做有界重试；确定业务拒绝立即失败。启用默认 UUID 幂等重放时，结果不明可用同 UUID 对账；自定义网关不保证 UUID 去重时关闭该配置，让 unknown 等待人工核对。

附件在 claim 与发送前核对路径和 SHA-256。审批期间文件消失或变化时失败是正确保护；恢复原文件不能自动证明应继续，重新核对计划后再操作。

不要重新发送相同聊天请求、编辑 attempt、删除 `state.json` 或让 execution Agent 直调 DWS。

## 待审核或失败状态仍在

在「动态」分别筛选待审核、待核对、失败、进行中或已处理。对话内点击同名状态可跳转到对应条目。

- 待审核草稿可以编辑、批准或忽略。保存修改后仍待审核。
- 失败时逐项核对执行结果。只重试已证明失败且仍需执行的部分，避免重复已成功的动作。
- 「全部忽略」处理当前范围内符合条件的草稿和明确失败项。核对确认框中的范围和数量后再执行。新到达的项目、待核对和进行中仍可能显示。
- `unknown` 与 `sending` 不要批量重试。先核对实际投递结果和 Daemon 恢复情况。

具体范围与单条操作见[工作台操作](workbench.md)。

## 待办堆积或没有自动完成

新策略只在明确提醒/加待办，或本人必须接管且有迫近重大风险时创建待办。普通交办、跟进、审批、关注、“尽快”或语气强烈不再自动创建。

若升级后仍持续新增噪声待办：

1. 确认实际运行 server 已升级并重启；
2. 检查触发文本是否明确要求待办，或确有已核实迫近期限/重大后果；
3. 查看 Action Plan，不要用 `always` 只为绕过单个待办审批；它会取消该订阅所有动作的审批；
4. 不要按标题、账龄或到期自动批量关闭。

完成待办必须有明确完成/取消/不再需要证据，并唯一定位开放任务。零个或多个候选都应澄清。升级不会自动清理旧积压；批量处理前先只读导出标题、日期和状态供本人确认。

## Agent 工具的 implicit_turn 错误

Web 轨迹和工具结果使用稳定脱敏类别：

- `implicit_turn_context_missing`：当前没有活动订阅轮次；
- `implicit_turn_context_expired`：原轮次已过期，不要重复提交；
- `implicit_turn_forbidden`：当前身份/轮次无权执行；
- `implicit_turn_delivery_unknown`：动作可能已发生，先到钉钉核对；
- `implicit_turn_service_unavailable` / `implicit_turn_protocol_error`：检查 server、配置与 CLI/server 版本；
- `implicit_turn_request_invalid`：修正请求；
- `implicit_turn_operation_failed`：先查看 Inbox / Action Plan 再决定是否重试。

排障只记录类别、时间和脱敏操作类型，不从 state 或日志复制内部 item/capability/凭据。

## init-memory 或 Dream 未完成

先查看已有结果和断点。维护命令会打开本地存储。需要手动运行时先停服、做好备份，避免两个写进程争用。

`init-memory` 返回 partial 时，已拉取分段已经落盘。保持完全相同的 `--since` 再次运行，从持久化断点续拉；不要删除 checkpoint、修改起点或重头导入。

Dream 先 dry-run 并读取结构化 status：

```bash
cc-stand dream --dry-run <subscription_id>
```

- `no_op`：cursor 后无新消息，不是失败；
- `blocked_capability`：当前 Agent 不支持隔离的 output-only memory session；
- `rejected`：模型输出未通过完整文件/审计协议；
- `failed`：Agent、存储或运行失败。

后三种不会推进 cursor、覆盖旧记忆或回退到 deterministic consolidation。临时错误有有限重试；确定性/未知错误会停止，失败预算、冷却和熔断跨重启保存。

Codex 订阅先检查 `codex login status`；Dream 复用 Codex 登录，不要求 Claude。旧 Claude CLI 不支持 `--safe-mode` 时会保留其他隔离参数继续，但隔离较弱；升级 CLI 并重启即可重新探测，不要删除 Dream 状态。

若进程被 OOM kill，本地日志可能没有事后证据；先查系统/cgroup 日志与真实限制。不要把无日志推断成 Dream 自己的确定失败。

## Inbox 常驻内存或历史查询异常

终态 Inbox 默认只在内存保留 7 天，旧条目仍在 SQLite，可按 ID、历史列表和操作请求按需复水。`/api/health` / `/healthz` 中的 `inbox_residency` 用于观察常驻规模与归档情况。

```yaml
runtime:
  inbox_terminal_retention: 168h
```

正值不得低于 10 分钟；`0` 使用默认值，负值关闭逐出。低于下限会在配置加载时拒绝，避免破坏出站回显保护。草稿、处理中和其他非终态不会被逐出。

历史条目从内存消失不是数据丢失。先用 UI/按 ID 查询验证 SQLite 回读；不要提高保留期或关闭逐出作为第一反应。

## Prompt/配置保存后不生效或冲突

Prompt source 保存不打断正在处理的 turn；新 Prompt 在下一轮按 fingerprint 切换。先运行：

```bash
cc-stand prompt show
cc-stand prompt preview --subscription <id>
```

确认改的是全局 source，还是每轮 `execution_rules` / `reply_rules`。不要把 `preview` 的固定系统模块写回 source。只改规则不会轮换 Proxy session，这是预期行为；下一轮会动态读取新规则。

WebUI 显示 HTTP 409 /「配置保存冲突」时，本地草稿会保留。让用户选择查看最新、采用最新，或明确用草稿覆盖最新；不要自动刷新丢草稿，也不要无限重试同一旧 ETag。

## 后端已更新但页面仍旧

先强制刷新，再按 runtime owner 使用正确更新方式：

- 源码和 launchd 部署先核对 GitHub 目标版本与本地修改，再用对应仓库的构建和重启脚本。
- Desktop：安装新版 Desktop；
- npm 或 npx 使用[公网安装命令](install.md)。独立程序核对 GitHub 对应版本。
- 自定义 Web：同步替换二进制与 Web 目录。

检查 `/api/version/check` 的 `runtime_owner`、`web_source`、`update_action`、`update_guidance`。managed Web 的 version/commit 不匹配时 server 会回退内嵌页面。不要伪造 runtime owner 或只替换后端文件。

## 端口与数据目录锁

```bash
curl -fsS http://127.0.0.1:8420/healthz
lsof -iTCP:8420 -sTCP:LISTEN
cc-stand config path
pgrep -x cc-stand
```

先确认原服务是否已在运行。只在确定数据目录空闲且需要换端口时，单独启动控制台。并行试用请按[安装说明](install.md)隔离配置、工作目录和数据。

```bash
cc-stand server --addr 127.0.0.1:8421
```

同一 data dir 只能有一个写进程。启动时报 `.lock` / owner PID 时，先按当前管理方式停止旧进程：

- launchd：`make stop` / `make restart`；
- Desktop：从托盘退出由 App 管理的 sidecar；
- 前台或 supervisor：正常停止对应实例。

仅在确认 owner 进程已不存在、且锁确属该 data dir 的残留时才删除精确锁文件。不要在旧进程存活时删锁，也不要对 launchd 使用 `pkill`。

## 日志与 Windows

日志入口：

```bash
cc-stand logs --lines 200
make logs
tail -n 200 ~/Library/Logs/cc-stand.log
tail -n 200 /tmp/cc-stand.log
```

`cc-stand logs` 的脱敏不是最终安全边界。提交 Issue 前再次移除私聊正文、token、cookie、认证输出、员工信息、API key、内部 item ID 和业务秘密。

Windows 回复 stdin 会接受 UTF-8，并移除 PowerShell 5.1 BOM；有损转码、GBK 字节或替换字符会被拒绝，避免误发乱码。`CC_STAND_ALLOW_LOSSY_STDIN=1` 只适用于明确要发送由问号组成的 ASCII 文本，不能用来绕过普通中文或 Unicode 检查。

Windows 健康入口 `/healthz` 与兼容 `/api/health` 都返回 JSON。

## 排障交付模板

```markdown
排查结论：

- 安装归属 / 版本：<owner, version, commit>
- server / daemon：<状态>
- DWS：<installed, profile, authenticated, version, self；不含凭据>
- Agent：<逐配置检查摘要>
- Inbox / 投递：<draft, failed, unknown, sending, residency>
- 关键问题：<一句话根因或最窄未决范围>

已执行或建议：

- <只列真实命令/操作及结果>

下一步：

- <登录/授权、批准、对账、重启或提供脱敏证据>
```
