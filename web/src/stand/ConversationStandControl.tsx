import { useEffect, useId, useLayoutEffect, useRef, useState, useSyncExternalStore, type MutableRefObject } from "react"
import { ArrowLeft, ChevronRight, LoaderCircle, Plus, Settings2, X } from "lucide-react"
import { toast } from "sonner"
import { Link } from "@tanstack/react-router"
import { StandAvatar } from "@/components/stand-avatar"
import { Dialog, DialogContent, DialogTitle } from "@/components/ui/dialog"
import { Button } from "@/components/ui/button"
import { Textarea } from "@/components/ui/input"
import { Switch } from "@/components/ui/switch"
import type { Subscription } from "@/types/api"
import { isIMEComposing } from "@/lib/ime"
import { cn } from "@/lib/utils"
import { useReactionEmojis } from "@/api/queries"
import { newCCId, useCCList, type CCRule } from "@/api/stands"
import { formatTime } from "@/lib/time"
import { useAppStore } from "@/stores/app-store"
import { ScriptCCDetail } from "./ScriptCCDetail"
import { TimerFields, useTimerPreview } from "./TimerFields"
import { timerDraft, timerTime, type TimerDraft } from "./timer"
import { BoundaryFields, ChoiceChips, outboundLabel, TriggerFields, triggerError } from "./DelegationFields"
import { usePendingActivityCount } from "./activity"
import type { ConversationSideTab } from "./ConversationSidePanel"
import { DelegationLeading, DelegationRow, DelegationSection, delegationMeta, delegationStatus } from "./CcStand"
import { AggregationProgress, RouteElapsed } from "./ConversationProgress"
import { NewStandDialog } from "./NewStandDialog"
import { PlaceholderStandBanner } from "./PlaceholderStandBanner"
import { useReassign } from "./ReassignDialog"
import { conversationTriggerLabel, isNamedStand, type ConversationTrigger } from "./stands"
import { pluginCCActionId } from "./plugins"
import { useConversationStand, usePauseConversation, usePlugins, useRemoveCcRule, useSaveCcRule, useStandRounds, useStands } from "./api"

const widePanelQuery = "(min-width: 64rem)"

function subscribeToPanelWidth(onChange: () => void) {
  const media = window.matchMedia?.(widePanelQuery)
  media?.addEventListener("change", onChange)
  return () => media?.removeEventListener("change", onChange)
}

function isWidePanel() {
  return window.matchMedia?.(widePanelQuery).matches ?? true
}

function isRouting(rule: ConversationTrigger) {
  return rule.enabled && rule.routes?.some(route => route.status === "routing")
}

function RoutingIndicator() {
  return <span role="status" className="inline-flex items-center gap-1 text-xs font-medium text-primary">
    <LoaderCircle aria-hidden className="size-3.5 motion-safe:animate-spin" />语义匹配中
  </span>
}

type RuleDraft = Omit<ConversationTrigger, "keywords" | "schedule"> & { keywords: string; schedule?: TimerDraft }

function toDraft(rule: ConversationTrigger): RuleDraft {
  return { ...rule, keywords: rule.keywords.join("，"), schedule: rule.schedule && timerDraft(rule.schedule) }
}

