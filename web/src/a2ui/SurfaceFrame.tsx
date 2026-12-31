import {
  createContext, forwardRef, useContext, useLayoutEffect, useRef, useState,
  type ComponentPropsWithoutRef, type ReactNode, type RefObject,
} from "react"
import { createPortal } from "react-dom"
import { ChevronUp, Maximize, Minimize, Minus, PanelsTopLeft } from "lucide-react"
import { Button } from "@/components/ui/button"
import { DialogPortalContainer } from "@/components/ui/dialog"
import { cn } from "@/lib/utils"
import "./SurfaceFrame.css"

const DockContext = createContext<HTMLDivElement | null>(null)

type DockProps = ComponentPropsWithoutRef<"div"> & { beforeTray?: ReactNode; compact?: boolean; floating?: boolean }

// 只将恢复入口放到输入框上方。应用留在原消息，避免移动 iframe 导致重新载入。
export const SurfaceDock = forwardRef<HTMLDivElement, DockProps>(function SurfaceDock({ beforeTray, compact, floating, ...props }, ref) {
  const [tray, setTray] = useState<HTMLDivElement | null>(null)
  return <>
    <DockContext.Provider value={tray}>
      <div {...props} ref={ref} data-surface-log="" />
    </DockContext.Provider>
    {beforeTray}
    <div className={cn("min-w-0 shrink-0", floating ? "px-3" : compact
      ? "pl-2 pr-[var(--composer-inset-right,0.5rem)]" : "px-4 sm:px-6")}>
      <div ref={setTray} role="group" aria-label="已最小化的界面"
        className={cn("mx-auto flex max-w-conversation-input gap-2 overflow-x-auto py-0.5 empty:hidden", floating && "mb-1")} />
    </div>
  </>
})

function useFullscreen(node: RefObject<HTMLElement>) {
  const [full, setFull] = useState(false)
  function exit() {
    if (document.fullscreenElement === node.current) void document.exitFullscreen()
    setFull(false)
  }
  function enter() {
    const el = node.current!
    setFull(true)
    // 系统 WebView 可能禁用原生全屏。用顶层元素避免被对话浮窗裁切。
    function expand() {
      if (el.isConnected && el.dataset.surfaceMode === "fullscreen" && el.showPopover) {
        el.popover = "manual"
        el.showPopover()
      }
    }
    if (document.fullscreenEnabled && el.requestFullscreen) void el.requestFullscreen().catch(expand)
    else queueMicrotask(expand)
  }
  useLayoutEffect(() => {
    if (!full) return
    const el = node.current!
    const changed = () => {
      if (document.fullscreenElement !== el) setFull(false)
    }
    const escape = (e: KeyboardEvent) => {
      if (e.key !== "Escape") return
      const inner = e.target instanceof Element && e.target.closest('[role="menu"], [role="dialog"]')
      if (inner && el.contains(inner)) return
      e.preventDefault()
      e.stopPropagation()
      exit()
    }
    document.addEventListener("fullscreenchange", changed)
    window.addEventListener("keydown", escape, true)
    return () => {
      el.removeAttribute("popover")
      document.removeEventListener("fullscreenchange", changed)
      window.removeEventListener("keydown", escape, true)
    }
  }, [full, node])
  return { full, enter, exit }
}

// 独占一张卡的应用在全屏时等比缩放，避免裁掉底部操作。
function useFitApp(node: RefObject<HTMLElement>, expanded: boolean) {
  useLayoutEffect(() => {
    if (!expanded || typeof ResizeObserver === "undefined") return
    const section = node.current!
    let observer: ResizeObserver | undefined
    function watch() {
      const frame = section.querySelector<HTMLIFrameElement>('a2ui-mcp-app[data-a2ui-id="root"] > iframe')
      if (!frame) return
      const app = frame.parentElement!
      observer?.disconnect()
      observer = new ResizeObserver(() => {
        const scale = Math.min(1, app.clientHeight / frame.offsetHeight)
        if (scale > 0) section.style.setProperty("--app-scale", String(scale))
      })
      observer.observe(app)
      observer.observe(frame)
    }
    watch()
    section.addEventListener("load", watch, true)
    return () => {
      section.removeEventListener("load", watch, true)
      observer?.disconnect()
      section.style.removeProperty("--app-scale")
    }
  }, [node, expanded])
}

