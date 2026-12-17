import * as React from "react"
import { Link } from "@tanstack/react-router"
import { toast } from "sonner"
import {
  standLabel,
  useConversationCC,
  useDeleteCC,
  usePutCC,
  useStands,
  type CCRule,
  type StandInfo,
} from "@/api/stands"
import type { Subscription } from "@/types/api"
import { errorToast } from "@/lib/error-toast"
import { cn } from "@/lib/utils"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { CCEditorDialog, ccErrorMessage } from "@/components/cc/cc-editor-dialog"
import { ccActionsSummary, ccSendPolicyLabel, folderFromName, triggerSummary } from "@/components/cc/cc-labels"

type Editing = { takeover: boolean; rule?: CCRule } | null
type Removing = { rule: CCRule; takeover: boolean } | null

/** 对话的 CC：交给哪个 Stand（接管 CC）和叠加的 CC */
export function ConversationCCPanel({ subscription }: { subscription: Subscription }) {
  const { takeover, stacked, isPending, isError, error } = useConversationCC(subscription.id)
  const { stands } = useStands()
  const put = usePutCC()
  const remove = useDeleteCC()
  const [editing, setEditing] = React.useState<Editing>(null)
  const [removing, setRemoving] = React.useState<Removing>(null)

  const baseFolder = folderFromName(subscription.name || subscription.source.target)
  const defaultFolder = editing?.takeover ? baseFolder : `${baseFolder}-叠加`

  function toggleState(rule: CCRule) {
    const state = rule.state === "paused" ? "active" : "paused"
    put.mutate(
      { ...rule, state },
      {
        onSuccess: () => toast.success(state === "paused" ? "已暂停" : "已恢复"),
        onError: (err) => errorToast(`更新失败：${ccErrorMessage(err)}`),
      },
    )
  }

  function confirmRemove() {
    if (!removing) return
    const { rule, takeover: isTakeover } = removing
    remove.mutate(rule.id, {
      onSuccess: () => {
        setRemoving(null)
        toast.success(isTakeover ? "已撤销，对话按原来的方式处理" : "已删除这条 CC")
      },
      onError: (err) => errorToast(`删除失败：${ccErrorMessage(err)}`),
    })
  }

  return (
    <>
      <section className="space-y-3 border-b border-border p-4" aria-label="交给谁">
        <h2 className="text-xs font-semibold uppercase tracking-wide text-text-subtle">交给谁</h2>
        {isError ? (
          <p className="text-xs text-destructive">CC 读取失败：{error?.message}</p>
        ) : isPending ? (
          <p className="text-xs text-text-muted">加载中…</p>
        ) : takeover ? (
          <div className="space-y-2 rounded-lg border border-border bg-surface-muted/50 p-2.5">
            <RuleSummary rule={takeover} stands={stands} showTrigger />
            <div className="flex flex-wrap gap-1.5">
              <Button size="sm" variant="secondary" onClick={() => setEditing({ takeover: true, rule: takeover })}>
                修改
              </Button>
              <Button size="sm" variant="secondary" onClick={() => toggleState(takeover)} disabled={put.isPending}>
                {takeover.state === "paused" ? "恢复" : "暂停"}
              </Button>
              <Button size="sm" variant="destructive" onClick={() => setRemoving({ rule: takeover, takeover: true })}>
                撤销
              </Button>
            </div>
          </div>
        ) : (
          <div className="flex items-center justify-between gap-2">
            <p className="text-xs text-text-muted">按原来的方式处理</p>
            <Button size="sm" variant="secondary" onClick={() => setEditing({ takeover: true })}>
              交给 Stand…
            </Button>
          </div>
        )}
      </section>

      <section className="space-y-3 border-b border-border p-4" aria-label="叠加 CC">
        <div className="flex items-center justify-between">
          <h2 className="text-xs font-semibold uppercase tracking-wide text-text-subtle">叠加 CC</h2>
          <Button size="sm" variant="ghost" onClick={() => setEditing({ takeover: false })} disabled={isPending || isError}>
            加一条 CC
          </Button>
        </div>
        {!isPending && !isError && stacked.length === 0 && (
          <p className="text-xs text-text-muted">没有叠加的 CC。命中条件的消息可以额外交给别的 Stand 处理。</p>
        )}
        {stacked.length > 0 && (
          <ul className="space-y-2">
            {stacked.map((rule) => (
              <li key={rule.id} className="space-y-2 rounded-lg border border-border p-2.5">
                <RuleSummary rule={rule} stands={stands} showTrigger />
                <div className="flex flex-wrap gap-1.5">
                  <Button size="sm" variant="secondary" onClick={() => setEditing({ takeover: false, rule })}>
                    修改
                  </Button>
                  <Button size="sm" variant="secondary" onClick={() => toggleState(rule)} disabled={put.isPending}>
                    {rule.state === "paused" ? "恢复" : "暂停"}
                  </Button>
                  <Button size="sm" variant="destructive" onClick={() => setRemoving({ rule, takeover: false })}>
                    删除
                  </Button>
                </div>
              </li>
            ))}
          </ul>
        )}
      </section>

      <CCEditorDialog
        open={editing !== null}
        onOpenChange={(open) => !open && setEditing(null)}
        subscriptionId={subscription.id}
        takeover={editing?.takeover ?? false}
        rule={editing?.rule}
        defaultFolder={defaultFolder}
      />

      <Dialog open={removing !== null} onOpenChange={(open) => !open && setRemoving(null)}>
        <DialogContent className="max-w-sm">
          <DialogHeader>
            <DialogTitle>{removing?.takeover ? "撤销交接？" : "删除这条 CC？"}</DialogTitle>
            <DialogDescription>
              {removing?.takeover
                ? "撤销后这个对话回到原来的处理方式。Stand 工作子目录里的文件保留。"
                : "删除后命中的消息不再额外交给这个 Stand。工作子目录里的文件保留。"}
            </DialogDescription>
          </DialogHeader>
          <div className="flex justify-end gap-2">
            <Button variant="secondary" onClick={() => setRemoving(null)}>
              取消
            </Button>
            <Button variant="destructive" onClick={confirmRemove} loading={remove.isPending}>
              {removing?.takeover ? "确认撤销" : "确认删除"}
            </Button>
          </div>
        </DialogContent>
      </Dialog>
    </>
  )
}

