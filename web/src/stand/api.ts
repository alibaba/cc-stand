import { useMemo } from "react"
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { api } from "@/api/client"
import { activityMissions, confirmMissionStand, openMissionsQuery } from "@/api/missions"
import { missionAttention, missionAttentionLabel } from "@/lib/mission"
import { useInbox, useSubscriptions, useUpdateSubscription } from "@/api/queries"
import {
  ROOT_STAND_ID, standKeys, useCCDefaults, useCCList, useCreateTreeNode, useDeleteCC, usePatchStand as usePatchStandInfo, usePutCC, usePutCCDefault,
  useStands as useStandInfos, type CCDefaultKind, type CCRule, type StandInfo,
} from "@/api/stands"
import { standCharacters, type StandCharacter } from "@/components/stand-avatar"
import { errorToast } from "@/lib/error-toast"
import { formatTime, toMillis } from "@/lib/time"
import type { InboxRow, MissionRecord, Subscription } from "@/types/api"
import { isConversationRound, reviewState } from "./review"
import type { ActivityEntry, ActivityStatus, ContinuationActivity } from "./activity"
import { routeEntry } from "./routing"
import { defaultToTrigger, ruleToTrigger, triggerToDefault, triggerToRule } from "./cc"
import { conversationTriggerLabel, defaultStandInstructions, type ConversationTrigger, type Stand, type StandRound } from "./stands"
import type { CalendarEvent, PluginEntry, PluginWatchStatus, TodoTask } from "./plugins"

// 页面读写 Stand、CC、动态的唯一入口。数据全部来自后端：Stand 与知识库是 /api/stands、/api/tree，
// CC 是 /api/cc，动态由收件箱轮次（带着处理它的 Stand 和 CC）和事项现场拼成。

// 没数据时返回固定的空值，避免每次渲染都是新对象
const noStands: Stand[] = []
const noRecord = {}
const noSubscriptions: Subscription[] = []
const noInbox: InboxRow[] = []
const noContinuations: ContinuationActivity[] = []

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
  /** 同一对话中的额外消息、定时和脚本 CC */
  rules: ConversationTrigger[]
  /** 这个对话自己的 Stand：没起名时只服务这个对话；交给别的 Stand 后解除绑定就回到它 */
  ownStand?: Stand
}

/** 全部对话的 CC（接管的和叠加的），按对话 id */
function useCcSnapshot(watchScriptsIn = "") {
  const { rules, data, dataUpdatedAt } = useCCList({}, { watchScriptsIn })
  const routing = data?.routing
  const subscriptions = useSubscriptionList()
  const grouped = useMemo(() => {
    if (rules.length === 0) return noRecord as Record<string, ConversationTrigger[]>
    const grouped: Record<string, ConversationTrigger[]> = {}
    for (const rule of rules) {
      if (rule.source.kind !== "conversation" && rule.source.kind !== "timer" && rule.source.kind !== "script") continue
      const conversation = subscriptions.find(({ id }) => id === rule.source.ref)
      ;(grouped[rule.source.ref] ??= []).push({ ...ruleToTrigger(rule, conversation), routes: routing?.[rule.id] })
    }
    return grouped
  }, [rules, subscriptions, routing])
  return { grouped, dataUpdatedAt }
}

export function useAllCcRules() {
  return useCcSnapshot().grouped
}

const noRules: ConversationTrigger[] = []

/** 某个对话的 CC：交给了谁（接管 CC），另外叠加了哪些，以及它自己的 Stand */
export function useConversationStand(subscriptionId: string, watchScripts = false): ConversationCc {
  const rules = useCcSnapshot(watchScripts ? subscriptionId : "").grouped[subscriptionId] ?? noRules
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
        // 定时 CC 可能已改期或删除，历史轮次保留当时的计划点。
        trigger: item.timer_due_at ? `${item.script || item.script_result ? "脚本" : "定时"} · ${formatTime(item.timer_due_at)}` : rule ? conversationTriggerLabel(rule) : "",
      }
    }
    return rounds
  }, [inbox, allRules, stands])
}

function replyStatus(item: InboxRow): ActivityStatus {
  const state = reviewState(item)
  return state === "draft" || state === "unknown" ? "pending" : state
}

/** 回复类动态的标题直接用内容：草稿或已发出的回复；没有回复时用处理说明 */
function replyTitle(item: InboxRow) {
  if (item.preview) return item.preview
  const reply = item.action_plan?.actions.find(action => action.type === "reply")
  return item.reply_draft || (reply && "content" in reply ? String(reply.content ?? "") : "") || item.decision?.reasoning || item.message.content
}

