import React from "react"
import ReactDOM from "react-dom/client"
import { App, createAppRouter } from "@/app"
import { applyTheme, getStoredTheme } from "@/lib/theme"
import "./main.css"

// 首屏前同步应用主题，避免暗色闪烁
applyTheme(getStoredTheme())

// 兼容旧版控制台的帮助书签，帮助页由独立站点提供。
if (location.pathname === "/help/demo" || location.pathname === "/help/demo/") {
  const help = new URL(import.meta.env.VITE_HELP_URL || "https://alibaba.github.io/cc-stand/help.html", location.href)
  help.search = location.search
  help.hash = location.hash
  location.replace(help)
} else {
  const router = createAppRouter()
  ReactDOM.createRoot(document.getElementById("root")!).render(
    <React.StrictMode>
      <App router={router} />
    </React.StrictMode>,
  )
}
