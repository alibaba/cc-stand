import { useEffect, useId, useRef, useState } from "react"
import { ChevronDown, ChevronUp, Plus, X } from "lucide-react"
import { toast } from "sonner"
import { useSubscriptions } from "@/api/queries"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Switch } from "@/components/ui/switch"
import { errorToast } from "@/lib/error-toast"
import { formatRelativeTime } from "@/lib/time"
import { cn } from "@/lib/utils"
import { useConversationRules, useRulePreview, useSaveConversationRules } from "./api"
import {
  admissionKind, admissionLabels, effectKinds, effectLabels, missingLabels, ruleKinds, whenLabel, type ConversationRule, type EffectKind, type RuleClause,
} from "./conversation-rules"
import type { RuledConversation, RulePreview } from "./conversation-rules-backend"
import { ChoiceChips } from "./DelegationFields"
import { RuleAdmissionFields } from "./RuleAdmissionFields"
import { dropScriptUi, useRoadmapView } from "./stands"

// 对话规则：一类对话统一怎么办。条件、新对话建不建立、约束和例外在这里改，保存前要先看预览；
// 命中哪些对话由后端判定，这里只显示。规则里没有执行目标和代码目录。

const effectHints: Record<EffectKind, string> = {
  no_outbound: "Stand 照常读消息、整理、记记忆、提醒你，只是发不出去；你自己写的照发。",
  one_shot: "处理完就结束后台进程，上下文留着，下一条消息接着来。适合对话很多、每个都很少有消息的。",
}

const newRule = (): ConversationRule => ({ id: crypto.randomUUID(), name: "", enabled: true, when: { any: [{ kinds: ["group"] }] }, effects: { no_outbound: true } })

/** 属性未知的对话，这条规则怎么算 */
function unknownNote({ effects }: ConversationRule) {
  return [effects?.no_outbound && "先按不外发处理", effects?.one_shot && "先不按不常驻处理"].filter(Boolean).join("，")
}

/** 写了「建立」但默认规则关着：现在看不到这类新对话，规则不起作用 */
function inactiveNote({ when }: ConversationRule, { inactive }: RulePreview) {
  if (!inactive.length) return undefined
  if (inactive.length === ruleKinds(when).length) return "默认规则关着，这条规则现在不会生效。"
  const kind = inactive[0] === "direct" ? "新私聊" : "新群聊"
  return `${kind}的默认规则关着，这条规则现在对${kind}不会生效。`
}

/** 滚到看得见的地方。只滚页面自己的滚动区：scrollIntoView 会连外框一起滚，窄屏上顶栏就没了 */
function reveal(element: HTMLElement | null, center = false) {
  const area = element?.closest<HTMLElement>(".overflow-y-auto")
  if (!element || !area) return
  const { top, bottom, height } = element.getBoundingClientRect()
  const view = area.getBoundingClientRect()
  if (center) area.scrollTop += top - view.top - Math.max(0, (view.height - height) / 2)
  else if (top < view.top || height > view.height) area.scrollTop += top - view.top
  else if (bottom > view.bottom) area.scrollTop += bottom - view.bottom
}

