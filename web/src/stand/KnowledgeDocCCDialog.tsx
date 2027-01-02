import { useState, type FormEvent } from "react"
import { Bell, ChevronDown, Pause, Play, Plus, Trash2 } from "lucide-react"
import { toast } from "sonner"
import {
  useCreateKnowledgeDocCC,
  useDeleteKnowledgeDocCC,
  useKnowledgeDocCC,
  useUpdateKnowledgeDocCC,
  type CCRule,
  type DocCCTriggerStatus,
} from "@/api/stands"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Textarea } from "@/components/ui/input"
import { formControlClass } from "@/components/ui/styles"
import { errorToast } from "@/lib/error-toast"
import { cn } from "@/lib/utils"
import { useStands } from "./api"
import { baseName } from "./paths"

/** 配置单篇文档的「文档变化触发 CC」（#38）：哪些 Stand 在正文变化后按交办说明跟进 */
export function KnowledgeDocCCDialog({ path, onClose }: { path: string; onClose: () => void }) {
  const stands = useStands()
  const docCC = useKnowledgeDocCC({ path })
  const create = useCreateKnowledgeDocCC()
  const update = useUpdateKnowledgeDocCC()
  const remove = useDeleteKnowledgeDocCC()

  const selectableStands = stands.filter((stand) => !stand.placeholder)
  const [standId, setStandId] = useState(selectableStands[0]?.id ?? "")
  const [prompt, setPrompt] = useState("")
  const [adding, setAdding] = useState(false)

  const docTitle = baseName(path).replace(/\.md$/i, "")
  const rules = docCC.data?.cc ?? []
  const statusByID = new Map<string, DocCCTriggerStatus>((docCC.data?.statuses ?? []).map((st) => [st.cc_id, st]))
  const selectedStand = standId || selectableStands[0]?.id || ""
  const busy = create.isPending || update.isPending || remove.isPending

  const onCreate = (event: FormEvent) => {
    event.preventDefault()
    if (!selectedStand) return
    create.mutate(
      { path, stand_id: selectedStand, prompt: prompt.trim() },
      {
        onSuccess: () => {
          setPrompt("")
          setAdding(false)
          toast.success("已添加文档变化触发")
        },
        onError: (error) => errorToast(`添加失败：${error.message}`),
      },
    )
  }

  return (
    <Dialog open onOpenChange={(open) => !open && onClose()}>
      <DialogContent className="max-w-lg">
        <DialogHeader className="pr-7">
          <DialogTitle className="flex items-center gap-2 text-base font-medium leading-6">
            <Bell className="size-4 shrink-0 text-text-muted" aria-hidden />
            <span className="min-w-0 truncate" title={docTitle}>文档变化触发 · {docTitle}</span>
          </DialogTitle>
          <DialogDescription className="text-xs text-text-muted">
            正文发生有效变化并静默收敛后，自动交给选定 Stand 在独立通道跟进（纯改名不触发）。
          </DialogDescription>
        </DialogHeader>

        <div className="space-y-3">
          {docCC.isLoading && <p className="text-sm text-text-muted">读取中…</p>}
          {docCC.error && <p role="alert" className="text-sm text-destructive">读取失败：{docCC.error.message}</p>}

          {rules.length > 0 ? (
            <ul className="space-y-2">
              {rules.map((rule) => (
                <DocCCRow
                  key={rule.id}
                  rule={rule}
                  standName={stands.find((s) => s.id === rule.stand_id)?.name ?? "未知 Stand"}
                  status={statusByID.get(rule.id)}
                  busy={busy}
                  onToggle={() =>
                    update.mutate(
                      { id: rule.id, state: rule.state === "active" ? "paused" : "active" },
                      {
                        onSuccess: () => toast.success(rule.state === "active" ? "已暂停" : "已启用"),
                        onError: (error) => errorToast(`更新失败：${error.message}`),
                      },
                    )
                  }
                  onSavePrompt={(next, onSuccess) =>
                    update.mutate(
                      { id: rule.id, prompt: next },
                      {
                        onSuccess: () => {
                          toast.success("已更新交办说明")
                          onSuccess()
                        },
                        onError: (error) => errorToast(`更新失败：${error.message}`),
                      },
                    )
                  }
                  onDelete={() =>
                    remove.mutate(rule.id, {
                      onSuccess: () => toast.success("已删除文档变化触发"),
                      onError: (error) => errorToast(`删除失败：${error.message}`),
                    })
                  }
                />
              ))}
            </ul>
          ) : !docCC.isLoading && !adding && (
            <p className="rounded-md bg-surface-muted/50 px-3 py-2.5 text-sm text-text-muted">
              还没有绑定文档变化触发。添加后，每次正文有效更新都会按要求交由指定 Stand 跟进。
            </p>
          )}

          {adding ? (
            <form onSubmit={onCreate} className="space-y-2.5 rounded-lg border border-border bg-surface-muted/30 p-3">
              <label className="block space-y-1 text-xs">
                <span className="text-text-secondary">交给哪个 Stand</span>
                <div className="relative">
                  <select
                    name="stand_id"
                    aria-label="交给哪个 Stand"
                    value={selectedStand}
                    onChange={(event) => setStandId(event.target.value)}
                    className={cn(formControlClass, "h-9 w-full cursor-pointer appearance-none pl-3 pr-9 text-sm text-text-primary outline-none")}
                  >
                    {selectableStands.map((stand) => (
                      <option key={stand.id} value={stand.id}>{stand.name}</option>
                    ))}
                  </select>
                  <ChevronDown
                    className="pointer-events-none absolute right-2.5 top-1/2 size-4 -translate-y-1/2 text-text-muted"
                    aria-hidden
                  />
                </div>
              </label>
              <label className="block space-y-1 text-xs">
                <span className="text-text-secondary">变化时要做什么（交办说明）</span>
                <Textarea
                  aria-label="变化时要做什么"
                  rows={2}
                  placeholder="例如：总结这次改动要点并整理待跟进事项"
                  value={prompt}
                  onChange={(event) => setPrompt(event.target.value)}
                />
              </label>
              <p className="text-xs text-text-muted">若文档尚不在该 Stand 的资料范围内，会自动加入其资料列表；默认仅整理汇报，不自动对外发送。</p>
              <div className="flex justify-end gap-1.5">
                <Button type="button" variant="ghost" size="sm" onClick={() => setAdding(false)}>取消</Button>
                <Button type="submit" size="sm" disabled={!selectedStand || create.isPending}>确定</Button>
              </div>
            </form>
          ) : (
            <div className="flex justify-end">
              <Button type="button" size="sm" variant="secondary" disabled={!selectableStands.length} onClick={() => setAdding(true)}>
                <Plus className="size-3.5" aria-hidden />添加 Stand 跟进
              </Button>
            </div>
          )}
        </div>
      </DialogContent>
    </Dialog>
  )
}

