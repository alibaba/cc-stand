import { useState, type FormEvent } from "react"
import { CalendarDays, Handshake, ListTodo, Puzzle, Stamp, type LucideIcon } from "lucide-react"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Switch } from "@/components/ui/switch"
import { Dialog, DialogContent, DialogDescription, DialogTitle } from "@/components/ui/dialog"
import { cn } from "@/lib/utils"
import { roadmapPage, roadmapTitle } from "./layout"
import type { PluginEntry, PluginId } from "./plugins"
import { globalStandId, isNamedStand, setScriptUi } from "./stands"
import { usePlugins, useSendStandChat, useStands, useUpdatePlugin } from "./api"

const pluginIcons: Record<PluginId, LucideIcon> = { todos: ListTodo, calendar: CalendarDays, crm: Handshake, approval: Stamp }

// 插件页（参照 herdr app 的 mod）：可以让 Stand 帮你装，也可以从插件库装；装之前先确认授权。
// 已安装的可以停用、卸载、选哪些 Stand 能用，插件就是 plugins/ 下的一个文件夹，改完即生效。
export function PluginsPage() {
  const plugins = usePlugins()
  const installed = plugins.filter(({ installed }) => installed)
  const gallery = plugins.filter(({ installed }) => !installed)
  const [confirming, setConfirming] = useState<PluginEntry | null>(null)
  const update = useUpdatePlugin()

  return (
    <section aria-labelledby="plugins-title" className="min-h-0 min-w-0 flex-1 overflow-y-auto bg-background">
      <div className={cn("space-y-8", roadmapPage)}>
        <header className="space-y-4">
          <div>
            <h1 id="plugins-title" className={roadmapTitle}>插件</h1>
            <p className="mt-1 text-sm text-text-muted">插件给 Stand 带来新的触发器、动作和产出；有页面的插件出现在左侧。</p>
          </div>
          <AskStand />
        </header>
        <section aria-labelledby="plugins-installed" className="space-y-3">
          <h2 id="plugins-installed" className="text-sm font-semibold">已安装</h2>
          {installed.length ? installed.map(plugin => <PluginCard key={plugin.id} plugin={plugin} onInstall={setConfirming} />) : <p className="text-sm text-text-muted">还没有</p>}
        </section>
        <section aria-labelledby="plugins-gallery" className="space-y-3">
          <h2 id="plugins-gallery" className="text-sm font-semibold">插件库</h2>
          {gallery.length ? gallery.map(plugin => <PluginCard key={plugin.id} plugin={plugin} onInstall={setConfirming} />) : <p className="text-sm text-text-muted">都装上了</p>}
        </section>
      </div>

      {/* 装之前先列出它要的授权和带来的东西，同意后才生效 */}
      <Dialog open={Boolean(confirming)} onOpenChange={open => { if (!open) setConfirming(null) }}>
        {confirming && (
          <DialogContent>
            <DialogTitle>安装「{confirming.name}」</DialogTitle>
            <DialogDescription>{confirming.author} · {confirming.url}</DialogDescription>
            <dl className="mt-3 grid grid-cols-[4rem_minmax(0,1fr)] gap-x-3 gap-y-1.5 text-sm">
              <dt className="text-text-muted">需要授权</dt><dd className="font-medium">{confirming.permissions}</dd>
              <dt className="text-text-muted">触发器</dt><dd>{confirming.triggers.join("、")}</dd>
              <dt className="text-text-muted">动作</dt><dd>{confirming.actions.join("、")}</dd>
              <dt className="text-text-muted">放在</dt><dd><code className="text-xs">plugins/{confirming.id}/</code></dd>
            </dl>
            <div className="mt-4 flex justify-end gap-2">
              <Button type="button" variant="ghost" onClick={() => setConfirming(null)}>取消</Button>
              <Button type="button" onClick={() => {
                update({ pluginId: confirming.id, installed: true, enabled: true })
                setConfirming(null)
              }}>同意并安装</Button>
            </div>
          </DialogContent>
        )}
      </Dialog>
    </section>
  )
}

