import * as React from "react"
import { Link, useParams } from "@tanstack/react-router"
import { ChevronRight, FolderOpen, MessageCircle, Plus } from "lucide-react"
import { toast } from "sonner"
import { useConfig, useSubscriptions } from "@/api/queries"
import { standLabel, useCCList, usePatchStand, useStands, type CCRule, type StandInfo } from "@/api/stands"
import { ActivityList } from "@/components/stand/activity-list"
import { MarkdownFileEditor } from "@/components/stand/markdown-file-editor"
import { NewStandDialog } from "@/components/stand/new-stand-dialog"
import { StandAvatar } from "@/components/stand/stand-avatar"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { errorToast } from "@/lib/error-toast"

/** Stand 目录下的文件路径；根 Stand 的 path 为 "" */
export function standFile(stand: Pick<StandInfo, "path">, file: string): string {
  return stand.path ? `${stand.path}/${file}` : file
}

function Section({ title, hint, action, children }: { title: string; hint?: string; action?: React.ReactNode; children: React.ReactNode }) {
  return (
    <section aria-label={title} className="space-y-2">
      <div className="flex items-baseline gap-2">
        <h2 className="text-sm font-semibold text-text-primary">{title}</h2>
        {hint && <span className="text-xs text-text-muted">{hint}</span>}
        {action && <div className="ml-auto">{action}</div>}
      </div>
      {children}
    </section>
  )
}

function excerpt(text: string | undefined, max = 80): string {
  const line = (text ?? "").replace(/\s+/g, " ").trim()
  return line.length > max ? `${line.slice(0, max)}…` : line
}

function CCRow({ rule, conversation }: { rule: CCRule; conversation: string }) {
  return (
    <li>
      <Link
        to="/subscriptions/$subscriptionId"
        params={{ subscriptionId: rule.source.ref }}
        className="flex items-start gap-3 px-3 py-2.5 text-sm hover:bg-surface-muted"
      >
        <div className="min-w-0 flex-1 space-y-0.5">
          <div className="flex flex-wrap items-center gap-2">
            <span className="truncate font-medium text-text-primary">{conversation}</span>
            <Badge className={rule.takeover ? "bg-primary-soft text-primary" : "bg-surface-muted text-text-secondary"}>
              {rule.takeover ? "接管" : "叠加"}
            </Badge>
            {rule.state === "paused" && <Badge className="bg-surface-muted text-text-muted">已暂停</Badge>}
          </div>
          <div className="truncate text-xs text-text-muted">
            工作子目录 <span className="font-mono">{rule.folder || "（未指定）"}</span>
          </div>
          {rule.prompt && <div className="truncate text-xs text-text-secondary">{excerpt(rule.prompt)}</div>}
        </div>
        <ChevronRight className="mt-0.5 h-4 w-4 shrink-0 text-text-muted" aria-hidden />
      </Link>
    </li>
  )
}

function StandCCList({ standId }: { standId: string }) {
  const { rules, isLoading, error } = useCCList({ stand_id: standId })
  const { data: subscriptions } = useSubscriptions()
  const name = (id: string) => subscriptions?.find((s) => s.id === id)?.name ?? id
  if (isLoading) return <p className="text-sm text-text-muted">读取中…</p>
  if (error) return <p role="alert" className="text-sm text-destructive">读取失败：{error instanceof Error ? error.message : String(error)}</p>
  if (rules.length === 0) return <p className="text-sm text-text-muted">还没有对话交给它。在对话的设置里可以把对话交给这个 Stand。</p>
  const sorted = [...rules].sort((a, b) => Number(!!b.takeover) - Number(!!a.takeover))
  return (
    <ul className="divide-y divide-border rounded-md border border-border bg-surface">
      {sorted.map((rule) => <CCRow key={rule.id} rule={rule} conversation={name(rule.source.ref)} />)}
    </ul>
  )
}

function StandAgents({ stand }: { stand: StandInfo }) {
  const { data: config } = useConfig()
  const patch = usePatchStand()
  const [proxy, setProxy] = React.useState(stand.proxy_agent ?? "")
  const [execution, setExecution] = React.useState(stand.execution_agent ?? "")
  React.useEffect(() => {
    setProxy(stand.proxy_agent ?? "")
    setExecution(stand.execution_agent ?? "")
  }, [stand.id, stand.proxy_agent, stand.execution_agent])

  const configured = Object.keys(config?.agents ?? {}).sort()
  const dirty = proxy !== (stand.proxy_agent ?? "") || execution !== (stand.execution_agent ?? "")

  const save = () => {
    patch.mutate(
      { id: stand.id, proxy_agent: proxy, execution_agent: execution },
      {
        onSuccess: () => toast.success("已保存 Agent 设置"),
        onError: (err) => errorToast(err instanceof Error ? err.message : "保存失败"),
      },
    )
  }

  const field = (label: string, value: string, onChange: (v: string) => void) => {
    // 当前值不在已配置列表里（例如只是已注册）也要能显示出来
    const names = value && !configured.includes(value) ? [value, ...configured] : configured
    return (
      <label className="flex items-center gap-2">
        <span className="w-20 shrink-0 text-text-muted">{label}</span>
        <select
          aria-label={`${label} Agent`}
          className="h-8 min-w-40 rounded-md border border-border bg-surface px-2 text-sm"
          value={value}
          onChange={(e) => onChange(e.target.value)}
        >
          <option value="">默认</option>
          {names.map((n) => <option key={n} value={n}>{n}</option>)}
        </select>
      </label>
    )
  }

  return (
    <div className="space-y-2 rounded-md border border-border bg-surface px-3 py-2 text-sm">
      {field("Proxy", proxy, setProxy)}
      {field("Execution", execution, setExecution)}
      <div className="flex justify-end gap-2">
        {dirty && (
          <Button variant="ghost" size="sm" onClick={() => { setProxy(stand.proxy_agent ?? ""); setExecution(stand.execution_agent ?? "") }}>
            还原
          </Button>
        )}
        <Button size="sm" onClick={save} disabled={!dirty || patch.isPending} loading={patch.isPending}>保存</Button>
      </div>
    </div>
  )
}

