import { useEffect, useSyncExternalStore } from "react"
import { useAppStore } from "@/stores/app-store"
import { demoPlayer } from "./controller"
import { demoDesignCases, designPlaylistId } from "./design"
import { setDemoTransportCase } from "./transport"

function button(label: string): HTMLButtonElement | undefined {
  return Array.from(document.querySelectorAll<HTMLButtonElement>("button")).find((entry) =>
    entry.getAttribute("aria-label") === label || entry.title === label || entry.textContent?.trim() === label,
  )
}

function openInspector() {
  button("展开订阅配置")?.click()
}

export function DemoStateDriver() {
  const { script, stepIndex } = useSyncExternalStore(demoPlayer.subscribe, demoPlayer.getSnapshot)
  const definition = script.id === designPlaylistId ? demoDesignCases[stepIndex] : undefined

  useEffect(() => {
    if (!definition) return
    setDemoTransportCase(definition.id)
    const url = new URL(location.href)
    url.searchParams.set("case", definition.id)
    if (url.searchParams.has("preview")) url.searchParams.delete("player")
    else url.searchParams.set("player", designPlaylistId)
    url.searchParams.set("tab", "design")
    url.searchParams.delete("design")
    url.searchParams.delete("doc")
    url.searchParams.delete("menu")
    history.replaceState(null, "", url)

    const timers: ReturnType<typeof setTimeout>[] = []
    // Reveal the preview only after the last nested action has opened its panel.
    let paint = 0
    const later = (action: () => void, delay = 120) => {
      timers.push(setTimeout(() => {
        const count = timers.length
        action()
        if (timers.length !== count || !url.searchParams.has("preview") || window.parent === window) return
        paint = requestAnimationFrame(() => {
          window.parent.postMessage({ type: "cc-stand-preview-ready", id: definition.id }, location.origin)
        })
      }, delay))
    }
    later(() => {
      switch (definition.action) {
        case "add-subscription": button("添加订阅")?.click(); break
        case "connection": button("刷新连接")?.click(); break
        case "edit-reply": (button("编辑回复内容") ?? button("改写草稿"))?.click(); break
        case "fullscreen-rule":
          openInspector()
          later(() => document.querySelector<HTMLButtonElement>('[title="全屏编辑"]')?.click())
          break
        case "delete":
          openInspector()
          later(() => {
            button("高级配置")?.click()
            later(() => button("删除订阅")?.click())
          })
          break
        case "memory":
          openInspector()
          later(() => button("Agent 知识")?.click())
          break
        case "runtime-tools":
          Array.from(document.querySelectorAll<HTMLButtonElement>("button")).find((entry) => entry.textContent?.includes("命令"))?.click()
          break
        case "toast": button("拉取消息")?.click(); break
        case "inspector": openInspector(); break
        case "dark": document.documentElement.classList.add("dark"); break
        case "disconnected": useAppStore.setState({ sseConnected: false }); break
      }
    }, 350)

    return () => {
      if (paint) cancelAnimationFrame(paint)
      timers.forEach(clearTimeout)
      if (definition.action === "dark") document.documentElement.classList.remove("dark")
      if (definition.action === "disconnected") useAppStore.setState({ sseConnected: true })
    }
  }, [definition])

  return null
}
