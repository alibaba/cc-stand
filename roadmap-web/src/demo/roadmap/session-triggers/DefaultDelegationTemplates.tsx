import { useId, useState } from "react"
import { ChevronRight } from "lucide-react"
import { toast } from "sonner"
import { useConfig, useUpdateConfig } from "@/api/queries"
import { StandAvatar } from "@/components/stand-avatar"
import { Button } from "@/components/ui/button"
import { Textarea } from "@/components/ui/input"
import { Switch } from "@/components/ui/switch"
import { errorToast } from "@/lib/error-toast"
import { cn } from "@/lib/utils"
import type { Config, DefaultSubscriptionRule, SendPolicy } from "@/types/api"
import { DelegationSection } from "./CcStand"
import { ActionsField, OutboundField, TriggerFields, outboundLabel } from "./DelegationFields"
import { conversationTriggerLabel, delegationActions, type TemplateKind, type TemplateRule } from "./stands"
import { useSaveTemplateHandler, useSaveTemplateRule, useStands, useTemplateHandlers, useTemplateRules } from "./api"

// 默认规则 = 新对话的默认 CC：新对话没单独改过的项都跟随这里。和 CC 同一套：交给谁、触发器、要求、边界。
// 先显示摘要，点开再编辑。「自动建立对话」只管建不建；建了交给谁里可以选「先不交给 Stand」（只建立、不处理）。
// 建对话、外发、要求存后端配置（default_subscriptions），交给谁、触发器、允许的动作存路线图数据。

const templates: { kind: TemplateKind; title: string }[] = [
  { kind: "direct", title: "新私聊" },
  { kind: "group_mentions", title: "新群聊" },
]

/** 交给谁：undefined = 新对话自带的 Stand；"none" = 先不交给 Stand */
type Handler = string | undefined

export function DefaultDelegationTemplates() {
  const config = useConfig()
  const handlers = useTemplateHandlers()
  const rules = useTemplateRules()
  if (!config.data) return <p role="status" className="text-sm text-text-muted">{config.isError ? "默认规则加载失败" : "正在加载默认规则…"}</p>
  return (
    <div className="space-y-3">
      {templates.map(template => (
        <TemplateCard key={template.kind} {...template} config={config.data!} handler={handlers[template.kind]} rule={rules[template.kind]}
          saved={config.data!.runtime.default_subscriptions?.[template.kind]} />
      ))}
    </div>
  )
}

function TemplateCard({ kind, title, config, handler, rule, saved }: (typeof templates)[number] & {
  config: Config
  handler: string | undefined
  rule: TemplateRule
  saved?: DefaultSubscriptionRule
}) {
  const [editing, setEditing] = useState(false)
  const stands = useStands()
  const enabled = saved?.enabled ?? true
  const passive = saved?.first_match === "create_passive"
  const handlerName = passive ? "先不交给 Stand" : stands.find(stand => stand.id === handler)?.name ?? "新对话的 Stand"
  const handlerStand = passive ? undefined : stands.find(stand => stand.id === handler)
  const policy = saved?.send_policy ?? "approval"

  if (editing) return <TemplateEditor kind={kind} title={title} config={config} handler={passive ? "none" : handler} rule={rule} saved={saved} onDone={() => setEditing(false)} />
  return (
    <button type="button" onClick={() => setEditing(true)} aria-label={`编辑${title}的默认规则`}
      className="flex w-full min-w-0 items-center gap-3 rounded-xl bg-surface-muted/40 px-4 py-3 text-left hover:bg-surface-muted/70">
      <StandAvatar name={handlerName} character={handlerStand?.character ?? "core"} placeholder={!handlerStand} className={cn("size-9", passive && "opacity-40")} />
      <span className="min-w-0 flex-1">
        <span className="block text-sm font-semibold">{title}</span>
        <span className="block truncate text-xs text-text-secondary">
          {enabled
            ? [handlerName, !passive && conversationTriggerLabel({ condition: rule.condition ?? "all", keywords: rule.keywords ?? [], senderScope: rule.senderScope }), !passive && `外发${outboundLabel(policy)}`].filter(Boolean).join(" · ")
            : "不自动建立对话"}
        </span>
      </span>
      <ChevronRight className="size-4 shrink-0 text-text-muted" aria-hidden />
    </button>
  )
}

function TemplateEditor({ kind, title, config, handler, rule, saved, onDone }: (typeof templates)[number] & {
  config: Config
  handler: Handler
  rule: TemplateRule
  saved?: DefaultSubscriptionRule
  onDone: () => void
}) {
  const id = useId()
  const updateConfig = useUpdateConfig()
  const stands = useStands()
  const saveHandler = useSaveTemplateHandler()
  const saveRule = useSaveTemplateRule()
  const [form, setForm] = useState(() => ({
    enabled: saved?.enabled ?? true,
    sendPolicy: saved?.send_policy ?? "approval" as SendPolicy,
    replyRules: saved?.reply_rules ?? "",
    handler,
    condition: rule.condition ?? "all",
    keywords: (rule.keywords ?? []).join("，"),
    senderScope: rule.senderScope,
    reaction: rule.reaction,
    allowedActions: rule.allowedActions ?? delegationActions.map(({ value }) => value),
  }))
  // 候选：全局与专职 Stand；本对话的 Stand 由首项「新对话的 Stand」代表；最后一项只建对话、不处理
  const candidates = stands.filter(stand => !stand.placeholder)
  const passive = form.handler === "none"

  function save() {
    const current = config.runtime.default_subscriptions
    const next: Config = { ...config, runtime: { ...config.runtime, default_subscriptions: {
      direct: current?.direct ?? { enabled: true, first_match: "create_and_process", send_policy: "approval" },
      group_mentions: current?.group_mentions ?? { enabled: true, first_match: "create_and_process", send_policy: "approval" },
      [kind]: { enabled: form.enabled, first_match: passive ? "create_passive" : "create_and_process", send_policy: form.sendPolicy, reply_rules: form.replyRules.trim() },
    } } }
    saveHandler({ kind, standId: passive ? undefined : form.handler })
    saveRule({ kind, rule: {
      condition: form.condition, keywords: form.keywords.split(/[，,]/).map(item => item.trim()).filter(Boolean),
      senderScope: form.senderScope, reaction: form.reaction, allowedActions: form.allowedActions,
    } })
    updateConfig.mutate(next, {
      onSuccess: () => { toast.success(`${title}的默认规则已保存`); onDone() },
      onError: (error) => errorToast(`${title}的默认规则保存失败：${error.message}`),
    })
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
              value={{ condition: form.condition, senderScope: form.senderScope, reaction: form.reaction, keywords: form.keywords }}
              onChange={change => setForm({ ...form, ...change })} />
          </DelegationSection>
          <DelegationSection step="要求">
            <Textarea aria-label="要求" rows={2} value={form.replyRules} placeholder="可不填。不填时按 Stand 自己的工作指南办。"
              onChange={event => setForm({ ...form, replyRules: event.target.value })} />
          </DelegationSection>
          <DelegationSection step="边界">
            <ActionsField allowed={form.allowedActions} onChange={allowedActions => setForm({ ...form, allowedActions })} />
            <OutboundField name={`${id}-send`} value={form.sendPolicy} onChange={sendPolicy => setForm({ ...form, sendPolicy: sendPolicy ?? "approval" })} />
          </DelegationSection>
        </>}
      </>}
      <div className="flex justify-end gap-2">
        <Button size="sm" variant="ghost" onClick={onDone}>取消</Button>
        <Button size="sm" onClick={save} loading={updateConfig.isPending}>保存</Button>
      </div>
    </section>
  )
}
