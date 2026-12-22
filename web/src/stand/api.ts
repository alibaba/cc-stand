import { useMemo } from "react"
import { useInfiniteQuery, useMutation, useQueries, useQuery, useQueryClient, type InfiniteData } from "@tanstack/react-query"
import { api } from "@/api/client"
import { missionRecordsQuery } from "@/api/missions"
import { useInbox, useSubscriptions, useUpdateSubscription } from "@/api/queries"
import {
  ROOT_STAND_ID, standKeys, useCCDefaults, useCCList, useCreateTreeNode, useDeleteCC, usePatchStand as usePatchStandInfo, usePutCC, usePutCCDefault,
  useStands as useStandInfos, type CCDefaultKind, type CCRule, type StandInfo,
} from "@/api/stands"
import { standCharacters, type StandCharacter } from "@/components/stand-avatar"
import { errorToast } from "@/lib/error-toast"
import { toMillis } from "@/lib/time"
import type { InboxItem, MissionRecord, Subscription } from "@/types/api"
import type { ActivityEntry, ActivityStatus } from "./activity"
import { defaultToTrigger, ruleToTrigger, triggerToDefault, triggerToRule } from "./cc"
import { conversationTriggerLabel, defaultStandInstructions, type ConversationTrigger, type Stand, type StandRound } from "./stands"
import type { CalendarEvent, PluginActionApproval, PluginEntry, TodoTask } from "./plugins"
import { isPluginAwaitingAttention, isPluginPendingReapproval } from "./plugin-ui"

// 页面读写 Stand、CC、动态的唯一入口。数据全部来自后端：Stand 与知识库是 /api/stands、/api/tree，
// CC 是 /api/cc，动态由收件箱轮次（带着处理它的 Stand 和 CC）和事项现场拼成。

// 没数据时返回固定的空值，避免每次渲染都是新对象
const noStands: Stand[] = []
const noRecord = {}
const noSubscriptions: Subscription[] = []
const noInbox: InboxItem[] = []

// 本对话的 Stand 还没有名字：从一组叫法与形象里按对话 id 固定挑一个，同一对话始终一致
const placeholderNames = ["一个无名的 Stand", "还没起名的 Stand", "等你命名的 Stand", "路过的 Stand", "安静的 Stand"]
function seeded(id: string, size: number) {
  return Array.from(id).reduce((sum, char) => (sum * 31 + char.codePointAt(0)!) % 9973, 7) % size
}

function toStand(info: StandInfo): Stand {
  const global = info.id === ROOT_STAND_ID
  const seed = info.conversation_id ?? info.id
  return {
    id: info.id,
    name: global ? "全局 Stand" : info.placeholder ? placeholderNames[seeded(seed, placeholderNames.length)] : info.name,
    description: info.description ?? "",
    character: (info.character || (global ? "core" : info.placeholder ? standCharacters[seeded(`${seed}:face`, standCharacters.length)] : undefined)) as StandCharacter | undefined,
    global: global || undefined,
    placeholder: info.placeholder || undefined,
    conversationId: info.conversation_id || undefined,
    path: info.path,
    parentId: info.parent_id,
    proxyAgent: info.proxy_agent || undefined,
    executionAgent: info.execution_agent || undefined,
    ccCount: info.cc_count,
  }
}

/** 全部 Stand（含各对话自己的），按目录；全局 Stand 是根目录（路径为空），排在最前。列表里只放专职的，用 isNamedStand 筛 */
export function useStands(): Stand[] {
  const { stands } = useStandInfos()
  return useMemo(() => stands.length === 0 ? noStands
    : stands.map(toStand).sort((a, b) => a.path.localeCompare(b.path, "zh-CN")), [stands])
}

export function useStand(standId: string | undefined) {
  return useStands().find(({ id }) => id === standId)
}

function useSubscriptionList() {
  return useSubscriptions().data ?? noSubscriptions
}

export type ConversationCc = {
  /** 接管 CC：整个对话交给谁。每个对话都有一条，刚建好还没读到时为空 */
  takeover?: ConversationTrigger
  /** 叠加的 CC：命中的消息另外交给别的 Stand */
  rules: ConversationTrigger[]
  /** 这个对话自己的 Stand：没起名时只服务这个对话；交给别的 Stand 后解除绑定就回到它 */
  ownStand?: Stand
}

