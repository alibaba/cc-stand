import { Loader2 } from "lucide-react"
import { AgentBubble } from "@/components/timeline/agent-bubble"
import { AgentMarkdown } from "@/components/ui/agent-markdown"
import { extractReplyContent } from "@/lib/labels"
import { toMillis } from "@/lib/time"
import { cn } from "@/lib/utils"
import type { InboxItem } from "@/types/api"
import { StandSignature } from "./CcStand"
import { useDebugMode, type Stand } from "./stands"

const dayLabel = new Intl.DateTimeFormat("zh-CN", { month: "long", day: "numeric", weekday: "short" })
const timeLabel = new Intl.DateTimeFormat("zh-CN", { month: "numeric", day: "numeric", hour: "2-digit", minute: "2-digit" })

function dayOf(at: string, today = new Date()) {
  const start = (time: number) => new Date(time).setHours(0, 0, 0, 0)
  const days = Math.round((start(today.getTime()) - start(toMillis(at))) / 86_400_000)
  return days === 0 ? "今天" : days === 1 ? "昨天" : dayLabel.format(new Date(toMillis(at)))
}

const timeOf = (at: string | undefined) => at ? timeLabel.format(new Date(toMillis(at))) : undefined

// 与 Stand 的对话：浮标和对话页共用。一轮是你说的话加它的回话，按天分组，悬停看时间。
// 它只是答话时用简单的气泡；要你批准的草稿、失败、或打开了「展开全部处理过程」时，用带完整处理过程的气泡。
export function StandChatLog({ stand, items, compact = false, empty }: { stand: Stand; items: InboxItem[]; compact?: boolean; empty?: string }) {
  if (!items.length) return empty ? <p className="py-6 text-center text-sm text-text-muted">{empty}</p> : null
  let lastDay = ""
  return (
    <div className={cn(compact ? "space-y-3" : "space-y-4")}>
      {items.map(item => {
        const day = dayOf(item.created_at)
        const showDay = day !== lastDay
        lastDay = day
        return (
          <div key={item.id} className="space-y-3">
            {showDay && <p className="text-center text-xs text-text-muted">{day}</p>}
            <ChatRound item={item} stand={stand} />
          </div>
        )
      })}
    </div>
  )
}

function ChatRound({ item, stand }: { item: InboxItem; stand: Stand }) {
  const debug = useDebugMode((state) => state.debug)
  const mine = (item.instructions ?? []).filter(instruction => instruction.content.trim())
  const working = item.status === "queued" || item.status === "processing"
  const answer = extractReplyContent(item)
  // 只是答话：对你说、或处理完没有别的动作
  const plain = !debug && (working || ((item.status === "pending_reply" || item.status === "ignored") && Boolean(answer)))
  return (
    <div className="flex flex-col gap-2">
      {mine.map((instruction, index) => (
        <div key={index} title={timeOf(instruction.at ?? item.created_at)}
          className="max-w-[85%] self-end whitespace-pre-wrap break-words rounded-xl bg-primary-soft px-3 py-2 text-sm">
          <span className="sr-only">我：</span>{instruction.content}
        </div>
      ))}
      {plain ? (
        <div title={timeOf(item.updated_at)} className="max-w-[85%] self-start break-words rounded-xl bg-surface-muted/70 px-3 py-2 text-sm">
          <span className="sr-only">{stand.name}：</span>
          {working
            ? <span role="status" className="flex items-center gap-1.5 text-text-muted"><Loader2 className="size-3.5 animate-spin" aria-hidden />{answer || "正在处理…"}</span>
            : <AgentMarkdown content={answer} itemId={item.id} />}
        </div>
      ) : (
        <AgentBubble item={item} signature={<StandSignature stands={[stand]} />} agentName={stand.name} />
      )}
    </div>
  )
}
