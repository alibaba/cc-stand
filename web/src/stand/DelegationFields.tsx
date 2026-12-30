import { useId } from "react"
import { useConfig } from "@/api/queries"
import { hasSmartMatcher } from "./cc"
import type { SendPolicy } from "@/types/api"
import { SEND_POLICY_OPTIONS, sendPolicyLabel } from "@/lib/labels"
import { Input, Textarea } from "@/components/ui/input"
import { delegationActions, senderScopeLabels, type ConversationTrigger, type DelegationAction, type SenderScope } from "./stands"

// CC 编辑器里的字段：接管 CC 和叠加 CC 用同一套控件。

/** 横排的单选块：一行几个，选中的高亮；单选框只给读屏和键盘 */
export function ChoiceChips<T extends string | undefined>({ name, label, options, value, onChange }: {
  name: string
  label: string
  options: { value: T; label: string }[]
  value: T
  onChange: (value: T) => void
}) {
  return (
    <div className="flex items-start gap-2" role="radiogroup" aria-label={label}>
      <span className={label === "规则条件" ? "sr-only" : "w-14 shrink-0 pt-1.5 text-xs text-text-secondary"} aria-hidden>{label}</span>
      <div className="flex min-w-0 flex-1 flex-wrap gap-1.5">
        {options.map(option => (
          <label key={option.value ?? "default"} className="flex min-h-8 cursor-pointer items-center rounded-md px-2.5 text-sm ring-1 ring-border/70 hover:bg-surface-muted has-[:checked]:bg-primary-soft has-[:checked]:text-primary has-[:checked]:ring-primary/40 has-[:focus-visible]:outline-2 has-[:focus-visible]:outline-primary">
            <input type="radio" name={name} className="sr-only" checked={value === option.value} onChange={() => onChange(option.value)} />
            {option.label}
          </label>
        ))}
      </div>
    </div>
  )
}

/** 边界 · 允许的动作：都不勾时 Stand 只整理信息、不对外行动。 */
export function ActionsField({
  allowed,
  onChange,
  pluginOptions,
  selectedPluginActions,
  onPluginActionsChange,
}: {
  allowed: DelegationAction[]
  onChange: (allowed: DelegationAction[]) => void
  pluginOptions?: { value: string; label: string }[]
  selectedPluginActions?: string[]
  onPluginActionsChange?: (next: string[]) => void
}) {
  const selectedPlugins = selectedPluginActions ?? []
  return (
    <div className="space-y-2">
      <div className="flex items-start gap-2">
        <span className="w-14 shrink-0 pt-2 text-xs text-text-secondary" aria-hidden>动作</span>
        <div role="group" aria-label="允许的动作" className="flex flex-wrap gap-x-4">
          {delegationActions.map(({ value, label }) => (
            <label key={value} className="flex min-h-9 items-center gap-1.5 text-sm">
              <input type="checkbox" className="size-4 accent-primary" checked={allowed.includes(value)}
                onChange={event => onChange(event.target.checked ? [...allowed, value] : allowed.filter(item => item !== value))} />
              {label}
            </label>
          ))}
        </div>
      </div>
      {pluginOptions && pluginOptions.length > 0 && onPluginActionsChange && (
        <div className="flex items-start gap-2">
          <span className="w-14 shrink-0 pt-2 text-xs text-text-secondary" aria-hidden>插件动作</span>
          <div role="group" aria-label="允许的插件动作" className="flex flex-wrap gap-x-3 gap-y-1">
            {pluginOptions.map(({ value, label }) => (
              <label key={value} className="flex min-h-8 cursor-pointer items-center gap-1.5 text-xs text-text-secondary">
                <input
                  type="checkbox"
                  className="size-3.5 accent-primary"
                  checked={selectedPlugins.includes(value)}
                  onChange={event =>
                    onPluginActionsChange(
                      event.target.checked
                        ? [...selectedPlugins, value]
                        : selectedPlugins.filter(item => item !== value),
                    )
                  }
                />
                {label}
              </label>
            ))}
          </div>
        </div>
      )}
    </div>
  )
}

// CC 里的外发文案，不带补充说明；设置页仍用 SEND_POLICY_OPTIONS 原文
const outboundLabels: Partial<Record<SendPolicy, string>> = { auto: "替我决定", always: "一概放行" }

export function outboundLabel(policy: SendPolicy) {
  return outboundLabels[policy] ?? sendPolicyLabel(policy)
}

/** 边界 · 外发前：三档，发送策略只在 CC 上，没设过的按请求批准。 */
export function OutboundField({ name, value, onChange }: {
  name: string
  value: SendPolicy | undefined
  onChange: (value: SendPolicy) => void
}) {
  const options = SEND_POLICY_OPTIONS.map(option => ({ value: option.value, label: outboundLabel(option.value) }))
  return <ChoiceChips name={name} label="外发" options={options} value={value ?? "approval"} onChange={onChange} />
}

type BoundaryDraft = Pick<ConversationTrigger, "allowedActions" | "pluginActions" | "sendPolicy">

export function BoundaryFields({ value, scheduled, pluginOptions, onChange }: {
  value: BoundaryDraft
  scheduled: boolean
  pluginOptions: { value: string; label: string }[]
  onChange: (change: BoundaryDraft) => void
}) {
  const name = useId()
  // 消息 CC 只显示和保存显式勾选的插件。定时和脚本 CC 在未限制时列出全部可用动作。
  const allowed = value.allowedActions ?? delegationActions.map(action => action.value)
  const plugins = value.pluginActions ?? (scheduled && value.allowedActions == null ? pluginOptions.map(option => option.value) : [])
  function changeActions(allowedActions: DelegationAction[], pluginActions: string[]) {
    if (!scheduled && !pluginActions.length) {
      onChange({ allowedActions: allowedActions.length === delegationActions.length ? undefined : allowedActions, pluginActions: undefined })
    } else {
      onChange({ allowedActions, pluginActions })
    }
  }
  return <>
    <ActionsField
      allowed={allowed}
      onChange={allowedActions => changeActions(allowedActions, plugins)}
      pluginOptions={pluginOptions}
      selectedPluginActions={plugins}
      onPluginActionsChange={pluginActions => changeActions(allowed, pluginActions)}
    />
    <OutboundField name={name} value={value.sendPolicy} onChange={sendPolicy => onChange({ sendPolicy })} />
  </>
}

