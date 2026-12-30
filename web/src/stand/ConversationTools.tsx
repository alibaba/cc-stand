import { useMemo, useState } from "react"
import { BookOpen, ChevronRight, Pause, Play, RefreshCw } from "lucide-react"
import { toast } from "sonner"
import { useInbox, useInitMemory, useSyncSubscriptionMessages, useUpdateSubscription } from "@/api/queries"
import { Button } from "@/components/ui/button"
import { ConfirmAction } from "@/components/ui/confirm-action"
import { errorToast } from "@/lib/error-toast"
import { sendPolicyLabel } from "@/lib/labels"
import type { Subscription } from "@/types/api"
import { useConversationStand, useStands } from "./api"
import { DismissButton } from "./ReviewActions"
import { conversationTriggerLabel } from "./stands"

function useConversationSummary(sub: Subscription) {
  const { takeover, ownStand, rules } = useConversationStand(sub.id)
  const stands = useStands()
  const stand = takeover ? stands.find(s => s.id === takeover.standIds[0]) : ownStand
  const assigned = takeover && !takeover.enabled ? "接管已暂停" : stand?.placeholder ? "本对话 Stand" : stand?.name
  const policy = takeover ? takeover.sendPolicy ?? "approval" : sub.send_policy
  return { assigned, policy, takeover, rules }
}

export function ConversationSummary({ subscription }: { subscription: Subscription }) {
  const { assigned, policy } = useConversationSummary(subscription)
  return <p className="truncate text-xs text-text-muted">
    {subscription.source.type === "group" ? "群聊" : "单聊"}
    {assigned && " · " + assigned}
    {policy && " · " + (policy === "approval" ? "审批后发送" : sendPolicyLabel(policy))}
  </p>
}

export function ConversationTools({ subscription }: { subscription: Subscription }) {
  const { id, name } = subscription
  const inbox = useInbox()
  const rows = useMemo(() => (inbox.data ?? []).filter(row => row.subscription_id === id), [inbox.data, id])
  const sync = useSyncSubscriptionMessages(id)
  const init = useInitMemory(id)
  const [confirm, setConfirm] = useState(false)
  const [days, setDays] = useState(7)
  const initialize = () => {
    const since = new Date()
    since.setHours(0, 0, 0, 0)
    since.setDate(since.getDate() - days + 1)
    init.mutate({ async: true, since: since.toISOString() }, {
      onSuccess: () => toast.success("已启动「" + name + "」的记忆初始化，完成后会通知你"),
      onError: error => errorToast("初始化请求失败，" + error.message),
      onSettled: () => setConfirm(false),
    })
  }
  return (
    <div role="group" aria-label="当前对话操作" className="-ml-2 mt-1.5 flex flex-wrap items-center gap-x-0.5">
      <Button variant="ghost" size="sm" className="h-8 px-2" loading={sync.isPending} title="只补齐当前对话的历史消息，不触发回复"
        onClick={() => sync.mutate(undefined, {
          onSuccess: data => toast.success(data.new_messages ? "已为「" + name + "」补齐 " + data.new_messages + " 条历史消息" : "本对话已是最新"),
          onError: error => errorToast("拉取消息失败，" + error.message),
        })}>
        <RefreshCw className="size-3.5" aria-hidden />拉取消息
      </Button>
      <Button variant="ghost" size="sm" className="h-8 px-2" disabled={init.isPending} onClick={() => setConfirm(true)}>
        <BookOpen className="size-3.5" aria-hidden />初始化记忆
      </Button>
      <DismissButton rows={rows} scope={name} quiet disabled={inbox.isError} />
      {confirm && <ConfirmAction title="初始化记忆" description={"读取「" + name + "」的历史消息并更新本对话记忆。保留现有的记忆巩固设置。"}
        confirm="开始初始化" pending={init.isPending} onCancel={() => setConfirm(false)} onConfirm={initialize}>
        <label className="mb-5 flex items-center justify-between gap-3 text-sm">记忆回溯范围
          <select className="rounded-md border border-border bg-surface px-2 py-1.5" disabled={init.isPending} value={days} onChange={e => setDays(Number(e.target.value))}>
            {[7, 14, 30].map(n => <option value={n} key={n}>近 {n} 天</option>)}
          </select>
        </label>
      </ConfirmAction>}
    </div>
  )
}

export function ConversationSettings({ subscription: sub, onRules }: { subscription: Subscription; onRules: () => void }) {
  const { assigned, policy, takeover, rules } = useConversationSummary(sub)
  const update = useUpdateSubscription()
  const paused = sub.enabled === false
  const [confirm, setConfirm] = useState(false)
  const fields = [
    ["对话", sub.name], ["类型", sub.source.type === "group" ? "群聊" : "单聊"],
    ["默认 Stand", assigned || "未指定"], ["默认回复策略", policy ? sendPolicyLabel(policy) : "未指定"],
    ["触发条件", takeover ? conversationTriggerLabel(takeover) : "按订阅规则"],
    ["附加 CC", rules.filter(rule => rule.enabled && !rule.disabledReason).length + " 条生效"],
    ["记忆巩固", sub.dream_enabled ? "已开启" : "已关闭"],
  ]
  const label = paused ? "恢复订阅" : "暂停订阅"
  return <section className="space-y-5 px-5 py-5 text-sm">
    <h2 className="font-semibold">订阅配置</h2>
    <dl className="space-y-3">{fields.map(([title, value]) => <div key={title} className="grid grid-cols-[6rem_minmax(0,1fr)] gap-2">
      <dt className="text-text-muted">{title}</dt><dd className="[overflow-wrap:anywhere]">{value}</dd>
    </div>)}</dl>
    <div className="space-y-2 border-t border-border pt-4">
      <p className="text-xs leading-relaxed text-text-muted">默认 Stand、触发条件和发送策略在 CC 中调整。每条附加 CC 使用自己的发送策略。</p>
      <Button variant="secondary" size="sm" onClick={onRules}>管理 CC 规则<ChevronRight className="size-3.5" aria-hidden /></Button>
    </div>
    <Button variant="secondary" size="sm" disabled={update.isPending} onClick={() => setConfirm(true)}>
      {paused ? <Play className="size-3.5" aria-hidden /> : <Pause className="size-3.5" aria-hidden />}{label}
    </Button>
    {confirm && <ConfirmAction title={label} description={"「" + sub.name + "」" + (paused ? "将按已有规则恢复监听和处理新消息。" : "的新消息将暂停触发处理，原有记录会保留。")}
      confirm={label} pending={update.isPending} onCancel={() => setConfirm(false)}
      onConfirm={() => update.mutate({ id: sub.id, patch: { enabled: paused } }, {
        onSuccess: () => toast.success(paused ? "已恢复订阅" : "已暂停订阅"),
        onError: error => errorToast(label + "失败，" + error.message),
        onSettled: () => setConfirm(false),
      })} />}
  </section>
}
