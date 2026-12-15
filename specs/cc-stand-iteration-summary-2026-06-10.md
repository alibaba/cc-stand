# cc-stand Iteration Summary - 2026-06-10

This document summarizes the accumulated changes made during the cc-stand debugging and product iteration session on 2026-06-10.

## Context

The work started from a failed subscription creation flow and expanded into runtime state cleanup, process architecture fixes, Runtime UI fixes, agent configuration management, and a clearer prompt/rule model for subscription instances.

The active local runtime was moved to:

- Config: `~/.cc-stand/config.yaml`
- State: `~/.cc-stand/state.json`
- PID file: `~/.cc-stand/daemon.pid`
- Binary: `~/.cc-stand/cc-stand-current`
- Server LaunchAgent: `~/Library/LaunchAgents/com.projectstand.local.server.plist`

## Subscription Creation

### Problem

Creating a subscription from the Web UI failed with:

```text
subscription id is required
```

### Root Cause

The frontend did not send an `id` when creating a subscription, while backend validation required every subscription to have one.

### Changes

- `POST /api/subscriptions` now generates a stable `sub_<hex>` id when missing.
- Subscription creation validates against a copied config before mutating the live config.
- Failed validation no longer leaves partially-mutated config in memory.

### Verification

- Added regression tests in `bridge/server_test.go`.
- Verified `go test ./bridge`.

## Runtime Data Directory

### Problem

Runtime data was split around `/tmp/cc-stand`, while the desired persistent location was `~/.cc-stand`.

### Changes

- Updated runtime config to use `~/.cc-stand`.
- Updated LaunchAgent to start:

```text
/Users/test/.cc-stand/cc-stand-current server --config /Users/test/.cc-stand/config.yaml
```

- Set WorkingDirectory to the repo so `web/dist` can be served correctly.
- Runtime files now live under `~/.cc-stand`.

## Static Deep Links

### Problem

Direct routes such as `/subscriptions/<id>` returned `Not Found`.

### Root Cause

Server process did not reliably serve the built frontend app from the correct working directory.

### Changes

- LaunchAgent WorkingDirectory was set to `/Users/test/Documents/cc-stand`.
- Verified deep links resolve through the SPA fallback.

## Store and Daemon Architecture

### Problem

The Runtime page showed stale or empty event data. The server and daemon were separate processes, each holding its own in-memory `Store`. The daemon wrote `state.json`, while the server read stale memory.

### Initial Fix

- Added `Store.Reload()`.
- Reloaded state before read-heavy API handlers:
  - `/api/inbox`
  - `/api/inbox/:id`
  - `/api/subscriptions/:id/messages`
  - `/api/sessions`

### Architecture Fix

The separate Web-started daemon process was replaced with an in-process poller owned by the server.

Current behavior:

- CLI `cc-stand daemon` can still exist as a standalone command.
- Web `/api/daemon/start` starts an in-process polling goroutine.
- `/api/daemon/status` returns the server PID.
- `/api/daemon/stop` cancels the goroutine.
- The server and Web-started daemon now share the same `Engine` and `Store`.

### Why

The Web control plane should not depend on file reloads for its normal runtime state. A single server process owning polling, SSE, and store mutation is simpler and more reliable.

## Runtime Sessions and Event Display

### Problems

- Runtime session list showed `0 events` sessions.
- One subscription appeared to have multiple sessions for the same active proxy flow.
- Timeline ordering and timestamps were inconsistent.
- The middle timeline container was not the scroll container.

### Root Causes

- Eventless inbox items were grouped into default Runtime sessions.
- Claude Code emits init/system events with a `session_id` but empty text content. Runtime grouped these empty events as real sessions.
- Some DingTalk timestamps were parsed inconsistently, including zero-valued millisecond timestamps.
- Layout containers did not consistently use `min-h-0` and scroll ownership.

### Changes

- Runtime session grouping skips eventless items.
- Backend no longer persists or emits empty text events, while still using their `session_id` to update resume state.
- Frontend Runtime grouping ignores historical empty text events.
- Cleaned existing empty events from `~/.cc-stand/state.json`.
- Timeline events are sorted by stable timestamp parsing.
- Added robust DingTalk message time parsing in `web/src/lib/time.ts`.
- Fixed root/inbox/timeline layout so the timeline body owns vertical scroll.

### Result

For the momo subscription, the valid proxy session now resolves to one session:

```json
{
  "subscription:sub_bf8086f0445f:proxy": "01e75239-f170-4c93-814e-569513140d48"
}
```

## Agent Configuration Management

### Problem

Agent prompts and runtime options were only editable by manually editing `~/.cc-stand/config.yaml`.

### Changes

- Added `PUT /api/config` to save the full cc-stand config.
- Saving config now validates, writes to disk, updates in-memory config, and broadcasts:
  - `config_changed`
  - `subscriptions_changed`
- Saving config stops existing agent runtimes so new sessions start with updated prompts/options.
- Added Runtime duration YAML marshaling so `listen_interval` remains human-readable, e.g. `10s`, instead of being persisted as nanoseconds.
- Added Web settings UI for agent template management.

