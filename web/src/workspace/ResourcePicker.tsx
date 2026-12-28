import { useEffect, useId, useRef, useState } from "react"
import { ArrowLeft, ArrowUpRight, ChevronRight, FileText, Folder, LibraryBig, MessageSquare, Search, Users } from "lucide-react"
import { useSubscriptions } from "@/api/queries"
import { useStands as useStandList, useTreeDir, useTreeRecent } from "@/api/stands"
import { StandAvatar } from "@/components/stand-avatar"
import { Dialog, DialogContent, DialogDescription, DialogTitle } from "@/components/ui/dialog"
import { isIMEComposing } from "@/lib/ime"
import { matchesSubscriptionQuery } from "@/lib/labels"
import { cn } from "@/lib/utils"
import { useStands } from "@/stand/api"
import { folderLabel } from "@/stand/knowledge"
import { baseName, entryLabel, isMarkdownPath, parentPath } from "@/stand/paths"
import type { Resource } from "./model"

export function knowledgeResource(path: string): Resource {
  return {
    kind: "knowledge", id: path || "/",
    title: path ? entryLabel(path, folderLabel(baseName(path))) : "知识库",
  }
}

const filters = [
  { id: "all", label: "全部" }, { id: "stand", label: "Stand" },
  { id: "conversation", label: "对话" }, { id: "knowledge", label: "知识库" },
] as const

type Choice = { resource: Resource; icon: React.ReactNode; detail: string; browse?: string }