/** 全部对话的 CC（接管的和叠加的），按对话 id */
export function useAllCcRules(): Record<string, ConversationTrigger[]> {
  const { rules } = useCCList({})
  const subscriptions = useSubscriptionList()
  return useMemo(() => {
    if (rules.length === 0) return noRecord as Record<string, ConversationTrigger[]>
    const grouped: Record<string, ConversationTrigger[]> = {}
    for (const rule of rules) {
      if (rule.source.kind !== "conversation") continue
      const conversation = subscriptions.find(({ id }) => id === rule.source.ref)
      ;(grouped[rule.source.ref] ??= []).push(ruleToTrigger(rule, conversation))
    }
    return grouped
  }, [rules, subscriptions])
}

const noRules: ConversationTrigger[] = []

/** 某个对话的 CC：交给了谁（接管 CC），另外叠加了哪些，以及它自己的 Stand */
export function useConversationStand(subscriptionId: string): ConversationCc {
  const rules = useAllCcRules()[subscriptionId] ?? noRules
  const stands = useStands()
  return useMemo(() => ({
    takeover: rules.find(rule => rule.takeover), rules: rules.filter(rule => !rule.takeover),
    ownStand: subscriptionId ? stands.find(stand => stand.conversationId === subscriptionId) : undefined,
  }), [rules, stands, subscriptionId])
}

/** 每一轮处理是谁按哪条 CC 做的，按收件箱轮次 id。没记下 Stand 的旧轮次算在这个对话自己的 Stand 名下 */
export function useStandRounds(): Record<string, StandRound> {
  const inbox = useInbox().data ?? noInbox
  const allRules = useAllCcRules()
  const stands = useStands()
  return useMemo(() => {
    const ownStandIds = new Map(stands.filter(stand => stand.conversationId).map(stand => [stand.conversationId!, stand.id]))
    const rounds: Record<string, StandRound> = {}
    for (const item of inbox) {
      const standId = item.stand_id || ownStandIds.get(item.subscription_id)
      if (!standId) continue
      const rule = item.cc_id ? allRules[item.subscription_id]?.find(({ id }) => id === item.cc_id) : undefined
      rounds[item.id] = {
        standIds: [standId], ruleId: item.cc_id ?? "", subscriptionId: item.subscription_id, at: item.created_at,
        trigger: rule ? conversationTriggerLabel(rule) : "",
      }
    }
    return rounds
  }, [inbox, allRules, stands])
}

function replyStatus(item: InboxItem): ActivityStatus {
  // 待你处理只算等你批准的草稿；「对你说」是 Stand 给你的回话，看过就行
  if (item.status === "draft") return "pending"
  if (item.status === "queued" || item.status === "processing") return "active"
  if (item.status === "failed") return "failed"
  return "done"
}

/** 回复类动态的标题直接用内容：草稿或已发出的回复；没有回复时用处理说明 */
function replyTitle(item: InboxItem) {
  const reply = item.action_plan?.actions.find(action => action.type === "reply")
  return item.reply_draft || (reply && "content" in reply ? String(reply.content ?? "") : "") || item.decision?.reasoning || item.message.content
}

const noPluginApprovals: PluginActionApproval[] = []

function pluginApprovalStatus(status: PluginActionApproval["status"]): ActivityStatus {
  if (status === "pending" || status === "unknown") return "pending"
  if (status === "executing") return "active"
  if (status === "failed") return "failed"
  return "done"
}

export function usePluginApprovals(status: "all" | "pending" = "all") {
  const query = useQuery({
    queryKey: ["stand-workspace", "plugin-approvals", status] as const,
    queryFn: () => api.get<{ approvals: PluginActionApproval[] }>(`/api/plugins/approvals?status=${status}`),
    retry: false,
    staleTime: 10_000,
  })
  return { ...query, approvals: query.data?.approvals ?? noPluginApprovals }
}

export function useApprovePluginAction() {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (approvalId: string) =>
      api.post<{ ok: boolean; approval: PluginActionApproval; result?: unknown }>(
        `/api/plugins/approvals/${encodeURIComponent(approvalId)}/approve`,
      ),
    onSuccess: () => {
      void client.invalidateQueries({ queryKey: ["stand-workspace", "plugin-approvals"] })
      void client.invalidateQueries({ queryKey: ["stand-workspace", "plugin-todos"] })
      void client.invalidateQueries({ queryKey: ["stand-workspace", "plugin-calendar"] })
    },
    onError: (error) => errorToast(error instanceof Error ? error.message : "批准执行失败"),
  })
}

