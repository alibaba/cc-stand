import { useId, useState } from "react"
import { ChevronRight } from "lucide-react"
import { toast } from "sonner"
import { useCCDefaults, type CCDefaultKind } from "@/api/stands"
import { useReactionEmojis } from "@/api/queries"
import { StandAvatar } from "@/components/stand-avatar"
import { Button } from "@/components/ui/button"
import { Textarea } from "@/components/ui/input"
import { Switch } from "@/components/ui/switch"
import { cn } from "@/lib/utils"
import { DelegationSection } from "./CcStand"
import { ActionsField, OutboundField, TriggerFields, triggerError, outboundLabel } from "./DelegationFields"
import { conversationTriggerLabel, delegationActions, isNamedStand } from "./stands"
import { useDefaultRules, useSaveDefaultRule, useStands, type DefaultRule } from "./api"

// 默认规则 = 新对话的默认 CC：新对话建立时照着它建接管 CC。和 CC 同一套：交给谁、触发器、要求、边界。
// 先显示摘要，点开再编辑。「自动建立对话」只管建不建；建了交给谁里可以选「先不交给 Stand」（只建立、不处理）。

const templates: { kind: CCDefaultKind; title: string }[] = [
  { kind: "direct", title: "新私聊" },
  { kind: "group_mentions", title: "新群聊" },
]

/** 先不交给 Stand：对话照样建立，触发器设为暂不触发 */
const isPassive = (rule: DefaultRule) => rule.senderScope === "none"

export function DefaultDelegationTemplates() {
  const defaults = useCCDefaults()
  const rules = useDefaultRules()
  if (!rules) return <p role="status" className="text-sm text-text-muted">{defaults.isError ? "默认规则加载失败" : "正在加载默认规则…"}</p>
  return (
    <div className="space-y-3">
      {templates.map(template => <TemplateCard key={template.kind} {...template} rule={rules[template.kind]!} />)}
    </div>
  )
}

function TemplateCard({ kind, title, rule }: (typeof templates)[number] & { rule: DefaultRule }) {
  const [editing, setEditing] = useState(false)
  const stands = useStands()
  const passive = isPassive(rule)
  const handlerStand = passive ? undefined : stands.find(stand => stand.id === rule.standIds[0])
  const handlerName = passive ? "先不交给 Stand" : handlerStand?.name ?? (rule.standIds[0] ? "已经不在的 Stand" : "新对话的 Stand")

  if (editing) return <TemplateEditor kind={kind} title={title} rule={rule} onDone={() => setEditing(false)} />
  return (
    <button type="button" onClick={() => setEditing(true)} aria-label={`编辑${title}的默认规则`}
      className="flex w-full min-w-0 items-center gap-3 rounded-xl bg-surface-muted/40 px-4 py-3 text-left hover:bg-surface-muted/70">
      <StandAvatar name={handlerName} character={handlerStand?.character ?? "core"} placeholder={!handlerStand} className={cn("size-9", passive && "opacity-40")} />
      <span className="min-w-0 flex-1">
        <span className="block text-sm font-semibold">{title}</span>
        <span className="block truncate text-xs text-text-secondary">
          {rule.enabled
            ? [handlerName, !passive && conversationTriggerLabel(rule), !passive && `外发${outboundLabel(rule.sendPolicy ?? "approval")}`].filter(Boolean).join(" · ")
            : "不自动建立对话"}
        </span>
      </span>
      <ChevronRight className="size-4 shrink-0 text-text-muted" aria-hidden />
    </button>
  )
}

/** 交给谁：undefined = 新对话自己的 Stand；"none" = 先不交给 Stand */
type Handler = string | undefined