/** 让 Stand 帮你装：贴插件库链接，或说想要什么插件，交给全局 Stand（像 herdr 让 Agent 读说明后安装） */
function AskStand() {
  const sendChat = useSendStandChat()
  const [text, setText] = useState("")
  const submit = (event: FormEvent) => {
    event.preventDefault()
    const message = text.trim()
    if (!message) return
    sendChat({ standId: globalStandId, text: `插件：${message}` })
    setText("")
    // 打开浮标，切到全局 Stand
    setScriptUi({ launcherOpen: true, launcherStandId: globalStandId })
  }
  return (
    <form onSubmit={submit} className="flex gap-2 rounded-xl bg-surface-muted/45 p-2">
      <Input value={text} onChange={event => setText(event.target.value)} aria-label="让 Stand 帮你装插件"
        placeholder="让 Stand 帮你装：贴插件链接，或说你想要什么，比如「把钉钉审批同步进来」" className="border-0 bg-transparent shadow-none" />
      <Button type="submit" className="shrink-0">交给 Stand</Button>
    </form>
  )
}

function PluginCard({ plugin, onInstall }: { plugin: PluginEntry; onInstall: (plugin: PluginEntry) => void }) {
  const update = useUpdatePlugin()
  const stands = useStands().filter(stand => stand.global || isNamedStand(stand))
  const Icon = pluginIcons[plugin.id] ?? Puzzle
  const allowed = (standId: string) => !plugin.standIds || plugin.standIds.includes(standId)
  const toggleStand = (standId: string) => {
    const current = plugin.standIds ?? stands.map(({ id }) => id)
    const next = current.includes(standId) ? current.filter(id => id !== standId) : [...current, standId]
    update({ pluginId: plugin.id, standIds: next.length === stands.length ? undefined : next })
  }
  const facts = [
    { label: "触发器", value: plugin.triggers.join("、") },
    { label: "动作", value: plugin.actions.join("、") },
    { label: "产出", value: plugin.artifacts.join("、") },
    { label: "页面", value: plugin.page ? "有，出现在左侧" : "没有，只在 CC 里用" },
    { label: "授权", value: plugin.permissions },
    ...(plugin.installed ? [{ label: "位置", value: `plugins/${plugin.id}/ · 改完即生效` }] : []),
  ]

  return (
    <article aria-label={plugin.name} className={cn("rounded-xl bg-surface-muted/45 px-4 py-3", plugin.installed && !plugin.enabled && "opacity-60")}>
      <header className="flex items-start gap-3">
        <span className="grid size-9 shrink-0 place-items-center rounded-lg bg-surface text-text-secondary"><Icon className="size-5" aria-hidden /></span>
        <div className="min-w-0 flex-1">
          <h3 className="text-sm font-semibold">{plugin.name}<span className="ml-2 text-xs font-normal text-text-muted">{plugin.source}</span></h3>
          <p className="text-sm text-text-secondary">{plugin.summary}</p>
          <p className="text-xs text-text-muted">{plugin.author} · {plugin.url}</p>
        </div>
        {plugin.installed ? (
          <div className="flex shrink-0 items-center gap-2">
            <label className="flex items-center gap-1.5 text-xs text-text-muted">
              {plugin.enabled ? "已启用" : "已停用"}
              <Switch checked={plugin.enabled} onCheckedChange={enabled => update({ pluginId: plugin.id, enabled })} aria-label={`启用${plugin.name}`} />
            </label>
            <Button type="button" variant="ghost" size="sm" onClick={() => update({ pluginId: plugin.id, installed: false })}>卸载</Button>
          </div>
        ) : (
          <Button type="button" size="sm" className="shrink-0" onClick={() => onInstall(plugin)}>安装</Button>
        )}
      </header>
      <dl className="mt-3 grid grid-cols-[3rem_minmax(0,1fr)] gap-x-3 gap-y-1 pl-12 text-xs">
        {facts.map(({ label, value }) => (
          <div key={label} className="contents">
            <dt className="text-text-muted">{label}</dt>
            <dd className="text-text-secondary">{value}</dd>
          </div>
        ))}
      </dl>
      {/* 全局安装，再按 Stand 授权 */}
      {plugin.installed && (
        <fieldset className="mt-3 pl-12">
          <legend className="mb-1.5 text-xs text-text-muted">哪些 Stand 能用</legend>
          <div className="flex flex-wrap gap-1.5">
            {stands.map(stand => (
              <button key={stand.id} type="button" aria-pressed={allowed(stand.id)} onClick={() => toggleStand(stand.id)}
                className="rounded-full px-2.5 py-1 text-xs text-text-secondary ring-1 ring-border aria-pressed:bg-primary-soft aria-pressed:text-primary aria-pressed:ring-primary/40">
                {stand.name}
              </button>
            ))}
          </div>
        </fieldset>
      )}
    </article>
  )
}
