import { useState } from "react"
import { ApiError } from "@/api/client"
import { useKnowledgeHistory, useKnowledgeVersion, useRevertKnowledge, type KnowledgeVersion, type TreeFile } from "@/api/stands"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { errorToast } from "@/lib/error-toast"
import { cn } from "@/lib/utils"
import { ProposalSource, standOf } from "./KnowledgeOrigin"
import { whenLabel } from "./knowledge"
import { baseName, changedToast } from "./paths"

const authorLabels: Record<KnowledgeVersion["author"], string> = { owner: "本人", stand: "Stand", "cc-stand": "自动补记" }

const reasonOf = (error: unknown) => (error instanceof Error ? error.message : String(error))

/** 一份文档以前的版本：看每一版改了什么，恢复到其中一版。恢复会记成新的一版，所以不用再确认 */
export function KnowledgeHistoryDialog({ path, current, onRestored, onClose }: { path: string; current: TreeFile; onRestored: (file: TreeFile) => void; onClose: () => void }) {
  const history = useKnowledgeHistory(path)
  const versions = history.data?.versions ?? []
  const [picked, setPicked] = useState<string>()
  const selected = picked ?? versions[0]?.commit_sha
  const version = useKnowledgeVersion(path, selected)
  const revert = useRevertKnowledge()

  const restore = () => {
    if (!selected || !version.data) return
    const { content } = version.data
    revert.mutate({ path, commit: selected, ifMatch: current.etag }, {
      onSuccess: (receipt) => {
        changedToast("已恢复", receipt)
        onRestored({ path, content, etag: receipt.etag })
        onClose()
      },
      onError: (error) => errorToast(error instanceof ApiError && error.status === 409
        ? "文档刚被别处修改，这次没有恢复；已重新读取，可以再点一次恢复"
        : `恢复失败：${reasonOf(error)}`),
    })
  }

  return (
    <Dialog open onOpenChange={(open) => !open && onClose()}>
      <DialogContent className="max-w-3xl">
        <DialogHeader>
          <DialogTitle>历史</DialogTitle>
          <DialogDescription className="text-xs text-text-muted">{baseName(path)}</DialogDescription>
        </DialogHeader>
        {history.isLoading ? <p className="text-sm text-text-muted">读取中…</p>
          : history.error ? <p role="alert" className="text-sm text-destructive">读取失败：{reasonOf(history.error)}</p>
            : !history.data?.versioned ? <p className="text-sm text-text-muted">这类文件不记版本。</p>
              : versions.length === 0 ? <p className="text-sm text-text-muted">还没有以前的版本，下次保存时开始记。</p> : (
                <div className="grid min-h-0 flex-1 gap-4 sm:grid-cols-[13rem_minmax(0,1fr)]">
                  <ul aria-label="版本" className="max-h-40 space-y-0.5 overflow-y-auto sm:max-h-[60vh]">
                    {versions.map((item) => (
                      <li key={item.commit_sha}>
                        <button type="button" aria-pressed={item.commit_sha === selected} onClick={() => setPicked(item.commit_sha)}
                          className="block w-full cursor-pointer rounded-md px-2 py-1.5 text-left hover:bg-surface-muted aria-pressed:bg-surface-muted">
                          <span className="block text-sm">{whenLabel(item.committed_at)}</span>
                          <span className="block truncate text-xs text-text-muted">{item.proposal ? `${standOf(item.proposal)} · 本人批准` : `${authorLabels[item.author] ?? item.author} · ${item.summary}`}</span>
                        </button>
                      </li>
                    ))}
                  </ul>
                  <div className="flex min-h-0 min-w-0 flex-col gap-3">
                    {versions.find((item) => item.commit_sha === selected)?.proposal && <ProposalSource proposal={versions.find((item) => item.commit_sha === selected)!.proposal!} />}
                    {version.isLoading ? <p className="text-sm text-text-muted">读取中…</p>
                      : version.error ? <p role="alert" className="text-sm text-destructive">读取失败：{reasonOf(version.error)}</p>
                        : version.data && <VersionBody key={version.data.commit_sha} diff={version.data.diff} content={version.data.content} />}
                    <div className="flex items-center justify-end gap-3">
                      {version.data?.content === current.content && <span className="text-xs text-text-muted">和现在的内容一样</span>}
                      <Button type="button" size="sm" onClick={restore}
                        disabled={!version.data || version.data.content === current.content || revert.isPending}>
                        恢复到此版本
                      </Button>
                    </div>
                  </div>
                </div>
              )}
      </DialogContent>
    </Dialog>
  )
}

/** 一版的改动，可以切到全文 */
export function VersionBody({ diff, content, startFull = false }: { diff: string; content: string; startFull?: boolean }) {
  const [full, setFull] = useState(startFull)
  // 只留正文的增减：去掉第一个 @@ 和它之前的文件头，中间的 @@ 表示跳过了没变的内容
  const lines = diff.split("\n").filter((line) => line && !line.startsWith("\\"))
  const hunk = lines.findIndex((line) => line.startsWith("@@"))
  const body = hunk < 0 ? [] : lines.slice(hunk + 1)
  return <>
    <div className="flex items-center justify-between gap-2">
      <h3 className="text-xs font-semibold">{full ? "全文" : "改动"}</h3>
      <button type="button" onClick={() => setFull((value) => !value)} className="cursor-pointer text-xs text-text-muted hover:text-primary">{full ? "看改动" : "看全文"}</button>
    </div>
    <div className="min-h-0 max-h-[50vh] overflow-auto rounded-md border border-border p-3 font-mono text-xs leading-5">
      {full ? <pre className="whitespace-pre-wrap break-words">{content || "（空）"}</pre>
        : !diff ? <p className="text-text-muted">只改了名字或位置，内容没变。</p>
          : body.length === 0 ? <p className="text-text-muted">这一版是空文档。</p>
          : body.map((line, index) => (
            <div key={index} className={cn("whitespace-pre-wrap break-words",
              line.startsWith("+") ? "bg-emerald-500/10" : line.startsWith("-") ? "bg-red-500/10" : line.startsWith("@@") ? "text-text-muted" : "")}>
              {line.startsWith("@@") ? "…" : line}
            </div>
          ))}
    </div>
  </>
}