export function StandPage() {
  const { standId } = useParams({ strict: false }) as { standId?: string }
  const { stands, isLoading, error } = useStands()
  const [creating, setCreating] = React.useState(false)
  const stand = stands.find((s) => s.id === standId)
  const parent = stand?.parent_id ? stands.find((s) => s.id === stand.parent_id) : undefined
  const children = stand ? stands.filter((s) => s.parent_id === stand.id) : []

  if (isLoading) return <div role="status" className="p-6 text-sm text-text-muted">读取中…</div>
  if (error) {
    return <div role="alert" className="p-6 text-sm text-destructive">读取失败：{error instanceof Error ? error.message : String(error)}</div>
  }
  if (!stand) {
    return (
      <div className="space-y-2 p-6 text-sm">
        <p className="text-text-secondary">找不到这个 Stand（{standId}），可能已被删除或移出 workspace。</p>
        <Link to="/stands" className="text-primary hover:underline">回到 Stand 列表</Link>
      </div>
    )
  }

  return (
    <div className="min-h-0 flex-1 overflow-auto p-4 md:p-6">
      <div className="mx-auto max-w-4xl space-y-6">
        <header className="flex flex-wrap items-start gap-3">
          <StandAvatar stand={stand} size="lg" />
          <div className="min-w-0 flex-1">
            <h1 className="truncate text-xl font-semibold text-text-primary">{standLabel(stand)}</h1>
            <div className="mt-0.5 flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-text-muted">
              <span className="font-mono">{stand.path || "/"}</span>
              {parent && (
                <span>
                  上级{" "}
                  <Link to="/stands/$standId" params={{ standId: parent.id }} className="text-primary hover:underline">
                    {standLabel(parent)}
                  </Link>
                </span>
              )}
              <span>{stand.cc_count} 条 CC</span>
            </div>
          </div>
          <div className="flex items-center gap-2">
            <Button variant="secondary" size="sm" disabled title="Stand 对话还没开放">
              <MessageCircle className="h-3.5 w-3.5" />和 Stand 对话
            </Button>
            <Button variant="secondary" size="sm" onClick={() => setCreating(true)}>
              <Plus className="h-3.5 w-3.5" />子 Stand
            </Button>
          </div>
        </header>
        <p className="-mt-4 text-xs text-text-muted">「和 Stand 对话」还没开放，目前只能通过 CC 把对话交给它。</p>

        {children.length > 0 && (
          <div className="flex flex-wrap items-center gap-2 text-xs text-text-muted">
            下级 Stand
            {children.map((c) => (
              <Link key={c.id} to="/stands/$standId" params={{ standId: c.id }} className="rounded-md border border-border px-2 py-0.5 text-text-secondary hover:bg-surface-muted">
                {standLabel(c)}
              </Link>
            ))}
          </div>
        )}

        <Section title="说明" hint="AGENTS.md：身份、工作方式和边界；处理时叠加祖先 Stand 的说明">
          <MarkdownFileEditor path={standFile(stand, "AGENTS.md")} emptyHint="还没有说明" />
        </Section>

        <Section title="记忆" hint="MEMORY.md；按天的记录在 memory/ 目录">
          <MarkdownFileEditor path={standFile(stand, "MEMORY.md")} emptyHint="还没有记忆" />
        </Section>

        <Section title="交给它的 CC">
          <StandCCList standId={stand.id} />
        </Section>

        <Section title="资料">
          <Link
            to="/knowledge"
            search={{ path: stand.path || undefined }}
            className="inline-flex items-center gap-1.5 text-sm text-primary hover:underline"
          >
            <FolderOpen className="h-4 w-4" />在知识库中打开 {stand.path || "根目录"}
          </Link>
        </Section>

        <Section
          title="最近动态"
          action={<Link to="/activity" search={{ stand: stand.id }} className="text-xs text-primary hover:underline">全部动态</Link>}
        >
          <ActivityList filter={{ stand_id: stand.id, limit: 20 }} />
        </Section>

        <Section title="Agent" hint="写在 .stand/stand.yaml；选「默认」沿用对话的 Agent">
          <StandAgents stand={stand} />
        </Section>
      </div>
      <NewStandDialog open={creating} onOpenChange={setCreating} defaultParent={stand.path} />
    </div>
  )
}
