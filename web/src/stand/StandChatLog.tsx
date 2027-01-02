import { AgentInputBar } from "@/components/timeline/agent-input-bar"
import { useSurfaceCards } from "@/a2ui/SurfaceCards"
import { uiInstruction } from "@/a2ui/instruction"
import { toMillis } from "@/lib/time"
import { cn } from "@/lib/utils"
import type { InboxItem } from "@/types/api"
import { StandSignature } from "./CcStand"
import { DraftBubble, replyDraftAction } from "./DraftBubble"
import { RoundBubble } from "./RoundBubble"
import type { Stand } from "./stands"

const dayLabel = new Intl.DateTimeFormat("zh-CN", { month: "long", day: "numeric", weekday: "short" })
const timeLabel = new Intl.DateTimeFormat("zh-CN", { month: "numeric", day: "numeric", hour: "2-digit", minute: "2-digit" })

function dayOf(at: string, today = new Date()) {
  const start = (time: number) => new Date(time).setHours(0, 0, 0, 0)
  const days = Math.round((start(today.getTime()) - start(toMillis(at))) / 86_400_000)
  return days === 0 ? "今天" : days === 1 ? "昨天" : dayLabel.format(new Date(toMillis(at)))
}

const timeOf = (at: string | undefined) => at ? timeLabel.format(new Date(toMillis(at))) : undefined

export const newChatHint = "新对话会隐藏之前的消息，并删除当前会话的卡片和答卷"

export function useStandChatLog(standId: string, items: InboxItem[], sessionId?: string, enabled = true) {
  const rounds = items.filter(item => !item.steered_to)
  const cards = useSurfaceCards({ stand_id: standId }, rounds.map(round => round.id), sessionId, enabled)
  return { rounds, cards }
}

// 与 Stand 的对话：浮标和对话页共用。一轮是你说的话加它的回话，按天分组，悬停看时间。
// 它的回话用和对话里同一种 Stand 气泡，靠左；处理过程收在里面。浮标里（compact）标题已经是这个 Stand，回话只留时间，不再带头像和名字。
export function StandChatLog({ stand, rounds, cards, compact = false, empty }: ReturnType<typeof useStandChatLog> & {
  stand: Stand
  compact?: boolean
  empty?: string
}) {
  if (!rounds.length && !cards.size) return empty ? <p className="py-6 text-center text-sm text-text-muted">{empty}</p> : null
  let lastDay = ""
  return (
    <div className={cn(compact ? "space-y-3" : "space-y-4")}>
      {rounds.map(item => {
        const day = dayOf(item.created_at)
        const showDay = day !== lastDay
        lastDay = day
        return (
          <div key={item.id} className="space-y-3">
            {showDay && <p className="text-center text-xs text-text-muted">{day}</p>}
            <ChatRound item={item} stand={stand} compact={compact} />
            {cards.get(item.id)}
          </div>
        )
      })}
      {cards.get("")}
    </div>
  )
}

function ChatRound({ item, stand, compact }: { item: InboxItem; stand: Stand; compact: boolean }) {
  const mine = (item.instructions ?? []).filter(instruction => instruction.content.trim())
  const signature = <StandSignature stands={[stand]} />
  return (
    <div className="flex flex-col gap-2">
      {item.subscription_message && (
        <AgentInputBar kind="内部消息"
          sender={item.continuation?.kind === "wake" ? "定时唤醒" : item.continuation?.kind === "result" ? "接力回传" : "Stand 委托"}
          at={item.created_at} content={item.subscription_message.content} />
      )}
      {mine.map((instruction, index) => {
        const interaction = uiInstruction(item, instruction.content)
        if (interaction && item.ui_actor) return <AgentInputBar key={index} sender={interaction.sender}
          kind="交给 Stand" at={instruction.at ?? item.created_at} content={interaction.content} />
        return <div key={index} title={timeOf(instruction.at ?? item.created_at)}
          className="max-w-[85%] self-end whitespace-pre-wrap break-words rounded-xl bg-primary-soft px-3 py-2 text-sm">
          <span className="sr-only">我：</span>{interaction?.content ?? instruction.content}
        </div>
      })}
      {item.status === "queued"
        ? <span className="self-end text-xs text-text-muted">排队中</span>
        : item.status === "draft" && replyDraftAction(item)
        ? <DraftBubble item={item} signature={signature} agentName={stand.name} />
        : <RoundBubble item={item} signature={signature} agentName={stand.name} align="left" bare={compact} />}
    </div>
  )
}
