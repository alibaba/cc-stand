import { useEffect, useRef, useState, type FormEvent } from "react"
import { Link, useNavigate } from "@tanstack/react-router"
import { Loader2, Search, Star, User, Users } from "lucide-react"
import { toast } from "sonner"
import { fetchTopConversations, initSubscriptionMemory, searchGroup, searchPerson, useCreateSubscription, useStatus } from "@/api/queries"
import type { SubscriptionSource } from "@/types/api"
import { errorToast } from "@/lib/error-toast"
import { cn } from "@/lib/utils"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Dialog, DialogContent, DialogDescription, DialogTitle } from "@/components/ui/dialog"

// 北极星的「添加对话」：选平台（只有一个时不显示）、找人 / 群 / 我置顶的，选中后只填名称。
// 建好的对话按对话规则、没有符合的按新私聊 / 新群聊的默认规则处理，要改到对话的 cc-stand 面板里改。正式产品仍用 AddSubscriptionDialog。

type Kind = "person" | "group" | "top"
type Candidate = { key: string; label: string; detail: string; source: SubscriptionSource }

const kinds: { value: Kind; label: string }[] = [
  { value: "person", label: "人" },
  { value: "group", label: "群" },
  { value: "top", label: "我置顶的" },
]

/** 平台在界面上的叫法 */
function platformLabel(type: string, fallback: string) {
  if (type.startsWith("dingtalk")) return "钉钉"
  if (type === "feishu" || type === "lark") return "飞书"
  return fallback
}

/** 和 CC 编辑器同样子的选择块 */
export function Chips<T extends string>({ label, options, value, onChange }: { label: string; options: { value: T; label: string }[]; value: T; onChange: (value: T) => void }) {
  return (
    <div role="radiogroup" aria-label={label} className="flex flex-wrap gap-1.5">
      {options.map(option => (
        <label key={option.value} className="flex min-h-8 cursor-pointer items-center rounded-md px-2.5 text-sm ring-1 ring-border/70 hover:bg-surface-muted has-[:checked]:bg-primary-soft has-[:checked]:text-primary has-[:checked]:ring-primary/40 has-[:focus-visible]:outline-2 has-[:focus-visible]:outline-primary">
          <input type="radio" className="sr-only" checked={value === option.value} onChange={() => onChange(option.value)} />
          {option.label}
        </label>
      ))}
    </div>
  )
}

