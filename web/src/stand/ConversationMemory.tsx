import { useState } from "react"
import { Link } from "@tanstack/react-router"
import { ChevronRight, FileText, MessageSquare, Pencil } from "lucide-react"
import Markdown from "react-markdown"
import remarkGfm from "remark-gfm"
import { toast } from "sonner"
import { useMemoryFile, useMemoryFiles, useSaveMemoryFile, useSubscriptions } from "@/api/queries"
import { Button } from "@/components/ui/button"
import { FullscreenRuleEditor } from "@/components/fullscreen-rule-editor"
import { errorToast } from "@/lib/error-toast"
import { cn } from "@/lib/utils"
import type { Subscription } from "@/types/api"
import { whenLabel } from "./knowledge"
import { pageBody, sidebarRow, pageTitle } from "./layout"

// 知识库的「对话」区：对话的记忆跟着对话走，不在 workspace 这棵树里（交给别的 Stand 时也不搬）。
// 这里按对话列出，可以看、可以改；地址是 /knowledge?conversation=<对话>&file=<文件>。

const conversationName = (subscription: Subscription) => subscription.owner_name ? "我自己" : subscription.name || subscription.source.target
const fileTitle = (name: string) => name.replace(/\.md$/i, "")

/** 目录里的「对话」一组：选中的对话展开它的记忆文件 */
export function ConversationMemoryNav({ conversationId, file }: { conversationId?: string; file?: string }) {
  const subscriptions = useSubscriptions().data ?? []
  const files = useMemoryFiles(conversationId)
  if (!subscriptions.length) return null
  return (
    <section aria-label="对话的记忆" className="mt-4">
      <h2 className="px-2.5 pb-1 text-xs font-medium text-text-muted">对话</h2>
      <ul>
        {subscriptions.map(subscription => {
          const open = subscription.id === conversationId
          return (
            <li key={subscription.id}>
              <Link to="/knowledge" search={{ conversation: subscription.id }} activeOptions={{ exact: true, includeSearch: true }}
                title={conversationName(subscription)} className={sidebarRow}>
                <ChevronRight className={cn("size-3.5 shrink-0 text-text-muted", open && "rotate-90")} aria-hidden />
                <MessageSquare className="size-3.5 shrink-0 text-text-muted" aria-hidden />
                <span className="truncate">{conversationName(subscription)}</span>
              </Link>
              {open && (
                <ul className="pl-5">
                  {(files.data ?? []).map(({ name }) => (
                    <li key={name}>
                      <Link to="/knowledge" search={{ conversation: subscription.id, file: name }} aria-current={file === name ? "page" : undefined}
                        title={name} className={sidebarRow}>
                        <FileText className="size-3.5 shrink-0 text-text-muted" aria-hidden />
                        <span className="truncate">{fileTitle(name)}</span>
                      </Link>
                    </li>
                  ))}
                  {files.data?.length === 0 && <li className="px-2.5 py-1 text-xs text-text-muted">还没有记忆</li>}
                </ul>
              )}
            </li>
          )
        })}
      </ul>
    </section>
  )
}

/** 属于哪个对话：点了到那个对话 */
function ConversationLine({ subscription }: { subscription: Subscription }) {
  return (
    <Link to="/subscriptions/$subscriptionId" params={{ subscriptionId: subscription.id }}
      className="inline-flex min-w-0 items-center gap-1.5 text-xs text-text-muted hover:text-primary">
      <MessageSquare className="size-3.5 shrink-0" aria-hidden />
      <span className="truncate">对话 · {conversationName(subscription)} ›</span>
    </Link>
  )
}

export function ConversationMemoryView({ conversationId, file }: { conversationId: string; file?: string }) {
  const subscriptions = useSubscriptions()
  const subscription = subscriptions.data?.find(({ id }) => id === conversationId)
  if (!subscription) {
    return (
      <section className="min-h-0 min-w-0 flex-1 overflow-y-auto">
        <div className={pageBody}><p className="text-sm text-text-muted">{subscriptions.isLoading ? "读取中…" : "这个对话不存在，可能已被删除。"}</p></div>
      </section>
    )
  }
  return file ? <MemoryDocument key={`${conversationId}:${file}`} subscription={subscription} file={file} />
    : <MemoryList subscription={subscription} />
}

