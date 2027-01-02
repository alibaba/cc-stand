# 入门指南

用一条钉钉单聊练习起草回复。先限定 Stand 能做什么，再核对草稿。**点「无需回复」就能结束练习，全程不用给对方发消息。**

## 准备环境

- 准备个人钉钉账号。cc-stand 通过钉钉官方命令行工具 DWS 接入，安装和登录都可以在控制台完成。
- 在本机安装并登录一个 Agent，例如 Codex 或 Claude Code。先在终端提一个简单问题，确认能正常回答。使用 Antigravity 时，先按[配置指南](./configuration.md#antigravity)检查 ACP 支持和登录状态。
- 使用 Skill 或 CLI 时，在 macOS、Linux 或 Windows 上安装带 npm 和 npx 的 [Node.js](https://nodejs.org/)。

## 最快启动

已在使用 cc-stand 4.0 时，直接打开控制台即可。**从 3.x 升级时，先停服并备份完整数据目录。** 旧版无法直接打开升级后的状态库，详见[升级与回滚指南](./deployment.md#更新与回滚)。

### Skill

在准备使用 Agent 的项目里运行下方命令，安装 [cc-stand 操作指南](https://github.com/alibaba/cc-stand/tree/main/skills/cc-stand)。

```bash
npx skills add alibaba/cc-stand --skill cc-stand
```

安装器会选择检测到的 Agent。如需指定 Codex 和 Claude Code，在命令末尾加 `--agent codex claude-code`。安装完成后，在同一项目打开新对话，用 Codex 的 `$cc-stand` 或 Claude Code 的 `/cc-stand` 提问，例如「帮我在本机配置 WebUI，给我访问链接，先不要启动后台」。

安装 Skill 只提供指南。若要更新已安装的指南，在项目里运行 `npx skills update cc-stand`。

### CLI

在终端中通过公网 npm 启动最新 4.x 版本。

```bash
npx cc-stand@4
```

若默认使用其他镜像，改用 `npx --registry=https://registry.npmjs.org/ cc-stand@4`。首次运行按提示下载对应平台的程序。默认同时启动控制台和后台服务（Daemon）。保持终端运行，浏览器未自动打开时访问[本机控制台](http://127.0.0.1:8420)。

### Desktop

[下载 macOS 通用版 4.0.0](https://github.com/alibaba/cc-stand/releases/download/v4.0.0/cc-stand-4.0.0-macos-universal.dmg)（[SHA-256](https://github.com/alibaba/cc-stand/releases/download/v4.0.0/cc-stand-4.0.0-macos-universal.dmg.sha256)）。Apple Silicon 和 Intel 使用同一个安装包。将 cc-stand 拖到「应用程序」后打开。此版本未通过 Apple 公证，如遇系统拦截，请使用 CLI。Windows 和 Linux 用户可选择上面的 CLI 或[独立程序](./getting-started.md#其他安装方式)。

### 先配置再启动（可选）

首次只想试一个单聊，可改用这条命令，先打开控制台。

```bash
npx --registry=https://registry.npmjs.org/ cc-stand@4 server --addr 127.0.0.1:8420 --open
```

点左侧对话列表上方的「新对话的默认规则」，分别打开「新私聊」和「新群聊」，关闭「自动建立对话」并各自保存。这只影响新对话。已有对话仍按各自的 CC 处理，可在列表里暂停不参与练习的对话。

### 确认所用的 Agent

打开左下角「全局设置 → Agent」。在「全局默认」里，将「消息处理」选为已登录的 Agent。列表里没有合适的配置时，点「＋ 新建 Agent」，选「Agent 类型」并保存，再回到「全局默认」选择它。

「任务执行」可以使用同一个 Agent。本次练习用输入框直接交办，无需设置「语义匹配」。

## 完成 DWS 登录

1. 打开「全局设置 → 服务与连接」，展开「钉钉 DWS」。未安装时点「一键安装」。
2. 点「登录」，用钉钉扫码或打开授权链接，核对账号和组织。已登录时直接检查当前账号。
3. 在同一页确认 **Daemon** 显示「运行中」。若显示「已停止」，点「启动」。

## 添加第一个对话

1. 首次使用时，在「动态」页保留默认工作方式，点引导区的 **＋**。已有对话时，点左侧「对话」旁的 **＋**。目标单聊已经在列表里，可直接打开。
2. 在「添加对话」里选「人」，输入姓名，点「搜索」。核对姓名和部门，选一位愿意配合练习的联系人。
3. 确认名称。只用本次练习的内容时，取消勾选「先读一遍最近的消息」，点「添加」。

### 设置 CC 边界

打开单聊右上角的 **CC**，点面板顶部的 Stand，编辑这段对话已有的接管 CC。

1. 确认对话未暂停，接管 CC 已启用。
2. 在「边界 → 动作」中只勾选「回复」。
3. 将「外发」设为 **「请求批准」**，点「保存」。返回 CC 列表，核对顶部 Stand 下方的「外发请求批准」。

一个对话可以有多条 CC。上述设置只作用于刚编辑的这一条。首次练习可选一段只有接管 CC 的单聊。

## 核对第一条草稿

在刚添加的单聊输入框里写下这句交代，点 **「交给 Stand」**。

> 请回复对方，明天 16:00 起，凭取件码到东门领取参展照片。先把回复草稿交给我批准。

这句交代只在控制台里可见。「直发」会把输入框里的原文发给对方。

1. **核对。** 查看草稿，例如「明天 16:00 起，凭取件码到东门领照片。」核对联系人、时间、地点和取件凭证。
2. **修改。** 点草稿正文，把「领照片」改成「领取参展照片」，点「保存修改」。保存后仍在等候批准。
3. **结束练习。** 点草稿旁的 **「无需回复」**，这条草稿就不会发出。若确实需要回复，点「批准发送」会通过已登录的钉钉账号发给对方。发出后可见「已发送」标记。

若只看到一条私下答复，检查交代中是否明确要求回复对方，以及接管 CC 是否允许「回复」。若出现整组行动方案，先逐项核对，点「批准并执行」会批准整组动作。

### 工作角色与风险偏好

首次引导中的「通用」和「适当」决定 Agent 的关注重点和谨慎程度。回复是否需要批准，由这段对话的「CC → 边界 → 外发」决定。

## 查看 Agent 执行过程

展开草稿下方的「处理过程」，查看执行记录。出现「参考」时可展开核对依据。需要补充条件时，趁 Stand 还在处理，在同一输入框补一句，再点「交给 Stand」。草稿已经生成时，直接点正文修改。

点消息时间旁的复制图标可复制正文。Agent 回复下方的「复制消息」会保留 Markdown 原文和所有代码块。只需要一段代码时，点代码块右上角的「复制代码块」，即可保留缩进和空行，去掉首尾的 Markdown 围栏。复制不会发送消息或批准草稿。

## 其他安装方式

下方命令只在本次安装时指定公网 npm，保留本机默认镜像设置。全局安装后可直接运行 `cc-stand`。

```bash
npm install -g cc-stand@4 --registry=https://registry.npmjs.org/
cc-stand
```

也可从 [GitHub Releases](https://github.com/alibaba/cc-stand/releases/latest) 下载与操作系统和处理器匹配的压缩包。解压后将可执行文件命名为 `cc-stand`，Windows 保留 `.exe` 扩展名。在该目录打开终端，macOS 和 Linux 运行 `./cc-stand`，Windows PowerShell 运行 `.\cc-stand.exe`。

### 用 Go 工具链从源码构建

在 macOS 或 Linux 上准备 Git、GNU Make、[Go 1.25 或更高版本](https://go.dev/dl/) 和 Node.js 24（含 npm）。下列命令构建 4.0.0 正式版和 Web 控制台，跳过内嵌 DWS，随后可在「服务与连接」里安装。

```bash
git clone --branch v4.0.0 --single-branch https://github.com/alibaba/cc-stand.git
cd cc-stand
make build CC_STAND_SKIP_BUNDLED_DWS=1
./cc-stand server --addr 127.0.0.1:8420 --open
```

此命令只启动控制台。保持终端运行，完成 Agent 和钉钉设置后，在「服务与连接」中启动 Daemon。

若要在仓库外使用命令行，可从仓库根目录安装到 `~/.cc-stand`，再把可执行文件目录加入当前终端的 `PATH`。

```bash
make install-runtime CC_STAND_SKIP_BUNDLED_DWS=1
export PATH="$HOME/.cc-stand/bin:$PATH"
cc-stand doctor
```

已配置好环境时，也可在仓库根目录直接用 Go 启动。

```bash
go run ./cmd/cc-stand init-config
go run ./cmd/cc-stand doctor
go run ./cmd/cc-stand server --addr 127.0.0.1:8420 --start-daemon --open
```

## 可用的 Agent

消息处理和任务执行可选 Antigravity、Claude Code、Codex、Cursor、DeepSeek Harness、Hermes、Kimi CLI、OpenClaw、OpenCode、[Pi](./pi.md)、Qoder、Qoder CN、Qwen Code、千问办公和 Trae CLI。各 Agent 的安装和认证方式见[配置指南](./configuration.md)，DeepSeek Harness 见[专门说明](./configuration.md#deepseek-harness)。

## DWS 命令与授权

终端能找到 `dws` 时，可检查登录状态。尚未登录时运行 `dws auth login`。

```bash
dws auth status --format json
```

凭据由官方工具管理，无需把令牌或 Cookie 写入 cc-stand 配置。若提示权限不足，在「全局设置 → 服务与连接 → 钉钉 DWS」核对账号。点「申请授权」后，先阅读风险说明和授权命令，再决定是否继续。

## 常用用户命令

直接使用仓库内的程序时，把 `cc-stand` 换成 `./cc-stand`。

```text
cc-stand init-config   生成默认 YAML 配置
cc-stand doctor        检查依赖和运行状态
cc-stand server        启动本地服务和控制台
cc-stand daemon        在后台持续处理消息，不打开控制台
cc-stand poll-once     执行一次轮询
cc-stand status        查看服务状态
cc-stand logs          查看最近日志
cc-stand tui           打开终端界面
```

### 查看、继续和分叉 Execution Session

运行 `cc-stand execution list` 查看执行会话。在已有任务的代理上下文中，将下列占位符替换为配置名、会话 ID 和任务内容。

```text
cc-stand execute --new --agent <配置名> --name <名称> "<任务>"
cc-stand execute --id <session_id> "<任务>"
cc-stand execute --fork <session_id> --name <名称> "<任务>"
```

## 遥测

开源版 npm 启动器不采集使用数据。选择云端模型时，相关消息仍可能发送至模型服务，使用前请核对数据处理要求。

## 下一步

- [和 Stand 单独聊聊](./stand-chat.md)
- [更正记忆与编辑工作指南](./configuration.md#更正记忆与编辑工作指南)
- [设置群聊中的触发条件](./group-mentions.md)
- [后台运行或桌面安装](./deployment.md)
- [排查 DWS 登录问题](./troubleshooting.md#dws-未安装或未登录) · [排查 Agent 启动问题](./troubleshooting.md#agent-不可用)