export function useRejectPluginAction() {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (approvalId: string) =>
      api.post<{ ok: boolean; approval: PluginActionApproval }>(
        `/api/plugins/approvals/${encodeURIComponent(approvalId)}/reject`,
      ),
    onSuccess: () => void client.invalidateQueries({ queryKey: ["stand-workspace", "plugin-approvals"] }),
    onError: (error) => errorToast(error instanceof Error ? error.message : "拒绝审批失败"),
  })
}

export function useResolvePluginAction() {
  const client = useQueryClient()
  return useMutation({
    mutationFn: ({ approvalId, outcome, note }: { approvalId: string; outcome: "executed" | "failed"; note?: string }) =>
      api.post<{ ok: boolean; approval: PluginActionApproval }>(
        `/api/plugins/approvals/${encodeURIComponent(approvalId)}/resolve`,
        { outcome, ...(note ? { note } : {}) },
      ),
    onSuccess: () => void client.invalidateQueries({ queryKey: ["stand-workspace", "plugin-approvals"] }),
    onError: (error) => errorToast(error instanceof Error ? error.message : "确认核对结果失败"),
  })
}

/** 动态：不传对话即全部对话。收件箱轮次、事项现场与插件外发审批拼成同一种条目，按时间倒序；跨对话的事项只算一次 */
export function useActivity(subscriptionIds?: string[]): { entries: ActivityEntry[] } {
  const inbox = useInbox().data ?? noInbox
  const rounds = useStandRounds()
  const subscriptions = useSubscriptionList()
  const pluginApprovals = usePluginApprovals("all").approvals
  const scope = subscriptionIds ?? subscriptions.map(({ id }) => id)
  const scopeKey = scope.join("\n")
  const isGlobal = subscriptionIds === undefined
  const plugins = usePlugins("stars", isGlobal)
  const missionPages = useQueries({ queries: scope.map(id => ({ ...missionRecordsQuery(id), staleTime: 60_000 })) })
  const missionsKey = missionPages.map(page => page.dataUpdatedAt).join(",")
  return useMemo(() => {
    const inScope = new Set(scope)
    const replies: ActivityEntry[] = inbox.filter(item => inScope.has(item.subscription_id)).map(item => ({
      id: `reply-${item.id}`, kind: "reply", status: replyStatus(item), title: replyTitle(item),
      at: item.sent_at ?? item.updated_at, subscriptionId: item.subscription_id, planId: item.action_plan?.plan_id,
      standIds: rounds[item.id]?.standIds ?? [], trigger: rounds[item.id]?.trigger || undefined, target: { inboxId: item.id },
    }))
    const seen = new Set<string>()
    const missions: ActivityEntry[] = missionPages.flatMap((page, index) => (page.data?.records ?? [])
      .filter((record: MissionRecord) => !seen.has(record.id) && seen.add(record.id))
      .map((record: MissionRecord): ActivityEntry => ({
        id: `mission-${record.id}`, kind: "mission", status: record.archived_at ? "done" : "active", title: record.goal,
        detail: record.progress, at: record.updated_at, subscriptionId: scope[index], standIds: [], target: { missionId: record.id },
      })))
    const approvals: ActivityEntry[] = pluginApprovals
      .filter(rec => isGlobal || (rec.subscription_id ? inScope.has(rec.subscription_id) : false))
      .map((rec): ActivityEntry => {
        const baseTitle = `${rec.plugin_name || rec.plugin_id} · ${rec.action_title || rec.action_id}`
        const suffix =
          rec.status === "rejected"
            ? "（已拒绝）"
            : rec.status === "unknown"
              ? "（结果不明，待人工核对）"
              : rec.status === "failed" && rec.error
                ? `（失败：${rec.error}）`
                : ""
        let detail = rec.summary || undefined
        if (detail && detail.startsWith(baseTitle + "（") && detail.endsWith("）")) {
          detail = detail.slice(baseTitle.length + 1, -1)
        } else if (detail === baseTitle) {
          detail = undefined
        }
        return {
          id: `plugin-approval-${rec.id}`,
          kind: "plugin_action",
          status: pluginApprovalStatus(rec.status),
          title: `${baseTitle}${suffix}`,
          detail,
          at: rec.updated_at || rec.created_at,
          subscriptionId: rec.subscription_id ?? "",
          standIds: rec.stand_id ? [rec.stand_id] : [],
          pluginApprovalDetail: {
            status: rec.status,
            params: rec.params,
            result: rec.result,
            error: rec.error,
          },
          target: { pluginApprovalId: rec.id },
        }
      })
    const pluginInstalls: ActivityEntry[] = isGlobal
      ? plugins.filter(isPluginAwaitingAttention).map((plugin): ActivityEntry => {
          const isReapproval = isPluginPendingReapproval(plugin)
          return {
            id: `plugin-install-${plugin.id}`,
            kind: "plugin_install",
            status: "pending",
            title: isReapproval ? `插件权限待重审 · ${plugin.name}` : `插件待确认安装 · ${plugin.name}`,
            detail: plugin.summary || (isReapproval ? "插件清单新增了权限，确认后恢复运行" : "已准备好本地插件，确认权限后即可使用"),
            at: plugin.updated_at || new Date().toISOString(),
            subscriptionId: "",
            standIds: ["root"],
            target: { pluginInstallId: plugin.id, mode: isReapproval ? "reapproval" : "install" },
          }
        })
      : []
    // 两类时间的时区写法不同（事项是 UTC，轮次是本机时区），按时刻比，不按字符串比
    return { entries: [...replies, ...missions, ...approvals, ...pluginInstalls].sort((a, b) => toMillis(b.at) - toMillis(a.at)) }
    // scope、missionPages 每次渲染都是新数组，用内容做依赖
  }, [inbox, rounds, scopeKey, missionsKey, pluginApprovals, plugins, isGlobal])
}

