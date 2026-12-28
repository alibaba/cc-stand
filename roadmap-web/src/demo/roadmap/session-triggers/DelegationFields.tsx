import type { SendPolicy } from "@/types/api"
import { SEND_POLICY_OPTIONS, sendPolicyLabel } from "@/lib/labels"
import { StandAvatar } from "@/components/stand-avatar"
import { Input } from "@/components/ui/input"
import { cn } from "@/lib/utils"
import { delegationActions, senderScopeLabels, type ConversationTrigger, type DelegationAction, type SenderScope, type Stand } from "./stands"

// CC 编辑器里的共享字段：对话 CC、默认 CC、默认规则与对话规则用同一套控件。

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

/** 新对话交给谁：undefined 是新对话自带的 Stand，"none" 是先不交给 Stand */
export type NewConversationHandler = string | undefined

/** 新对话交给谁：默认规则与对话规则的模板共用。allowNone 时多一项「先不交给 Stand」 */
export function HandlerField({ name, stands, value, onChange, allowNone = false }: {
  name: string
  stands: Stand[]
  value: NewConversationHandler
  onChange: (value: NewConversationHandler) => void
  allowNone?: boolean
}) {
  // 候选：全局与专职 Stand；本对话的 Stand 由首项「新对话的 Stand」代表
  const options = [
    { id: undefined as NewConversationHandler, name: "新对话的 Stand", character: "core" as const, hint: "每个新对话自带一个，未命名，只服务这个对话", placeholder: true },
    ...stands.filter(stand => !stand.placeholder).map(stand => ({ id: stand.id as NewConversationHandler, name: stand.name, character: stand.character, hint: "", placeholder: false })),
    ...(allowNone ? [{ id: "none" as NewConversationHandler, name: "先不交给 Stand", character: "core" as const, hint: "只建立对话，不处理", placeholder: true }] : []),
  ]
  return (
    <div className="space-y-0.5">
      {options.map(option => (
        <label key={option.id ?? "conversation"} className="flex min-h-10 cursor-pointer items-center gap-2 rounded-md px-1 hover:bg-surface-muted">
          <StandAvatar name={option.name} character={option.character} placeholder={option.placeholder} className={cn("size-8", option.id === "none" && "opacity-40")} />
          <span className="min-w-0 flex-1 truncate text-sm">{option.name}{option.hint && <span className="ml-1.5 text-xs text-text-muted">{option.hint}</span>}</span>
          <input type="radio" name={name} className="size-4 accent-primary" checked={value === option.id} onChange={() => onChange(option.id)} />
        </label>
      ))}
    </div>
  )
}

/** 边界 · 允许的动作：都不勾时 Stand 只整理信息、不对外行动。 */
export function ActionsField({ allowed, onChange }: { allowed: DelegationAction[]; onChange: (allowed: DelegationAction[]) => void }) {
  return (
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
  )
}

// 路线图里的外发文案，不带补充说明；生产设置页仍用 SEND_POLICY_OPTIONS 原文
const outboundLabels: Partial<Record<SendPolicy, string>> = { auto: "替我决定", always: "一概放行" }

export function outboundLabel(policy: SendPolicy) {
  return outboundLabels[policy] ?? sendPolicyLabel(policy)
}

/** 边界 · 外发前：四档；followLabel 存在时提供「跟随上一层」选项，值为 undefined。 */
export function OutboundField({ name, value, onChange, followLabel }: {
  name: string
  value: SendPolicy | undefined
  onChange: (value: SendPolicy | undefined) => void
  followLabel?: string
}) {
  const options = [...(followLabel ? [{ value: undefined, label: followLabel }] : []),
    ...SEND_POLICY_OPTIONS.map(option => ({ value: option.value, label: outboundLabel(option.value) }))]
  return <ChoiceChips name={name} label="外发" options={options} value={value} onChange={onChange} />
}

const reactionOptions = [
  { value: "", label: "不贴表情" },
  { value: "👀", label: "👀 看到了" },
  { value: "👍", label: "👍 收到" },
  { value: "✅", label: "✅ 处理中" },
]

/** 触发器：CC 规则与本对话的 Stand 共用——什么消息、谁发的、触发时贴表情。 */
export function TriggerFields({ name, group, value, onChange, senderless = false }: {
  name: string
  group: boolean
  /** condition 不填：还没选，按出厂的来 */
  value: Partial<Pick<ConversationTrigger, "condition" | "senderScope" | "reaction">> & { keywords: string }
  /** 先不处理时不问谁发的 */
  senderless?: boolean
  onChange: (value: Partial<Pick<ConversationTrigger, "condition" | "senderScope" | "reaction">> & { keywords?: string }) => void
}) {
  const conditions = [
    { value: "all" as const, label: "收到新消息时" },
    ...(group ? [{ value: "mention" as const, label: "有人 @ 我时" }] : []),
    { value: "keywords" as const, label: "包含关键词时" },
  ]
  return (
    <div className="space-y-3">
      <ChoiceChips<ConversationTrigger["condition"] | undefined> name={`${name}-condition`} label="什么消息" options={conditions} value={value.condition}
        onChange={condition => onChange({ condition })} />
      {value.condition === "keywords" && <label className="flex items-center gap-2 text-xs text-text-secondary">
        <span className="w-14 shrink-0">关键词</span>
        <Input value={value.keywords} onChange={event => onChange({ keywords: event.target.value })} placeholder="例如：评审，会议安排" required />
      </label>}
      {!senderless && <ChoiceChips name={`${name}-sender`} label="谁发的" value={value.senderScope ?? "others"}
        options={(Object.keys(senderScopeLabels) as SenderScope[]).filter(scope => scope !== "none" || value.senderScope === "none")
          .map(scope => ({ value: scope, label: senderScopeLabels[scope] }))}
        onChange={scope => onChange({ senderScope: scope === "others" ? undefined : scope })} />}
      <label className="flex items-center gap-2 text-xs text-text-secondary">
        <span className="w-14 shrink-0">贴表情</span>
        <select aria-label="触发时贴表情" value={value.reaction ?? ""} onChange={event => onChange({ reaction: event.target.value || undefined })}
          className="h-8 rounded-md border border-border bg-surface px-2 text-sm text-text-primary">
          {reactionOptions.map(option => <option key={option.value} value={option.value}>{option.label}</option>)}
        </select>
      </label>
    </div>
  )
}
