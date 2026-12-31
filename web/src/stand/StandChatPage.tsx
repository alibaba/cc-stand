import { useEffect, useRef, useState } from "react"
import { Link, useParams } from "@tanstack/react-router"
import { Sparkles, Square, SquarePen } from "lucide-react"
import { useInterruptItem } from "@/api/queries"
import { SurfaceDock } from "@/a2ui/SurfaceFrame"
import { StandAvatar } from "@/components/stand-avatar"
import { Sidebar } from "@/components/sidebar/sidebar"
import { Button } from "@/components/ui/button"
import { EmptyState } from "@/components/ui/empty-state"
import { errorToast } from "@/lib/error-toast"
import type { Stand } from "./stands"
import { newChatHint, StandChatLog, useStandChatLog } from "./StandChatLog"
import { useNewStandChat, useStandChat } from "./chat"
import { UnifiedComposer } from "@/components/composer/composer"
import { useStand, useStands } from "./api"
import { pageFrame, pageTitle } from "./layout"
import { ConfirmAction } from "@/components/ui/confirm-action"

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

export function StandChat({ stand, compact = false }: { stand: Stand; compact?: boolean }) {
  const chat = useStandChat(stand.id)
  const newChat = useNewStandChat()
  const [confirmNew, setConfirmNew] = useState(false)
  const items = chat.data?.items ?? []
  const chatLog = useStandChatLog(stand.id, items, chat.data?.session_id, !!chat.data)
  const busy = items.some(item => item.status === "queued" || item.status === "processing")
  const running = items.find(item => item.status === "processing" && !item.steered_to) ?? null
  const interrupt = useInterruptItem()
  const log = useRef<HTMLDivElement>(null)

  useEffect(() => {
    if (log.current) log.current.scrollTop = log.current.scrollHeight
  }, [items.length, items[items.length - 1]?.updated_at])

  return (
    <section className="flex min-h-0 min-w-0 flex-1 flex-col" aria-label={`与${stand.name}的对话`}>
      <header className={compact ? "flex shrink-0 flex-wrap items-center justify-end gap-2 px-2 pt-1" : `flex shrink-0 flex-wrap items-center gap-2 pb-3 pt-4 sm:pt-5 ${pageFrame}`}>
        {!compact && <Link to="/stands/$standId" params={{ standId: stand.id }} title="Stand 配置" aria-label={`打开${stand.name}的配置`}
          className="shrink-0 rounded-md transition-opacity hover:opacity-75 focus-visible:outline-2 focus-visible:outline-primary">
          <StandAvatar name={stand.name} character={stand.character} placeholder={stand.placeholder} className="size-11" />
        </Link>}
        {!compact && <div className="min-w-16 flex-1"><h1 className={`truncate ${pageTitle}`}>{stand.name}</h1>
          <p className="truncate text-xs text-text-muted">只与 Stand 对话</p>
        </div>}
        {running && (
          <Button variant="ghost" size="sm" disabled={interrupt.isPending} title="停止这一轮"
            onClick={() => interrupt.mutate({ id: running.id }, { onError: (error) => errorToast(`没停下来：${error.message}`) })}>
            <Square className="size-3 fill-current" aria-hidden />停止
          </Button>
        )}
        <Button variant="ghost" size="sm" disabled={newChat.isPending || busy || (!items.length && !chatLog.cards.size)}
          title={newChatHint}
          onClick={() => setConfirmNew(true)}>
          <SquarePen className="size-3.5" aria-hidden />新对话
        </Button>
        <Link to="/stands/$standId" params={{ standId: stand.id }} className="rounded-md border border-border px-2.5 py-1 text-xs text-text-secondary hover:bg-surface-muted">Stand 配置</Link>
        {confirmNew && <ConfirmAction title="新建对话" description={"重新开始与「" + stand.name + "」的对话？" + newChatHint + "。"}
          pending={newChat.isPending} onCancel={() => setConfirmNew(false)} confirm="新建对话"
          onConfirm={() => newChat.mutate(stand.id, { onSettled: () => setConfirmNew(false), onError: error => errorToast("新建对话失败，" + error.message) })} />}
      </header>
      <SurfaceDock ref={log} compact={compact} role="log" aria-label="对话记录" className="min-h-0 flex-1 overflow-y-auto px-4">
        <div className={compact ? "mx-auto max-w-conversation-input py-2" : "mx-auto max-w-conversation-input py-6"}>
          {chat.isError ? <p role="alert" className="py-6 text-center text-sm text-destructive">读取失败：{chat.error.message}</p>
            : <StandChatLog stand={stand} {...chatLog} compact={compact}
              empty={chat.isLoading ? "读取中…" : "还没有说过话。它在自己的目录和工作指南下回答。"} />}
        </div>
      </SurfaceDock>
      {/* 和订阅对话同一个输入框：图片、粘贴截图、Enter 发送、回复中再发会并进这一轮 */}
      <UnifiedComposer stand={stand} activeItem={running} compact={compact} />
    </section>
  )
}
