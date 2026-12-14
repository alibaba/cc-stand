export type SubscriptionGrouping = "default" | "dingtalk"

const STORAGE_KEY = "cc-stand-sidebar-grouping"

export function getStoredSubscriptionGrouping(): SubscriptionGrouping {
  if (typeof window === "undefined") return "default"
  try {
    return window.localStorage.getItem(STORAGE_KEY) === "dingtalk" ? "dingtalk" : "default"
  } catch {
    return "default"
  }
}

export function setStoredSubscriptionGrouping(grouping: SubscriptionGrouping): void {
  if (typeof window === "undefined") return
  try {
    if (grouping === "dingtalk") {
      window.localStorage.setItem(STORAGE_KEY, grouping)
    } else {
      window.localStorage.removeItem(STORAGE_KEY)
    }
  } catch {
    // 忽略隐私模式 / quota exceeded 等异常，UI 状态仍保持内存生效
  }
}
