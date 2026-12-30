import { useLayoutEffect, useRef, useState } from "react"
import { Link, useParams } from "@tanstack/react-router"
import { ChevronRight, Clock, FileText, Folder, Pencil, Plus, X } from "lucide-react"
import Markdown from "react-markdown"
import remarkGfm from "remark-gfm"
import { toast } from "sonner"
import { useSubscriptions } from "@/api/queries"
import { StandAvatar } from "@/components/stand-avatar"
import { Button } from "@/components/ui/button"
import { FullscreenRuleEditor } from "@/components/fullscreen-rule-editor"
import { mermaidPre } from "@/components/mermaid-diagram"
import { GlobalBadge } from "./CcStand"
import { Chips } from "./AddConversationDialog"
import { folderLabel, whenLabel, type KnowledgeCc, type KnowledgeDoc } from "./knowledge"
import { isNamedStand, type Stand } from "./stands"
import { useKnowledgeDocs, useStands, useUpdateKnowledgeDoc } from "./api"
import { roadmapFrame, roadmapPage, roadmapSidebarRow, roadmapTitle } from "./layout"

// 知识库：Stand 写的文档和你放进来的资料。每份标明出处（哪个 Stand 在哪个对话因为什么写的，或你添加的），
// 写明 CC 给了哪些 Stand（只作资料，或文档改了时让它处理）；可以直接编辑。首页是「最近」，按时间倒序。
// 原型仓库里的文档（「cc-stand 路线图」文件夹）只读，不进「最近」。

type FolderNode = { name: string; folders: FolderNode[]; docs: KnowledgeDoc[] }

function buildTree(docs: KnowledgeDoc[]): FolderNode {
  const root: FolderNode = { name: "", folders: [], docs: [] }
  for (const doc of docs) {
    let node = root
    for (const name of doc.folders) {
      let next = node.folders.find(folder => folder.name === name)
      if (!next) node.folders.push(next = { name, folders: [], docs: [] })
      node = next
    }
    node.docs.push(doc)
  }
  return root
}

function FolderBranch({ folder, activeId }: { folder: FolderNode; activeId?: string }) {
  return (
    <details open className="group/folder">
      <summary className="flex min-w-0 cursor-pointer list-none items-center gap-1.5 rounded-md px-2 py-1.5 text-sm text-text-secondary hover:bg-surface-muted [&::-webkit-details-marker]:hidden">
        <ChevronRight className="size-3.5 shrink-0 text-text-muted group-open/folder:rotate-90" aria-hidden />
        <Folder className="size-4 shrink-0 text-text-muted" aria-hidden />
        <span className="truncate">{folderLabel(folder.name)}</span>
      </summary>
      <ul className="pl-3">
        {folder.docs.map(doc => (
          <li key={doc.id}>
            <Link to="/knowledge/$documentId" params={{ documentId: doc.id }}
              aria-current={doc.id === activeId ? "page" : undefined} title={doc.title} className={roadmapSidebarRow}>
              <FileText className="size-3.5 shrink-0 text-text-muted" aria-hidden />
              <span className="truncate">{doc.title}</span>
            </Link>
          </li>
        ))}
        {folder.folders.map(child => <li key={child.name}><FolderBranch folder={child} activeId={activeId} /></li>)}
      </ul>
    </details>
  )
}

export function RoadmapKnowledgePage() {
  const documentId = useParams({ strict: false, select: (params) => params.documentId })
  const docs = useKnowledgeDocs()
  const selected = documentId ? docs.find(({ id }) => id === documentId) ?? docs[0] : undefined
  const tree = buildTree(docs)

  return (
    <section className="flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden bg-background sm:flex-row">
      <nav aria-label="知识库目录" className="max-h-[40dvh] shrink-0 overflow-y-auto bg-surface-muted/35 px-2 pb-2 pt-3 sm:max-h-none sm:w-app-sidebar sm:pb-24">
        <Link to="/knowledge" activeOptions={{ exact: true }} aria-current={!documentId ? "page" : undefined}
          className={`mb-2 ${roadmapSidebarRow}`}>
          <Clock className="size-4 shrink-0 text-text-muted" aria-hidden />最近
        </Link>
        {tree.folders.map(folder => <FolderBranch key={folder.name} folder={folder} activeId={selected?.id} />)}
      </nav>
      {selected ? <KnowledgeDocumentView key={selected.id} doc={selected} /> : <KnowledgeRecent docs={docs} />}
    </section>
  )
}

