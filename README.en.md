<p align="center">
  <img src="./assets/brand/cc-stand-avatar-light.png" alt="cc-stand avatar" width="180"/>
</p>

<p align="center">
  <img src="./assets/brand/cc-stand-logo-light.png" alt="cc-stand logo" width="760"/>
</p>

[中文](./README.md) · English

# cc-stand

cc-stand is a personal digital stand-in workbench for work message flows, supporting multiple AI agents and messaging platforms.

It uses your context, communication style, and authorization to understand messages, carry out tasks, and prepare replies. The workbench lets you observe progress, add context, edit drafts, approve sending, or take over.

The current messaging adapter is DingTalk DWS, which reads the groups and direct conversations you choose. The registered agents are `antigravity`, `claudecode`, `codex`, `cursor`, `deepseek`, `hermes`, `loopat`, `openclaw`, `opencode`, `pi`, `qoder`, and `qwenwork`. Other messaging platforms use the shared platform contract; adapters such as Feishu still need implementation and verification.

Antigravity uses the official `agy acp` command. See the [configuration guide](docs/user-guide/configuration.md#antigravity) for sign-in, permissions and session recovery.

DeepSeek Harness uses the official `dsh --profile acp` transport. Native credential setup, opaque ACP model IDs, and developer-preview verification limits are documented in the [configuration guide](docs/user-guide/configuration.md#deepseek-harness); real-model L2 verification is not yet complete.

From the outside, people still message you as usual. Inside the console, you can see cc-stand reading the message, running the task, and preparing the reply.

## Why cc-stand Exists

Many work tasks start in messages:

- a teammate asks for an update that needs context from earlier conversations and task records;
- someone posts an error log in a team group;
- a teammate asks why an API returns 500;
- QA reports a regression after release;
- product asks why a SQL query is slow;
- someone wants you to check a PR, a log, or a failed deployment.

These messages are potential agent inputs. But directly connecting IM to an AI agent often creates a bot workflow: a bot receives the message, an agent runs, and the bot posts the answer. That works for remote invocation, but it is awkward in real collaboration.

cc-stand solves a different problem:

```text
How can Claude Code, Codex, Qoder CLI, and other AI agents join my personal work message flow
and help me understand messages, execute work, and draft replies
without breaking the way people already collaborate with me?
```

## Architecture

Agent and platform adapters register through typed catalogs. Platforms share the same subscription, approval, and delivery state machine. See the [plugin guide](docs/user-guide/plugins.md) and [design](docs/platform-plugin-design.md) for the compiled Go package extension contract. Feishu is not included yet.

![cc-stand architecture](./specs/cc-stand-architecture.png)

The current DingTalk DWS message flow is:

```text
DingTalk groups / direct messages
        ↓
DWS / CLI message polling
        ↓
Input Proxy: parse messages, add context, produce tasks
        ↓
AI agent: analyze code, diagnose issues, execute work
        ↓
Output Proxy: summarize results, adapt tone, draft replies
        ↓
personal DingTalk reply / approval / auto-send
```

The boundaries are intentional:

- `platform/dingtalkdws` reads and sends DingTalk messages through DWS;
- `SubscriptionAgentSession` understands messages and decides whether to reply, execute, draft, or ignore;
- `ExecutionSession` performs engineering work and cannot send DingTalk messages directly;
- `Bridge` owns state, approvals, send policy, polling, and the Web console API;
- the console lets the user observe and control the process.

## What Makes It Different

### No DingTalk Bot Required

cc-stand connects through DWS / CLI, so the target group does not need an explicit bot. The other person still messages you, not a bot.

| Dimension | Bot workflow | cc-stand |
| --- | --- | --- |
| DingTalk access | Group bot / webhook | DWS / CLI over personal message flows |
| External identity | Bot | Personal assistant around your identity |
| Interaction | User talks to a bot | People message you as usual |
| Direct messages | Limited by bot model | Designed for personal DMs |
| Group feel | Bot presence is obvious | Fits into existing collaboration |

### It Drafts Your Reply, Not Just an AI Answer

AI agent output is usually a technical result, not a message you should paste into a group.

An AI agent might produce:

```text
The NPE occurs at OrderService.java:138 because request.getTenantId() is null. Add parameter validation and preserve compatibility with historical requests.
```

cc-stand can turn that into:

```text
I checked it. Looks like tenant_id is missing and causes the NPE. I’ll add validation plus a compatibility path, then cover it with a test.
```

You can keep it as a draft, edit it, approve it, or let cc-stand send it automatically when the subscription is configured that way.

### Observable, Controllable, Guideable

Simple chat bridges either send too much intermediate output into the group or hide everything until the final answer. cc-stand puts the process in the console instead.

You can see:

- which message triggered the task;
- whether cc-stand is parsing, executing, drafting, waiting, failed, or done;
- what the AI agent returned;
- what reply draft will be sent.

You can intervene:

- cancel or pause a task;
- say “analyze only, do not edit files”;
- point cc-stand at another repo;
- ask for a shorter or more diplomatic reply;
- switch from auto-send to approval.

cc-stand does not remove the human from the workflow. It moves the human into the supervisory role.

## Proxy Layer

### Input Proxy

Input Proxy turns DingTalk messages into AI agent tasks. It handles:

- message source and conversation type;
- sender, group, and direct-message context;
- subscription rules and workspace binding;
- recent history, attachments, logs, and code snippets;
- execution boundaries and send policy.

A message like:

```text
This API keeps returning 500. Can you take a look?
```

can become:

```text
Analyze the API 500 in the workspace bound to this subscription. Check recent release changes, exception logs, request validation, and downstream dependencies first. Return a reply draft. Do not send anything externally.
```

### Output Proxy

Output Proxy turns AI agent results into a reply that fits the conversation. It handles:

- technical summarization;
- tone adaptation;
- group vs. direct-message wording;
- filtering details that should not be sent;
- draft / approval / auto-send decisions;
- risk notes.

This is the main product difference: a bot posts an answer; cc-stand prepares your reply.

## Web Console

The Web console is the control plane for cc-stand:

- **Status**: daemon, DWS login, subscription state, runtime state;
- **Inbox**: pending approval, running, failed, sent;
- **Execution view**: AI agent task phases, events, and results;
- **Reply control**: approve, edit, send, ignore;
- **Subscriptions**: per-conversation rules, send policy, and reply style.

It is not a DingTalk client. It is where you supervise cc-stand.

## Quick Start

Development mode:

```bash
go run ./cmd/cc-stand init-config
go run ./cmd/cc-stand doctor
go run ./cmd/cc-stand server
```

Build a local binary:

```bash
go build -o cc-stand ./cmd/cc-stand
./cc-stand server
```

Default config path:

```text
~/.cc-stand/config.yaml
```

Production deployments can use:

```bash
CC_STAND_CONFIG=/path/to/config.yaml
CC_STAND_DATA_DIR=/path/to/data
CC_STAND_WEB_DIST=/path/to/web-dist
```

`CC_STAND_WEB_DIST` is an advanced external asset override. In-app binary
updates are disabled for custom external assets so that the backend and Web UI
cannot drift; update both through the same installation workflow.
`CC_STAND_RUNTIME_OWNER` is reserved for the launchd and Desktop launchers.

## Config Example

```yaml
runtime:
  data_dir: ~/.cc-stand
  listen_interval: 30s
  server_addr: ":8420"

agents:
  subscription_proxy:
    type: claudecode
    work_dir: /path/to/project
    permission_mode: plan
    system_prompt: |
      You are the cc-stand subscription agent. Understand messages, convert tasks, polish replies, and output strict JSON.
  execution:
    type: claudecode
    work_dir: /path/to/workspace
    permission_mode: auto
    system_prompt: |
      You are the cc-stand execution agent. Do not send DingTalk messages. Return execution results only.

platforms:
  dingtalkdws:
    type: dingtalkdws
    options:
      dws_bin: /Users/test/.local/bin/dws

subscriptions:
  - id: zhangsan_dm
    name: Zhang San DM
    platform: dingtalkdws
    source:
      type: user
      target: "223367"
      target_open_id: "DU..."
    mode: translate_private
    send_policy: approval
    rules: |
      Draft replies in my style. Risky conclusions must require approval before sending.
```

`send_policy` has three modes: `approval` always creates a draft for approval;
`auto` sends `reply` immediately but keeps `reply --draft` for approval; `always`
sends both `reply` and `reply --draft` immediately.

## Web Console Build

```bash
cd web
npm install
npm run build
```

Standalone installations use the Web UI embedded in the binary. Custom
`CC_STAND_WEB_DIST` assets remain supported but do not grant in-app update
authority. Managed launchd/Desktop assets are mounted only when their
version/commit marker matches the binary; otherwise the server falls back to
the embedded UI. See
[`docs/runtime-distribution-update-design.md`](docs/runtime-distribution-update-design.md).

## Brand Assets

- Dark avatar: `assets/brand/cc-stand-avatar.png`
- Light avatar: `assets/brand/cc-stand-avatar-light.png`
- Dark logo: `assets/brand/cc-stand-logo.png`
- Light logo: `assets/brand/cc-stand-logo-light.png`
- Console banner: `assets/brand/cc-stand-console.txt`

## Verification

```bash
make test-boundary-ci
make test-unit-ci
make test-integration-ci
cd web && npm run build
```
