import { useLayoutEffect, useRef, useState, type HTMLAttributes, type ReactNode } from "react"
import { createPortal } from "react-dom"
import { ArrowUpRight, BookOpen, Bot, Check, LayoutPanelLeft, MessageCircle, PencilLine, Plus, Trash2 } from "lucide-react"
import { SidebarWidthHandle } from "@/components/sidebar/resize-handle"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogTitle } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import { isIMEComposing } from "@/lib/ime"
import { cn } from "@/lib/utils"
import type { LayoutAction, LayoutState, Resource } from "./model"

export const resources = {
  stand: { label: "Stand", icon: Bot, tone: "text-primary bg-primary-soft" },
  conversation: { label: "对话", icon: MessageCircle, tone: "text-sky-700 bg-sky-500/10 dark:text-sky-300" },
  knowledge: { label: "知识库", icon: BookOpen, tone: "text-amber-700 bg-amber-500/10 dark:text-amber-300" },
}

export const iconButton = "grid size-7 shrink-0 cursor-pointer place-items-center rounded-md text-text-muted hover:bg-surface-muted hover:text-text-primary focus-visible:outline-2 focus-visible:outline-primary disabled:pointer-events-none disabled:opacity-40"

export type Option = { label: string; ariaLabel?: string; icon?: typeof Plus; run: () => void; selected?: boolean; danger?: boolean; group?: string }

export function Menu({ label, children, options, className }: {
  label: string; children: ReactNode; options: Option[]; className?: string
}) {
  const [trigger, setTrigger] = useState<HTMLButtonElement>()
  return <>
    <button type="button" title={label} aria-label={label} aria-haspopup="menu" aria-expanded={!!trigger}
      className={cn(iconButton, "aria-expanded:bg-primary-soft aria-expanded:text-primary", className)}
      onClick={event => setTrigger(trigger ? undefined : event.currentTarget)}>{children}</button>
    {trigger && <MenuPanel trigger={trigger} label={label} options={options} close={setTrigger} />}
  </>
}

type Point = { x: number; y: number }
type MenuTarget = { trigger: HTMLElement; label: string; options: Option[]; point?: Point }

export function useContextMenu() {
  const [target, setTarget] = useState<MenuTarget>()
  const press = useRef<Point & { timer: number }>()
  function cancelPress() {
    window.clearTimeout(press.current?.timer)
    press.current = undefined
  }
  useLayoutEffect(() => cancelPress, [])

  function bind(label: string, options: Option[]): HTMLAttributes<HTMLElement> {
    function show(trigger: HTMLElement, x: number, y: number) {
      cancelPress()
      setTarget({ trigger, label, options, point: { x, y } })
    }
    return {
      "aria-haspopup": "menu",
      "aria-keyshortcuts": "Shift+F10",
      onContextMenu(event) {
        event.preventDefault()
        event.stopPropagation()
        show(event.currentTarget, event.clientX, event.clientY)
      },
      onKeyDown(event) {
        if (event.key !== "ContextMenu" && !(event.shiftKey && event.key === "F10")) return
        event.preventDefault()
        event.stopPropagation()
        const rect = event.currentTarget.getBoundingClientRect()
        show(event.currentTarget, rect.left + 8, rect.bottom)
      },
      onPointerDown(event) {
        cancelPress()
        if (event.pointerType !== "touch" || !event.isPrimary) return
        const { currentTarget, clientX: x, clientY: y } = event
        const timer = window.setTimeout(() => show(currentTarget, x, y), 450)
        press.current = { x, y, timer }
      },
      onPointerMove(event) {
        const start = press.current
        if (start && Math.hypot(start.x - event.clientX, start.y - event.clientY) > 8) cancelPress()
      },
      onPointerCancel: cancelPress,
      onPointerUp: cancelPress,
    }
  }
  return { bind, panel: target && <MenuPanel {...target} close={setTarget} /> }
}

