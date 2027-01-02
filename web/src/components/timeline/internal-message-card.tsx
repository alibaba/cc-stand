import type { ReactNode } from "react"
import { ArrowUpRight } from "lucide-react"
import { useStands } from "@/stand/api"
import { standChatId } from "@/stand/stands"
import { useSubscriptions } from "@/api/queries"
import type { InboxItem } from "@/types/api"
import { AgentInputBar } from "./agent-input-bar"

export function InternalMessageCard({ item, onOpenMission, annotation }: { item: InboxItem; onOpenMission: (id: string) => void; annotation?: ReactNode }) {
  const subscriptions = useSubscriptions()
  const stands = useStands()
  const message = item.subscription_message
  if (!message) return null
  const source = subscriptions.data?.find((s) => s.id === message.from)
  const standId = message.from_stand_id || standChatId(message.from)
  const sender = standId ? stands.find(s => s.id === standId)?.name ?? "Stand" : source?.name || message.from
  return (
    <AgentInputBar
      sender={sender}
      kind="内部消息"
      at={message.created_at}
      content={message.content}
      action={message.mission_id && <button type="button" onClick={() => onOpenMission(message.mission_id!)} className="inline-flex items-center gap-0.5 rounded text-text-muted hover:text-primary hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary/30" aria-label="查看关联事项">事项<ArrowUpRight className="h-3 w-3" aria-hidden /></button>}
      footer={annotation}
    />
  )
}
