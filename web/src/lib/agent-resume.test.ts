import { describe, expect, it } from "vitest"

import { resumeCommand, subscriptionResumeOptions } from "@/lib/agent-resume"
import type { Subscription } from "@/types/api"
import type { SessionShortcut } from "@/api/queries"

function subscriptionWith(overrides: Partial<Subscription>): Subscription {
  return {
    id: "sub_a",
    name: "sub",
    platform: "dingtalkdws",
    source: { type: "user", target: "t", name: "n" },
    mode: "translate_private",
    send_policy: "approval",
    rules: "",
    execution_rules: "",
    reply_rules: "",
    ...overrides,
  } as Subscription
}

describe("resumeCommand", () => {
  it("uses the backend's credential-free QwenWork command only for the exact session and cwd", () => {
    const command = "cd /w && '/installed/cc-stand' 'qwenwork' 'resume' '--session' 's' '--auth-dir' '/shared/group'"
    const row = { agent_type: "qwenwork", session_id: "s", work_dir: "/w", resume_command: command } as SessionShortcut
    expect(resumeCommand("qwenwork", "/w", "s", {}, [row])).toBe(command)
    expect(resumeCommand("qwenwork", "/other", "s", {}, [row])).toBe("")
    expect(resumeCommand("qwenwork", "/w", "new-session", {}, [row])).toBe("")
    expect(resumeCommand("qwenwork", "/w", "s", {}, [{ ...row, agent_type: "qoder" }])).toBe("")
    expect(resumeCommand("qwenwork", "/w", "s", {}, [{ ...row, resume_command: undefined }])).toBe("")
    expect(resumeCommand("qwenwork", "/w", "s")).toBe("")
  })
  it("uses the backend-owned Pi command only for the exact native session and cwd", () => {
    const command = "backend-owned-pi-continuation --from-session-store"
    const row = { agent_type: "pi", session_id: "pi-native", work_dir: "/work/pi", resume_command: command } as SessionShortcut
    expect(resumeCommand("pi", "/work/pi", "pi-native", {}, [row])).toBe(command)
    expect(resumeCommand("pi", "/other", "pi-native", {}, [row])).toBe("")
    expect(resumeCommand("pi", "/work/pi", "other-native", {}, [row])).toBe("")
    expect(resumeCommand("pi", "/work/pi", "pi-native", {}, [{ ...row, agent_type: "codex" }])).toBe("")
    expect(resumeCommand("pi", "/work/pi", "pi-native", {}, [{ ...row, resume_command: undefined }])).toBe("")
    expect(resumeCommand("pi", "/work/pi", "pi-native")).toBe("")
  })
  it("uses a full OpenClaw Gateway key and disables unsupported identities", () => {
    expect(resumeCommand("openclaw", "/w", "agent:main:s")).toBe("cd /w && openclaw tui --session agent:main:s")
    expect(resumeCommand("openclaw", "/w", "short-id")).toBe("")
    expect(resumeCommand("unknown", "/w", "s")).toBe("")
  })
  it("uses hermes TUI resume: the one-shot entry cc-stand drives drops --resume", () => {
    const command = resumeCommand("hermes", "/tmp/work", "sess-1")
    expect(command).toBe("cd /tmp/work && hermes --tui --resume sess-1")
    expect(command).not.toMatch(/hermes --resume/)
  })

  it("points at the configured hermes_bin so installs outside PATH still work", () => {
    expect(resumeCommand("hermes", "/tmp/work", "sess-1", { hermesBin: "~/.hermes-bundle/wrapper/hermes" })).toBe(
      "cd /tmp/work && ~/.hermes-bundle/wrapper/hermes --tui --resume sess-1",
    )
  })

  it("quotes a hermes_bin that needs it", () => {
    expect(resumeCommand("hermes", "/tmp/work", "sess-1", { hermesBin: "/opt/my hermes/bin" })).toBe(
      "cd /tmp/work && '/opt/my hermes/bin' --tui --resume sess-1",
    )
  })

  it("points at the configured cursor_bin so installs outside PATH still work", () => {
    expect(resumeCommand("cursor", "/tmp/work", "sess-1", { cursorBin: "~/.cursor-local/bin/cursor-agent" })).toBe(
      "cd /tmp/work && ~/.cursor-local/bin/cursor-agent --resume sess-1",
    )
  })

  it("quotes a cursor_bin that needs it", () => {
    expect(resumeCommand("cursor", "/tmp/work", "sess-1", { cursorBin: "/opt/my cursor/agent" })).toBe(
      "cd /tmp/work && '/opt/my cursor/agent' --resume sess-1",
    )
  })

  it("keeps the other adapters' documented commands", () => {
    expect(resumeCommand("codex", "/w", "s")).toBe("cd /w && codex resume s")
    expect(resumeCommand("qoder", "/w", "s")).toBe("cd /w && qodercli -r s")
    expect(resumeCommand("qoderclicn", "/w", "s")).toBe("cd /w && qoderclicn -r s")
    expect(resumeCommand("kimi", "/w", "s")).toBe("cd /w && kimi --session s")
    expect(resumeCommand("qwen", "/w", "s")).toBe("cd /w && qwen --resume s")
    expect(resumeCommand("opencode", "/w", "s")).toBe("cd /w && opencode --session s")
    expect(resumeCommand("traecli", "/w", "s")).toBe("")
    expect(resumeCommand("antigravity", "/w", "s")).toBe("")
    expect(resumeCommand("claudecode", "/w", "s")).toBe("cd /w && claude --resume s")
    expect(resumeCommand("cursor", "/w", "s")).toBe("cd /w && cursor-agent --resume s")
  })

  it("returns nothing without a session id", () => {
    expect(resumeCommand("hermes", "/w", "")).toBe("")
  })
})

describe("subscriptionResumeOptions", () => {
  const agents = { proxy_tpl: { type: "hermes", options: { hermes_bin: "/opt/tpl/hermes" } } }

  it("resolves cursor_bin alongside hermes_bin", () => {
    const cursorAgents = { cursor_tpl: { type: "cursor", options: { cursor_bin: "/opt/tpl/cursor-agent" } } }
    const sub = subscriptionWith({ proxy_agent: "cursor_tpl" })
    expect(subscriptionResumeOptions(sub, cursorAgents, "proxy")).toEqual({ cursorBin: "/opt/tpl/cursor-agent" })
  })

  it("prefers the subscription override, which bypasses the template on the backend", () => {
    const sub = subscriptionWith({
      proxy_agent: "proxy_tpl",
      proxy: { type: "hermes", options: { hermes_bin: "/opt/override/hermes" } },
    })
    expect(subscriptionResumeOptions(sub, agents, "proxy")).toEqual({ hermesBin: "/opt/override/hermes" })
  })

  it("falls back to the named template", () => {
    const sub = subscriptionWith({ proxy_agent: "proxy_tpl" })
    expect(subscriptionResumeOptions(sub, agents, "proxy")).toEqual({ hermesBin: "/opt/tpl/hermes" })
  })

  it("returns no binary when none is configured", () => {
    expect(subscriptionResumeOptions(subscriptionWith({}), agents, "execution")).toEqual({})
    expect(subscriptionResumeOptions(null, agents, "proxy")).toEqual({})
  })
})