function MenuPanel({ trigger, label, options, point, close }: MenuTarget & { close: (value: undefined) => void }) {
  const panel = useRef<HTMLDivElement>(null)
  useLayoutEffect(() => {
    const origin = trigger.getBoundingClientRect()
    const menu = panel.current!
    const left = Math.max(6, Math.min(point?.x ?? origin.left, window.innerWidth - menu.offsetWidth - 6))
    const below = point?.y ?? origin.bottom + 4
    const top = below + menu.offsetHeight + 6 <= window.innerHeight
      ? below : Math.max(6, (point?.y ?? origin.top) - menu.offsetHeight - 4)
    menu.style.left = left + "px"
    menu.style.top = top + "px"
    menu.querySelector("button")?.focus({ preventScroll: true })
    const outside = (event: Event) => {
      if (event.target instanceof Node && (menu.contains(event.target) || (!point && trigger.contains(event.target)))) return
      close(undefined)
    }
    // 长按松手时取消浏览器补发的鼠标事件，避免焦点回跳或误选菜单项。
    const endPress = (event: TouchEvent) => event.preventDefault()
    if (point) trigger.addEventListener("touchend", endPress, { passive: false, once: true })
    document.addEventListener("pointerdown", outside, true)
    document.addEventListener("focusin", outside)
    window.addEventListener("resize", outside)
    window.addEventListener("blur", outside)
    window.addEventListener("scroll", outside, true)
    return () => {
      trigger.removeEventListener("touchend", endPress)
      document.removeEventListener("pointerdown", outside, true)
      document.removeEventListener("focusin", outside)
      window.removeEventListener("resize", outside)
      window.removeEventListener("blur", outside)
      window.removeEventListener("scroll", outside, true)
    }
  }, [trigger, point, close])

  return createPortal(<div ref={panel} role="menu" aria-label={label}
      className={cn("fixed z-[75] max-h-[min(65vh,26rem)] max-w-[95vw] overflow-auto bg-surface p-1 text-sm shadow-lg",
        point ? "w-max min-w-44 max-w-[min(95vw,16rem)] rounded-lg text-text-secondary ring-1 ring-border/50"
          : "w-56 rounded-xl border border-border text-text-primary")}
      onKeyDown={event => {
        if (event.key === "Escape") {
          event.stopPropagation()
          event.preventDefault()
          trigger.focus({ preventScroll: true })
          close(undefined)
        }
        if (event.key !== "ArrowUp" && event.key !== "ArrowDown") return
        event.preventDefault()
        const items = [...event.currentTarget.querySelectorAll("button")]
        const index = items.indexOf(document.activeElement as HTMLButtonElement)
        items[(index + (event.key === "ArrowDown" ? 1 : -1) + items.length) % items.length]?.focus()
      }}>
      {options.map(({ label, ariaLabel, run, icon: Icon, selected, danger, group }, i) => (
        <div key={i}>
          {group && <p className="mt-1 border-t border-border px-2.5 py-1.5 text-xs text-text-muted">{group}</p>}
          <button type="button" role="menuitem" aria-label={ariaLabel} onClick={() => {
            trigger.focus({ preventScroll: true })
            close(undefined)
            run()
          }} className={cn("flex min-h-8 w-full cursor-pointer items-center gap-2 rounded-md px-2.5 py-1.5 text-left hover:bg-surface-muted focus-visible:bg-surface-muted focus-visible:outline-none",
            selected && "font-medium text-primary", danger && "text-destructive")}>
            {Icon && <Icon size={15} aria-hidden className="shrink-0" />}
            <span className="truncate">{label}</span>
            {selected && <Check size={14} className="ml-auto shrink-0" aria-hidden />}
          </button>
        </div>
      ))}
    </div>, trigger.closest('[role="dialog"]') ?? document.body)
}

export type Edit = { title: string; initial: string; save: (name: string) => void }