function MemoryList({ subscription }: { subscription: Subscription }) {
  const files = useMemoryFiles(subscription.id)
  return (
    <section aria-labelledby="conversation-memory" className="min-h-0 min-w-0 flex-1 overflow-y-auto">
      <div className={`space-y-4 ${pageBody}`}>
        <header className="space-y-2">
          <h1 id="conversation-memory" className={pageTitle}>{conversationName(subscription)}</h1>
          <ConversationLine subscription={subscription} />
        </header>
        {files.isLoading ? <p className="text-sm text-text-muted">读取中…</p>
          : files.error ? <p role="alert" className="text-sm text-destructive">读取失败：{files.error.message}</p>
            : !files.data?.length ? <p className="text-sm text-text-muted">这个对话还没有记忆。在对话的菜单里「初始化记忆」，或等它处理消息时自己记下。</p> : (
              <ul aria-label="对话的记忆" className="space-y-0.5">
                {files.data.map(({ name, modified }) => (
                  <li key={name}>
                    <Link to="/knowledge" search={{ conversation: subscription.id, file: name }}
                      className="flex min-w-0 items-center gap-3 rounded-lg px-2 py-2.5 hover:bg-surface-muted">
                      <FileText className="size-4 shrink-0 text-text-muted" aria-hidden />
                      <span className="min-w-0 flex-1 truncate text-sm font-medium">{fileTitle(name)}</span>
                      {modified && <span className="shrink-0 text-xs text-text-muted">{whenLabel(modified)}</span>}
                      <ChevronRight className="size-3.5 shrink-0 text-text-muted" aria-hidden />
                    </Link>
                  </li>
                ))}
              </ul>
            )}
      </div>
    </section>
  )
}

function MemoryDocument({ subscription, file }: { subscription: Subscription; file: string }) {
  const memory = useMemoryFile(subscription.id, file)
  const save = useSaveMemoryFile(subscription.id)
  const [editing, setEditing] = useState(false)
  const [draft, setDraft] = useState("")
  const content = memory.data?.content ?? ""
  const title = fileTitle(file)
  return (
    <article aria-labelledby="conversation-memory-document" className="min-h-0 min-w-0 flex-1 overflow-y-auto">
      <div className={`space-y-4 ${pageBody}`}>
        <header className="space-y-2">
          <div className="flex items-start justify-between gap-3">
            <h1 id="conversation-memory-document" className={pageTitle}>{title}</h1>
            {editing ? (
              <div className="flex shrink-0 gap-1">
                <Button type="button" variant="ghost" size="sm" onClick={() => setEditing(false)}>取消</Button>
                <Button type="button" size="sm" disabled={save.isPending} onClick={() => save.mutate({ name: file, content: draft }, {
                  onSuccess: () => {
                    setEditing(false)
                    void memory.refetch()
                    toast.success("已保存")
                  },
                  onError: (error) => errorToast(`保存失败：${error.message}`),
                })}>保存</Button>
              </div>
            ) : (
              <Button type="button" variant="ghost" size="sm" disabled={memory.isLoading || !!memory.error}
                onClick={() => { setDraft(content); setEditing(true) }}>
                <Pencil className="size-3.5" aria-hidden />编辑
              </Button>
            )}
          </div>
          <ConversationLine subscription={subscription} />
        </header>
        {editing ? (
          <FullscreenRuleEditor key={file} label={title} ariaLabel={`编辑${title}`} value={draft} onChange={setDraft} rows={14} />
        ) : memory.isLoading ? (
          <p className="text-sm text-text-muted">读取中…</p>
        ) : memory.error ? (
          <p role="alert" className="text-sm text-destructive">读取失败：{memory.error.message}</p>
        ) : content.trim() ? (
          <div className="prose prose-sm break-words text-text-secondary dark:prose-invert [&_table]:block [&_table]:overflow-x-auto">
            <Markdown remarkPlugins={[remarkGfm]}>{content}</Markdown>
          </div>
        ) : <p className="text-sm text-text-muted">还没写</p>}
      </div>
    </article>
  )
}
