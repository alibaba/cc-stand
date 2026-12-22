import { Link } from "@tanstack/react-router"
import { CalendarDays, ListTodo, MessageSquare, Puzzle } from "lucide-react"
import { useSubscriptions } from "@/api/queries"
import { useCCList, type CCRule } from "@/api/stands"
import { CcStandMark, DelegationRowBody, delegationMeta, delegationRowClass } from "./CcStand"
import { conversationTriggerLabel } from "./stands"
import { useAllCcRules } from "./api"

const KNOWN_PLUGIN_TRIGGER_LABELS: Record<string, { plugin: string; trigger: string }> = {
  "calendar:before_event": { plugin: "日历", trigger: "日程开始前" },
  "calendar:after_event": { plugin: "日历", trigger: "日程结束后" },
  "todos:due_soon": { plugin: "待办", trigger: "待办快到期时" },
  "todos:overdue": { plugin: "待办", trigger: "待办已逾期时" },
}

function formatPluginCCTrigger(rule: CCRule): { title: string; sourceLabel: string; pluginId: string } {
  const ref = rule.source.ref
  const [pluginId = "", triggerId = ""] = ref.split(":", 2)
  const known = KNOWN_PLUGIN_TRIGGER_LABELS[ref]
  const pluginName = known?.plugin ?? (pluginId || "插件")
  const triggerName = known?.trigger ?? (triggerId || ref)
  const params = rule.when?.plugin_params
  const hints: string[] = []
  if (params?.lead_minutes !== undefined) hints.push(`提前 ${String(params.lead_minutes)} 分钟`)
  if (params?.delay_minutes !== undefined) hints.push(`结束后 ${String(params.delay_minutes)} 分钟`)
  if (params?.grace_minutes !== undefined && Number(params.grace_minutes) > 0) hints.push(`逾期 ${String(params.grace_minutes)} 分钟`)
  const title = hints.length ? `${triggerName}（${hints.join(" · ")}）` : triggerName
  return { title, sourceLabel: `${pluginName}插件`, pluginId }
}

export function StandFollowing({ standId }: { standId: string }) {
  const conversationTriggers = useAllCcRules()
  const { rules: allCCRules } = useCCList({})
  const subscriptions = useSubscriptions()
  const conversations = Object.entries(conversationTriggers).flatMap(([subscriptionId, rules]) =>
    rules.filter(rule => rule.standIds.includes(standId)).map(trigger => ({ subscriptionId, trigger })),
  )
  const pluginRules = allCCRules.filter(rule => rule.source.kind === "plugin" && rule.stand_id === standId)
  const sourceIcon = "size-4 shrink-0 text-text-muted"
  const pluginIcon = (pluginId: string) => {
    if (pluginId === "calendar") return <CalendarDays className={sourceIcon} aria-hidden />
    if (pluginId === "todos") return <ListTodo className={sourceIcon} aria-hidden />
    return <Puzzle className={sourceIcon} aria-hidden />
  }

  const hasAny = conversations.length > 0 || pluginRules.length > 0

  return (
    <section aria-labelledby="stand-following">
      <h3 id="stand-following" className="mb-2 flex items-center gap-2 text-sm font-semibold">
        CC 给它的事
        <CcStandMark className="text-[11px]" />
      </h3>
      {/* 没有 CC 的 Stand 不会处理任何消息：告诉你去哪里加 */}
      {!hasAny ? <p className="text-sm text-text-muted">还没有 CC 给它，它暂时不会处理消息。到对话的 CC 面板里添加。</p> : <ul>
        {conversations.map(({ subscriptionId, trigger }) => <li key={`${subscriptionId}:${trigger.id}`}>
          <Link to="/subscriptions/$subscriptionId" params={{ subscriptionId }} search={{ rule: trigger.id }} className={delegationRowClass}>
            <DelegationRowBody leading={<MessageSquare className={sourceIcon} aria-hidden />}
              trigger={trigger.takeover ? `整个对话交给它 · ${conversationTriggerLabel(trigger)}` : conversationTriggerLabel(trigger)}
              meta={delegationMeta(subscriptions.data?.find(sub => sub.id === subscriptionId)?.name || subscriptionId, trigger.instruction)}
              enabled={trigger.enabled} />
          </Link>
        </li>)}
        {pluginRules.map((rule) => {
          const info = formatPluginCCTrigger(rule)
          return (
            <li key={`plugin:${rule.id}`}>
              <Link to="/plugins" className={delegationRowClass}>
                <DelegationRowBody
                  leading={pluginIcon(info.pluginId)}
                  trigger={info.title}
                  meta={delegationMeta(info.sourceLabel, rule.prompt ?? "")}
                  enabled={rule.state === "active" && !rule.blocked_reason}
                  status={rule.blocked_reason ? "未生效" : undefined}
                  note={rule.blocked_reason}
                />
              </Link>
            </li>
          )
        })}
      </ul>}
    </section>
  )
}
