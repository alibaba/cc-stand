import { isValidElement, memo, useEffect, useLayoutEffect, useRef, useState } from "react"
import {
  ArrowLeft, ArrowRight, ArrowUpRight, BookOpen, CheckCheck, ChevronRight, CirclePlay, ClipboardCheck,
  CodeXml, Download, Github, House, Layers, List, MessageCircle, MessagesSquare, Monitor,
  Moon, PanelsTopLeft, Puzzle, Search, Settings, SlidersHorizontal, Sun, Terminal, X,
} from "lucide-react"
import { CodeBlock } from "@/components/ui/code-block"
import darkAvatar from "@/assets/brand/cc-stand-avatar-dark-128.png?inline"
import lightAvatar from "@/assets/brand/cc-stand-avatar-light-128.png?inline"
import { demoScripts } from "./scripts"
import type { DemoScript } from "./types"
import { demoDesignCases, designPlaylistId, designPlaylistScript } from "./design"
import { DemoDesign, DemoFrame, type DocsTheme } from "./DemoDesign"

import docPages from "../../scripts/docs-pages.json"
import { searchDocs, createSearchSnippet } from "../../scripts/docs-search.mjs"
import Markdown from "react-markdown"
import remarkGfm from "remark-gfm"

const sources = import.meta.glob("../../../docs/user-guide/*.md", { eager: true, query: "?raw", import: "default" }) as Record<string, string>
function readGuide(id: string, label?: string) {
  const markdown = sources[`../../../docs/user-guide/${id}.md`]
  const title = markdown.split("\n", 1)[0].replace(/^# /, "")
  return { id, name: label ?? title, markdown }
}

const gettingStarted = readGuide("getting-started", "安装与首次使用")
// 总览复用入门指南的第一段终端命令，避免两处安装步骤不一致。
const quickStart = gettingStarted.markdown.match(/^```bash\r?\n([\s\S]*?)\r?\n```/m)?.[1]
const guideGroups = [
  { name: "快速开始", icon: Download, items: [
    gettingStarted, readGuide("configuration"),
  ] },
  { name: "功能指南", icon: Layers, items: [
    readGuide("long-running"), readGuide("codex-usage"), readGuide("agent-initiated-conversation", "发起临时单聊"),
  ] },
  { name: "场景问答", icon: MessagesSquare, items: docPages
    .filter(page => page.group === "场景问答")
    .map(page => readGuide(page.slug, page.navTitle)) },
  { name: "专项配置", icon: Settings, items: [readGuide("qwenwork"), readGuide("pi")] },
  { name: "部署与维护", icon: Monitor, items: [readGuide("deployment"), readGuide("troubleshooting")] },
  { name: "开发与扩展", icon: Puzzle, items: [
    readGuide("architecture"), readGuide("plugins", "开发 Agent 与消息平台插件"), readGuide("peer-handoff", "对接 task-intake"),
  ] },
]
const overview = { ...readGuide("README", "文档总览"), group: "技术文档" }
const guides = [
  overview,
  ...guideGroups.flatMap(group => group.items.map(item => ({ ...item, group: group.name }))),
]

const searchEntries = [
  ...demoDesignCases.map((entry) => ({
    docTitle: `${designPlaylistScript.name} / ${entry.group}`, title: entry.title, text: entry.description,
    href: `?player=${designPlaylistId}&case=${entry.id}&tab=design`,
  })),
  ...demoScripts.flatMap((script) => script.steps.map((step, i) => ({
    docTitle: `使用指南 / ${script.name}`, title: step.title, text: step.plot + " " + step.operation,
    href: `?doc=${script.id}#step-${i + 1}`,
  }))),
  ...guides.flatMap((guide) => guide.markdown.split(/^## /m).map((part, i) => {
    const [heading, ...lines] = part.split("\n")
    return { docTitle: i ? `${guide.group} / ${guide.name}` : guide.group, title: i ? heading : guide.name,
      text: lines.join(" "), kind: i ? "section" : "document",
      href: `?doc=${guide.id}${i ? "&section=" + i : ""}` }
  })),
]

