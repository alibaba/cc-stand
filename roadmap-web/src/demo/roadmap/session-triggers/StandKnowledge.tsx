import { useState, type FormEvent } from "react"
import { Link, useSearch } from "@tanstack/react-router"
import { BookOpen, Pencil, Plus, Sparkles, UserRound } from "lucide-react"
import Markdown from "react-markdown"
import remarkGfm from "remark-gfm"
import { toast } from "sonner"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { FullscreenRuleEditor } from "@/components/fullscreen-rule-editor"
import {
  defaultStandInstructions, defaultStandSoul, globalStandId, standInstructionsFile, standSoulFile, userProfileFile, type Stand,
} from "./stands"
import { useKnowledgeDocs, useSaveKnowledge, useStands } from "./api"

// 参照 Hermes：身份（SOUL.md）、工作指南（AGENTS.md）你写；关于你（USER.md）所有 Stand 共用；记忆是 Stand 自己记的
const pinnedFiles = [
  { path: standSoulFile, label: "身份", icon: Sparkles },
  { path: standInstructionsFile, label: "工作指南", icon: BookOpen },
  { path: userProfileFile, label: "关于你", icon: UserRound, note: "所有 Stand 共用" },
] as const

function pinnedFile(file: string) {
  return pinnedFiles.find(({ path }) => path === file)
}

const folders = [
  { path: "memory/", label: "记忆" },
  { path: "skills/", label: "技能" },
] as const

function knowledgeTitle(file: string) {
  const pinned = pinnedFile(file)
  if (pinned) return pinned.label
  if (file.startsWith("skills/")) return file.slice("skills/".length).replace(/\/SKILL\.md$/, "")
  return file.slice("memory/".length).replace(/\.md$/, "")
}