function SurfaceTools({ full, children }: { full: boolean; children: ReactNode }) {
  const [open, setOpen] = useState(true)
  const tools = useRef<HTMLDivElement>(null)
  const timer = useRef<number>()

  // 指针直接进入跨域 iframe 时可能收不到离开事件，停止操作后也要让出页面。
  function hideLater(delay = 2000) {
    window.clearTimeout(timer.current)
    timer.current = window.setTimeout(() => {
      if (!tools.current?.querySelector(':focus-visible, [role="menu"]')) setOpen(false)
    }, delay)
  }

  useLayoutEffect(() => {
    if (!full) return
    setOpen(true)
    hideLater()
    return () => window.clearTimeout(timer.current)
  }, [full])

  return <div ref={tools} className={full ? "surface-tools" : "contents"}
    onPointerMove={e => {
      if (full && e.pointerType === "mouse") {
        if (!open) setOpen(true)
        hideLater()
      }
    }}
    onPointerLeave={e => { if (full && e.pointerType === "mouse") hideLater(400) }}
    onBlur={e => {
      if (full && !e.currentTarget.contains(e.relatedTarget)) hideLater(400)
    }}>
    {full && <button type="button" aria-label="显示全屏工具栏" aria-expanded={open}
      className={open ? "sr-only" : "surface-handle"} tabIndex={open ? -1 : 0}
      onClick={() => { setOpen(true); hideLater() }} />}
    <div className={cn("flex items-center", full ? "surface-actions" : "gap-1")} hidden={full && !open}>
      {children}
    </div>
  </div>
}

export function SurfaceFrame({ label, heading, actions, children, container, inviteTitle }: {
  label: string
  heading: ReactNode
  actions?: ReactNode
  children: ReactNode
  container?: RefObject<HTMLElement>
  inviteTitle?: string
}) {
  const local = useRef<HTMLElement>(null)
  const node = container ?? local
  const tray = useContext(DockContext)
  const trayLabel = inviteTitle || label
  const [minimized, setMinimized] = useState(false)
  const { full, enter, exit } = useFullscreen(node)
  const mode = full ? "fullscreen" : minimized ? "minimized" : "inline"
  useFitApp(node, full)
  const fullLabel = full ? "退出全屏" : "全屏"
  const FullIcon = full ? Minimize : Maximize
  const minimizeButton = useRef<HTMLButtonElement>(null)
  const restoreButton = useRef<HTMLButtonElement>(null)

  function minimize() {
    if (full) exit()
    setMinimized(true)
    requestAnimationFrame(() => restoreButton.current?.focus())
  }
  function restore() {
    setMinimized(false)
    requestAnimationFrame(() => {
      minimizeButton.current?.focus({ preventScroll: true })
      // 只滚动当前窗格的消息列表，保持对话标题和输入区原位。
      const card = node.current
      const log = card?.closest<HTMLElement>("[data-surface-log]")
      if (card && log) log.scrollTop += card.getBoundingClientRect().top - log.getBoundingClientRect().top - 8
    })
  }

  return <DialogPortalContainer.Provider value={full ? node.current : null}>
    <section ref={node} aria-label={label} data-surface-mode={mode} hidden={mode === "minimized"}
      className={cn("min-w-0 whitespace-normal bg-surface text-text-primary [overflow-wrap:anywhere]",
        full ? "fixed inset-0 z-[90] m-0! flex size-full max-h-none max-w-none flex-col border-0 p-0"
          : "my-2 rounded-xl border border-border p-3 shadow-sm")}>
      <header className={cn("flex shrink-0 items-center gap-1 text-sm font-medium", !full && "mb-2")}>
        <div className={cn("flex min-w-0 flex-1 items-center gap-1", full && "surface-heading")}>{heading}</div>
        <SurfaceTools full={full}>
          {actions}
          <div className="flex shrink-0 items-center">
            {tray && <Button ref={minimizeButton} size="icon" variant="ghost" title="最小化到输入框上方" aria-label="最小化"
              className="size-7" onClick={minimize}><Minus className="size-4" aria-hidden /></Button>}
            <Button size="icon" variant="ghost" title={fullLabel} aria-label={fullLabel}
              className="size-7" onClick={full ? exit : enter}>
              <FullIcon className="size-4" aria-hidden />
            </Button>
          </div>
        </SurfaceTools>
      </header>
      <div className={cn("min-w-0 space-y-3", full && "surface-viewport min-h-0 flex-1 overflow-auto overscroll-contain")}>
        {children}
      </div>
    </section>
    {inviteTitle && mode === "minimized" && <button type="button" onClick={restore}
      className="inline max-w-full cursor-pointer truncate align-bottom font-medium text-primary hover:underline">
      {inviteTitle}
    </button>}
    {tray && minimized && createPortal(
      <div className="flex max-w-full shrink-0 items-center rounded-xl border border-border bg-surface text-text-secondary">
        <Button ref={restoreButton} variant="ghost" aria-label={"恢复 " + trayLabel} title={trayLabel}
          className="h-8 min-w-0 gap-2 rounded-l-xl px-2.5 text-xs" onClick={restore}>
          <PanelsTopLeft className="size-3.5 shrink-0 text-primary" aria-hidden />
          <span className="max-w-52 truncate text-text-primary">{trayLabel}</span>
          <ChevronUp className="size-3.5 shrink-0" aria-hidden />
        </Button>
        <Button size="icon" variant="ghost" aria-label={"全屏 " + trayLabel} title="全屏"
          className="shrink-0 rounded-r-xl" onClick={enter}><Maximize className="size-3.5" aria-hidden /></Button>
      </div>, tray)}
  </DialogPortalContainer.Provider>
}