export function TabNameInput({ name, children, onFinish }: {
  name: string; children: ReactNode; onFinish: (value: string, focusTab: boolean) => void
}) {
  const [draft, setDraft] = useState(name)
  const key = useRef<string>()
  // 用提交后的名称和窗格数占位，避免失焦时相邻的标签或“＋”在鼠标松开前移位。
  return <span className="relative flex h-full items-center px-2 font-medium">
    <span aria-hidden className="invisible flex items-center gap-1.5">
      <span className="max-w-24 truncate sm:max-w-40">{draft.trim() || name}</span>
      {children}
    </span>
    <input autoFocus aria-label="标签名称" className="absolute inset-1 min-w-0 rounded-md bg-surface px-1 outline-none ring-1 ring-primary"
      value={draft} onFocus={event => event.currentTarget.select()} onChange={event => setDraft(event.currentTarget.value)}
      onBlur={() => onFinish(key.current === "Escape" ? name : draft.trim(), !!key.current)}
      onKeyDown={event => {
        if (isIMEComposing(event) || (event.key !== "Enter" && event.key !== "Escape")) return
        event.preventDefault()
        key.current = event.key
        event.currentTarget.blur()
      }} />
  </span>
}

export function NameDialog({ edit, close }: { edit: Edit; close: () => void }) {
  const [name, setName] = useState(edit.initial)
  return <Dialog open onOpenChange={opened => { if (!opened) close() }}>
    <DialogContent className="w-[min(92vw,24rem)]" aria-describedby={undefined}>
      <DialogTitle>{edit.title}</DialogTitle>
      <form className="mt-5 space-y-5" onSubmit={event => {
        event.preventDefault()
        if (!name.trim()) return
        edit.save(name.trim())
        close()
      }}>
        <Input autoFocus aria-label="名称" value={name} onFocus={event => event.target.select()}
          onChange={event => setName(event.target.value)} placeholder="输入名称" />
        <div className="flex justify-end gap-2">
          <Button type="button" variant="secondary" onClick={close}>取消</Button>
          <Button type="submit" disabled={!name.trim()}>确定</Button>
        </div>
      </form>
    </DialogContent>
  </Dialog>
}

export function EmptyTab({ pick }: { pick: (kind: Resource["kind"]) => void }) {
  return <div className="absolute inset-0 grid overflow-auto rounded-xl border border-border bg-surface p-5">
    <div className="mx-auto my-auto w-full max-w-md text-center">
      <div className="mx-auto mb-5 grid h-[78px] w-[124px] rotate-[-4deg] grid-cols-[3fr_2fr] gap-1 rounded-xl border border-border bg-surface p-1.5 shadow-[0_8px_20px_-10px_rgba(36,100,92,0.32)]" aria-hidden>
        <div className="flex flex-col justify-between rounded-md bg-primary-soft p-2 text-primary">
          <Bot size={16} /><div className="space-y-1"><div className="h-1 w-9 rounded bg-primary/35" /><div className="h-1 w-6 rounded bg-primary/20" /></div>
        </div>
        <div className="grid gap-1"><span className="grid place-items-center rounded bg-sky-500/10 text-sky-600"><MessageCircle size={13} /></span>
          <span className="grid place-items-center rounded bg-amber-500/10 text-amber-600"><BookOpen size={13} /></span></div>
      </div>
      <h1 className="text-xl font-semibold tracking-tight">打开第一个窗格</h1>
      <div className="mt-6 grid gap-2 sm:grid-cols-3">
        {(Object.keys(resources) as Resource["kind"][]).map(kind => {
          const { label, icon: Icon, tone } = resources[kind]
          return <button key={kind} type="button" aria-label={"打开" + label} onClick={() => pick(kind)}
            className="group flex cursor-pointer items-center gap-2 rounded-xl border border-border bg-surface p-3 font-medium text-text-primary transition-colors hover:border-primary/40 hover:bg-primary-soft/50 focus-visible:outline-primary">
            <span className={cn("grid size-8 shrink-0 place-items-center rounded-lg", tone)}><Icon size={17} /></span>
            {label}<ArrowUpRight size={14} aria-hidden className="ml-auto text-text-subtle group-hover:text-primary" />
          </button>
        })}
      </div>
    </div>
  </div>
}

