<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="./web/src/assets/brand/cc-stand-avatar-dark-128.png">
    <img src="./web/src/assets/brand/cc-stand-avatar-light-128.png" alt="cc-stand 钉钉个人数字替身工作台" width="88" height="88">
  </picture>
</p>

<p align="center">
  <a href="https://www.npmjs.com/package/cc-stand"><img src="https://img.shields.io/npm/v/cc-stand?logo=npm" alt="npm 版本"></a>
  <a href="https://github.com/alibaba/cc-stand/releases/latest"><img src="https://img.shields.io/github/v/release/alibaba/cc-stand" alt="GitHub 最新版本"></a>
  <a href="https://github.com/alibaba/cc-stand/actions/workflows/ci.yml"><img src="https://github.com/alibaba/cc-stand/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <a href="./LICENSE"><img src="https://img.shields.io/badge/License-Apache--2.0-blue.svg" alt="License"></a>
  <img src="https://img.shields.io/badge/Go-1.25+-00ADD8?logo=go&logoColor=white" alt="Go 1.25+">
</p>

<p align="center">
  <a href="https://alibaba.github.io/cc-stand/">官网</a> ·
  <a href="https://alibaba.github.io/cc-stand/#demo">体验演示</a> ·
  <a href="https://alibaba.github.io/cc-stand/docs/">文档</a> ·
  <a href="./README.en.md">English</a> · <strong>中文</strong>
</p>

# cc-stand · 钉钉个人数字替身工作台（无需群机器人）

cc-stand 是一款开源的钉钉（DingTalk）个人 AI 助手。它通过官方 DWS CLI 接入你的账号，让本机的 Claude Code、Codex、Qoder 等 Agent 跟进单聊和群聊，用你的口吻起草回复。**默认由你审批后发送，你也可以随时接手。**

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="./site/showcase/draft-approval-dark.webp">
    <img src="./site/showcase/draft-approval-light.webp" alt="cc-stand 工作台中等待本人审批的钉钉回复草稿（示例会话）" width="800">
  </picture>
</p>

## 适合谁

| 你的角色 | 收到的钉钉消息 | AI 助手可以先做什么 |
|---|---|---|
| 工程师 | “这个改动能帮忙看下吗？” | 在已授权的代码仓库里检查改动，列出需要复核的地方。 |
| HR | “下周入职要带什么？” | 根据你提供的入职指南整理材料清单，把待确认的事项留给你。 |
| 运营 | “活动报名怎么一直失败？” | 结合群聊上下文起草追问，提醒对方补充报错截图。 |

## 快速开始

跟着这三步，在控制台查看第一条待审批的钉钉回复草稿。

### 1. 选择启动方式

