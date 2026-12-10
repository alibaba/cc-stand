const COLLAPSE_KEY = "cc-stand-call-history-collapse"

export function isCallHistoryCollapseEnabled(): boolean {
  return localStorage.getItem(COLLAPSE_KEY) !== "false"
}

export function setCallHistoryCollapseEnabled(v: boolean): void {
  localStorage.setItem(COLLAPSE_KEY, v ? "true" : "false")
}