/** 对话标题行里的 cc-stand：显示生效 CC 的摘要，点击展开或收起右侧面板。 */
export function ConversationStandButton({ subscription, tab, onOpen }: {
  subscription: Subscription
  /** 当前打开的标签页；null 为收起 */
  tab: ConversationSideTab | null
  /** 打开某一页；点已打开的那页收起 */
  onOpen: (tab: ConversationSideTab | null) => void
}) {
  const stands = useStands()
  const { takeover, rules } = useConversationStand(subscription.id)
  const pending = usePendingActivityCount(subscription.id)
  const active = [...(takeover ? [takeover] : []), ...rules].filter(rule => rule.enabled && !rule.disabledReason)
  // 头像：对话交给的 Stand 在前，再是叠加的 CC 交给的 Stand
  const ownId = takeover?.enabled ? takeover.standIds[0] : undefined
  const ownStand = stands.find(stand => stand.id === ownId)
  const activeStands = [...(ownStand ? [ownStand] : []), ...stands.filter(stand => stand.id !== ownId && active.some(rule => rule.standIds.includes(stand.id)))]
  const toggle = (next: ConversationSideTab) => onOpen(tab === next ? null : next)
  const action = "inline-flex h-8 items-center justify-center gap-1.5 rounded-md px-2 text-xs font-medium text-text-secondary hover:bg-surface-muted aria-expanded:bg-primary-soft aria-expanded:text-primary"
  return (
    <div role="group" aria-label="CC" className="inline-flex max-w-full flex-wrap items-center gap-0.5 rounded-lg border border-border bg-surface p-0.5">
      <button type="button" aria-label={`CC，${active.length} 条 CC 生效`} aria-expanded={tab === "delegation"}
        title={tab === "delegation" ? "收起 CC" : "打开 CC"} onClick={() => toggle("delegation")}
        className={action}>
        {active.some(isRouting) && <RoutingIndicator />}CC <span className="tabular-nums text-text-muted">{active.length}</span>
      </button>
      <button type="button" aria-label={pending ? `动态，${pending} 件待你处理` : "动态"} aria-expanded={tab === "missions"}
        title={tab === "missions" ? "收起动态" : "打开动态"} onClick={() => toggle("missions")}
        className={action}>
        {activeStands.length > 0 && (
          <span aria-hidden className="hidden -space-x-1 @min-[610px]:flex">
            {activeStands.slice(0, 3).map(stand => <StandAvatar key={stand.id} name={stand.name} character={stand.character} placeholder={stand.placeholder} className="size-5" />)}
          </span>
        )}
        动态{pending > 0 && <span className="min-w-5 rounded-md bg-amber-100 px-1 text-center text-[11px] leading-5 tabular-nums text-amber-900 dark:bg-amber-400/15 dark:text-amber-200">{pending}</span>}
      </button>
      <button type="button" aria-label="订阅配置" aria-expanded={tab === "settings"} title="订阅配置" onClick={() => toggle("settings")} className={action}>
        <Settings2 className="size-3.5" aria-hidden />订阅配置
      </button>
    </div>
  )
}