export function AddConversationDialog({ open, onOpenChange }: { open: boolean; onOpenChange: (open: boolean) => void }) {
  const instances = useStatus().data?.platform_instances ?? []
  const [platform, setPlatform] = useState("")
  const current = instances.find(({ name }) => name === platform) ?? instances[0]
  const [kind, setKind] = useState<Kind>("person")
  const [query, setQuery] = useState("")
  const [searched, setSearched] = useState("")
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState("")
  const [results, setResults] = useState<Candidate[]>([])
  const [picked, setPicked] = useState<Candidate | null>(null)
  const [name, setName] = useState("")
  const [readRecent, setReadRecent] = useState(true)
  const generation = useRef(0)
  const create = useCreateSubscription()
  const navigate = useNavigate()

  function reset() {
    generation.current += 1
    setKind("person"); setQuery(""); setSearched(""); setLoading(false); setError(""); setResults([]); setPicked(null); setName(""); setReadRecent(true)
  }

  function close(next: boolean) {
    onOpenChange(next)
    if (!next) reset()
  }

  async function load(nextKind: Kind, text: string) {
    if (!current) return
    const ticket = ++generation.current
    setLoading(true); setError(""); setSearched(text)
    try {
      const found: Candidate[] = nextKind === "person"
        ? (await searchPerson(text, current.name)).map(person => ({ key: person.openDingTalkId || person.userId, label: person.name, detail: person.department,
            source: { type: "user", target: person.name, target_open_id: person.openDingTalkId, profile: person.profile ?? "" } as SubscriptionSource }))
        : nextKind === "group"
          ? (await searchGroup(text, current.name)).map(group => ({ key: group.openConversationId, label: group.title, detail: `${group.memberCount} 人`,
              source: { type: "group", target: group.title, conversation_id: group.openConversationId, profile: group.profile ?? "" } as SubscriptionSource }))
          : (await fetchTopConversations(50, false, current.name)).map(conversation => ({ key: conversation.id, label: conversation.title,
              detail: conversation.source.type === "group" ? "群" : "单聊", source: conversation.source }))
      if (ticket === generation.current) setResults(found)
    } catch (cause) {
      if (ticket === generation.current) setError(`没搜成：${cause instanceof Error ? cause.message : String(cause)}`)
    } finally {
      if (ticket === generation.current) setLoading(false)
    }
  }

  // 「我置顶的」不用输入，切过去就拉
  useEffect(() => {
    if (open && kind === "top") void load("top", "")
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, kind, current?.name])

  function search(event: FormEvent) {
    event.preventDefault()
    if (query.trim()) void load(kind, query.trim())
  }

  function add() {
    if (!picked || !current) return
    create.mutate({ name: name.trim() || picked.label, platform: current.name, source: picked.source }, {
      onSuccess: (subscription) => {
        if (readRecent) initSubscriptionMemory(subscription.id, { async: true }).catch(() => undefined)
        toast.success(`已添加「${subscription.name}」`)
        close(false)
        void navigate({ to: "/subscriptions/$subscriptionId", params: { subscriptionId: subscription.id } })
      },
      onError: (cause) => errorToast(`添加失败：${cause.message}`),
    })
  }

  const isGroup = picked?.source.type === "group"
  const KindIcon = (candidate: Candidate) => candidate.source.type === "group" ? Users : User

  return (
    <Dialog open={open} onOpenChange={close}>
      <DialogContent className="max-w-lg">
        <DialogTitle>添加对话</DialogTitle>
        <DialogDescription className="sr-only">找一个人或群，添加成对话。</DialogDescription>
        {!picked ? (
          <div className="mt-3 space-y-3">
            {instances.length > 1 && (
              <Chips label="平台" value={current?.name ?? ""} onChange={setPlatform}
                options={instances.map(instance => ({ value: instance.name, label: platformLabel(instance.type, instance.display_name) }))} />
            )}
            <Chips label="找什么" value={kind} onChange={(next) => { setKind(next); setResults([]); setSearched(""); setError("") }} options={kinds} />
            {kind !== "top" && (
              <form onSubmit={search} className="flex gap-2">
                <Input autoFocus value={query} onChange={event => setQuery(event.target.value)} aria-label={kind === "person" ? "找人" : "找群"} />
                <Button type="submit" disabled={!query.trim() || loading}><Search className="size-4" aria-hidden />搜索</Button>
              </form>
            )}
            <div className="min-h-24">
              {loading ? <p className="flex items-center gap-2 py-6 text-sm text-text-muted"><Loader2 className="size-4 animate-spin" aria-hidden />正在找…</p>
                : error ? <p className="py-6 text-sm text-destructive">{error}</p>
                : results.length ? (
                  <ul aria-label="结果" className="max-h-72 space-y-0.5 overflow-y-auto">
                    {results.map(candidate => {
                      const Icon = kind === "top" ? Star : KindIcon(candidate)
                      return (
                        <li key={candidate.key}>
                          <button type="button" onClick={() => { setPicked(candidate); setName(candidate.label) }}
                            className="flex w-full min-w-0 items-center gap-2.5 rounded-md px-2 py-2 text-left hover:bg-surface-muted">
                            <Icon className="size-4 shrink-0 text-text-muted" aria-hidden />
                            <span className="min-w-0 flex-1 truncate text-sm">{candidate.label}</span>
                            <span className="shrink-0 text-xs text-text-muted">{candidate.detail}</span>
                          </button>
                        </li>
                      )
                    })}
                  </ul>
                )
                : kind === "top" ? <p className="py-6 text-sm text-text-muted">没有置顶的对话可加。</p>
                : searched ? <p className="py-6 text-sm text-text-muted">没找到「{searched}」。</p>
                : null}
            </div>
          </div>
        ) : (
          <div className="mt-3 space-y-4">
            <div className={cn("flex items-center gap-2 rounded-lg bg-surface-muted/60 px-3 py-2 text-sm")}>
              {isGroup ? <Users className="size-4 text-text-muted" aria-hidden /> : <User className="size-4 text-text-muted" aria-hidden />}
              <span className="min-w-0 flex-1 truncate">{picked.label}<span className="ml-2 text-xs text-text-muted">{isGroup ? "群" : "单聊"}</span></span>
              <button type="button" className="text-xs text-primary hover:underline" onClick={() => setPicked(null)}>重新选择</button>
            </div>
            <label className="block space-y-1 text-sm">
              <span>名称</span>
              <Input value={name} onChange={event => setName(event.target.value)} />
            </label>
            {/* 怎么处理：按对话规则或默认规则，建好后在对话的 cc-stand 面板里改；写着不建立的规则不拦手动添加 */}
            <Link to="/conversation-defaults" onClick={() => close(false)} className="block text-xs text-text-secondary hover:text-primary">
              有符合的对话规则就照它的写法建，没有就按{isGroup ? "新群聊" : "新私聊"}的默认规则 ›
            </Link>
            <label className="flex items-center gap-2 text-sm text-text-secondary">
              <input type="checkbox" className="size-4 accent-primary" checked={readRecent} onChange={event => setReadRecent(event.target.checked)} />
              先读一遍最近的消息
            </label>
            <div className="flex justify-end gap-2">
              <Button variant="ghost" onClick={() => close(false)}>取消</Button>
              <Button onClick={add} loading={create.isPending}>添加</Button>
            </div>
          </div>
        )}
      </DialogContent>
    </Dialog>
  )
}
