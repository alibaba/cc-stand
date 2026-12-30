import { useRef } from "react"
import { ArrowUpCircle, BarChart3, Settings } from "lucide-react"
import { useVersionStatus } from "@/api/queries"
import { Dialog, DialogContent, DialogTitle } from "@/components/ui/dialog"
import { SettingsPage, type SettingsSection } from "@/routes/settings"
import { UsagePage } from "@/routes/usage"

const tools = [
  { id: "usage", name: "用量", icon: BarChart3, Page: UsagePage },
  { id: "settings", name: "全局设置", icon: Settings, Page: SettingsPage },
] as const

export type RoadmapToolSelection = {
  id: (typeof tools)[number]["id"]
  section?: SettingsSection
  trigger: HTMLElement
}

export function RoadmapGlobalTools({ active, onChange }: {
  active: RoadmapToolSelection | null
  onChange: (active: RoadmapToolSelection | null) => void
}) {
  const controls = useRef<HTMLElement>(null)
  const version = useVersionStatus()
  const returnFocus = useRef<HTMLElement | null>(null)
  if (active) returnFocus.current = active.trigger
  const tool = tools.find(({ id }) => id === active?.id)

  return (
    <>
      <nav ref={controls} aria-label="全局工具" className="fixed bottom-3 left-3 z-[60] flex flex-col gap-1">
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
            onEscapeKeyDown={(event) => {
              if (event.target instanceof Element && event.target.closest('[data-usage-filter-open="true"]')) {
                event.preventDefault()
              }
            }}
            onInteractOutside={(event) => {
              if (event.target instanceof Node && controls.current?.contains(event.target)) event.preventDefault()
            }}
            onCloseAutoFocus={(event) => {
              event.preventDefault()
              returnFocus.current?.focus()
            }}>
            <DialogTitle className={tool.id === "settings" ? "sr-only" : "shrink-0 px-5 py-4 sm:px-6"}>{tool.name}</DialogTitle>
            <tool.Page key={tool.id} embedded initialSection={active?.section} />
          </DialogContent>
        )}
      </Dialog>
    </>
  )
}
