import * as React from "react"
import { BookOpen, ChevronDown, ChevronUp, CirclePlay, Clapperboard, Maximize, Minimize, Pause, Play, RotateCcw, SkipBack, SkipForward } from "lucide-react"
import { demoPlayer, demoScripts } from "./controller"
import { concepts, sceneCopy } from "./concepts"
import { demoDesignCases, designPlaylistId, designPlaylistScript } from "./design"
import { stepDuration } from "./player"
import { Dialog, DialogContent, DialogDescription, DialogTitle, DialogTrigger } from "@/components/ui/dialog"
import { useAppStore } from "@/stores/app-store"

const styles = `
body:has(.demo-script-dialog) :is(.demo-director, .demo-coachmark, .demo-tour-shade, .demo-focus-outline) { visibility: hidden; }
.demo-director { all: initial; position: fixed; left: 50%; bottom: 14px; transform: translateX(-50%); z-index: 2147483647; width: min(360px, calc(100vw - 28px)); border: 1px solid rgba(203,213,225,.9); border-radius: 14px; background: rgba(255,255,255,.94); color: #475569; box-shadow: 0 6px 18px rgba(15,23,42,.08); backdrop-filter: blur(16px); font: 12px/1.5 -apple-system,BlinkMacSystemFont,"Segoe UI","PingFang SC",sans-serif; }
.demo-director * { box-sizing: border-box; }
@media (max-width: 760px) {
  body:has(.demo-director) main > div > aside:first-child:has(+ div) { display:none }
}
/* 窄屏下对话侧栏是全屏浮层：底部给播放栏留位，靠下的控件（边界里的「外发」）才能滚到播放栏上方。 */
body:has(.demo-director) [role="dialog"] [role="tabpanel"]:is([aria-label="CC"], [aria-label="动态"]) { padding-bottom: 176px; }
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
.demo-collapsed .demo-brand { width: auto; min-height: 38px; padding: 0 5px; display: flex; align-items: center; gap: 5px; color: #64748b; }
.demo-director .demo-expand { width: 38px; height: 38px; }
.demo-director .demo-collapse { position: absolute; right: 4px; bottom: 4px; top: auto; width: 38px; height: 38px; transform: none; border: 0; border-radius: 50%; background: transparent; color: #94a3b8; box-shadow: none; }
@keyframes demoStepFill { from { width: 0; } to { width: 100%; } }
@media (max-width: 600px) { .demo-director { bottom: 8px; width: calc(100vw - 64px); } .demo-director.collapsed { width: auto; } .demo-progress { width: 200px; } }
`