const themeKey = "cc-stand-docs-theme"

function prefersLightDocs() {
  try { return localStorage.getItem(themeKey) === "light" } catch { return false }
}

function DocsSearch({ theme }: { theme: DocsTheme }) {
  const input = useRef<HTMLInputElement>(null)
  const [query, setQuery] = useState("")
  const [active, setActive] = useState(0)
  const hits = query.trim() ? searchDocs(searchEntries, query) : []
  const destination = (href: string) => href.startsWith("?player=") ? `${href}&theme=${theme}` : href
  useEffect(() => {
    if (location.hash === "#search-input") input.current?.focus()
    const focusSearch = (event: KeyboardEvent) => {
      if (event.isComposing || !(event.metaKey || event.ctrlKey) || event.key.toLowerCase() !== "k") return
      event.preventDefault()
      input.current?.focus()
      input.current?.select()
    }
    document.addEventListener("keydown", focusSearch)
    return () => document.removeEventListener("keydown", focusSearch)
  }, [])
  return (
    <div role="search" className="docs-search" onBlur={(e) => {
      if (!e.currentTarget.contains(e.relatedTarget)) setQuery("")
    }}>
      <Search size={16} aria-hidden />
      <kbd aria-hidden>{navigator.platform?.startsWith("Mac") ? "⌘ K" : "Ctrl K"}</kbd>
      <input ref={input} type="search" aria-label="搜索文档" placeholder="搜索文档…" value={query}
        aria-keyshortcuts="Meta+K Control+K"
        role="combobox" aria-controls="docs-hits" aria-expanded={!!query} aria-autocomplete="list"
        aria-activedescendant={hits[active] ? `docs-hit-${active}` : undefined}
        onChange={(e) => { setQuery(e.target.value); setActive(0) }}
        onKeyDown={(e) => {
          if (e.nativeEvent.isComposing) return
          if (e.key === "Escape") setQuery("")
          if (e.key === "Enter" && hits[active]) location.assign(destination(hits[active].href))
          if (hits.length && (e.key === "ArrowDown" || e.key === "ArrowUp")) {
            e.preventDefault()
            const next = (active + (e.key === "ArrowDown" ? 1 : -1) + hits.length) % hits.length
            setActive(next)
            document.getElementById(`docs-hit-${next}`)?.scrollIntoView({ block: "nearest" })
          }
        }} />
      {query && <div id="docs-hits" role="listbox" aria-label="搜索结果" className="docs-search-results">
        {hits.map((hit, i) => <a key={hit.href} id={`docs-hit-${i}`} href={destination(hit.href)} role="option" aria-selected={i === active}
          className="block px-4 py-3 text-sm hover:bg-surface-muted aria-selected:bg-primary-soft">
          <span className="block text-xs text-primary">{hit.docTitle}</span>
          <strong>{hit.title}</strong>
          <span className="block text-xs text-text-secondary">{createSearchSnippet(hit.text, hit.terms)}</span>
        </a>)}
        {!hits.length && <p className="p-3 text-sm text-text-secondary">没有找到相关文档</p>}
      </div>}
    </div>
  )
}

