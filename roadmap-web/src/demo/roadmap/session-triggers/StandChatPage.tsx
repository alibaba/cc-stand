import { useEffect, useRef, useState } from "react"
import { Link, useParams } from "@tanstack/react-router"
import { Sparkles } from "lucide-react"
import { StandAvatar } from "@/components/stand-avatar"
import { Sidebar } from "@/components/sidebar/sidebar"
import { Button } from "@/components/ui/button"
import { EmptyState } from "@/components/ui/empty-state"
import { isIMEComposing } from "@/lib/ime"
import type { Stand } from "./stands"
import { StandChatLog } from "./StandChatLog"
import { useSendStandChat, useStand, useStands } from "./api"
import { roadmapFrame, roadmapTitle } from "./layout"

export function StandChatPage() {
  const { standId } = useParams({ from: "/stand-chats/$standId" })
  const stand = useStand(standId)
  const loading = useStands().length === 0

  return (
    <div className="flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden sm:flex-row">
      <Sidebar stackedOnMobile />
      {stand ? <StandChat key={stand.id} stand={stand} /> : loading ? <div className="flex-1" aria-busy="true" /> : (
        <div className="flex flex-1 items-center justify-center">
          <EmptyState icon={Sparkles} title="找不到这个 Stand" description="从左侧选择一个对话。" />
        </div>
      )}
    </div>
  )
}

function StandChat({ stand }: { stand: Stand }) {
  const [draft, setDraft] = useState("")
  const sendChat = useSendStandChat()
  const log = useRef<HTMLDivElement>(null)

  useEffect(() => {
    if (log.current) log.current.scrollTop = log.current.scrollHeight
  }, [stand.chat])

  function submit() {
    const message = draft.trim()
    if (!message) return
    sendChat({ standId: stand.id, text: message })
    setDraft("")
  }

  return (
    <section className="flex min-h-0 min-w-0 flex-1 flex-col" aria-label={`与${stand.name}的私聊`}>
      <header className={`flex shrink-0 items-center gap-2 pb-3 pt-6 sm:pt-8 ${roadmapFrame}`}>
        <Link to="/stands/$standId" params={{ standId: stand.id }} title="查看 Stand 详情" aria-label={`查看${stand.name}详情`}
          className="shrink-0 rounded-md transition-opacity hover:opacity-75 focus-visible:outline-2 focus-visible:outline-primary">
          <StandAvatar name={stand.name} character={stand.character} className="size-11" />
        </Link>
        <h1 className={`min-w-16 truncate ${roadmapTitle}`}>{stand.name}</h1>
      </header>
      <div ref={log} role="log" aria-label="私聊记录" className="min-h-0 flex-1 overflow-y-auto px-4">
        <div className="mx-auto max-w-conversation-input py-6">
          <StandChatLog stand={stand} />
        </div>
      </div>
      <div className="shrink-0 px-4 pb-20 pt-2 sm:px-6">
        <form className="mx-auto flex max-w-conversation-input items-end gap-2 rounded-2xl bg-surface-muted/70 p-2"
          onSubmit={(event) => { event.preventDefault(); submit() }}>
          <textarea rows={2} value={draft} onChange={(event) => setDraft(event.target.value)}
            aria-label={`给${stand.name}发消息`} placeholder={`给${stand.name}发消息…`}
            className="min-w-0 flex-1 resize-none rounded-md bg-transparent px-2 py-1.5 text-sm focus-visible:outline-2 focus-visible:outline-primary/50"
            onKeyDown={(event) => {
              if (event.key !== "Enter" || event.shiftKey || isIMEComposing(event)) return
              event.preventDefault()
              submit()
            }} />
          <Button type="submit" disabled={!draft.trim()}>发送</Button>
        </form>
      </div>
    </section>
  )
}
