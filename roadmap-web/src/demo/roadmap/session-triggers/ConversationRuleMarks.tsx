import { Link } from "@tanstack/react-router"
import { useSubscriptions } from "@/api/queries"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import { cn } from "@/lib/utils"
import type { Subscription } from "@/types/api"
import { useConversationRules } from "./api"
import { effectKinds, effectLabels, missingLabels, noOutboundReason, ruleNames } from "./conversation-rules"
import type { RuledConversation } from "./conversation-rules-backend"
import { roadmapFrame } from "./layout"

// 对话规则在对话上的样子：列表里的标记、对话页顶部的说明、草稿为什么发不出去。
// 受不受约束由后端算好、带在对话的 rule_effects 上，这里只显示，不自己比名字和人数。

const effectsOf = (subscription: Subscription | undefined) => (subscription as RuledConversation | undefined)?.rule_effects

/** 不让外发时说明是哪条规则；可以外发时返回 undefined */
export function useOutboundBlock(subscriptionId: string) {
  const rules = useConversationRules()
  const effects = effectsOf(useSubscriptions().data?.find(({ id }) => id === subscriptionId))
  return effects && noOutboundReason(rules, effects)
}

/** 对话列表里的标记：不外发、不常驻，因为属性未知才算上的另外标出来 */
export function ConversationRuleMarks({ subscription }: { subscription: Subscription }) {
  const rules = useConversationRules()
  const effects = effectsOf(subscription)
  if (!effects?.rule_ids.length) return null
  const marks = [...effectKinds.filter(kind => effects[kind]).map(kind => effectLabels[kind]), ...effects.unknown.map(attr => missingLabels[attr])]
  return (
    <Tooltip>
      <TooltipTrigger asChild>
        <span className="flex shrink-0 gap-1">
          {marks.map(label => <span key={label} className="rounded bg-surface-muted px-1 text-[10px] leading-4 text-text-subtle">{label}</span>)}
        </span>
      </TooltipTrigger>
      <TooltipContent side="right">对话规则{ruleNames(rules.filter(({ id }) => effects.rule_ids.includes(id)))}</TooltipContent>
    </Tooltip>
  )
}

/** 对话页顶部：这个对话受哪些规则约束 */
export function ConversationRuleNotice({ subscription }: { subscription: Subscription }) {
  const rules = useConversationRules()
  const effects = effectsOf(subscription)
  if (!effects?.rule_ids.length) return null
  const unknown = effects.unknown.map(attr => missingLabels[attr]).join("、")
  return (
    <p role="note" aria-label="对话规则" className={cn(roadmapFrame, "shrink-0 py-2 text-xs text-text-muted")}>
      对话规则{ruleNames(rules.filter(({ id }) => effects.rule_ids.includes(id)))}：
      {[
        effects.no_outbound && `${unknown ? `${unknown}，先按不外发处理` : "不外发"}，Stand 照常整理，你自己写的照发`,
        effects.one_shot && "不常驻，处理完就结束后台进程，上下文留着",
      ].filter(Boolean).join("；")}。
      <Link to="/conversation-defaults" className="ml-1 whitespace-nowrap text-primary hover:underline">看规则 ›</Link>
    </p>
  )
}
