import { useEffect, useId, useLayoutEffect, useRef, useState, useSyncExternalStore, type MutableRefObject } from "react"
import { ArrowLeft, ChevronRight, Plus, X } from "lucide-react"
import { Link } from "@tanstack/react-router"
import { StandAvatar, standStickerClass } from "@/components/stand-avatar"
import { Dialog, DialogContent, DialogTitle } from "@/components/ui/dialog"
import { Button } from "@/components/ui/button"
import { Textarea } from "@/components/ui/input"
import { Switch } from "@/components/ui/switch"
import type { Subscription } from "@/types/api"
import { isIMEComposing } from "@/lib/ime"
import { cn } from "@/lib/utils"
import { useConfig, useUpdateSubscription } from "@/api/queries"
import { errorToast } from "@/lib/error-toast"
import { formatTime } from "@/lib/time"
import { useAppStore } from "@/stores/app-store"
import { ActionsField, OutboundField, outboundLabel, TriggerFields } from "./DelegationFields"
import { PlaceholderStandBanner } from "./PlaceholderStandBanner"
import { usePendingActivityCount } from "./activity"
import type { ConversationSideTab } from "./ConversationSidePanel"
import type { RuledConversation } from "./conversation-rules-backend"
import { DelegationLeading, DelegationRow, DelegationSection, delegationMeta } from "./CcStand"
import { conversationTriggerLabel, defaultDelegationId, delegationActions, type ConversationTrigger, type DelegationAction } from "./stands"
import { useConversationStand, usePauseConversation, useRemoveCcRule, useSaveCcRule, useSaveStandConfig, useStandRounds, useStands, useTemplateHandlers, useTemplateRules } from "./api"

const widePanelQuery = "(min-width: 64rem)"

function subscribeToPanelWidth(onChange: () => void) {
  const media = window.matchMedia?.(widePanelQuery)
  media?.addEventListener("change", onChange)
  return () => media?.removeEventListener("change", onChange)
}

function isWidePanel() {
  return window.matchMedia?.(widePanelQuery).matches ?? true
}

type RuleDraft = Omit<ConversationTrigger, "keywords"> & { keywords: string }