export function StandKnowledge({ stand }: { stand: Stand }) {
  const saveKnowledgeFile = useSaveKnowledge()
  const saveKnowledge = (standId: string, path: string, content: string) => saveKnowledgeFile({ standId, path, content })
  // 从别处跳来时可指定打开哪一份，例如 CC 编辑器的「工作指南 ›」
  const requested = useSearch({ strict: false, select: (search) => (search as { file?: string }).file })
  const [path, setPath] = useState(requested && (pinnedFile(requested) || stand.knowledge?.[requested] !== undefined) ? requested : standSoulFile)
  const [draft, setDraft] = useState("")
  const [editing, setEditing] = useState(false)
  const [addingSkill, setAddingSkill] = useState(false)
  const globalStand = useStands().find(({ id }) => id === globalStandId)
  const references = useKnowledgeDocs().filter(doc => doc.cc.some(({ standId }) => standId === stand.id))
  const files = Object.keys(stand.knowledge ?? {}).sort()
  const title = knowledgeTitle(path)
  const pinned = pinnedFile(path)
  // 关于你存在全局 Stand 下：在哪个 Stand 里打开、改的都是同一份
  const owner = path === userProfileFile ? globalStandId : stand.id
  const content = path === userProfileFile ? globalStand?.knowledge?.[userProfileFile] ?? ""
    : stand.knowledge?.[path] ?? (path === standSoulFile ? defaultStandSoul(stand) : path === standInstructionsFile ? defaultStandInstructions() : "")
  const viewingMemory = path.startsWith("memory/")

  const createSkill = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    const name = String(new FormData(event.currentTarget).get("name")).trim()
    if (!name || name === "." || name === ".." || /[/\\]/.test(name)) {
      toast.error("名称不能包含路径")
      return
    }
    const nextPath = `skills/${name}/SKILL.md`
    const existing = stand.knowledge?.[nextPath]
    const nextContent = existing ?? `# ${name}\n\n## 何时使用\n\n## 步骤\n`
    if (existing === undefined) saveKnowledge(stand.id, nextPath, nextContent)
    setPath(nextPath)
    setDraft(nextContent)
    setEditing(true)
    setAddingSkill(false)
  }

  const edit = () => {
    setDraft(content)
    setEditing(true)
  }

  const fileButton = (file: string) => {
    const entry = pinnedFile(file)
    return (
      <button type="button" aria-pressed={path === file} onClick={() => {
        if (path === file) return
        setPath(file)
        setEditing(false)
        setAddingSkill(false)
      }}
        className="flex min-h-8 w-full min-w-0 items-center gap-1.5 rounded-md px-2 py-1 text-left text-sm text-text-secondary hover:bg-surface-muted aria-pressed:bg-primary-soft aria-pressed:font-medium aria-pressed:text-primary">
        {entry && <entry.icon className="size-4 shrink-0" aria-hidden />}
        <span className="truncate">{knowledgeTitle(file)}</span>
        {entry && <span className="ml-auto shrink-0 text-xs font-normal text-text-muted">{entry.path}</span>}
      </button>
    )
  }

  return (
    <div className="grid items-start gap-x-8 gap-y-6 lg:grid-cols-[13rem_minmax(0,1fr)]">
      <nav aria-label="Stand 知识目录" className="space-y-5">
        <ul className="space-y-0.5">
          {pinnedFiles.map(({ path: file }) => <li key={file}>{fileButton(file)}</li>)}
        </ul>
        {folders.map((folder) => {
          const entries = files.filter((file) => file.startsWith(folder.path))
          return (
            <section key={folder.path} aria-label={folder.label} className="space-y-1.5">
              <div className="flex items-center justify-between gap-2">
                <h3 className="pl-2 text-sm font-medium">{folder.label}</h3>
                {folder.path === "skills/" && (
                  <Button type="button" variant="ghost" size="sm" aria-expanded={addingSkill}
                    onClick={() => setAddingSkill((current) => !current)}>
                    <Plus className="size-3.5" aria-hidden />新建技能
                  </Button>
                )}
              </div>
              {entries.length === 0 && !(folder.path === "skills/" && addingSkill) && <p className="px-2 text-xs text-text-muted">还没有</p>}
              {folder.path === "skills/" && addingSkill && (
                <form className="flex items-center gap-2" onSubmit={createSkill}>
                  <Input name="name" required autoFocus aria-label="技能名称" placeholder="技能名称" />
                  <Button type="submit" size="sm">创建</Button>
                </form>
              )}
              {entries.length > 0 && (
                <ul className="space-y-0.5">
                  {entries.map((file) => <li key={file}>{fileButton(file)}</li>)}
                </ul>
              )}
            </section>
          )
        })}
        {/* 资料：CC 给它的知识库文档，点了到知识库；在文档页加减 */}
        <section aria-label="资料" className="space-y-1.5">
          <h3 className="pl-2 text-sm font-medium">资料</h3>
          {references.length ? (
            <ul className="space-y-0.5">
              {references.map(doc => (
                <li key={doc.id}>
                  <Link to="/knowledge/$documentId" params={{ documentId: doc.id }}
                    className="flex min-h-8 w-full min-w-0 items-center gap-1.5 rounded-md px-2 py-1 text-left text-sm text-text-secondary hover:bg-surface-muted">
                    <span className="truncate">{doc.title}</span>
                    {/* 文档改了时要它处理的，标出来 */}
                    <span className="ml-auto shrink-0 text-xs text-text-muted">
                      {doc.cc.some(cc => cc.standId === stand.id && cc.trigger === "changed") ? "改了时处理 ›" : "知识库 ›"}
                    </span>
                  </Link>
                </li>
              ))}
            </ul>
          ) : <p className="px-2 text-xs text-text-muted">还没有，在知识库的文档页添加</p>}
        </section>
      </nav>

      <section aria-label={title} className="min-w-0 space-y-4">
        <header className="flex min-h-8 items-center justify-between gap-2">
          <h3 className="min-w-0 break-words text-base font-semibold">
            {title}
            {pinned && "note" in pinned && <span className="ml-2 text-xs font-normal text-text-muted">{pinned.note}</span>}
          </h3>
          {editing ? (
            <div className="flex shrink-0 gap-1">
              <Button type="button" variant="ghost" size="sm" onClick={() => setEditing(false)}>取消</Button>
              <Button type="button" size="sm" onClick={() => {
                saveKnowledge(owner, path, draft)
                setEditing(false)
                toast.success("已保存")
              }}>保存</Button>
            </div>
          ) : viewingMemory ? (
            <details className="relative shrink-0 text-sm">
              <summary className="cursor-pointer list-none rounded-md px-2 py-1 text-text-muted hover:bg-surface-muted [&::-webkit-details-marker]:hidden">更多</summary>
              <div className="absolute right-0 z-10 mt-1 rounded-md bg-surface p-1 shadow-md">
                <Button type="button" variant="ghost" size="sm" onClick={edit}>更正内容</Button>
              </div>
            </details>
          ) : (
            <Button type="button" variant="ghost" size="sm" onClick={edit}>
              <Pencil className="size-3.5" aria-hidden />编辑
            </Button>
          )}
        </header>
        {editing ? (
          <FullscreenRuleEditor key={path} label={title} ariaLabel={`编辑${title}`} value={draft} onChange={setDraft} rows={10} />
        ) : content.trim() ? (
          <div className="prose prose-sm break-words text-text-secondary dark:prose-invert">
            <Markdown remarkPlugins={[remarkGfm]} components={{
              // 只有标题、下面没写的段落：显示「还没写」，点了进编辑
              a: ({ href, children }) => href === "#edit"
                ? <button type="button" onClick={edit} className="text-text-muted no-underline hover:text-primary">{children}</button>
                : <a href={href}>{children}</a>,
            }}>{viewingMemory ? content : markEmptySections(content)}</Markdown>
          </div>
        ) : <p className="text-sm text-text-muted">还没写</p>}
      </section>
    </div>
  )
}

/** 标题下面紧接着下一个同级或更高标题（或到结尾）时，补一行「还没写」 */
function markEmptySections(markdown: string) {
  const lines = markdown.split("\n")
  const out: string[] = []
  lines.forEach((line, index) => {
    out.push(line)
    if (!/^#{2,} /.test(line)) return
    const rest = lines.slice(index + 1)
    const next = rest.findIndex(item => item.trim() !== "")
    if (next === -1 || /^#{1,} /.test(rest[next])) out.push("", "[还没写](#edit)")
  })
  return out.join("\n")
}
