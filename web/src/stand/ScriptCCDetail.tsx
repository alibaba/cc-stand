import { useState } from "react"
import { useDeleteCC, useScriptAction, useScriptCC, useScriptTrial } from "@/api/stands"
import { Button } from "@/components/ui/button"
import type { Subscription } from "@/types/api"
import { useStand } from "./api"
import { ruleToTrigger, scriptStatus, scriptTask, triggerBoundary } from "./cc"
import { BoundaryFields, outboundLabel } from "./DelegationFields"
import type { ConversationTrigger } from "./stands"
import { scheduleLabel, timerTime } from "./timer"

const actions = {
  pending: { action: "enable", label: "确认并启用" },
  watching: { action: "pause", label: "暂停检查" },
  paused: { action: "resume", label: "恢复检查" },
  blocked: { action: "resume", label: "恢复检查" },
  auth_required: { action: "resume", label: "恢复检查" },
  succeeded: undefined,
  failed: undefined,
} as const

export function ScriptCCDetail({ id, pluginOptions, subscription, onDone }: {
  id: string
  pluginOptions: { value: string; label: string }[]
  subscription: Subscription
  onDone: () => void
}) {
  const [edit, setEdit] = useState<ConversationTrigger>()
  const detail = useScriptCC(id)
  const rule = detail.data
  const stand = useStand(rule?.stand_id)
  const change = useScriptAction(id)
  const trial = useScriptTrial(id)
  const remove = useDeleteCC()
  if (detail.isPending) return <p role="status" className="text-sm text-text-muted">正在读取脚本…</p>
  if (!rule || rule.id !== id || rule.source.kind !== "script" || rule.source.ref !== subscription.id) {
    return <p role="alert" className="text-sm text-destructive">{detail.error?.message || "这条脚本 CC 已不可用"}</p>
  }

  const script = rule.when?.script
  const schedule = rule.when?.schedule
  const next = rule.script_status && actions[rule.script_status]
  const busy = change.isPending || remove.isPending || trial.isPending
  // 只提交本人查看的版本。后台刷新后不把上一个版本的权限修改带到新规则。
  const version = rule.binding_version
  const current = ruleToTrigger(rule)
  const draft = edit?.raw?.binding_version === version ? edit : undefined
  const boundary = draft && next?.action !== "pause" && triggerBoundary(draft, current)
  const reviewable = script?.language && script.code?.trim() && schedule?.interval_seconds && stand && rule.prompt?.trim()
  const error = change.error || remove.error || detail.error
  const note = rule.script_detail || rule.disabled_reason
  const task = scriptTask(rule)
  const editable = next && next.action !== "pause"
  const permissions = draft ?? current
  const policy = permissions.allowedActions?.length === 0 && !permissions.pluginActions?.length
    ? "未授权外发" : "外发 · " + outboundLabel(permissions.sendPolicy ?? "approval")
  const trialResult = trial.variables === version ? trial.data : undefined
  const trialError = trialResult?.status === "blocked" || trialResult?.status === "auth_required"
  const disabled = busy || !version || detail.isError || detail.isFetching || (!!editable && !reviewable)
  return (
    <div className="min-w-0 space-y-3 text-sm [overflow-wrap:anywhere]">
      <div className="space-y-1.5">
        <div className="flex items-center justify-between gap-2 text-xs">
          <span className="text-text-secondary">{stand?.name ?? "原 Stand 已删除"} · {schedule && scheduleLabel(schedule)}</span>
          <span className={rule.script_failures ? "shrink-0 text-warning" : "shrink-0 text-text-secondary"}>{scriptStatus(rule)}</span>
        </div>
        <p className="font-medium leading-relaxed">{task}</p>
        {rule.script_failures ? (
          <p className="rounded-md bg-warning-soft px-2 py-1.5 text-xs text-warning">
            {note} · 连续失败 {rule.script_failures} 次
          </p>
        ) : note && note !== scriptStatus(rule) && <p className="text-xs text-text-secondary">{note}</p>}
        {rule.next_at && <p className="text-xs text-text-secondary">下次检查 {timerTime(rule.next_at, schedule)}</p>}
        {!!rule.script_failures && !rule.next_at && <p className="text-xs text-text-secondary">正在重新检查</p>}
      </div>
      <div className="divide-y divide-border border-y border-border">
        {task !== rule.prompt?.trim() && <details>
          <summary className="cursor-pointer py-2.5">执行要求</summary>
          <p className="whitespace-pre-wrap pb-3 text-sm leading-relaxed text-text-secondary">{rule.prompt}</p>
        </details>}
        <details>
          <summary className="cursor-pointer py-2.5">执行权限 <span className="float-right text-xs text-text-secondary">{policy}</span></summary>
          <fieldset disabled={!editable || busy} className="min-w-0 space-y-2 pb-3">
            <BoundaryFields value={permissions} pluginOptions={pluginOptions}
              onChange={patch => setEdit({ ...permissions, ...patch })} />
          </fieldset>
        </details>
        <details>
          <summary className="cursor-pointer py-2.5">检查脚本 <span className="float-right text-xs text-text-secondary">{script?.language}</span></summary>
          <pre dir="ltr" translate="no" className="mb-3 max-h-64 overflow-auto whitespace-pre-wrap rounded-md bg-surface-muted p-2.5 font-mono text-xs leading-relaxed">{script?.code}</pre>
        </details>
      </div>
      {!script?.code?.trim() && <p role="alert" className="text-xs text-destructive">未取得完整脚本，无法启动检查。</p>}
      {editable && <p className="text-xs leading-relaxed text-text-secondary">试运行和启用都会在本机执行脚本，无沙箱隔离，可访问文件和网络。请先核对脚本。</p>}
      {editable && trialResult && <p role="status" className={`rounded-md px-3 py-2 text-xs ${trialError ? "bg-warning-soft text-warning" : "bg-surface-muted text-text-secondary"}`}>
        {trialError ? "试运行受阻" : "试运行"} · {trialResult.detail} · {trialResult.elapsed_ms} 毫秒
      </p>}
      {editable && trial.variables === version && trial.error && <p role="alert" className="text-xs text-destructive">{trial.error.message}</p>}
      {error && <p role="alert" className="text-xs text-destructive">{error.message}</p>}
      <div className="flex flex-wrap items-center gap-2">
        <Button className="mr-auto" variant="ghost" size="sm" disabled={busy} onClick={() => remove.mutate(id, { onSuccess: onDone })}>删除</Button>
        {editable && <Button variant="secondary" size="sm" disabled={disabled}
          onClick={() => version && trial.mutate(version)}>
          {trial.isPending ? "检查中…" : trialResult ? "重新试运行" : "试运行"}
        </Button>}
        {next && <Button size="sm"
          disabled={disabled}
          onClick={() => version && change.mutate({
            action: next.action, binding_version: version,
            ...(boundary ? { boundary } : {}),
          }, { onSuccess: onDone })}>
          {next.label}
        </Button>}
      </div>
    </div>
  )
}
