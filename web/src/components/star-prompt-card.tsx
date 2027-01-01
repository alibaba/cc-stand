import { useEffect } from "react"
import { ExternalLink, Star, X } from "lucide-react"
import { toast } from "sonner"
import { useStarPromptDismiss, useStarPromptStar, useStarPromptStatus, useSubscriptions } from "@/api/queries"
import { Button } from "@/components/ui/button"
import { isIMEComposing } from "@/lib/ime"
import { useAppStore } from "@/stores/app-store"
import type { StarPromptStatus } from "@/types/api"

export function StarPromptCard() {
  const connected = useAppStore((s) => s.sseConnected)
  const subscriptions = useSubscriptions()
  const enabled = connected === true && !!subscriptions.data?.length
  const { data } = useStarPromptStatus(enabled)
  return enabled && data?.eligible ? <StarNotice status={data} /> : null
}

function StarNotice({ status }: { status: StarPromptStatus }) {
  const star = useStarPromptStar()
  const { mutate: dismiss, isPending: dismissing } = useStarPromptDismiss()
  const fallback = star.isError || star.data?.ok === false
  const web = status.mode === "web" || fallback
  const busy = star.isPending || dismissing

  useEffect(() => {
    if (busy) return
    function onKeyDown(event: KeyboardEvent) {
      if (event.key !== "Escape" || event.defaultPrevented || isIMEComposing(event)) return
      dismiss({ action: "later" })
    }
    window.addEventListener("keydown", onKeyDown)
    return () => window.removeEventListener("keydown", onKeyDown)
  }, [busy, dismiss])

  function support() {
    if (web) {
      window.open(status.repo_url, "_blank", "noopener,noreferrer")
      dismiss({ action: "opened_web" })
      return
    }
    star.mutate(undefined, {
      onSuccess: (result) => {
        if (result.starred) toast.success(`感谢支持！已为 ${status.repo_slug} 点亮 Star`)
      },
    })
  }

  if (dismissing) return null
  return (
    <aside aria-labelledby="star-prompt-title"
      className="fixed right-4 bottom-24 z-30 w-80 max-w-[calc(100vw-2rem)] rounded-xl border border-border bg-surface p-4 text-text-primary shadow-lg sm:bottom-20">
      <div className="flex items-center justify-between gap-2">
        <h2 id="star-prompt-title" className="text-sm font-semibold">喜欢 cc-stand 吗？</h2>
        <Button variant="ghost" size="icon" className="-mr-1.5 -my-1.5 size-7" aria-label="关闭提示，稍后再说"
          disabled={busy} onClick={() => dismiss({ action: "later" })}>
          <X className="size-4" aria-hidden />
        </Button>
      </div>
      <p className="mt-2 text-xs leading-5 text-text-secondary">
        cc-stand 是开源项目，如果它帮到了你，点个 GitHub Star 能让更多开发者发现它。
      </p>
      {fallback && (
        <p role="status" className="mt-2 text-xs leading-5 text-text-secondary">
          未检测到已登录的 gh，可直接在浏览器打开 GitHub 点亮 Star
        </p>
      )}
      <div className="mt-3 flex flex-wrap items-center gap-1">
        <Button size="sm" loading={star.isPending} onClick={support}>
          {web ? <><ExternalLink className="size-3.5" aria-hidden />前往 GitHub Star</>
            : star.isPending ? "正在 Star…" : <><Star className="size-3.5" aria-hidden />一键 Star</>}
        </Button>
        <Button size="sm" variant="ghost" disabled={busy} onClick={() => dismiss({ action: "later" })}>稍后再说</Button>
        <Button size="sm" variant="ghost" className="px-1 text-text-muted" disabled={busy}
          onClick={() => dismiss({ action: "never" }, {
            onError: () => toast.error("未能保存选择，下次可能再次提示"),
          })}>不再提示</Button>
      </div>
    </aside>
  )
}
