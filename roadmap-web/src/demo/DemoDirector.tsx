import * as React from "react"
import { BookOpen, ChevronDown, ChevronUp, Clapperboard, Pause, Play, RotateCcw, SkipBack, SkipForward } from "lucide-react"
import { demoPlayer, demoScripts } from "./controller"
import { demoDesignCases, designPlaylistId } from "./design"
import type { PlaybackScript } from "./types"
import { roadmapHref, roadmapScripts } from "./roadmap"
import { Dialog, DialogContent, DialogDescription, DialogTitle, DialogTrigger } from "@/components/ui/dialog"

const styles = `
body:has(.demo-script-dialog) :is(.demo-director, .demo-coachmark, .demo-tour-shade, .demo-focus-outline) { visibility: hidden; }
.demo-director { all: initial; position: fixed; left: 50%; bottom: 14px; transform: translateX(-50%); z-index: 2147483647; width: min(360px, calc(100vw - 28px)); border: 1px solid rgba(203,213,225,.9); border-radius: 14px; background: rgba(255,255,255,.94); color: #475569; box-shadow: 0 6px 18px rgba(15,23,42,.08); backdrop-filter: blur(16px); font: 12px/1.5 -apple-system,BlinkMacSystemFont,"Segoe UI","PingFang SC",sans-serif; }
.demo-director * { box-sizing: border-box; }
.demo-director.collapsed { width: auto; }
.demo-director button, .demo-director select { border: 0; border-radius: 6px; background: transparent; color: #64748b; font: inherit; }
.demo-director button { display: inline-grid; place-items: center; flex: none; width: 30px; height: 30px; padding: 0; cursor: pointer; }
.demo-director button:hover:not(:disabled) { background: #f1f5f9; color: #2563eb; }
.demo-director button:disabled { opacity: .35; cursor: default; }
.demo-director button:focus-visible, .demo-director select:focus-visible { outline: 2px solid #60a5fa; outline-offset: 1px; }
.demo-director svg { width: 14px; height: 14px; }
.demo-progress-row { position: relative; display: block; height: 29px; padding: 7px 10px 0; }
.demo-progress { position: absolute; left: 50%; top: 7px; transform: translateX(-50%); display: grid; grid-auto-flow: column; grid-auto-columns: 1fr; width: 240px; max-width: calc(100% - 80px); gap: 5px; }
.demo-director .demo-progress-segment { position: relative; width: 100%; height: 22px; border: 0; background: transparent; }
.demo-progress-segment::before { content: ""; position: absolute; top: 9px; right: 0; left: 0; height: 5px; border-radius: 2px; background: #e2e8f0; }
.demo-progress-fill { position: absolute; top: 9px; left: 0; z-index: 1; width: 0; height: 5px; border-radius: 2px; background: #93c5fd; }
.demo-progress-segment.completed .demo-progress-fill { width: 100%; }
.demo-progress-segment.current .demo-progress-fill { animation-name: demoStepFill; animation-timing-function: linear; animation-fill-mode: forwards; animation-play-state: paused; }
.demo-progress-segment.current.playing .demo-progress-fill { animation-play-state: running; }
.demo-progress-segment.finished .demo-progress-fill { width: 100%; animation: demoStepFill 2600ms linear forwards; animation-play-state: running; }
.demo-progress-row .demo-count { position: absolute; top: 10px; right: 10px; color: #94a3b8; font-size: 10px; font-variant-numeric: tabular-nums; }
.demo-count { color: #94a3b8; font-size: 10px; font-variant-numeric: tabular-nums; }
.demo-track-row { display: flex; justify-content: center; padding: 3px 10px 2px; }
.demo-director .demo-track-select { min-height: 42px; height: auto; }
.demo-director .demo-track-copy { min-width: 0; }
.demo-director .demo-track-primary, .demo-director .demo-track-secondary { display: block; max-width: 260px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.demo-director .demo-track-secondary { color: #64748b; font-size: 10px; font-weight: 400; }
.demo-control-row { display: flex; align-items: center; justify-content: center; gap: 9px; padding: 3px 10px 8px; }
.demo-director .demo-play { width: 38px; height: 38px; border: 1px solid #bfdbfe; border-radius: 50%; background: #eff6ff; color: #2563eb; box-shadow: none; }
.demo-director .demo-play:hover { background: #dbeafe; }
.demo-collapsed { display: flex; align-items: center; gap: 7px; padding: 5px 7px; }
.demo-collapsed .demo-brand { display: flex; align-items: center; gap: 5px; color: #64748b; }
.demo-director .demo-expand { width: 38px; height: 38px; }
.demo-director .demo-collapse { position: absolute; right: 4px; bottom: 4px; top: auto; width: 38px; height: 38px; transform: none; border: 0; border-radius: 50%; background: transparent; color: #94a3b8; box-shadow: none; }
@keyframes demoStepFill { from { width: 0; } to { width: 100%; } }
@media (max-width: 600px) { .demo-director { bottom: 8px; width: calc(100vw - 64px); } .demo-director.collapsed { width: auto; } .demo-progress { width: 200px; } }
`

