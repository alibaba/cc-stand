import { useRouterState } from "@tanstack/react-router"
import { parseInvite } from "./invite"
import { RemoteSurface } from "./RemoteSurface"

function fromFragment(hash: string) {
  try {
    return parseInvite(decodeURIComponent(hash))
  } catch {
    return undefined
  }
}

export function JoinPage() {
  const hash = useRouterState({ select: state => state.location.hash })
  const invite = fromFragment(hash)
  return <div className="min-w-0 flex-1 overflow-y-auto bg-surface-muted px-3 py-6 sm:px-6 sm:py-10">
    <div className="mx-auto max-w-2xl">
      <h1 className="mb-4 text-lg font-semibold text-text-primary">收到的邀请</h1>
      {invite ? <RemoteSurface key={invite.href} invite={invite} /> :
        <p role="alert" className="text-sm text-text-secondary">邀请链接不完整。请从原消息重新打开，或将完整链接粘贴到对话输入框。</p>}
    </div>
  </div>
}
