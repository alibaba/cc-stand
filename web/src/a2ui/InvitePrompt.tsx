import { Dialog, DialogContent, DialogTitle, DialogTrigger } from "@/components/ui/dialog"
import { singleInvite } from "./invite"
import { RemoteSurface } from "./RemoteSurface"

export function InvitePrompt({ text }: { text: string }) {
  const invite = singleInvite(text)
  if (!invite) return null
  return <Dialog key={invite.href}>
    <div className="mx-4 mb-1 flex items-center gap-2 border-t border-border/60 text-xs">
      <span className="min-w-0 flex-1 truncate text-text-muted" title={invite.host}>来自 {invite.host}</span>
      <DialogTrigger type="button" className="shrink-0 cursor-pointer py-2 font-medium text-primary hover:underline">
        打开邀请
      </DialogTrigger>
    </div>
    <DialogContent className="w-[calc(100vw-1.5rem)] max-w-2xl p-3 sm:p-5" aria-describedby={undefined}
      onEscapeKeyDown={event => {
        if (event.target instanceof Element && event.target.closest('[role="menu"]')) event.preventDefault()
      }}>
      <DialogTitle className="mb-1 px-1 pr-9 text-base">收到的邀请</DialogTitle>
      <div className="min-h-0 overflow-y-auto">
        <RemoteSurface invite={invite} />
      </div>
    </DialogContent>
  </Dialog>
}
