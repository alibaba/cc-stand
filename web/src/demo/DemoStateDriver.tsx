import { useEffect, useSyncExternalStore } from "react"
import { useProcessView } from "@/stand/stands"
import { useAppStore } from "@/stores/app-store"
import { ccPanel, demoPlayer, showConversationCc } from "./controller"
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
    // 页面数据到了控件才出现：等它出现再点，最多等几轮。
    const clickWhenReady = (find: () => HTMLElement | null | undefined, then?: () => void, tries = 10) => {
      const target = find()
      if (target) { target.click(); then?.() }
      else if (tries > 0) later(() => clickWhenReady(find, then, tries - 1))
    }
    // 连着播放时 CC 页可能被点播放栏收起了（窄屏下它是浮层），或还停在上一个预览留下的编辑器、表单里：
    // 先打开它、退回列表，再点要演示的入口。
    const clickInCcList = (label: string) => clickWhenReady(() => {
      if (!showConversationCc(false)) return undefined
      const buttons = Array.from(document.querySelectorAll<HTMLButtonElement>(`${ccPanel} button`))
      const target = buttons.find((entry) => entry.textContent === label)
      if (!target) (button("返回CC 列表") ?? buttons.find((entry) => entry.textContent === "取消"))?.click()
      return target
    })
    useProcessView.setState({ expanded: !!definition.expandProcess })
    later(() => {
      switch (definition.action) {
        case "add-subscription": button("添加对话")?.click(); break
        case "connection": button("打开全局设置")?.click(); break
        case "edit-reply": (button("点击修改") ?? button("编辑回复内容") ?? button("改写草稿"))?.click(); break
        case "fullscreen-rule":
          // 工作指南先点「编辑」，编辑框右上角才有「全屏编辑」。
          clickWhenReady(() => button("编辑"), () => later(() => document.querySelector<HTMLButtonElement>('[title="全屏编辑"]')?.click()))
          break
        case "tool-events":
          // 展开工具调用，露出它的输入和结果。
          clickWhenReady(() => Array.from(document.querySelectorAll<HTMLButtonElement>('article[aria-label="Stand 处理气泡"] button[aria-expanded="false"], article[aria-label="Agent 处理气泡"] button[aria-expanded="false"]'))
            .find((entry) => /读取文件|运行命令/.test(entry.textContent ?? "")))
          break
        case "name-stand": clickInCcList("起名字"); break
        case "bind-stand": clickInCcList("绑定已有 Stand"); break
        case "toast":
          // 对话列表里每一行都能暂停对话，暂停后右下角弹出反馈。
          clickWhenReady(() => document.querySelector<HTMLElement>('aside [data-subscription-id="sub-zhou"] [aria-label="暂停对话"]'))
          break
        case "dark": document.documentElement.classList.add("dark"); break
        case "disconnected": useAppStore.setState({ sseConnected: false }); break
      }
    }, 350)

    return () => {
      if (paint) cancelAnimationFrame(paint)
      timers.forEach(clearTimeout)
      if (definition.action === "dark") document.documentElement.classList.remove("dark")
      useProcessView.setState({ expanded: false })
      if (definition.action === "disconnected") useAppStore.setState({ sseConnected: true })
    }
  }, [definition])

  return null
}
