import * as React from "react"
import { useQueryClient } from "@tanstack/react-query"
import {
  standKeys,
  useCreateTreeNode,
  useMoveTreeNode,
  useRenameTreeNode,
  type TreeEntry,
} from "@/api/stands"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { NewStandDialog } from "@/components/stand/new-stand-dialog"
import { toast } from "sonner"
import { baseName, isMarkdownPath, joinPath, parentPath, treeErrorToast, withMarkdownExt } from "./paths"

export type KnowledgeAction =
  | { type: "folder" | "file" | "stand"; parent: string }
  | { type: "rename" | "move"; entry: Pick<TreeEntry, "kind" | "name" | "path"> }

const placeLabel = (path: string) => (path ? path : "根目录")

/**
 * 知识库的新建、改名、移动对话框。新建文件不调接口：只定下路径并打开，第一次保存时才建出文件。
 * 新建 Stand 用公共的 NewStandDialog。
 */
export function KnowledgeActionDialog({
  action,
  onClose,
  onCreated,
  onRelocated,
}: {
  action: KnowledgeAction | null
  onClose: () => void
  /** 新建后打开的路径 */
  onCreated: (path: string) => void
  /** 改名或移动成功：旧路径 → 新路径 */
  onRelocated: (from: string, to: string) => void
}) {
  if (action?.type === "stand") {
    return (
      <NewStandDialog
        open
        onOpenChange={(open) => !open && onClose()}
        defaultParent={action.parent}
        onCreated={(stand) => onCreated(stand.path)}
      />
    )
  }
  return (
    <Dialog open={!!action} onOpenChange={(open) => !open && onClose()}>
      <DialogContent>
        {action && (
          <ActionForm key={JSON.stringify(action)} action={action} onClose={onClose} onCreated={onCreated} onRelocated={onRelocated} />
        )}
      </DialogContent>
    </Dialog>
  )
}

function ActionForm({
  action,
  onClose,
  onCreated,
  onRelocated,
}: {
  action: KnowledgeAction
  onClose: () => void
  onCreated: (path: string) => void
  onRelocated: (from: string, to: string) => void
}) {
  const create = useCreateTreeNode()
  const rename = useRenameTreeNode()
  const move = useMoveTreeNode()
  const isFile = "entry" in action && action.entry.kind === "file"
  const [name, setName] = React.useState(() => {
    if (action.type === "rename") return isFile ? action.entry.name.replace(/\.md$/i, "") : action.entry.name
    if (action.type === "move") return parentPath(action.entry.path)
    return ""
  })
  const pending = create.isPending || rename.isPending || move.isPending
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
      case "stand":
        return
      case "folder":
        if (!value) return
        create.mutate(
          { parent: action.parent, name: value, kind: "folder" },
          {
            onSuccess: (res) => {
              toast.success("已新建目录")
              onCreated(res.path)
              onClose()
            },
            onError: (err) => treeErrorToast("新建目录", err),
          },
        )
        return
      case "rename": {
        if (!value) return
        const newName = isFile ? withMarkdownExt(value) : value
        if (newName === action.entry.name) return onClose()
        rename.mutate(
          { path: action.entry.path, new_name: newName },
          {
            onSuccess: (res) => {
              toast.success("已改名")
              onRelocated(action.entry.path, res.path)
              onClose()
            },
            onError: (err) => treeErrorToast("改名", err),
          },
        )
        return
      }
      case "move": {
        const target = value.replace(/^\/+|\/+$/g, "")
        if (target === parentPath(action.entry.path)) return onClose()
        move.mutate(
          { path: action.entry.path, new_parent: target },
          {
            onSuccess: (res) => {
              toast.success(`已移到${placeLabel(target)}`)
              onRelocated(action.entry.path, res.path)
              onClose()
            },
            onError: (err) => treeErrorToast("移动", err),
          },
        )
        return
      }
    }
  }

  const title = {
    folder: "新建目录",
    file: "新建文件",
    stand: "新建 Stand",
    rename: "改名",
    move: "移动",
  }[action.type]
  const description =
    "parent" in action
      ? `建在：${placeLabel(action.parent)}`
      : `${action.entry.path}${action.entry.kind === "stand" ? "（Stand 的 id 不变）" : ""}`

  return (
    <form onSubmit={submit} className="space-y-4">
      <DialogHeader>
        <DialogTitle>{title}</DialogTitle>
        <DialogDescription className="text-xs text-text-muted">{description}</DialogDescription>
      </DialogHeader>
      {action.type === "move" ? (
        <MoveTargetField entry={action.entry} value={name} onChange={setName} />
      ) : (
        <label className="block space-y-1.5 text-sm text-text-secondary">
          <span>{action.type === "file" || isFile ? "文件名" : "名称"}</span>
          <div className="flex items-center gap-1.5">
            <Input autoFocus aria-label={action.type === "file" || isFile ? "文件名" : "名称"} value={name} onChange={(e) => setName(e.target.value)} />
            {(action.type === "file" || isFile) && !isMarkdownPath(name) && <span className="text-xs text-text-muted">.md</span>}
          </div>
        </label>
      )}
      {action.type === "file" && <p className="text-xs text-text-muted">打开后编辑，第一次保存时建出文件。</p>}
      <div className="flex justify-end gap-2">
        <Button type="button" variant="ghost" size="sm" onClick={onClose} disabled={pending}>取消</Button>
        <Button type="submit" size="sm" disabled={pending || (action.type !== "move" && !value)}>
          {action.type === "file" ? "打开" : "确定"}
        </Button>
      </div>
    </form>
  )
}

/** 移动目标：输入目录路径，留空为根目录；候选取已经展开过的目录 */
function MoveTargetField({
  entry,
  value,
  onChange,
}: {
  entry: Pick<TreeEntry, "path">
  value: string
  onChange: (value: string) => void
}) {
  const client = useQueryClient()
  const folders = React.useMemo(() => {
    const seen = new Set<string>()
    for (const [, data] of client.getQueriesData<{ entries: TreeEntry[] }>({ queryKey: [...standKeys.tree, "dir"] })) {
      for (const item of data?.entries ?? []) {
        if (item.kind === "file") continue
        if (item.path === entry.path || item.path.startsWith(`${entry.path}/`)) continue
        seen.add(item.path)
      }
    }
    return [...seen].sort()
  }, [client, entry.path])
  const listId = React.useId()
  return (
    <label className="block space-y-1.5 text-sm text-text-secondary">
      <span>移到目录（留空为根目录）</span>
      <Input autoFocus aria-label="目标目录" list={listId} value={value} onChange={(e) => onChange(e.target.value)} placeholder="根目录" />
      <datalist id={listId}>
        {folders.map((path) => <option key={path} value={path} />)}
      </datalist>
      <span className="block text-xs text-text-muted">当前位置：{placeLabel(parentPath(entry.path))}；名称保持 {baseName(entry.path)}</span>
    </label>
  )
}
