import { useState, type FormEvent } from "react"
import { Link, useSearch } from "@tanstack/react-router"
import { BookOpen, Brain, Folder, Pencil, Plus, UserRound } from "lucide-react"
import Markdown from "react-markdown"
import remarkGfm from "remark-gfm"
import { toast } from "sonner"
import { ApiError } from "@/api/client"
import { useSaveTreeFile, useTreeDir, useTreeFile } from "@/api/stands"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { FullscreenRuleEditor } from "@/components/fullscreen-rule-editor"
import { errorToast } from "@/lib/error-toast"
import { defaultStandInstructions, standFilePath, standInstructionsFile, standMemoryFile, userProfileFile, type Stand } from "./stands"
import { useAllCcRules } from "./api"

// Stand 的知识就是它目录里的文件：工作指南（AGENTS.md）你写；长期记忆（MEMORY.md）和 memory/ 是它自己记的；
// 关于你（USER.md）所有 Stand 共用，在根目录
const pinnedFiles = [
  { path: standInstructionsFile, label: "工作指南", icon: BookOpen },
  { path: standMemoryFile, label: "长期记忆", icon: Brain },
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
  if (file.startsWith("skills/")) return file.slice("skills/".length).replace(/\/SKILL\.md$/, "").replace(/\.md$/, "")
  return file.slice("memory/".length).replace(/\.md$/, "")
}

export function StandKnowledge({ stand }: { stand: Stand }) {
  const saveFile = useSaveTreeFile()
  // 从别处跳来时可指定打开哪一份，例如 CC 编辑器的「工作指南 ›」
  const requested = useSearch({ strict: false, select: (search) => (search as { file?: string }).file })
  const [path, setPath] = useState(requested && (pinnedFile(requested) || folders.some(folder => requested.startsWith(folder.path))) ? requested : standInstructionsFile)
  const [draft, setDraft] = useState("")
  const [editing, setEditing] = useState(false)
  const [addingSkill, setAddingSkill] = useState(false)
  // 目录还没建时后端返回 404，当作空目录
  const memory = useTreeDir(standFilePath(stand, "memory")).entries
  const skills = useTreeDir(standFilePath(stand, "skills")).entries
  const prefix = stand.path ? `${stand.path}/` : ""
  // 记忆是 memory/ 下的文件；技能是 skills/ 下的文件夹，里面一份 SKILL.md
  const files = [
    ...memory.filter(({ kind }) => kind === "file").map(entry => entry.path.slice(prefix.length)),
    ...skills.map(entry => entry.kind === "file" ? entry.path.slice(prefix.length) : `${entry.path.slice(prefix.length)}/SKILL.md`),
  ]
  // 每类 CC 在 Stand 底下各用一个工作子目录，这类事的记录和产出都在里面
  const workFolders = [...new Set(Object.values(useAllCcRules()).flat()
    .filter(rule => rule.standIds.includes(stand.id) && rule.folder).map(rule => rule.folder!))].sort()
  const title = knowledgeTitle(path)
  const pinned = pinnedFile(path)
  // 关于你在根目录：在哪个 Stand 里打开、改的都是同一份
  const treePath = path === userProfileFile ? userProfileFile : standFilePath(stand, path)
  const file = useTreeFile(treePath)
  const content = file.data?.content ?? ""
  // 文件还不存在（404）可以直接写；读完之前、读失败时不让编辑，免得把存着的内容盖成初稿
  const readFailed = !!file.error && !(file.error instanceof ApiError && file.error.status === 404)
  const canEdit = !file.isLoading && !readFailed
  const viewingMemory = path.startsWith("memory/")

  const save = (target: string, text: string, ifMatch?: string) => saveFile.mutate({ path: target, content: text, ifMatch }, {
    onSuccess: () => {
      setEditing(false)
      toast.success("已保存")
    },
    onError: (error) => {
      if (error instanceof ApiError && error.status === 409) {
        errorToast("文件已被别处修改，已重新读取；你的改动还在编辑框里，请合并后再保存")
        void file.refetch()
        return
      }
      errorToast(error instanceof Error ? error.message : "保存失败")
    },
  })

  const createSkill = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    const name = String(new FormData(event.currentTarget).get("name")).trim()
    if (!name || name.startsWith(".") || /[/\\]/.test(name)) {
      toast.error("名称不能包含路径")
      return
    }
    const nextPath = `skills/${name}/SKILL.md`
    // 已有同名技能就直接打开；没有的先填好初稿，保存时才建出文件
    setPath(nextPath)
    setDraft(`# ${name}\n\n## 何时使用\n\n## 步骤\n`)
    setEditing(!files.includes(nextPath))
    setAddingSkill(false)
  }

  const edit = () => {
    setDraft(content || (path === standInstructionsFile ? defaultStandInstructions(stand) : ""))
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
        {/* 工作目录：CC 交给它的事各自的目录，点了到知识库 */}
        {workFolders.length > 0 && (
          <section aria-label="工作目录" className="space-y-1.5">
            <h3 className="pl-2 text-sm font-medium">工作目录</h3>
            <ul className="space-y-0.5">
              {workFolders.map(folder => (
                <li key={folder}>
                  <Link to="/knowledge" search={{ path: standFilePath(stand, folder) }}
                    className="flex min-h-8 w-full min-w-0 items-center gap-1.5 rounded-md px-2 py-1 text-left text-sm text-text-secondary hover:bg-surface-muted">
                    <Folder className="size-4 shrink-0 text-text-muted" aria-hidden />
                    <span className="truncate">{folder}</span>
                    <span className="ml-auto shrink-0 text-xs text-text-muted">知识库 ›</span>
                  </Link>
                </li>
              ))}
            </ul>
          </section>
        )}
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
              <Button type="button" size="sm" disabled={saveFile.isPending} onClick={() => save(treePath, draft, file.data?.etag)}>保存</Button>
            </div>
          ) : viewingMemory ? (
            <details className="relative shrink-0 text-sm">
              <summary className="cursor-pointer list-none rounded-md px-2 py-1 text-text-muted hover:bg-surface-muted [&::-webkit-details-marker]:hidden">更多</summary>
              <div className="absolute right-0 z-10 mt-1 rounded-md bg-surface p-1 shadow-md">
                <Button type="button" variant="ghost" size="sm" disabled={!canEdit} onClick={edit}>更正内容</Button>
              </div>
            </details>
          ) : (
            <Button type="button" variant="ghost" size="sm" disabled={!canEdit} onClick={edit}>
              <Pencil className="size-3.5" aria-hidden />编辑
            </Button>
          )}
        </header>
        {editing ? (
          <FullscreenRuleEditor key={path} label={title} ariaLabel={`编辑${title}`} value={draft} onChange={setDraft} rows={10} />
        ) : file.isLoading ? (
          <p className="text-sm text-text-muted">读取中…</p>
        ) : readFailed ? (
          <p role="alert" className="text-sm text-destructive">读取失败：{file.error instanceof Error ? file.error.message : String(file.error)}</p>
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
    const level = /^(#{2,}) /.exec(line)?.[1].length
    if (!level) return
    const rest = lines.slice(index + 1)
    const next = rest.findIndex(item => item.trim() !== "")
    const nextLevel = next === -1 ? 0 : /^(#+) /.exec(rest[next])?.[1].length
    if (next === -1 || (nextLevel && nextLevel <= level)) out.push("", "[还没写](#edit)")
  })
  return out.join("\n")
}