function guideLink(href: string) {
  const match = href.match(/^(?:\.\/)?([\w-]+)\.md(#.*)?$/)
  if (match && guides.some((doc) => doc.id === match[1])) return `?doc=${match[1]}${match[2] ?? ""}`
  if (href.startsWith("../")) return new URL(href, "https://github.com/alibaba/cc-stand/blob/main/docs/user-guide/").href
  return href
}

const scenarioIcons: Record<string, typeof MessageCircle> = {
  "routine-reply": MessageCircle, "group-support": MessagesSquare, "agent-handoff": Terminal,
  "personal-todo": ClipboardCheck, "approval-routing": CheckCheck, "code-review": CodeXml,
}

function DocsOverview() {
  return <>
    <h1>文档总览</h1>
    <p className="docs-lead">让本机 Agent 跟进钉钉消息、处理任务并起草回复。默认由你核对草稿，批准后再发送。</p>
    <div className="docs-actions">
      <a className="docs-start" href="?doc=getting-started">安装与首次使用 <ArrowRight size={16} /></a>
      <a href={`?doc=${demoScripts[0].id}#demo`}><CirclePlay size={18} /> 体验交互演示</a>
    </div>
    <section className="docs-overview">
      <h2 data-intro>快速开始</h2>
      <p>准备好 Node.js、个人钉钉账号和一个已登录的 Agent。在终端运行以下命令，打开本机控制台。</p>
      {quickStart && <CodeBlock title="终端" text={quickStart} className="docs-code" />}
      <p>不带参数运行会同时启动控制台和后台服务。点左下角的「全局设置」，在「服务与连接」中登录个人钉钉账号，到「Agent」确认所用的 Agent；自动建立哪些对话、交给谁处理，在对话列表上方的「新对话的默认规则」里设。</p>
      <h2 data-intro>按场景学习</h2>
      <p>选择一个场景，跟随演示逐步操作。演示使用模拟数据，无需登录，也不会发送真实消息。</p>
      <div className="docs-scenarios">
        {demoScripts.map(scenario => {
          const Icon = scenarioIcons[scenario.id] ?? CirclePlay
          return <a key={scenario.id} href={`?doc=${scenario.id}`}>
            <Icon size={18} aria-hidden />
            <strong>{scenario.name}</strong>
            <span>{scenario.subtitle}</span>
            <ArrowRight size={16} aria-hidden />
          </a>
        })}
      </div>
    </section>
  </>
}

// 长配置文档按原始 Markdown 渲染一次，大纲滚动和菜单切换时复用。
const GuideBody = memo(function GuideBody({ guide }: { guide: typeof guides[number] }) {
  return <>
    {guide === overview && <DocsOverview />}
    <div className="prose docs-prose">
      <Markdown remarkPlugins={[remarkGfm]} components={{
        h1: () => guide === overview ? <h2 data-intro>文档说明</h2> : <h1>{guide.name}</h1>,
        a: ({ href, children }) => <a href={guideLink(href ?? "")}>{children}</a>,
        pre: ({ children }) => {
          if (!isValidElement<{ children?: string; className?: string }>(children)
              || typeof children.props.children !== "string") return <pre>{children}</pre>
          return <CodeBlock className="docs-code not-prose" collapseAt={Infinity}
            title={children.props.className?.replace(/^language-/, "")}
            text={children.props.children.replace(/\n$/, "")} />
        },
      }}>{guide.markdown}</Markdown>
    </div>
  </>
})

function currentAnchor() {
  // URL 中的中文锚点会被浏览器转义，异常的外部书签也应能打开正文。
  const hash = location.hash.slice(1)
  try { return decodeURIComponent(hash) } catch { return hash }
}

export function DemoDocument({ script }: { script: DemoScript }) {
  // 与同源官网共用阅读偏好，工作台的主题设置不受影响。
  const [light, setLight] = useState(prefersLightDocs)
  const theme = light ? "light" : "dark"
  useEffect(() => {
    const changed = (event: StorageEvent) => {
      if (event.key !== themeKey && event.key !== null) return
      if (event.storageArea && event.storageArea !== localStorage) return
      setLight(event.newValue === "light")
    }
    window.addEventListener("storage", changed)
    return () => window.removeEventListener("storage", changed)
  }, [])
  const themeLabel = light ? "切换为暗色" : "切换为亮色"
  const toggleTheme = () => {
    setLight(!light)
    try { localStorage.setItem(themeKey, light ? "dark" : "light") } catch { /* 离线文件可能禁用存储。 */ }
  }
  const [selected, setSelected] = useState(script)
  const [full, setFull] = useState(() => new URLSearchParams(location.search).has("full"))
  const autoplay = useRef(false)
  const changeFull = (next: boolean, play = false) => {
    autoplay.current = play
    const url = new URL(location.href)
    if (next) url.searchParams.set("full", "1")
    else url.searchParams.delete("full")
    history.replaceState(null, "", url)
    setFull(next)
  }
  const [menu, setMenu] = useState<"docs" | "outline" | null>(null)
  const [activeStep, setActiveStep] = useState(0)
  const content = useRef<HTMLElement>(null)
  const frame = useRef<HTMLIFrameElement>(null)
  const directory = useRef<HTMLElement>(null)
  const outlineList = useRef<HTMLElement>(null)
  const params = new URLSearchParams(location.search)
  const guideIndex = guides.findIndex(entry => entry.id === params.get("doc"))
  const guide = guides[guideIndex]
  const previous = guides[guideIndex - 1]
  const next = guideIndex >= 0 ? guides[guideIndex + 1] : undefined
  const openScenario = (entry: DemoScript) => {
    setSelected(entry)
    setMenu(null)
    changeFull(true, true)
  }
  const designId = params.get("design")
  const designCase = demoDesignCases.find((entry) => entry.id === designId)
  const currentId = guide?.id ?? script.id
  const title = designId ? designCase?.title ?? designPlaylistScript.name : guide?.name ?? script.name
  useEffect(() => {
    document.title = `${title} · cc-stand 文档`
  }, [title])
  useLayoutEffect(() => {
    directory.current?.querySelector('a[aria-current="page"]')?.scrollIntoView({ block: "nearest" })
  }, [menu, currentId, designId])
  useEffect(() => {
    outlineList.current?.querySelector('a[aria-current="location"]')?.scrollIntoView({ block: "nearest" })
  }, [activeStep, menu])
  const [headings, setHeadings] = useState<{ title: string; id: string }[]>([])
  useLayoutEffect(() => {
    if (!guide || !content.current) return
    const list = Array.from(content.current.querySelectorAll<HTMLElement>("article h2, article h3, article h4"))
    const seen = new Set<string>()
    for (const el of list) {
      const base = (el.textContent ?? "").trim().toLowerCase().replace(/[^\p{L}\p{N}\s-]/gu, "").replace(/\s+/g, "-")
      let id = base
      for (let n = 1; seen.has(id); n++) id = `${base}-${n}`
      el.id = id
      seen.add(id)
      if (el.tagName === "H2") el.dataset.docStep = ""
    }
    setHeadings(list.filter((el) => el.tagName === "H2").map((el) => ({ title: el.textContent ?? "", id: el.id })))
    const section = Number(new URLSearchParams(location.search).get("section"))
    // 搜索结果的序号来自源文件，概览页的额外导读不参与计数。
    if (section > 0) list.filter((el) => el.tagName === "H2" && !el.hasAttribute("data-intro"))[section - 1]?.scrollIntoView()
  }, [guide])
  useLayoutEffect(() => {
    if (!location.hash) return
    const anchor = currentAnchor()
    document.getElementById(anchor)?.scrollIntoView({ block: anchor === "demo" ? "center" : "start" })
  }, [guide, script])
  const outline = designId ? [] : guide ? headings : script.steps.map((step, i) => ({ title: step.title, id: `step-${i + 1}` }))
  const outlineTarget = useRef<number | null>(null)

  useEffect(() => {
    const child = frame.current?.contentWindow
    const sync = () => child?.postMessage({ type: "demo-view", full, autoplay: autoplay.current }, "*")
    const receive = (event: MessageEvent) => {
      if (event.source !== child) return
      if (event.data === "demo-ready") sync()
      if (event.data === "demo-fullscreen") changeFull(true)
      if (event.data === "demo-return") {
        changeFull(false)
        setSelected(script)
      }
    }
    window.addEventListener("message", receive)
    sync()
    return () => window.removeEventListener("message", receive)
  }, [full, selected, script])

  useEffect(() => {
    const main = content.current
    if (!main) return
    const sections = Array.from(main.querySelectorAll<HTMLElement>("[data-doc-step]"))
    const update = () => {
      const top = main.getBoundingClientRect().top + 32
      const atEnd = main.scrollTop > 0 && main.scrollTop + main.clientHeight >= main.scrollHeight - 1
      // 页尾多条锚点共用同一滚动位置，保留用户点选的步骤。
      if (!atEnd) outlineTarget.current = null
      setActiveStep(atEnd ? outlineTarget.current ?? sections.length : sections.filter((section) => section.getBoundingClientRect().top <= top).length)
    }
    const followHash = () => {
      const anchor = currentAnchor()
      const index = sections.findIndex(section => section.id === anchor)
      outlineTarget.current = index >= 0 ? index + 1 : null
      update()
    }
    followHash()
    window.addEventListener("hashchange", followHash)
    main.addEventListener("scroll", update, { passive: true })
    window.addEventListener("resize", update)
    return () => {
      window.removeEventListener("hashchange", followHash)
      main.removeEventListener("scroll", update)
      window.removeEventListener("resize", update)
    }
  }, [guide, script])

  const developerPreview = /^\/help\/demo\/?$/.test(location.pathname)
  const homeURL = developerPreview || location.protocol === "file:" ? "https://alibaba.github.io/cc-stand/" : "./"
  const showScenario = !guide && !designId
  const crumb = designId ? "文档" : guide?.group ?? "使用场景"
  return (
    <div className="docs-shell" data-docs-theme={theme} onKeyDown={event => {
      if (event.key === "Escape") setMenu(null)
    }}>
      <header className="docs-header">
        <div className="docs-brand">
          <a href={homeURL} aria-label="cc-stand 官网首页">
            <img width="40" height="40" src={light ? lightAvatar : darkAvatar} alt="" />cc-stand
          </a>
          <a href="?doc=README">文档</a>
        </div>
        <DocsSearch theme={theme} />
        <div className="docs-utilities">
          <a href="https://github.com/alibaba/cc-stand" aria-label="GitHub 仓库" target="_blank" rel="noopener noreferrer">
            <Github size={17} /><span>GitHub <ArrowUpRight size={14} /></span>
          </a>
          {developerPreview ? <a href="/">工作台</a> : <a href={homeURL}>回到官网</a>}
          <button type="button" className="docs-icon" aria-label={themeLabel} title={themeLabel} onClick={toggleTheme}>
            {light ? <Moon size={17} /> : <Sun size={17} />}
          </button>
        </div>
      </header>
      <div className="docs-mobile-bar">
        <button type="button" aria-label="切换文档导航" aria-expanded={menu === "docs"} aria-controls="docs-directory" className="docs-menu-button"
          onClick={() => setMenu(menu === "docs" ? null : "docs")}>{menu === "docs" ? <X size={15} /> : <BookOpen size={15} />} 文档目录</button>
        {!designId && <button type="button" aria-expanded={menu === "outline"} aria-controls="docs-outline"
          onClick={() => setMenu(menu === "outline" ? null : "outline")}><List size={16} /> 本页大纲</button>}
      </div>
      <aside id="docs-directory" className={`docs-sidebar${menu === "docs" ? " is-open" : ""}`}>
        <nav ref={directory} aria-label="文档目录" onClick={e => {
          if ((e.target as Element).closest("a")) setMenu(null)
        }}>
          <a className="docs-nav-item" href={guide === overview ? "#overview" : "?doc=README"}
            aria-current={guide === overview ? "page" : undefined}>
            <BookOpen size={17} /> 文档总览
          </a>
          <section>
            <h2>快速开始</h2>
            {guideGroups[0].items.map((item, index) => (
              <a key={item.id} className="docs-nav-item" href={item.id === currentId ? "#overview" : `?doc=${item.id}`}
                aria-current={item.id === currentId ? "page" : undefined}>
                {index === 0 ? <Download size={16} /> : <SlidersHorizontal size={16} />} {item.name}
              </a>
            ))}
          </section>
          <section aria-label="使用指南">
            <h2>使用场景</h2>
            {demoScripts.map((scenario) => (
              <div key={scenario.id} className="docs-nav-item docs-nav-scenario">
                <button type="button" aria-label={`播放：${scenario.name}`} title={`播放${scenario.name}`}
                  onClick={() => openScenario(scenario)}><CirclePlay size={16} aria-hidden /></button>
                <a href={`?doc=${scenario.id}`} aria-current={!designId && scenario.id === currentId ? "page" : undefined}>
                  {scenario.name}
                </a>
              </div>
            ))}
          </section>
          <section aria-label="技术文档">
            <h2>技术文档</h2>
            {guideGroups.slice(1).map(({ name, items, icon: Icon }) => (
              <details key={name} open={guide?.group === name}>
                <summary className="docs-nav-item">
                  <Icon size={16} /> {name}<ChevronRight size={14} className="ml-auto" aria-hidden />
                </summary>
                <div>
                  {items.map(entry => (
                    <a key={entry.id} href={entry.id === currentId ? "#overview" : `?doc=${entry.id}`}
                      aria-current={entry.id === currentId ? "page" : undefined}
                      className="docs-nav-item">{entry.name}</a>
                  ))}
                </div>
              </details>
            ))}
          </section>
          <section>
            <a href="?design=all" aria-current={designId ? "page" : undefined} className="docs-nav-item">
              <PanelsTopLeft size={16} />{designPlaylistScript.name}
              <span className="ml-auto text-xs text-text-muted">{demoDesignCases.length}</span>
            </a>
          </section>
        </nav>
      </aside>
      {!designId && <aside id="docs-outline" className={`docs-outline${menu === "outline" ? " is-open" : ""}`}>
        <h2>本页大纲</h2>
        <nav ref={outlineList} aria-label="本页大纲">
          <ol>
            {[{ id: "overview", title }, ...outline].map((step, i) => (
              <li key={step.id}><a href={`#${step.id}`} onClick={() => {
                setMenu(null)
                outlineTarget.current = i
                setActiveStep(i)
              }} aria-current={activeStep === i ? "location" : undefined}>{step.title}</a></li>
            ))}
          </ol>
        </nav>
      </aside>}
      <main ref={content} className={designId ? "docs-main docs-design" : "docs-main"}>
        <article id="overview">
          <nav aria-label="面包屑" className="docs-crumb">
            <a href={homeURL} aria-label="首页"><House size={15} /></a>
            <ChevronRight size={13} />
            <a href="?doc=README">{guide === overview ? "文档" : crumb}</a>
            <ChevronRight size={13} /><span>{title}</span>
          </nav>
          {designId ? <DemoDesign selected={designCase} theme={theme} /> : guide ? <>
            <GuideBody guide={guide} />
            <nav aria-label="文章翻页" className="docs-pager">
              {previous && <a rel="prev" href={`?doc=${previous.id}`}>
                <span><ArrowLeft size={14} />上一篇</span>{previous.name}
              </a>}
              {next && <a rel="next" href={`?doc=${next.id}`}>
                <span>下一篇<ArrowRight size={14} /></span>{next.name}
              </a>}
            </nav>
          </> : <>
            <h1>{script.name}</h1>
            <p className="docs-lead">{script.subtitle} · {script.steps.length} 步</p>
          </>}
          {(showScenario || full) && <div id="demo" className={`@container overflow-clip bg-surface ${full
            ? "fixed inset-0 z-50 h-dvh w-screen"
            : "h-[clamp(340px,68dvh,760px)] rounded-xl border border-border"}`}>
            <DemoFrame key={selected.id} frame={frame} theme={theme} title={`${selected.name} · 交互演示`}
              src={`?player=${encodeURIComponent(selected.id)}${guide ? "&autoplay" : ""}`}
              className={`block size-full origin-top-left ${full ? "" : "@min-[640px]:size-[125%] @min-[640px]:scale-80"}`} />
          </div>}
          {showScenario && <ol className="docs-steps">
            {script.steps.map((step, i) => (
              <li key={step.title} id={`step-${i + 1}`} data-doc-step>
                <h2><span>{i + 1}</span>{step.title}</h2>
                <p>{step.plot}</p>
                <p>{step.operation}</p>
                {step.decision && <p className="text-text-muted">{step.decision}</p>}
              </li>
            ))}
          </ol>}
        </article>
      </main>
    </div>
  )
}