export function ConversationRules() {
  const titleId = useId()
  const rules = useConversationRules()
  const [editing, setEditing] = useState<{ rule: ConversationRule; previewed: boolean; key: number } | null>(null)
  const open = (editor: { rule: ConversationRule; previewed: boolean }) => setEditing(current => ({ ...editor, key: (current?.key ?? 0) + 1 }))
  /** 你自己打开一条，不填就是关掉 */
  const edit = (rule?: ConversationRule) => {
    dropScriptUi("ruleEditor")
    if (rule) open({ rule, previewed: false })
    else setEditing(null)
  }
  // 剧本这一步要求打开编辑器
  const scriptUi = useRoadmapView((state) => state.scriptUi)
  useEffect(() => {
    if (scriptUi?.ruleEditor) open(scriptUi.ruleEditor)
    else if (scriptUi) setEditing(null)
  }, [scriptUi])
  const editor = editing && <RuleEditor key={editing.key} initial={editing} rules={rules} onDone={() => edit()} />
  return (
    <section aria-labelledby={titleId} className="space-y-3 pt-3">
      <header className="flex items-end justify-between gap-3">
        <div className="min-w-0">
          <h2 id={titleId} className="text-sm font-semibold">对话规则</h2>
          <p className="mt-0.5 text-xs text-text-muted">一类对话统一怎么办，私聊也能用。约束改了立即生效，停用后不留痕迹；建不建立只管以后的新对话，从上往下看，第一条符合的说了算。</p>
        </div>
        {!editing && <Button variant="ghost" size="sm" className="shrink-0" onClick={() => edit(newRule())}>
          <Plus className="size-3.5" aria-hidden />新建规则
        </Button>}
      </header>
      {rules.map(rule => rule.id === editing?.rule.id ? editor
        : <RuleCard key={rule.id} rule={rule} rules={rules} onEdit={() => edit(rule)} />)}
      {!rules.some(({ id }) => id === editing?.rule.id) && editor}
      {!rules.length && !editing && <p className="rounded-xl bg-surface-muted/40 px-4 py-3 text-sm text-text-muted">还没有规则。比如：200 人以上的群，只整理、不外发。</p>}
      {rules.some(({ enabled, admission }) => enabled && admission) && <p className="px-4 text-xs text-text-muted">其余的新对话：按上面的默认规则。</p>}
    </section>
  )
}

function RuleCard({ rule, rules, onEdit }: { rule: ConversationRule; rules: ConversationRule[]; onEdit: () => void }) {
  const save = useSaveConversationRules()
  const preview = useRulePreview(rule.enabled ? rule : undefined).data
  const reached = preview?.hit.filter(({ excepted }) => !excepted).length
  const unknown = preview?.unknown.filter(({ excepted }) => !excepted).length
  const admission = admissionKind(rule)
  const created = (useSubscriptions().data as RuledConversation[] | undefined)?.filter(({ created_by_rule }) => created_by_rule?.id === rule.id)
    .sort((a, b) => b.created_by_rule!.at.localeCompare(a.created_by_rule!.at))[0]
  const inactive = preview && inactiveNote(rule, preview)
  const place = rules.indexOf(rule)
  const move = (by: number) => {
    const next = rules.filter(({ id }) => id !== rule.id)
    next.splice(place + by, 0, rule)
    save.mutate(next, { onError: error => errorToast(`先后没有保存：${error.message}`) })
  }
  return (
    <article aria-label={rule.name} className="flex items-center gap-3 rounded-xl bg-surface-muted/40 pr-4 hover:bg-surface-muted/70">
      <button type="button" onClick={onEdit} aria-label={`编辑规则「${rule.name}」`} className={cn("min-w-0 flex-1 px-4 py-3 text-left", !rule.enabled && "opacity-60")}>
        <span className="block truncate text-sm font-semibold">{rule.name}</span>
        <span className="block text-xs text-text-secondary">{[whenLabel(rule.when), rule.admission && `新对话${admissionLabels[admission]}`, ...effectKinds.filter(kind => rule.effects?.[kind]).map(kind => effectLabels[kind])].filter(Boolean).join(" · ")}</span>
        <span className="mt-0.5 block text-xs text-text-muted">
          {!rule.enabled ? "已停用" : preview && [
            rule.effects && `管住 ${reached} 个对话${unknown ? `；${unknown} 个判不了，${unknownNote(rule)}` : ""}`,
            rule.admission && (created ? `最近按它建立：${created.name}，${formatRelativeTime(created.created_by_rule!.at)}` : "只管以后的新对话"),
          ].filter(Boolean).join("；")}
        </span>
        {rule.enabled && inactive && <span className="mt-0.5 block text-xs text-warning">{inactive}</span>}
      </button>
      {rules.length > 1 && (
        <span className="flex shrink-0">
          <Button variant="ghost" size="icon" className="size-7" aria-label={`上移规则「${rule.name}」`} title="上移" disabled={!place || save.isPending} onClick={() => move(-1)}><ChevronUp className="size-3.5" aria-hidden /></Button>
          <Button variant="ghost" size="icon" className="size-7" aria-label={`下移规则「${rule.name}」`} title="下移" disabled={place === rules.length - 1 || save.isPending} onClick={() => move(1)}><ChevronDown className="size-3.5" aria-hidden /></Button>
        </span>
      )}
      <Switch aria-label={`启用规则「${rule.name}」`} checked={rule.enabled} disabled={save.isPending}
        onCheckedChange={enabled => save.mutate(rules.map(item => item.id === rule.id ? { ...item, enabled } : item), { onError: error => errorToast(`规则没有保存：${error.message}`) })} />
    </article>
  )
}