type Directory = "scene" | "design" | "roadmap"

function showRoadmapScene(script: PlaybackScript) {
  if (script.track !== "roadmap") return
  const scene = `#${script.route}`
  if (location.hash.split("?")[0] !== scene) location.hash = scene
}

export function DemoDirector({ embeddedScript, embeddedStep }: { embeddedScript?: PlaybackScript; embeddedStep?: number }) {
  const { script, stepIndex, playing, exploring, speed } = React.useSyncExternalStore(demoPlayer.subscribe, demoPlayer.getSnapshot)
  const [collapsed, setCollapsed] = React.useState(() => innerWidth < 600 && location.pathname !== "/help/demo")
  const [showScripts, setShowScripts] = React.useState(() => new URLSearchParams(location.search).get("menu") === "open")
  const [directory, setDirectoryState] = React.useState<Directory>(() => {
    const requested = new URLSearchParams(location.search).get("tab")
    if (requested === "scene" || requested === "design" || requested === "roadmap") return requested
    const stored = localStorage.getItem("cc-stand-demo-directory")
    if (embeddedScript?.track === "roadmap") return "roadmap"
    return stored === "scene" || stored === "design" || stored === "roadmap" ? stored : script.id === designPlaylistId ? "design" : "scene"
  })
  const setDirectory = (value: Directory) => {
    localStorage.setItem("cc-stand-demo-directory", value)
    if (script.track === "roadmap" && value === "design") {
      const firstCase = demoDesignCases[0].id
      location.assign(`?player=${designPlaylistId}&case=${firstCase}&tab=design&menu=open`)
      return
    }
    if (script.track === "roadmap" && value === "scene") {
      location.assign(`?player=${demoScripts[0].id}&tab=scene&menu=open`)
      return
    }
    const url = new URL(location.href)
    url.searchParams.set("tab", value)
    history.replaceState(history.state, "", url)
    setDirectoryState(value)
  }
  const [progressKey, setProgressKey] = React.useState(0)
  const atEnd = stepIndex === script.steps.length - 1
  const step = script.steps[stepIndex]
  const activeDesignGroup = script.id === designPlaylistId ? demoDesignCases[stepIndex]?.group : undefined
  const scriptList = React.useRef<HTMLDivElement>(null)

  // 打开播放列表（或切换页签）时，列表滚到当前这一步，放在中间，而不是停在顶上
  React.useEffect(() => {
    if (!showScripts) return
    const frame = requestAnimationFrame(() => {
      const list = scriptList.current?.querySelector<HTMLElement>(".overflow-y-auto")
      const current = list?.querySelector<HTMLElement>("[aria-current]")
      if (!list || !current) return
      const offset = current.getBoundingClientRect().top - list.getBoundingClientRect().top
      list.scrollTop += offset - (list.clientHeight - current.offsetHeight) / 2
    })
    return () => cancelAnimationFrame(frame)
  }, [showScripts, directory])
  const [full, setFull] = React.useState(false)
  React.useEffect(() => {
    if (!embeddedScript) return
    const receive = (event: MessageEvent) => {
      if (event.source === window.parent && event.data?.type === "demo-view") setFull(event.data.full)
    }
    window.addEventListener("message", receive)
    window.parent.postMessage("demo-ready", "*")
    return () => window.removeEventListener("message", receive)
  }, [embeddedScript])
  const returnButton = (
    <button type="button" aria-label="返回文档" title="返回文档"
      style={collapsed ? undefined : { position: "absolute", left: 4, bottom: 4, width: 38, height: 38 }}
      onClick={() => {
        if (full) {
          window.parent.postMessage("demo-return", "*")
          return
        }
        const href = directory === "roadmap" ? "?doc=getting-started"
          : directory === "design" ? "?design=all"
          : `?doc=${(demoScripts.find((entry) => entry.id === script.id) ?? demoScripts[0]).id}`
        window.top?.location.assign(href)
      }}><BookOpen aria-hidden /></button>
  )

  React.useEffect(() => {
    if (embeddedScript) {
      demoPlayer.selectScript([embeddedScript], embeddedScript.id, embeddedStep)
      if (new URLSearchParams(location.search).has("autoplay")) {
        showRoadmapScene(embeddedScript)
        demoPlayer.play()
      }
    } else demoPlayer.jump()
    return () => demoPlayer.pause()
  }, [embeddedScript, embeddedStep])

  React.useEffect(() => {
    // 路线图里点页面看看是常事：只暂停，不收起播放器
    if (exploring && script.track !== "roadmap") setCollapsed(true)
    else if (playing) setCollapsed(false)
  }, [exploring, playing, script.track])


  const togglePlay = () => {
    if (atEnd) setProgressKey((value) => value + 1)
    if (playing) {
      demoPlayer.pause()
    } else {
      showRoadmapScene(script)
      setShowScripts(false)
      demoPlayer.play()
    }
  }
  const playIcon = playing ? <Pause aria-hidden /> : atEnd ? <RotateCcw aria-hidden /> : <Play aria-hidden />
  const playLabel = playing ? "暂停" : atEnd ? "重新播放" : "播放"
  const goTo = (index: number) => {
    showRoadmapScene(script)
    setProgressKey((value) => value + 1)
    demoPlayer.goTo(index)
  }

  if (collapsed) return (
    <aside className="demo-director collapsed" aria-label="cc-stand 演示导演台">
      <style>{styles}</style>
      <div className="demo-collapsed">
        {returnButton}
        <span className="demo-brand"><Clapperboard aria-hidden /><span className="demo-count">{stepIndex + 1} / {script.steps.length}</span></span>
        <button type="button" className="demo-play" aria-label={playLabel} title={playLabel} onClick={togglePlay}>{playIcon}</button>
        <button type="button" className="demo-expand" aria-label="展开导演台" title="展开" onClick={() => setCollapsed(false)}><ChevronUp aria-hidden /></button>
      </div>
    </aside>
  )

  return (
    <aside className="demo-director" aria-label="cc-stand 演示导演台">
      <style>{styles}</style>
      <div className="demo-progress-row">
        <nav className="demo-progress" aria-label="演示进度">
          {script.steps.map((entry, index) => (
            <button
              type="button"
              key={`${script.id}-${index}-${index === stepIndex ? progressKey : 0}`}
              title={entry.title}
              aria-label={`第 ${index + 1} 步：${entry.title}`}
              className={`demo-progress-segment${index === stepIndex ? " current" : ""}${index < stepIndex ? " completed" : ""}${index === stepIndex && playing ? " playing" : ""}${atEnd && index === stepIndex ? " finished" : ""}`}
              aria-current={index === stepIndex ? "step" : undefined}
              onClick={() => goTo(index)}
            >
              <span className="demo-progress-fill" style={{ animationDuration: `${2600 / speed}ms` }} />
            </button>
          ))}
        </nav>
        <span className="demo-count">{stepIndex + 1} / {script.steps.length}</span>
      </div>
      <Dialog open={showScripts} onOpenChange={(open) => {
        if (open) demoPlayer.pause()
        setShowScripts(open)
      }}>
        <div className="demo-track-row">
          <DialogTrigger asChild>
            <button type="button" className="demo-track-select" aria-label="播放列表" style={{ width: "auto", display: "flex", gap: 6 }}>
              <Clapperboard aria-hidden />
              <span className="demo-track-copy">
                <span className="demo-track-primary">{script.name}</span>
                <span className="demo-track-secondary">{step.title}</span>
              </span>
              <ChevronDown aria-hidden />
            </button>
          </DialogTrigger>
        </div>
        <DialogContent ref={scriptList} className="demo-script-dialog w-[calc(100%-2rem)]">
          <DialogTitle>播放列表</DialogTitle>
          <DialogDescription className="mb-4">选择使用场景、设计状态或路线图剧本。</DialogDescription>
          <div role="tablist" aria-label="播放列表类型" className="flex gap-5 border-b border-border">
            <button type="button" role="tab" aria-selected={directory === "scene"} onClick={() => setDirectory("scene")}
              className="border-b-2 border-transparent px-1 pb-2 aria-selected:border-primary aria-selected:text-primary">场景</button>
            <button type="button" role="tab" aria-selected={directory === "design"} onClick={() => setDirectory("design")}
              className="border-b-2 border-transparent px-1 pb-2 aria-selected:border-primary aria-selected:text-primary">设计</button>
            <button type="button" role="tab" aria-selected={directory === "roadmap"} onClick={() => setDirectory("roadmap")}
              className="border-b-2 border-transparent px-1 pb-2 aria-selected:border-primary aria-selected:text-primary">路线图</button>
          </div>
          {directory === "scene" ? (
            <div className="max-h-[55vh] space-y-5 overflow-y-auto pt-4">
              {demoScripts.map((entry) => (
                <section key={entry.id}>
                  <div className="flex items-start justify-between gap-3">
                    <div><strong className="block">{entry.name}</strong><span className="text-xs text-text-muted">{entry.subtitle}</span></div>
                    <button type="button" className="text-xs text-primary" onClick={() => {
                      if (script.id === designPlaylistId || script.track === "roadmap") {
                        location.assign(`?player=${entry.id}&tab=scene&autoplay`)
                        return
                      }
                      if (entry.id !== script.id) demoPlayer.selectScript(demoScripts, entry.id)
                      demoPlayer.play()
                      setShowScripts(false)
                    }}>播放场景</button>
                  </div>
                  <ol className="mt-3 space-y-1">
                    {entry.steps.map((step, index) => (
                      <li key={step.title}>
                        <a href={`?player=${entry.id}&step=${index}`}
                          aria-current={script.id === entry.id && stepIndex === index ? "step" : undefined}
                          className="block rounded-md px-3 py-2 hover:bg-surface-muted aria-[current=step]:bg-primary-soft">
                          <span className="text-sm aria-[current=step]:text-primary"><span className="mr-2 text-xs text-text-muted">{String(index + 1).padStart(2, "0")}</span>{step.title}</span>
                          <span className="mt-1 block pl-7 text-xs leading-5 text-text-muted">{step.plot}</span>
                        </a>
                      </li>
                    ))}
                  </ol>
                </section>
              ))}
            </div>
          ) : directory === "design" ? (
            <div className="mt-4">
              <div className="mb-3">
                <strong className="block text-sm font-semibold">设计状态样板</strong>
                <span className="mt-1 block text-xs text-text-muted">{demoDesignCases.length} 项已实现的界面状态，使用真实组件。</span>
              </div>
              <div className="max-h-[48vh] overflow-y-auto pr-1">
                {[...new Set(demoDesignCases.map((entry) => entry.group))].map((group, groupIndex) => (
                  <details key={group} open={group === activeDesignGroup || (!activeDesignGroup && groupIndex === 0)} className="group border-b border-border last:border-b-0">
                    <summary className="flex cursor-pointer list-none items-center justify-between py-3 text-sm font-medium hover:text-primary [&::-webkit-details-marker]:hidden">
                      <span>{group}<span className="ml-2 text-xs font-normal text-text-muted">{demoDesignCases.filter((entry) => entry.group === group).length}</span></span>
                      <ChevronDown aria-hidden className="size-3.5 shrink-0 text-text-muted transition-transform group-open:rotate-180" />
                    </summary>
                    <div className="pb-2 pl-4">
                      {demoDesignCases.map((entry, index) => entry.group === group && (
                        <a key={entry.id} href={`?player=${designPlaylistId}&case=${entry.id}&tab=design`} target="_top"
                          aria-current={script.id === designPlaylistId && stepIndex === index ? "true" : undefined}
                          className="block rounded-md px-3 py-2 hover:bg-surface-muted aria-[current=true]:bg-primary-soft">
                          <strong className="block text-xs font-medium aria-[current=true]:text-primary">{entry.title}</strong>
                          <span className="mt-0.5 block text-[11px] leading-4 text-text-muted">{entry.description}</span>
                        </a>
                      ))}
                    </div>
                  </details>
                ))}
              </div>
            </div>
          ) : (
            <div className="max-h-[55vh] space-y-5 overflow-y-auto pt-4">
              <p className="text-xs text-text-muted">概念演示 · 尚未实现</p>
              {/* 给开发者的文档放在剧本前面：在页面上的知识库里打开（「cc-stand 路线图」文件夹），播放器留在原地 */}
              <a href={`${location.search}#/knowledge/roadmap-development`} onClick={() => setShowScripts(false)}
                className="flex items-center gap-2 rounded-md px-3 py-2 text-sm hover:bg-surface-muted">
                <BookOpen className="size-4 shrink-0 text-text-muted" aria-hidden />
                <span><strong className="block font-medium">开发拆分</strong>
                  <span className="text-xs text-text-muted">模块、依赖、每块的接口和数据、怎么算做完</span></span>
              </a>
              {roadmapScripts.map((entry) => (
                <section key={entry.id}>
                  <div className="flex flex-wrap items-start justify-between gap-2">
                    <a href={roadmapHref(entry.id)} target="_top" className="block rounded-md py-1 hover:text-primary">
                      <strong className="block text-sm">{entry.name}</strong>
                      <span className="text-xs text-text-muted">{entry.subtitle}</span>
                    </a>
                    <a href={`${roadmapHref(entry.id)}&autoplay`} target="_top" className="inline-flex items-center gap-1 rounded-md px-2 py-1.5 text-xs text-primary hover:bg-primary-soft">
                      <Play className="size-3.5" aria-hidden />
                      播放概念演示
                    </a>
                  </div>
                  <ol className="mt-2 space-y-0.5">
                    {entry.steps.map((step, index) => (
                      <li key={step.title}>
                        <a href={roadmapHref(entry.id, index)} target="_top"
                          aria-current={script.id === entry.id && stepIndex === index ? "step" : undefined}
                          className="block rounded-md px-3 py-2 text-xs hover:bg-surface-muted aria-[current=step]:bg-primary-soft">
                          {step.title}
                        </a>
                      </li>
                    ))}
                  </ol>
                </section>
              ))}
            </div>
          )}
        </DialogContent>
      </Dialog>
      <div className="demo-control-row">
        {returnButton}
        <button type="button" aria-label="上一步" title="上一步" disabled={stepIndex === 0} onClick={() => goTo(stepIndex - 1)}><SkipBack aria-hidden /></button>
        <button type="button" className="demo-play" aria-label={playLabel} title={playLabel} onClick={togglePlay}>{playIcon}</button>
        <button type="button" aria-label="下一步" title="下一步" disabled={atEnd} onClick={() => goTo(stepIndex + 1)}><SkipForward aria-hidden /></button>
      </div>
      <button type="button" className="demo-collapse" aria-label="收起播放栏" title="收起播放栏" onClick={() => setCollapsed(true)}><ChevronDown aria-hidden /></button>
    </aside>
  )
}
