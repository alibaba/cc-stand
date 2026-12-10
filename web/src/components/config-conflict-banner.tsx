import * as React from "react"
import { useQueryClient } from "@tanstack/react-query"
import { AlertTriangle } from "lucide-react"
import { toast } from "sonner"
import { errorToast } from "@/lib/error-toast"
import { queryKeys, useUpdateConfig } from "@/api/queries"
import {
  adoptLatestConfig,
  reapplyDraftConfig,
  useConfigConflict,
} from "@/api/config-occ"
import { Button } from "@/components/ui/button"
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"

// 整份配置保存出现 409 时的裁决入口：本地草稿保持不动，
// 由用户显式选择「采用最新配置」或「保留草稿并重新保存」。
export function ConfigConflictBanner() {
  const conflict = useConfigConflict()
  const qc = useQueryClient()
  const updateConfig = useUpdateConfig()
  const [showLatest, setShowLatest] = React.useState(false)

  if (!conflict) return null

  const adoptLatest = () => {
    const adopted = adoptLatestConfig()
    if (!adopted) return
    qc.setQueryData(queryKeys.config, adopted.config)
    setShowLatest(false)
    toast.success("已采用最新配置")
  }

  const reapplyDraft = () => {
    const draft = reapplyDraftConfig()
    if (!draft) return
    updateConfig.mutate(draft.draft, {
      onSuccess: () => toast.success("草稿已重新保存"),
      onError: (e) => errorToast(`重新保存失败：${e.message}`),
    })
  }

  return (
    <div
      role="alert"
      className="rounded-lg border border-warning/40 bg-warning-soft p-4"
    >
      <div className="flex items-start gap-2.5">
        <AlertTriangle className="mt-0.5 h-4 w-4 shrink-0 text-warning" aria-hidden />
        <div className="min-w-0 flex-1 space-y-2">
          <p className="text-sm font-medium text-text-primary">配置保存冲突</p>
          <p className="text-xs text-text-secondary">
            {conflict.message || "配置已被其他页面或窗口修改"}。本次改动没有保存，本地草稿已保留。
          </p>
          <div className="flex flex-wrap gap-2">
            <Button
              variant="secondary"
              size="sm"
              disabled={!conflict.latest}
              onClick={() => setShowLatest(true)}
            >
              查看最新配置
            </Button>
            <Button
              variant="secondary"
              size="sm"
              disabled={!conflict.latest}
              onClick={adoptLatest}
            >
              采用最新配置
            </Button>
            <Button
              size="sm"
              disabled={!conflict.pending}
              loading={updateConfig.isPending}
              onClick={reapplyDraft}
            >
              保留草稿并重新保存
            </Button>
          </div>
          <p className="text-xs text-text-muted">
            「采用最新配置」会放弃当前未保存的改动；「保留草稿并重新保存」会用你的草稿覆盖其他页面刚做的修改。
          </p>
        </div>
      </div>

      <Dialog open={showLatest} onOpenChange={setShowLatest}>
        <DialogContent className="max-w-2xl">
          <DialogHeader>
            <DialogTitle>服务端最新配置</DialogTitle>
            <DialogDescription>
              这是其他页面或窗口保存后的配置内容；采用后会刷新当前页面。
            </DialogDescription>
          </DialogHeader>
          <pre className="max-h-96 overflow-auto rounded-md bg-surface-muted p-3 font-mono text-[11px] text-text-secondary">
            {JSON.stringify(conflict.latest, null, 2)}
          </pre>
          <div className="flex justify-end gap-2">
            <Button variant="secondary" size="sm" onClick={() => setShowLatest(false)}>
              关闭
            </Button>
            <Button size="sm" onClick={adoptLatest}>
              采用最新配置
            </Button>
          </div>
        </DialogContent>
      </Dialog>
    </div>
  )
}
