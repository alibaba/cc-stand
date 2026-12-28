import { useState } from "react"
import { useNavigate, useRouterState } from "@tanstack/react-router"
import { ClipboardPaste, Link2 } from "lucide-react"
import { Button } from "@/components/ui/button"
import { Textarea } from "@/components/ui/input"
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
  const navigate = useNavigate()
  const hash = useRouterState({ select: state => state.location.hash })
  const invite = fromFragment(hash)
  const [value, setValue] = useState("")
  const [error, setError] = useState("")
  const invalid = "请粘贴完整的 cc-stand 邀请链接，包含 # 后的内容。"
  async function paste() {
    try {
      setValue(await navigator.clipboard.readText())
      setError("")
    } catch {
      setError("无法读取剪贴板，请手动粘贴到输入框。")
    }
  }
  return <div className="min-w-0 flex-1 overflow-y-auto bg-surface-muted px-3 py-6 sm:px-6 sm:py-10">
    <div className="mx-auto max-w-2xl space-y-4">
      <header className="flex items-center gap-2">
        <Link2 className="size-5 text-primary" aria-hidden />
        <h1 className="flex-1 text-lg font-semibold text-text-primary">{invite ? "共享界面" : "加入共享界面"}</h1>
        {invite && <Button variant="ghost" size="sm" onClick={() => void navigate({ to: "/a2ui/join", hash: "", replace: true })}>更换邀请</Button>}
      </header>
      {invite ? <RemoteSurface key={invite.href} invite={invite} /> :
        <form className="space-y-4 rounded-xl border border-border bg-surface p-5 shadow-sm" onSubmit={event => {
          event.preventDefault()
          const invites = value.split("\n").map(parseInvite).filter(Boolean)
          const next = invites.length === 1 && invites[0]
          if (!next) return setError(invalid)
          setError("")
          setValue("")
          void navigate({ to: "/a2ui/join", hash: encodeURIComponent(next.href), replace: true })
        }}>
          <p className="text-sm text-text-secondary">粘贴分享人发来的邀请链接。加入后，你的操作会提交给分享人。</p>
          <Textarea rows={3} value={value} onChange={event => { setValue(event.target.value); setError("") }} autoComplete="off"
            autoCapitalize="none" spellCheck={false} aria-label="邀请链接" placeholder="http://…/cc-stand/a2ui/#…" />
          {(error || (hash && !value)) && <p role="alert" className="text-xs text-destructive">{error || invalid}</p>}
          <div className="flex flex-wrap justify-end gap-2">
            <Button type="button" variant="secondary" onClick={paste}><ClipboardPaste className="size-4" />从剪贴板粘贴</Button>
            <Button type="submit" disabled={!value.trim()}>加入</Button>
          </div>
        </form>}
    </div>
  </div>
}
