import { useEffect, useSyncExternalStore } from "react"
import { useAppStore } from "@/stores/app-store"
import { demoPlayer, showConversationSettings } from "./controller"
import { demoDesignCases, designPlaylistId } from "./design"
import { setDemoTransportCase } from "./transport"

function button(label: string): HTMLButtonElement | undefined {
  return Array.from(document.querySelectorAll<HTMLButtonElement>("button")).find((entry) =>
    entry.getAttribute("aria-label") === label || entry.title === label || entry.textContent?.trim() === label,
  )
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
    // 对话侧栏的「设置」页要点几下才打开，打开后再接着操作。
    const openSettings = (then?: () => void, tries = 10) => {
      if (showConversationSettings(true)) then?.()
      else if (tries > 0) later(() => openSettings(then, tries - 1))
    }
    later(() => {
      switch (definition.action) {
        case "add-subscription": button("添加对话")?.click(); break
        case "connection": button("打开全局设置")?.click(); break
        case "edit-reply": (button("点击修改") ?? button("编辑回复内容") ?? button("改写草稿"))?.click(); break
        case "fullscreen-rule":
          openSettings(() => later(() => document.querySelector<HTMLButtonElement>('[title="全屏编辑"]')?.click()))
          break
        case "delete":
          openSettings(() => later(() => {
            button("高级配置")?.click()
            later(() => {
              button("删除订阅")?.click()
              // 确认区在面板最下面，只滚动面板把它露出来。
              later(() => button("确认删除")?.closest(".overflow-y-auto")?.scrollBy(0, innerHeight))
            })
          }))
          break
        case "memory":
          openSettings(() => later(() => button("Agent 知识")?.click()))
          break
        case "runtime-tools":
          Array.from(document.querySelectorAll<HTMLButtonElement>("button")).find((entry) => entry.textContent?.includes("命令"))?.click()
          break
        case "toast":
          // 「拉取消息」在会话菜单里，点完把菜单收起。
          button("会话菜单")?.click()
          later(() => {
            button("拉取消息")?.click()
            later(() => document.querySelector<HTMLButtonElement>('[aria-label="会话菜单"][aria-expanded="true"]')?.click())
          })
          break
        case "inspector": openSettings(); break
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
