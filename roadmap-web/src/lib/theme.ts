// 主题持久化与解析。store 只存偏好（light/dark/system），实际生效的深浅由这里解析。
// 沿用 notifications.ts 的手写 localStorage 模式，避免引入 zustand persist 中间件。

export type Theme = "light" | "dark" | "system"

const STORAGE_KEY = "cc-stand-theme"

export function getStoredTheme(): Theme {
  const v = localStorage.getItem(STORAGE_KEY)
  if (v === "light" || v === "dark" || v === "system") return v
  return "system"
}

export function setStoredTheme(theme: Theme): void {
  localStorage.setItem(STORAGE_KEY, theme)
}

export function prefersDark(): boolean {
  return (
    typeof window !== "undefined" &&
    window.matchMedia?.("(prefers-color-scheme: dark)").matches === true
  )
}

// 把偏好解析为实际生效值
export function resolveTheme(theme: Theme): "light" | "dark" {
  if (theme === "system") return prefersDark() ? "dark" : "light"
  return theme
}

// 在 <html> 上 toggle .dark class。供 root effect 与 main 入口同步调用。
export function applyResolvedTheme(resolved: "light" | "dark"): void {
  const root = document.documentElement
  if (resolved === "dark") root.classList.add("dark")
  else root.classList.remove("dark")
}

export function applyTheme(theme: Theme): void {
  applyResolvedTheme(resolveTheme(theme))
}