/** 出处：哪个 Stand 在哪个对话因为什么写的，点了到那个对话；你添加的写「你添加」 */
function SourceLine({ doc, compact = false }: { doc: KnowledgeDoc; compact?: boolean }) {
  const stands = useStands()
  const subscriptions = useSubscriptions()
  const source = doc.source
  if (source.by === "user") return <span className="text-xs text-text-muted">你添加 · {whenLabel(source.at)}</span>
  if (source.by === "repo") return <span className="break-all text-xs text-text-muted">仓库 · {source.path} · 只读</span>
  const stand = stands.find(({ id }) => id === source.standId)
  const conversation = subscriptions.data?.find(({ id }) => id === source.subscriptionId)?.name ?? source.subscriptionId
  const text = [stand?.name ?? "Stand", conversation, whenLabel(source.at), source.reason].join(" · ")
  if (compact) return <span className="text-xs text-text-muted">{text}</span>
  return (
    <Link to="/subscriptions/$subscriptionId" params={{ subscriptionId: source.subscriptionId }} search={{ side: "activity" }}
      className="inline-flex min-w-0 items-center gap-1.5 text-xs text-text-muted hover:text-primary">
      {stand && <StandAvatar name={stand.name} character={stand.character} className="size-5" />}
      <span className="truncate">{text} ›</span>
    </Link>
  )
}

function KnowledgeRecent({ docs }: { docs: KnowledgeDoc[] }) {
  const recent = docs.filter(({ source }) => source.by !== "repo").sort((a, b) => b.source.at.localeCompare(a.source.at))
  return (
    <section aria-labelledby="knowledge-recent" className="min-h-0 min-w-0 flex-1 overflow-y-auto">
      <div className={roadmapPage}>
        <h1 id="knowledge-recent" className={`mb-6 ${roadmapTitle}`}>最近</h1>
        <ul className="space-y-0.5">
          {recent.map(doc => (
            <li key={doc.id}>
              <Link to="/knowledge/$documentId" params={{ documentId: doc.id }}
                className="flex min-w-0 items-center gap-3 rounded-lg px-2 py-2.5 hover:bg-surface-muted">
                <FileText className="size-4 shrink-0 text-text-muted" aria-hidden />
                <span className="min-w-0 flex-1">
                  <span className="block truncate text-sm font-medium">{doc.title}</span>
                  <SourceLine doc={doc} compact />
                </span>
                <span className="hidden shrink-0 text-xs text-text-muted sm:inline">{doc.folders.map(folderLabel).slice(1).join(" / ")}</span>
              </Link>
            </li>
          ))}
        </ul>
      </div>
    </section>
  )
}

const knowledgeTriggers = [
  { value: "reference" as const, label: "只作资料" },
  { value: "changed" as const, label: "文档改了时" },
]

/** 一条 CC 的编辑：只作资料，或文档改了时按要求处理 */
function KnowledgeCcEditor({ cc, stand, onSave, onRemove, onClose }: {
  cc: KnowledgeCc; stand: Stand; onSave: (cc: KnowledgeCc) => void; onRemove: () => void; onClose: () => void
}) {
  const [trigger, setTrigger] = useState(cc.trigger)
  const [ask, setAsk] = useState(cc.ask)
  return (
    <div role="dialog" aria-label={`CC 给${stand.name}`} className="absolute left-0 top-full z-10 mt-1 w-80 space-y-3 rounded-lg bg-surface p-3 text-sm shadow-lg ring-1 ring-border/50">
      <p className="flex items-center gap-1.5 font-medium">
        <StandAvatar name={stand.name} character={stand.character} className="size-6" />CC 给{stand.name}
      </p>
      <Chips label="什么时候" options={knowledgeTriggers} value={trigger} onChange={setTrigger} />
      {trigger === "reference"
        ? <p className="text-xs text-text-muted">它处理事情时会参考这份文档。</p>
        : <textarea aria-label="要求" value={ask} onChange={event => setAsk(event.target.value)} rows={3}
            className="w-full rounded-md bg-surface px-2.5 py-2 text-sm ring-1 ring-border/70 focus-visible:outline-2 focus-visible:outline-primary" />}
      <div className="flex items-center gap-1">
        <Button type="button" variant="ghost" size="sm" className="text-destructive" onClick={onRemove}>去掉</Button>
        <Link to="/stands/$standId/knowledge" params={{ standId: stand.id }} className="text-xs text-text-muted hover:text-primary">知识与技能 ›</Link>
        <span className="flex-1" />
        <Button type="button" variant="ghost" size="sm" onClick={onClose}>取消</Button>
        <Button type="button" size="sm" disabled={trigger === "changed" && !ask.trim()}
          onClick={() => onSave({ ...cc, trigger, ask: trigger === "changed" ? ask.trim() : "" })}>保存</Button>
      </div>
    </div>
  )
}