function TemplateEditor({ kind, title, rule, onDone }: (typeof templates)[number] & { rule: DefaultRule; onDone: () => void }) {
  const id = useId()
  const stands = useStands()
  const saveRule = useSaveDefaultRule()
  const reactions = useReactionEmojis().data
  const [form, setForm] = useState(() => ({
    enabled: rule.enabled,
    handler: (isPassive(rule) ? "none" : rule.standIds[0]) as Handler,
    condition: rule.condition,
    ruleEnabled: rule.ruleEnabled, smartEnabled: rule.smartEnabled, description: rule.description,
    keywords: rule.keywords.join("，"),
    // 选了「先不交给 Stand」再选回来时，回到「他人」
    senderScope: isPassive(rule) ? undefined : rule.senderScope,
    reaction: rule.reaction,
    instruction: rule.instruction ?? "",
    allowedActions: rule.allowedActions ?? delegationActions.map(({ value }) => value),
    sendPolicy: rule.sendPolicy,
  }))
  // 候选：全局与专职 Stand；新对话自己的 Stand 由首项代表；最后一项只建对话、不处理
  const candidates = stands.filter(stand => stand.global || isNamedStand(stand))
  const passive = form.handler === "none"
  const words = form.keywords.split(/[，,、\n]/).map(item => item.trim()).filter(Boolean)
  // 触发器收起来的时候（不自动建立、先不交给 Stand）不校验它，也不改它
  const triggerHidden = !form.enabled || passive
  const canSave = triggerHidden || !triggerError(form)

  function save() {
    const done = { onSuccess: () => { toast.success(`${title}的默认规则已保存`); onDone() } }
    // 只关掉自动建立：别的都照存着的来
    if (!form.enabled) return saveRule({ kind, rule: { ...rule, enabled: false } }, done)
    saveRule({ kind, rule: {
      enabled: form.enabled,
      // 先不交给 Stand 时记着原来交给谁，选回来还在
      standIds: passive ? rule.standIds : form.handler ? [form.handler] : [],
      condition: passive ? rule.condition : form.condition,
      ruleEnabled: passive ? rule.ruleEnabled : form.ruleEnabled,
      smartEnabled: passive ? rule.smartEnabled : form.smartEnabled,
      description: passive ? rule.description : form.description,
      keywords: passive ? rule.keywords : form.ruleEnabled !== false && form.condition === "keywords" ? words : [],
      senderScope: passive ? "none" : form.senderScope,
      reaction: form.reaction,
      instruction: form.instruction.trim() || undefined,
      allowedActions: form.allowedActions.length === delegationActions.length ? undefined : form.allowedActions,
      sendPolicy: form.sendPolicy,
    } }, done)
  }

  return (
    <section aria-labelledby={`${id}-title`} className="space-y-5 rounded-xl bg-surface-muted/40 p-4 sm:p-5">
      <header className="flex items-center justify-between gap-3">
        <h3 id={`${id}-title`} className="text-sm font-semibold">{title}</h3>
        {/* 只管建不建对话 */}
        <label className="flex shrink-0 items-center gap-1.5 text-xs text-text-secondary">
          <Switch checked={form.enabled} onCheckedChange={enabled => setForm({ ...form, enabled })} />
          自动建立对话
        </label>
      </header>
      {form.enabled && <>
        <DelegationSection step="交给谁">
          <div className="space-y-0.5">
            {[{ id: undefined as Handler, name: "新对话的 Stand", character: "core" as const, hint: "每个新对话自带一个，未命名，只服务这个对话", placeholder: true },
              ...candidates.map(stand => ({ id: stand.id as Handler, name: stand.name, character: stand.character, hint: "", placeholder: false })),
              { id: "none" as Handler, name: "先不交给 Stand", character: "core" as const, hint: "只建立对话，不处理", placeholder: true }].map(option => (
              <label key={option.id ?? "conversation"} className="flex min-h-10 cursor-pointer items-center gap-2 rounded-md px-1 hover:bg-surface-muted">
                <StandAvatar name={option.name} character={option.character} placeholder={option.placeholder} className={cn("size-8", option.id === "none" && "opacity-40")} />
                <span className="min-w-0 flex-1 truncate text-sm">{option.name}{option.hint && <span className="ml-1.5 text-xs text-text-muted">{option.hint}</span>}</span>
                <input type="radio" name={`${id}-handler`} className="size-4 accent-primary" checked={form.handler === option.id}
                  onChange={() => setForm({ ...form, handler: option.id })} />
              </label>
            ))}
          </div>
        </DelegationSection>
        {!passive && <>
          <DelegationSection step="触发器">
            <TriggerFields name={`${id}-trigger`} group={kind === "group_mentions"}
              reactions={reactions ? [reactions.random_value, ...reactions.emojis] : []}
              value={form}
              onChange={change => setForm({ ...form, ...change })} />
          </DelegationSection>
          <DelegationSection step="要求">
            <Textarea aria-label="要求" rows={2} value={form.instruction} placeholder="可不填。不填时按 Stand 自己的工作指南办。"
              onChange={event => setForm({ ...form, instruction: event.target.value })} />
          </DelegationSection>
          <DelegationSection step="边界">
            <ActionsField allowed={form.allowedActions} onChange={allowedActions => setForm({ ...form, allowedActions })} />
            <OutboundField name={`${id}-send`} value={form.sendPolicy} onChange={sendPolicy => setForm({ ...form, sendPolicy })} />
          </DelegationSection>
        </>}
      </>}
      <div className="flex justify-end gap-2">
        <Button size="sm" variant="ghost" onClick={onDone}>取消</Button>
        <Button size="sm" onClick={save} disabled={!canSave}>保存</Button>
      </div>
    </section>
  )
}
