import { useEffect, useRef, useState } from "react"
import { Link, useParams } from "@tanstack/react-router"
import { Sparkles, SquarePen } from "lucide-react"
import { StandAvatar } from "@/components/stand-avatar"
import { Sidebar } from "@/components/sidebar/sidebar"
import { Button } from "@/components/ui/button"
import { EmptyState } from "@/components/ui/empty-state"
import { errorToast } from "@/lib/error-toast"
import { isIMEComposing } from "@/lib/ime"
import type { Stand } from "./stands"
import { StandChatLog } from "./StandChatLog"
import { useNewStandChat, useSendStandChat, useStandChat } from "./chat"
import { useStand, useStands } from "./api"
import { pageFrame, pageTitle } from "./layout"

// 和 Stand 对话的整页：与浮标里是同一次对话，地方大一些。
export function StandChatPage() {
  const { standId } = useParams({ from: "/stand-chats/$standId" })
  const stand = useStand(standId)
  const loading = useStands().length === 0

  return (
    <div className="flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden sm:flex-row">
      <Sidebar stackedOnMobile />
      {stand ? <StandChat key={stand.id} stand={stand} /> : loading ? <div className="flex-1" aria-busy="true" /> : (
        <div className="flex flex-1 items-center justify-center">
          <EmptyState icon={Sparkles} title="找不到这个 Stand" description="从左侧选择一个 Stand。" />
        </div>
      )}
    </div>
  )
}

function StandChat({ stand }: { stand: Stand }) {
  const [draft, setDraft] = useState("")
  const chat = useStandChat(stand.id)
  const sendChat = useSendStandChat(stand.id)
  const newChat = useNewStandChat()
  const items = chat.data?.items ?? []
  const busy = items.some(item => item.status === "queued" || item.status === "processing")
  const log = useRef<HTMLDivElement>(null)

  useEffect(() => {
    if (log.current) log.current.scrollTop = log.current.scrollHeight
  }, [items.length, items[items.length - 1]?.updated_at])

  function submit() {
    const message = draft.trim()
    if (!message || sendChat.isPending) return
    sendChat.mutate(message, {
      onSuccess: () => setDraft(""),
      onError: (error) => errorToast(`没发出去：${error.message}`),
    })
  }

  return (
    <section className="flex min-h-0 min-w-0 flex-1 flex-col" aria-label={`与${stand.name}的对话`}>
      <header className={`flex shrink-0 items-center gap-2 pb-3 pt-6 sm:pt-8 ${pageFrame}`}>
        <Link to="/stands/$standId" params={{ standId: stand.id }} title="查看 Stand 详情" aria-label={`查看${stand.name}详情`}
          className="shrink-0 rounded-md transition-opacity hover:opacity-75 focus-visible:outline-2 focus-visible:outline-primary">
          <StandAvatar name={stand.name} character={stand.character} placeholder={stand.placeholder} className="size-11" />
        </Link>
        <h1 className={`min-w-16 flex-1 truncate ${pageTitle}`}>{stand.name}</h1>
        <Button variant="ghost" size="sm" disabled={newChat.isPending || busy || !items.length}
          title="之前的内容不再显示，它从头开始"
          onClick={() => newChat.mutate(stand.id, { onError: (error) => errorToast(`没开成：${error.message}`) })}>
          <SquarePen className="size-3.5" aria-hidden />开新对话
        </Button>
      </header>
      <div ref={log} role="log" aria-label="对话记录" className="min-h-0 flex-1 overflow-y-auto px-4">
        <div className="mx-auto max-w-conversation-input py-6">
          {chat.isError ? <p role="alert" className="py-6 text-center text-sm text-destructive">读取失败：{chat.error.message}</p>
            : <StandChatLog stand={stand} items={items}
              empty={chat.isLoading ? "读取中…" : "还没有说过话。它在自己的目录和工作指南下回答。"} />}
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
          <Button type="submit" disabled={!draft.trim() || sendChat.isPending}>发送</Button>
        </form>
      </div>
    </section>
  )
}
