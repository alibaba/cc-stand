import { useId, useState, type ReactNode } from "react"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogTitle } from "@/components/ui/dialog"
import { errorToast } from "@/lib/error-toast"
import { useBatchApply, useBatchPreview, useRulePreview } from "./api"
import { ClauseFields } from "./ConversationRules"
import { missingLabels, type RuleClause } from "./conversation-rules"
import type { BatchOp, BatchPreviewItem, BatchResult } from "./conversation-rules-backend"
import { ChoiceChips } from "./DelegationFields"
import { senderScopeLabels } from "./stands"

// 对话列表多选时的两个对话框：按条件选出一批；改之前先看每个对话会变成什么。
// 命中和改动都由后端算，这里只显示。没有执行目标和代码目录可填。

function BatchDialog({ title, description, onClose, children }: { title: string; description: string; onClose: () => void; children: ReactNode }) {
  return (
    <Dialog open onOpenChange={open => { if (!open) onClose() }}>
      <DialogContent className="overflow-y-auto">
        <DialogTitle>{title}</DialogTitle>
        <DialogDescription className="mt-1 text-xs">{description}</DialogDescription>
        <div className="mt-4 space-y-4">{children}</div>
      </DialogContent>
    </Dialog>
  )
}

/** 按条件选：和对话规则同一套条件、同一个判定。名字、人数查不到的不选中，单独列出 */
export function ConditionPicker({ initial, visible, onPick, onClose }: {
  initial?: RuleClause
  /** 列表里现在看得见的对话：只在这些里面选 */
  visible: string[]
  onPick: (ids: string[]) => void
  onClose: () => void
}) {
  const name = useId()
  const [clause, setClause] = useState<RuleClause>(initial ?? { kinds: ["group"] })
  // 借规则的预览接口：只看命中和未知，这里的约束不起作用，也不保存
  const preview = useRulePreview({ id: "filter", name: "筛选", enabled: true, when: { any: [clause] }, effects: { no_outbound: true } })
  const listed = <T extends { id: string }>(items: T[] = []) => items.filter(({ id }) => visible.includes(id))
  const hit = listed(preview.data?.hit)
  const unknown = listed(preview.data?.unknown)
  const settled = preview.isSuccess && !preview.isPlaceholderData
  return (
    <BatchDialog title="按条件选对话" description="条件都满足才选中；只在列表里现在看得见的对话里选。" onClose={onClose}>
      <ClauseFields name={name} clause={clause} onChange={setClause} />
      {preview.isError ? <p role="alert" className="text-xs text-destructive">{preview.error.message}</p> : preview.data && (
        <section aria-label="符合条件的对话" className="space-y-3 rounded-lg bg-surface-muted/50 p-3">
          <div>
            <h3 className="text-xs font-semibold text-text-secondary">符合的 {hit.length} 个</h3>
            <ul>{hit.map(item => <li key={item.id} className="flex min-h-7 items-center text-sm"><span className="truncate">{item.name}</span></li>)}</ul>
          </div>
          {unknown.length > 0 && (
            <div role="group" aria-label="判不了的对话">
              <h3 className="text-xs font-semibold text-text-secondary">判不了的 {unknown.length} 个，不选中</h3>
              <ul>{unknown.map(item => (
                <li key={item.id} className="flex min-h-7 items-center gap-2 text-sm">
                  <span className="min-w-0 truncate">{item.name}</span>
                  <span className="shrink-0 text-xs text-text-muted">{item.missing.map(attr => missingLabels[attr]).join("、")}</span>
                </li>
              ))}</ul>
            </div>
          )}
        </section>
      )}
      <div className="flex justify-end gap-2">
        <Button size="sm" variant="ghost" onClick={onClose}>取消</Button>
        <Button size="sm" disabled={!settled || !hit.length} onClick={() => { onPick(hit.map(({ id }) => id)); onClose() }}>选中这 {hit.length} 个</Button>
      </div>
    </BatchDialog>
  )
}

