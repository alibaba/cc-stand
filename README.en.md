<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="./web/src/assets/brand/cc-stand-avatar-dark-128.png">
    <img src="./web/src/assets/brand/cc-stand-avatar-light-128.png" alt="cc-stand personal digital stand-in for DingTalk" width="88" height="88">
  </picture>
</p>

<p align="center">
  <a href="https://www.npmjs.com/package/cc-stand"><img src="https://img.shields.io/npm/v/cc-stand?logo=npm" alt="npm version"></a>
  <a href="https://github.com/alibaba/cc-stand/releases/latest"><img src="https://img.shields.io/github/v/release/alibaba/cc-stand" alt="Latest GitHub release"></a>
  <a href="https://github.com/alibaba/cc-stand/actions/workflows/ci.yml"><img src="https://github.com/alibaba/cc-stand/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <a href="./LICENSE"><img src="https://img.shields.io/badge/License-Apache--2.0-blue.svg" alt="License"></a>
  <img src="https://img.shields.io/badge/Go-1.25+-00ADD8?logo=go&logoColor=white" alt="Go 1.25+">
</p>

<p align="center">
  <a href="https://alibaba.github.io/cc-stand/">Website</a> ·
  <a href="https://alibaba.github.io/cc-stand/#demo">Interactive demo</a> ·
  <a href="https://alibaba.github.io/cc-stand/docs/getting-started/">Docs</a> ·
  <a href="https://alibaba.github.io/cc-stand/help.html?doc=README">Help center</a> ·
  <strong>English</strong> · <a href="./README.md">中文</a>
</p>

# cc-stand · Personal Digital Stand-in for DingTalk (No Bot Required)

cc-stand is an open-source personal AI assistant for DingTalk. Through the official DWS CLI, local agents like Claude Code, Codex, and Qoder follow your selected chats and draft replies in your voice. **By default, you approve each reply before it’s sent. You can take over at any time.**

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="./site/showcase/draft-approval-dark.webp">
    <img src="./site/showcase/draft-approval-light.webp" alt="A draft reply awaiting approval in the cc-stand workbench (sample conversation)" width="800">
  </picture>
</p>

## Who is it for?

| Role | A message on DingTalk | What your AI assistant can do |
|---|---|---|
| Engineering | “Can you review this change?” | Check the diff in a repository you’ve authorized and flag issues for review. |
| HR | “What should I bring on my first day?” | Turn your onboarding guide into a checklist and flag details for you to confirm. |
| Operations | “Why can’t I register for the event?” | Read the thread and draft a follow-up asking for a screenshot of the error. |

## Quickstart

Follow these three steps to review your first DingTalk reply in the console.

### 1. Launch the console

You’ll need Node.js, a personal DingTalk account, and a signed-in agent such as Claude Code, Codex, or Qoder. The launcher supports macOS, Linux, and Windows.

**Run with npx** to download the binary for your platform and open the console.

```bash
npx cc-stand
```

**Install globally with npm** to run `cc-stand` from any directory.

```bash
npm install -g cc-stand
cc-stand
```