Editable Agent fields:

- `type`
- `model`
- `work_dir`
- `permission_mode`
- `system_prompt`
- `options` JSON

### Conceptual Model

Agent templates define the agent's runtime identity and capability:

- Which agent implementation is used.
- Which model is used.
- Which working directory is used.
- Which permission mode and tools are allowed.
- What the base system prompt says.

Examples:

- `subscription_proxy`
- `execution`
- `momo_proxy`
- `code_review_execution`

## Subscription Rule Model

### Problem

The old `rules` field mixed two different concerns:

- How to decide whether and how to execute.
- How to reply to the subscribed person or group.

This made prompt behavior ambiguous.

### Decision

Use a two-layer model:

1. Agent Template
   - Defines agent identity, system prompt, model, tools, permissions, and working directory.

2. Subscription Instance
   - Defines the rules for one subscribed person or group.

Subscription instance rules are now split into:

- `execution_rules`
- `reply_rules`

### Changes

- Added `execution_rules` and `reply_rules` to `dingconfig.SubscriptionConfig`.
- Kept legacy `rules` for compatibility.
- `ApplyDefaults()` migrates old `rules` into `reply_rules` when `reply_rules` is empty.
- New subscriptions write both new fields.
- The subscription inspector UI now edits:
  - Execution rules
  - Reply rules
- The add subscription dialog now asks for:
  - Execution rules
  - Reply rules

### Prompt Behavior

Initial proxy prompt now receives both fields:

- `execution_rules` guides whether to execute, task rewriting, execution boundaries, and clarification conditions.
- `reply_rules` guides direct replies and final reply drafts.

Execution prompt receives:

- `task`
- `execution_rules`
- limited source context depending on subscription mode.

Final proxy prompt receives:

- `reply_rules`
- original message
- execution result
- user control-panel instructions

### Current momo Migration

The previous rule:

```text
根据上下文，模拟我的语气，少文字，多次发
```

was migrated to:

```yaml
reply_rules: |
  根据上下文，模拟我的语气，少文字，多次发
execution_rules: ""
```

## API and Frontend Changes

### Backend

Important changed files:

- `bridge/server.go`
  - Create subscription ID generation.
  - `PUT /api/config`.
  - in-process daemon start/stop/status.
  - state reload for read endpoints.

- `bridge/engine.go`
  - agent runtime reset after config updates.
  - empty text event filtering.

- `bridge/store.go`
  - store reload support.

- `bridge/prompts.go`
  - split prompt logic for execution and reply rules.

- `dingconfig/config.go`
  - YAML runtime duration marshaling.
  - `execution_rules` / `reply_rules`.
  - compatibility migration from `rules` to `reply_rules`.

- `bridge/server_test.go`
  - regression coverage for subscription id generation.
  - validation failure not mutating config.
  - inbox reload from externally-written state.
  - config PUT saving agent prompt changes.

### Frontend

Important changed files under `web/src`:

- `routes/settings.tsx`
  - Agent template configuration UI.

- `components/inspector/subscription-inspector.tsx`
  - Subscription instance rule editing split into execution/reply rules.

- `components/sidebar/add-subscription-dialog.tsx`
  - New subscription flow split into execution/reply rules.

- `lib/sessions.ts`
  - Runtime session grouping fixes.

- `lib/time.ts`
  - Robust DingTalk timestamp parsing.

- `components/timeline/*`
  - Timestamp usage and scroll behavior fixes.

- `routes/root.tsx`, `routes/inbox.tsx`, `styles/globals.css`
  - Stable app height and scroll ownership.

## Verification Performed

Commands run successfully during the iteration:

```bash
go test ./bridge
go test ./dingconfig ./bridge
npm run build
```

Additional runtime checks:

- Confirmed `/api/daemon/status` returns the server PID for in-process daemon.
- Confirmed `/api/sessions` shows the expected momo proxy session mapping.
- Confirmed `/api/config` GET/PUT round trip works.
- Confirmed `~/.cc-stand/config.yaml` keeps `listen_interval: 10s`.
- Confirmed deployed frontend bundle includes the new settings and split rule UI.

## Known Issues and Follow-Ups

- Full `go test ./...` has unrelated failures outside this iteration scope, including existing agent package tests and command package build/test issues.
- `web/` is currently untracked in git status in this workspace; treat it carefully before staging.
- Local Playwright was unavailable in `web/node_modules`, so visual QA was limited to build checks and served bundle inspection rather than automated screenshots.
- Current model configuration has produced API authorization errors for `pitaya-03-20`; this is configuration/provider related, not caused by the UI/runtime changes.
- The old `rules` field remains for compatibility. A later cleanup can hide it from all APIs or remove it after migration is complete.

## Current Product Model

The intended model after this iteration:

```text
Agent Template
  - system_prompt
  - model
  - work_dir
  - permission_mode
  - options

Subscription Instance
  - source person/group
  - mode
  - send_policy
  - proxy_agent template
  - execution_agent template
  - execution_rules
  - reply_rules
```

This keeps reusable agent capability separate from per-person or per-group behavior.
