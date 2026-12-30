import { useState, type FormEvent } from "react"
import { Link } from "@tanstack/react-router"
import { FileText, Folder, MessagesSquare, Plus, X } from "lucide-react"
import { ApiError } from "@/api/client"
import { useKnowledgeDocCC, useSetStandKnowledge, useStandKnowledge } from "@/api/stands"
import { Button } from "@/components/ui/button"
import { errorToast } from "@/lib/error-toast"
import { FolderField } from "./KnowledgeDialogs"
import { KnowledgeDocCCDialog } from "./KnowledgeDocCCDialog"
import { baseName } from "./paths"
import type { Stand } from "./stands"

const row = "flex min-h-8 min-w-0 items-center gap-1.5 rounded-md px-2 py-1 text-sm text-text-secondary hover:bg-surface-muted"

/** Stand 能查的资料：自己目录底下的，加上你指定的文档和文件夹 */
export function StandDocuments({ stand }: { stand: Stand }) {
  const knowledge = useStandKnowledge(stand.id)
  const docCC = useKnowledgeDocCC({ stand_id: stand.id })
  const save = useSetStandKnowledge(stand.id)
  const [adding, setAdding] = useState(false)
  const [path, setPath] = useState("")
  const [docCCPath, setDocCCPath] = useState<string | null>(null)
  const refs = knowledge.data?.refs ?? []
  const shared = knowledge.data?.shared ?? []
  const docs = knowledge.data?.docs ?? []
  const watchingDocs = new Set((docCC.data?.cc ?? []).filter((rule) => rule.state === "active").map((rule) => rule.source.ref))
  const assigned = (doc: string) => [...refs, ...shared].some((ref) => doc === ref.path || doc.startsWith(`${ref.path}/`))
  const own = docs.filter((doc) => !assigned(doc))

  const set = (paths: string[], done?: () => void) => save.mutate(paths, {
    onSuccess: done,
    onError: (error) => errorToast(error instanceof ApiError && error.status === 404 ? "没有这份文档或文件夹"
      : error instanceof ApiError && error.status === 400 ? "只能指定普通的文档或文件夹，不能是记忆、技能、工作指南"
        : `没有保存：${error.message}`),
  })
  const add = (event: FormEvent) => {
    event.preventDefault()
    const next = path.trim().replace(/^\/+|\/+$/g, "")
    if (!next) return
    const existing = refs.map((ref) => ref.path)
    if (existing.includes(next)) {
      setPath("")
      setAdding(false)
      return
    }
    set(Array.from(new Set([...existing, next])), () => { setPath(""); setAdding(false) })
  }

  return (
    <section aria-label="资料" className="space-y-1.5">
      <div className="flex items-center justify-between gap-2">
        <h3 className="pl-2 text-sm font-medium">资料</h3>
        <Button type="button" variant="ghost" size="sm" aria-expanded={adding} disabled={!knowledge.data} onClick={() => setAdding((value) => !value)}>
          <Plus className="size-3.5" aria-hidden />指定
        </Button>
      </div>
      {knowledge.error && <p role="alert" className="px-2 text-xs text-destructive">读取失败：{knowledge.error.message}</p>}
      {adding && (
        <form onSubmit={add} className="space-y-2 rounded-md bg-surface-muted/50 p-2">
          <FolderField autoFocus documents label="文档或文件夹" value={path} onChange={setPath} />
          <p className="text-xs text-text-muted">指定文件夹时，里面以后新增的文档也能查到。</p>
          {knowledge.data?.auto_send && <p role="note" className="rounded bg-warning-soft px-2 py-1 text-xs">它有不经你批准就发送的对话，资料内容可能直接进到回复里。</p>}
          <div className="flex justify-end gap-1">
            <Button type="button" variant="ghost" size="sm" onClick={() => setAdding(false)}>取消</Button>
            <Button type="submit" size="sm" disabled={!path.trim() || save.isPending}>确定</Button>
          </div>
        </form>
      )}
      {knowledge.data && !refs.length && !shared.length && !own.length && !adding && <p className="px-2 text-xs text-text-muted">还没有能查的资料</p>}
      <ul className="space-y-0.5">
        {refs.map((ref) => (
          <li key={ref.path} className={`group ${row}`}>
            {ref.folder ? <Folder className="size-4 shrink-0 text-text-muted" aria-hidden /> : <FileText className="size-4 shrink-0 text-text-muted" aria-hidden />}
            <Link to="/knowledge" search={{ path: ref.path }} title={ref.path} className="min-w-0 flex-1 truncate hover:text-primary">{baseName(ref.path).replace(/\.md$/i, "")}</Link>
            {watchingDocs.has(ref.path) && (
              <button
                type="button"
                onClick={() => setDocCCPath(ref.path)}
                title="管理文档变化触发"
                aria-label={`管理${baseName(ref.path)}的文档变化触发`}
                className="shrink-0 cursor-pointer rounded px-1 py-0.5 text-xs text-primary hover:bg-primary-soft hover:underline"
              >
                变化时触发
              </button>
            )}
            {ref.missing && <span className="shrink-0 text-xs text-destructive">找不到了</span>}
            <button type="button" aria-label={`不再指定${baseName(ref.path)}`} title="不再指定" disabled={save.isPending}
              onClick={() => set(refs.filter((item) => item.path !== ref.path).map((item) => item.path))}
              className="shrink-0 cursor-pointer rounded p-0.5 text-text-muted hover:text-text-primary">
              <X className="size-3.5" aria-hidden />
            </button>
          </li>
        ))}
        {shared.map((ref) => (
          <li key={`shared:${ref.path}`} className={row}>
            <MessagesSquare className="size-4 shrink-0 text-text-muted" aria-hidden />
            <Link to="/knowledge" search={{ path: ref.path }} title={ref.path} className="min-w-0 flex-1 truncate hover:text-primary">{baseName(ref.path).replace(/\.md$/i, "")}</Link>
            {watchingDocs.has(ref.path) && (
              <button
                type="button"
                onClick={() => setDocCCPath(ref.path)}
                title="管理文档变化触发"
                aria-label={`管理${baseName(ref.path)}的文档变化触发`}
                className="shrink-0 cursor-pointer rounded px-1 py-0.5 text-xs text-primary hover:bg-primary-soft hover:underline"
              >
                变化时触发
              </button>
            )}
            <span className="shrink-0 text-xs text-text-muted">{ref.missing ? "找不到了" : "所有对话可用"}</span>
          </li>
        ))}
        {own.slice(0, 20).map((doc) => (
          <li key={doc} className={row}>
            <FileText className="size-4 shrink-0 text-text-muted" aria-hidden />
            <Link to="/knowledge" search={{ path: doc }} title={doc} className="min-w-0 flex-1 truncate hover:text-primary">{baseName(doc).replace(/\.md$/i, "")}</Link>
            {watchingDocs.has(doc) && (
              <button
                type="button"
                onClick={() => setDocCCPath(doc)}
                title="管理文档变化触发"
                aria-label={`管理${baseName(doc)}的文档变化触发`}
                className="shrink-0 cursor-pointer rounded px-1 py-0.5 text-xs text-primary hover:bg-primary-soft hover:underline"
              >
                变化时触发
              </button>
            )}
          </li>
        ))}
      </ul>
      {own.length > 20 && <p className="px-2 text-xs text-text-muted">自己目录里还有 {own.length - 20} 份</p>}
      {docCCPath && <KnowledgeDocCCDialog path={docCCPath} onClose={() => setDocCCPath(null)} />}
    </section>
  )
}