/** 新建 Stand：在 parent（不传为根目录）下建一个带 .stand/ 的目录，工作指南写进名字、职责和模板，再存形象 */
export function useCreateStand() {
  const createNode = useCreateTreeNode()
  const patch = usePatchStandInfo()
  return useMutation({
    mutationFn: async ({ parent = "", name, description, preset, character }: { parent?: string; name: string; description: string; preset: string; character?: StandCharacter }) => {
      const created = await createNode.mutateAsync({ parent, name, kind: "stand", agents: defaultStandInstructions({ name, description }, preset) })
      const id = created.id ?? ""
      // 目录建成就算建好了；形象没存上只提示，到配置里可以再选
      if (id && character) {
        await patch.mutateAsync({ id, character }).catch((error) =>
          errorToast(`Stand 已建好，形象没存上：${error instanceof Error ? error.message : String(error)}`))
      }
      return { id, path: created.path }
    },
  })
}

/** 改 Stand 的名字、形象和用的 Agent；Agent 传空串表示用全局默认。给本对话的 Stand 起名，它就成为正式 Stand */
export function usePatchStand() {
  const patch = usePatchStandInfo()
  return ({ standId, name, character, proxyAgent, executionAgent }: { standId: string; name?: string; character?: StandCharacter; proxyAgent?: string; executionAgent?: string },
    options?: { onSuccess?: () => void }) =>
    patch.mutate({ id: standId, name, character, proxy_agent: proxyAgent, execution_agent: executionAgent }, {
      onSuccess: options?.onSuccess,
      onError: (error) => errorToast(error instanceof Error ? error.message : "保存失败"),
    })
}

const noPlugins: PluginEntry[] = []
/** 插件列表（官方内置 + 本地已装 + 社区 Gallery），支持按 stars 或 updated 排序 */
export function usePlugins(sortBy: "stars" | "updated" = "stars", enabled = true): PluginEntry[] {
  const path = sortBy === "updated" ? "/api/plugins?sort=updated" : "/api/plugins"
  return useQuery({
    queryKey: [...standKeys.plugins, sortBy] as const,
    queryFn: () => api.get<{ plugins: PluginEntry[] }>(path),
    enabled,
    staleTime: 10_000,
    retry: false,
  }).data?.plugins ?? noPlugins
}

export type PluginGallerySourceInfo = {
  url: string
  default_url: string
  source: "custom" | "env" | "default" | "disabled"
}

export function usePluginGallerySource() {
  return useQuery({
    queryKey: [...standKeys.plugins, "source"] as const,
    queryFn: () => api.get<PluginGallerySourceInfo>("/api/plugins/source"),
    retry: false,
    staleTime: 30_000,
  })
}

