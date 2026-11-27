import type { AgentConfig, Subscription } from "@/types/api"
import type { SessionShortcut } from "@/api/queries"

/**
 * Single source of truth for the "open this session in your own terminal"
 * command. It used to be duplicated in subscription-inspector.tsx and
 * runtime.tsx, which is how hermes drifted: one CLI rule changed and only one
 * copy learned about it.
 */

/** Per-agent CLI facts the command needs beyond the session id. */
export interface AgentResumeOptions {
  /** Resolved hermes binary (agents.<n>.options.hermes_bin), if configured. */
  hermesBin?: string
  /** Resolved cursor-agent binary (agents.<n>.options.cursor_bin), if configured. */
  cursorBin?: string
}

export function resumeCommand(
  agentType: string,
  workDir: string,
  sessionId: string,
  options: AgentResumeOptions = {},
  shortcuts: readonly SessionShortcut[] = [],
): string {
  if (!sessionId) return ""
  const dir = quoteShellValue(workDir)
  const id = quoteShellValue(sessionId)
  switch (agentType) {
    case "codex":
      return `cd ${dir} && codex resume ${id}`
    case "qoder":
      return `cd ${dir} && qodercli -r ${id}`
    case "qwenwork":
    case "pi":
      // The server owns authentication/config directory resolution and the
      // native session location; the frontend must not reconstruct either CLI.
      return shortcuts.find((row) => row.agent_type === agentType
        && row.session_id === sessionId && row.work_dir === workDir)?.resume_command || ""
    case "opencode":
      return `cd ${dir} && opencode --session ${id}`
    case "hermes":
      // cc-stand uses ACP. Interactive continuation uses the Hermes TUI;
      // hermes_bin also supports installations outside PATH.
      return `cd ${dir} && ${quoteShellPath(options.hermesBin || "hermes")} --tui --resume ${id}`
    case "openclaw":
      // Only full Gateway keys select the original agent unambiguously.
      return sessionId.startsWith("agent:") ? `cd ${dir} && openclaw tui --session ${id}` : ""
    case "loopat":
      return ""
    case "claudecode":
      return `cd ${dir} && claude --resume ${id}`
    case "cursor":
      // cursor_bin also supports installations outside PATH, mirroring hermes_bin.
      return `cd ${dir} && ${quoteShellPath(options.cursorBin || "cursor-agent")} --resume ${id}`
    default:
      return ""
  }
}

/**
 * Resolves the CLI options for one subscription role. The subscription-level
 * override wins because it bypasses the named template entirely on the backend
 * (see dingconfig.AgentConfig.ToOptions).
 */
export function agentResumeOptions(
  override: Partial<AgentConfig> | undefined,
  template: Partial<AgentConfig> | undefined,
): AgentResumeOptions {
  const sources = [override?.options, template?.options]
  const hermesBin = firstStringOption(sources, "hermes_bin")
  const cursorBin = firstStringOption(sources, "cursor_bin")
  const options: AgentResumeOptions = {}
  if (hermesBin) options.hermesBin = hermesBin
  if (cursorBin) options.cursorBin = cursorBin
  return options
}

/** Convenience wrapper for the common "subscription + agents map" shape. */
export function subscriptionResumeOptions(
  subscription: Subscription | null | undefined,
  agents: Record<string, Partial<AgentConfig>> | undefined,
  role: "proxy" | "execution",
): AgentResumeOptions {
  if (!subscription) return {}
  const override = role === "proxy" ? subscription.proxy : subscription.execution
  const templateName = (role === "proxy" ? subscription.proxy_agent : subscription.execution_agent) || ""
  return agentResumeOptions(override, templateName ? agents?.[templateName] : undefined)
}

function firstStringOption(
  sources: Array<Record<string, unknown> | undefined>,
  key: string,
): string | undefined {
  for (const source of sources) {
    const value = source?.[key]
    if (typeof value === "string" && value.trim()) return value.trim()
  }
  return undefined
}

const SHELL_SAFE = /^[A-Za-z0-9_/:=.,@%+-]+$/
/** A leading ~ must stay unquoted so the user's shell still expands it. */
const SHELL_SAFE_PATH = /^~?[A-Za-z0-9_/:=.,@%+-]+$/

export function quoteShellValue(value: string): string {
  if (SHELL_SAFE.test(value)) return value
  return `'${value.replace(/'/g, `'\\''`)}'`
}

function quoteShellPath(value: string): string {
  if (SHELL_SAFE_PATH.test(value)) return value
  return `'${value.replace(/'/g, `'\\''`)}'`
}