export function useCancelWake() {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (id: string) => api.post(`/api/continuations/${encodeURIComponent(id)}/cancel`, {}),
    onSettled: () => client.invalidateQueries({ queryKey: ["continuations"] }),
    onError: () => errorToast("未能取消，请刷新确认是否已经唤醒"),
  })
}

function continuationEntry(continuation: ContinuationActivity): ActivityEntry {
  const status: ActivityStatus = continuation.blocked ? "pending"
    : continuation.status === "failed" || continuation.round_status === "failed" ? "failed"
      : continuation.status === "scheduled" || continuation.status === "pending" || continuation.round_status === "queued" || continuation.round_status === "processing"
        ? "active" : "done"
  return {
    id: `continuation-${continuation.id}`, kind: "continuation", status, title: continuation.title || (continuation.kind === "wake" ? "定时唤醒" : "Stand 接力"),
    at: continuation.updated_at, subscriptionId: continuation.from_scope, standIds: [continuation.from_stand, continuation.to_stand],
    target: { continuation },
  }
}

/** 插件触发器开的轮次，正文来自外部 */
function isPluginRound(item: InboxRow) {
  return Boolean(item.message.id?.startsWith("plugin-event-"))
}

/** 动态：不传对话即全部对话。收件箱轮次和事项现场拼成同一种条目，按时间倒序；跨对话的事项只算一次 */
export function useActivity(subscriptionIds?: string[]): { entries: ActivityEntry[] } {
  const inbox = useInbox().data ?? noInbox
  const rounds = useStandRounds()
  const { grouped: rules, dataUpdatedAt } = useCcSnapshot()
  const continuations = useQuery({
    queryKey: ["continuations"], queryFn: () => api.get<{ entries: ContinuationActivity[] }>("/api/continuations"),
    staleTime: 15_000, refetchInterval: 30_000, retry: false,
  }).data?.entries ?? noContinuations
  const subscriptions = useSubscriptionList()
  const scope = subscriptionIds ?? subscriptions.map(({ id }) => id)
  const scopeKey = scope.join("\n")
  const missionPage = useQuery({
    ...(subscriptionIds?.length === 1 ? openMissionsQuery(subscriptionIds[0]) :
      { queryKey: ["missions", "list", "activity", "all"], queryFn: activityMissions }),
    staleTime: 60_000,
  }).data
  return useMemo(() => {
    const inScope = new Set(scope)
    const routes: ActivityEntry[] = []
    const byMessage = new Map<string, string>()
    const byId = new Map(inbox.map(item => [item.id, item]))
    for (const item of inbox) {
      if (!item.cc_id || !inScope.has(item.subscription_id)) continue
      for (const id of item.triggered_message_ids ?? [item.message.id]) {
        if (id) byMessage.set(`${item.cc_id}:${id}`, item.id)
      }
    }
    for (const subId of inScope) {
      for (const rule of rules[subId] ?? []) {
        for (const route of rule.routes ?? []) {
          if (route.status === "routing") continue
          // 匹配和后续回复各有一条动态。只有关联到同一会话的同一条 CC 时才允许跳转。
          const entry = routeEntry(rule, route, subId, dataUpdatedAt)
          const roundId = route.round_id || byMessage.get(`${rule.id}:${route.message_id}`)
          const round = roundId ? byId.get(roundId) : undefined
          if (route.status === "matched" && route.stage !== "failed" && round?.cc_id === rule.id && round.subscription_id === subId) {
            entry.target = { inboxId: round.id }
          }
          routes.push(entry)
        }
      }
    }
    const continuationEntries = continuations
      .filter(item => !subscriptionIds || inScope.has(item.from_scope) || inScope.has(item.to_scope))
      .map(continuationEntry)
    // 接力与真正需要审批的回复是不同的记录，不能让内部交办产生发送按钮。
    // 插件触发的轮次不属于任何对话，只列在全局动态里。
    const replies: ActivityEntry[] = inbox.filter(item => (inScope.has(item.subscription_id) || !subscriptionIds && isPluginRound(item))
      && isConversationRound(item)).map(item => ({
      id: `reply-${item.id}`, kind: "reply", status: replyStatus(item), title: replyTitle(item), item,
      outcome: item.no_reply || item.status === "ignored" && item.decision?.action === "ignore" ? "无需回复" : undefined,
      at: item.sent_at ?? item.updated_at, subscriptionId: item.subscription_id, planId: item.plan_id ?? item.action_plan?.plan_id,
      standIds: rounds[item.id]?.standIds ?? [], trigger: rounds[item.id]?.trigger || undefined, target: { inboxId: item.id },
      pluginEvent: isPluginRound(item) ? item.message.content : undefined,
    }))
    const seen = new Set<string>()
    const missions: ActivityEntry[] = []
    for (const record of missionPage?.records ?? []) {
      if (seen.has(record.id)) continue
      const subscriptionId = [record.origin_subscription_id, ...record.participants].find(id => inScope.has(id))
      if (!subscriptionId) continue
      seen.add(record.id)
      // 停住了的事项等本人定，和草稿一样列进待你处理；处理完它自己回到进行中
      const stopped = missionAttention(record).map(reason => missionAttentionLabel[reason]).join("、")
      missions.push({
        id: `mission-${record.id}`, kind: "mission", status: record.archived_at ? "done" : stopped ? "pending" : "active", title: record.goal,
        detail: stopped ? `事项停住了：${stopped}` : record.progress, outcome: stopped ? "停住了" : undefined,
        at: record.updated_at, subscriptionId, standIds: [], target: { missionId: record.id },
      })
    }
    // 两类时间的时区写法不同（事项是 UTC，轮次是本机时区），按时刻比，不按字符串比
    return { entries: [...replies, ...missions, ...continuationEntries, ...routes].sort((a, b) => toMillis(b.at) - toMillis(a.at)) }
  }, [inbox, rounds, rules, scopeKey, missionPage, dataUpdatedAt, continuations, subscriptionIds === undefined])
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
export function usePluginCatalog(sortBy: "stars" | "updated" = "stars") {
  const path = sortBy === "updated" ? "/api/plugins?sort=updated" : "/api/plugins"
  return useQuery({
    queryKey: [...standKeys.plugins, sortBy] as const,
    queryFn: () => api.get<{ plugins: PluginEntry[] }>(path),
    staleTime: 10_000,
  })
}

export function usePlugins(sortBy: "stars" | "updated" = "stars"): PluginEntry[] {
  return usePluginCatalog(sortBy).data?.plugins ?? noPlugins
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

/** 插件 CC 的检查状态，按 CC id 取；打开配置弹窗时才查 */
export function usePluginWatches(enabled: boolean) {
  const watches = useQuery({
    queryKey: [...standKeys.plugins, "watches"] as const,
    queryFn: () => api.get<{ watches: PluginWatchStatus[] }>("/api/plugins/watches"),
    enabled,
    refetchInterval: 15_000,
  }).data?.watches
  return useMemo(() => new Map(watches?.map((status) => [status.cc_id, status])), [watches])
}

const noTodos: TodoTask[] = []

export function useTodos(filter: "all" | "open" | "done" = "all", enabled = true) {
  const doneParam = filter === "open" ? "false" : filter === "done" ? "true" : "all"
  const query = useQuery({
    queryKey: ["stand-workspace", "plugin-todos", doneParam] as const,
    queryFn: () => api.get<{ tasks: TodoTask[] }>(`/api/plugins/todos?done=${doneParam}&size=100`),
    enabled,
    retry: false,
  })
  return { ...query, tasks: query.data?.tasks ?? noTodos }
}

export function useCreateTodo() {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (input: { title: string; due_at?: string; priority?: number }) =>
      api.post<TodoTask>("/api/plugins/todos", input),
    onSuccess: () => void client.invalidateQueries({ queryKey: ["stand-workspace", "plugin-todos"] }),
    onError: (error) => errorToast(error instanceof Error ? error.message : "创建待办失败"),
  })
}

