import {
  createContext, forwardRef, useContext, useEffect, useId, useLayoutEffect, useRef, useState,
  type CSSProperties, type ComponentPropsWithoutRef, type Dispatch, type ReactNode, type RefObject, type SetStateAction,
} from "react"
import { Maximize, Minimize, Pin, PinOff } from "lucide-react"
import { Button } from "@/components/ui/button"
import { DialogPortalContainer } from "@/components/ui/dialog"
import { cn } from "@/lib/utils"
import "./SurfaceFrame.css"

type Dock = { active?: string; select: Dispatch<SetStateAction<string | undefined>> }
const defaultDockPercent = 60
const DockContext = createContext<Dock | null>(null)

// 定位容器在消息滚动区外。只给原卡片换位置，重新挂载 iframe 会重启应用。
export const SurfaceDock = forwardRef<HTMLDivElement, ComponentPropsWithoutRef<"div">>(function SurfaceDock(props, ref) {
  const [active, select] = useState<string>()
  const [height, setHeight] = useState(defaultDockPercent)
  const area = useRef<HTMLDivElement>(null)
  const resize = (value: number) => setHeight(Math.max(25, Math.min(75, Math.round(value))))
  return <DockContext.Provider value={{ active, select }}>
    <div ref={area} className="relative flex min-h-0 min-w-0 flex-1 flex-col"
      style={{ "--dock-height": height + "%" } as CSSProperties}>
      {active && <div className="flex h-[var(--dock-height)] shrink-0 items-end">
        <div role="separator" tabIndex={0} aria-label="调整停靠高度" aria-orientation="horizontal"
          aria-valuemin={25} aria-valuemax={75} aria-valuenow={height}
          className="group relative z-20 flex h-3 w-full translate-y-1/2 cursor-row-resize touch-none items-center justify-center focus-visible:outline-primary"
          onPointerDown={e => e.currentTarget.setPointerCapture(e.pointerId)}
          onPointerMove={e => {
            if (!e.currentTarget.hasPointerCapture(e.pointerId)) return
            const bounds = area.current!.getBoundingClientRect()
            resize(100 * (e.clientY - bounds.top) / bounds.height)
          }}
          onDoubleClick={() => setHeight(defaultDockPercent)}
          onKeyDown={e => {
            if (e.key !== "ArrowUp" && e.key !== "ArrowDown") return
            e.preventDefault()
            resize(height + (e.key === "ArrowUp" ? -5 : 5))
          }}>
          <span className="h-1 w-10 rounded-full bg-border-strong group-hover:bg-primary group-active:bg-primary" />
        </div>
      </div>}
      <div {...props} ref={ref} />
    </div>
  </DockContext.Provider>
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

// 独占一张卡的应用可以指定内容高度。停靠区不足时等比缩放，避免裁掉底部操作。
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

export function SurfaceFrame({ label, heading, children, container }: {
  label: string
  heading: ReactNode
  children: ReactNode
  container?: RefObject<HTMLElement>
}) {
  const local = useRef<HTMLElement>(null)
  const node = container ?? local
  const dock = useContext(DockContext)
  const id = useId()
  const pinned = dock?.active === id
  const select = dock?.select
  useEffect(() => {
    if (pinned) return () => select?.(current => current === id ? undefined : current)
  }, [pinned, select, id])
  const { full, enter, exit } = useFullscreen(node)
  const mode = full ? "fullscreen" : pinned ? "docked" : "inline"
  useFitApp(node, mode !== "inline")
  const pinLabel = pinned ? "取消停靠" : "停靠到对话顶部"
  const fullLabel = full ? "退出全屏" : "全屏"
  const PinIcon = pinned ? PinOff : Pin
  const FullIcon = full ? Minimize : Maximize
  return <DialogPortalContainer.Provider value={full ? node.current : null}>
    <section ref={node} aria-label={label} data-surface-mode={mode}
      className={cn("min-w-0 whitespace-normal bg-surface text-text-primary [overflow-wrap:anywhere]",
        mode === "inline" ? "my-2 rounded-xl border border-border p-3 shadow-sm" : "m-0! flex flex-col",
        mode === "docked" && "absolute inset-x-0 top-0 z-10 h-[var(--dock-height)] border-b border-border px-3 pb-2",
        full && "fixed inset-0 z-[90] size-full max-h-none max-w-none border-0 px-3 pb-3")}>
      <header className={cn("flex shrink-0 items-center gap-1 text-sm font-medium", mode === "inline" ? "mb-2" : "py-1")}>
        {heading}
        {dock && <Button size="icon" variant="ghost" title={pinLabel} aria-label={pinLabel}
          className={cn("shrink-0", pinned && "bg-primary-soft text-primary")}
          onClick={() => {
            if (full) exit()
            dock.select(pinned ? undefined : id)
            if (pinned) requestAnimationFrame(() => node.current?.scrollIntoView?.({ block: "nearest" }))
          }}><PinIcon className="size-4" aria-hidden /></Button>}
        <Button size="icon" variant="ghost" title={fullLabel} aria-label={fullLabel}
          className="shrink-0" onClick={full ? exit : enter}>
          <FullIcon className="size-4" aria-hidden />
        </Button>
      </header>
      <div className={cn("min-w-0 space-y-3", mode !== "inline" && "surface-viewport min-h-0 flex-1 overflow-auto overscroll-contain")}>
        {children}
      </div>
    </section>
  </DialogPortalContainer.Provider>
}