function RuleEditor({ initial, rules, onDone }: { initial: { rule: ConversationRule; previewed: boolean }; rules: ConversationRule[]; onDone: () => void }) {
  const id = useId()
  const section = useRef<HTMLElement>(null)
  const save = useSaveConversationRules()
  const conversations = useSubscriptions().data ?? []
  const [draft, setDraft] = useState(initial.rule)
  const [previewed, setPreviewed] = useState(initial.previewed ? initial.rule : undefined)
  // 去掉一组条件之后，剩下的几组重新渲染，输入框不留上一组的字
  const [removals, setRemovals] = useState(0)
  const preview = useRulePreview(previewed)
  // 看过预览之后又改了条件、建不建立、约束或例外，要重新看；只改名字不用
  const fresh = !!previewed && previewed.when === draft.when && previewed.admission === draft.admission
    && previewed.effects === draft.effects && previewed.except_conversation_ids === draft.except_conversation_ids
  const clauses = draft.when.any
  const excepted = draft.except_conversation_ids ?? []
  const existing = rules.some(rule => rule.id === draft.id)
  useEffect(() => reveal(section.current), [])

  const setClauses = (any: RuleClause[]) => setDraft({ ...draft, when: { any } })
  function setEffect(kind: EffectKind, on: boolean) {
    const { [kind]: _dropped, ...rest } = draft.effects ?? {}
    const effects = on ? { ...rest, [kind]: true } : rest
    // 一项约束都没有时，例外也没有意义
    setDraft(Object.keys(effects).length ? { ...draft, effects } : { ...draft, effects: undefined, except_conversation_ids: undefined })
  }
  /** 在预览里加减例外：改完接着看新的预览 */
  function toggleException(conversationId: string) {
    const ids = excepted.includes(conversationId) ? excepted.filter(item => item !== conversationId) : [...excepted, conversationId]
    const next = { ...draft, except_conversation_ids: ids.length ? ids : undefined }
    setDraft(next)
    setPreviewed(next)
  }
  function write(next: ConversationRule[], done: string) {
    save.mutate(next, {
      onSuccess: () => { toast.success(done); onDone() },
      onError: error => errorToast(`规则没有保存：${error.message}`),
    })
  }

  return (
    <section ref={section} aria-label={existing ? "编辑规则" : "新建规则"} className="space-y-5 rounded-xl bg-surface-muted/40 p-4 sm:p-5">
      <label className="flex items-center gap-2 text-xs text-text-secondary">
        <span className="w-14 shrink-0">名称</span>
        <Input value={draft.name} maxLength={40} placeholder="例如：大群只整理" onChange={event => setDraft({ ...draft, name: event.target.value })} />
      </label>
      <fieldset className="space-y-3">
        <legend className="mb-2 text-xs font-semibold text-text-secondary">哪些对话</legend>
        {clauses.map((clause, index) => (
          <div key={`${removals}-${index}`} role="group" aria-label={`第 ${index + 1} 组条件`} className="space-y-3">
            {index > 0 && <p className="text-xs text-text-muted">或者</p>}
            <ClauseFields name={`${id}-${index}`} clause={clause} onChange={next => setClauses(clauses.map((item, at) => at === index ? next : item))} />
            {clauses.length > 1 && <button type="button" className="text-xs text-text-secondary hover:text-primary" onClick={() => { setClauses(clauses.filter((_, at) => at !== index)); setRemovals(removals + 1) }}>去掉这组条件</button>}
          </div>
        ))}
        <button type="button" className="text-xs text-primary hover:underline" onClick={() => setClauses([...clauses, { kinds: ["group"] }])}>再加一组条件</button>
      </fieldset>
      <RuleAdmissionFields name={id} rule={draft} onChange={admission => setDraft({ ...draft, admission })} onAddNoOutbound={() => setEffect("no_outbound", true)} />
      <fieldset className="space-y-2">
        <legend className="mb-2 text-xs font-semibold text-text-secondary">约束（已有的和以后的都管）</legend>
        {effectKinds.map(kind => (
          <label key={kind} className="flex cursor-pointer items-start gap-2 text-sm">
            <input type="checkbox" className="mt-0.5 size-4 shrink-0 accent-primary" checked={draft.effects?.[kind] ?? false} onChange={event => setEffect(kind, event.target.checked)} />
            <span>{effectLabels[kind]}<span className="block text-xs text-text-muted">{effectHints[kind]}</span></span>
          </label>
        ))}
        {/* 平台不给对方名字的时候，只按名字写的规则会把它算成未知 */}
        {draft.effects?.no_outbound && clauses.some(({ kinds, title_contains }) => title_contains && !(kinds && !kinds.includes("direct"))) && (
          <p className="text-xs text-warning">按名字写、又没限定群聊的规则，会连 Stand 主动联系还没建立对话的人也拦下：对方的名字还不知道。</p>
        )}
      </fieldset>
      {excepted.length > 0 && (
        <div role="group" aria-label="例外" className="flex flex-wrap items-center gap-1.5 text-xs">
          <span className="text-text-secondary">例外</span>
          {excepted.map(conversationId => {
            const name = conversations.find(item => item.id === conversationId)?.name ?? "已经不在的对话"
            return (
              <button key={conversationId} type="button" aria-label={`取消例外：${name}`} onClick={() => toggleException(conversationId)}
                className="flex items-center gap-1 rounded-full bg-surface px-2 py-1 ring-1 ring-border/70 hover:text-primary">{name}<X className="size-3" aria-hidden /></button>
            )
          })}
        </div>
      )}
      {fresh && preview.isError && <p role="alert" className="text-xs text-destructive">{preview.error.message}</p>}
      {fresh && preview.data && <PreviewList rule={draft} preview={preview.data} onToggle={toggleException} opened={initial.previewed} />}
      <div className="flex items-center justify-end gap-2">
        {existing && <Button size="sm" variant="ghost" className="mr-auto" onClick={() => write(rules.filter(rule => rule.id !== draft.id), "规则已删除")}>删除</Button>}
        {!fresh && <span className="text-xs text-text-muted">先看预览，再保存</span>}
        <Button size="sm" variant="ghost" onClick={onDone}>取消</Button>
        <Button size="sm" variant="secondary" disabled={fresh} onClick={() => setPreviewed(draft)}>预览</Button>
        <Button size="sm" loading={save.isPending} disabled={!draft.name.trim() || !fresh || !preview.isSuccess || preview.isPlaceholderData}
          onClick={() => {
            const saved = { ...draft, name: draft.name.trim() }
            write(existing ? rules.map(rule => rule.id === saved.id ? saved : rule) : [...rules, saved], "规则已保存")
          }}>保存</Button>
      </div>
    </section>
  )
}

