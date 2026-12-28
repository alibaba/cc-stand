import { useEffect, useId, useRef, useState } from "react"
import { Plus, X } from "lucide-react"
import { toast } from "sonner"
import { useSubscriptions } from "@/api/queries"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Switch } from "@/components/ui/switch"
import { errorToast } from "@/lib/error-toast"
import { cn } from "@/lib/utils"
import { useConversationRules, useRulePreview, useSaveConversationRules } from "./api"
import { effectKinds, effectLabels, missingLabels, whenLabel, type ConversationRule, type EffectKind, type RuleClause } from "./conversation-rules"
import type { RulePreview } from "./conversation-rules-backend"
import { ChoiceChips } from "./DelegationFields"
import { useRoadmapView } from "./stands"

// 对话规则：一类对话统一怎么办。条件、约束和例外在这里改，保存前要先看预览；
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

export function ConversationRules() {
  const titleId = useId()
  const rules = useConversationRules()
  const [editing, setEditing] = useState<{ rule: ConversationRule; previewed: boolean; key: number } | null>(null)
  const open = (editor: { rule: ConversationRule; previewed: boolean }) => setEditing(current => ({ ...editor, key: (current?.key ?? 0) + 1 }))
  // 剧本这一步要求打开编辑器
  const scriptUi = useRoadmapView((state) => state.scriptUi)
  useEffect(() => {
    if (scriptUi?.ruleEditor) open(scriptUi.ruleEditor)
    else if (scriptUi) setEditing(null)
  }, [scriptUi])
  const editor = editing && <RuleEditor key={editing.key} initial={editing} rules={rules} onDone={() => setEditing(null)} />
  return (
    <section aria-labelledby={titleId} className="space-y-3 pt-3">
      <header className="flex items-end justify-between gap-3">
        <div className="min-w-0">
          <h2 id={titleId} className="text-sm font-semibold">对话规则</h2>
          <p className="mt-0.5 text-xs text-text-muted">给一类对话统一加约束，私聊也能用。改了立即生效，停用后不留痕迹。</p>
        </div>
        {!editing && <Button variant="ghost" size="sm" className="shrink-0" onClick={() => open({ rule: newRule(), previewed: false })}>
          <Plus className="size-3.5" aria-hidden />新建规则
        </Button>}
      </header>
      {rules.map(rule => rule.id === editing?.rule.id ? editor
        : <RuleCard key={rule.id} rule={rule} rules={rules} onEdit={() => open({ rule, previewed: false })} />)}
      {!rules.some(({ id }) => id === editing?.rule.id) && editor}
      {!rules.length && !editing && <p className="rounded-xl bg-surface-muted/40 px-4 py-3 text-sm text-text-muted">还没有规则。比如：200 人以上的群，只整理、不外发。</p>}
    </section>
  )
}

