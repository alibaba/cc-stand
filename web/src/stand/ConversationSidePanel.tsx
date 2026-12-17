import type { ReactNode } from "react"
import { useSyncExternalStore } from "react"
import { ArrowLeft } from "lucide-react"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogTitle } from "@/components/ui/dialog"
import { cn } from "@/lib/utils"

// 对话侧栏：和当前对话相关的内容统一停靠在右侧。
// 「CC」是交给 Stand 做什么，「动态」是 Stand 在这个对话里做了什么、在做什么、在等你什么，「设置」是对话自己的设置；
// 点对话区不收起，切换对话时收起。
// 顶部只有一个返回按钮：在编辑或详情里回到列表，在列表里回到对话（收起侧栏）。

export type ConversationSideTab = "delegation" | "missions" | "settings"

const tabs: { id: ConversationSideTab; label: string }[] = [
  { id: "delegation", label: "CC" },
  { id: "missions", label: "动态" },
  { id: "settings", label: "设置" },
]

const widePanelQuery = "(min-width: 64rem)"

function subscribeToPanelWidth(onChange: () => void) {
  const media = window.matchMedia?.(widePanelQuery)
  media?.addEventListener("change", onChange)
  return () => media?.removeEventListener("change", onChange)
}

function isWidePanel() {
  return window.matchMedia?.(widePanelQuery).matches ?? true
}

export function ConversationSidePanel({ tab, onTab, back, onClose, children }: {
  tab: ConversationSideTab
  onTab: (tab: ConversationSideTab) => void
  back: { label: string; run: () => void }
  onClose: () => void
  children: ReactNode
}) {
  const widePanel = useSyncExternalStore(subscribeToPanelWidth, isWidePanel, () => true)
  const body = (
    <>
      <div className="flex shrink-0 items-end gap-1 border-b border-border/60 px-2 pt-3 sm:pt-7">
        <Button variant="ghost" size="icon" className="mb-1" aria-label={back.label} title={back.label} onClick={back.run}><ArrowLeft className="size-4" aria-hidden /></Button>
        <div role="tablist" aria-label="对话侧栏" className="flex flex-1 gap-1">
          {tabs.map(({ id, label }) => (
            <button key={id} type="button" role="tab" aria-selected={tab === id} onClick={() => onTab(id)}
              className={cn("-mb-px border-b-2 px-2.5 pb-2 text-sm transition-colors",
                tab === id ? "border-primary font-medium text-text-primary" : "border-transparent text-text-muted hover:text-text-primary")}>
              {label}
            </button>
          ))}
        </div>
      </div>
      <div role="tabpanel" aria-label={tabs.find(({ id }) => id === tab)?.label}
        className={cn("min-h-0 flex-1 scroll-pb-14", tab === "settings" ? "flex flex-col overflow-hidden" : "overflow-y-auto")}>
        {children}
      </div>
    </>
  )

  if (widePanel) return (
    <aside aria-label="对话侧栏" className={cn("flex min-h-0 shrink-0 flex-col border-l border-border/60 bg-surface xl:w-96", tab === "settings" ? "w-[380px]" : "w-80")}>
      {body}
    </aside>
  )

  return (
    <Dialog open onOpenChange={next => { if (!next) onClose() }}>
      <DialogContent showClose={false} aria-describedby={undefined}
        className="inset-0 h-dvh max-h-none max-w-none translate-x-0 translate-y-0 rounded-none border-0 p-0">
        <DialogTitle className="sr-only">对话侧栏</DialogTitle>
        {body}
      </DialogContent>
    </Dialog>
  )
}