export function useUpdatePluginGallerySource() {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (url: string) => api.put<PluginGallerySourceInfo>("/api/plugins/source", { url }),
    onSuccess: () => {
      void client.invalidateQueries({ queryKey: standKeys.plugins })
    },
    onError: (error) => errorToast(error instanceof Error ? error.message : "更新索引源失败"),
  })
}

export function useImportPlugin() {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (source: string) => api.post<{ plugin: PluginEntry }>("/api/plugins/import", { source }),
    onSuccess: () => {
      void client.invalidateQueries({ queryKey: standKeys.plugins })
    },
    onError: (error) => errorToast(error instanceof Error ? error.message : "导入插件失败"),
  })
}

export function useRefreshPluginFromSource() {
  const client = useQueryClient()
  return useMutation({
    mutationFn: ({ id, source }: { id: string; source?: string }) =>
      api.post<{ plugin: PluginEntry }>(`/api/plugins/${encodeURIComponent(id)}/update`, source ? { source } : {}),
    onSuccess: () => {
      void client.invalidateQueries({ queryKey: standKeys.plugins })
    },
    onError: (error) => errorToast(error instanceof Error ? error.message : "从来源更新插件失败"),
  })
}

export function usePluginRecipe(pluginId: string | null, enabled: boolean) {
  return useQuery({
    queryKey: [...standKeys.plugins, "recipe", pluginId ?? ""] as const,
    queryFn: () => api.get<{ id: string; recipe: string }>(`/api/plugins/${encodeURIComponent(pluginId ?? "")}/recipe`),
    enabled: Boolean(pluginId) && enabled,
    retry: false,
    staleTime: 30_000,
  })
}

export function useInstallPlugin() {
  const client = useQueryClient()
  return useMutation({
    mutationFn: ({ id, grantedPermissions, sourceUrl }: { id: string; grantedPermissions: string[]; sourceUrl?: string }) =>
      api.post<PluginEntry>(`/api/plugins/${encodeURIComponent(id)}/install`, {
        granted_permissions: grantedPermissions,
        ...(sourceUrl ? { source_url: sourceUrl } : {}),
      }),
    onSuccess: () => void client.invalidateQueries({ queryKey: standKeys.plugins }),
    onError: (error) => errorToast(error instanceof Error ? error.message : "安装失败"),
  })
}

export function useUpdatePlugin() {
  const client = useQueryClient()
  return useMutation({
    mutationFn: ({
      id,
      enabled,
      standIds,
      resetStandIds,
      grantedPermissions,
    }: {
      id: string
      enabled?: boolean
      standIds?: string[]
      resetStandIds?: boolean
      grantedPermissions?: string[]
    }) =>
      api.put<PluginEntry>(`/api/plugins/${encodeURIComponent(id)}`, {
        ...(enabled !== undefined ? { enabled } : {}),
        ...(standIds !== undefined ? { stand_ids: standIds } : {}),
        ...(resetStandIds ? { reset_stand_ids: true } : {}),
        ...(grantedPermissions !== undefined ? { granted_permissions: grantedPermissions } : {}),
      }),
    onSuccess: () => void client.invalidateQueries({ queryKey: standKeys.plugins }),
    onError: (error) => errorToast(error instanceof Error ? error.message : "更新插件失败"),
  })
}

export function useUninstallPlugin() {
  const client = useQueryClient()
  return useMutation({
    mutationFn: ({ id, purgeData }: { id: string; purgeData?: boolean }) =>
      api.delete<{ ok: boolean; id: string }>(`/api/plugins/${encodeURIComponent(id)}${purgeData ? "?purge_data=true" : ""}`),
    onSuccess: () => void client.invalidateQueries({ queryKey: standKeys.plugins }),
    onError: (error) => errorToast(error instanceof Error ? error.message : "卸载失败"),
  })
}

export function usePluginCcRules() {
  return useCCList({ source_kind: "plugin" })
}

const noTodos: TodoTask[] = []
export const TODO_PAGE_SIZE = 20

export type TodoPageResponse = {
  tasks: TodoTask[]
  page: number
  size: number
  has_more: boolean
}

// 钉钉待办创建后列表接口存在短暂最终一致性延迟（1~3 秒），在窗口内保留刚创建的待办条目，
// 避免紧接着的列表重拉把新建项短暂冲掉，待远端索引落盘后自动去重合流。
const recentCreatedTodos = new Map<string, { task: TodoTask; expiresAt: number }>()
const RECENT_TODO_TTL_MS = 15_000

