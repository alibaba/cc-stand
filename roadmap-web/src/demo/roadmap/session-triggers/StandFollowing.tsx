import { Link } from "@tanstack/react-router"
import { CalendarDays, MessageSquare } from "lucide-react"
import { useSubscriptions } from "@/api/queries"
import { CcStandMark, DelegationRowBody, delegationMeta, delegationRowClass } from "./CcStand"
import { reviewPreparation } from "./background"
import { conversationTriggerLabel, reviewStandId } from "./stands"
import { useAllCcRules } from "./api"

export function StandFollowing({ standId }: { standId: string }) {
  const conversationTriggers = useAllCcRules()
  const subscriptions = useSubscriptions()
  // 背景：评审 Stand 负责会前准备（日历触发）
  const schedule = standId === reviewStandId ? reviewPreparation : undefined
  const conversations = Object.entries(conversationTriggers).flatMap(([subscriptionId, rules]) =>
    rules.filter(rule => rule.standIds.includes(standId)).map(trigger => ({ subscriptionId, trigger })),
  )
  const sourceIcon = "size-4 shrink-0 text-text-muted"

  return (
    <section aria-labelledby="stand-following">
      <h3 id="stand-following" className="mb-2 flex items-center gap-2 text-sm font-semibold">
        CC 给它的事
        <CcStandMark className="text-[11px]" />
      </h3>
      {/* 没有 CC 的 Stand 不会处理任何消息：告诉你去哪里加 */}
      {!schedule && !conversations.length ? <p className="text-sm text-text-muted">还没有 CC 给它，它暂时不会处理消息。到对话的 CC 面板里添加。</p> : <ul>
        {schedule && <li>
          <Link to="/calendar/month" className={delegationRowClass}>
            <DelegationRowBody leading={<CalendarDays className={sourceIcon} aria-hidden />}
              trigger={schedule.condition}
              meta={delegationMeta(`日历 · ${schedule.title}`, `${schedule.time}，核对评审安排和材料。`)}
              enabled />
          </Link>
        </li>}
        {conversations.map(({ subscriptionId, trigger }) => <li key={`${subscriptionId}:${trigger.id}`}>
          <Link to="/subscriptions/$subscriptionId" params={{ subscriptionId }} search={{ rule: trigger.id }} className={delegationRowClass}>
            <DelegationRowBody leading={<MessageSquare className={sourceIcon} aria-hidden />}
              trigger={conversationTriggerLabel(trigger)}
              meta={delegationMeta(subscriptions.data?.find(sub => sub.id === subscriptionId)?.name || subscriptionId, trigger.instruction)}
              enabled={trigger.enabled} />
          </Link>
        </li>)}
      </ul>}
    </section>
  )
}
