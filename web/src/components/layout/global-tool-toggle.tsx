import { useRef } from "react"
import { ArrowUpCircle, Settings } from "lucide-react"
import { useVersionStatus } from "@/api/queries"
import { Dialog, DialogContent, DialogTitle } from "@/components/ui/dialog"
import { SettingsPage, type SettingsSection } from "@/routes/settings"
import { cn } from "@/lib/utils"
import { useNavLayout } from "@/stand/stands"

const tools = [
  { id: "settings", name: "全局设置", icon: Settings, Page: SettingsPage },
] as const

export type GlobalToolSelection = {
  id: (typeof tools)[number]["id"]
  section?: SettingsSection
  trigger: HTMLElement
}

export function GlobalTools({ active, onChange }: {
  active: GlobalToolSelection | null
  onChange: (active: GlobalToolSelection | null) => void
}) {
  const controls = useRef<HTMLElement>(null)
  const rail = useNavLayout((state) => state.rail)
  const version = useVersionStatus()
  const returnFocus = useRef<HTMLElement | null>(null)
  if (active) returnFocus.current = active.trigger
  const tool = tools.find(({ id }) => id === active?.id)

  return (
    <>
      {/* 底边和右下角浮标齐平。顶部导航时和侧栏「动态」的图标一列；左侧导航时接在那一列底部的主题、展开按钮下面 */}
      <nav ref={controls} aria-label="全局工具" className={cn("fixed bottom-4 z-[60] flex flex-col gap-1", rail ? "left-3" : "left-2")}>
        {tools.map(({ id, name, icon: Icon }) => {
          const open = active?.id === id
          const updateAvailable = id === "settings" && version.data?.has_update
          const label = `${open ? "关闭" : "打开"}${name}`
          const ToolIcon = updateAvailable ? ArrowUpCircle : Icon
          return (
            <button key={id} type="button" aria-label={label} title={updateAvailable ? `更新到 ${version.data?.latest_version}` : label} aria-expanded={open}
              onClick={(event) => {
                onChange(open ? null : { id, section: updateAvailable ? "about" : undefined, trigger: event.currentTarget })
              }}
              className="grid size-9 place-items-center rounded-md bg-surface-muted text-text-secondary hover:bg-primary-soft aria-expanded:bg-primary-soft aria-expanded:text-primary">
              <ToolIcon className={updateAvailable ? "size-4 text-primary" : "size-4"} aria-hidden />
            </button>
          )
        })}
      </nav>
      {tool && <div aria-hidden className="fixed inset-0 z-40 bg-black/15 dark:bg-black/35" />}
      <Dialog modal={false} open={Boolean(tool)} onOpenChange={(open) => { if (!open) onChange(null) }}>
        {tool && (
          <DialogContent aria-describedby={undefined}
            className="left-0 top-0 h-dvh max-h-none max-w-none translate-x-0 translate-y-0 overflow-hidden rounded-none border-0 p-0 shadow-xl sm:left-1/2 sm:top-1/2 sm:h-[min(85dvh,48rem)] sm:w-[88vw] sm:max-w-[48rem] sm:-translate-x-1/2 sm:-translate-y-1/2 sm:rounded-xl"
            onInteractOutside={(event) => {
              if (event.target instanceof Node && controls.current?.contains(event.target)) event.preventDefault()
            }}
            onCloseAutoFocus={(event) => {
              event.preventDefault()
              returnFocus.current?.focus()
            }}>
            <DialogTitle className="sr-only">{tool.name}</DialogTitle>
            <tool.Page key={tool.id} embedded initialSection={active?.section} />
          </DialogContent>
        )}
      </Dialog>
    </>
  )
}