export function clearRecentCreatedTodosForTest() {
  recentCreatedTodos.clear()
}

function mergeRecentCreatedTodos(filter: "all" | "open" | "done", tasks: TodoTask[]): TodoTask[] {
  if (filter === "done" || recentCreatedTodos.size === 0) return tasks
  const now = Date.now()
  const existingIds = new Set(tasks.map((t) => t.id))
  const missing: TodoTask[] = []
  for (const [id, rec] of recentCreatedTodos.entries()) {
    if (rec.expiresAt <= now || existingIds.has(id)) {
      recentCreatedTodos.delete(id)
      continue
    }
    missing.push(rec.task)
  }
  return missing.length > 0 ? [...missing, ...tasks] : tasks
}

export function useTodos(filter: "all" | "open" | "done" = "all", enabled = true, searchQuery = "") {
  const doneParam = filter === "open" ? "false" : filter === "done" ? "true" : "all"
  const q = searchQuery.trim()
  const query = useInfiniteQuery({
    queryKey: ["stand-workspace", "plugin-todos", doneParam, q] as const,
    initialPageParam: 1,
    queryFn: async ({ pageParam }) => {
      const qs = new URLSearchParams({
        done: doneParam,
        page: String(pageParam),
        size: String(TODO_PAGE_SIZE),
      })
      if (q) qs.set("q", q)
      const res = await api.get<Partial<TodoPageResponse>>(`/api/plugins/todos?${qs.toString()}`)
      const rawTasks = res.tasks ?? []
      const pageTasks = pageParam === 1 && !q ? mergeRecentCreatedTodos(filter, rawTasks) : rawTasks
      const size = res.size ?? TODO_PAGE_SIZE
      const hasMore = typeof res.has_more === "boolean" ? res.has_more : rawTasks.length >= size
      return {
        tasks: pageTasks,
        page: res.page ?? pageParam,
        size,
        has_more: hasMore,
      } satisfies TodoPageResponse
    },
    getNextPageParam: (lastPage, allPages) => {
      if (!lastPage.has_more || lastPage.tasks.length === 0) return undefined
      // 防御性护栏：如果新页没有带来任何未见过的新 ID（例如服务端/平台重复返回上一页），立即停止翻页，杜绝无限循环请求。
      if (allPages.length > 1) {
        const prevIds = new Set<string>()
        for (let i = 0; i < allPages.length - 1; i++) {
          for (const t of allPages[i].tasks) prevIds.add(t.id)
        }
        const hasNewItem = lastPage.tasks.some((t) => !prevIds.has(t.id))
        if (!hasNewItem) return undefined
      }
      return lastPage.page + 1
    },
    enabled,
    staleTime: 30_000,
    retry: false,
  })
  const tasks = useMemo(() => {
    const pages = query.data?.pages
    if (!pages || pages.length === 0) return noTodos
    const seen = new Set<string>()
    const merged: TodoTask[] = []
    for (const page of pages) {
      for (const task of page.tasks) {
        if (!seen.has(task.id)) {
          seen.add(task.id)
          merged.push(task)
        }
      }
    }
    return merged
  }, [query.data])
  return { ...query, tasks }
}

export function useCreateTodo() {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (input: { title: string; due_at?: string; priority?: number }) =>
      api.post<TodoTask>("/api/plugins/todos", input),
    onSuccess: (created, input) => {
      const task: TodoTask = {
        id: created?.id || `local-${Date.now()}`,
        title: created?.title || input.title,
        done: false,
        due_at: created?.due_at || input.due_at,
        created_at: created?.created_at || new Date().toISOString(),
        priority: created?.priority || input.priority,
        profile: created?.profile,
      }
      recentCreatedTodos.set(task.id, { task, expiresAt: Date.now() + RECENT_TODO_TTL_MS })
      for (const doneParam of ["false", "all"] as const) {
        client.setQueryData<InfiniteData<TodoPageResponse>>(["stand-workspace", "plugin-todos", doneParam, ""], (prev) => {
          if (!prev || prev.pages.length === 0) {
            return {
              pages: [{ tasks: [task], page: 1, size: TODO_PAGE_SIZE, has_more: false }],
              pageParams: [1],
            }
          }
          if (prev.pages.some((p) => p.tasks.some((t) => t.id === task.id))) return prev
          const [first, ...rest] = prev.pages
          return {
            ...prev,
            pages: [{ ...first, tasks: [task, ...first.tasks] }, ...rest],
          }
        })
      }
      // 延迟轻刷以等待钉钉列表索引收敛，并在 3.5s 后补一次同步确认
      window.setTimeout(() => {
        void client.invalidateQueries({ queryKey: ["stand-workspace", "plugin-todos"] })
      }, 1200)
      window.setTimeout(() => {
        void client.invalidateQueries({ queryKey: ["stand-workspace", "plugin-todos"] })
      }, 3500)
    },
    onError: (error) => errorToast(error instanceof Error ? error.message : "创建待办失败"),
  })
}