export function useToggleTodoDone() {
  const client = useQueryClient()
  return useMutation({
    mutationFn: ({ id, done }: { id: string; done: boolean }) =>
      api.post<{ ok: boolean; id: string; done: boolean }>(`/api/plugins/todos/${encodeURIComponent(id)}/done`, { done }),
    onSuccess: () => client.invalidateQueries({ queryKey: ["stand-workspace", "plugin-todos"] }),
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

/** 给 CC 换 Stand，换成功了再逐件确认 picked 由新的 Stand 接着跟；哪一件没确认成，它就还停着。
 *  换人会让发起它的界面卸载，确认放在 mutation 里才不会跟着丢。 */
export function useReassignCcRule() {
  const put = usePutCC()
  const client = useQueryClient()
  const subscriptions = useSubscriptionList()
  const reassign = useMutation({
    mutationFn: async ({ subscriptionId, rule, picked }: { subscriptionId: string; rule: ConversationTrigger; picked: MissionRecord[] }) => {
      const saved = await put.mutateAsync(triggerToRule(rule, subscriptionId, subscriptions.find(({ id }) => id === subscriptionId)))
      const failed = await confirmMissionStand(picked, rule.standIds[0])
      if (failed.length) errorToast(`没确认成，还停着：${failed.map(record => record.goal).join("、")}`)
      return saved
    },
    onSettled: () => client.invalidateQueries({ queryKey: ["missions"] }),
    onError: (error) => errorToast(error instanceof Error ? error.message : "保存失败"),
  })
  return reassign.mutate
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
