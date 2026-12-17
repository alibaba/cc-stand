import { useNavigate } from "@tanstack/react-router"
import { useConfig } from "@/api/queries"
import type { InboxItem } from "@/types/api"
import { StandSignature } from "./CcStand"
import { useStandRounds, useStands } from "./api"

/** 时间线里每一轮处理的署名：哪个 Stand 按哪条 CC 做的，以及草稿不对时该去哪里调整。对话页和浮标共用 */
export function useBubbleIdentity() {
  const navigate = useNavigate()
  const stands = useStands()
  const standRounds = useStandRounds()
  const runtimeConfig = useConfig().data?.runtime
  return (item: InboxItem) => {
    const round = standRounds[item.id]
    if (!round) return undefined
    const roundStands = stands.filter(({ id }) => round.standIds.includes(id))
      .sort((a, b) => round.standIds.indexOf(a.id) - round.standIds.indexOf(b.id))
    return {
      signature: roundStands.length ? <StandSignature stands={roundStands} /> : undefined,
      name: roundStands[0]?.name,
      // 参考：草稿不对时直接跳到该调整的地方
      refs: [
        ...(round.ruleId ? [{ label: round.trigger ? `CC：${round.trigger}` : "这条 CC",
          open: () => void navigate({ to: "/subscriptions/$subscriptionId", params: { subscriptionId: item.subscription_id }, search: { rule: round.ruleId }, replace: true }) }] : []),
        ...roundStands.slice(0, 1).map(stand => (
          { label: `${stand.name} 的工作指南`,
            open: () => void navigate({ to: "/stands/$standId/knowledge", params: { standId: stand.id }, search: { file: "AGENTS.md" } }) }
        )),
      ],
      // 发出的回复末尾的署名：全局设置里的那一份
      outboundSignature: runtimeConfig?.reply_disclaimer ? String(runtimeConfig.reply_disclaimer_text ?? "") || undefined : undefined,
    }
  }
}
