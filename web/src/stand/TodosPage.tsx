import { useEffect, useRef, useState, type FormEvent } from "react"
import { Link } from "@tanstack/react-router"
import { CalendarClock, CheckCircle2, Circle, ListTodo, Loader2, Plus, RefreshCw, Search, X } from "lucide-react"
import { toast } from "sonner"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogTitle } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { CopyableError } from "@/components/ui/copyable-error"
import { cn } from "@/lib/utils"
import { pageBody, pageTitle } from "./layout"
import type { TodoTask } from "./plugins"
import { useCreateTodo, usePlugins, useTodos, useToggleTodoDone } from "./api"

type FilterKind = "open" | "done" | "all"

const priorityLabels: Record<number, { text: string; tone: string }> = {
  40: { text: "紧急", tone: "bg-danger-soft text-danger" },
  30: { text: "高", tone: "bg-warning-soft text-warning" },
  10: { text: "低", tone: "bg-surface-muted text-text-muted" },
}

function formatDueAt(raw?: string): { text: string; overdue: boolean } | null {
  if (!raw) return null
  const num = /^\d+$/.test(raw) ? Number(raw) : NaN
  const date = !Number.isNaN(num) ? new Date(num > 1e12 ? num : num * 1000) : new Date(raw)
  if (Number.isNaN(date.getTime())) return { text: raw, overdue: false }
  const text = new Intl.DateTimeFormat("zh-CN", {
    month: "numeric",
    day: "numeric",
    hour: "2-digit",
    minute: "2-digit",
  }).format(date)
  return { text, overdue: date.getTime() < Date.now() }
}

