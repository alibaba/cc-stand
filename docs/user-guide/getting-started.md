# 入门指南

用一条钉钉单聊消息试试 cc-stand。你会在本机打开控制台，接入一个 AI Agent，看到它为你拟好的回复。
**看到「待审批」就完成了这次练习**，无需向对方发送消息，也无需在群里添加机器人。

## 准备环境

- 在 macOS、Linux 或 Windows 上安装 [Node.js](https://nodejs.org/)（含 npm 和 npx）。
- 安装并登录一个受支持的 **AI Agent**，例如 Claude Code 或 Codex。确认它能独立回答一个简单问题。Antigravity 的 ACP 版本检查和登录方式见[配置指南](./configuration.md#antigravity)。
- 准备好**个人钉钉账号**。cc-stand 通过钉钉官方命令行工具 DWS 收发消息，启动后可按提示安装、登录。

## 最快启动

用 npx 启动，首次运行时按提示确认下载当前平台的预编译程序。

```bash
npx cc-stand
```

也可以全局安装，之后直接运行 `cc-stand`。

```bash
npm install -g cc-stand
cc-stand
```

如果 npm 提示找不到包，请从 [GitHub Releases](https://github.com/alibaba/cc-stand/releases/latest) 下载与你的系统和处理器匹配的压缩包。解压后将可执行文件重命名为 `cc-stand`（Windows 上保留 `.exe` 扩展名）。在该目录打开终端，macOS 和 Linux 运行 `./cc-stand`，Windows PowerShell 运行 `.\cc-stand.exe`。

不带参数运行会同时启动控制台和后台服务（daemon），按当前订阅设置处理消息。若想先检查配置，使用 `npx cc-stand server --addr 127.0.0.1:8420 --open`。

### 用 Go 工具链从源码构建

在 macOS 或 Linux 上准备 Git、GNU Make、[Go 1.25 或更高版本](https://go.dev/dl/) 和 Node.js 24（含 npm）。下面的构建命令会打包 Web 控制台并跳过内嵌 DWS，稍后可在设置中在线安装。

```bash
git clone https://github.com/alibaba/cc-stand.git
cd cc-stand
make build CC_STAND_SKIP_BUNDLED_DWS=1
./cc-stand server --addr 127.0.0.1:8420 --open
```

保持终端运行。如果浏览器未自动打开，请访问 `http://127.0.0.1:8420`。
这条启动命令只打开控制台。负责处理消息的后台进程（daemon）要等你在首页手动启动。

### 先配置再启动（可选）

启动 daemon 后，默认会为新私聊和群里 @ 你的消息自动创建订阅并开始处理，等你批准后再发出回复。
如果只想试一个会话，请先进入「设置 → 默认订阅」，关闭「私聊」和「群 @ 我」。这只影响新订阅，已有订阅仍按原配置运行。

### 确认所用的 Agent

打开「全局设置 → Agent」，确认「消息处理」「任务执行」和「语义匹配」三项全局默认配置。
消息处理负责理解消息和拟回复，任务执行按需接手任务，只返回结果，不能直接向钉钉发消息。
语义匹配只在需要按描述判断时调用。新建时它从消息处理复制初始模型，后续单独保存。
如果你只使用 Codex，可以分别把这三项对应的「Agent 类型」改为 Codex 并保存。

## 完成 DWS 登录

1. 打开「设置 → DWS 可用性」。如果提示未安装，点击「一键安装」，等待安装完成。
2. 点击「登录 DWS」，用钉钉扫码或打开授权链接，核对账号和组织后确认。已登录时直接核对当前账号。
3. 确认所用的 Agent 和默认订阅范围后，回到首页，若服务还未运行，点击「启动 daemon」。首次使用时，看到「设置工作方式，再创建第一个订阅」就可以继续了。如果侧栏已有目标会话，打开它核对发送策略即可。

如果仍显示「先让 cc-stand 连上钉钉」，按首页提示检查 daemon 和 [DWS 登录状态](./troubleshooting.md#dws-未安装或未登录)。
DWS 登录交给官方工具。请勿把 DWS token 或 cookie 写进配置，也不要在日志或提示词中放入 API Key 等凭据。

## 添加第一个订阅

订阅决定 cc-stand 跟进哪个会话、哪些消息会触发 Agent，以及谁来决定发送回复。

1. 在首页保留工作角色「通用」和风险偏好「适当」，点击「添加订阅」。修改过工作方式时，按钮会变为「保存并添加订阅」，新选择会成为全局默认。
2. 选择「搜人」，搜索一位愿意配合测试的同事，核对姓名和组织后选中对方。
3. 将「发送策略」保留为 **「请求批准」**（`send_policy: approval`）。若暂时不需要用聊天历史初始化记忆，取消勾选「创建后初始化记忆」。
4. 点击「创建订阅」。控制台会打开这位同事的会话，侧栏也会出现对应的订阅。确认「触发范围」为「他人」。

如果改用群聊，建议先设置「触发关键词」，例如 `{me}` 匹配群里 @ 你的消息。详见[订阅配置](./configuration.md#订阅配置)。

## 核对第一条草稿

请同事在刚才订阅的单聊里发来一个简单问题，例如「今天的评审时间定了吗？麻烦回复一下。」默认只处理他人发来的消息，自己在钉钉里发一句话通常不会触发这个流程。

1. 打开该订阅，找到**原消息**，核对发送人和问题。
2. 展开原消息下方的 **Agent 气泡**，查看处理进度。
3. 在「**待审批**」中找到这条回复，检查收件人、时间和措辞。需要修改时点击铅笔图标。

练习到这里就可以结束。只有一条回复时，点击「无需回复」即可放弃草稿。点击「发送」会将回复发到真实的钉钉会话。
如果还包含其他动作，请先逐项核对，「批准并执行」会批准整组动作。

如果看不到原消息，先检查[订阅和触发条件](./troubleshooting.md#消息未进入或重复)。如果原消息下方只显示「无需回复」，说明本轮没有生成待发草稿，可以换一个明确需要答复的问题。若处理失败，查看气泡中的报错并检查 [Agent 是否可用](./troubleshooting.md#agent-不可用)。

## 工作角色与风险偏好

风险偏好决定 Agent 何时需要先征求你的意见，发送策略单独控制回复是否需要批准。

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

在订阅时间线中，点击消息时间旁的复制图标可复制正文。Agent 回复下方的“复制消息”会保留
Markdown 原文，包含所有代码块。只需要一段代码时，点击该代码块右上角的“复制代码块”，
即可保留缩进和空行，去掉首尾的 Markdown 围栏。复制不会发送消息或批准草稿。

**在对话内点名。** 在单聊或群聊的输入框键入 `@`，从列表里选择关联的 Stand。同一个 Stand 有多条 CC 时，按工作目录和在办任务选一条。发送后，下一条默认仍交给对话的接管 Stand。继续找刚才的 Stand 时请再次点名。点名跳过自动触发条件，不改变接管关系。带收件人标签时不能直发，普通答复只在控制台显示。

**补充正在处理的任务。** 在控制台发送时，如果选中的 Stand 正在处理这条 CC 的任务，系统会尝试把消息和附件直接补充到该任务。规则匹配、语义匹配和手动交办的任务都支持补充。任务沿用原来的回复方式和审批策略，已经完成的外部操作不会撤销。

目标空闲时会直接开始新任务。接力任务、已收尾或正在等你审批的任务不接收补充，消息会另开一轮。消息仍在待发栏且显示“调整方向”时，可以点击重试。系统只会尝试加入原先选定的任务，不会转给其他 CC。

本人从 IM 发送的 `/cc-stand <指令>` 忙时进入待发栏，可在控制台手动调整方向；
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

## 其他安装方式

如果想在仓库外使用命令行，可在仓库根目录将程序和控制台资源安装到 `~/.cc-stand`，并在当前终端将程序目录加入 `PATH`。

```bash
make install-runtime CC_STAND_SKIP_BUNDLED_DWS=1
export PATH="$HOME/.cc-stand/bin:$PATH"
cc-stand doctor
```

不带子命令运行已构建的 `./cc-stand` 会同时启动控制台和 daemon。已完成配置后，也可以在仓库根目录直接用 Go 启动。

```bash
go run ./cmd/cc-stand init-config
go run ./cmd/cc-stand doctor
go run ./cmd/cc-stand server --addr 127.0.0.1:8420 --start-daemon --open
```

## 可用的 Agent

Antigravity、Claude Code、Codex、Cursor、DeepSeek Harness、Hermes、Kimi CLI、OpenClaw、OpenCode、Pi、Qoder、Qoder CN、Qwen Code、千问办公和 Trae CLI 都可用作订阅代理（Proxy）或执行代理（Execution）。需要本地 CLI 的类型，请先安装并完成对应的原生认证。

- [千问办公](./qwenwork.md)介绍集团登录。
- [Pi](./pi.md)介绍安装和私有会话目录。
- [DeepSeek Harness](./configuration.md#deepseek-harness)介绍安装、凭据和预览版限制。
- 各 Agent 的接入方式与会话续接能力见[配置指南](./configuration.md)。

## DWS 命令与授权

安装 DWS CLI 并确认终端能找到 `dws` 后，也可运行以下命令检查登录状态。若尚未登录，运行 `dws auth login`。

```bash
dws auth status --format json
```

登录和凭据由官方 `dws auth` 命令管理。cc-stand 只调用配置的 `dws` 二进制，不复制或迁移凭据。
登录后可在仓库根目录另开终端运行 `./cc-stand doctor`，确认 server、daemon 和 DWS 状态。

若遇到 [DWS 行为授权不足](./troubleshooting.md#dws-行为授权不足)，请到「设置 → DWS 可用性」查看 DWS profile。
每个活跃的 profile 都有独立的「一键授权」入口。页面不检测或展示具体 scope。阅读风险说明、核对账号及实际执行命令并确认后，DWS 才会授予当前服务端推荐的长期权限。健康检查不会静默授权。

## 遥测

cc-stand 公开版本不采集、不上报任何数据。npm 启动器的遥测钩子只提供本地空实现，不创建统计
ID、不写状态文件、不发起网络请求，也不会读取 DWS 凭据或消息内容。

## 常用用户命令

若尚未将程序目录加入 `PATH`，请在仓库根目录把下列命令中的 `cc-stand` 换成 `./cc-stand`。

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
  provider 的列表能力与当前安装。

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
