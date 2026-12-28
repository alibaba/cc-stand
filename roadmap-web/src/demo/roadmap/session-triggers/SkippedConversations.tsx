import { useId } from "react"
import { Link } from "@tanstack/react-router"
import { toast } from "sonner"
import { Button } from "@/components/ui/button"
import { errorToast } from "@/lib/error-toast"
import { formatRelativeTime } from "@/lib/time"
import { useAdoptConversation, useConversationRules, useSkippedConversations } from "./api"
import type { SkippedConversation } from "./backend"
import { kindLabels, missingLabels } from "./conversation-rules"

// 未自动建立的对话：规则写明不建立的，和名字、人数查不到判不了的，分开写。只有属性，没有消息内容。

export function SkippedConversations() {
  const titleId = useId()
  const items = useSkippedConversations()
  const ruled = useConversationRules().some(({ enabled, admission }) => enabled && admission)
  if (!items.length && !ruled) return null
  const skipped = items.filter(({ reason }) => reason === "skip")
  const unknown = items.filter(({ reason }) => reason === "unknown")
  return (
    <section aria-labelledby={titleId} className="space-y-3 pt-3">
      <header>
        <h2 id={titleId} className="text-sm font-semibold">未自动建立的对话</h2>
        <p className="mt-0.5 text-xs text-text-muted">里面 @ 你的消息没有处理。要处理就建立它，不受规则阻拦；没建立期间的消息没有另存。</p>
      </header>
      {!items.length && <p className="rounded-xl bg-surface-muted/40 px-4 py-3 text-sm text-text-muted">还没有。</p>}
      {skipped.length > 0 && <SkippedGroup title={`规则写明不建立的 ${skipped.length} 个`} items={skipped} />}
      {unknown.length > 0 && <SkippedGroup title={`判不了的 ${unknown.length} 个，先不建立，下次看到再判`} items={unknown} />}
    </section>
  )
}

function SkippedGroup({ title, items }: { title: string; items: SkippedConversation[] }) {
  const titleId = useId()
  const adopt = useAdoptConversation()
  return (
    <div role="group" aria-labelledby={titleId} className="rounded-xl bg-surface-muted/40 px-4 py-3">
      <h3 id={titleId} className="text-xs font-semibold text-text-secondary">{title}</h3>
      <ul className="mt-1 divide-y divide-border/50">
        {items.map(item => (
          <li key={item.conversation_id} className="flex min-h-12 items-center gap-3 py-2">
            <span className="min-w-0 flex-1">
              <span className="block truncate text-sm">{item.name}</span>
              <span className="block text-xs text-text-muted">{[
                kindLabels[item.kind], item.member_count !== undefined && `${item.member_count} 人`,
                item.reason === "skip" ? `规则「${item.rule_name}」不建立` : `停在规则「${item.rule_name}」：${item.missing.map(attr => missingLabels[attr]).join("、")}`,
                item.times > 1 && `看到 ${item.times} 次`, formatRelativeTime(item.last_seen_at),
              ].filter(Boolean).join(" · ")}</span>
            </span>
            <Button variant="secondary" size="sm" className="shrink-0" aria-label={`建立对话：${item.name}`} disabled={adopt.isPending}
              onClick={() => adopt.mutate(item, { onSuccess: ({ name }) => toast.success(`已建立「${name}」`), onError: error => errorToast(`没有建立：${error.message}`) })}>建立对话</Button>
          </li>
        ))}
      </ul>
    </div>
  )
}

/** 动态页的一条提示：合在一起说有几个，不逐个提醒 */
export function SkippedConversationsHint() {
  const count = useSkippedConversations().length
  if (!count) return null
  return (
    <Link to="/conversation-defaults" className="mb-4 block rounded-lg bg-surface-muted/50 px-3.5 py-2 text-xs text-text-secondary hover:text-primary">
      有 {count} 个新对话没有自动建立 ›
    </Link>
  )
}