function toRFC3339Local(localDateTime: string): string {
  const date = new Date(localDateTime)
  if (Number.isNaN(date.getTime())) return ""
  const offsetMin = -date.getTimezoneOffset()
  const sign = offsetMin >= 0 ? "+" : "-"
  const abs = Math.abs(offsetMin)
  const hh = String(Math.floor(abs / 60)).padStart(2, "0")
  const mm = String(abs % 60).padStart(2, "0")
  const pad = (n: number) => String(n).padStart(2, "0")
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}T${pad(date.getHours())}:${pad(date.getMinutes())}:00${sign}${hh}:${mm}`
}

export function TodosPage() {
  const plugins = usePlugins()
  const todoPlugin = plugins.find(({ id }) => id === "todos")
  const pluginActive = Boolean(todoPlugin?.installed && todoPlugin?.enabled && (!todoPlugin.status || todoPlugin.status === "active"))

  const [filter, setFilter] = useState<FilterKind>("open")
  const [searchQuery, setSearchQuery] = useState("")
  const [createOpen, setCreateOpen] = useState(false)
  const [togglingId, setTogglingId] = useState<string | null>(null)
  const [title, setTitle] = useState("")
  const [dueLocal, setDueLocal] = useState("")
  const [priority, setPriority] = useState<number>(20)

  const scrollContainerRef = useRef<HTMLDivElement | null>(null)
  const loadMoreSentinelRef = useRef<HTMLDivElement | null>(null)

  const todosQuery = useTodos(filter, pluginActive)
  const createTodo = useCreateTodo()
  const toggleDone = useToggleTodoDone()

  const { hasNextPage, isFetchingNextPage, isError, fetchNextPage } = todosQuery
  const pageCount = todosQuery.data?.pages.length ?? 0
  const cleanSearch = searchQuery.trim().toLowerCase()

  // 下拉滚动到底部附近自动分页加载下一批（每页 20 条）；搜索中或出错时不自动连刷远端页
  useEffect(() => {
    const sentinel = loadMoreSentinelRef.current
    const root = scrollContainerRef.current
    if (!sentinel || !root || !hasNextPage || isFetchingNextPage || isError || cleanSearch || typeof IntersectionObserver === "undefined") {
      return
    }
    let triggered = false
    const observer = new IntersectionObserver(
      (entries) => {
        if (!triggered && entries.some((entry) => entry.isIntersecting)) {
          triggered = true
          void fetchNextPage()
        }
      },
      { root, rootMargin: "120px 0px" },
    )
    observer.observe(sentinel)
    return () => observer.disconnect()
  }, [hasNextPage, isFetchingNextPage, isError, cleanSearch, fetchNextPage, filter, pageCount])

  if (!pluginActive) {
    return (
      <section className="min-h-0 min-w-0 flex-1 overflow-y-auto bg-background">
        <div className={cn("space-y-4", pageBody)}>
          <h1 className={pageTitle}>待办</h1>
          <div className="rounded-xl border border-border/60 bg-surface-muted/40 p-6 text-sm text-text-secondary">
            <p>「待办」插件尚未安装或已停用。</p>
            <Link
              to="/plugins"
              className="mt-3 inline-flex h-8 items-center rounded-md bg-primary px-3 text-xs font-medium text-primary-foreground hover:opacity-90"
            >
              前往插件页安装
            </Link>
          </div>
        </div>
      </section>
    )
  }

  const tasks = todosQuery.tasks
  const visibleTasks = cleanSearch
    ? tasks.filter((t) => t.title.toLowerCase().includes(cleanSearch))
    : tasks
  const openCount = tasks.filter((t) => !t.done).length
  const doneCount = tasks.filter((t) => t.done).length

  const handleCreate = (event: FormEvent) => {
    event.preventDefault()
    const cleanTitle = title.trim()
    if (!cleanTitle) return
    const due_at = dueLocal ? toRFC3339Local(dueLocal) : undefined
    createTodo.mutate(
      { title: cleanTitle, due_at, priority },
      {
        onSuccess: () => {
          toast.success("已创建钉钉待办")
          setTitle("")
          setDueLocal("")
          setPriority(20)
          setCreateOpen(false)
          if (filter === "done") {
            setFilter("open")
          }
          scrollContainerRef.current?.scrollTo?.({ top: 0, behavior: "smooth" })
        },
      },
    )
  }

  const handleToggle = (task: TodoTask) => {
    if (togglingId) return
    const nextDone = !task.done
    setTogglingId(task.id)
    toggleDone.mutate(
      { id: task.id, done: nextDone },
      {
        onSuccess: () => {
          toast.success(nextDone ? `已完成「${task.title}」` : `已恢复未完成「${task.title}」`)
        },
        onSettled: () => {
          setTogglingId((cur) => (cur === task.id ? null : cur))
        },
      },
    )
  }

  const handleFilterChange = (next: FilterKind) => {
    setFilter(next)
    scrollContainerRef.current?.scrollTo?.({ top: 0 })
  }

  const tabs: { key: FilterKind; label: string }[] = [
    { key: "open", label: "待完成" },
    { key: "done", label: "已完成" },
    { key: "all", label: "全部" },
  ]

  return (
    <section aria-labelledby="todos-title" className="flex h-full min-h-0 min-w-0 flex-1 flex-col overflow-hidden bg-background">
      {/* 固定顶栏：标题、操作按钮与筛选标签常驻，不随列表滚动 */}
      <div className="shrink-0 border-b border-border/60 bg-background">
        <div className="mx-auto w-full max-w-4xl space-y-4 px-5 pb-3 pt-5 sm:px-8 sm:pt-6">
          <header className="flex flex-wrap items-center justify-between gap-3">
            <div>
              <h1 id="todos-title" className={pageTitle}>待办</h1>
              <p className="mt-0.5 text-xs text-text-muted">按页读取你的钉钉待办，状态变更直接同步到钉钉。</p>
            </div>
            <div className="flex items-center gap-2">
              <Button
                type="button"
                variant="ghost"
                size="sm"
                disabled={todosQuery.isFetching}
                onClick={() => void todosQuery.refetch()}
              >
                <RefreshCw className={cn("mr-1.5 size-3.5", todosQuery.isFetching && !isFetchingNextPage && "animate-spin")} aria-hidden />
                刷新
              </Button>
              <Button type="button" size="sm" onClick={() => setCreateOpen(true)}>
                <Plus className="mr-1 size-4" aria-hidden />
                新建待办
              </Button>
            </div>
          </header>

          <div className="flex flex-wrap items-center justify-between gap-3">
            <div role="tablist" aria-label="待办筛选" className="flex items-center gap-1">
              {tabs.map((tab) => (
                <button
                  key={tab.key}
                  type="button"
                  role="tab"
                  aria-selected={filter === tab.key}
                  onClick={() => handleFilterChange(tab.key)}
                  className={cn(
                    "cursor-pointer rounded-md px-3 py-1.5 text-xs font-medium transition-colors",
                    filter === tab.key
                      ? "bg-primary-soft text-primary"
                      : "text-text-secondary hover:bg-surface-muted hover:text-text-primary",
                  )}
                >
                  {tab.label}
                </button>
              ))}
            </div>
            <div className="flex flex-1 flex-wrap items-center justify-end gap-2 sm:flex-initial">
              <div className="relative w-full sm:w-56">
                <Search className="pointer-events-none absolute left-2.5 top-1/2 size-3.5 -translate-y-1/2 text-text-muted" aria-hidden />
                <Input
                  type="search"
                  value={searchQuery}
                  onChange={(e) => setSearchQuery(e.target.value)}
                  placeholder="搜索待办标题..."
                  aria-label="搜索待办"
                  className="h-7 pl-8 pr-7 text-xs"
                />
                {searchQuery && (
                  <button
                    type="button"
                    aria-label="清空搜索"
                    onClick={() => setSearchQuery("")}
                    className="absolute right-2 top-1/2 -translate-y-1/2 cursor-pointer text-text-muted hover:text-text-primary"
                  >
                    <X className="size-3.5" aria-hidden />
                  </button>
                )}
              </div>
              {cleanSearch ? (
                <span className="shrink-0 text-xs text-text-muted tabular-nums">
                  匹配 {visibleTasks.length} 项
                </span>
              ) : (
                !hasNextPage && tasks.length > 0 && (
                  <div className="flex shrink-0 items-center gap-3 text-xs text-text-muted tabular-nums">
                    <span>共 {tasks.length} 项</span>
                    {filter === "all" && (
                      <>
                        <span>待完成 {openCount}</span>
                        <span>已完成 {doneCount}</span>
                      </>
                    )}
                  </div>
                )
              )}
            </div>
          </div>
        </div>
      </div>

      {/* 仅列表区域滚动，支持滚动到底部分页加载 */}
      <div ref={scrollContainerRef} className="min-h-0 flex-1 overflow-y-auto overscroll-contain">
        <div className="mx-auto w-full max-w-4xl space-y-4 px-5 pb-24 pt-4 sm:px-8">
          {todosQuery.error && (
            <CopyableError
              copyText={todosQuery.error instanceof Error ? todosQuery.error.message : String(todosQuery.error)}
              className="rounded-lg border border-danger/30 bg-danger-soft px-3 py-2 text-xs text-danger"
            >
              读取钉钉待办失败：{todosQuery.error instanceof Error ? todosQuery.error.message : String(todosQuery.error)}
            </CopyableError>
          )}

          {todosQuery.isLoading ? (
            <div className="space-y-2 py-2">
              {[1, 2, 3, 4, 5].map((i) => (
                <div key={i} className="h-11 animate-pulse rounded-lg bg-surface-muted/60" />
              ))}
            </div>
          ) : visibleTasks.length === 0 ? (
            <div className="flex flex-col items-center justify-center rounded-xl border border-dashed border-border/70 py-14 text-center">
              <ListTodo className="mb-2 size-7 text-text-muted/60" aria-hidden />
              {cleanSearch ? (
                <>
                  <p className="text-sm text-text-secondary">
                    当前已加载的 {tasks.length} 项中没有匹配「{searchQuery.trim()}」的待办
                  </p>
                  <div className="mt-3 flex items-center gap-2">
                    <Button type="button" variant="ghost" size="sm" onClick={() => setSearchQuery("")}>
                      清空搜索
                    </Button>
                    {hasNextPage && (
                      <Button
                        type="button"
                        variant="secondary"
                        size="sm"
                        disabled={isFetchingNextPage}
                        onClick={() => void fetchNextPage()}
                      >
                        {isFetchingNextPage ? "加载中..." : "继续加载下一页查找"}
                      </Button>
                    )}
                  </div>
                </>
              ) : (
                <>
                  <p className="text-sm text-text-secondary">
                    {filter === "open" ? "没有未完成的钉钉待办" : filter === "done" ? "暂无已完成待办" : "暂无待办"}
                  </p>
                  <Button type="button" variant="secondary" size="sm" className="mt-3" onClick={() => setCreateOpen(true)}>
                    创建第一条待办
                  </Button>
                </>
              )}
            </div>
          ) : (
            <>
              <ul className="divide-y divide-border/50 rounded-xl border border-border/60 bg-surface">
                {visibleTasks.map((task) => {
                  const due = formatDueAt(task.due_at)
                  const prio = task.priority ? priorityLabels[task.priority] : undefined
                  const busy = togglingId === task.id
                  return (
                    <li
                      key={task.id}
                      className={cn(
                        "flex items-start gap-3 px-4 py-2.5 transition-colors hover:bg-surface-muted/40",
                        busy && "opacity-60",
                      )}
                    >
                      <button
                        type="button"
                        aria-label={task.done ? `标记「${task.title}」为未完成` : `标记「${task.title}」为已完成`}
                        disabled={Boolean(togglingId)}
                        onClick={() => handleToggle(task)}
                        className={cn(
                          "mt-0.5 shrink-0 rounded-full p-0.5 text-text-muted transition-colors hover:bg-primary-soft hover:text-primary",
                          togglingId ? "cursor-wait" : "cursor-pointer",
                        )}
                      >
                        {busy ? (
                          <Loader2 className="size-4 animate-spin text-primary" aria-hidden />
                        ) : task.done ? (
                          <CheckCircle2 className="size-4 text-primary" aria-hidden />
                        ) : (
                          <Circle className="size-4" aria-hidden />
                        )}
                      </button>
                      <div className="min-w-0 flex-1">
                        <p
                          className={cn(
                            "text-sm leading-snug break-words",
                            task.done ? "text-text-muted line-through" : "text-text-primary",
                          )}
                        >
                          {task.title}
                        </p>
                        {due && (
                          <div className="mt-1 flex items-center gap-2 text-xs text-text-muted">
                            <span
                              className={cn(
                                "inline-flex items-center gap-1 tabular-nums",
                                !task.done && due.overdue && "text-danger",
                              )}
                            >
                              <CalendarClock className="size-3.5" aria-hidden />
                              截止 {due.text}{!task.done && due.overdue ? "（已逾期）" : ""}
                            </span>
                          </div>
                        )}
                      </div>
                      <div className="flex shrink-0 items-center gap-1.5 pt-0.5">
                        {busy && <span className="text-xs text-primary">同步中...</span>}
                        {prio && (
                          <span className={cn("rounded px-1.5 py-0.5 text-[11px] font-medium", prio.tone)}>
                            {prio.text}
                          </span>
                        )}
                      </div>
                    </li>
                  )
                })}
              </ul>

              {/* 底部自动分页哨兵与兜底加载按钮 */}
              <div ref={loadMoreSentinelRef} className="flex items-center justify-center py-3 text-xs text-text-muted">
                {isFetchingNextPage ? (
                  <span className="inline-flex items-center gap-1.5">
                    <Loader2 className="size-3.5 animate-spin text-primary" aria-hidden />
                    正在加载更多...
                  </span>
                ) : hasNextPage ? (
                  <Button
                    type="button"
                    variant="ghost"
                    size="sm"
                    onClick={() => void fetchNextPage()}
                    className="h-7 px-3 text-xs text-text-secondary"
                  >
                    {cleanSearch ? "加载更多以扩大搜索范围" : "加载更多"}
                  </Button>
                ) : (
                  <span>{cleanSearch ? `已在全部 ${tasks.length} 项中筛选` : `已显示全部 ${tasks.length} 项`}</span>
                )}
              </div>
            </>
          )}
        </div>
      </div>

      <Dialog open={createOpen} onOpenChange={setCreateOpen}>
        <DialogContent>
          <DialogTitle>新建钉钉待办</DialogTitle>
          <DialogDescription>创建后直接写入你的个人钉钉待办，执行人为本人。</DialogDescription>
          <form onSubmit={handleCreate} className="mt-4 space-y-4">
            <div className="space-y-1.5">
              <label htmlFor="todo-title" className="text-xs font-medium text-text-secondary">待办内容</label>
              <Input
                id="todo-title"
                required
                autoFocus
                value={title}
                onChange={(e) => setTitle(e.target.value)}
                placeholder="例如：17:30 会前准备插件设计草单"
              />
            </div>
            <div className="grid gap-3 sm:grid-cols-2">
              <div className="space-y-1.5">
                <label htmlFor="todo-due" className="text-xs font-medium text-text-secondary">截止时间（可选）</label>
                <Input
                  id="todo-due"
                  type="datetime-local"
                  value={dueLocal}
                  onChange={(e) => setDueLocal(e.target.value)}
                />
              </div>
              <div className="space-y-1.5">
                <label htmlFor="todo-priority" className="text-xs font-medium text-text-secondary">优先级</label>
                <select
                  id="todo-priority"
                  value={priority}
                  onChange={(e) => setPriority(Number(e.target.value))}
                  className="flex h-9 w-full rounded-md border border-border bg-surface px-3 text-sm text-text-primary focus-visible:outline-2 focus-visible:outline-primary"
                >
                  <option value={10}>低</option>
                  <option value={20}>普通</option>
                  <option value={30}>高</option>
                  <option value={40}>紧急</option>
                </select>
              </div>
            </div>
            <div className="flex justify-end gap-2 pt-2">
              <Button type="button" variant="ghost" onClick={() => setCreateOpen(false)}>取消</Button>
              <Button type="submit" disabled={createTodo.isPending || !title.trim()}>
                {createTodo.isPending ? "创建中..." : "创建待办"}
              </Button>
            </div>
          </form>
        </DialogContent>
      </Dialog>
    </section>
  )
}