/** CC 给了哪些 Stand：可以加、可以去掉；点名字改什么时候交给它 */
function DocCc({ doc }: { doc: KnowledgeDoc }) {
  const stands = useStands().filter(stand => stand.global || isNamedStand(stand))
  const update = useUpdateKnowledgeDoc()
  const [adding, setAdding] = useState(false)
  const [editing, setEditing] = useState<string | null>(null)
  const ccs = doc.cc.flatMap(cc => {
    const stand = stands.find(({ id }) => id === cc.standId)
    return stand ? [{ cc, stand }] : []
  })
  const others = stands.filter(({ id }) => !doc.cc.some(({ standId }) => standId === id))
  const setCc = (cc: KnowledgeCc[]) => update({ docId: doc.id, cc })
  return (
    <div className="flex flex-wrap items-center gap-1.5 text-xs">
      <span className="text-text-muted">CC：</span>
      {ccs.map(({ cc, stand }) => (
        <span key={stand.id} className="relative inline-flex items-center gap-1 rounded-full bg-surface-muted py-0.5 pl-0.5 pr-1.5">
          <button type="button" aria-expanded={editing === stand.id} onClick={() => setEditing(editing === stand.id ? null : stand.id)}
            title={cc.trigger === "changed" ? cc.ask : "只作资料"} className="inline-flex cursor-pointer items-center gap-1 hover:text-primary">
            <StandAvatar name={stand.name} character={stand.character} className="size-5" />{stand.name}{stand.global && <GlobalBadge />}
            {cc.trigger === "changed" && <span className="text-text-muted">· 改了时</span>}
          </button>
          <button type="button" aria-label={`不再 CC 给${stand.name}`} onClick={() => setCc(doc.cc.filter(({ standId }) => standId !== stand.id))}
            className="rounded-full text-text-muted hover:text-text-primary"><X className="size-3" aria-hidden /></button>
          {editing === stand.id && (
            <KnowledgeCcEditor cc={cc} stand={stand} onClose={() => setEditing(null)}
              onRemove={() => { setCc(doc.cc.filter(({ standId }) => standId !== stand.id)); setEditing(null) }}
              onSave={next => { setCc(doc.cc.map(item => item.standId === stand.id ? next : item)); setEditing(null) }} />
          )}
        </span>
      ))}
      {!ccs.length && <span className="text-text-muted">还没有 CC 给 Stand</span>}
      {others.length > 0 && (
        <span className="relative">
          <button type="button" aria-label="CC 给一个 Stand" aria-expanded={adding} onClick={() => setAdding(!adding)}
            className="grid size-6 place-items-center rounded-full text-text-muted ring-1 ring-border hover:text-text-primary"><Plus className="size-3" aria-hidden /></button>
          {adding && (
            <div role="menu" className="absolute left-0 top-full z-10 mt-1 w-48 rounded-lg bg-surface p-1 shadow-lg ring-1 ring-border/50">
              {others.map(stand => (
                <button key={stand.id} type="button" role="menuitem"
                  // 加上就是只作资料；接着打开编辑，要改成「文档改了时」可以直接选
                  onClick={() => { setCc([...doc.cc, { standId: stand.id, trigger: "reference", ask: "" }]); setAdding(false); setEditing(stand.id) }}
                  className="flex w-full items-center gap-2 rounded-md px-2 py-1.5 text-left text-sm hover:bg-surface-muted">
                  <StandAvatar name={stand.name} character={stand.character} className="size-6" />{stand.name}
                </button>
              ))}
            </div>
          )}
        </span>
      )}
    </div>
  )
}

