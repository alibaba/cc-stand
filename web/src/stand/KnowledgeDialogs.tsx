import * as React from "react"
import { useCreateTreeNode } from "@/api/stands"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { NewStandDialog } from "./NewStandDialog"
import { toast } from "sonner"
import { isMarkdownPath, joinPath, treeErrorToast, withMarkdownExt } from "./paths"

export type KnowledgeAction =
  | { type: "folder" | "file" | "stand"; parent: string }

const placeLabel = (path: string) => (path ? path : "根目录")

/**
 * 知识库的新建对话框（重命名、移动都在目录上直接做）。新建文件不调接口：只定下路径并打开，第一次保存时才建出文件。
 * 新建 Stand 用公共的 NewStandDialog，建在当前目录下。
 */
export function KnowledgeActionDialog({
  action,
  onClose,
  onCreated,
}: {
  action: KnowledgeAction | null
  onClose: () => void
  /** 新建后打开的路径 */
  onCreated: (path: string) => void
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
        {action && (
          <ActionForm key={JSON.stringify(action)} action={action} onClose={onClose} onCreated={onCreated} />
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
  action: KnowledgeAction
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
    }
  }

  const title = {
    folder: "新建目录",
    file: "新建文件",
    stand: "新建 Stand",
  }[action.type]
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
