import { Puzzle } from "lucide-react"
import { cn } from "@/lib/utils"
import { pageBody, pageTitle } from "./layout"
import { usePlugins } from "./api"

// 插件页：列出已装的插件。底座还没有可装的插件，这里先是空的。
export function PluginsPage() {
  const installed = usePlugins().filter(({ installed }) => installed)

  return (
    <section aria-labelledby="plugins-title" className="min-h-0 min-w-0 flex-1 overflow-y-auto bg-background">
      <div className={cn("space-y-8", pageBody)}>
        <header>
          <h1 id="plugins-title" className={pageTitle}>插件</h1>
          <p className="mt-1 text-sm text-text-muted">插件给 Stand 带来新的触发器、动作和产出；有页面的插件出现在导航里。</p>
        </header>
        <section aria-labelledby="plugins-installed" className="space-y-3">
          <h2 id="plugins-installed" className="text-sm font-semibold">已安装</h2>
          {installed.length ? installed.map(plugin => (
            <article key={plugin.id} aria-label={plugin.name} className={cn("flex items-start gap-3 rounded-xl bg-surface-muted/45 px-4 py-3", !plugin.enabled && "opacity-60")}>
              <span className="grid size-9 shrink-0 place-items-center rounded-lg bg-surface text-text-secondary"><Puzzle className="size-5" aria-hidden /></span>
              <div className="min-w-0 flex-1">
                <h3 className="text-sm font-semibold">{plugin.name}</h3>
                {plugin.summary && <p className="text-sm text-text-secondary">{plugin.summary}</p>}
              </div>
              <span className="shrink-0 text-xs text-text-muted">{plugin.enabled ? "已启用" : "已停用"}</span>
            </article>
          )) : <p className="text-sm text-text-muted">还没有插件。</p>}
        </section>
      </div>
    </section>
  )
}
