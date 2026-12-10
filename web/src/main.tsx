import React from "react"
import ReactDOM from "react-dom/client"
import { App } from "@/app"
import { applyTheme, getStoredTheme } from "@/lib/theme"
import "@/styles/globals.css"

// 首屏前同步应用主题，避免暗色闪烁
applyTheme(getStoredTheme())

ReactDOM.createRoot(document.getElementById("root")!).render(
  <React.StrictMode>
    <App />
  </React.StrictMode>,
)
