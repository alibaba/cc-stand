import * as React from "react"
import { cn } from "@/lib/utils"
import { useSidebarLayout } from "@/stand/stands"

// 拖动分隔条：拖动中把每一步的位移交给 onResize；双击还原。键盘用方向键微调。
export function ResizeHandle({ orientation, label, onResize, onReset, className }: {
  orientation: "vertical" | "horizontal"
  label: string
  onResize: (delta: number) => void
  onReset: () => void
  className?: string
}) {
  const last = React.useRef<number | null>(null)
  const vertical = orientation === "vertical"
  // 对指针坐标取整，避免每一步位移单独取整后累积误差。
  const pos = (event: React.PointerEvent) => Math.round(vertical ? event.clientX : event.clientY)
  return (
    <div
      role="separator"
      aria-orientation={orientation}
      aria-label={label}
      title={`拖动调整${vertical ? "宽度" : "高度"}，双击还原`}
      tabIndex={0}
      onPointerDown={(event) => {
        last.current = pos(event)
        event.currentTarget.setPointerCapture(event.pointerId)
        event.preventDefault()
      }}
      onPointerMove={(event) => {
        if (last.current === null) return
        const next = pos(event)
        onResize(next - last.current)
        last.current = next
      }}
      onPointerUp={() => { last.current = null }}
      onDoubleClick={onReset}
      onKeyDown={(event) => {
        const step = event.shiftKey ? 40 : 10
        const keys = vertical ? ["ArrowLeft", "ArrowRight"] : ["ArrowUp", "ArrowDown"]
        const index = keys.indexOf(event.key)
        if (index < 0) return
        event.preventDefault()
        onResize(index === 0 ? -step : step)
      }}
      className={cn(
        "group/resize touch-none select-none focus-visible:outline-none",
        vertical ? "cursor-col-resize" : "cursor-row-resize",
        className,
      )}
    >
      <div className={cn(
        "bg-transparent transition-colors group-hover/resize:bg-primary/40 group-focus-visible/resize:bg-primary/60 group-active/resize:bg-primary/60",
        vertical ? "mx-auto h-full w-px" : "my-auto h-px w-full",
      )} />
    </div>
  )
}

/** 左侧栏右边缘的拖动条：放在 relative 的容器里，窄屏不显示。宽度在 200～480 之间。 */
export function SidebarWidthHandle() {
  const setWidth = useSidebarLayout((state) => state.setWidth)
  return (
    <div className="absolute inset-y-0 -right-1.5 z-20 hidden w-3 sm:block">
      <ResizeHandle orientation="vertical" label="调整左侧栏宽度" className="h-full w-full"
        onResize={(delta) => {
          const current = useSidebarLayout.getState().width
            ?? (Number.parseFloat(getComputedStyle(document.documentElement).getPropertyValue("--spacing-app-sidebar")) || 260)
          setWidth(Math.round(Math.min(480, Math.max(200, current + delta))))
        }}
        onReset={() => useSidebarLayout.setState({ width: null })} />
    </div>
  )
}