export const batchLabels: Record<BatchOp["kind"], string> = { pause: "暂停", enable: "启用", hold: "先不处理", start: "开始处理" }

const batchHints: Record<BatchOp["kind"], string> = {
  pause: "整个对话停下，不再收消息。已经在等你批准的草稿不受影响。",
  enable: "从暂停的地方接着收消息。不想处理积压：先「先不处理」，再启用，过一会儿再「开始处理」。",
  hold: "消息照常同步，只停本对话的 Stand，另外加的 CC 照常。已经在等你批准的草稿不受影响。",
  start: "只改谁发的消息会触发，什么消息触发照旧。之前的消息不回头处理。",
}

const resultLabels: Record<BatchResult["status"], string> = {
  applied: "已改", unchanged: "不用改", changed: "预览之后被改过，没有覆盖", not_found: "对话已经不在了", invalid: "不能批量改",
}

/** 改之前先看：每个对话从什么变成什么、要留意什么；应用的就是列出来的这一份 */
export function BatchPreviewDialog({ ids, initial, onClose }: { ids: string[]; initial: BatchOp; onClose: () => void }) {
  const name = useId()
  const [op, setOp] = useState(initial)
  const preview = useBatchPreview(op, ids)
  const apply = useBatchApply()
  const label = batchLabels[op.kind]
  const changing = preview.data?.items.filter(({ status }) => status === "will_change") ?? []
  const results = apply.data?.items
  return (
    <BatchDialog title={label} description={batchHints[op.kind]} onClose={onClose}>
      {results ? <>
        <ul aria-label="结果" className="divide-y divide-border/50">
          {results.map(({ id, status }) => (
            <li key={id} className="flex min-h-9 items-center gap-2 text-sm">
              <span className="min-w-0 flex-1 truncate">{apply.variables?.items.find(item => item.id === id)?.name}</span>
              <span className={status === "applied" ? "text-xs text-primary" : "text-xs text-warning"}>{resultLabels[status]}</span>
            </li>
          ))}
        </ul>
        <div className="flex justify-end gap-2">
          {results.some(({ status }) => status === "changed") && <Button size="sm" variant="ghost" onClick={() => apply.reset()}>重新看预览</Button>}
          <Button size="sm" onClick={onClose}>完成</Button>
        </div>
      </> : <>
        {op.kind === "start" && <ChoiceChips name={`${name}-scope`} label="谁发的" value={op.scope} onChange={scope => setOp({ kind: "start", scope })}
          options={(["others", "all", "me"] as const).map(value => ({ value, label: senderScopeLabels[value] }))} />}
        {preview.isError && <p role="alert" className="text-xs text-destructive">{preview.error.message}</p>}
        {preview.data && <ul aria-label="预览" className="divide-y divide-border/50">{preview.data.items.map(item => <PreviewRow key={item.id} item={item} />)}</ul>}
        <div className="flex justify-end gap-2">
          <Button size="sm" variant="ghost" onClick={onClose}>取消</Button>
          <Button size="sm" loading={apply.isPending} disabled={!changing.length}
            onClick={() => apply.mutate({ op, items: changing }, { onError: error => errorToast(`${label}没有完成：${error.message}`) })}>{label} {changing.length} 个对话</Button>
        </div>
      </>}
    </BatchDialog>
  )
}

function PreviewRow({ item: { name, status, change, notes } }: { item: BatchPreviewItem }) {
  return (
    <li className="py-2">
      <span className="flex items-baseline gap-2">
        <span className="min-w-0 flex-1 truncate text-sm">{name}</span>
        <span className="shrink-0 text-xs text-text-secondary">{status === "will_change" ? `${change.from} → ${change.to}` : status === "unchanged" ? `${change.from}，不用改` : "不能批量改"}</span>
      </span>
      {notes.map(note => <span key={note} className="block text-xs text-text-muted">{note}</span>)}
    </li>
  )
}
