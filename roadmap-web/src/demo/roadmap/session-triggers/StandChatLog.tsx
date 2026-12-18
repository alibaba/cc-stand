import { useNavigate } from "@tanstack/react-router"
import Markdown from "react-markdown"
import remarkGfm from "remark-gfm"
import { useSubscriptions } from "@/api/queries"
import { cn } from "@/lib/utils"
import { useAppStore } from "@/stores/app-store"
import { useAllActivity } from "./activity"
import { ActivityList } from "./ConversationActivity"
import { isResourceUri, roundOf, useOpenResource } from "./resources"
import type { Stand } from "./stands"

type Message = NonNullable<Stand["chat"]>[number]

const dayLabel = new Intl.DateTimeFormat("zh-CN", { month: "long", day: "numeric", weekday: "short" })
const timeLabel = new Intl.DateTimeFormat("zh-CN", { month: "numeric", day: "numeric", hour: "2-digit", minute: "2-digit" })

function dayOf(at: string, today = new Date()) {
  const start = (time: Date) => new Date(time).setHours(0, 0, 0, 0)
  const days = Math.round((start(today) - start(new Date(at))) / 86_400_000)
  return days === 0 ? "今天" : days === 1 ? "昨天" : dayLabel.format(new Date(at))
}

// 与 Stand 的对话：浮标和对话页共用。按天分组，悬停看时间；Agent 写的 cc-stand:// 链接点了直接跳；
// 提到的回复草稿还在等你时，在消息下面放卡片，可以直接发送或无需回复。
export function StandChatLog({ stand, compact = false, empty }: { stand: Stand; compact?: boolean; empty?: string }) {
  const messages = stand.chat ?? []
  if (!messages.length) return empty ? <p className="py-6 text-center text-sm text-text-muted">{empty}</p> : null
  let lastDay = ""
  return (
    <div className={cn(compact ? "space-y-3" : "space-y-4")}>
      {messages.map((message, index) => {
        const day = message.at ? dayOf(message.at) : ""
        const showDay = day && day !== lastDay
        if (day) lastDay = day
        return (
          <div key={index} className="space-y-3">
            {showDay && <p className="text-center text-xs text-text-muted">{day}</p>}
            <ChatMessage message={message} standName={stand.name} compact={compact} />
          </div>
        )
      })}
    </div>
  )
}

function ChatMessage({ message, standName, compact }: { message: Message; standName: string; compact: boolean }) {
  const open = useOpenResource()
  const rounds = [...message.text.matchAll(/\]\((cc-stand:\/\/[^)\s]+)\)/g)].map(match => roundOf(match[1])).filter(Boolean)
  const mine = message.from === "user"
  return (
    <div className={cn("flex flex-col gap-2", mine ? "items-end" : "items-start")}>
      <div title={message.at ? timeLabel.format(new Date(message.at)) : undefined}
        className={cn("max-w-[85%] break-words rounded-xl px-3 py-2 text-sm", mine ? "bg-primary-soft" : "bg-surface-muted/70")}>
        <span className="sr-only">{mine ? "我：" : `${standName}：`}</span>
        <Markdown remarkPlugins={[remarkGfm]}
          // 默认会去掉 cc-stand:// 这样的地址，这里原样保留
          urlTransform={(url) => url}
          components={{
            p: ({ children }) => <p className="whitespace-pre-wrap [&:not(:first-child)]:mt-2">{children}</p>,
            ul: ({ children }) => <ul className="mt-1 list-disc space-y-0.5 pl-5">{children}</ul>,
            a: ({ href, children }) => isResourceUri(href)
              ? <a href={href} onClick={(event) => { if (open(href)) event.preventDefault() }} className="text-primary underline-offset-2 hover:underline">{children}</a>
              : <a href={href} target="_blank" rel="noreferrer" className="text-primary underline-offset-2 hover:underline">{children}</a>,
          }}>{message.text}</Markdown>
      </div>
      {rounds.length > 0 && <MentionedRounds inboxIds={rounds.map(round => round!.inboxId)} compact={compact} />}
    </div>
  )
}

/** 消息里提到的回复草稿：还在等你的用卡片（直接发送 / 无需回复），处理过的一行带过 */
function MentionedRounds({ inboxIds, compact }: { inboxIds: string[]; compact: boolean }) {
  const entries = useAllActivity().filter(entry => "inboxId" in entry.target && inboxIds.includes(entry.target.inboxId))
  const subscriptions = useSubscriptions()
  const navigate = useNavigate()
  const focusRound = useAppStore((state) => state.setFocusedInboxId)
  if (!entries.length) return null
  return (
    <ActivityList entries={entries} pendingCards singleColumn={compact} className="w-full"
      conversationName={(id) => subscriptions.data?.find(sub => sub.id === id)?.name ?? id}
      onOpenReply={({ inboxId, subscriptionId }) => {
        focusRound(inboxId)
        void navigate({ to: "/subscriptions/$subscriptionId", params: { subscriptionId } })
      }}
      onOpenMission={({ missionId, subscriptionId }) =>
        void navigate({ to: "/subscriptions/$subscriptionId", params: { subscriptionId }, search: { mission: missionId } })} />
  )
}
