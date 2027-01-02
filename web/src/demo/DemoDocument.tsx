import { isValidElement, memo, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react"
import {
  ArrowLeft, ArrowRight, BookOpen, CheckCheck, ChevronRight, CirclePlay, ClipboardCheck,
  CodeXml, Download, Github, House, Layers, List, Menu, MessageCircle, MessagesSquare, Monitor,
  Moon, PanelsTopLeft, Puzzle, Search, Settings, SlidersHorizontal, Sun, Terminal, X,
} from "lucide-react"
import { CodeBlock } from "@/components/ui/code-block"
import { CcStandMark } from "@/components/cc-stand-mark"
import { applyResolvedTheme } from "@/lib/theme"
import { concepts, sceneCopy } from "./concepts"
import { demoScripts } from "./scripts"
import type { DemoScript } from "./types"
import { demoDesignCases, designPlaylistId, designPlaylistScript } from "./design"
import { DemoDesign, DemoFrame, type DocsTheme } from "./DemoDesign"

import docPages from "../../scripts/docs-pages.json"
import { searchDocs, createSearchSnippet } from "../../scripts/docs-search.mjs"
import Markdown from "react-markdown"
import remarkGfm from "remark-gfm"

const sources = import.meta.glob("../../../docs/user-guide/*.md", { eager: true, query: "?raw", import: "default" }) as Record<string, string>
const translations = import.meta.glob("../../scripts/docs-en/*.md", { eager: true, query: "?raw", import: "default" }) as Record<string, string>
function readGuide(id: string, label?: string) {
  const markdown = sources[`../../../docs/user-guide/${id}.md`]
  const title = markdown.split("\n", 1)[0].replace(/^# /, "")
  return { id, name: label ?? title, markdown }
}

const gettingStarted = readGuide("getting-started", "安装与首次使用")
// Skill 也用 npx 安装。总览只展示启动 cc-stand 的命令，不依赖示例顺序。
const quickStart = gettingStarted.markdown.match(/^```bash\r?\n(npx (?:--registry=\S+ )?cc-stand(?:@\S+)?)\r?\n```/m)?.[1]
const guideGroups = [
  { name: "快速开始", icon: Download, items: [
    gettingStarted, readGuide("configuration"),
  ] },
  { name: "功能指南", icon: Layers, items: [
    readGuide("stand-chat"), readGuide("a2ui", "对话交互卡片"), readGuide("codex-usage"),
    readGuide("agent-initiated-conversation", "发起临时单聊"),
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
const overview = { id: "README", name: "文档总览", markdown: "", group: "文档" }
const guides = [
  overview,
  ...guideGroups.flatMap(group => group.items.map(item => ({ ...item, group: group.name }))),
]

const groupNames = ["Getting started", "Features", "Common questions", "Setup", "Deployment", "Development"]
const englishGroups = guideGroups.map((group, i) => ({
  ...group, name: groupNames[i],
  items: group.items.map(({ id }) => {
    const markdown = translations[`../../scripts/docs-en/${id}.md`]
    return { id, name: markdown.split("\n", 1)[0].slice(2), markdown }
  }),
}))
const englishOverview = { id: "README", name: "Docs", markdown: "", group: "Docs" }
const englishGuides = [englishOverview, ...englishGroups.flatMap(group =>
  group.items.map(item => ({ ...item, group: group.name })))]
const conceptsList = concepts.map(entry => entry.script)
const scenarios = demoScripts.filter(script => !conceptsList.includes(script))

// 官网保留可直接引用的文章地址。离线单文件在自身查询串内导航。
function documentLinks(guideId: string | undefined, en: boolean) {
  const home = guideId ? guideId === "README" ? "../" : "../../" : "./"
  const help = guideId ? home + "help.html" : ""
  function doc(id: string, anchor = "") {
    const route = guideId && guides.some(guide => guide.id === id)
      ? home + "docs/" + (id === "README" ? "" : id + "/")
      : help + "?doc=" + id
    const translated = en && !scenarios.some(item => item.id === id)
    return route + (translated ? (route.includes("?") ? "&" : "?") + "lang=en" : "") + anchor
  }
  return { home, help, doc, en }
}
type Links = ReturnType<typeof documentLinks>

function makeIndex({ en, doc, help }: Links) {
  return [
    ...demoDesignCases.map((entry) => ({
      docTitle: `${designPlaylistScript.name} / ${entry.group}`, title: entry.title, text: entry.description,
      href: `${help}?player=${designPlaylistId}&case=${entry.id}&tab=design`,
    })),
    ...demoScripts.flatMap((script) => sceneCopy(script, en).steps.map((step, i) => ({
      docTitle: `${en ? "Demos" : "使用指南"} / ${sceneCopy(script, en).name}`, title: step.title, text: step.plot + " " + step.operation,
      href: doc(script.id, `#step-${i + 1}`),
    }))),
    ...(en ? englishGuides : guides).slice(1).flatMap((guide) => guide.markdown.split(/^## /m).map((part, i) => {
      const [heading, ...lines] = part.split("\n")
      return { docTitle: i ? `${guide.group} / ${guide.name}` : guide.group, title: i ? heading.replace(/ \{#[^}]+\}$/, "") : guide.name,
        text: lines.join(" "), kind: i ? "section" : "document",
        href: doc(guide.id) + (i ? (doc(guide.id).includes("?") ? "&" : "?") + "section=" + i : "") }
    })),
  ]
}

const themeKey = "cc-stand-docs-theme"

function prefersLightDocs() {
  try { return localStorage.getItem(themeKey) !== "dark" } catch { return true }
}

function DocsSearch({ theme, links }: { theme: DocsTheme; links: Links }) {
  const { en } = links
  const searchEntries = useMemo(() => makeIndex(links), [links])
  const label = en ? "Search docs" : "搜索文档"
  const input = useRef<HTMLInputElement>(null)
  const [query, setQuery] = useState("")
  const [active, setActive] = useState(0)
  const hits = query.trim() ? searchDocs(searchEntries, query) : []
  const destination = (href: string) => href.includes("?player=") ? `${href}&theme=${theme}` : href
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
      <input ref={input} type="search" aria-label={label} placeholder={label + "…"} value={query}
        aria-keyshortcuts="Meta+K Control+K"
        role="combobox" aria-controls="docs-hits" aria-expanded={!!query} aria-autocomplete="list"
        aria-activedescendant={hits[active] ? `docs-hit-${active}` : undefined}
        onChange={(e) => { setQuery(e.target.value); setActive(0) }}
        onKeyDown={(e) => {
          if (e.nativeEvent.isComposing) return
          if (e.key === "Escape") {
            setQuery("")
            e.currentTarget.blur()
          }
          if (e.key === "Enter" && hits[active]) location.assign(destination(hits[active].href))
          if (hits.length && (e.key === "ArrowDown" || e.key === "ArrowUp")) {
            e.preventDefault()
            const next = (active + (e.key === "ArrowDown" ? 1 : -1) + hits.length) % hits.length
            setActive(next)
            document.getElementById(`docs-hit-${next}`)?.scrollIntoView({ block: "nearest" })
          }
        }} />
      {query && <div id="docs-hits" role="listbox" aria-label={en ? "Search results" : "搜索结果"} className="docs-search-results">
        {hits.map((hit, i) => <a key={hit.href} id={`docs-hit-${i}`} href={destination(hit.href)} role="option" aria-selected={i === active}
          className="block px-4 py-3 text-sm hover:bg-surface-muted aria-selected:bg-primary-soft">
          <span className="block text-xs text-primary">{hit.docTitle}</span>
          <strong>{hit.title}</strong>
          <span className="block text-xs text-text-secondary">{createSearchSnippet(hit.text, hit.terms)}</span>
        </a>)}
        {!hits.length && <p className="p-3 text-sm text-text-secondary">{en ? "No results" : "没有找到相关文档"}</p>}
      </div>}
    </div>
  )
}

function guideLink(href: string, links: Links) {
  if (href.startsWith("?doc=")) return links.help + href
  const match = href.match(/^(?:\.\/)?([\w-]+)\.md(#.*)?$/)
  if (match && guides.some((doc) => doc.id === match[1])) return links.doc(match[1], match[2])
  if (href.startsWith("../")) return new URL(href, "https://github.com/alibaba/cc-stand/blob/main/docs/user-guide/").href
  return href
}

const scenarioIcons: Record<string, typeof MessageCircle> = {
  "routine-reply": MessageCircle, "group-support": MessagesSquare, "agent-handoff": Terminal,
  "personal-todo": ClipboardCheck, "approval-routing": CheckCheck, "code-review": CodeXml,
}

function DocsOverview({ links }: { links: Links }) {
  const { en, doc } = links
  return <>
    <h1>{en ? "Docs" : "文档总览"}</h1>
    <div className="docs-actions">
      <a className="docs-start" href={doc("getting-started")}>{en ? "Getting started" : "安装与首次使用"} <ArrowRight size={16} /></a>
      <a href="#交互演示"><CirclePlay size={18} /> {en ? "Try a demo" : "体验交互演示"}</a>
    </div>
    <section className="docs-overview">
      <h2 id="快速开始">{en ? "Quick start" : "快速开始"}</h2>
      {quickStart && <CodeBlock title={en ? "Terminal" : "终端"} text={quickStart} className="docs-code" />}
      <h2 id="交互演示">{en ? "Interactive demos" : "交互演示"}</h2>
      <p>{en ? "Interactive demos use sample data. No sign-in or outgoing messages." : "使用模拟数据，无需登录，不会发送真实消息。"}</p>
      {[conceptsList, scenarios].map((list, i) => <div key={i}>
        <h3>{i ? (en ? "Walkthroughs in Chinese" : "使用场景") : (en ? "Core concepts" : "核心设计")}</h3>
        <div className="docs-scenarios">
          {list.map(scenario => {
            const Icon = scenarioIcons[scenario.id] ?? CirclePlay
            const copy = sceneCopy(scenario, en)
            return <a key={scenario.id} href={doc(scenario.id)}>
              <Icon size={18} aria-hidden />
              <strong>{copy.name}</strong>
              <span>{copy.subtitle}</span>
              <ArrowRight size={16} aria-hidden />
            </a>
          })}
        </div>
      </div>)}
    </section>
  </>
}

// 长配置文档按原始 Markdown 渲染一次，大纲滚动和菜单切换时复用。
const GuideBody = memo(function GuideBody({ guide, links }: { guide: typeof guides[number]; links: Links }) {
  const { en, doc } = links
  if (guide.id === "README") return <DocsOverview links={links} />
  const related = docPages.find(page => page.slug === guide.id)?.demo
  const section = (Heading: "h2" | "h3" | "h4") => ({ children }: { children?: React.ReactNode }) => {
    const text = String(children)
    const fragment = en ? text.match(/ \{#([^}]+)\}$/) : null
    const task = related?.anchor === (fragment?.[1] ?? headingId(text)) ? related : undefined
    return <>
      <Heading id={fragment?.[1]}>{fragment ? text.slice(0, fragment.index) : children}</Heading>
      {task?.example && <a className="docs-related" href={doc(task.example, "#demo")}>
        <CirclePlay size={16} />{en ? "Demo in Chinese · " + task.exampleEn : "交互演示 · " + task.exampleZh}
      </a>}
    </>
  }
  return <>
    <div className="prose docs-prose">
      <Markdown remarkPlugins={[remarkGfm]} components={{
        h1: () => <>
          <h1>{guide.name}</h1>
          {guide.id === "getting-started" && <a className="docs-related" href={doc(en ? "steer-reply" : "routine-reply", "#demo")}>
            <CirclePlay size={16} />{en ? "Interactive demo · Review a reply" : "交互演示 · 从收到消息到批准回复"}
          </a>}
        </>,
        h2: section("h2"), h3: section("h3"), h4: section("h4"),
        a: ({ href, children }) => <a href={guideLink(href ?? "", links)}>{children}</a>,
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

function headingId(text: string) {
  return text.trim().toLowerCase().replace(/[^\p{L}\p{N}\s-]/gu, "").replace(/\s+/g, "-")
}

function currentAnchor() {
  // URL 中的中文锚点会被浏览器转义，异常的外部书签也应能打开正文。
  const hash = location.hash.slice(1)
  try {
    const id = decodeURIComponent(hash)
    if (id === "按场景学习" || id === "learn-by-example") return "交互演示"
    if (id === "添加第一个订阅") return "添加第一个对话"
    return id
  } catch { return hash }
}

export function DemoDocument({ script, guideId }: { script: DemoScript; guideId?: string }) {
  // 与同源官网共用阅读偏好，工作台的主题设置不受影响。
  const [light, setLight] = useState(prefersLightDocs)
  const theme = light ? "light" : "dark"
  useLayoutEffect(() => applyResolvedTheme(theme), [theme])
  useEffect(() => {
    const changed = (event: StorageEvent) => {
      if (event.key !== themeKey && event.key !== null) return
      if (event.storageArea && event.storageArea !== localStorage) return
      setLight(event.newValue !== "dark")
    }
    window.addEventListener("storage", changed)
    return () => window.removeEventListener("storage", changed)
  }, [])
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
  const [menu, setMenu] = useState<"site" | "docs" | "outline" | null>(null)
  const [activeStep, setActiveStep] = useState(0)
  const content = useRef<HTMLElement>(null)
  const frame = useRef<HTMLIFrameElement>(null)
  const directory = useRef<HTMLElement>(null)
  const outlineList = useRef<HTMLElement>(null)
  const params = new URLSearchParams(location.search)
  const requested = guideId ?? params.get("doc") ?? (params.has("design") ? null : "README")
  const en = params.get("lang") === "en" && !params.has("design") &&
    (guides.some(item => item.id === requested) || conceptsList.includes(script))
  const themeLabel = en ? (light ? "Dark mode" : "Light mode") : (light ? "切换为暗色" : "切换为亮色")
  const links = useMemo(() => documentLinks(guideId, en), [guideId, en])
  const { doc, help } = links
  const catalog = en ? englishGuides : guides
  const groups = en ? englishGroups : guideGroups
  const guideIndex = catalog.findIndex(entry => entry.id === requested)
  const guide = catalog[guideIndex]
  const previous = catalog[guideIndex - 1]
  const next = guideIndex >= 0 ? catalog[guideIndex + 1] : undefined
  const openScenario = (entry: DemoScript) => {
    setSelected(entry)
    setMenu(null)
    changeFull(true, true)
  }
  const designId = params.get("design")
  const designCase = demoDesignCases.find((entry) => entry.id === designId)
  const currentId = guide?.id ?? script.id
  const copy = sceneCopy(script, en)
  const lang = en ? "&lang=en" : ""
  const [anchor, setAnchor] = useState(currentAnchor)
  const title = designId ? designCase?.title ?? designPlaylistScript.name : guide?.name ?? copy.name
  useEffect(() => {
    document.documentElement.lang = en ? "en" : "zh-CN"
    document.title = `${title} · cc-stand ${en ? "Docs" : "文档"}`
  }, [title, en])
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
      const base = el.id || headingId(el.textContent ?? "")
      let id = base
      for (let n = 1; seen.has(id); n++) id = `${base}-${n}`
      el.id = id
      seen.add(id)
      if (el.tagName === "H2") el.dataset.docStep = ""
    }
    setHeadings(list.filter((el) => el.tagName === "H2").map((el) => ({ title: el.textContent ?? "", id: el.id })))
    const section = Number(new URLSearchParams(location.search).get("section"))
    if (section > 0) list.filter((el) => el.tagName === "H2")[section - 1]?.scrollIntoView()
  }, [guide])
  useLayoutEffect(() => {
    if (!location.hash) return
    const anchor = currentAnchor()
    document.getElementById(anchor)?.scrollIntoView({ block: anchor === "demo" ? "center" : "start" })
  }, [guide, script])
  const outline = designId ? [] : guide ? headings : copy.steps.map((step, i) => ({ title: step.title, id: `step-${i + 1}` }))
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
      setAnchor(anchor)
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
  const homeURL = developerPreview || location.protocol === "file:" ? "https://alibaba.github.io/cc-stand/" : links.home
  const home = homeURL + (en ? "?lang=en" : "")
  const showScenario = !guide && !designId
  const languageURL = (english: boolean) => {
    const target = new URL(location.href)
    if (english) target.searchParams.set("lang", "en")
    else target.searchParams.delete("lang")
    target.hash = anchor
    return target.href
  }
  const crumb = en ? guide?.group ?? "Demos" : designId ? "文档" : guide?.group ?? "使用场景"
  return (
    <div className="docs-shell" lang={en ? "en" : "zh-CN"} data-docs-theme={theme} onKeyDown={event => {
      if (event.key === "Escape") setMenu(null)
    }}>
      <header className="docs-header" onBlur={event => {
        if (menu === "site" && !event.currentTarget.contains(event.relatedTarget)) setMenu(null)
      }}>
        <a className="docs-brand" href={home} aria-label="cc-stand 官网首页">
          <CcStandMark />cc-stand
        </a>
        <button type="button" className="docs-icon docs-site-toggle" aria-label="切换导航"
          aria-expanded={menu === "site"} aria-controls="docs-site-nav"
          onClick={() => setMenu(menu === "site" ? null : "site")}>
          {menu === "site" ? <X size={20} /> : <Menu size={20} />}
        </button>
        <nav id="docs-site-nav" className="docs-site-nav" aria-label="主导航">
          <a href={home + "#ecosystem"}>{en ? "Ecosystem" : "生态"}</a>
          <a href={homeURL + "gallery/" + (en ? "?lang=en" : "")}>{en ? "Plugin Gallery" : "插件画廊"}</a>
          <a href={homeURL + "docs/" + (en ? "?lang=en" : "")} aria-current="page">{en ? "Docs" : "文档"}</a>
          <a href={home + "#community"}>{en ? "Community" : "社区"}</a>
          {developerPreview && <a href="/">工作台</a>}
        </nav>
        <DocsSearch theme={theme} links={links} />
        <div className="docs-utilities">
          <a href="https://github.com/alibaba/cc-stand" aria-label="GitHub 仓库" target="_blank" rel="noopener noreferrer">
            <Github size={19} /><span>GitHub</span>
          </a>
          <button type="button" className="docs-icon" aria-label={themeLabel} title={themeLabel} onClick={toggleTheme}>
            {light ? <Moon size={20} /> : <Sun size={20} />}
          </button>
          {(guide || (!designId && conceptsList.includes(script))) && <div className="docs-languages" aria-label="Language">
            <a href={languageURL(false)} hrefLang="zh-CN" aria-current={!en ? "true" : undefined}>中</a>
            <span>/</span>
            <a href={languageURL(true)} hrefLang="en" aria-current={en ? "true" : undefined}>EN</a>
          </div>}
          <a className="docs-download" href={home + "#download"}>{en ? "Download" : "下载"}</a>
        </div>
      </header>
      <div className="docs-mobile-bar">
        <button type="button" aria-label="切换文档导航" aria-expanded={menu === "docs"} aria-controls="docs-directory" className="docs-menu-button"
          onClick={() => setMenu(menu === "docs" ? null : "docs")}>{menu === "docs" ? <X size={15} /> : <BookOpen size={15} />} {en ? "Docs" : "文档目录"}</button>
        {!designId && <button type="button" aria-expanded={menu === "outline"} aria-controls="docs-outline"
          onClick={() => setMenu(menu === "outline" ? null : "outline")}><List size={16} /> {en ? "On this page" : "本页大纲"}</button>}
      </div>
      <aside id="docs-directory" className={`docs-sidebar${menu === "docs" ? " is-open" : ""}`}>
        <nav ref={directory} aria-label="文档目录" onClick={e => {
          if ((e.target as Element).closest("a")) setMenu(null)
        }}>
          <a className="docs-nav-item" href={guideIndex === 0 ? "#overview" : doc("README")}
            aria-current={guideIndex === 0 ? "page" : undefined}>
            <BookOpen size={17} /> {en ? "All docs" : "文档总览"}
          </a>
          <section>
            <h2>{en ? "Quick start" : "快速开始"}</h2>
            {groups[0].items.map((item, index) => (
              <a key={item.id} className="docs-nav-item" href={item.id === currentId ? "#overview" : doc(item.id)}
                aria-current={item.id === currentId ? "page" : undefined}>
                {index === 0 ? <Download size={16} /> : <SlidersHorizontal size={16} />} {item.name}
              </a>
            ))}
          </section>
          {[conceptsList, scenarios].map((list, i) => <section key={i}>
            <h2>{i ? (en ? "Walkthroughs · 中文" : "使用场景") : (en ? "Core concepts" : "核心设计")}</h2>
            {list.map((scenario) => {
              const label = sceneCopy(scenario, en).name
              return (
              <div key={scenario.id} className="docs-nav-item docs-nav-scenario">
                <button type="button" aria-label={en ? "Play " + label : `播放：${label}`} title={en ? "Play " + label : `播放${label}`}
                  onClick={() => openScenario(scenario)}><CirclePlay size={16} aria-hidden /></button>
                <a href={doc(scenario.id)} aria-current={!designId && scenario.id === currentId ? "page" : undefined}>
                  {label}
                </a>
              </div>
            )})}
          </section>)}
          <section aria-label={en ? "Guides" : "文档"}>
            <h2>{en ? "Guides" : "文档"}</h2>
            {groups.slice(1).map(({ name, items, icon: Icon }) => (
              <details key={name} open={guide?.group === name}>
                <summary className="docs-nav-item">
                  <Icon size={16} /> {name}<ChevronRight size={14} className="ml-auto" aria-hidden />
                </summary>
                <div>
                  {items.map(entry => (
                    <a key={entry.id} href={entry.id === currentId ? "#overview" : doc(entry.id)}
                      aria-current={entry.id === currentId ? "page" : undefined}
                      className="docs-nav-item">{entry.name}</a>
                  ))}
                </div>
              </details>
            ))}
          </section>
          <section>
            <a href={help + "?design=all"} aria-current={designId ? "page" : undefined} className="docs-nav-item">
              <PanelsTopLeft size={16} />{en ? "UI previews · 中文" : designPlaylistScript.name}
              <span className="ml-auto text-xs text-text-muted">{demoDesignCases.length}</span>
            </a>
          </section>
        </nav>
      </aside>
      {!designId && <aside id="docs-outline" className={`docs-outline${menu === "outline" ? " is-open" : ""}`}>
        <h2>{en ? "On this page" : "本页大纲"}</h2>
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
            <a href={home} aria-label="首页"><House size={15} /></a>
            <ChevronRight size={13} />
            <a href={doc("README")}>{guideIndex === 0 ? (en ? "Home" : "文档") : crumb}</a>
            <ChevronRight size={13} /><span>{title}</span>
          </nav>
          {designId ? <DemoDesign selected={designCase} theme={theme} /> : guide ? <>
            <GuideBody guide={guide} links={links} />
            <nav aria-label="文章翻页" className="docs-pager">
              {previous && <a rel="prev" href={doc(previous.id)}>
                <span><ArrowLeft size={14} />{en ? "Previous" : "上一篇"}</span>{previous.name}
              </a>}
              {next && <a rel="next" href={doc(next.id)}>
                <span>{en ? "Next" : "下一篇"}<ArrowRight size={14} /></span>{next.name}
              </a>}
            </nav>
          </> : <>
            <h1>{copy.name}</h1>
            <p className="docs-lead">{copy.subtitle} · {copy.steps.length} {en ? "steps" : "步"}</p>
          </>}
          {(showScenario || full) && <div id="demo" className={`@container overflow-clip bg-surface ${full
            ? "fixed inset-0 z-50 h-dvh w-screen"
            : "h-[clamp(340px,68dvh,760px)] rounded-xl border border-border"}`}>
            <DemoFrame key={selected.id} frame={frame} theme={theme} title={`${sceneCopy(selected, en).name} · ${en ? "Interactive demo" : "交互演示"}`}
              src={`${help}?player=${encodeURIComponent(selected.id)}${lang}${guide ? "&autoplay" : ""}`}
              className={`block size-full origin-top-left ${full ? "" : "@min-[640px]:size-[125%] @min-[640px]:scale-80"}`} />
          </div>}
          {showScenario && <ol className="docs-steps">
            {copy.steps.map((step, i) => (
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
