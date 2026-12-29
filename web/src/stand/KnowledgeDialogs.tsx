import * as React from "react"
import { useQueryClient } from "@tanstack/react-query"
import { Import } from "lucide-react"
import { standKeys, useCreateTreeNode, useImportKnowledge, useMoveTreeNode, type TreeEntry } from "@/api/stands"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { errorToast } from "@/lib/error-toast"
import { cn } from "@/lib/utils"
import { NewStandDialog } from "./NewStandDialog"
import { baseName, changedToast, isMarkdownPath, joinPath, parentPath, treeErrorToast, withMarkdownExt } from "./paths"

export type KnowledgeAction =
  | { type: "folder" | "file"; parent: string }
  | { type: "stand"; parent: string }
  | { type: "import"; parent: string }
  | { type: "move"; entry: Pick<TreeEntry, "kind" | "name" | "path"> }

const placeLabel = (path: string) => (path ? path : "根目录")
const cleanFolder = (value: string) => value.trim().replace(/^\/+|\/+$/g, "")

/**
 * 知识库的弹窗操作：新建文件/目录/Stand、移动目录、批量导入文档（重命名和拖拽移动仍在目录上直接做）。
 * 新建文件不调接口：只定下路径并打开，第一次保存时才建出文件。
 */
export function KnowledgeActionDialog({
  action,
  onClose,
  onCreated,
  onRelocated,
}: {
  action: KnowledgeAction | null
  onClose: () => void
  /** 新建或导入后打开的路径 */
  onCreated: (path: string) => void
  /** 移动成功：旧路径 → 新路径 */
  onRelocated?: (from: string, to: string) => void
}) {
  if (action?.type === "stand") {
    return (
      <NewStandDialog
        open
        onOpenChange={(open) => !open && onClose()}
        parent={action.parent}
        onCreated={(_id, path) => onCreated(path)}
      />
    )
  }
  return (
    <Dialog open={!!action} onOpenChange={(open) => !open && onClose()}>
      <DialogContent>
        {(action?.type === "folder" || action?.type === "file") && (
          <ActionForm key={JSON.stringify(action)} action={action} onClose={onClose} onCreated={onCreated} />
        )}
        {action?.type === "move" && (
          <MoveForm key={action.entry.path} entry={action.entry} onClose={onClose} onRelocated={onRelocated} />
        )}
        {action?.type === "import" && (
          <ImportForm key={action.parent} parent={action.parent} onClose={onClose} onImported={onCreated} />
        )}
      </DialogContent>
    </Dialog>
  )
}

function ActionForm({
  action,
  onClose,
  onCreated,
}: {
  action: { type: "folder" | "file"; parent: string }
  onClose: () => void
  onCreated: (path: string) => void
}) {
  const create = useCreateTreeNode()
  const [name, setName] = React.useState("")
  const pending = create.isPending
  const value = name.trim()

  const submit = (event: React.FormEvent) => {
    event.preventDefault()
    if (pending) return
    switch (action.type) {
      case "file":
        if (!value) return
        onCreated(joinPath(action.parent, withMarkdownExt(value)))
        onClose()
        return
      case "folder":
        if (!value) return
        create.mutate(
          { parent: action.parent, name: value, kind: "folder" },
          {
            onSuccess: (res) => {
              changedToast("已新建目录", res)
              onCreated(res.path)
              onClose()
            },
            onError: (err) => treeErrorToast("新建目录", err),
          },
        )
        return
    }
  }

  const title = action.type === "folder" ? "新建目录" : "新建文件"
  const description = `建在：${placeLabel(action.parent)}`

  return (
    <form onSubmit={submit} className="space-y-4">
      <DialogHeader>
        <DialogTitle>{title}</DialogTitle>
        <DialogDescription className="text-xs text-text-muted">{description}</DialogDescription>
      </DialogHeader>
      <label className="block space-y-1.5 text-sm text-text-secondary">
        <span>{action.type === "file" ? "文件名" : "名称"}</span>
        <div className="flex items-center gap-1.5">
          <Input autoFocus aria-label={action.type === "file" ? "文件名" : "名称"} value={name} onChange={(e) => setName(e.target.value)} />
          {action.type === "file" && !isMarkdownPath(name) && <span className="text-xs text-text-muted">.md</span>}
        </div>
      </label>
      {action.type === "file" && <p className="text-xs text-text-muted">打开后编辑，第一次保存时建出文件。</p>}
      <div className="flex justify-end gap-2">
        <Button type="button" variant="ghost" size="sm" onClick={onClose} disabled={pending}>取消</Button>
        <Button type="submit" size="sm" disabled={pending || !value}>
          {action.type === "file" ? "打开" : "确定"}
        </Button>
      </div>
    </form>
  )
}

