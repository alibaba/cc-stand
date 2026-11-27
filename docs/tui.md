# cc-stand TUI (terminal control console)

`cc-stand tui` is a terminal frontend to the Bridge HTTP API — the same
contract the web console (`web/`) consumes. It lets you run the whole
个人钉钉协作流程 from a terminal, no browser/desktop app required.

## Design

- The TUI is a **client only**. It never reimplements bridge state logic; it
  drives the running `cc-stand server` over `/api/*` (see `bridge/server.go`).
- Built with Bubble Tea / Bubbles / Lipgloss (already vendored for the
  cc-connect sessions TUI).
- Code lives in `cmd/cc-stand/tui/` (presentation), wired from
  `cmd/cc-stand/tui_cmd.go` (CLI flags + preflight). Business logic stays in
  `bridge/`.
- Live updates come from the server's SSE stream (`GET /api/events`), with an
  8s polling fallback. A background manager reconnects the stream with backoff.

## Running

The TUI needs a running server (it connects, it does not embed the engine):

```bash
cc-stand server --start-daemon     # starts API + polling daemon on :8420
cc-stand tui                       # connect (reads server_addr from config)
```

Flags:

- `--url http://host:port` — connect to an explicit server URL.
- `--addr host:port` — override just the address (URL derived as http://).
- `--config <path>` — where to read `runtime.server_addr` (default config path).
- `--no-check` — skip the startup reachability preflight.

If the server is unreachable the command prints how to start it and exits
non-zero (it does not launch a blank UI).

## Screens

Top tabs switch with `1` / `2` / `3` or `tab` / `shift+tab`. `R` refreshes,
`q` quits. A status bar shows daemon ●, DWS ●, and your DingTalk self.

1. **Inbox** (`1`) — the daily driver. Three panes:
   - Subscriptions (left): `↑/↓` move, `enter`/`→` open, `n` new proxy session.
   - Timeline (center): conversation history + a Pending list; `g` loads older
     messages, `enter` jumps to the latest pending item.
   - Inspector (right): the selected round's messages, proxy decision, agent
     events, execution result, instructions and reply draft. Actions:
     `a` approve · `e` edit draft · `s` send directly · `r` add instruction ·
     `i` interrupt · `x` ignore · `p` reprocess · `c` convert-to-draft ·
     `[` / `]` cycle pending items.
2. **Runtime** (`2`) — execution sessions list + a live agent-event log fed by
   the SSE stream. `n` resets the selected session, `c` clears the log,
   `enter` toggles focus to scroll the log.
3. **Settings** (`3`) — daemon control (`S` start / `X` stop / `P` poll-once),
   DWS status with `L` login and `F` fix, and the subscription list with
   `space` to enable/disable (via a full-config round-trip). Deep config
   (rules, agents, prompts) still lives in `~/.cc-stand/config.yaml` or the web
   console.

## Text entry

Editing a draft, adding an instruction, or composing a direct send opens an
inline editor. `ctrl+s` submits, `esc` cancels. While the editor is open the
global keys are suppressed so you can type freely.