function KnowledgeDocumentView({ doc }: { doc: KnowledgeDoc }) {
  const article = useRef<HTMLElement>(null)
  const update = useUpdateKnowledgeDoc()
  const stands = useStands()
  const [editing, setEditing] = useState(false)
  const [draft, setDraft] = useState(doc.markdown)
  const [headings, setHeadings] = useState<{ title: string; level: number; element: HTMLHeadingElement }[]>([])
  const [active, setActive] = useState(0)
  const [outlineOpen, setOutlineOpen] = useState(false)

  useLayoutEffect(() => {
    // 只看正文里的小标题；不到两个时不显示大纲
    const elements = article.current?.querySelectorAll<HTMLHeadingElement>("[data-doc-body] :is(h1, h2, h3, h4, h5, h6)")
    if (!elements) return
    setHeadings(Array.from(elements, element => {
      element.tabIndex = -1
      return { title: element.textContent ?? "", level: Math.max(0, Number(element.tagName.slice(1)) - 2), element }
    }))
  }, [doc.markdown, editing])
  const showOutline = !editing && headings.length >= 2

  return (
    <div className={`${roadmapFrame} grid min-h-0 min-w-0 flex-1 grid-rows-[auto_minmax(0,1fr)] ${showOutline ? "lg:grid-cols-[minmax(0,1fr)_12rem]" : ""} lg:grid-rows-1 lg:gap-x-8`}>
      <article ref={article} aria-labelledby="knowledge-document" className="row-start-2 min-h-0 min-w-0 overflow-y-auto lg:col-start-1 lg:row-start-1">
        <div className="space-y-4 pb-36 pt-6 sm:pt-8">
          <header className="space-y-2">
            <div className="flex items-start justify-between gap-3">
              <h1 id="knowledge-document" className={roadmapTitle}>{doc.title}</h1>
              {editing ? (
                <div className="flex shrink-0 gap-1">
                  <Button type="button" variant="ghost" size="sm" onClick={() => { setDraft(doc.markdown); setEditing(false) }}>取消</Button>
                  <Button type="button" size="sm" onClick={() => {
                    update({ docId: doc.id, markdown: draft })
                    setEditing(false)
                    // 文档改了时有 CC 的 Stand 会接手这次修改
                    const notified = draft !== doc.markdown ? doc.cc.filter(({ trigger }) => trigger === "changed")
                      .map(({ standId }) => stands.find(({ id }) => id === standId)?.name).filter(Boolean) : []
                    toast.success(notified.length ? `已保存，交给${notified.join("、")} 处理这次修改` : "已保存")
                  }}>保存</Button>
                </div>
              ) : doc.source.by !== "repo" && (
                <Button type="button" variant="ghost" size="sm" onClick={() => { setDraft(doc.markdown); setEditing(true) }}>
                  <Pencil className="size-3.5" aria-hidden />编辑
                </Button>
              )}
            </div>
            <SourceLine doc={doc} />
            <DocCc doc={doc} />
            <p className="break-words text-xs text-text-subtle">{[...doc.folders, doc.file].join(" / ")}</p>
          </header>
          {editing ? (
            <FullscreenRuleEditor key={doc.id} label={doc.title} ariaLabel={`编辑${doc.title}`} value={draft} onChange={setDraft} rows={14} />
          ) : (
            <div data-doc-body className="prose prose-sm break-words text-text-secondary dark:prose-invert [&_table]:block [&_table]:overflow-x-auto">
              <Markdown remarkPlugins={[remarkGfm]} components={{ pre: mermaidPre }}>{doc.markdown}</Markdown>
            </div>
          )}
        </div>
      </article>
      {showOutline && (
        <aside className="row-start-1 min-w-0 pt-3 lg:col-start-2 lg:overflow-y-auto lg:pb-24 lg:pt-8">
          <h2 className="mb-3 hidden text-xs font-semibold lg:block">本页大纲</h2>
          <button type="button" aria-expanded={outlineOpen} aria-controls="knowledge-outline"
            onClick={() => setOutlineOpen((open) => !open)}
            className="inline-flex items-center gap-1.5 rounded py-1 text-sm text-text-muted hover:text-primary lg:hidden">
            <ChevronRight className={`size-3.5 ${outlineOpen ? "rotate-90" : ""}`} aria-hidden />本页大纲
          </button>
          <nav id="knowledge-outline" aria-label="本页大纲" className={outlineOpen ? "block" : "hidden lg:block"}>
            <ol className="space-y-0.5 pb-2">
              {headings.map(({ title, level, element }, index) => (
                <li key={index} style={{ paddingInlineStart: `${Math.min(level, 3) * 0.65}rem` }}>
                  <button type="button" aria-current={active === index ? "location" : undefined}
                    onClick={() => {
                      element.scrollIntoView({ block: "start" })
                      element.focus({ preventScroll: true })
                      setActive(index)
                      setOutlineOpen(false)
                    }}
                    className="block w-full cursor-pointer rounded-md px-1.5 py-1 text-left text-xs leading-5 text-text-muted hover:text-primary aria-[current=location]:font-medium aria-[current=location]:text-primary">
                    {title}
                  </button>
                </li>
              ))}
            </ol>
          </nav>
        </aside>
      )}
    </div>
  )
}