type TriggerForm = Pick<ConversationTrigger, "condition" | "senderScope" | "reaction" | "ruleEnabled" | "smartEnabled" | "description"> & { keywords: string }

export function triggerError(value: TriggerForm) {
  if (value.ruleEnabled === false && !value.smartEnabled) return "请至少选择一种匹配方式"
  if (value.ruleEnabled !== false && value.condition === "keywords" && !value.keywords.split(/[,，、\n]/).some(word => word.trim())) return "请填写关键词"
  if (value.smartEnabled && !value.description?.trim()) return "请填写触发描述"
  return ""
}

function SmartMatchHint({ rules }: { rules: boolean }) {
  const { data } = useConfig()
  if (data && !hasSmartMatcher(data)) {
    return <p role="alert" className="text-xs text-destructive">当前 Agent 不支持语义匹配，请在「全局设置 → Agent」中更换。</p>
  }
  return rules ? <p className="text-xs text-text-secondary">规则未命中时，再由 AI 判断。</p> : null
}

export function TriggerFields({ name, group, value, reactions, onChange }: {
  name: string
  group: boolean
  value: TriggerForm
  reactions?: string[]
  onChange: (value: Partial<TriggerForm>) => void
}) {
  // 已存的表情不在列表里（换过平台、列表没加载完）也要显示出来
  const reactionOptions = reactions && ["", ...reactions, ...(value.reaction && !reactions.includes(value.reaction) ? [value.reaction] : [])]
  const conditions = [
    { value: "all" as const, label: "收到新消息时" },
    // 私聊里没有 @：只有已经这样存着时才显示出来
    ...(group || value.condition === "mention" ? [{ value: "mention" as const, label: "有人 @ 我时" }] : []),
    { value: "keywords" as const, label: "包含关键词时" },
  ]
  const rules = value.ruleEnabled !== false
  const all = rules && value.condition === "all"
  const error = triggerError(value)
  return (
    <div className="space-y-3">
      <ChoiceChips name={`${name}-sender`} label="发送人" value={value.senderScope ?? "others"}
        options={(Object.keys(senderScopeLabels) as SenderScope[]).filter(scope => scope !== "none" || value.senderScope === "none")
          .map(scope => ({ value: scope, label: senderScopeLabels[scope] }))}
        onChange={scope => onChange({ senderScope: scope === "others" ? undefined : scope })} />
      <fieldset className="min-w-0 space-y-3">
        <legend className="mb-2 text-xs text-text-secondary">匹配方式</legend>
        <label className="flex cursor-pointer items-center gap-2 text-sm font-medium">
          <input type="checkbox" className="size-4 accent-primary" checked={rules}
            onChange={e => onChange({ ruleEnabled: e.target.checked,
              condition: e.target.checked && value.smartEnabled && value.condition === "all" ? (group ? "mention" : "keywords") : value.condition })} />
          规则匹配
        </label>
        {rules && <div className="space-y-2 pl-6">
          <ChoiceChips name={`${name}-condition`} label="规则条件" options={conditions} value={value.condition}
            onChange={condition => onChange({ condition, ...(condition === "all" ? { smartEnabled: false } : {}) })} />
          {value.condition === "keywords" && <label className="flex items-center gap-2 text-xs text-text-secondary">
            <span className="shrink-0">关键词</span>
            <Input value={value.keywords} onChange={event => onChange({ keywords: event.target.value })} placeholder="例如：评审，会议安排" required />
          </label>}
        </div>}
        <div className="space-y-2">
          <label className="flex cursor-pointer items-center gap-2 text-sm font-medium has-[:disabled]:cursor-not-allowed has-[:disabled]:opacity-50">
            <input type="checkbox" className="size-4 accent-primary" checked={!!value.smartEnabled} disabled={all}
              onChange={e => onChange({ smartEnabled: e.target.checked })} />
            语义匹配
          </label>
          {all && <p className="pl-6 text-xs text-text-muted">「收到新消息时」已覆盖全部消息。取消规则匹配或改选条件后可启用。</p>}
          {value.smartEnabled && <div className="space-y-1.5 pl-6">
            <Textarea rows={3} required maxLength={500} aria-label="触发描述" placeholder="描述哪些消息需要这个 Stand 处理" value={value.description ?? ""}
              onChange={event => onChange({ description: event.target.value })} />
            <SmartMatchHint rules={rules} />
          </div>}
        </div>
        {error && <p role="alert" className="text-xs text-destructive">{error}</p>}
      </fieldset>
      {reactionOptions && <label className="flex items-center gap-2 text-xs text-text-secondary">
        <span className="shrink-0">触发后贴表情</span>
        <select aria-label="触发后贴表情" value={value.reaction ?? ""} onChange={event => onChange({ reaction: event.target.value || undefined })}
          className="h-8 rounded-md border border-border bg-surface px-2 text-sm text-text-primary">
          {reactionOptions.map(option => <option key={option} value={option}>{option === "" ? "不贴表情" : option === "random" ? "随机" : option}</option>)}
        </select>
      </label>}
    </div>
  )
}