export function DemoDirector({ embedded, en }: { embedded: boolean; en: boolean }) {
  const theme = useAppStore((state) => state.theme)
  const params = new URLSearchParams(location.search)
  const wide = params.get("nav") === "wide"
  const { script, stepIndex, playing, exploring, intro, speed } = React.useSyncExternalStore(demoPlayer.subscribe, demoPlayer.getSnapshot)
  const homepage = params.get("playlist") === "external" && window.parent !== window && script.id !== designPlaylistId
  const savedScene = React.useRef<ReturnType<typeof demoPlayer.getSnapshot> | null>(null)
  const scene = concepts.find(entry => entry.script === script)
  const themeQuery = `&theme=${theme}${wide ? "&nav=wide" : ""}${homepage ? "&playlist=external" : ""}${en ? "&lang=en" : ""}`
  const [collapsed, setCollapsed] = React.useState(() => homepage || innerWidth < 960)
  const [showScripts, setShowScripts] = React.useState(() => new URLSearchParams(location.search).get("menu") === "open")
  const [directory, setDirectoryState] = React.useState<"scene" | "design">(() => {
    const requested = new URLSearchParams(location.search).get("tab")
    if (requested === "scene" || requested === "design") return requested
    const stored = localStorage.getItem("cc-stand-demo-directory")
    return stored === "scene" || stored === "design" ? stored : script.id === designPlaylistId ? "design" : "scene"
  })
  const setDirectory = (value: "scene" | "design") => {
    localStorage.setItem("cc-stand-demo-directory", value)
    const url = new URL(location.href)
    url.searchParams.set("tab", value)
    history.replaceState(null, "", url)
    setDirectoryState(value)
  }
  const [progressKey, setProgressKey] = React.useState(0)
  const atEnd = !intro && stepIndex === script.steps.length - 1
  const step = script.steps[stepIndex]
  const copy = sceneCopy(script, en)
  const track = intro ? copy.name : copy.steps[stepIndex].title
  const count = intro ? (en ? "Intro" : "预览") : (stepIndex + 1) + " / " + script.steps.length
  const activeDesignGroup = script.id === designPlaylistId ? demoDesignCases[stepIndex]?.group : undefined
  const [full, setFull] = React.useState<boolean | null>(null)
  const playScene = React.useCallback((id: string) => {
    if (id !== script.id) {
      location.assign(`?player=${id}&autoplay&tab=scene${themeQuery}`)
      return
    }
    demoPlayer.play()
    setShowScripts(false)
  }, [script.id, themeQuery])

  React.useEffect(() => {
    if (!embedded) return
    const receive = (event: MessageEvent) => {
      if (event.source !== window.parent) return
      if (homepage && event.origin === location.origin && event.data?.type === "demo-concept") {
        const { index } = event.data
        if (index === null && savedScene.current) {
          const previous = savedScene.current
          savedScene.current = null
          demoPlayer.selectScript(previous.script, previous.stepIndex, previous.intro)
          if (previous.playing) demoPlayer.play()
        } else if (Number.isInteger(index) && concepts[index]) {
          savedScene.current ??= demoPlayer.getSnapshot()
          const entry = concepts[index]
          demoPlayer.selectScript(entry.script, entry.intro, true)
        }
        return
      }
      if (homepage && event.origin === location.origin && event.data?.type === "demo-scene") {
        const entry = concepts.find(({ script }) => script.id === event.data.id)
        if (entry) demoPlayer.selectScript(entry.script, entry.intro, true)
        return
      }
      if (event.data?.type !== "demo-view") return
      setFull(event.data.full)
      if (event.data.autoplay) demoPlayer.play()
    }
    window.addEventListener("message", receive)
    if (!homepage) {
      window.parent.postMessage("demo-ready", "*")
    } else {
      window.parent.postMessage({
        type: "demo-playlist",
        current: script.id,
        scenes: concepts.map(({ script, labelEn }) => ({ id: script.id, label: script.name, labelEn })),
      }, location.origin)
    }
    return () => window.removeEventListener("message", receive)
  }, [embedded, homepage, script.id])

  const viewLabel = en
    ? (homepage || full === null ? "View docs" : full ? "Exit fullscreen" : "Fullscreen")
    : (homepage ? "查看文档" : full === null ? "返回文档" : full ? "退出全屏" : "全屏")
  const ViewIcon = full === null ? BookOpen : full ? Minimize : Maximize
  const viewButton = (
    <button type="button" aria-label={viewLabel} title={viewLabel}
      style={collapsed ? undefined : { position: "absolute", left: 4, bottom: 4, width: 38, height: 38 }}
      onClick={() => {
        if (full !== null) {
          window.parent.postMessage(full ? "demo-return" : "demo-fullscreen", "*")
          return
        }
        const href = directory === "scene"
          ? `?doc=${(demoScripts.find((entry) => entry.id === script.id) ?? demoScripts[0]).id}`
          : "?design=all"
        window.top?.location.assign(href + (en ? "&lang=en" : ""))
      }}><ViewIcon aria-hidden /></button>
  )

  React.useEffect(() => {
    if (exploring) setCollapsed(true)
    else if (!homepage && playing && innerWidth >= 960) setCollapsed(false)
  }, [exploring, playing, homepage])

  // 报名演示停在审批处，等本人决定修改、发送或无需回复。继续播放可看完示范。
  React.useEffect(() => {
    if (script.id === "registration" && step.focus === "plan") demoPlayer.pause()
  }, [script, step])

  const togglePlay = () => {
    if (atEnd) setProgressKey((value) => value + 1)
    if (playing) demoPlayer.pause()
    else { setShowScripts(false); demoPlayer.play() }
  }
  const playIcon = playing ? <Pause aria-hidden /> : atEnd ? <RotateCcw aria-hidden /> : <Play aria-hidden />
  const playLabel = en ? (playing ? "Pause" : atEnd ? "Replay" : "Play") : (playing ? "暂停" : atEnd ? "重新播放" : "播放")
  const goTo = (index: number) => {
    setProgressKey((value) => value + 1)
    demoPlayer.goTo(index)
  }

  return (
    // 窄屏的 CC 面板会在外部按下时关闭。播放控件不应改变当前演示的面板。
    <aside onPointerDown={event => event.stopPropagation()} data-homepage={homepage || undefined} data-concept={scene?.script.id} data-intro={intro || undefined} className={`demo-director${collapsed ? " collapsed" : ""}`} aria-label="cc-stand 演示导演台">
      <style>{styles}</style>
      {!collapsed && (
      <div className="demo-progress-row">
        <nav className="demo-progress" aria-label={en ? "Progress" : "演示进度"}>
          {scene && <button type="button" className="demo-progress-segment" title={en ? "Feature preview" : "功能预览"} aria-label={en ? "Feature preview" : "功能预览"}
            aria-current={intro ? "step" : undefined} onClick={() => demoPlayer.goTo(scene.intro, true)}>
            <span className="demo-progress-fill" style={{ width: "100%" }} />
          </button>}
          {copy.steps.map((entry, index) => (
            <button
              type="button"
              key={`${script.id}-${index}-${index === stepIndex ? progressKey : 0}`}
              title={entry.title}
              aria-label={en ? `Step ${index + 1} · ${entry.title}` : `第 ${index + 1} 步：${entry.title}`}
              className={`demo-progress-segment${!intro && index === stepIndex ? " current" : ""}${!intro && index < stepIndex ? " completed" : ""}${index === stepIndex && playing ? " playing" : ""}${atEnd && index === stepIndex ? " finished" : ""}`}
              aria-current={!intro && index === stepIndex ? "step" : undefined}
              onClick={() => goTo(index)}
            >
              <span className="demo-progress-fill" style={{ animationDuration: `${stepDuration(script) / speed}ms` }} />
            </button>
          ))}
        </nav>
        <span className="demo-count">{count}</span>
      </div>
      )}
      <Dialog open={!homepage && showScripts} onOpenChange={(open) => {
        if (open) {
          demoPlayer.pause()
          setDirectoryState(script.id === designPlaylistId ? "design" : "scene")
        }
        setShowScripts(open)
      }}>
        {collapsed ? (
          <div className="demo-collapsed">
            {viewButton}
            {homepage ? <span className="demo-count">{count}</span> : (
              <DialogTrigger asChild>
                <button type="button" className="demo-brand" aria-label={en ? "Playlist" : "播放列表"} title="播放列表">
                  <Clapperboard aria-hidden /><span className="demo-count">{count}</span>
                </button>
              </DialogTrigger>
            )}
            <button type="button" className="demo-play" aria-label={playLabel} title={playLabel} onClick={togglePlay}>{playIcon}</button>
            <button type="button" className="demo-expand" aria-label={en ? "Show controls" : "展开导演台"} title={en ? "Show controls" : "展开"} onClick={() => setCollapsed(false)}><ChevronUp aria-hidden /></button>
          </div>
        ) : (
        <div className="demo-track-row">
          {homepage ? <span className="demo-track-secondary">{track}</span> : (
            <DialogTrigger asChild>
              <button type="button" className="demo-track-select" aria-label={en ? "Playlist" : "播放列表"} style={{ width: "auto", display: "flex", gap: 6 }}>
                <Clapperboard aria-hidden />
                <span className="demo-track-copy">
                  <span className="demo-track-primary">{copy.name}</span>
                  <span className="demo-track-secondary">{intro ? (en ? "Feature preview" : "功能预览") : track}</span>
                </span>
                <ChevronDown aria-hidden />
              </button>
            </DialogTrigger>
          )}
        </div>
        )}
        <DialogContent className="demo-script-dialog w-[calc(100%-2rem)]">
          <DialogTitle>播放列表</DialogTitle>
          <DialogDescription className="mb-4">选择一个剧本播放，或预览不同状态下的界面。</DialogDescription>
          <div role="tablist" aria-label="播放列表类型" className="flex gap-5 border-b border-border">
            <button type="button" role="tab" aria-selected={directory === "scene"} onClick={() => setDirectory("scene")}
              className="border-b-2 border-transparent px-1 pb-2 aria-selected:border-primary aria-selected:text-primary">场景</button>
            <button type="button" role="tab" aria-selected={directory === "design"} onClick={() => setDirectory("design")}
              className="border-b-2 border-transparent px-1 pb-2 aria-selected:border-primary aria-selected:text-primary">{designPlaylistScript.name}</button>
          </div>
          {directory === "scene" ? (
            <div className="max-h-[55vh] divide-y divide-border overflow-y-auto">
              {demoScripts.map((entry) => (
                <section key={entry.id} className="relative">
                  <button type="button" aria-label={`播放场景：${entry.name}`}
                    title={`播放${entry.name}`}
                    className="absolute right-1 top-3 grid size-9 place-items-center rounded-full bg-primary-soft text-primary hover:bg-primary hover:text-white"
                    onClick={() => playScene(entry.id)}><CirclePlay size={18} aria-hidden /></button>
                  <details className="group">
                    <summary className="mr-12 flex cursor-pointer list-none items-center gap-2 py-3 text-sm hover:text-primary">
                      <ChevronDown aria-hidden className="size-4 shrink-0 -rotate-90 group-open:rotate-0" />
                      <span>
                        <strong className={entry.id === script.id ? "text-primary" : ""}>{entry.name}</strong>
                        <span className="mt-0.5 block text-xs text-text-muted">{entry.subtitle}</span>
                      </span>
                    </summary>
                  <ol className="mt-3 space-y-1">
                    {entry.steps.map((step, index) => (
                      <li key={step.title}>
                        <a href={`?player=${entry.id}&step=${index}${themeQuery}`}
                          aria-current={script.id === entry.id && stepIndex === index ? "step" : undefined}
                          className="block rounded-md px-3 py-2 hover:bg-surface-muted aria-[current=step]:bg-primary-soft">
                          <span className="text-sm aria-[current=step]:text-primary"><span className="mr-2 text-xs text-text-muted">{String(index + 1).padStart(2, "0")}</span>{step.title}</span>
                          <span className="mt-1 block pl-7 text-xs leading-5 text-text-muted">{step.plot}</span>
                        </a>
                      </li>
                    ))}
                  </ol>
                  </details>
                </section>
              ))}
            </div>
          ) : (
            <div className="mt-4">
              <div className="mb-3">
                <strong className="block text-sm font-semibold">全部状态（{demoDesignCases.length}）</strong>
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
                        <a key={entry.id} href={`?player=${designPlaylistId}&case=${entry.id}&tab=design${themeQuery}`} target="_top"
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
          )}
        </DialogContent>
      </Dialog>
      {!collapsed && <div className="demo-control-row">
        {viewButton}
        <button type="button" aria-label={en ? "Previous" : "上一步"} title="上一步" disabled={intro || (!scene && stepIndex === 0)} onClick={() => scene && stepIndex === 0 ? demoPlayer.goTo(scene.intro, true) : goTo(stepIndex - 1)}><SkipBack aria-hidden /></button>
        <button type="button" className="demo-play" aria-label={playLabel} title={playLabel} onClick={togglePlay}>{playIcon}</button>
        <button type="button" aria-label={en ? "Next" : "下一步"} title="下一步" disabled={atEnd} onClick={() => goTo(intro ? 0 : stepIndex + 1)}><SkipForward aria-hidden /></button>
        <button type="button" className="demo-collapse" aria-label={en ? "Hide controls" : "收起播放栏"} title="收起播放栏" onClick={() => setCollapsed(true)}><ChevronDown aria-hidden /></button>
      </div>}
    </aside>
  )
}
