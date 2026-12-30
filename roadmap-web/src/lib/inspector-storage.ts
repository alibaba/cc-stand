// 订阅配置面板（右侧 inspector）的显示状态持久化。
// 用户显式切换的偏好写入 localStorage，跨会话保持。
const STORAGE_KEY = "cc-stand-inspector-open"

export function getStoredInspectorOpen(): boolean {
  if (typeof window === "undefined") return true
  try {
    const value = window.localStorage.getItem(STORAGE_KEY)
    if (value === null) return true
    return value !== "false"
  } catch {
    return true
  }
}

export function setStoredInspectorOpen(open: boolean): void {
  if (typeof window === "undefined") return
  try {
    window.localStorage.setItem(STORAGE_KEY, String(open))
  } catch {
    // 忽略隐私模式 / quota exceeded 等异常，UI 状态仍保持内存生效
  }
}