/** cc-stand 展开后的常驻面板：停靠在对话右侧，直到主动收起；窄屏改为全屏面板。 */
export function ConversationStandPanel({ subscription, initialRuleId, onReturnToList, onClose, bare = false, backRef, onEditingChange }: {
  subscription: Subscription
  initialRuleId?: string
  onReturnToList?: () => void
  onClose?: () => void
  /** 只输出内容，由对话侧栏提供外框与返回按钮 */
  bare?: boolean
  /** 侧栏的返回按钮在编辑时调用它回到CC 列表 */
  backRef?: MutableRefObject<(() => void) | null>
  onEditingChange?: (editing: boolean) => void
}) {
  const widePanel = useSyncExternalStore(subscribeToPanelWidth, isWidePanel, () => true)
  const conditionId = useId()
  const heading = useRef<HTMLHeadingElement>(null)
  const focusTarget = useRef<string | null>(null)
  const { takeover, rules, ownStand } = useConversationStand(subscription.id, true)
  const { data: progress } = useCCList({ source_ref: subscription.id }, { watchProgress: true })
  const aggregation = (rule: ConversationTrigger) => rule.enabled && progress?.pending_cc_ids?.includes(rule.id)
    ? <AggregationProgress until={progress.aggregate_until_ms?.[rule.id]} /> : null
  const takeoverProgress = takeover && aggregation(takeover)
  const stands = useStands()
  const plugins = usePlugins()
  const activePlugins = plugins.filter((p) => p.installed && p.enabled && (!p.status || p.status === "active"))
  const standRounds = useStandRounds()
  const saveRule = useSaveCcRule()
  const { reassign, dialog: reassignDialog } = useReassign(subscription.id)
  const removeRule = useRemoveCcRule()
  // 对话交给了谁：接管 CC 交给的 Stand。每个对话自带一个 Stand，没绑定别人时就是它
  const takeoverStand = stands.find(stand => stand.id === takeover?.standIds[0])
  // 叠加的 CC 可以交给谁：全局与专职 Stand，加上这个对话自己的
  const choices = stands.filter(stand => isNamedStand(stand) || stand.global || stand.id === ownStand?.id)
  const reactions = useReactionEmojis(subscription.platform).data
  const focusRound = useAppStore((state) => state.setFocusedInboxId)
  const lastRun = (ruleId: string) => Object.entries(standRounds)
    .filter(([, round]) => round.ruleId === ruleId && round.subscriptionId === subscription.id)
    .sort(([, a], [, b]) => b.at.localeCompare(a.at))[0]
  const linkedRule = [...(takeover ? [takeover] : []), ...rules].find(item => item.id === initialRuleId)
  const group = subscription.source.type === "group"
  const [draft, setDraft] = useState<RuleDraft | null>(null)
  // 链接里带的 CC：数据到了再打开；参数清掉时不收起
  const [openedRuleId, setOpenedRuleId] = useState<string>()
  if (!initialRuleId && openedRuleId) setOpenedRuleId(undefined)
  if (initialRuleId && openedRuleId !== initialRuleId && linkedRule) {
    setOpenedRuleId(initialRuleId)
    setDraft(toDraft(linkedRule))
  }
  const isTakeover = Boolean(draft?.takeover)
  const script = draft?.raw?.source.kind === "script"
  // 脚本只能在查看具体代码后单独确认，批量操作不能替它启用或暂停。
  const selectable = rules.filter(rule => rule.raw?.source.kind !== "script")
  const pauseConversation = usePauseConversation()
  const paused = subscription.enabled === false
  const [selecting, setSelecting] = useState(false)
  const [selected, setSelected] = useState<string[]>([])
  const toggleSelected = (id: string) => setSelected(current => current.includes(id) ? current.filter(item => item !== id) : [...current, id])
  const setSelectedEnabled = (enabled: boolean) => {
    selectable.filter(rule => selected.includes(rule.id)).forEach(rule => saveRule({ subscriptionId: subscription.id, rule: { ...rule, enabled } }))
    setSelecting(false)
    setSelected([])
  }
  const ruleStand = stands.find(stand => stand.id === draft?.standIds[0])
  const words = draft?.keywords.split(/[,，、\n]/).map(word => word.trim()).filter(Boolean) ?? []
  const existing = draft?.id === takeover?.id || rules.some(rule => rule.id === draft?.id)
  const timer = useTimerPreview(script ? undefined : draft?.schedule, draft?.raw, draft?.enabled)
  const canSave = draft?.standIds.length && (draft.schedule
    ? ruleStand && draft.instruction?.trim() && timer.valid
    : !triggerError(draft))
  const standsOf = (ids: string[]) => stands.filter(stand => ids.includes(stand.id))
  const targetStandId = draft?.standIds[0]
  const usablePlugins = activePlugins.filter((p) => !targetStandId || p.stand_ids == null || p.stand_ids.includes(targetStandId))
  const pluginActionOptions = usablePlugins.flatMap((p) =>
    (p.actions ?? [])
      .filter((act) => !(p.id === "todos" && (act.id === "todo_create" || act.id === "todo_done")))
      .map((act) => ({ value: pluginCCActionId(p.id, act.id), label: `${p.name} · ${act.name}` })),
  )
  const pluginTriggerLabels = usablePlugins.flatMap((p) =>
    (p.triggers ?? []).map((t) => ({ key: `${p.id}:${t.id}`, label: `${p.name} · ${t.name}` })),
  )
  const formId = `${conditionId}-form`

  const stage = draft ? "edit" : "list"

  useLayoutEffect(() => {
    const target = focusTarget.current
    if (target === null) return
    const panel = heading.current?.closest("[data-rule-panel]")
    const action = Array.from(panel?.querySelectorAll<HTMLButtonElement>("button[data-rule-focus]") ?? [])
      .find(button => button.dataset.ruleFocus === target)
    // 刚保存的 CC 要等后端数据刷新后才出现在列表里，到了再聚焦
    if (!action && stage === "list" && target !== "add" && target !== takeover?.id && !rules.some(rule => rule.id === target)) return
    focusTarget.current = null
    const element = action ?? heading.current
    element?.focus()
  }, [stage, rules])

  useEffect(() => {
    if (backRef) backRef.current = draft ? () => returnToList() : null
    onEditingChange?.(Boolean(draft))
  })

  // 新 CC 的触发器：私聊收到新消息时，群聊有人 @ 我时
  function newDraft(): RuleDraft {
    return { id: newCCId(), condition: group ? "mention" : "all", standIds: [], enabled: true, keywords: "", instruction: "" }
  }

  function openDraft(next: RuleDraft) {
    focusTarget.current = "heading"
    setDraft(next)
  }

  function returnToList(ruleId = draft?.id) {
    focusTarget.current = ruleId ?? "add"
    setDraft(null)
    onReturnToList?.()
  }

  const content = (
      <div data-rule-panel className={cn("space-y-4 px-4 py-4 sm:px-5", !bare && "sm:pt-8")}>
        <div className="flex min-h-8 items-center justify-between gap-2">
          <div className="flex min-w-0 items-center gap-2">
            {draft && !bare && <Button variant="ghost" size="icon" aria-label="返回CC 列表" onClick={() => returnToList()}><ArrowLeft className="size-4" /></Button>}
            <h2 ref={heading} tabIndex={-1} className={cn("truncate text-sm font-semibold", (bare && !draft || draft && !isTakeover && !script) && "sr-only")}>
              {draft ? script ? "脚本 CC" : isTakeover ? ruleStand?.name ?? "本对话的 Stand" : existing ? "编辑 CC" : "CC 给 Stand" : "CC"}
            </h2>
          </div>
          {/* CC 编辑时标题只给读屏：内容区顶部只有 启用 · 删除 · 保存 */}
          <div className={cn("flex items-center gap-1", draft && !isTakeover && !script ? "flex-1" : "shrink-0")}>
            {draft && !script && <>
              <label className="flex min-h-9 items-center gap-1.5 text-xs text-text-secondary">
                <Switch checked={draft.enabled} onCheckedChange={enabled => setDraft({ ...draft, enabled })} />
                启用
              </label>
              {/* 接管 CC 每个对话都有一条，不能删；换人在列表里绑定或解除 */}
              {existing && !isTakeover && <Button variant="ghost" size="sm" onClick={() => {
                removeRule({ subscriptionId: subscription.id, ruleId: draft.id })
                returnToList("add")
              }}>删除</Button>}
              <Button className="ml-auto" size="sm" type="submit" form={formId} disabled={!canSave}>保存</Button>
            </>}
            {/* 列表顶上一排：暂停整个对话、加一条 CC */}
            {!draft && !paused && (
              <Button variant="ghost" size="sm" className="text-text-muted" onClick={() => pauseConversation({ subscriptionId: subscription.id, paused: true })}>
                暂停整个对话
              </Button>
            )}
            {!draft && (
              <Button variant="ghost" size="sm" data-rule-focus="add" aria-label="CC 给 Stand" title="CC 给 Stand" onClick={() => openDraft(newDraft())}>
                <Plus className="size-3.5" aria-hidden />Stand
              </Button>
            )}
            {!bare && <Button variant="ghost" size="icon" aria-label="收起 CC" title="收起" onClick={onClose}><X className="size-4" aria-hidden /></Button>}
          </div>
        </div>
        {draft && lastRun(draft.id) && (() => {
          const [roundId, round] = lastRun(draft.id)!
          return (
            <p className="flex items-center gap-2 text-xs text-text-muted">
              最近触发 {formatTime(round.at)}
              <button type="button" className="text-primary hover:underline" onClick={() => focusRound(roundId)}>定位到消息</button>
            </p>
          )
        })()}
        {draft && script ? (
          <ScriptCCDetail key={draft.id} id={draft.id} pluginOptions={pluginActionOptions}
            subscription={subscription} onDone={() => returnToList()} />
        ) : draft ? (
          <form id={formId} className="space-y-5" onKeyDown={event => { if (event.key === "Enter" && isIMEComposing(event)) event.preventDefault() }}
            onSubmit={event => {
              event.preventDefault()
              if (!canSave) return
              const rule: ConversationTrigger = {
                ...draft, schedule: timer.schedule,
                keywords: draft.ruleEnabled !== false && draft.condition === "keywords" ? words : [],
                instruction: draft.instruction?.trim() || undefined,
              }
              // 存上了才回列表；没存上留在编辑器里，填的内容还在
              const options = { onSuccess: (saved: CCRule) => {
                if (draft.schedule) {
                  toast.success(saved.next_at ? "已保存，下次执行 " + timerTime(saved.next_at, timer.schedule) : saved.disabled_reason || "已保存")
                }
                returnToList(draft.id)
              } }
              const stored = rules.find(item => item.id === draft.id)
              if (stored && stored.standIds[0] !== draft.standIds[0]) void reassign(rule, options)
              else saveRule({ subscriptionId: subscription.id, rule }, options)
            }}>
            {!isTakeover && <DelegationSection step="交给谁">
              {draft.schedule && existing && !ruleStand && stands.length > 0 && (
                <p className="text-xs text-destructive">原 Stand 已删除，请改派或删除这条 CC。</p>
              )}
              <div className="space-y-0.5">
                {/* 一条 CC 只交给一个 Stand；要几个 Stand 都处理，就建几条 CC */}
                {choices.map(stand => (
                  <label key={stand.id} className="flex min-h-10 cursor-pointer items-center gap-2 rounded-md px-1 hover:bg-surface-muted">
                    <StandAvatar name={stand.name} character={stand.character} placeholder={stand.placeholder} className="size-9" />
                    <span className="min-w-0 flex-1 truncate text-sm">{stand.name}</span>
                    <input type="radio" name={`${conditionId}-handler`} className="size-4 accent-primary" checked={draft.standIds[0] === stand.id}
                      onChange={() => setDraft({ ...draft, standIds: [stand.id] })} />
                  </label>
                ))}
              </div>
              <NewStandDialog triggerLabel="新建 Stand" onCreated={id => setDraft(current => current && { ...current, standIds: [id] })} />
            </DelegationSection>}
            <DelegationSection step="触发器" number={isTakeover ? 1 : undefined}>
              {!isTakeover && !existing && (
                <ChoiceChips name={conditionId + "-trigger"} label="触发方式" value={draft.schedule ? "timer" : "message"}
                  options={[{ value: "message", label: "收到消息" }, { value: "timer", label: "按时间" }]}
                  onChange={kind => setDraft({ ...draft, schedule: kind === "timer" ? timerDraft() : undefined })} />
              )}
              {draft.schedule ? (
                <TimerFields value={draft.schedule} onChange={schedule => setDraft({ ...draft, schedule })}
                  hint={timer.hint} error={timer.error} />
              ) : <>
                <TriggerFields name={conditionId} group={group} value={draft}
                  reactions={isTakeover ? (reactions ? [reactions.random_value, ...reactions.emojis] : []) : undefined}
                  onChange={change => setDraft({ ...draft, ...change })} />
                {pluginTriggerLabels.length > 0 && (
                  <div className="flex flex-wrap items-center gap-1.5 pt-1 text-xs">
                    <span className="text-text-muted">已装插件触发器：</span>
                    {pluginTriggerLabels.map((item) => (
                      <Link
                        key={item.key}
                        to="/plugins"
                        className="rounded-full border border-border bg-surface-muted/60 px-2 py-0.5 text-[11px] text-text-secondary hover:border-primary/40 hover:text-primary"
                      >
                        {item.label}
                      </Link>
                    ))}
                  </div>
                )}
                {/* 想按日程、审批这类事触发：装插件 */}
                <Link to="/plugins" className="inline-block text-xs text-text-secondary hover:text-primary">更多触发器：安装插件 ›</Link>
              </>}
            </DelegationSection>
            <DelegationSection step="要求" number={isTakeover ? 2 : undefined}>
              <Textarea aria-label="要求" required={!!draft.schedule} rows={3} value={draft.instruction ?? ""}
                onChange={event => setDraft({ ...draft, instruction: event.target.value })}
                placeholder={draft.schedule ? "必填，例如汇总今天的研发进展和风险" : "可不填"} />
              {draft.schedule && <p className="text-xs text-text-muted">默认只向你汇报。需要外发时，请写清要求。</p>}
              {/* 长期的执行规则、回复规则在 Stand 的工作指南（AGENTS.md）里；这里只写这件事的要求 */}
              {ruleStand && (
                <Link to="/stands/$standId/knowledge" params={{ standId: ruleStand.id }} search={{ file: "AGENTS.md" }} className="inline-block text-xs text-text-secondary hover:text-primary">
                  {ruleStand.name} 的工作指南 ›
                </Link>
              )}
            </DelegationSection>
            <DelegationSection step="边界" number={isTakeover ? 3 : undefined}>
              <BoundaryFields value={draft} scheduled={!!draft.schedule} pluginOptions={pluginActionOptions} onChange={change => setDraft({ ...draft, ...change })} />
              <Link to="/plugins" className="inline-block text-xs text-text-secondary hover:text-primary">更多动作：安装插件 ›</Link>
            </DelegationSection>
          </form>
        ) : null}
        {draft ? null : (<>
          {/* 交给的 Stand 已经不在了：说明白，并能要回来 */}
          {takeover && !takeoverStand && stands.length > 0 && (
            <div className="flex items-center gap-2.5 rounded-lg bg-surface-muted/50 p-3 text-sm">
              <span className="min-w-0 flex-1 text-text-muted">这个对话交给的 Stand 已经不在了，消息暂时没人处理。</span>
              {ownStand && <Button variant="ghost" size="sm" onClick={() => void reassign({ ...takeover, standIds: [ownStand.id] })}>交回本对话的 Stand</Button>}
            </div>
          )}
          {takeover && takeoverStand && (<>
            {takeoverStand.placeholder && takeoverStand.id === ownStand?.id ? (
              // 本对话的 Stand：没名字时在这里直接起名或绑定；点身份打开它的配置
              <PlaceholderStandBanner compact stand={takeoverStand} focusId={takeover.id} onOpenConfig={() => openDraft(toDraft(takeover))} />
            ) : (
              <div className="space-y-2 rounded-lg bg-surface-muted/50 p-3">
                <button type="button" data-rule-focus={takeover.id} onClick={() => openDraft(toDraft(takeover))} aria-label={`配置${takeoverStand.name}`}
                  className="flex w-full min-w-0 items-center gap-2.5 text-left hover:opacity-80">
                  <StandAvatar name={takeoverStand.name} character={takeoverStand.character} placeholder={takeoverStand.placeholder} className="size-10" />
                  <span className="min-w-0 flex-1">
                    <span className={cn("block truncate text-sm font-medium", !takeover.enabled && "text-text-muted")}>{takeoverStand.name}</span>
                    {/* 绑定的别的 Stand：说明它是被交给的，不是这个对话自己的 Stand；关掉「启用」后显示已停用 */}
                    {takeoverStand.id !== ownStand?.id ? <span className="block truncate text-xs text-text-muted">本对话交给它{takeover.enabled ? "" : " · 已停用"}</span>
                      : !takeover.enabled && <span className="block truncate text-xs text-text-muted">已停用</span>}
                  </span>
                  <ChevronRight className="size-3.5 shrink-0 text-text-muted/70" aria-hidden />
                </button>
                <div className="flex gap-4 pl-[3.125rem] text-xs">
                  <Link to="/stands/$standId" params={{ standId: takeoverStand.id }} className="text-text-secondary hover:text-primary hover:underline">记忆与配置</Link>
                  {ownStand && takeoverStand.id !== ownStand.id && (
                    <button type="button" className="text-text-secondary hover:text-primary hover:underline"
                      onClick={() => void reassign({ ...takeover, standIds: [ownStand.id] })}>解除绑定</button>
                  )}
                </div>
              </div>
            )}
            {/* 它按什么跑 */}
            {takeover.enabled && (
              <p className="-mt-1 truncate px-1 text-xs text-text-muted">
                {conversationTriggerLabel(takeover)} · 外发{outboundLabel(takeover.sendPolicy ?? "approval")}
              </p>
            )}
            {isRouting(takeover) && <span className="flex items-center gap-1.5 text-xs">
              <RoutingIndicator /><RouteElapsed routes={takeover.routes} />
            </span>}
            {takeoverProgress && <div className="px-1 text-xs text-text-secondary">{takeoverProgress}</div>}
          </>)}
          {paused && (
            <div className="flex items-center justify-between gap-2 rounded-lg bg-surface-muted/50 px-3 py-2 text-xs">
              <span className="text-text-muted">这个对话已暂停</span>
              <button type="button" className="text-primary hover:underline" onClick={() => pauseConversation({ subscriptionId: subscription.id, paused: false })}>恢复</button>
            </div>
          )}
          {/* 多选：批量启用或暂停 CC */}
          {selectable.length > 1 && (
            <div className="flex items-center justify-end gap-3 text-xs">
              {selecting && <span className="mr-auto text-text-muted">已选 {selected.length}</span>}
              {selecting && selected.length > 0 && <>
                <button type="button" className="text-primary hover:underline" onClick={() => setSelectedEnabled(true)}>启用</button>
                <button type="button" className="text-text-secondary hover:text-primary hover:underline" onClick={() => setSelectedEnabled(false)}>暂停</button>
              </>}
              <button type="button" className="text-text-secondary hover:text-primary" onClick={() => { setSelecting(!selecting); setSelected([]) }}>
                {selecting ? "完成" : "选择"}
              </button>
            </div>
          )}
          <ul aria-label="CC" className="space-y-0.5">
            {rules.map(rule => {
              const selectRule = selecting && rule.raw?.source.kind !== "script"
              const recipients = standsOf(rule.standIds)
              const run = !rule.schedule && lastRun(rule.id)
              const pending = aggregation(rule)
              const reason = rule.disabledReason
              const retrying = !reason && !!rule.raw?.script_failures
              const state = reason || (retrying ? "重试中" : delegationStatus(rule.enabled))
              const label = `${conversationTriggerLabel(rule)}，交给${recipients.map(stand => stand.name).join("、") || "已删除的 Stand"}，${state}`
              const timerNote = !rule.schedule?.once_at && rule.nextAt && "下次 " + timerTime(rule.nextAt, rule.schedule)
              return (
                <li key={rule.id} className="flex items-center gap-2">
                  {selectRule && <input type="checkbox" className="size-4 shrink-0 accent-primary" aria-label={`选择：${label}`}
                    checked={selected.includes(rule.id)} onChange={() => toggleSelected(rule.id)} />}
                  <DelegationRow data-rule-focus={rule.id} onClick={() => selectRule ? toggleSelected(rule.id) : openDraft(toDraft(rule))}
                    aria-label={label}
                    leading={<DelegationLeading stands={recipients} />}
                    trigger={conversationTriggerLabel(rule)}
                    meta={delegationMeta(rule.instruction || "未填要求")}
                    status={retrying ? <span className="text-warning">{state}</span> : reason || (isRouting(rule) ? "语义匹配中" : undefined)}
                    note={rule.schedule ? timerNote : pending ?? (isRouting(rule) ? <RouteElapsed routes={rule.routes} /> : run ? `触发 ${formatTime(run[1].at)}` : undefined)}
                    enabled={rule.enabled && !reason} />
                </li>
              )
            })}
          </ul>
        </>)}
        {reassignDialog}
      </div>
  )

  if (bare) return content

  if (widePanel) return (
    <aside aria-label="CC" className="min-h-0 w-80 shrink-0 overflow-y-auto scroll-pb-14 border-l border-border/60 bg-surface">
      {content}
    </aside>
  )

  return (
    <Dialog open onOpenChange={next => { if (!next) onClose?.() }}>
      <DialogContent showClose={false} aria-describedby={undefined}
        className="inset-0 h-dvh max-h-none max-w-none translate-x-0 translate-y-0 overflow-y-auto scroll-pb-14 rounded-none border-0 p-0">
        <DialogTitle className="sr-only">CC</DialogTitle>
        {content}
      </DialogContent>
    </Dialog>
  )
}
