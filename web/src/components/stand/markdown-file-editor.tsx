import * as React from "react"
import { Pencil, Save, X } from "lucide-react"
import { toast } from "sonner"
import { ApiError } from "@/api/client"
import { useSaveTreeFile, useTreeFile } from "@/api/stands"
import { AgentMarkdown } from "@/components/ui/agent-markdown"
import { Button } from "@/components/ui/button"
import { Textarea } from "@/components/ui/input"
import { errorToast } from "@/lib/error-toast"
import { cn } from "@/lib/utils"

/**
 * 知识库里一个 Markdown 文件：渲染查看，点编辑改原文，保存时带读到的 ETag。
 * 别人先改过（409）就提示并重新读取，不覆盖别人的修改；文件不存在时可直接新建。
 */
export function MarkdownFileEditor({
  path,
  emptyHint = "还没有内容",
  className,
}: {
  path: string
  emptyHint?: string
  className?: string
}) {
  const file = useTreeFile(path)
  const save = useSaveTreeFile()
  const [draft, setDraft] = React.useState<string | null>(null)
  const missing = file.error instanceof ApiError && file.error.status === 404
  const content = file.data?.content ?? ""
  const editing = draft !== null

  React.useEffect(() => setDraft(null), [path])

  const onSave = () => {
    if (draft === null) return
    save.mutate(
      { path, content: draft, ifMatch: file.data?.etag },
      {
        onSuccess: () => {
          setDraft(null)
          toast.success("已保存")
        },
        onError: (err) => {
          if (err instanceof ApiError && err.status === 409) {
            errorToast("文件已被别处修改，已重新读取；你的改动还在编辑框里，请合并后再保存")
            void file.refetch()
            return
          }
          errorToast(err instanceof Error ? err.message : "保存失败")
        },
      },
    )
  }

  return (
    <div className={cn("flex min-h-0 flex-col gap-2", className)}>
      <div className="flex items-center gap-2">
        <span className="truncate font-mono text-xs text-text-muted" title={path}>{path}</span>
        <div className="ml-auto flex items-center gap-1">
          {editing ? (
            <>
              <Button size="sm" variant="ghost" onClick={() => setDraft(null)} disabled={save.isPending}>
                <X className="h-3.5 w-3.5" aria-hidden />取消
              </Button>
              <Button size="sm" onClick={onSave} disabled={save.isPending}>
                <Save className="h-3.5 w-3.5" aria-hidden />保存
              </Button>
            </>
          ) : (
            <Button size="sm" variant="ghost" onClick={() => setDraft(content)} disabled={file.isLoading || (!!file.error && !missing)}>
              <Pencil className="h-3.5 w-3.5" aria-hidden />{missing ? "新建" : "编辑"}
            </Button>
          )}
        </div>
      </div>
      {editing ? (
        <Textarea
          aria-label={`编辑 ${path}`}
          className="min-h-[320px] flex-1 font-mono text-sm"
          value={draft ?? ""}
          onChange={(e) => setDraft(e.target.value)}
        />
      ) : file.isLoading ? (
        <div className="text-sm text-text-muted">读取中…</div>
      ) : file.error && !missing ? (
        <div className="text-sm text-destructive">读取失败：{file.error instanceof Error ? file.error.message : String(file.error)}</div>
      ) : content.trim() ? (
        <div className="min-h-0 overflow-auto rounded-md border border-border bg-surface p-4">
          <AgentMarkdown content={content} />
        </div>
      ) : (
        <div className="rounded-md border border-dashed border-border p-4 text-sm text-text-muted">{emptyHint}</div>
      )}
    </div>
  )
}