function toDraft(rule: ConversationTrigger): RuleDraft {
  return { ...rule, keywords: rule.keywords.join("，") }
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
  const info = useConversationStand(subscription.id)
  const templateHandlers = useTemplateHandlers()
  const rules = info?.rules ?? []
  const pending = usePendingActivityCount(subscription.id)
  const active = rules.filter(rule => rule.enabled)
  // 头像：本对话的 Stand（或绑定的 Stand）在前，再是 CC 交给的 Stand
  const ownId = info && info.config.enabled !== false
    ? info.config.standId ?? templateHandlers[subscription.source.type === "group" ? "group_mentions" : "direct"] ?? info.standId
    : undefined
  const ownStand = stands.find(stand => stand.id === ownId)
  const activeStands = [...(ownStand ? [ownStand] : []), ...stands.filter(stand => stand.id !== ownId && active.some(rule => rule.standIds.includes(stand.id)))]
  const toggle = (next: ConversationSideTab) => onOpen(tab === next ? null : next)
  // 一个贴纸里两段：左段「CC」打开 CC；右段是接活的 Stand 头像与未读数，打开动态
  return (
    <div role="group" aria-label="CC" className={cn(standStickerClass, "inline-flex h-9 shrink-0 items-stretch overflow-hidden rounded-full text-sm font-semibold")}>
      <button type="button" aria-label={`CC，${active.length} 条 CC 生效`} aria-expanded={tab === "delegation"}
        title={tab === "delegation" ? "收起 CC" : "打开 CC"} onClick={() => toggle("delegation")}
        className={cn("flex items-center pl-3.5 pr-2.5", tab === "delegation" && "bg-primary-soft")}>
        CC
      </button>
      <button type="button" aria-label={pending ? `动态，${pending} 件待你处理` : "动态"} aria-expanded={tab === "missions"}
        title={tab === "missions" ? "收起动态" : "打开动态"} onClick={() => toggle("missions")}
        className={cn("flex min-w-9 items-center justify-center gap-1.5 border-l border-[#1f3b3a]/20 pl-2 pr-3", tab === "missions" && "bg-primary-soft")}>
        {activeStands.length > 0 && (
          <span aria-hidden className="flex -space-x-1">
            {activeStands.map(stand => <StandAvatar key={stand.id} name={stand.name} character={stand.character} placeholder={stand.placeholder} className="size-6" />)}
          </span>
        )}
        {pending > 0 && <span className="min-w-4 rounded-full bg-primary px-1 text-center text-[11px] leading-4 tabular-nums text-white">{pending}</span>}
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
  const info = useConversationStand(subscription.id)
  const stands = useStands()
  const standRounds = useStandRounds()
  const saveRule = useSaveCcRule()
  const removeRule = useRemoveCcRule()
  const saveConfig = useSaveStandConfig()
  // 本对话的 Stand：按自己的触发器处理消息（与 CC 叠加，符合条件的都触发）；没有绑定时是占位 Stand（现有产品的行为）
  const defaults = info?.config ?? {}
  // 默认 CC没调整的项跟随默认规则（按私聊 / 群选模板），模板来自后端配置的 default_subscriptions
  const templateKind = subscription.source.type === "group" ? "group_mentions" : "direct"
  const template = useConfig().data?.runtime.default_subscriptions?.[templateKind]
  const templateHandlerId = useTemplateHandlers()[templateKind]
  const templateLabel = templateKind === "group_mentions" ? "新群聊" : "新私聊"
  const templateRule = useTemplateRules()[templateKind]
  const templateAllowed: DelegationAction[] = template?.first_match === "create_passive" ? [] : templateRule.allowedActions ?? delegationActions.map(({ value }) => value)
  // 本对话的 Stand 实际按什么跑：本对话改过的优先，其余跟默认规则
  const ownCondition = defaults.condition ?? templateRule.condition ?? "all"
  const ownTriggerLabel = conversationTriggerLabel({ condition: ownCondition, keywords: defaults.keywords ?? templateRule.keywords ?? [], senderScope: defaults.senderScope ?? templateRule.senderScope })
  const followsTemplate = defaults.condition === undefined && defaults.sendPolicy === undefined && defaults.allowedActions === undefined
  const effectivePolicy = defaults.sendPolicy ?? template?.send_policy ?? subscription.send_policy
  // 这个对话自带的 Stand：无名时是占位，起名后是正式 Stand
  const ownStand = stands.find(stand => stand.id === info?.standId)
  const handlerId = defaults.standId ?? templateHandlerId ?? ownStand?.id
  const defaultHandler = stands.find(stand => stand.id === handlerId)
  // 交给谁：专职与全局 Stand；默认 CC 还可以选回这个对话的占位 Stand
  const choices = stands.filter(stand => !stand.placeholder)
  const focusRound = useAppStore((state) => state.setFocusedInboxId)
  const lastRun = (ruleId: string) => Object.entries(standRounds)
    .filter(([id, round]) => round.ruleId === ruleId && round.subscriptionId === subscription.id && !id.startsWith("msg-"))
    .sort(([, a], [, b]) => b.at.localeCompare(a.at))[0]
  const rules = info?.rules ?? []
  const linkedRule = rules.find(item => item.id === initialRuleId)
  // 本对话的 Stand 的配置：与 CC 用同一套触发器、要求与边界
  const toDefaultDraft = (): RuleDraft => ({ id: defaultDelegationId, standIds: defaultHandler ? [defaultHandler.id] : [],
    condition: ownCondition, keywords: (defaults.keywords ?? templateRule.keywords ?? []).join("，"), senderScope: defaults.senderScope ?? templateRule.senderScope, reaction: defaults.reaction ?? templateRule.reaction,
    enabled: defaults.enabled ?? true, instruction: defaults.instruction, allowedActions: defaults.allowedActions, sendPolicy: defaults.sendPolicy })
  const group = subscription.source.type === "group"
  const [draft, setDraft] = useState<RuleDraft | null>(null)
  // 链接里带的 CC：数据到了再打开；参数清掉时不收起
  const [openedRuleId, setOpenedRuleId] = useState<string>()
  if (!initialRuleId && openedRuleId) setOpenedRuleId(undefined)
  if (initialRuleId && openedRuleId !== initialRuleId && info) {
    setOpenedRuleId(initialRuleId)
    if (linkedRule) setDraft(toDraft(linkedRule))
    else if (initialRuleId === defaultDelegationId) setDraft(toDefaultDraft())
  }
  const isDefault = draft?.id === defaultDelegationId
  const pauseConversation = usePauseConversation()
  const paused = subscription.enabled === false
  // 照哪条对话规则建立的；建好之后各改各的
  const createdBy = (subscription as RuledConversation).created_by_rule
  const held = (defaults.senderScope ?? templateRule.senderScope) === "none"
  const updateSubscription = useUpdateSubscription()
  const delegated = subscription.execution_policy !== "disabled"
  const [selecting, setSelecting] = useState(false)
  const [selected, setSelected] = useState<string[]>([])
  const toggleSelected = (id: string) => setSelected(current => current.includes(id) ? current.filter(item => item !== id) : [...current, id])
  const setSelectedEnabled = (enabled: boolean) => {
    rules.filter(rule => selected.includes(rule.id)).forEach(rule => saveRule({ subscriptionId: subscription.id, rule: { ...rule, enabled } }))
    setSelecting(false)
    setSelected([])
  }
  const ruleStand = isDefault ? defaultHandler : stands.find(stand => stand.id === draft?.standIds[0])
  const words = draft?.keywords.split(/[,，、\n]/).map(word => word.trim()).filter(Boolean) ?? []
  const existing = isDefault || rules.some(rule => rule.id === draft?.id)
  const canSave = (draft?.id === defaultDelegationId || Boolean(draft?.standIds.length)) && (draft?.condition !== "keywords" || words.length > 0)
  const standsOf = (ids: string[]) => stands.filter(stand => ids.includes(stand.id))
  const inheritedAllowed: DelegationAction[] = isDefault ? templateAllowed : delegationActions.map(({ value }) => value)
  const allowed: DelegationAction[] = draft?.allowedActions ?? inheritedAllowed
  const formId = `${conditionId}-form`
  const followLabel = isDefault ? `跟随默认规则（${outboundLabel(template?.send_policy ?? subscription.send_policy)}）` : `跟随对话（${outboundLabel(effectivePolicy)}）`
  const sameActions = (a: DelegationAction[], b: DelegationAction[]) => a.length === b.length && a.every(item => b.includes(item))

  const stage = draft ? "edit" : "list"

  useLayoutEffect(() => {
    const target = focusTarget.current
    if (target === null) return
    const panel = heading.current?.closest("[data-rule-panel]")
    const action = Array.from(panel?.querySelectorAll<HTMLButtonElement>("button[data-rule-focus]") ?? [])
      .find(button => button.dataset.ruleFocus === target)
    // 刚保存的 CC 要等后端数据刷新后才出现在列表里，到了再聚焦
    if (!action && stage === "list" && target !== "add" && target !== defaultDelegationId && !rules.some(rule => rule.id === target)) return
    focusTarget.current = null
    const element = action ?? heading.current
    element?.focus()
  }, [stage, rules])

  useEffect(() => {
    if (backRef) backRef.current = draft ? () => returnToList() : null
    onEditingChange?.(Boolean(draft))
  })

  function newDraft(): RuleDraft {
    return { id: crypto.randomUUID(), condition: group ? "mention" : "all", standIds: [], enabled: true, keywords: "", instruction: "" }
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
            <h2 ref={heading} tabIndex={-1} className={cn("truncate text-sm font-semibold", (bare && !draft || draft && !isDefault) && "sr-only")}>
              {draft ? isDefault ? defaultHandler?.name ?? "本对话的 Stand" : existing ? "编辑 CC" : "CC 给 Stand" : "CC"}
            </h2>
          </div>
          {/* CC 编辑时标题只给读屏：内容区顶部只有 启用 · 删除 · 保存 */}
          <div className={cn("flex items-center gap-1", draft && !isDefault ? "flex-1" : "shrink-0")}>
            {draft && <>
              <label className="flex min-h-9 items-center gap-1.5 text-xs text-text-secondary">
                <Switch checked={draft.enabled} onCheckedChange={enabled => setDraft({ ...draft, enabled })} />
                启用
              </label>
              {existing && !isDefault && <Button variant="ghost" size="sm" onClick={() => {
                removeRule({ subscriptionId: subscription.id, ruleId: draft.id })
                returnToList("add")
              }}>删除</Button>}
              <Button className="ml-auto" size="sm" type="submit" form={formId} disabled={!canSave}>保存</Button>
            </>}
            {!draft && (
              <Button variant="ghost" size="sm" data-rule-focus="add" aria-label="CC 给 Stand" title="CC 给 Stand" onClick={() => openDraft(newDraft())}>
                <Plus className="size-3.5" aria-hidden />Stand
              </Button>
            )}
            {!bare && <Button variant="ghost" size="icon" aria-label="收起 CC" title="收起" onClick={onClose}><X className="size-4" aria-hidden /></Button>}
          </div>
        </div>
        {isDefault && (
          <div className="flex flex-wrap items-center gap-x-4 gap-y-1 text-xs">
            <Link to="/conversation-defaults" className="text-primary hover:underline">默认规则（{templateLabel}）</Link>
            {defaultHandler && <Link to="/stands/$standId" params={{ standId: defaultHandler.id }} className="text-text-secondary hover:text-primary">记忆与配置</Link>}
          </div>
        )}
        {draft && lastRun(draft.id) && (() => {
          const [roundId, round] = lastRun(draft.id)!
          return (
            <p className="flex items-center gap-2 text-xs text-text-muted">
              最近触发 {formatTime(round.at)}
              <button type="button" className="text-primary hover:underline" onClick={() => focusRound(roundId)}>定位到消息</button>
            </p>
          )
        })()}
        {draft ? (
          <form id={formId} className="space-y-5" onKeyDown={event => { if (event.key === "Enter" && isIMEComposing(event)) event.preventDefault() }}
            onSubmit={event => {
              event.preventDefault()
              if (!canSave) return
              if (isDefault) {
                saveConfig({ subscriptionId: subscription.id, config: {
                  standId: defaults.standId,
                  condition: draft.condition === "all" ? undefined : draft.condition,
                  keywords: draft.condition === "keywords" ? words : undefined,
                  senderScope: draft.senderScope,
                  reaction: draft.reaction,
                  enabled: draft.enabled ? undefined : false,
                  instruction: draft.instruction?.trim() || undefined,
                  allowedActions: sameActions(allowed, templateAllowed) ? undefined : allowed,
                  sendPolicy: draft.sendPolicy,
                } })
                returnToList()
                return
              }
              saveRule({ subscriptionId: subscription.id, rule: {
                ...draft,
                keywords: draft.condition === "keywords" ? words : [],
                instruction: draft.instruction?.trim() || undefined,
                allowedActions: allowed.length === delegationActions.length ? undefined : allowed,
              } })
              returnToList()
            }}>
            {!isDefault && <DelegationSection step="交给谁">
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
            </DelegationSection>}
            <DelegationSection step="触发器" number={isDefault ? 1 : undefined}>
              <TriggerFields name={conditionId} group={group} value={draft}
                onChange={change => setDraft({ ...draft, ...change })} />
              {/* 想按日程、审批这类事触发：装插件 */}
              <Link to="/plugins" className="inline-block text-xs text-text-secondary hover:text-primary">更多触发器：安装插件 ›</Link>
            </DelegationSection>
            <DelegationSection step="要求" number={isDefault ? 2 : undefined}>
              <Textarea aria-label="要求" rows={3} value={draft.instruction ?? ""}
                onChange={event => setDraft({ ...draft, instruction: event.target.value })}
                placeholder={isDefault && template?.reply_rules ? `默认：${template.reply_rules}` : "可不填"} />
              {/* 长期的执行规则、回复规则在 Stand 的工作指南（AGENTS.md）里；这里只写这件事的要求 */}
              {ruleStand && (
                <Link to="/stands/$standId/knowledge" params={{ standId: ruleStand.id }} search={{ file: "AGENTS.md" }} className="inline-block text-xs text-text-secondary hover:text-primary">
                  {ruleStand.name} 的工作指南 ›
                </Link>
              )}
            </DelegationSection>
            <DelegationSection step="边界" number={isDefault ? 3 : undefined}>
              <ActionsField allowed={allowed} onChange={allowedActions => setDraft({ ...draft, allowedActions })} />
              <Link to="/plugins" className="inline-block text-xs text-text-secondary hover:text-primary">更多动作：安装插件 ›</Link>
              <OutboundField name={`${conditionId}-send`} value={draft.sendPolicy} followLabel={followLabel}
                onChange={sendPolicy => setDraft({ ...draft, sendPolicy })} />
            </DelegationSection>
          </form>
        ) : null}
        {draft ? null : (<>
          {defaultHandler?.placeholder ? (
            // 本对话的 Stand：无名时在这里直接起名或绑定；点身份打开它的配置
            <PlaceholderStandBanner compact stand={defaultHandler} onOpenConfig={() => openDraft(toDefaultDraft())} />
          ) : defaultHandler && (
            <div className="space-y-2 rounded-lg bg-surface-muted/50 p-3">
              <button type="button" onClick={() => openDraft(toDefaultDraft())} aria-label={`配置${defaultHandler.name}`}
                className="flex w-full min-w-0 items-center gap-2.5 text-left hover:opacity-80">
                <StandAvatar name={defaultHandler.name} character={defaultHandler.character} className="size-10" />
                <span className="min-w-0 flex-1">
                  <span className={cn("block truncate text-sm font-medium", defaults.enabled === false && "text-text-muted")}>{defaultHandler.name}</span>
                  {/* 绑定的已有 Stand：说明它是被交给的，不是这个对话自己的 Stand；关掉「启用」后显示已停用 */}
                  {defaults.standId ? <span className="block truncate text-xs text-text-muted">本对话交给它{defaults.enabled === false ? " · 已停用" : ""}</span>
                    : defaults.enabled === false && <span className="block truncate text-xs text-text-muted">已停用</span>}
                </span>
                <ChevronRight className="size-3.5 shrink-0 text-text-muted/70" aria-hidden />
              </button>
              {ownStand && defaults.standId && (
                <div className="pl-[3.125rem] text-xs">
                  <button type="button" className="text-text-secondary hover:text-primary hover:underline"
                    onClick={() => saveConfig({ subscriptionId: subscription.id, config: { ...defaults, standId: undefined } })}>解除绑定</button>
                </div>
              )}
            </div>
          )}
          {/* 它按什么跑：跟着默认规则时写明是哪一份，点了去默认规则页；本对话改过的写「本对话自定」 */}
          {defaultHandler && defaults.enabled !== false && (
            <Link to="/conversation-defaults" className="-mt-1 block truncate px-1 text-xs text-text-muted hover:text-primary">
              {followsTemplate ? `按${templateLabel}的默认规则` : createdBy ? `按规则「${createdBy.name}」建立` : "本对话自定"} · {held ? "先不处理" : ownTriggerLabel} · 外发{outboundLabel(effectivePolicy)} ›
            </Link>
          )}
          {paused && (
            <div className="flex items-center justify-between gap-2 rounded-lg bg-surface-muted/50 px-3 py-2 text-xs">
              <span className="text-text-muted">这个对话已暂停</span>
              <button type="button" className="text-primary hover:underline" onClick={() => pauseConversation({ subscriptionId: subscription.id, paused: false })}>恢复</button>
            </div>
          )}
          {held && defaults.enabled !== false && (
            <p className="rounded-lg bg-surface-muted/50 px-3 py-2 text-xs text-text-muted">先不处理：消息照常同步，本对话的 Stand 不会被唤醒，另外加的 CC 照常。要开始处理，点上面的 Stand 改「谁发的」，或者在对话列表里多选后一起改。</p>
          )}
          {/* 多选：批量启用或暂停 CC */}
          {rules.length > 1 && (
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
              const recipients = standsOf(rule.standIds)
              const run = lastRun(rule.id)
              const label = `${conversationTriggerLabel(rule)}，交给${recipients.map(stand => stand.name).join("、")}，${rule.enabled ? "已启用" : "已暂停"}`
              return (
                <li key={rule.id} className="flex items-center gap-2">
                  {selecting && <input type="checkbox" className="size-4 shrink-0 accent-primary" aria-label={`选择：${label}`}
                    checked={selected.includes(rule.id)} onChange={() => toggleSelected(rule.id)} />}
                  <DelegationRow data-rule-focus={rule.id} onClick={() => selecting ? toggleSelected(rule.id) : openDraft(toDraft(rule))}
                    aria-label={label}
                    leading={<DelegationLeading stands={recipients} />}
                    trigger={conversationTriggerLabel(rule)}
                    meta={delegationMeta(rule.instruction || "未填要求")}
                    note={run ? `触发 ${formatTime(run[1].at)}` : undefined}
                    enabled={rule.enabled} />
                </li>
              )
            })}
          </ul>
          {/* 管这个对话上所有的 CC；和处不处理、外不外发都是两回事 */}
          <label className="flex items-start justify-between gap-3 text-sm">
            <span>委托执行
              <span className="block text-xs text-text-muted">{createdBy ? delegated ? `按规则「${createdBy.name}」建立，你已打开` : `按规则「${createdBy.name}」建立，默认关闭` : "Stand 可以把活交给执行用的 Agent 做；关掉后只能自己回答。"}</span>
            </span>
            <Switch aria-label="委托执行" checked={delegated} disabled={updateSubscription.isPending}
              onCheckedChange={on => updateSubscription.mutate({ id: subscription.id, patch: { execution_policy: on ? "auto" : "disabled" } }, { onError: error => errorToast(`委托执行没有改成：${error.message}`) })} />
          </label>
          {!paused && (
            <button type="button" className="text-xs text-text-muted hover:text-text-primary" onClick={() => pauseConversation({ subscriptionId: subscription.id, paused: true })}>
              暂停整个对话
            </button>
          )}
        </>)}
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