function RuleSummary({ rule, stands, showTrigger }: { rule: CCRule; stands: StandInfo[]; showTrigger: boolean }) {
  const stand = stands.find((s) => s.id === rule.stand_id)
  const paused = rule.state === "paused"
  return (
    <div className="space-y-1 text-xs">
      <div className="flex items-center gap-2">
        {stand ? (
          <Link
            to="/stands/$standId"
            params={{ standId: stand.id }}
            className={cn("truncate text-sm font-medium text-text-primary hover:text-primary hover:underline", paused && "text-text-muted")}
          >
            {standLabel(stand)}
          </Link>
        ) : (
          <span className="truncate text-sm text-text-muted">Stand 已不存在（{rule.stand_id}）</span>
        )}
        <span className={cn("shrink-0 rounded-full px-1.5 text-[11px]", paused ? "bg-surface-muted text-text-muted" : "bg-emerald-500/10 text-emerald-600")}>
          {paused ? "已暂停" : "生效中"}
        </span>
      </div>
      <p className="truncate text-text-secondary" title={rule.folder}>
        子目录：{rule.folder}
      </p>
      {showTrigger && <p className="text-text-secondary">触发：{triggerSummary(rule.when)}</p>}
      <p className="text-text-muted">
        发送：{ccSendPolicyLabel(rule)} · {ccActionsSummary(rule)}
      </p>
    </div>
  )
}