function DocCCRow({ rule, standName, status, busy, onToggle, onSavePrompt, onDelete }: {
  rule: CCRule
  standName: string
  status?: DocCCTriggerStatus
  busy: boolean
  onToggle: () => void
  onSavePrompt: (prompt: string, onSuccess: () => void) => void
  onDelete: () => void
}) {
  const [editing, setEditing] = useState(false)
  const [draft, setDraft] = useState(rule.prompt ?? "")
  const active = rule.state === "active"
  return (
    <li className="space-y-2 rounded-lg border border-border px-3 py-2.5 text-sm">
      <div className="flex items-center gap-2">
        <span className="font-medium text-text-primary">{standName}</span>
        <span className={active ? "rounded bg-primary-soft px-1.5 py-0.5 text-xs text-primary" : "rounded bg-surface-muted px-1.5 py-0.5 text-xs text-text-muted"}>
          {active ? "监听中" : "已暂停"}
        </span>
        <div className="ml-auto flex items-center gap-1">
          <Button type="button" variant="ghost" size="icon" className="size-7" disabled={busy}
            title={active ? "暂停" : "启用"} aria-label={active ? `暂停${standName}` : `启用${standName}`} onClick={onToggle}>
            {active ? <Pause className="size-3.5" aria-hidden /> : <Play className="size-3.5" aria-hidden />}
          </Button>
          <Button type="button" variant="ghost" size="icon" className="size-7 text-text-muted hover:text-destructive" disabled={busy}
            title="删除" aria-label={`删除${standName}的文档触发`} onClick={onDelete}>
            <Trash2 className="size-3.5" aria-hidden />
          </Button>
        </div>
      </div>
      {editing ? (
        <form className="space-y-1.5" onSubmit={(event) => { event.preventDefault(); onSavePrompt(draft.trim(), () => setEditing(false)) }}>
          <Textarea aria-label="编辑交办说明" rows={2} autoFocus disabled={busy} value={draft} onChange={(event) => setDraft(event.target.value)} />
          <div className="flex justify-end gap-1">
            <Button type="button" variant="ghost" size="sm" disabled={busy} onClick={() => { setDraft(rule.prompt ?? ""); setEditing(false) }}>取消</Button>
            <Button type="submit" size="sm" disabled={busy}>保存</Button>
          </div>
        </form>
      ) : (
        <button type="button" onClick={() => { setDraft(rule.prompt ?? ""); setEditing(true) }}
          className="-mx-1.5 block w-full cursor-pointer rounded px-1.5 py-0.5 text-left text-xs text-text-secondary hover:bg-surface-muted">
          {rule.prompt?.trim() || "未填写交办说明（点击补充；默认整理变更要点汇报）"}
        </button>
      )}
      {status?.last_error && <p role="alert" className="text-xs text-destructive">{status.last_error}</p>}
      {status?.last_hit_error && <p role="alert" className="text-xs text-destructive">{status.last_hit_error}</p>}
    </li>
  )
}
