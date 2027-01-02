import { useState } from "react"
import { Textarea } from "@/components/ui/input"
import { useStands } from "./api"
import { DelegationSection } from "./CcStand"
import { admissionKind, admissionLabels, admissionOf, ruleKinds, type AdmissionKind, type ConversationRule, type RuleTemplate } from "./conversation-rules"
import { ActionsField, ChoiceChips, HandlerField, OutboundField, TriggerFields } from "./DelegationFields"
import { delegationActions } from "./stands"

// 对话规则里「新来的对话」这一段：建不建立，建出来是什么样。模板和默认规则同一套控件，是完整的一份，
// 不叠加在默认规则上；里面没有执行目标和代码目录。

const kindHints: Record<AdmissionKind, string> = {
  default: "这条规则不管新对话建不建立。",
  skip: "不进对话列表，记在「未自动建立的对话」里。你手动添加不受影响。",
  hold: "消息照常同步，Stand 不会被唤醒，引发建立的那条也不处理；等你点「开始处理」。",
  process: "建好就按下面的写法处理，包括引发建立的那条消息。",
}
const kindOptions = (Object.keys(admissionLabels) as AdmissionKind[]).map(value => ({ value, label: admissionLabels[value] }))

export function RuleAdmissionFields({ name, rule, onChange, onAddNoOutbound }: {
  name: string
  rule: ConversationRule
  onChange: (admission: ConversationRule["admission"]) => void
  /** 边界里一个动作都不允许时，顺手加上不外发约束 */
  onAddNoOutbound: () => void
}) {
  const stands = useStands()
  const kind = admissionKind(rule)
  // 换成不建立再换回来，模板还在；「先不处理」由上面的选项管，不留在「谁发的」里
  const [template, setTemplate] = useState<RuleTemplate>(() => {
    const saved = (rule.admission?.action === "create" && rule.admission.template) || {}
    return saved.senderScope === "none" ? { ...saved, senderScope: undefined } : saved
  })
  const [words, setWords] = useState(template.keywords?.join("，") ?? "")
  const update = (patch: RuleTemplate) => {
    const next = { ...template, ...patch }
    setTemplate(next)
    onChange(admissionOf(kind, next))
  }
  const kinds = ruleKinds(rule.when)
  const mixed = kinds.length > 1
  const allowed = template.allowedActions ?? delegationActions.map(({ value }) => value)
  return (
    <fieldset className="min-w-0 space-y-3">
      <legend className="mb-2 text-xs font-semibold text-text-secondary">新来的对话</legend>
      <ChoiceChips name={`${name}-admission`} label="建不建立" options={kindOptions} value={kind} onChange={next => onChange(admissionOf(next, template))} />
      <p className="text-xs text-text-muted">{kindHints[kind]}</p>
      {(kind === "hold" || kind === "process") && (
        <div role="group" aria-label="建出来的样子" className="space-y-5 rounded-lg bg-surface p-3">
          <p className="text-xs text-text-muted">只是建出来时的样子，建好之后各改各的。自动建立的，委托执行一律先关着，要用到那个对话里打开。</p>
          <DelegationSection step="交给谁">
            <HandlerField name={`${name}-handler`} stands={stands} value={template.standId} onChange={standId => update({ standId })} />
          </DelegationSection>
          <DelegationSection step="触发器">
            <TriggerFields name={`${name}-trigger`} group={kinds.includes("group")} senderless={kind === "hold"}
              value={{ condition: template.condition ?? (mixed ? undefined : kinds[0] === "group" ? "mention" : "all"), senderScope: template.senderScope, reaction: template.reaction, keywords: words }}
              onChange={({ keywords, ...change }) => {
                if (keywords === undefined) return update(change)
                setWords(keywords)
                update({ keywords: keywords.split(/[，,]/).map(word => word.trim()).filter(Boolean) })
              }} />
            {kind === "hold" && <p className="text-xs text-text-muted">先写好，「开始处理」之后才起作用。</p>}
            {mixed && !template.condition && <p className="text-xs text-text-muted">没选时：私聊收到新消息就触发，群聊有人 @ 我时触发。</p>}
          </DelegationSection>
          <DelegationSection step="要求">
            <Textarea aria-label="要求" rows={2} value={template.instruction ?? ""} placeholder="可不填。不填时按 Stand 自己的工作指南办。"
              onChange={event => update({ instruction: event.target.value || undefined })} />
          </DelegationSection>
          <DelegationSection step="边界">
            <ActionsField allowed={allowed} onChange={next => update({ allowedActions: next.length === delegationActions.length ? undefined : next })} />
            {!allowed.length && !rule.effects?.no_outbound && (
              <p className="text-xs text-warning">这只管建出来的时候，之后可能被改掉。要一直只整理，用约束。
                <button type="button" className="ml-1 underline" onClick={onAddNoOutbound}>同时加上不外发</button>
              </p>
            )}
            <OutboundField name={`${name}-send`} value={template.sendPolicy ?? "approval"} onChange={sendPolicy => update({ sendPolicy })} />
            {kind === "process" && (template.sendPolicy ?? "approval") !== "approval" && <p className="text-xs text-warning">新对话一建好就可能直接发出回复，不等你看。</p>}
          </DelegationSection>
        </div>
      )}
    </fieldset>
  )
}