export function useUpdateTodo() {
  const client = useQueryClient()
  return useMutation({
    mutationFn: ({
      id,
      title,
      due_at,
      priority,
    }: {
      id: string
      title?: string
      due_at?: string
      priority?: number
    }) =>
      api.patch<{ ok: boolean; id: string }>(`/api/plugins/todos/${encodeURIComponent(id)}`, {
        ...(title !== undefined ? { title } : {}),
        ...(due_at !== undefined ? { due_at } : {}),
        ...(priority !== undefined ? { priority } : {}),
      }),
    onSuccess: (_res, { id, title, due_at, priority }) => {
      const existingRecent = recentCreatedTodos.get(id)
      if (existingRecent) {
        recentCreatedTodos.set(id, {
          ...existingRecent,
          task: {
            ...existingRecent.task,
            ...(title !== undefined ? { title } : {}),
            ...(due_at !== undefined ? { due_at } : {}),
            ...(priority !== undefined ? { priority } : {}),
          },
        })
      }
      client.setQueriesData<InfiniteData<TodoPageResponse>>({ queryKey: ["stand-workspace", "plugin-todos"] }, (prev) => {
        if (!prev) return prev
        return {
          ...prev,
          pages: prev.pages.map((p) => ({
            ...p,
            tasks: p.tasks.map((t) =>
              t.id === id
                ? {
                    ...t,
                    ...(title !== undefined ? { title } : {}),
                    ...(due_at !== undefined ? { due_at } : {}),
                    ...(priority !== undefined ? { priority } : {}),
                  }
                : t,
            ),
          })),
        }
      })
      void client.invalidateQueries({ queryKey: ["stand-workspace", "plugin-todos"] })
    },
    onError: (error) => errorToast(error instanceof Error ? error.message : "更新待办失败"),
  })
}

export function useToggleTodoDone() {
  const client = useQueryClient()
  return useMutation({
    mutationFn: ({ id, done }: { id: string; done: boolean }) =>
      api.post<{ ok: boolean; id: string; done: boolean }>(`/api/plugins/todos/${encodeURIComponent(id)}/done`, { done }),
    onSuccess: (_res, { id, done }) => {
      if (done) recentCreatedTodos.delete(id)
      const updateGroup = (
        doneKey: "false" | "true" | "all",
        mapPage: (tasks: TodoTask[]) => TodoTask[],
      ) => {
        client.setQueriesData<InfiniteData<TodoPageResponse>>(
          { queryKey: ["stand-workspace", "plugin-todos", doneKey] },
          (prev) => {
            if (!prev) return prev
            return {
              ...prev,
              pages: prev.pages.map((p) => ({ ...p, tasks: mapPage(p.tasks) })),
            }
          },
        )
      }
      if (done) {
        updateGroup("false", (list) => list.filter((t) => t.id !== id))
      } else {
        updateGroup("true", (list) => list.filter((t) => t.id !== id))
      }
      updateGroup("all", (list) => list.map((t) => (t.id === id ? { ...t, done } : t)))
      return client.invalidateQueries({ queryKey: ["stand-workspace", "plugin-todos"] })
    },
    onError: (error) => errorToast(error instanceof Error ? error.message : "更新待办状态失败"),
  })
}

const noCalendarEvents: CalendarEvent[] = []

export function useCalendarEvents(start: string, end: string, enabled = true) {
  const query = useQuery({
    queryKey: ["stand-workspace", "plugin-calendar", start, end] as const,
    queryFn: () =>
      api.get<{ events: CalendarEvent[]; start: string; end: string }>(
        `/api/plugins/calendar/events?start=${encodeURIComponent(start)}&end=${encodeURIComponent(end)}`,
      ),
    enabled: enabled && Boolean(start && end),
    retry: false,
  })
  return { ...query, events: query.data?.events ?? noCalendarEvents }
}

