<p align="center">
  <img src="./assets/brand/cc-stand-avatar-light.png" alt="cc-stand avatar" width="160"/>
</p>

<p align="center">
  <img src="./assets/brand/cc-stand-logo-light.png" alt="cc-stand logo" width="720"/>
</p>

<p align="center">
  <a href="https://github.com/alibaba/cc-stand/releases/latest"><img src="https://img.shields.io/github/v/release/alibaba/cc-stand" alt="Release"></a>
  <a href="https://github.com/alibaba/cc-stand/actions/workflows/ci.yml"><img src="https://github.com/alibaba/cc-stand/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <a href="./LICENSE"><img src="https://img.shields.io/badge/License-Apache--2.0-blue.svg" alt="License"></a>
  <img src="https://img.shields.io/badge/Go-1.25+-00ADD8?logo=go&logoColor=white" alt="Go 1.25+">
</p>

<p align="center">
  <a href="./README.en.md">English</a> · <strong>中文</strong>
</p>

# cc-stand

**面向个人工作消息流的多 Agent 个人数字替身工作台（Human-in-the-loop Personal Digital Stand-in Workbench）。**

cc-stand 监听你关注的个人工作消息，把群聊和单聊里的真实诉求交给本机 AI Agent 分析与执行，再改写成**像你本人会说的话**的回复草稿——你在控制台观察全过程、随时补充上下文或干预，并按预设发送策略（默认人工审批）决定是否发出。

> **当前支持范围**：内置真实消息平台为 **钉钉 DWS**（需要可登录的钉钉个人账号，**无需向群内添加机器人**）；飞书、Slack 等平台可通过统一 `platform` 插件契约扩展。

---

## 5 分钟上手

### 1. 安装 cc-stand

任选一种公开安装方式（均包含 CLI 与内嵌 Web 控制台）：

```bash
# 方式一：npm / npx（推荐，自动拉取当前平台预编译产物）
npx cc-stand
# 或全局安装
npm install -g cc-stand

# 方式二：Go 工具链源码安装
go install github.com/alibaba/cc-stand/cmd/cc-stand@v3.1.0
```

也可直接从 [GitHub Releases](https://github.com/alibaba/cc-stand/releases) 下载对应平台二进制（`linux`/`darwin`/`windows` · `amd64`/`arm64`）。

### 2. 连接钉钉 DWS 并初始化配置

```bash
# 登录个人钉钉 DWS 账号（若尚未安装 dws，npx 启动或 Web 控制台设置页可引导安装）
dws auth login

# 生成默认配置 (~/.cc-stand/config.yaml) 并检查环境依赖
cc-stand init-config
cc-stand doctor
```

> 若 DWS 提示缺少收发消息所需权限（`missing_scope`），可在 Web 控制台「设置 → DWS 可用性」点击一键授权，或执行 `dws pat chmod <scope> --grant-type permanent`。

### 3. 启动控制台并审批第一条回复

```bash
cc-stand server --start-daemon --open
```

1. 浏览器会自动打开 Web 控制台（默认 `http://127.0.0.1:8420`；无图形环境可用 `cc-stand tui`）。
2. 在控制台点击 **「添加订阅」**，选择一个需要跟进的钉钉单聊或群聊，保持默认发送策略 **`send_policy: approval`**。
3. 当新消息触发轮次后，在收件箱查看 Agent 分析过程与回复草稿，确认或微调后点击 **审批发送**。

> 完整 YAML 字段、多组织 Profile、launchd 常驻部署与故障排查请见 [用户与 Agent 文档索引](docs/user-guide/README.md)。

---

## 前置条件与已支持 Agent

### 环境与账号要求

| 组件 | 要求 | 说明 |
|---|---|---|
| **操作系统** | macOS / Linux / Windows | `linux/amd64`、`darwin/arm64`、`windows/amd64`、`windows/arm64` 发布归档内置官方 `dws` v1.0.58 |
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

## 核心理念与架构

普通 IM 机器人要求拉群建 Bot、输出带有强烈“机器人腔”，且中间过程要么刷屏要么黑盒。cc-stand 采用**以个人账号为中心的 Proxy × Execution 双层隔离架构**：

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

---

## 参与贡献与交流渠道

欢迎通过 Issue、PR 和 Discussions 参与共建！

- **贡献指南**：阅读 [CONTRIBUTING.md](CONTRIBUTING.md) 了解本地测试命令、代码边界与 PR 规范，可从 [`good first issue`](https://github.com/alibaba/cc-stand/labels/good%20first%20issue) 认领首个任务（如接入新 Agent CLI、补充场景规则模板）。
- **社区讨论**：[GitHub Discussions](https://github.com/alibaba/cc-stand/discussions) · [GitHub Issues](https://github.com/alibaba/cc-stand/issues)
- **安全漏洞上报**：请勿公开披露敏感漏洞，参阅 [SECURITY.md](SECURITY.md) 私密上报。
- **行为准则与维护者**：[CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md) · [MAINTAINERS.md](MAINTAINERS.md)
- **钉钉交流群**：欢迎加入外部群 **`cc-stand交流群`**（群号：**`191365014294`**），使用钉钉扫描下方二维码即可加入：

<p align="left">
  <img src="./assets/community/dingtalk-group-qr.png" alt="cc-stand 钉钉交流群二维码 (191365014294)" width="240"/>
</p>

## 许可证与声明

本项目基于 [Apache License 2.0](./LICENSE) 开源；保留衍生代码及第三方依赖许可声明见 [NOTICE](./NOTICE) 与 [THIRD_PARTY_NOTICES.md](./THIRD_PARTY_NOTICES.md)。
