export function codexThreadURL(agentType: string | undefined, sessionId: string | undefined): string {
  if (agentType?.trim().toLowerCase() !== "codex" || !sessionId || sessionId === "default") {
    return ""
  }
  return `codex://threads/${encodeURIComponent(sessionId)}`
}