准备一个个人钉钉账号和一个已登录的 Agent，例如 Codex 或 Claude Code。使用 Skill 或 CLI 时，请安装带有 npm 和 npx 的 [Node.js](https://nodejs.org/)。

**从 3.x 升级时，先停止服务并备份完整数据目录。** 旧版无法打开迁移后的状态库。详见[升级与回滚](docs/user-guide/deployment.md#更新与回滚)。

#### Skill · 请 Agent 帮你配置

在项目目录运行下面的命令，安装 [GitHub 仓库里的 Skill](skills/cc-stand/SKILL.md)。安装后，在同一项目里对 Agent 说「请用 cc-stand 配置本机 WebUI，发给我访问地址，先别启动后台」。

```bash
npx skills add alibaba/cc-stand --skill cc-stand
```

安装 Skill 只会添加操作指南。若安装器没有选中你用的 Agent，可在命令末尾加 `--agent codex claude-code` 同时安装到两者。已安装的项目可运行 `npx skills update cc-stand` 更新。[在 skills.sh 查看](https://skills.sh/alibaba/cc-stand/cc-stand)

#### CLI · 在终端启动

在 macOS、Windows 或 Linux 上运行下方命令。从 [公网 npm](https://www.npmjs.com/package/cc-stand) 获取 4.x 启动器，下载对应平台的程序并打开控制台。默认同时启动后台服务，请保持终端运行。

```bash
npx cc-stand@4
```

如果本机使用其他 npm 镜像，运行 `npx --registry=https://registry.npmjs.org/ cc-stand@4`。也可以[全局安装或从源码构建](docs/user-guide/getting-started.md#其他安装方式)，或从 [GitHub Releases](https://github.com/alibaba/cc-stand/releases/latest) 下载独立的 CLI。

#### Desktop · 使用 macOS 客户端

[下载 macOS 通用版 4.0.0](https://github.com/alibaba/cc-stand/releases/download/v4.0.0/cc-stand-4.0.0-macos-universal.dmg) · [SHA-256 校验](https://github.com/alibaba/cc-stand/releases/download/v4.0.0/cc-stand-4.0.0-macos-universal.dmg.sha256)

支持 Apple Silicon 和 Intel。打开 DMG，将 cc-stand 拖到「应用程序」。此版本未经 Apple 公证，系统可能阻止打开。遇到这种情况可用上面的 CLI。

### 2. 连接钉钉并确认订阅

使用 CLI 时保持终端运行。打开[本机控制台](http://127.0.0.1:8420)，在「设置 → DWS 可用性」中安装并登录 DWS。在「Agent Profile」里核对默认 Agent，再检查「默认订阅」。默认会跟进新私聊和群里 @ 你的消息。

### 3. 查看第一条草稿

如果后台服务还没运行，在首页点击「启动 daemon」。请同事给你发一条钉钉私聊。打开会话查看待审批的草稿，你可以修改、批准或放弃。只想体验时，看到草稿就可以停下。

[查看完整入门指南](docs/user-guide/getting-started.md) · [配置发送策略](docs/user-guide/configuration.md)

---

## 前置条件与已支持 Agent

### 环境与账号要求

| 组件 | 要求 | 说明 |
|---|---|---|
| **操作系统** | macOS / Linux / Windows | 预编译程序支持 x64 和 arm64。源码构建示例适用于 macOS 和 Linux |
| **钉钉账号与 DWS CLI** | 需个人钉钉账号并完成 `dws auth login` | cc-stand 通过调用官方 `dws` 二进制读写消息，不读取、复制或持久化你的 DWS token |
| **AI Agent CLI** | 至少安装并登录 1 个支持的本机 Agent | 在对应 Agent 原生工具中完成登录或配置 API Key，cc-stand 按订阅配置调用 |

### 已内置的 15 个 AI Agent

| Agent | 配置类型 (`type`) | 本地 CLI / 接入方式 | 前置凭据 |
|---|---|---|---|
| Claude Code | `claudecode` | `claude` | Anthropic / 兼容凭据 |
| Codex | `codex` | `codex` (App Server) | OpenAI / ChatGPT 登录 |
| Qoder | `qoder` | `qodercli --acp` | Qoder 登录态 |
| Qoder CN | `qoderclicn` | `qoderclicn --acp` | Qoder CN 登录态 |
| 千问办公 | `qwenwork` | `qoderclicn` | 企业 / 个人登录态 |
| Qwen Code | `qwen` | `qwen` | Qwen 登录 / API Key |
| Cursor | `cursor` | `cursor-agent acp` | Cursor 登录态 |
| OpenCode | `opencode` | `opencode acp` | Provider API Key |
| OpenClaw | `openclaw` | `openclaw acp` | OpenClaw Gateway (2026.9.2+) |
| Kimi CLI | `kimi` | `kimi acp` | Kimi 登录 / API Key |
| Trae CLI | `traecli` | `traecli acp serve` | Trae CLI 登录态 |
| Hermes | `hermes` | `hermes acp` | Hermes 配置 |
| Pi | `pi` | `pi` (RPC stdio) | Pi 配置 |
| Antigravity | `antigravity` | `agy` | Antigravity 登录态 |
| DeepSeek Harness | `deepseek` *(Preview)* | `dsh --profile acp` | DeepSeek API 凭据 |

---

## 常见问题

### 不往群里加机器人，怎么跟进消息？

同事照常私聊你或在群里 @ 你。cc-stand 通过已登录的 DWS 读取符合订阅规则的消息，生成的草稿只有发送后才会出现在对方的聊天窗口里。

### 会未经我确认就发消息吗？

默认的 `approval` 策略要求逐条确认。可为单个会话改用 `auto`，让普通回复直接发送，标为草稿的回复仍待审批。`always` 会直接发送所有回复，包括草稿。

### 怎么让回复更像我写的？

在控制台补充背景、措辞偏好或一条你写过的示例，查看改写结果。发送前仍可直接编辑草稿。

### 我做 HR 或运营，不会写代码，能用吗？

可以。可以使用 macOS 客户端，或请已安装 Skill 的 Agent 帮你启动控制台。首次使用时，登录钉钉和一个 Agent。之后在网页控制台就能查看、修改和批准草稿。想先试试，可以打开[交互演示](https://alibaba.github.io/cc-stand/#demo)，用模拟会话体验审批流程。

### 需要同时安装多个 AI Agent 吗？

装好并登录一个就能开始。如果使用 Codex，在「设置 → Agent Profile」中把「Proxy 默认」和「Execution 默认」都设为 Codex，分别负责起草回复和执行任务。

### 消息内容会离开本机吗？

cc-stand 在本机调用 DWS，不保存你的 DWS 令牌。若所选 Agent 使用云端模型，消息上下文可能发往该服务。启用订阅前，请核对 Agent 的数据处理设置和组织要求。

### 能接入飞书或 Slack 吗？

可以。v4.0.0 仅内置钉钉 DWS。使用 `main` 源码构建时，飞书通过 `lark-cli` 登录，Slack 默认使用个人 OAuth 授权调用 Web API，也可指定 Slack CLI。详见[连接器配置](docs/user-guide/plugins.md#类型实例与账号)。

---

## 核心理念与架构

cc-stand 用 Go（Golang）实现多 Agent 协作。Proxy 负责理解消息和起草回复，Execution 在独立会话中执行任务，工作台让你随时查看进度、补充信息或接手。

![cc-stand architecture](./assets/architecture/cc-stand-architecture.png)

- **常驻 Proxy Agent 负责推理与分流**：`bridge.Engine` 通过官方 `dws` CLI（`platform/dingtalkdws`）以个人身份接入钉钉群聊/单聊（无需加 Bot），由独立常驻的 **Proxy Agent** 理解上下文、决定 `ignore` / `reply` / `execute`，并把结果改写为你本人的语气。
- **Session 隔离的 ACP-First Execution**：长程工程任务按独立 **Session 与 Workspace** 派发给 15 类内置 Agent Runtime（优先走 **ACP 协议**，Proxy 可 `list sessions` 并按任务新建或续接），彻底避免主对话上下文膨胀；Execution 严禁直接发送 IM 消息，只向 Proxy 返回结果。
- **门禁外发 + 全程可观测**：所有外发必须经过 `bridge` 的 **Action Plan + `send_policy`（`approval` / `auto` / `always`）+ 出站回显与重复闸门**；日常可后台无感托管，随时打开 Web 控制台 / TUI 观测、插话、编辑或审批。
- **可扩展契约**：详细包边界、状态机流转及新增 Agent / 消息平台接入指南见 [架构说明](docs/architecture.md) 与 [Agent 接入规范](docs/agent-adapter-integration.md)。

---

## 文档导航

- [快速入门](docs/user-guide/getting-started.md)：安装、DWS 授权、首个订阅与日常命令
- [配置指南](docs/user-guide/configuration.md)：YAML Schema、触发规则、`send_policy` 与 Agent 选项
- [部署指南](docs/user-guide/deployment.md)：本地前台、macOS `launchd` 常驻与版本升级
- [架构说明](docs/architecture.md)：面向贡献者的系统结构与扩展点指南
- [故障排查](docs/user-guide/troubleshooting.md)：`cc-stand doctor`、日志与常见问题

### 场景指南

- [怎么让 Claude Code 或 Codex 帮我起草个人钉钉回复？](https://alibaba.github.io/cc-stand/docs/dingtalk-personal-assistant/)
- [怎么只处理指定群里 @ 我的消息？](https://alibaba.github.io/cc-stand/docs/group-mentions/)
- [DWS 已登录，为什么群里 @ 我时没生成草稿？](https://alibaba.github.io/cc-stand/docs/dws-diagnostics/)
- [个人助手、群机器人和 OpenClaw 怎么选？](https://alibaba.github.io/cc-stand/docs/agent-comparison/)

---

## 参与贡献与交流渠道

欢迎在 [Issues](https://github.com/alibaba/cc-stand/issues/new/choose) 报告可复现的缺陷和文档错误。功能改动和新 Agent 请先在 [Ideas](https://github.com/alibaba/cc-stand/discussions/new?category=ideas) 讨论。

**PR 仅向经核验的维护者和已列名的贡献者开放。** 维护者根据既往工作邀请贡献者，不接受申请。提交 Issue 或参与讨论不会取得 PR 资格，未列名的外部 PR 会自动关闭。详见[贡献指南](CONTRIBUTING.md)。

- [使用求助](https://github.com/alibaba/cc-stand/discussions/categories/q-a) · [分享实践](https://github.com/alibaba/cc-stand/discussions/categories/show-and-tell)
- **安全漏洞上报**：请勿公开披露敏感漏洞，参阅 [SECURITY.md](SECURITY.md) 私密上报。
- **行为准则与维护者**：[CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md) · [MAINTAINERS.md](MAINTAINERS.md)
- **钉钉交流群**：欢迎加入外部群 **`cc-stand交流群`**（群号：**`191365014294`**），使用钉钉扫描下方二维码即可加入：

<p align="left">
  <img src="./assets/community/dingtalk-group-qr.png" alt="cc-stand 钉钉交流群二维码 (191365014294)" width="240"/>
</p>

## 许可证与声明

本项目基于 [Apache License 2.0](./LICENSE) 开源；保留衍生代码及第三方依赖许可声明见 [NOTICE](./NOTICE) 与 [THIRD_PARTY_NOTICES.md](./THIRD_PARTY_NOTICES.md)。

## Star History

<a href="https://www.star-history.com/#alibaba/cc-stand&amp;Date">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="https://api.star-history.com/svg?repos=alibaba/cc-stand&amp;type=Date&amp;theme=dark">
    <source media="(prefers-color-scheme: light)" srcset="https://api.star-history.com/svg?repos=alibaba/cc-stand&amp;type=Date">
    <img alt="cc-stand Star History" src="https://api.star-history.com/svg?repos=alibaba/cc-stand&amp;type=Date" width="800">
  </picture>
</a>
