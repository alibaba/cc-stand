import { Terminal } from "lucide-react"
import type { PluginEntry } from "./plugins"

/** 授权前列出插件会在本机执行的命令、会请求的地址；两者都没有时不显示。 */
export function PluginExternalCalls({ plugin }: { plugin: PluginEntry }) {
  const commands = plugin.run_commands ?? []
  const urls = plugin.request_urls ?? []
  if (commands.length === 0 && urls.length === 0) return null
  return (
    <div className="space-y-2 rounded-lg border border-border px-3 py-2.5 text-xs">
      {commands.length > 0 && (
        <div>
          <div className="flex items-center gap-1.5 font-medium text-text-primary">
            <Terminal className="size-3.5 shrink-0" aria-hidden />
            会以你的身份在这台电脑上运行程序
          </div>
          <CallList items={commands} />
        </div>
      )}
      {urls.length > 0 && (
        <div>
          <div className="font-medium text-text-primary">会向这些地址发送请求</div>
          <CallList items={urls} />
        </div>
      )}
    </div>
  )
}

function CallList({ items }: { items: string[] }) {
  return (
    <ul className="mt-1 space-y-0.5">
      {items.map((item) => (
        <li key={item}>
          <code className="break-all font-mono text-[11px] text-text-secondary">{item}</code>
        </li>
      ))}
    </ul>
  )
}
