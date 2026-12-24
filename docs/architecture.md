# cc-stand Architecture Guide

This page gives contributors a single-page map of how messages flow through `cc-stand`, where state and invariants live, and how to extend the system with a new AI Agent or messaging platform.

For deeper user workflows and detailed design specs, see [User & Agent Documentation](user-guide/README.md) and the individual `docs/*-design.md` documents.

---

## End-to-End Message Flow

```mermaid
flowchart LR
    IM["DingTalk Group / DM\n(or platform.Transport)"] --> Ingest["platform/dingtalkdws\nRead + Normalized Messages"]
    Ingest --> Engine["bridge.Engine\nPoll Cursor, Echo Filter, Dedup"]
    Engine --> Proxy["Proxy Agent\n(Persistent Session · Reasoning & Routing)"]
    Proxy -->|"cc-stand execute (New/Resume Session · ACP)"| Exec["Execution Runtime\n(Session & Workspace Isolation · 15 Agents · No IM Send)"]
    Exec -->|"Result Only"| Proxy
    Proxy -->|"cc-stand reply / act / ignore"| Plan["bridge Action Plan + Revision CAS"]
    Plan --> Gate{"send_policy\n(approval / auto / always)\n+ Outbound Dup Gate"}
    Gate -->|"approval"| Web["Web Console / TUI\nObserve, Steer, Edit & Approve"]
    Web -->|"Approve"| Deliver["platform.Transport.Deliver\n(DWS CLI Send / React / File / Todo)"]
    Gate -->|"auto / always"| Deliver
```

### Core Architectural Invariants

1. **No group bot required**: `platform/dingtalkdws` drives the official `dws` CLI under your personal login; `cc-stand` never reads, copies, or persists DWS tokens.
2. **Proxy vs. Execution isolation**:
   - **Subscription Proxy** understands conversation context, triggers `execute` when engineering work is needed, and submits an immutable Action Plan (`reply`, `ignore`, reactions, or DWS todos).
   - **Execution Agent** runs in code/workspace directories and **cannot send IM messages directly** (`CC_STAND_EXEC_ID` guards CLI send verbs fail-closed). It returns results to the Proxy, which rewrites them into your personal tone.
3. **Bridge owns all state & delivery gates**: `bridge/` is the single writer for inbox items, poll cursors, outbound echo filtering,同源 duplicate-outbound gates, and `send_policy` enforcement (`approval` by default). The Web console (`web/`) and TUI (`cmd/cc-stand/tui/`) are pure control planes over HTTP APIs.

---

## Package Ownership & Dependency Direction

```text
cmd/cc-stand  ──▶  dingconfig, bridge, selected agent/* and platform/* packages
bridge        ──▶  dingconfig, agent/runtime, platform contracts (platform/dingtalkdws via adapter interface)
web           ──▶  bridge HTTP / SSE API contract
desktop       ──▶  local cc-stand server sidecar + Web URL
```

| Directory | Responsibility |
|---|---|
| `cmd/cc-stand/` | CLI commands, flags, build stamps, server/daemon startup, embedded WebUI (`webdist`), `tui/` |
| `dingconfig/` | `~/.cc-stand/config.yaml` schema, defaults, validation, env overrides, subscription templates |
| `bridge/` | Poll loop, cursor/residency/eviction, Proxy & Execution sessions, Action Plans, `send_policy`, HTTP/SSE server |
| `bridge/eventinbox/` | Durable event inbox (`events` table in `state.db`): every outside trigger is written here before anything processes it |
| `bridge/dispatch/` | Dispatcher that hands inbox events to their handlers, processing-key helpers, and the global concurrency gate |
| `bridge/checkpoint/` | Checkpoint for management operations and CC action boundaries: endpoints name an operation, the checkpoint decides and explains |
| `bridge/heartbeat/` | Scheduling core: runs registered functions when they are due, with per-entry isolation, concurrency groups, timeouts and failure backoff |
| `agent/runtime/` | Minimal `Agent` / `AgentSession` / optional capability interfaces (`ExternalSessionDiscoverer`, `SessionRotatable`) |
| `agent/acpsession/` | Shared ACP v1 stdio lifecycle, block/event mapping, pagination, cancel & error normalization |
| `internal/oneshotcli/` | Shared runner for non-ACP single-turn streaming CLIs (`antigravity`, `qwen`) |
| `internal/cliresolve/` | Shared CLI binary resolution helpers |
| `platform/` | Platform-agnostic `Transport` and optional capability contracts (`ReactionPreparer`, `RichResolver`, etc.) |
| `platform/dingtalkdws/` | DingTalk DWS CLI adapter (read, send, echo/mention handling, rich media, todo) |
| `internal/distribution/` | Build identity (`oss` vs downstream overlay) and public endpoints |
| `internal/issue/` | `cc-stand issue` reporting backend (defaults to printable GitHub Issue report in public builds) |
| `web/` | React + Vite + TanStack + Zustand control plane + cross-language guard tests (`web/scripts/*.test.mjs`) |
| `desktop/` | Tauri shell managing local sidecar lifecycle |

`agent/*` and `platform/*` packages must never import `bridge/`, `dingconfig/`, or `cmd/cc-stand` (enforced by `scripts/check-cc-stand-boundary.sh`). The same script keeps `bridge/eventinbox`, `bridge/dispatch`, `bridge/checkpoint` and `bridge/heartbeat` independent of `bridge`, and checks that new rounds are opened only from the dispatcher's handlers. See [Event Inbox, Dispatcher and Processing Keys](event-pipeline-design.md).

---

## How to Add a New AI Agent Adapter

Before writing code, read [Agent Adapter Integration](agent-adapter-integration.md):

1. **Evaluate ACP first**: If the CLI exposes a stable ACP stdio endpoint, build on `agent/acpsession` (and declarative `acpsession.Descriptor` where applicable) instead of inventing a custom wrapper. Non-ACP single-turn streaming CLIs should reuse `internal/oneshotcli`.
2. **Create `agent/<name>/`**: Implement `agentruntime.Agent` and `agentruntime.AgentSession` (plus only the optional capabilities actually supported and verified).
3. **Wire registration**:
   - Import and register the package in `cmd/cc-stand/`
   - Add config/label support in `dingconfig/` and `web/src/lib/labels.ts`
   - Update the package boundary allowlist in `scripts/check-cc-stand-boundary.sh` and `Makefile` (`CC_STAND_BUILD_PACKAGES`)
4. **Verify**: Add deterministic L1 unit tests (no live credentials required), update `docs/agent-adapter-integration.md` and `README.md`/`README.en.md`, and run `make test-boundary-ci test-public-boundary test-unit-ci` plus `cd web && pnpm test`.

---

## How to Add a New Messaging Platform

See [Platform Plugin Design](platform-plugin-design.md) and [Plugin Guide](user-guide/plugins.md):

1. **Create `platform/<name>/`**: Implement `platform.Transport` (`Read`, `Prepare`, `Deliver`) and only the optional platform interfaces your adapter genuinely supports (e.g., `ReactionPreparer`, directory lookup, rich media).
2. **Keep state out of adapters**: Cursors, approvals, retries, `unknown` recovery, and outbound echo protection stay in `bridge/`.
3. **Register & test**: Register the factory in `platform.DefaultRegistry`, wire config defaults in `dingconfig/`, update `scripts/check-cc-stand-boundary.sh` and `Makefile`, and test with fake/mocked platform commands plus `make test-integration-ci`.
