import { Link } from "@tanstack/react-router"
import { MessageSquare, Zap } from "lucide-react"
import { useSubscriptions } from "@/api/queries"
import { useCCList } from "@/api/stands"
import { CcStandMark, DelegationRowBody, delegationMeta, delegationRowClass } from "./CcStand"
import { conversationTriggerLabel } from "./stands"
import { useAllCcRules, usePlugins } from "./api"

export function StandFollowing({ standId }: { standId: string }) {
  const conversationTriggers = useAllCcRules()
  const subscriptions = useSubscriptions()
  const plugins = usePlugins()
  const conversations = Object.entries(conversationTriggers).flatMap(([subscriptionId, rules]) =>
    rules.filter(rule => rule.standIds.includes(standId)).map(trigger => ({ subscriptionId, trigger })),
  )
  const pluginRules = useCCList({}).rules.filter(rule => rule.source.kind === "plugin" && rule.stand_id === standId).map(rule => {
    const [pluginId, triggerId] = rule.source.ref.split(":")
    const plugin = plugins.find(({ id }) => id === pluginId)
    return { rule, plugin: plugin?.name ?? pluginId, trigger: plugin?.triggers?.find(({ id }) => id === triggerId)?.name ?? triggerId }
  })
  const sourceIcon = "size-4 shrink-0 text-text-muted"

  return (
    <section aria-labelledby="stand-following">
      <h3 id="stand-following" className="mb-2 flex items-center gap-2 text-sm font-semibold">
        CC 给它的事
        <CcStandMark className="text-[11px]" />
      </h3>
      {/* 没有 CC 的 Stand 不会处理任何消息：告诉你去哪里加 */}
      {!conversations.length && !pluginRules.length ? <p className="text-sm text-text-muted">还没有 CC 给它，它暂时不会处理消息。到对话的 CC 面板里添加。</p> : <ul>
        {conversations.map(({ subscriptionId, trigger }) => <li key={`${subscriptionId}:${trigger.id}`}>
          <Link to="/subscriptions/$subscriptionId" params={{ subscriptionId }} search={{ rule: trigger.id }} className={delegationRowClass}>
            <DelegationRowBody leading={<MessageSquare className={sourceIcon} aria-hidden />}
              trigger={trigger.takeover ? `整个对话交给它 · ${conversationTriggerLabel(trigger)}` : conversationTriggerLabel(trigger)}
              meta={delegationMeta(subscriptions.data?.find(sub => sub.id === subscriptionId)?.name || subscriptionId, trigger.instruction)}
              enabled={trigger.enabled && !trigger.disabledReason} status={trigger.disabledReason} />
          </Link>
        </li>)}
        {pluginRules.map(({ rule, plugin, trigger }) => <li key={rule.id}>
          <Link to="/plugins" className={delegationRowClass}>
            <DelegationRowBody leading={<Zap className={sourceIcon} aria-hidden />}
              trigger={trigger} meta={delegationMeta(`${plugin}插件`, rule.prompt ?? "")} enabled={rule.state === "active"} />
          </Link>
        </li>)}
      </ul>}
    </section>
  )
}