export function ResourcePicker({ onPick, onClose, initialKind }: {
  onPick: (resource: Resource) => void
  onClose: () => void
  initialKind?: Resource["kind"]
}) {
  const [kind, setKind] = useState<Resource["kind"] | "all">(initialKind ?? "all")
  const [path, setPath] = useState("")
  const [query, setQuery] = useState("")
  const [index, setIndex] = useState(0)
  const input = useRef<HTMLInputElement>(null)
  const selected = useRef<HTMLButtonElement>(null)
  const list = useId()
  const standList = useStandList()
  const stands = useStands()
  const conversations = useSubscriptions()
  const dir = useTreeDir(path, kind === "knowledge" || kind === "all")
  const recent = useTreeRecent(100)
  const rows: Choice[] = []
  const q = query.trim().toLowerCase()
  const openFolder = (next: string) => {
    setKind("knowledge")
    setPath(next)
    setQuery("")
    setIndex(0)
    input.current?.focus()
  }
  const matches = (value: string) => value.toLowerCase().includes(q)
  if (kind === "all" || kind === "knowledge") {
    const folders = new Set([path])
    for (const entry of dir.entries) if (entry.kind !== "file") folders.add(entry.path)
    const files = new Set([path, ...dir.entries.map(entry => entry.path)])
    if (!path) for (const file of recent.files) files.add(file.path)
    for (const item of files) {
      if (kind === "all" && !q && item) continue
      const resource = knowledgeResource(item)
      if (!matches(resource.title + " " + item)) continue
      const Icon = item === "" ? LibraryBig : isMarkdownPath(item) ? FileText : Folder
      rows.push({ resource, icon: <Icon size={17} />, detail: item === path ? "打开此目录" : parentPath(item) || "知识库",
        browse: folders.has(item) && (kind === "all" || item !== path) ? item : undefined })
    }
  }
  if (kind === "all" || kind === "stand") {
    const owners = new Map(conversations.data?.map(sub => [sub.id, sub.name]))
    for (const stand of stands) {
      const owner = stand.conversationId && owners.get(stand.conversationId)
      if (!matches([stand.name, owner, stand.path, stand.description].join(" "))) continue
      const title = stand.placeholder && owner ? owner + " 的 Stand" : stand.name
      rows.push({ resource: { kind: "stand", id: stand.id, title },
        icon: <StandAvatar name={stand.name} character={stand.character} placeholder={stand.placeholder} className="size-7" />,
        detail: stand.path || "全局 Stand" })
    }
  }
  if (kind === "all" || kind === "conversation") {
    for (const sub of conversations.data ?? []) {
      const title = sub.owner_name ? "我自己" : sub.name || sub.source.target
      if (!matches(title) && !matchesSubscriptionQuery(sub, q)) continue
      const group = sub.source.type === "group"
      const Icon = group ? Users : MessageSquare
      rows.push({ resource: { kind: "conversation", id: sub.id, title }, icon: <Icon size={17} />,
        detail: [group ? "群聊" : "单聊", sub.source.profile, sub.enabled === false && "已暂停"].filter(Boolean).join(" · ") })
    }
  }
  const pending = (kind === "all" || kind === "knowledge") && dir.isLoading ||
    (kind === "all" || kind === "stand") && standList.isLoading ||
    (kind === "all" || kind === "conversation") && conversations.isLoading
  const error = kind === "stand" ? standList.error : kind === "conversation" ? conversations.error :
    kind === "knowledge" ? dir.error : standList.error || conversations.error || dir.error
  const current = Math.max(0, Math.min(index, rows.length - 1))
  useEffect(() => { selected.current?.scrollIntoView?.({ block: "nearest" }) }, [current, query, kind, path])
  return <Dialog open onOpenChange={open => { if (!open) onClose() }}>
    <DialogContent className="w-[calc(100%-1.5rem)] max-w-xl gap-0 overflow-hidden rounded-xl p-0"
      onOpenAutoFocus={event => { event.preventDefault(); input.current?.focus() }}>
      <DialogTitle className="sr-only">选择窗格内容</DialogTitle>
      <DialogDescription className="sr-only">搜索 Stand、对话或知识库文件。用方向键选择，回车打开。</DialogDescription>
      <div className="flex items-center gap-3 border-b border-border px-4 py-3.5 pr-12">
        <Search className="size-4 shrink-0 text-text-muted" aria-hidden />
        <input ref={input} role="combobox" aria-expanded aria-controls={list} aria-autocomplete="list"
          aria-activedescendant={rows.length ? list + current : undefined}
          className="min-w-0 flex-1 bg-transparent text-sm text-text-primary outline-none placeholder:text-text-muted"
          value={query} onChange={event => { setQuery(event.target.value); setIndex(0) }}
          aria-label="搜索窗格内容" placeholder={kind === "knowledge" ? "搜索当前目录与最近文档" : "搜索 Stand、对话或知识库…"}
          onKeyDown={event => {
            if (isIMEComposing(event) || !rows.length) return
            if (event.key === "ArrowDown" || event.key === "ArrowUp") {
              event.preventDefault()
              setIndex((current + (event.key === "ArrowDown" ? 1 : -1) + rows.length) % rows.length)
            }
            if (event.key === "Enter") {
              event.preventDefault()
              onPick(rows[current].resource)
            }
          }} />
      </div>
      <div className="flex gap-1 px-3 pb-1 pt-3">
        {filters.map(filter => <button type="button" key={filter.id} aria-pressed={kind === filter.id}
          className="rounded-md px-2.5 py-1 text-xs font-medium text-text-muted hover:bg-surface-muted aria-pressed:bg-primary-soft aria-pressed:text-primary"
          onClick={() => { setKind(filter.id); setPath(""); setIndex(0); input.current?.focus() }}>
          {filter.label}
        </button>)}
      </div>
      {path && <button type="button" onClick={() => openFolder(parentPath(path))}
        className="mx-3 mt-1 flex items-center gap-2 rounded-md px-2 py-1 text-xs text-text-muted hover:bg-surface-muted">
        <ArrowLeft size={14} /><span className="truncate">{path}</span></button>}
      <div role="listbox" id={list} aria-label="选择内容" className="max-h-[min(53dvh,25rem)] min-h-24 overflow-y-auto p-2">
        {rows.map(({ resource, icon, detail, browse }, i) => (
          <div key={resource.kind + ":" + resource.id} className={cn("group flex items-center rounded-lg", i === current ? "bg-primary-soft" : "hover:bg-surface-muted")}>
            <button type="button" id={list + i} ref={i === current ? selected : undefined}
              role="option" aria-selected={i === current} onClick={() => onPick(resource)}
              className="flex min-w-0 flex-1 items-center gap-3 p-2 text-left">
              <span className="grid size-8 shrink-0 place-items-center rounded-lg border border-border/60 bg-surface text-text-secondary">{icon}</span>
              <span className="min-w-0 flex-1">
                <span className="block truncate text-sm font-medium text-text-primary">{resource.title}</span>
                <span className="block truncate text-xs text-text-muted">{detail}</span>
              </span>
              <span className="text-xs text-text-muted">{filters.find(filter => filter.id === resource.kind)?.label}</span>
            </button>
            {browse !== undefined
              ? <button type="button" className="mr-2 grid size-8 place-items-center rounded-md text-text-secondary hover:bg-surface"
                  title="浏览目录" aria-label={"浏览 " + resource.title} onClick={() => openFolder(browse)}><ChevronRight size={16} /></button>
              : <ArrowUpRight className="mx-4 size-4 text-text-muted opacity-0 group-hover:opacity-100" aria-hidden />}
          </div>
        ))}
        {error && <p role="alert" className="px-3 py-2 text-sm text-destructive">{error.message}</p>}
        {!rows.length && !error && <p className="py-8 text-center text-sm text-text-muted">{pending ? "正在加载…" : "没有匹配的内容"}</p>}
      </div>
    </DialogContent>
  </Dialog>
}
