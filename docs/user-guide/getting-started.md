# 入门指南

cc-stand 监听你选择的钉钉群聊和单聊，把相关消息转换成 Agent 任务，再生成符合发送策略的
回复草稿或回复。它服务个人账号工作流，不是需要添加到群里的公共机器人。

## 准备环境

- macOS、Linux 或 Windows。
- 一个可登录的钉钉账号。
- DWS CLI；npx 启动器可以按需引导安装（发布产物内置钉住版本的官方 DWS 二进制，无外网时离线落盘），登录与 token 管理由官方 `dws auth` 命令负责。
- 至少一个可用的 Agent：Antigravity、Claude Code、Codex、Cursor、DeepSeek Harness、Hermes、Loop.at、OpenClaw、OpenCode、Pi、Qoder 或千问办公；需要本地 CLI
  的类型必须安装并完成对应原生认证。这些 Agent 都可配置为 subscription proxy 或 execution；千问办公的
  集团登录见[千问办公](./qwenwork.md)，Pi 的安装与私有会话目录见 [Pi](./pi.md)，
  Antigravity 需先用 `agy acp --login` 登录，详见[配置](./configuration.md#antigravity)。
  DeepSeek 的安装、凭据和 preview 限制见[配置](./configuration.md#deepseek-harness)，具体
  transport 和续接能力见[配置指南](./configuration.md)。

不要把 DWS token、cookie 或 Agent API key 写进 `config.yaml`、日志或 Prompt。

## 最快启动

普通用户可直接通过 Ali NPM 启动：

```bash
npx --registry=https://registry.anpm.alibaba-inc.com @ali/cc-stand
```

如果已经全局配置 Ali NPM registry，可使用：

```bash
npx @ali/cc-stand
```

从源码运行时：

```bash
go run ./cmd/cc-stand init-config
go run ./cmd/cc-stand doctor
go run ./cmd/cc-stand server --start-daemon --open
```

不带子命令运行已构建的 `cc-stand`，也会启动本地 WebUI 和 daemon。

## 匿名使用统计

npx 启动器默认发送最小化的安装、更新和启动成功事件，帮助维护者判断版本覆盖和活跃趋势。
首次需要发送时，它会在 cc-stand 数据目录创建一个权限为 `0600` 的随机安装 ID；上传的
`client_id` 只是这个随机值的 SHA-256 摘要。埋点不读取或上传员工身份、用户名、主机名、
原始安装 ID、数据目录路径、DWS 凭据或消息内容。

如需关闭，在安装或启动前设置：

```bash
export CC_STAND_TELEMETRY=0
```

关闭后不会发送埋点，也不会创建或修改匿名 ID 与首次启动标记。要重置匿名设备标识，可停止
cc-stand 后删除数据目录中的 `telemetry-installation-id`；下一次允许埋点时会生成新标识。
这不会重置首次/重复启动分类。若确实需要同时重置该分类，再删除独立的
`telemetry-launcher-started`；删除这两个文件只影响匿名统计状态，不影响业务配置、DWS 登录或消息数据。

## 完成 DWS 登录

在 WebUI 的设置页查看 DWS 状态并按提示登录，也可在终端使用：

```bash
dws auth status --format json
dws auth login
```

登录由 DWS 自己保存。cc-stand 只调用配置的 `dws` 二进制，不复制或迁移凭据。
登录后运行 `cc-stand doctor`，确认 server、daemon 和 DWS 状态。再在全局设置「DWS 可用性」查看
DWS profile：每个 active profile 都有独立的「一键授权」入口。页面不检测或展示具体 scope；阅读
风险说明、核对实际执行命令并确认后，DWS 才会授权当前服务端推荐的长期能力。健康检查不会静默授权。

## 添加第一个订阅

1. 当 WebUI 还没有订阅时，先在首页选择 Agent 的工作角色和风险偏好。第一次使用建议保留
   “通用 + 适当”；它会保存成全局默认，之后可在设置页查看和编辑。
2. 点击“添加订阅”，选择一个确实需要处理的单聊或群聊。
3. 新订阅保持 `send_policy: approval`，先观察几轮草稿。Prompt 的风险偏好只决定 Agent 如何
   判断和确认，不会替代消息发送策略。
4. 为群聊设置明确的 @ 或关键词触发范围，避免处理所有噪声。
5. 选择 subscription proxy 和 execution Agent；execution Agent 只能返回结果，不能直接发送消息。
6. 用一条低风险消息验证摄取、Agent 执行、草稿和审批链路。

引导页只要求做两个容易理解的选择，不要求编写 Prompt。角色可选通用、运营、HR、研发、需求交接，风险可选
放行、适当、保守；三档风险都不能覆盖付款、合同签署等固定最终提交边界。需要微调时再进入设置页的
“Prompt 工作台”。角色/风险只负责载入一份起始 Markdown；右侧主要区域可以直接编辑这份全局内容，
也可以切换为 Markdown 渲染或最终原文。单个订阅不重复展示全局 Prompt；需要微调某个会话时，只在
订阅 inspector 填写简短的执行规则和回复规则，它们会随每个 turn 的 typed JSON 上下文传入。

## 查看 Agent 执行过程

输入框支持直接粘贴截图，也可点击“添加图片”选择文件。发送前可预览、删除，可不写文字
只提交图片；每次最多 6 张，每张不超过 10 MiB，支持 PNG、JPEG、GIF 和 WebP。
“给 Agent”把图片作为私有任务输入，默认只在控制台回答；忙时排队和“调整方向”都会保留图片。
“直发”把图片发送到订阅的聊天，目前 DWS 会显示为可下载的文件附件，图片和文字分别发送。
直发仍有短暂撤销窗口；若提示未全部完成，先核对原发送记录，避免重复提交整组图片。

Agent 返回的 Markdown 图片和 PNG/JPEG/GIF/WebP 文件链接会在「对你说」、运行记录和
执行结果中直接显示，点击图片可放大查看，按 Esc 关闭。支持图片 URL 和本机生成的图片；
本地图片每张不超过 20 MiB，相对路径以订阅 Proxy 的工作目录解析，Execution 的图片建议
返回绝对路径。编辑消息时仍显示完整 Markdown 原文。图片被删除或无法加载时，可点击
“重新加载图片”；查看图片本身不会发送钉钉消息。

在输入框点击“给 Agent”或按 Enter，空闲时直接显示准备/处理过程，不显示待发栏；
已有任务执行时，消息集中显示在输入框上方的待发栏，按顺序等待处理；正文点击后可展开，
翻看历史时队列仍保持可见。需要让某条消息立即影响当前任务时，点击它旁边的“调整方向”：消息会合入当前轮次，原排队任务不再单独执行。
如果点击时消息已开始或当前任务已结束，页面会提示状态已变化，原消息仍保留。
本人从 IM 发送的 `/cc-stand <指令>` 也遵循同一规则：忙时进入待发栏，可在控制台调整方向；
空闲时直接处理。普通 IM 消息和他人的命令文本不进入此待发栏，仍按订阅触发规则处理。
IM 指令独立执行时保留原有回复策略；调整方向后沿用当前轮次的回复方式。
忙时排队的消息开始执行后才显示该轮次的 Agent 处理气泡；HTTP 提交尚未返回时，忙碌订阅显示
“正在加入队列”，空闲订阅显示“准备中”。

钉钉消息触发处理轮次后也会立即显示 Agent 气泡：排队时显示“排队中”，开始处理且尚无输出时
显示“处理中，等待 Agent 输出”。初始化或恢复重试会以带时间的“系统进度”显示后端提示，
与 Agent 文本、工具调用区分；这些提示不会成为待发送的回复。失败即使没有正常输出也会保留
气泡和错误信息。自动入站最终无需回复且没有 Agent 产出时，气泡收起为原消息下的“无需回复”；
控制台主动请求保留处理反馈。只同步到历史、未触发处理的消息和普通直发不会生成 Agent 气泡。

订阅时间线中的 Agent 卡片会把可识别的 cc-stand 工具调用显示为“忽略本轮”“提交回复”
或“委托执行”等动作。点击工具行可查看和复制完整命令及返回结果；长路径在卡片内换行。
复杂的 shell 脚本仍显示普通命令详情。

Web Runtime 的会话列表和环境信息不汇总提示历史错误。工具调用失败可在具体事件中查看，
任务实际失败仍显示失败状态。

执行事件中的用量分为“输入”和“输出”：输入是提供给模型的内容，输出是模型返回的内容。
例如“输入 9.5 万 · 输出 1,077 token”表示 Agent 上报了约 9.5 万输入 token 和 1,077
输出 token。token 是模型计量文本的单位，不等同于字数；悬停可查看完整数字和解释。
某一项没有上报时显示“未提供”，不会当作 0；这些数字也不直接代表费用。

## 常用用户命令

```text
cc-stand init-config   生成默认 YAML 配置
cc-stand doctor        检查依赖和运行状态
cc-stand server        启动 API server 与 WebUI
cc-stand daemon        无 WebUI 的持续轮询模式
cc-stand poll-once     独立执行一次轮询
cc-stand logs          查看最近日志
```

运行中的 server 还提供 headless 控制命令：`tui`、`status`、`inbox`、`config`、
`agent`、`subs`、`schedule`、`search`、`dws` 和 `poll`。`reply`、`execute`、
`ignore`、`history`、`rich`、`notify` 等主要供 proxy Agent 和控制台调用。

## 查看、继续和分叉 Execution Session

WebUI 的 Runtime 页面和 `cc-stand tui` 的 Runtime 页会同时列出：

- `Managed`：已经由 cc-stand 管理的 Execution；
- `External`：已配置 Agent 在其工作目录中创建、当前可发现的 provider session；
  Claude Code、Codex、Hermes、OpenCode、OpenClaw 和 Qoder 可参与发现，实际结果取决于
  provider 的列表能力与当前安装。Loop.at 的远程 loop 缺少可靠的工作目录身份，只显示其
  Managed Execution。

Execution 列表不会混入 Proxy session。列表会展示 provider、最近任务、最近活动、
`running/idle/failed/unknown` 状态以及不能继续时的原因。命令行也可查看同一 catalog：

```bash
cc-stand execution list
```

Qoder 的 ACP title 为空、为通用空会话名或异常过长时，cc-stand 会在系统权限允许时用经过长度
限制的本地 transcript 摘要补全显示；不可读时保留 ACP 元数据。Managed 行始终使用创建 Execution
时保存的任务名。当前 Proxy id、bridge Inbox 历史中记录的 Proxy session，以及能够由版本化 Turn
Input 精确验证的历史 Proxy 都会被排除，不会作为 External Execution 出现。

Web Runtime 可直接在底部选择“继续”或“分叉”，分叉时填写新会话名；右上角“新建 Execution”
可选已配置 Agent、接收结果的 Proxy、名称与任务。分叉沿用来源 Agent 配置和工作目录，
默认不建 Git worktree。若多个 subscription Proxy 都能接收该 session 的结果，先选择本次的
接收方。TUI Runtime 用 `[` / `]` 选择 Proxy，按 `r` 输入继续要求，按 `f` 依次输入
分叉名称与任务。
两处操作都先进入 Proxy，再由 Proxy 调用 Execution；不会绕过发送策略直接回复钉钉。

命令行可以用 `cc-stand execute --new --agent <配置名> --name <名称> <任务>` 新建；
`--agent` 可省略，此时沿用订阅默认 Agent。从已有会话分叉时使用
`cc-stand execute --fork <session_id> --name <名称> <任务>`；外部会话可把
`session_id` 换成列表返回的 External catalog key。执行前不额外探活；provider 启动、恢复或分叉失败会
作为本轮 Execution 失败交给发起它的 Proxy。

外部 session 显示 `running` 时，应先在原 Agent 客户端完成或取消当前 turn 后刷新。
`unknown` 表示 provider 能恢复该 session，但不能可靠报告是否有 live writer；显式继续时会以
真实 resume/load 结果做最后校验。

## 下一步

- 需要修改 YAML：读 [配置指南](./configuration.md)。
- 需要后台常驻或桌面安装：读 [部署指南](./deployment.md)。
- 启动或消息处理异常：读 [故障排查](./troubleshooting.md)。