/** 选一个目录：输入路径，留空为根目录；候选取左侧已经展开过的目录。except 及其下的不列 */
function FolderField({ label, value, onChange, except, autoFocus, hint }: {
  label: string; value: string; onChange: (value: string) => void; except?: string; autoFocus?: boolean; hint?: string
}) {
  const client = useQueryClient()
  const listId = React.useId()
  const folders = React.useMemo(() => {
    const seen = new Set<string>()
    for (const [, data] of client.getQueriesData<{ entries: TreeEntry[] }>({ queryKey: [...standKeys.tree, "dir"] })) {
      for (const { kind, path } of data?.entries ?? []) {
        if (kind !== "file" && !(except !== undefined && (path === except || path.startsWith(`${except}/`)))) seen.add(path)
      }
    }
    return [...seen].sort()
  }, [client, except])
  return (
    <label className="block space-y-1.5 text-sm text-text-secondary">
      <span>{label}</span>
      <Input autoFocus={autoFocus} aria-label="目标目录" list={listId} value={value} onChange={(e) => onChange(e.target.value)} placeholder="根目录" />
      <datalist id={listId}>{folders.map((path) => <option key={path} value={path} />)}</datalist>
      {hint && <span className="block text-xs text-text-muted">{hint}</span>}
    </label>
  )
}

function MoveForm({ entry, onClose, onRelocated }: {
  entry: Pick<TreeEntry, "kind" | "name" | "path">; onClose: () => void; onRelocated?: (from: string, to: string) => void
}) {
  const move = useMoveTreeNode()
  const [value, setValue] = React.useState(() => parentPath(entry.path))

  const submit = (event: React.FormEvent) => {
    event.preventDefault()
    if (move.isPending) return
    const target = cleanFolder(value)
    if (target === parentPath(entry.path)) return onClose()
    move.mutate({ path: entry.path, new_parent: target }, {
      onSuccess: (res) => {
        changedToast(`已移到${placeLabel(target)}`, res)
        onRelocated?.(entry.path, res.path)
        onClose()
      },
      onError: (err) => treeErrorToast("移动", err),
    })
  }

  return (
    <form onSubmit={submit} className="space-y-4">
      <DialogHeader>
        <DialogTitle>移动</DialogTitle>
        <DialogDescription className="text-xs text-text-muted">{entry.path}{entry.kind === "stand" ? "（Stand 的 id 不变）" : ""}</DialogDescription>
      </DialogHeader>
      <FolderField autoFocus label="移到目录（留空为根目录）" value={value} onChange={setValue} except={entry.path}
        hint={`也可以在左侧直接拖过去。名称保持 ${baseName(entry.path)}`} />
      <div className="flex justify-end gap-2">
        <Button type="button" variant="ghost" size="sm" onClick={onClose} disabled={move.isPending}>取消</Button>
        <Button type="submit" size="sm" disabled={move.isPending}>确定</Button>
      </div>
    </form>
  )
}

const maxImportFiles = 2000
const maxImportBytes = 50 << 20
const skipLabels = { exists: "同名的已经有了", runtime: "是给 Stand 用的文件，比如 AGENTS.md、记忆", invalid: "名字或位置不能用" }

type Picked = { path: string; file: File }

/** 点开头的目录（.git、.obsidian 等）里的不算文档 */
const isDocument = ({ path }: Picked) => isMarkdownPath(path) && !path.split("/").some((part) => part.startsWith("."))