const kindOptions = [{ value: "all" as const, label: "不限" }, { value: "group" as const, label: "群聊" }, { value: "direct" as const, label: "私聊" }]

/** 一组条件：都满足才算；规则编辑器和「按条件选」共用 */
export function ClauseFields({ name, clause, onChange }: { name: string; clause: RuleClause; onChange: (clause: RuleClause) => void }) {
  const [words, setWords] = useState(clause.title_contains?.join("，") ?? "")
  const kind = clause.kinds?.length === 1 ? clause.kinds[0] : "all"
  const count = (key: "member_count_gte" | "member_count_lte", label: string) => (
    <Input type="number" min={1} aria-label={label} className="w-24" value={clause[key] ?? ""} placeholder="不限"
      onChange={event => onChange({ ...clause, [key]: event.target.value ? Number(event.target.value) : undefined })} />
  )
  return (
    <>
      <ChoiceChips name={`${name}-kind`} label="类型" options={kindOptions} value={kind} onChange={next => onChange({
        ...clause, kinds: next === "all" ? undefined : [next],
        // 人数只对群有意义
        ...(next === "direct" ? { member_count_gte: undefined, member_count_lte: undefined } : {}),
      })} />
      <label className="flex items-center gap-2 text-xs text-text-secondary">
        <span className="w-14 shrink-0">名字含</span>
        <Input value={words} placeholder="不限；几个词用逗号隔开，含一个就算" onChange={event => {
          setWords(event.target.value)
          const parsed = event.target.value.split(/[，,]/).map(word => word.trim()).filter(Boolean)
          onChange({ ...clause, title_contains: parsed.length ? parsed : undefined })
        }} />
      </label>
      {kind !== "direct" && (
        <div className="flex items-center gap-2 text-xs text-text-secondary">
          <span className="w-14 shrink-0">人数</span>{count("member_count_gte", "人数至少")}到{count("member_count_lte", "人数至多")}
        </div>
      )}
      {clause.conversation_ids && <p className="text-xs text-text-muted">只在指定的 {clause.conversation_ids.length} 个对话里算</p>}
    </>
  )
}

