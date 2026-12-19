import type { SendPolicy } from "@/types/api"
import { SEND_POLICY_OPTIONS, sendPolicyLabel } from "@/lib/labels"
import { Input } from "@/components/ui/input"
import { delegationActions, senderScopeLabels, type ConversationTrigger, type DelegationAction, type SenderScope } from "./stands"

// CC 编辑器里的字段：接管 CC 和叠加 CC 用同一套控件。

/** 横排的单选块：一行几个，选中的高亮；单选框只给读屏和键盘 */
function ChoiceChips<T extends string | undefined>({ name, label, options, value, onChange }: {
  name: string
  label: string
  options: { value: T; label: string }[]
  value: T
  onChange: (value: T) => void
}) {
  return (
    <div className="flex items-start gap-2" role="radiogroup" aria-label={label}>
      <span className="w-14 shrink-0 pt-1.5 text-xs text-text-secondary" aria-hidden>{label}</span>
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

/** 触发器：什么消息、谁发的、触发时贴表情。reactions 是这个平台能贴的表情。 */
export function TriggerFields({ name, group, value, reactions, onChange }: {
  name: string
  group: boolean
  value: Pick<ConversationTrigger, "condition" | "senderScope" | "reaction"> & { keywords: string }
  reactions: string[]
  onChange: (value: Partial<Pick<ConversationTrigger, "condition" | "senderScope" | "reaction">> & { keywords?: string }) => void
}) {
  // 已存的表情不在列表里（换过平台、列表没加载完）也要显示出来
  const reactionOptions = ["", ...reactions, ...(value.reaction && !reactions.includes(value.reaction) ? [value.reaction] : [])]
  const conditions = [
    { value: "all" as const, label: "收到新消息时" },
    // 私聊里没有 @：只有已经这样存着时才显示出来
    ...(group || value.condition === "mention" ? [{ value: "mention" as const, label: "有人 @ 我时" }] : []),
    { value: "keywords" as const, label: "包含关键词时" },
  ]
  return (
    <div className="space-y-3">
      <ChoiceChips name={`${name}-condition`} label="什么消息" options={conditions} value={value.condition}
        onChange={condition => onChange({ condition })} />
      {value.condition === "keywords" && <label className="flex items-center gap-2 text-xs text-text-secondary">
        <span className="w-14 shrink-0">关键词</span>
        <Input value={value.keywords} onChange={event => onChange({ keywords: event.target.value })} placeholder="例如：评审，会议安排" required />
      </label>}
      <ChoiceChips name={`${name}-sender`} label="谁发的" value={value.senderScope ?? "others"}
        // 「暂不触发」只在已经这样设了的 CC 上显示，免得新建时误选
        options={(Object.keys(senderScopeLabels) as SenderScope[]).filter(scope => scope !== "none" || value.senderScope === "none")
          .map(scope => ({ value: scope, label: senderScopeLabels[scope] }))}
        onChange={scope => onChange({ senderScope: scope === "others" ? undefined : scope })} />
      <label className="flex items-center gap-2 text-xs text-text-secondary">
        <span className="w-14 shrink-0">贴表情</span>
        <select aria-label="触发时贴表情" value={value.reaction ?? ""} onChange={event => onChange({ reaction: event.target.value || undefined })}
          className="h-8 rounded-md border border-border bg-surface px-2 text-sm text-text-primary">
          {reactionOptions.map(option => <option key={option} value={option}>{option === "" ? "不贴表情" : option === "random" ? "随机" : option}</option>)}
        </select>
      </label>
    </div>
  )
}