async function readDropped(items: DataTransferItemList): Promise<Picked[]> {
  const entries = [...items].map((item) => item.webkitGetAsEntry()).filter((entry) => entry !== null)
  const out: Picked[] = []
  const visit = async (entry: FileSystemEntry): Promise<void> => {
    const path = entry.fullPath.replace(/^\//, "")
    if (entry.isFile) {
      out.push({ path, file: await new Promise<File>((resolve, reject) => (entry as FileSystemFileEntry).file(resolve, reject)) })
      return
    }
    if (entry.name.startsWith(".")) return
    const reader = (entry as FileSystemDirectoryEntry).createReader()
    for (;;) {
      const batch = await new Promise<FileSystemEntry[]>((resolve, reject) => reader.readEntries(resolve, reject))
      if (!batch.length) return
      for (const child of batch) await visit(child)
    }
  }
  for (const entry of entries) await visit(entry)
  return out
}

/** 默认放到哪：正开着 Stand 的记忆或技能时退到外面一层，那里不收文档 */
function defaultTarget(path: string) {
  const parts = path.split("/")
  const inside = parts.findIndex((part) => part === "memory" || part === "skills")
  return inside < 0 ? path : parts.slice(0, inside).join("/")
}

function ImportForm({ parent, onClose, onImported }: { parent: string; onClose: () => void; onImported: (target: string) => void }) {
  const importing = useImportKnowledge()
  const [target, setTarget] = React.useState(() => defaultTarget(parent))
  const [files, setFiles] = React.useState<Picked[]>([])
  const [ignored, setIgnored] = React.useState(0)
  const [over, setOver] = React.useState(false)
  const folder = React.useRef<HTMLInputElement>(null)
  const documents = React.useRef<HTMLInputElement>(null)

  React.useEffect(() => {
    const ignore = (event: DragEvent) => event.preventDefault()
    window.addEventListener("dragover", ignore)
    window.addEventListener("drop", ignore)
    return () => {
      window.removeEventListener("dragover", ignore)
      window.removeEventListener("drop", ignore)
    }
  }, [])

  const accept = (all: Picked[]) => {
    const picked = all.filter(isDocument)
    setFiles(picked)
    setIgnored(all.length - picked.length)
  }
  const pick = (event: React.ChangeEvent<HTMLInputElement>) => {
    accept([...(event.target.files ?? [])].map((file) => ({ path: file.webkitRelativePath || file.name, file })))
    event.target.value = ""
  }
  const drop = (event: React.DragEvent) => {
    event.preventDefault()
    setOver(false)
    readDropped(event.dataTransfer.items).then(accept, (error: Error) => errorToast(`读不了拖进来的文件：${error.message}`))
  }
  const tooMany = files.length > maxImportFiles || files.reduce((size, { file }) => size + file.size, 0) > maxImportBytes

  const submit = async () => {
    const to = cleanFolder(target)
    try {
      const contents = await Promise.all(files.map(async ({ path, file }) => ({ path, content: await file.text() })))
      const result = await importing.mutateAsync({ target: to, files: contents })
      if (!result.imported.length) {
        errorToast(`没有导入文档：${skipLabels[result.skipped[0].reason]}`)
        return
      }
      const skipped = result.skipped.length ? `，跳过 ${result.skipped.length} 份（${skipLabels[result.skipped[0].reason]}${result.skipped.length > 1 ? "等" : ""}）` : ""
      const unversioned = result.version_recorded === undefined ? "。这里是 Stand 的工作目录，里面的文档不记版本" : ""
      changedToast(`已导入 ${result.imported.length} 份文档${skipped}${unversioned}`, result)
      onImported(to)
      onClose()
    } catch (error) {
      errorToast(`导入失败：${error instanceof Error ? error.message : String(error)}`)
    }
  }

  return (
    <div className="space-y-4">
      <DialogHeader>
        <DialogTitle>导入文档</DialogTitle>
        <DialogDescription className="text-xs text-text-muted">只导入 Markdown，保留文件夹结构，不覆盖已有的文档。</DialogDescription>
      </DialogHeader>
      <input ref={folder} type="file" multiple hidden aria-label="选择要导入的文件夹" onChange={pick} {...{ webkitdirectory: "" }} />
      <input ref={documents} type="file" multiple hidden accept=".md" aria-label="选择要导入的文档" onChange={pick} />
      <div data-testid="import-drop" onDragOver={(event) => { event.preventDefault(); setOver(true) }} onDragLeave={() => setOver(false)} onDrop={drop}
        className={cn("rounded-lg border border-dashed px-4 py-6 text-center transition-colors", over ? "border-primary bg-primary-soft" : "border-border bg-surface-muted/40")}>
        <Import className="mx-auto mb-2 size-5 text-text-muted" aria-hidden />
        {files.length > 0 ? <>
          <p className="text-sm text-text-primary">{files.length} 份文档{ignored > 0 && <span className="text-text-muted">，另有 {ignored} 个其他文件不导入</span>}</p>
          <ul className="mx-auto mt-2 max-h-28 max-w-sm overflow-y-auto text-left text-xs text-text-muted">
            {files.slice(0, 50).map(({ path }) => <li key={path} className="truncate">{path}</li>)}
            {files.length > 50 && <li>……</li>}
          </ul>
        </> : <p className="text-sm text-text-primary">{ignored > 0 ? "里面没有 Markdown 文档，换一个试试" : "把文件夹或文档拖到这里"}</p>}
        <p className="mt-2 text-xs text-text-muted">
          或者 <button type="button" onClick={() => folder.current?.click()} className="cursor-pointer text-primary hover:underline">选择文件夹</button>、
          <button type="button" onClick={() => documents.current?.click()} className="cursor-pointer text-primary hover:underline">选择文档</button>
        </p>
      </div>
      <FolderField label="放到（留空为根目录）" value={target} onChange={setTarget} />
      <p className="text-xs text-text-muted">用按钮选文件夹时，浏览器会问要不要「上传」，点上传就行：文件只发给你自己的 cc-stand。直接拖进来不会问。</p>
      {tooMany && <p role="alert" className="text-xs text-destructive">一次最多 {maxImportFiles} 份、共 50 MB，请分几次导入。</p>}
      <div className="flex justify-end gap-2">
        <Button type="button" variant="ghost" size="sm" onClick={onClose} disabled={importing.isPending}>取消</Button>
        <Button type="button" size="sm" disabled={importing.isPending || !files.length || tooMany} onClick={() => void submit()}>导入</Button>
      </div>
    </div>
  )
}