/** 预览：约束现在管到哪些已有对话，属性未知、判不了的单独列出；建不建立只管以后的新对话 */
function PreviewList({ rule, preview, onToggle, opened }: {
  rule: ConversationRule
  preview: RulePreview
  onToggle: (conversationId: string) => void
  /** 编辑器一打开就带着预览：直接滚到这里 */
  opened: boolean
}) {
  const { hit, unknown, existing } = preview
  const section = useRef<HTMLElement>(null)
  // 剧本打开时，上面的默认规则和规则列表还在读，等它们排好再滚
  useEffect(() => {
    if (!opened) return reveal(section.current)
    const timer = setTimeout(() => reveal(section.current, true), 400)
    return () => clearTimeout(timer)
  }, [opened])
  const active = (items: { excepted: boolean }[]) => items.filter(({ excepted }) => !excepted).length
  const row = ({ id, name, excepted }: { id: string; name: string; excepted: boolean }, note: string) => (
    <li key={id} className="flex min-h-8 items-center gap-2 text-sm">
      <span className={cn("min-w-0 truncate", excepted && "text-text-muted line-through")}>{name}</span>
      <span className="shrink-0 text-xs text-text-muted">{excepted ? "例外，不受这条规则约束" : note}</span>
      <button type="button" className="ml-auto shrink-0 text-xs text-text-secondary hover:text-primary" onClick={() => onToggle(id)}
        aria-label={`${excepted ? "取消例外" : "设为例外"}：${name}`}>{excepted ? "取消例外" : "设为例外"}</button>
    </li>
  )
  return (
    <section ref={section} aria-label="预览" className="space-y-3 rounded-lg bg-surface p-3">
      {rule.admission && (
        <div role="group" aria-label="以后的新对话" className="space-y-1 text-xs text-text-muted">
          <h3 className="font-semibold text-text-secondary">以后符合条件的新对话：{admissionLabels[admissionKind(rule)]}</h3>
          <p>已有的 {existing} 个对话不受影响，其中 {hit.length} 个符合条件{unknown.length > 0 && `，${unknown.length} 个判不了`}。</p>
          {rule.when.any.some(({ title_contains: words, member_count_gte: min, member_count_lte: max }) => words || min || max) && (
            <p>名字或人数查不到的新对话先不建立，记在「未自动建立的对话」里，下次看到再判。</p>
          )}
          {inactiveNote(rule, preview) && <p className="text-warning">{inactiveNote(rule, preview)}</p>}
        </div>
      )}
      {rule.effects && <div role="group" aria-label="命中的对话">
        <h3 className="text-xs font-semibold text-text-secondary">现在会管住 {active(hit)} 个对话</h3>
        <ul>{hit.map(item => row(item, item.why))}</ul>
      </div>}
      {rule.effects && unknown.length > 0 && (
        <div role="group" aria-label="判不了的对话">
          <h3 className="text-xs font-semibold text-text-secondary">{active(unknown) ? `判不了的 ${active(unknown)} 个，${unknownNote(rule)}` : "判不了的都是例外"}</h3>
          <ul>{unknown.map(item => row(item, item.missing.map(attr => missingLabels[attr]).join("、")))}</ul>
        </div>
      )}
    </section>
  )
}
