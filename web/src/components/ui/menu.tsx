import { useEffect, useLayoutEffect, useRef, useState, type ComponentType, type KeyboardEvent, type MouseEvent } from "react"
import { createPortal } from "react-dom"
import { MoreHorizontal } from "lucide-react"
import { cn } from "@/lib/utils"

export type MenuItem = "separator" | {
  label: string
  icon?: ComponentType<{ className?: string }>
  destructive?: boolean
  onSelect: () => void
}

/** 菜单弹在哪：视口坐标 */
export type MenuPosition = { x: number; y: number }

/** 弹出菜单：右键、行内「⋮」和页面「⋯」共用。方向键移动，Enter 选中，Esc 或点别处关闭 */
export function Menu({ at, label, items, onClose }: { at: MenuPosition; label: string; items: MenuItem[]; onClose: (escaped?: boolean) => void }) {
  const panel = useRef<HTMLDivElement>(null)
  const [place, setPlace] = useState(at)

  useLayoutEffect(() => {
    const box = panel.current?.getBoundingClientRect()
    if (!box) return
    // 靠近右边、下边时往回收，不超出窗口
    setPlace({
      x: Math.max(8, Math.min(at.x, window.innerWidth - box.width - 8)),
      y: Math.max(8, Math.min(at.y, window.innerHeight - box.height - 8)),
    })
  }, [at.x, at.y])

  useEffect(() => {
    panel.current?.querySelector<HTMLElement>("[role=menuitem]")?.focus()
    const close = (event: Event) => { if (!panel.current?.contains(event.target as Node)) onClose() }
    document.addEventListener("pointerdown", close, true)
    window.addEventListener("resize", close)
    document.addEventListener("scroll", close, true)
    window.addEventListener("blur", close)
    return () => {
      document.removeEventListener("pointerdown", close, true)
      window.removeEventListener("resize", close)
      document.removeEventListener("scroll", close, true)
      window.removeEventListener("blur", close)
    }
    // 只在打开时挂一次；onClose 每次渲染都是新的，但做的事一样
  }, [])

  const onKeyDown = (event: KeyboardEvent) => {
    const options = [...(panel.current?.querySelectorAll<HTMLElement>("[role=menuitem]") ?? [])]
    const index = options.indexOf(document.activeElement as HTMLElement)
    const next = { ArrowDown: index + 1, ArrowUp: index - 1, Home: 0, End: -1 }[event.key]
    if (next !== undefined) options.at(next % options.length)?.focus()
    else if (event.key === "Escape" || event.key === "Tab") onClose(true)
    else return
    event.preventDefault()
    event.stopPropagation()
  }

  return createPortal(
    <div ref={panel} role="menu" aria-label={label} style={{ left: place.x, top: place.y }} onKeyDown={onKeyDown} onContextMenu={(event) => event.preventDefault()}
      className="fixed z-[80] min-w-44 rounded-lg bg-surface p-1 text-sm text-text-secondary shadow-lg ring-1 ring-border">
      {items.map((item, index) => item === "separator" ? <div key={index} role="separator" className="mx-2 my-1 border-t border-border/70" /> : (
        <button key={item.label} type="button" role="menuitem" onClick={() => { onClose(); item.onSelect() }}
          className={cn("flex w-full cursor-pointer items-center gap-2.5 rounded-md px-2.5 py-1.5 text-left hover:bg-surface-muted focus:bg-surface-muted focus:outline-none",
            item.destructive ? "text-destructive" : "hover:text-text-primary")}>
          {item.icon && <item.icon className="size-3.5 shrink-0 text-text-muted" aria-hidden />}
          <span>{item.label}</span>
        </button>
      ))}
    </div>,
    document.body,
  )
}

/** 触发菜单的图标按钮（支持「⋯」或「⋮」） */
export function MenuButton({ label, items, className, icon: Icon = MoreHorizontal, iconClassName = "size-4", align = "left", menuLabel }: {
  label: string
  menuLabel?: string
  items: MenuItem[]
  className?: string
  icon?: ComponentType<{ className?: string }>
  iconClassName?: string
  align?: "left" | "right"
}) {
  const [at, setAt] = useState<MenuPosition | null>(null)
  const button = useRef<HTMLButtonElement>(null)
  const toggle = (event: MouseEvent) => {
    event.preventDefault()
    event.stopPropagation()
    const box = button.current!.getBoundingClientRect()
    setAt(at ? null : { x: align === "right" ? box.right - 176 : box.left, y: box.bottom + 4 })
  }
  return <>
    <button ref={button} type="button" aria-label={label} title={label} aria-haspopup="menu" aria-expanded={!!at} onClick={toggle}
      className={cn("grid size-7 shrink-0 cursor-pointer place-items-center rounded-md text-text-muted hover:bg-surface-muted hover:text-text-primary", className)}>
      <Icon className={iconClassName} aria-hidden />
    </button>
    {at && <Menu at={at} label={menuLabel ?? label} items={items} onClose={(escaped) => { setAt(null); if (escaped) button.current?.focus() }} />}
  </>
}
