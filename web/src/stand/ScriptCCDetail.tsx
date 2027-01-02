import { useState } from "react"
import { ChevronDown } from "lucide-react"
import { useDeleteCC, useScriptAction, useScriptCC, useScriptTrial } from "@/api/stands"
import { StandAvatar } from "@/components/stand-avatar"
import { Textarea } from "@/components/ui/input"
import { DelegationSection } from "./CcStand"
import { Button } from "@/components/ui/button"
import type { Subscription } from "@/types/api"
import { useStand } from "./api"
import { ruleToTrigger, scriptStatus, triggerBoundary } from "./cc"
import { BoundaryFields } from "./DelegationFields"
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
  const note = rule.script_status === "pending" ? undefined : rule.script_detail || rule.disabled_reason
  const editable = next && next.action !== "pause"
  const permissions = draft ?? current
  const watching = next?.action === "pause"
  const checking = watching && !rule.unavailable && !rule.next_at && !!note
  const trialResult = trial.variables === version ? trial.data : undefined
  const trialError = trialResult?.status === "blocked" || trialResult?.status === "auth_required"
  const disabled = busy || !version || detail.isError || detail.isFetching || (!!editable && !reviewable)
  return (
    <div className="min-w-0 space-y-3 text-sm [overflow-wrap:anywhere]">
      <DelegationSection step="交给谁">
        <div className="flex min-h-10 items-center gap-2 px-1">
          {stand && <StandAvatar name={stand.name} character={stand.character} placeholder={stand.placeholder} className="size-9" />}
          <span className="min-w-0 flex-1 truncate">{stand?.name ?? "原 Stand 已删除"}</span>
          <span className={rule.script_failures ? "text-xs text-warning" : "text-xs text-text-secondary"}>{scriptStatus(rule)}</span>
        </div>
      </DelegationSection>
      <DelegationSection step="触发器">
        <div className="flow-root">
          {watching && <Button className="float-right ml-2" variant="secondary" size="sm" disabled={disabled || rule.unavailable || checking}
            title="按当前规则检查，命中会唤醒 Stand"
            onClick={() => version && change.mutate({ action: "check", binding_version: version })}>
            {checking || (change.isPending && change.variables.action === "check") ? "检查中…" : "立即检查"}
          </Button>}
          <details className="group">
            <summary className="flex min-h-8 w-fit cursor-pointer list-none flex-wrap items-center gap-x-1 rounded-sm">
              <span>{schedule && scheduleLabel(schedule)}</span>
              <span className="inline-flex items-center gap-0.5 text-primary group-hover:underline">
                检查脚本<ChevronDown aria-hidden className="size-3.5 group-open:rotate-180" />
              </span>
            </summary>
            <div className="clear-both rounded-md bg-surface-muted p-2.5 text-xs">
              <p className="mb-1 text-text-secondary">{script?.language}</p>
              <pre dir="ltr" translate="no" className="max-h-64 overflow-auto whitespace-pre-wrap font-mono leading-relaxed">{script?.code}</pre>
            </div>
          </details>
        </div>
        {!script?.code?.trim() && <p role="alert" className="text-xs text-destructive">未取得完整脚本，无法启动检查。</p>}
        {error && <p role="alert" className="text-xs text-destructive">{error.message}</p>}
        {rule.script_failures ? (
          <p className="rounded-md bg-warning-soft px-2 py-1.5 text-xs text-warning">
            {note} · 连续失败 {rule.script_failures} 次
          </p>
        ) : note && note !== scriptStatus(rule) && <p className="text-xs text-text-secondary">{note}</p>}
        {rule.next_at && <p className="text-xs text-text-secondary">下次检查 {timerTime(rule.next_at, schedule)}</p>}
        {rule.script_diagnostic && <pre className="max-h-48 overflow-auto whitespace-pre-wrap rounded-md bg-surface-muted p-2.5 text-xs">{rule.script_diagnostic}</pre>}
      </DelegationSection>
      <DelegationSection step="要求">
        <Textarea aria-label="要求" readOnly rows={3} className="max-h-64 [field-sizing:content]" value={rule.prompt ?? ""} />
      </DelegationSection>
      <DelegationSection step="边界">
        <fieldset disabled={!editable || busy} className="min-w-0 space-y-2">
          <BoundaryFields value={permissions} scheduled pluginOptions={pluginOptions}
            onChange={patch => setEdit({ ...permissions, ...patch })} />
        </fieldset>
      </DelegationSection>
      {editable && <p className="text-xs leading-relaxed text-text-secondary">试运行和启用都会在本机执行脚本，无沙箱隔离，可访问文件和网络。请先核对脚本。</p>}
      {editable && trialResult && <p role="status" className={`rounded-md px-3 py-2 text-xs ${trialError ? "bg-warning-soft text-warning" : "bg-surface-muted text-text-secondary"}`}>
        {trialError ? "试运行受阻" : "试运行"} · {trialResult.detail} · {trialResult.elapsed_ms} 毫秒
      </p>}
      {editable && trialResult?.diagnostic && <pre className="max-h-48 overflow-auto whitespace-pre-wrap rounded-md bg-surface-muted p-2.5 text-xs">{trialResult.diagnostic}</pre>}
      {editable && trial.variables === version && trial.error && <p role="alert" className="text-xs text-destructive">{trial.error.message}</p>}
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
