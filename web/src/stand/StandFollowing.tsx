import { Link } from "@tanstack/react-router"
import { FileText, MessageSquare, Zap } from "lucide-react"
import { useSubscriptions } from "@/api/queries"
import { useCCList } from "@/api/stands"
import { Button } from "@/components/ui/button"
import { CcStandMark, DelegationRowBody, delegationMeta, delegationRowClass } from "./CcStand"
import { baseName } from "./paths"
import { conversationTriggerLabel, noCcText } from "./stands"
import { useAllCcRules, usePlugins } from "./api"

export function StandFollowing({ standId }: { standId: string }) {
  const conversationTriggers = useAllCcRules()
  const subscriptions = useSubscriptions()
  const plugins = usePlugins()
  // 对话的 CC 和插件的 CC 是同一次读取（useAllCcRules 用的也是它），一起到、一起失败
  const cc = useCCList({})
  const conversations = Object.entries(conversationTriggers).flatMap(([subscriptionId, rules]) =>
    rules.filter(rule => rule.standIds.includes(standId)).map(trigger => ({ subscriptionId, trigger })),
  )
  const pluginRules = cc.rules.filter(rule => rule.source.kind === "plugin" && rule.stand_id === standId).map(rule => {
    const [pluginId, triggerId] = rule.source.ref.split(":")
    const plugin = plugins.find(({ id }) => id === pluginId)
    return { rule, plugin: plugin?.name ?? pluginId, trigger: plugin?.triggers?.find(({ id }) => id === triggerId)?.name ?? triggerId }
  })
  const docRules = cc.rules.filter(rule => rule.source.kind === "document" && rule.stand_id === standId)
  // 第一次读、失败后重试、切回来时重读缓存里的旧结果，都算还没读到；打开之后的后台刷新不算，免得闪
  const reading = cc.isPending || (cc.fetchStatus !== "idle" && (cc.isError || !cc.isFetchedAfterMount))
  const sourceIcon = "size-4 shrink-0 text-text-muted"

  return (
    <section aria-labelledby="stand-following">
      <h3 id="stand-following" className="mb-2 flex items-center gap-2 text-sm font-semibold">
        CC 给它的事
        <CcStandMark className="text-[11px]" />
      </h3>
      {conversations.length || pluginRules.length || docRules.length ? <ul>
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
        {docRules.map((rule) => <li key={rule.id}>
          <Link to="/knowledge" search={{ path: rule.source.ref }} className={delegationRowClass}>
            <DelegationRowBody leading={<FileText className={sourceIcon} aria-hidden />}
              trigger={`文档变化 · ${baseName(rule.source.ref).replace(/\.md$/i, "")}`}
              meta={delegationMeta(rule.source.ref, rule.prompt ?? "")} enabled={rule.state === "active"} />
          </Link>
        </li>)}
      </ul> : reading ? <p role="status" className="text-sm text-text-muted">读取中…</p>
        : cc.isError ? <div role="alert" className="text-sm text-destructive">读取失败：{cc.error.message}<Button size="sm" variant="ghost" onClick={() => void cc.refetch()}>重试</Button></div>
          // 没有 CC 的 Stand 不会处理任何消息：告诉你去哪里加
          : <p className="text-sm text-text-muted">{noCcText}</p>}
    </section>
  )
}
