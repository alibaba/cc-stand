import { Link } from "@tanstack/react-router"
import {
  Folder,
  MessageSquare,
  PanelLeft,
  SquareTerminal,
} from "lucide-react"
import { formatRelativeTime } from "@/lib/time"
import { cn } from "@/lib/utils"
import { EmptyState } from "@/components/ui/empty-state"

export interface RuntimeThreadItem {
  key: string
  kind: "proxy" | "execution"
  executionKind?: "managed" | "external"
  title: string
  subtitle: string
  status: string
  lastEventAt: number
  eventCount: number
}

export interface RuntimeThreadGroup {
  key: string
  label: string
  path?: string
  threads: RuntimeThreadItem[]
}

interface SessionListProps {
  groups: RuntimeThreadGroup[]
  activeKey?: string
}

export function SessionList({ groups, activeKey }: SessionListProps) {
  const threadCount = groups.reduce((sum, group) => sum + group.threads.length, 0)

  return (
    <aside
      className="hidden w-[292px] shrink-0 flex-col border-r border-border bg-surface-muted/70 md:flex"
      aria-label="Runtime thread 列表"
    >
      <div className="border-b border-border px-3 py-3">
        <div className="flex items-center gap-2 px-1">
          <PanelLeft className="h-4 w-4 text-text-muted" aria-hidden />
          <div className="min-w-0 flex-1">
            <h2 className="truncate text-[14px] font-semibold text-text-primary">
              Agent Window
            </h2>
            <p className="text-[12px] text-text-muted">
              {threadCount} threads
            </p>
          </div>
        </div>
      </div>

      <div className="min-h-0 flex-1 overflow-y-auto px-2 py-3">
        {threadCount === 0 ? (
          <EmptyState
            icon={MessageSquare}
            title="还没有 runtime thread"
            description="Proxy 或 Execution 产生事件后会出现在这里。"
            className="px-3 py-10"
          />
        ) : (
          <div className="space-y-5">
            {groups.map((group) => (
              <ThreadGroup
                key={group.key}
                group={group}
                activeKey={activeKey}
              />
            ))}
          </div>
        )}
      </div>
    </aside>
  )
}

function ThreadGroup({
  group,
  activeKey,
}: {
  group: RuntimeThreadGroup
  activeKey?: string
}) {
  return (
    <section>
      <div className="mb-1.5 flex items-center gap-1.5 px-2 text-[12px] font-medium text-text-muted">
        <Folder className="h-3.5 w-3.5" aria-hidden />
        <span className="truncate">{group.label}</span>
      </div>
      <div className="space-y-0.5">
        {group.threads.map((thread) => (
          <ThreadRow
            key={thread.key}
            thread={thread}
            active={thread.key === activeKey}
          />
        ))}
      </div>
      {group.path && (
        <p className="mt-1 truncate px-2 font-mono text-[10px] text-text-subtle">
          {group.path}
        </p>
      )}
    </section>
  )
}

function ThreadRow({
  thread,
  active,
}: {
  thread: RuntimeThreadItem
  active: boolean
}) {
  const Icon = thread.kind === "execution" ? SquareTerminal : MessageSquare
  const badge = thread.kind === "proxy"
    ? "border-primary/15 bg-primary-soft text-primary"
    : thread.executionKind === "external"
      ? "border-warning/30 bg-warning-soft text-warning"
      : "border-border bg-surface text-text-secondary"
  const badgeLabel = thread.kind === "proxy"
    ? "Proxy"
    : thread.executionKind === "external"
      ? "External"
      : "Managed"

  return (
    <Link
      to="/runtime/$sessionKey"
      params={{ sessionKey: thread.key }}
      className={cn(
        "group flex min-h-[34px] items-center gap-2 rounded-lg px-2.5 py-1.5 text-left transition-colors",
        active
          ? "bg-surface text-text-primary shadow-sm"
          : "text-text-secondary hover:bg-surface/80",
      )}
    >
      <Icon className="h-3.5 w-3.5 shrink-0 text-text-muted" aria-hidden />
      <div className="min-w-0 flex-1">
        <div className="flex items-center gap-1.5">
          <span className="truncate text-[13px] font-medium">
            {thread.title}
          </span>
          <span
            className={cn(
              "shrink-0 rounded border px-1 py-px text-[9px] font-semibold uppercase leading-none",
              badge,
            )}
          >
            {badgeLabel}
          </span>
        </div>
        <p className="mt-0.5 truncate text-[11px] text-text-muted">
          {thread.subtitle || thread.status}
        </p>
      </div>
      <div className="flex shrink-0 flex-col items-end gap-0.5">
        <span className="text-[11px] text-text-muted">
          {formatRelativeTime(thread.lastEventAt)}
        </span>
        {thread.eventCount > 0 && (
          <span className="font-mono text-[10px] text-text-subtle">
            {thread.eventCount}
          </span>
        )}
      </div>
    </Link>
  )
}
