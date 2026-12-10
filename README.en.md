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
  <strong>English</strong> · <a href="./README.md">中文</a>
</p>

# cc-stand

**A human-in-the-loop personal digital stand-in workbench for work message flows and multiple AI agents.**

cc-stand monitors the work chats you care about, delegates investigation and engineering tasks to local AI agents, and rewrites the outcome into a reply draft that sounds like you. You stay in control from the console: observe intermediate progress, steer tasks mid-flight, edit drafts, and decide what actually gets sent.

> **Current Scope**: The built-in messaging adapter is **DingTalk via DWS** (requires a DingTalk account; **no group bot needed**). Other IM platforms can be integrated through the `platform` plugin contract.

---

## 5-Minute Quickstart

### 1. Install cc-stand

Pick any public installation method (all include the CLI and embedded Web console):

```bash
# Option 1: npm / npx (recommended; downloads the prebuilt binary for your OS/arch)
npx cc-stand
# Or install globally
npm install -g cc-stand

# Option 2: Go toolchain
go install github.com/alibaba/cc-stand/cmd/cc-stand@v3.1.0
```

You can also download prebuilt archives (`linux`/`darwin`/`windows` · `amd64`/`arm64`) directly from [GitHub Releases](https://github.com/alibaba/cc-stand/releases).

### 2. Connect DingTalk DWS & Initialize Config

```bash
# Authenticate your DingTalk account via the official DWS CLI
dws auth login

# Generate default config (~/.cc-stand/config.yaml) and verify dependencies
cc-stand init-config
cc-stand doctor
```

> If DWS reports a missing scope (`missing_scope`), authorize it from **Settings → DWS Availability** in the Web console or run `dws pat chmod <scope> --grant-type permanent`.

### 3. Launch the Console & Approve Your First Reply

```bash
cc-stand server --start-daemon --open
```

1. Open the Web console in your browser (default `http://127.0.0.1:8420`; for headless/SSH use `cc-stand tui`).
2. Click **Add Subscription**, pick a DingTalk DM or group chat, and keep the default **`send_policy: approval`**.
3. When a message triggers a turn, inspect the agent's progress and draft in the Inbox, refine if needed, and click **Approve & Send**.

> Full YAML configuration, multi-org profiles, macOS `launchd` deployment, and troubleshooting are documented in the [User & Agent Documentation Index](docs/user-guide/README.md).

---

## Prerequisites & Supported Agents

### Requirements

| Component | Requirement | Notes |
|---|---|---|
| **OS** | macOS / Linux / Windows | Release archives for `linux/amd64`, `darwin/arm64`, `windows/amd64`, and `windows/arm64` bundle official `dws` v1.0.58 |
| **DingTalk & DWS CLI** | Personal DingTalk account + `dws auth login` | cc-stand invokes the configured `dws` binary and never reads, copies, or persists your DWS tokens |
| **AI Agent CLI** | At least 1 supported local agent CLI | Authenticate or set API keys in the native agent CLI beforehand |

### 15 Built-in AI Agents

| Agent | Config `type` | Local CLI / Transport | Credentials |
|---|---|---|---|
| Claude Code | `claudecode` | `claude` | Anthropic / compatible key |
| Codex | `codex` | `codex` (App Server) | OpenAI / ChatGPT auth |
| Qoder | `qoder` | `qodercli --acp` | Qoder login |
| Qoder CN | `qoderclicn` | `qoderclicn --acp` | Qoder CN login |
| QwenWork | `qwenwork` | `qoderclicn` | QwenWork auth |
| Qwen Code | `qwen` | `qwen` | Qwen login / API key |
| Cursor | `cursor` | `cursor-agent acp` | Cursor login |
| OpenCode | `opencode` | `opencode acp` | Provider API key |
| OpenClaw | `openclaw` | `openclaw acp` | OpenClaw Gateway (2026.9.2+) |
| Kimi CLI | `kimi` | `kimi acp` | Kimi login / API key |
| Trae CLI | `traecli` | `traecli acp serve` | Trae CLI login |
| Hermes | `hermes` | `hermes acp` | Hermes config |
| Pi | `pi` | `pi` (RPC stdio) | Pi config |
| Antigravity | `antigravity` | `agy` | Antigravity login |
| DeepSeek Harness | `deepseek` *(Preview)* | `dsh --profile acp` | DeepSeek API credentials |

---

## Architecture & Core Design

Unlike chat bots that require adding a bot to every group and flood channels with raw AI output, cc-stand pairs a **persistent reasoning Proxy** with **session-isolated Execution**:

![cc-stand architecture](./assets/architecture/cc-stand-architecture-en.png)

- **Persistent Proxy Agent for reasoning & routing**: `bridge.Engine` ingests your personal DingTalk threads via the official `dws` CLI (`platform/dingtalkdws`, no bot needed) and routes each turn to a dedicated **Proxy Agent** session that decides whether to `ignore`, `reply / act`, or `execute`, rewriting answers in your own tone.
- **Session-isolated, ACP-first Execution**: Long-running coding and ops tasks dispatch to isolated **Sessions & Workspaces** across 15 built-in Agent runtimes (communicating **ACP-first** via `agent/acpsession`; Proxy can inspect and resume existing sessions). Execution agents can never send IM messages directly and only return results to the Proxy.
- **Policy-gated delivery & live control plane**: Every outbound message passes through immutable **Action Plans + `send_policy` (`approval` / `auto` / `always`) + echo and duplicate-outbound gates**. It runs quietly in the background while keeping the Web Console and TUI ready for real-time observation, steering, editing, and approval.
- **Extensible contracts**: See [Architecture Guide](docs/architecture.md) and [Agent Adapter Integration](docs/agent-adapter-integration.md) for package boundaries and extension steps.

---

## Documentation

- [User & Agent Documentation Index](docs/user-guide/README.md) (Chinese authoritative guide powering in-app Docs)
- [Architecture Guide](docs/architecture.md): Contributor-facing system overview & how to add an Agent or Platform
- [Agent Adapter Integration](docs/agent-adapter-integration.md): ACP-first rules and capability matrix
- [Testing Guide](docs/testing.md): Local deterministic gates and CI layers

---

## Contributing & Community

Contributions are welcome!

- **Contributing Guide**: Read [CONTRIBUTING.md](CONTRIBUTING.md) for local setup, test commands, package boundaries, and PR guidelines. Pick up a [`good first issue`](https://github.com/alibaba/cc-stand/labels/good%20first%20issue) to get started (e.g., adding a new Agent adapter or scenario rule template).
- **Discussions & Issues**: [GitHub Discussions](https://github.com/alibaba/cc-stand/discussions) · [GitHub Issues](https://github.com/alibaba/cc-stand/issues)
- **Security**: Never disclose DWS tokens, cookies, or private messages publicly. See [SECURITY.md](SECURITY.md) for private vulnerability reporting.
- **Governance**: [CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md) · [MAINTAINERS.md](MAINTAINERS.md)
- **DingTalk Community Group**: Join external DingTalk group **`191365014294`** (`cc-stand交流群`) or scan the QR code below:

<p align="left">
  <img src="./assets/community/dingtalk-group-qr.png" alt="cc-stand DingTalk Community Group QR (191365014294)" width="240"/>
</p>

## License & Notices

Licensed under the [Apache License, Version 2.0](./LICENSE). See [NOTICE](./NOTICE) and [THIRD_PARTY_NOTICES.md](./THIRD_PARTY_NOTICES.md) for attribution and third-party dependency notices.