export function useCreateCalendarEvent() {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (input: {
      title: string
      start: string
      end: string
      is_all_day?: boolean
      location?: string
      description?: string
      add_online_meeting?: boolean
    }) => api.post<CalendarEvent>("/api/plugins/calendar/events", input),
    onSuccess: () => void client.invalidateQueries({ queryKey: ["stand-workspace", "plugin-calendar"] }),
    onError: (error) => errorToast(error instanceof Error ? error.message : "创建日程失败"),
  })
}

export function useUpdateCalendarEvent() {
  const client = useQueryClient()
  return useMutation({
    mutationFn: ({
      eventId,
      title,
      start,
      end,
      location,
      description,
      is_all_day,
    }: {
      eventId: string
      title?: string
      start?: string
      end?: string
      location?: string
      description?: string
      is_all_day?: boolean
    }) =>
      api.patch<CalendarEvent>(`/api/plugins/calendar/events/${encodeURIComponent(eventId)}`, {
        ...(title !== undefined ? { title } : {}),
        ...(start !== undefined ? { start } : {}),
        ...(end !== undefined ? { end } : {}),
        ...(location !== undefined ? { location } : {}),
        ...(description !== undefined ? { description } : {}),
        ...(is_all_day !== undefined ? { is_all_day } : {}),
      }),
    onSuccess: () => void client.invalidateQueries({ queryKey: ["stand-workspace", "plugin-calendar"] }),
    onError: (error) => errorToast(error instanceof Error ? error.message : "修改日程失败"),
  })
}

export function useDeleteCalendarEvent() {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (eventId: string) =>
      api.delete<{ ok: boolean; id: string }>(`/api/plugins/calendar/events/${encodeURIComponent(eventId)}`),
    onSuccess: () => void client.invalidateQueries({ queryKey: ["stand-workspace", "plugin-calendar"] }),
    onError: (error) => errorToast(error instanceof Error ? error.message : "取消日程失败"),
  })
}

/** 保存一条 CC（新建或修改） */
export function useSaveCcRule() {
  const put = usePutCC()
  const subscriptions = useSubscriptionList()
  return ({ subscriptionId, rule }: { subscriptionId: string; rule: ConversationTrigger }, options?: { onSuccess?: (saved: CCRule) => void }) =>
    put.mutate(triggerToRule(rule, subscriptionId, subscriptions.find(({ id }) => id === subscriptionId)), {
      onSuccess: options?.onSuccess,
      onError: (error) => errorToast(error instanceof Error ? error.message : "保存失败"),
    })
}

export function useRemoveCcRule() {
  const remove = useDeleteCC()
  return ({ ruleId }: { subscriptionId: string; ruleId: string }) => remove.mutate(ruleId, {
    onError: (error) => errorToast(error instanceof Error ? error.message : "删除失败"),
  })
}

/** 暂停 / 恢复整个对话：对话停用后它的消息不再触发任何处理 */
export function usePauseConversation() {
  const update = useUpdateSubscription()
  return ({ subscriptionId, paused }: { subscriptionId: string; paused: boolean }) =>
    update.mutate({ id: subscriptionId, patch: { enabled: !paused } })
}

/** 新对话的默认规则：和 CC 同一份草稿，standIds 为空表示交给新对话自己的 Stand */
export type DefaultRule = Omit<ConversationTrigger, "id">

export function useDefaultRules(): Partial<Record<CCDefaultKind, DefaultRule>> | undefined {
  const defaults = useCCDefaults().data
  return useMemo(() => defaults && { direct: defaultToTrigger(defaults.direct), group_mentions: defaultToTrigger(defaults.group_mentions) }, [defaults])
}

export function useSaveDefaultRule() {
  const put = usePutCCDefault()
  const stored = useCCDefaults().data
  return ({ kind, rule }: { kind: CCDefaultKind; rule: DefaultRule }, options?: { onSuccess?: () => void }) =>
    put.mutate({ kind, rule: triggerToDefault(rule, stored?.[kind]) }, {
      onSuccess: options?.onSuccess,
      onError: (error) => errorToast(error instanceof Error ? error.message : "保存失败"),
    })
}