export function WorkspaceList({ layout, mode, dispatch, edit }: {
  layout: LayoutState; mode: "list" | "icons" | "drawer"; dispatch: (action: LayoutAction) => void; edit: (value: Edit) => void
}) {
  const context = useContextMenu()
  const icons = mode === "icons"
  const current = useRef<HTMLButtonElement>(null)
  useLayoutEffect(() => {
    current.current?.scrollIntoView?.({ block: "nearest" })
  }, [layout.activeWorkspaceId, mode])

  return <nav aria-label={icons ? "工作区快捷切换" : "工作区列表"} className={cn("relative flex min-h-0 shrink-0 flex-col bg-surface pb-24",
    mode === "drawer" ? "flex-1" : "border-r border-border/70",
    mode === "list" && "w-app-sidebar max-w-[32%]", icons && "w-[52px]")}>
    <div className={cn("flex h-12 shrink-0 items-center", icons ? "justify-center" : "justify-between pl-4.5 pr-3")}>
      {!icons && <span className="text-sm font-semibold text-text-primary">工作区</span>}
      <button type="button" className={iconButton} aria-label="新建工作区" title="新建工作区"
        onClick={() => edit({ title: "新建工作区", initial: "", save: name => dispatch({ type: "addWorkspace", name }) })}>
        <Plus size={16} />
      </button>
    </div>
    <div className={cn("min-h-0 overflow-y-auto px-2", icons ? "space-y-1 [scrollbar-width:none]" : "space-y-0.5")}>
      {layout.workspaces.map(({ id, name, tabs }) => {
        const active = id === layout.activeWorkspaceId
        const choose = <button key={id} type="button" ref={active ? current : undefined} aria-current={active || undefined}
          aria-label={name} title={icons ? undefined : name}
          {...context.bind("工作区选项 · " + name, [
            { label: "重命名工作区", icon: PencilLine, run: () => edit({ title: "重命名工作区", initial: name,
              save: value => dispatch({ type: "renameWorkspace", id, name: value }) }) },
            { label: "删除工作区", icon: Trash2, danger: true, run: () => dispatch({ type: "removeWorkspace", id }) },
          ])}
          className={cn("flex h-9 min-w-0 cursor-pointer select-none items-center rounded-lg text-sm focus-visible:-outline-offset-2 focus-visible:outline-primary [-webkit-touch-callout:none]",
            icons ? "w-9 justify-center hover:bg-surface-muted" : "w-full gap-2 px-2 text-left",
            !icons && (active ? "bg-primary-soft text-primary" : "text-text-secondary hover:bg-surface-muted"),
            active && "font-medium")}
          onClick={() => dispatch({ type: "selectWorkspace", id })}>
          <span aria-hidden className={cn("grid shrink-0 place-items-center rounded-lg font-semibold",
            icons ? "size-8 text-sm" : "size-5 text-xs",
            active ? "bg-primary text-primary-foreground" : "bg-surface-muted text-text-secondary")}>
            {name === "我的工作区" ? <LayoutPanelLeft size={icons ? 17 : 14} /> : Array.from(name)[0]?.toUpperCase()}
          </span>
          {!icons && <span className="truncate">{name}</span>}
          {!icons && tabs.length > 1 && <span aria-hidden title={tabs.length + " 个标签"} className="ml-auto text-xs tabular-nums text-text-muted">{tabs.length}</span>}
        </button>
        if (icons) return <Tooltip key={id}>
          <TooltipTrigger asChild>{choose}</TooltipTrigger>
          <TooltipContent side="right" sideOffset={10} className="max-w-60 break-words">{name}</TooltipContent>
        </Tooltip>
        return choose
      })}
    </div>
    {context.panel}
    {mode === "list" && <SidebarWidthHandle />}
  </nav>
}
