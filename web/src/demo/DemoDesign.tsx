import { useCallback, useEffect, useRef, useState, type RefObject } from "react"
import { ArrowLeft, ArrowUpRight, CirclePlay } from "lucide-react"
import { demoDesignCases, designPlaylistId, designPlaylistScript, type DemoDesignCase } from "./design"

const groups = Array.from(new Set(demoDesignCases.map(entry => entry.group)), name => ({
  name, entries: demoDesignCases.filter(entry => entry.group === name),
}))

export type DocsTheme = "light" | "dark"

// 每个剧本只在挂载时把主题写入 URL。后续靠消息同步，保留进度与正在编辑的内容。
export function DemoFrame({ theme, frame, src, title, className }: {
  theme: DocsTheme
  frame?: RefObject<HTMLIFrameElement>
  src: string
  title: string
  className: string
}) {
  const [initialTheme] = useState(theme)
  const local = useRef<HTMLIFrameElement>(null)
  const target = frame ?? local
  const sendTheme = useCallback(() => {
    target.current?.contentWindow?.postMessage(
      { type: "cc-stand-demo-theme", theme }, location.protocol === "file:" ? "*" : location.origin,
    )
  }, [target, theme])
  useEffect(sendTheme, [sendTheme])
  // 加载期间可能已经切换过主题，跨剧本导航也会在同一 iframe 里重新加载。
  return <iframe ref={target} title={title} src={`${src}&theme=${initialTheme}`} onLoad={sendTheme} className={className} />
}

export function DemoDesign({ selected, theme }: { selected?: DemoDesignCase; theme: DocsTheme }) {
  const player = (entry: DemoDesignCase) => `?player=${designPlaylistId}&case=${entry.id}&tab=design&theme=${theme}`
  if (selected) return (
    <div>
      <div className="mb-6 flex items-center justify-between gap-4 text-sm">
        <a href="?design=all" className="flex items-center gap-2"><ArrowLeft size={15} />全部界面</a>
        <a href={player(selected)} className="flex items-center gap-2 text-primary"><CirclePlay size={17} />打开播放器</a>
      </div>
      <h1 className="mt-3 text-2xl font-semibold">{selected.title}</h1>
      <p className="mb-2 mt-1 text-sm text-text-secondary">{selected.description}</p>
      <p className="mb-5 text-xs text-text-muted">{selected.group}</p>
      <div className="h-[clamp(520px,72vh,820px)] overflow-hidden rounded-lg border border-border bg-surface">
        <DemoFrame key={selected.id} theme={theme} title={`${selected.title} · ${designPlaylistScript.name}`}
          src={`?case=${encodeURIComponent(selected.id)}&preview=1`} className="block size-full" />
      </div>
      <p className="mt-3 text-xs text-text-muted">真实组件与本地虚构数据 · 刷新后保持当前状态</p>
    </div>
  )

  return (
    <div className="docs-overview">
      <h1>{designPlaylistScript.name}</h1>
      <p className="docs-lead">看看处理消息、等待审批和发送失败时的工作台。预览使用模拟数据。</p>
      <div className="docs-actions">
        <a href={`${player(demoDesignCases[0])}&menu=open`} className="docs-start"><CirclePlay size={17} />打开交互播放器</a>
      </div>
      {groups.map(({ name, entries }) => (
        <section key={name}>
          <h2>{name}<span className="ml-3 font-mono text-sm font-normal text-text-muted">{entries.length}</span></h2>
          <div className="docs-scenarios">
            {entries.map(entry => (
              <a key={entry.id} href={player(entry)}>
                <CirclePlay size={16} aria-hidden />
                <strong>{entry.title}</strong>
                <span>{entry.description}</span>
                <ArrowUpRight size={16} aria-hidden />
              </a>
            ))}
          </div>
        </section>
      ))}
    </div>
  )
}
