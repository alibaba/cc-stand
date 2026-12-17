import { useState } from "react"
import { Link, useNavigate } from "@tanstack/react-router"
import { Maximize2 } from "lucide-react"
import { useSubscriptions } from "@/api/queries"
import { CcStandMark } from "@/components/cc-stand-mark"
import { Timeline } from "@/components/timeline/timeline"
import { Dialog, DialogContent, DialogDescription, DialogTitle, DialogTrigger } from "@/components/ui/dialog"

export function GlobalAssistant({ showConversationLink = false }: { showConversationLink?: boolean }) {
  const [open, setOpen] = useState(false)
  const navigate = useNavigate()
  const subscriptions = useSubscriptions()
  const ownConversation = subscriptions.data?.find((subscription) => subscription.owner_name)

  return (
    <Dialog modal={false} open={open} onOpenChange={setOpen}>
      <DialogTrigger asChild>
        {/* 浮标用 CC 标志；点开是「我自己」会话，直接给助理发消息 */}
        <button type="button" aria-label="全局助理" title="全局助理"
          className="fixed right-4 bottom-4 z-30 grid size-14 cursor-pointer place-items-center rounded-2xl drop-shadow-[0_2px_6px_rgba(31,59,58,0.25)] transition-transform duration-100 hover:-translate-y-0.5 active:translate-y-0.5 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-primary">
          <CcStandMark className="size-14" />
        </button>
      </DialogTrigger>
      <DialogContent className="right-4 bottom-20 left-auto top-auto h-[min(38rem,calc(100dvh-6rem))] max-h-none w-[calc(100vw-2rem)] max-w-[28rem] translate-x-0 translate-y-0 overflow-hidden border-0 p-0 shadow-xl ring-1 ring-border/40">
        <div className="flex min-h-12 shrink-0 items-center justify-between gap-2 pl-4 pr-12">
          <DialogTitle>{showConversationLink ? "我自己" : "全局助理"}</DialogTitle>
          {showConversationLink && ownConversation && (
            <Link to="/subscriptions/$subscriptionId" params={{ subscriptionId: ownConversation.id }}
              aria-label="展开完整会话" title="展开完整会话" onClick={() => setOpen(false)}
              className="grid size-7 shrink-0 place-items-center rounded-md text-text-muted hover:bg-surface-muted hover:text-text-primary">
              <Maximize2 className="size-4" aria-hidden />
            </Link>
          )}
        </div>
        <DialogDescription className="sr-only">通过「我自己」会话给助理发消息。</DialogDescription>
        {ownConversation ? (
          <Timeline subscription={ownConversation} agentOnly onOpenMission={(mission) => {
            setOpen(false)
            void navigate({ to: "/subscriptions/$subscriptionId", params: { subscriptionId: ownConversation.id }, search: { mission } })
          }} />
        ) : (
          <p className="px-4 py-5 text-sm text-text-muted" role="status">
            {subscriptions.isPending ? "正在加载会话…" : "当前没有可用的「我自己」会话。"}
          </p>
        )}
      </DialogContent>
    </Dialog>
  )
}
