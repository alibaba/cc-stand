import { useEffect, useRef, useState, type FormEvent } from "react"
import { Link } from "@tanstack/react-router"
import { CalendarClock, CheckCircle2, Circle, ListTodo, Loader2, Plus, RefreshCw, Search, X } from "lucide-react"
import { toast } from "sonner"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { CopyableError } from "@/components/ui/copyable-error"
import { cn } from "@/lib/utils"
import { pageBody, pageTitle } from "./layout"
import type { TodoTask } from "./plugins"
import { useCreateTodo, usePlugins, useTodos, useToggleTodoDone, useUpdateTodo } from "./api"

type FilterKind = "open" | "done" | "all"

const priorityLabels: Record<number, { text: string; tone: string }> = {
  40: { text: "紧急", tone: "bg-danger-soft text-danger" },
  30: { text: "高", tone: "bg-warning-soft text-warning" },
  10: { text: "低", tone: "bg-surface-muted text-text-muted" },
}

const priorityOptions: { value: number; label: string }[] = [
  { value: 20, label: "普通" },
  { value: 30, label: "高" },
  { value: 40, label: "紧急" },
  { value: 10, label: "低" },
]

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

function toDateTimeLocalInput(raw?: string): string {
  if (!raw) return ""
  const num = /^\d+$/.test(raw) ? Number(raw) : NaN
  const date = !Number.isNaN(num) ? new Date(num > 1e12 ? num : num * 1000) : new Date(raw)
  if (Number.isNaN(date.getTime())) return ""
  const pad = (n: number) => String(n).padStart(2, "0")
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}T${pad(date.getHours())}:${pad(date.getMinutes())}`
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
  const [searchInput, setSearchInput] = useState("")
  const [debouncedSearch, setDebouncedSearch] = useState("")
  const [togglingId, setTogglingId] = useState<string | null>(null)

  // 行内快捷创建状态
  const [quickTitle, setQuickTitle] = useState("")
  const [quickDueLocal, setQuickDueLocal] = useState("")
  const [quickPriority, setQuickPriority] = useState<number>(20)
  const [showQuickOptions, setShowQuickOptions] = useState(false)

  // 行内点击编辑状态
  const [editingId, setEditingId] = useState<string | null>(null)
  const [editTitle, setEditTitle] = useState("")
  const [editDueLocal, setEditDueLocal] = useState("")
  const [editPriority, setEditPriority] = useState<number>(20)

  const scrollContainerRef = useRef<HTMLDivElement | null>(null)
  const loadMoreSentinelRef = useRef<HTMLDivElement | null>(null)

  // 搜索防抖（300ms），清空时立即还原
  useEffect(() => {
    const trimmed = searchInput.trim()
    if (!trimmed) {
      setDebouncedSearch("")
      return
    }
    const timer = window.setTimeout(() => {
      setDebouncedSearch(trimmed)
    }, 300)
    return () => window.clearTimeout(timer)
  }, [searchInput])

  const todosQuery = useTodos(filter, pluginActive, debouncedSearch)
  const createTodo = useCreateTodo()
  const updateTodo = useUpdateTodo()
  const toggleDone = useToggleTodoDone()

  const { hasNextPage, isFetchingNextPage, isError, fetchNextPage } = todosQuery
  const pageCount = todosQuery.data?.pages.length ?? 0

  // 滚动到底部自动加载下一页（每页 20 条）；出错时不自动重试
  useEffect(() => {
    const sentinel = loadMoreSentinelRef.current
    const root = scrollContainerRef.current
    if (!sentinel || !root || !hasNextPage || isFetchingNextPage || isError || typeof IntersectionObserver === "undefined") {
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
  }, [hasNextPage, isFetchingNextPage, isError, fetchNextPage, filter, debouncedSearch, pageCount])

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
  const isSearching = Boolean(debouncedSearch)

  const handleQuickCreate = (event: FormEvent) => {
    event.preventDefault()
    const cleanTitle = quickTitle.trim()
    if (!cleanTitle || createTodo.isPending) return
    const due_at = quickDueLocal ? toRFC3339Local(quickDueLocal) : undefined
    createTodo.mutate(
      { title: cleanTitle, due_at, priority: quickPriority },
      {
        onSuccess: () => {
          toast.success("已创建待办")
          setQuickTitle("")
          setQuickDueLocal("")
          setQuickPriority(20)
          setShowQuickOptions(false)
          if (filter === "done") {
            setFilter("open")
          }
          if (searchInput) {
            setSearchInput("")
            setDebouncedSearch("")
          }
          scrollContainerRef.current?.scrollTo?.({ top: 0, behavior: "smooth" })
        },
      },
    )
  }

  const startEdit = (task: TodoTask) => {
    setEditingId(task.id)
    setEditTitle(task.title)
    setEditDueLocal(toDateTimeLocalInput(task.due_at))
    setEditPriority(task.priority || 20)
  }

  const cancelEdit = () => {
    setEditingId(null)
  }

  const handleSaveEdit = (event: FormEvent, task: TodoTask) => {
    event.preventDefault()
    const cleanTitle = editTitle.trim()
    if (!cleanTitle || updateTodo.isPending) return
    const due_at = editDueLocal ? toRFC3339Local(editDueLocal) : undefined
    updateTodo.mutate(
      { id: task.id, title: cleanTitle, due_at, priority: editPriority },
      {
        onSuccess: () => {
          toast.success("已更新待办")
          setEditingId(null)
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
    setEditingId(null)
    scrollContainerRef.current?.scrollTo?.({ top: 0 })
  }

  const tabs: { key: FilterKind; label: string }[] = [
    { key: "open", label: "待完成" },
    { key: "done", label: "已完成" },
    { key: "all", label: "全部" },
  ]

  return (
    <section aria-labelledby="todos-title" className="flex h-full min-h-0 min-w-0 flex-1 flex-col overflow-hidden bg-background">
      {/* 固定顶栏：标题、筛选、搜索与行内快捷创建常驻，无生硬分割线 */}
      <div className="shrink-0 bg-background">
        <div className="mx-auto w-full max-w-4xl space-y-3 px-5 pb-2 pt-5 sm:px-8 sm:pt-6">
          <header className="flex flex-wrap items-center justify-between gap-3">
            <div className="flex flex-wrap items-center gap-4">
              <h1 id="todos-title" className={pageTitle}>待办</h1>
              <div role="tablist" aria-label="待办筛选" className="flex items-center gap-1">
                {tabs.map((tab) => (
                  <button
                    key={tab.key}
                    type="button"
                    role="tab"
                    aria-selected={filter === tab.key}
                    onClick={() => handleFilterChange(tab.key)}
                    className={cn(
                      "cursor-pointer rounded-md px-2.5 py-1 text-xs font-medium transition-colors",
                      filter === tab.key
                        ? "bg-primary-soft text-primary"
                        : "text-text-secondary hover:bg-surface-muted hover:text-text-primary",
                    )}
                  >
                    {tab.label}
                  </button>
                ))}
              </div>
            </div>

            <div className="flex flex-1 items-center justify-end gap-2 sm:flex-initial">
              <div className="relative w-full sm:w-56">
                <Search className="pointer-events-none absolute left-2.5 top-1/2 size-3.5 -translate-y-1/2 text-text-muted" aria-hidden />
                <Input
                  type="search"
                  value={searchInput}
                  onChange={(e) => setSearchInput(e.target.value)}
                  placeholder="搜索待办..."
                  aria-label="搜索待办"
                  className="h-8 pl-8 pr-7 text-xs"
                />
                {searchInput && (
                  <button
                    type="button"
                    aria-label="清空搜索"
                    onClick={() => {
                      setSearchInput("")
                      setDebouncedSearch("")
                    }}
                    className="absolute right-2 top-1/2 -translate-y-1/2 cursor-pointer text-text-muted hover:text-text-primary"
                  >
                    <X className="size-3.5" aria-hidden />
                  </button>
                )}
              </div>
              <Button
                type="button"
                variant="ghost"
                size="sm"
                aria-label="刷新待办"
                title="刷新"
                disabled={todosQuery.isFetching}
                onClick={() => void todosQuery.refetch()}
                className="h-8 w-8 shrink-0 px-0 text-text-secondary"
              >
                <RefreshCw className={cn("size-3.5", todosQuery.isFetching && !isFetchingNextPage && "animate-spin")} aria-hidden />
              </Button>
            </div>
          </header>

          {/* 行内快捷创建栏：输入回车即建，可选展开截止时间与优先级 */}
          <form
            onSubmit={handleQuickCreate}
            className="rounded-xl bg-surface-muted/55 px-3 py-2 ring-1 ring-border/50 transition-colors focus-within:bg-surface focus-within:ring-primary/40"
          >
            <div className="flex items-center gap-2">
              <Plus className="size-4 shrink-0 text-primary" aria-hidden />
              <input
                type="text"
                value={quickTitle}
                onChange={(e) => setQuickTitle(e.target.value)}
                onFocus={() => setShowQuickOptions(true)}
                placeholder="添加待办，回车创建..."
                aria-label="添加待办"
                className="min-w-0 flex-1 bg-transparent text-sm text-text-primary placeholder:text-text-muted focus:outline-none"
              />
              {quickTitle.trim() && (
                <Button type="submit" size="sm" disabled={createTodo.isPending} className="h-7 shrink-0 px-2.5 text-xs">
                  {createTodo.isPending ? "创建中..." : "添加"}
                </Button>
              )}
            </div>
            {(showQuickOptions || quickTitle.trim() || quickDueLocal || quickPriority !== 20) && (
              <div className="mt-2 flex flex-wrap items-center gap-2 pl-6 text-xs">
                <label className="inline-flex items-center gap-1.5 text-text-muted">
                  <CalendarClock className="size-3.5" aria-hidden />
                  <input
                    type="datetime-local"
                    aria-label="截止时间"
                    value={quickDueLocal}
                    onChange={(e) => setQuickDueLocal(e.target.value)}
                    className="h-7 rounded-md bg-background/80 px-2 text-xs text-text-secondary ring-1 ring-border/60 focus:outline-none focus:ring-primary/50"
                  />
                </label>
                <select
                  aria-label="优先级"
                  value={quickPriority}
                  onChange={(e) => setQuickPriority(Number(e.target.value))}
                  className="h-7 rounded-md bg-background/80 px-2 text-xs text-text-secondary ring-1 ring-border/60 focus:outline-none focus:ring-primary/50"
                >
                  {priorityOptions.map((opt) => (
                    <option key={opt.value} value={opt.value}>优先级：{opt.label}</option>
                  ))}
                </select>
                {quickDueLocal && (
                  <button
                    type="button"
                    onClick={() => setQuickDueLocal("")}
                    className="cursor-pointer text-text-muted hover:text-text-primary"
                  >
                    清除时间
                  </button>
                )}
              </div>
            )}
          </form>
        </div>
      </div>

      {/* 仅列表区域滚动，行间去掉生硬分割线，改用轻量悬停高亮与留白 */}
      <div ref={scrollContainerRef} className="min-h-0 flex-1 overflow-y-auto overscroll-contain">
        <div className="mx-auto w-full max-w-4xl space-y-3 px-5 pb-24 pt-2 sm:px-8">
          {todosQuery.error && (
            <CopyableError
              copyText={todosQuery.error instanceof Error ? todosQuery.error.message : String(todosQuery.error)}
              className="rounded-lg border border-danger/30 bg-danger-soft px-3 py-2 text-xs text-danger"
            >
              读取钉钉待办失败：{todosQuery.error instanceof Error ? todosQuery.error.message : String(todosQuery.error)}
            </CopyableError>
          )}

          {todosQuery.isLoading ? (
            <div className="space-y-1.5 py-2">
              {[1, 2, 3, 4, 5].map((i) => (
                <div key={i} className="h-10 animate-pulse rounded-lg bg-surface-muted/60" />
              ))}
            </div>
          ) : tasks.length === 0 ? (
            <div className="flex flex-col items-center justify-center rounded-xl py-16 text-center">
              <ListTodo className="mb-2 size-7 text-text-muted/50" aria-hidden />
              {isSearching ? (
                <>
                  <p className="text-sm text-text-secondary">没有找到包含「{debouncedSearch}」的待办</p>
                  <Button
                    type="button"
                    variant="ghost"
                    size="sm"
                    className="mt-2 text-xs"
                    onClick={() => {
                      setSearchInput("")
                      setDebouncedSearch("")
                    }}
                  >
                    清空搜索
                  </Button>
                </>
              ) : (
                <p className="text-sm text-text-muted">
                  {filter === "open" ? "没有未完成的待办，直接在上方输入即可新建" : filter === "done" ? "暂无已完成待办" : "暂无待办"}
                </p>
              )}
            </div>
          ) : (
            <>
              <ul className="space-y-0.5">
                {tasks.map((task) => {
                  const due = formatDueAt(task.due_at)
                  const prio = task.priority ? priorityLabels[task.priority] : undefined
                  const busy = togglingId === task.id
                  const isEditing = editingId === task.id

                  if (isEditing) {
                    return (
                      <li key={task.id} className="rounded-xl bg-surface p-3 ring-1 ring-primary/35">
                        <form
                          onSubmit={(e) => handleSaveEdit(e, task)}
                          onKeyDown={(e) => {
                            if (e.key === "Escape") cancelEdit()
                          }}
                          className="space-y-2.5"
                        >
                          <Input
                            autoFocus
                            required
                            aria-label="编辑待办标题"
                            value={editTitle}
                            onChange={(e) => setEditTitle(e.target.value)}
                            className="h-8 text-sm"
                          />
                          <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
                            <div className="flex flex-wrap items-center gap-2">
                              <input
                                type="datetime-local"
                                aria-label="编辑截止时间"
                                value={editDueLocal}
                                onChange={(e) => setEditDueLocal(e.target.value)}
                                className="h-7 rounded-md bg-surface-muted/60 px-2 text-xs text-text-secondary ring-1 ring-border/60 focus:outline-none focus:ring-primary/50"
                              />
                              <select
                                aria-label="编辑优先级"
                                value={editPriority}
                                onChange={(e) => setEditPriority(Number(e.target.value))}
                                className="h-7 rounded-md bg-surface-muted/60 px-2 text-xs text-text-secondary ring-1 ring-border/60 focus:outline-none focus:ring-primary/50"
                              >
                                {priorityOptions.map((opt) => (
                                  <option key={opt.value} value={opt.value}>优先级：{opt.label}</option>
                                ))}
                              </select>
                            </div>
                            <div className="flex items-center gap-1.5">
                              <Button type="button" variant="ghost" size="sm" onClick={cancelEdit} className="h-7 px-2.5 text-xs">
                                取消
                              </Button>
                              <Button type="submit" size="sm" disabled={updateTodo.isPending || !editTitle.trim()} className="h-7 px-2.5 text-xs">
                                {updateTodo.isPending ? "保存中..." : "保存"}
                              </Button>
                            </div>
                          </div>
                        </form>
                      </li>
                    )
                  }

                  return (
                    <li
                      key={task.id}
                      className={cn(
                        "group flex items-start gap-3 rounded-lg px-3 py-2.5 transition-colors hover:bg-surface-muted/55",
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
                      <button
                        type="button"
                        onClick={() => startEdit(task)}
                        className="min-w-0 flex-1 cursor-pointer text-left focus:outline-none"
                      >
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
                      </button>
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
                    加载更多
                  </Button>
                ) : (
                  <span>{isSearching ? `共找到 ${tasks.length} 项` : `共 ${tasks.length} 项`}</span>
                )}
              </div>
            </>
          )}
        </div>
      </div>
    </section>
  )
}