function RuleCard({ rule, rules, onEdit }: { rule: ConversationRule; rules: ConversationRule[]; onEdit: () => void }) {
  const save = useSaveConversationRules()
  const preview = useRulePreview(rule.enabled ? rule : undefined).data
  const reached = preview?.hit.filter(({ excepted }) => !excepted).length
  const unknown = preview?.unknown.filter(({ excepted }) => !excepted).length
  return (
    <article aria-label={rule.name} className="flex items-center gap-3 rounded-xl bg-surface-muted/40 pr-4 hover:bg-surface-muted/70">
      <button type="button" onClick={onEdit} aria-label={`编辑规则「${rule.name}」`} className={cn("min-w-0 flex-1 px-4 py-3 text-left", !rule.enabled && "opacity-60")}>
        <span className="block truncate text-sm font-semibold">{rule.name}</span>
        <span className="block text-xs text-text-secondary">{[whenLabel(rule.when), ...effectKinds.filter(kind => rule.effects?.[kind]).map(kind => effectLabels[kind])].join(" · ")}</span>
        <span className="mt-0.5 block text-xs text-text-muted">
          {!rule.enabled ? "已停用" : preview && `管住 ${reached} 个对话${unknown ? `；${unknown} 个判不了，${unknownNote(rule)}` : ""}`}
        </span>
      </button>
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
  // 看过预览之后又改了条件、约束或例外，要重新看；只改名字不用
  const fresh = !!previewed && previewed.when === draft.when && previewed.effects === draft.effects && previewed.except_conversation_ids === draft.except_conversation_ids
  const clauses = draft.when.any
  const excepted = draft.except_conversation_ids ?? []
  const existing = rules.some(rule => rule.id === draft.id)
  // 新版浏览器的 scrollIntoView 有返回值，不能当成清理函数交出去
  useEffect(() => { section.current?.scrollIntoView?.({ block: "nearest" }) }, [])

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
      <fieldset className="space-y-2">
        <legend className="mb-2 text-xs font-semibold text-text-secondary">怎么约束</legend>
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
      {fresh && preview.data && <PreviewList rule={draft} preview={preview.data} onToggle={toggleException} />}
      <div className="flex items-center justify-end gap-2">
        {existing && <Button size="sm" variant="ghost" className="mr-auto" onClick={() => write(rules.filter(rule => rule.id !== draft.id), "规则已删除")}>删除</Button>}
        {!fresh && <span className="text-xs text-text-muted">先看预览，再保存</span>}
        <Button size="sm" variant="ghost" onClick={onDone}>取消</Button>
        <Button size="sm" variant="secondary" disabled={fresh} onClick={() => setPreviewed(draft)}>预览</Button>
        <Button size="sm" loading={save.isPending} disabled={!draft.name.trim() || !fresh || !preview.isSuccess || preview.isPlaceholderData}
          onClick={() => {
            const saved = { ...draft, name: draft.name.trim() }
            write(existing ? rules.map(rule => rule.id === saved.id ? saved : rule) : [...rules, saved], "规则已保存，立即生效")
          }}>保存</Button>
      </div>
    </section>
  )
}

const kindOptions = [{ value: "all" as const, label: "不限" }, { value: "group" as const, label: "群聊" }, { value: "direct" as const, label: "私聊" }]

/** 一组条件：都满足才算 */
function ClauseFields({ name, clause, onChange }: { name: string; clause: RuleClause; onChange: (clause: RuleClause) => void }) {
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

/** 预览：现在管到哪些已有对话；属性未知、判不了的单独列出 */
function PreviewList({ rule, preview: { hit, unknown }, onToggle }: { rule: ConversationRule; preview: RulePreview; onToggle: (conversationId: string) => void }) {
  const active = (items: { excepted: boolean }[]) => items.filter(({ excepted }) => !excepted).length
  const row = ({ id, name, excepted }: { id: string; name: string; excepted: boolean }, note: string) => (
    <li key={id} className="flex min-h-8 items-center gap-2 text-sm">
      <span className={cn("min-w-0 truncate", excepted && "text-text-muted line-through")}>{name}</span>
      <span className="shrink-0 text-xs text-text-muted">{excepted ? "例外，不受这条规则约束" : note}</span>
      {rule.effects && <button type="button" className="ml-auto shrink-0 text-xs text-text-secondary hover:text-primary" onClick={() => onToggle(id)}
        aria-label={`${excepted ? "取消例外" : "设为例外"}：${name}`}>{excepted ? "取消例外" : "设为例外"}</button>}
    </li>
  )
  return (
    <section aria-label="预览" className="space-y-3 rounded-lg bg-surface p-3">
      <div role="group" aria-label="命中的对话">
        <h3 className="text-xs font-semibold text-text-secondary">现在会管住 {active(hit)} 个对话</h3>
        <ul>{hit.map(item => row(item, item.why))}</ul>
      </div>
      {unknown.length > 0 && (
        <div role="group" aria-label="判不了的对话">
          <h3 className="text-xs font-semibold text-text-secondary">{active(unknown) ? `判不了的 ${active(unknown)} 个，${unknownNote(rule)}` : "判不了的都是例外"}</h3>
          <ul>{unknown.map(item => row(item, item.missing.map(attr => missingLabels[attr]).join("、")))}</ul>
        </div>
      )}
    </section>
  )
}