If your team uses [GitHub Packages](https://github.com/alibaba/cc-stand/pkgs/npm/cc-stand#readme), follow the authentication instructions there before installing `@alibaba/cc-stand`.

If npm can’t find the package, [download the prebuilt binary for your platform](https://github.com/alibaba/cc-stand/releases/latest), extract the archive, and run the executable.

**Build from source** on macOS or Linux with Git, GNU Make, Go 1.25+, and Node.js 24 with npm.

```bash
git clone https://github.com/alibaba/cc-stand.git
cd cc-stand
make build CC_STAND_SKIP_BUNDLED_DWS=1
./cc-stand server --addr 127.0.0.1:8420 --open
```

Running without arguments starts the console and the background service. The source example starts the local console alone so you can review your subscriptions first.

### 2. Connect DingTalk and check your subscriptions

Leave the terminal running. In the [local console](http://127.0.0.1:8420), open **Settings → DWS 可用性** to install DWS and sign in. Check the defaults in **Agent Profile** and **默认订阅**. New direct messages and group mentions are enabled by default.

### 3. Review your first draft

If the background service is stopped, select **启动 daemon** on the home page. Ask a colleague to send you a direct message, then open the conversation to edit, approve, or discard the draft. You can finish the walkthrough without sending anything.

[Getting started](docs/user-guide/getting-started.md) · [Delivery policies](docs/user-guide/configuration.md)

---

## Prerequisites & Supported Agents

### Requirements

| Component | Requirement | Notes |
|---|---|---|
| **OS** | macOS / Linux / Windows | Prebuilt binaries support x64 and arm64. The source build commands above cover macOS and Linux |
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

## Frequently Asked Questions

### How does it work without a group bot?

Colleagues message you directly or mention you in a group as usual. cc-stand uses your DWS session to read messages that match your subscriptions. Drafts stay in the workbench until sent.

### Can it send a message without my approval?

The default `approval` policy keeps you in the loop for every reply. You can change it per conversation. With `auto`, only replies marked as drafts need approval. With `always`, even those drafts go out immediately.

### How can I make replies sound more like me?

Give the agent context, tone preferences, or an example of your writing in the console. You can edit the draft yourself before approving it.

### Can I use it in HR or operations without coding?

Yes. Initial setup involves running a terminal command and signing in to DingTalk and one agent. After that, you can review, edit, and approve drafts in the web console. Try the [interactive demo](https://alibaba.github.io/cc-stand/#demo) to practice with sample conversations.

### Do I need to install multiple AI agents?

One signed-in agent is enough. If you use Codex, set both **Proxy 默认** and **Execution 默认** to Codex in **Settings → Agent Profile**. The proxy drafts replies and the execution agent handles tasks.

### Does message content leave my machine?

cc-stand runs DWS locally and does not store your DWS token. If your agent uses a cloud model, it may send conversation context to that provider. Review your agent settings and your organization’s data policy before enabling subscriptions.

### Does it support Slack or Feishu?

DingTalk DWS is the built-in messaging integration. Other services require a [`platform` adapter](docs/architecture.md).

---

## Architecture & Core Design

cc-stand is a multi-agent workbench built in Go (Golang). The Proxy drafts replies while Execution agents run tasks in separate sessions. A human-in-the-loop review step lets you check the result, add context, or take over.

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

### Practical guides (in Chinese)

- [Draft replies for your personal DingTalk account with Claude Code or Codex](https://alibaba.github.io/cc-stand/docs/dingtalk-personal-assistant/)
- [Limit drafts to messages that mention you in one group](https://alibaba.github.io/cc-stand/docs/group-mentions/)
- [Troubleshoot group mentions that don’t trigger a draft after DWS sign-in](https://alibaba.github.io/cc-stand/docs/dws-diagnostics/)
- [Choose between a personal assistant, a group bot, and OpenClaw](https://alibaba.github.io/cc-stand/docs/agent-comparison/)

---

## Contributing & Community

Report reproducible bugs and documentation errors in [Issues](https://github.com/alibaba/cc-stand/issues/new/choose). Discuss feature changes and new Agent integrations in [Ideas](https://github.com/alibaba/cc-stand/discussions/new?category=ideas) first.

**Only verified maintainers and listed contributors may open PRs.** Maintainers invite contributors based on prior work and do not accept applications. Issues and discussions cannot authorize a PR. PRs from unlisted contributors close automatically. See the [contributing guide](CONTRIBUTING.md).

- [Ask for help](https://github.com/alibaba/cc-stand/discussions/categories/q-a) · [Share your work](https://github.com/alibaba/cc-stand/discussions/categories/show-and-tell)
- **Security**: Never disclose DWS tokens, cookies, or private messages publicly. See [SECURITY.md](SECURITY.md) for private vulnerability reporting.
- **Governance**: [CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md) · [MAINTAINERS.md](MAINTAINERS.md)
- **DingTalk Community Group**: Join external DingTalk group **`191365014294`** (`cc-stand交流群`) or scan the QR code below:

<p align="left">
  <img src="./assets/community/dingtalk-group-qr.png" alt="cc-stand DingTalk Community Group QR (191365014294)" width="240"/>
</p>

## License & Notices

Licensed under the [Apache License, Version 2.0](./LICENSE). See [NOTICE](./NOTICE) and [THIRD_PARTY_NOTICES.md](./THIRD_PARTY_NOTICES.md) for attribution and third-party dependency notices.

## Star History

<a href="https://www.star-history.com/#alibaba/cc-stand&amp;Date">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="https://api.star-history.com/svg?repos=alibaba/cc-stand&amp;type=Date&amp;theme=dark">
    <source media="(prefers-color-scheme: light)" srcset="https://api.star-history.com/svg?repos=alibaba/cc-stand&amp;type=Date">
    <img alt="cc-stand Star History" src="https://api.star-history.com/svg?repos=alibaba/cc-stand&amp;type=Date" width="800">
  </picture>
</a>
