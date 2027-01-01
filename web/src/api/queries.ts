import {
  type InfiniteData,
  useInfiniteQuery,
  useMutation,
  useMutationState,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query"
import { ApiError, api } from "@/api/client"
import {
  getConfigEtag,
  hasConfigConflict,
  recordConfigConflict,
  recordConfigRead,
  recordConfigSaved,
  resetConfigVersion,
} from "@/api/config-occ"
import type {
  ActiveConversation,
  ActiveProfile,
  BatchDismissResponse,
  BatchRetryResponse,
  BlockedInboxEntry,
  Config,
  Contact,
  DaemonStatus,
  DeviceLoginState,
  DWSAuthorizationDetails,
  DWSAuthorizationGrantInput,
  DWSAuthorizationGrantResponse,
  DWSInstallState,
  DWSProfileDeleteInput,
  DWSProfileDeleteResponse,
  DWSStatusResponse,
  DWSFixResponse,
  ExecutionSessionInfo,
  Group,
  InboxItem,
  InboxRow,
  PromptProfile,
  PromptRole,
  PromptRisk,
  ReactionEmojiOptions,
  RepairPreview,
  SelfInfo,
  StatusResponse,
  StockMigrationConfirmResponse,
  Subscription,
  SubscriptionMessages,
  VersionCheckResponse,
  VersionUpdateResponse,
} from "@/types/api"

export const queryKeys = {
  status: ["status"] as const,
  config: ["config"] as const,
  reactionEmojis: ["reaction-emojis"] as const,
  promptProfiles: ["prompt-profiles"] as const,
  globalSettings: ["global-settings"] as const,
  subscriptions: ["subscriptions"] as const,
  subscription: (id: string) => ["subscriptions", id] as const,
  subscriptionMessages: (id: string) =>
    ["subscriptions", id, "messages"] as const,
  subscriptionCleanupVersion: (id: string) => ["subscription-cleanup", id, "version"] as const,
  inbox: ["inbox"] as const,
  blockedInbox: ["inbox-blocked"] as const,
  inboxItem: (id: string) => ["inbox", "detail", id] as const,
  executionSessions: ["execution-sessions"] as const,
  daemonStatus: ["daemon", "status"] as const,
  dwsStatus: ["dws", "status"] as const,
  dwsRepairPreview: ["dws", "repair-preview"] as const,
  dwsAuthorization: ["dws", "authorization"] as const,
  activeProfiles: ["dws", "active-profiles"] as const,
  self: ["self"] as const,
  agentsMd: (id: string) => ["subscriptions", id, "agents-md"] as const,
  memoryFiles: (id: string) => ["subscriptions", id, "memory"] as const,
  dreams: (id: string) => ["subscriptions", id, "dreams"] as const,
}

// ---------- Queries ----------

export function useStatus() {
  return useQuery({
    queryKey: queryKeys.status,
    queryFn: () => api.get<StatusResponse>("/api/status"),
    staleTime: 60_000,
    retry: false,
  })
}

export function useCheckVersion() {
  return useMutation({
    mutationFn: () => api.get<VersionCheckResponse>("/api/version/check"),
  })
}

export function useVersionStatus() {
  return useQuery({
    queryKey: ["version", "check"],
    queryFn: () => api.get<VersionCheckResponse>("/api/version/check"),
    staleTime: 30 * 60_000,
    refetchInterval: 30 * 60_000,
    retry: false,
  })
}

export function useApplyVersionUpdate() {
  return useMutation({
    mutationFn: (updateToken?: string) =>
      api.post<VersionUpdateResponse>(
        "/api/version/update",
        updateToken ? { update_token: updateToken } : undefined,
      ),
  })
}

export function useConfig() {
  return useQuery({
    queryKey: queryKeys.config,
    queryFn: async () => {
      const { body, etag } = await api.getWithMeta<Config>("/api/config")
      recordConfigRead(body, etag)
      return body
    },
  })
}

export function useReactionEmojis(platform = "dingtalkdws") {
  return useQuery({
    queryKey: [...queryKeys.reactionEmojis, platform],
    queryFn: () => api.get<ReactionEmojiOptions>(`/api/reaction-emojis?platform=${encodeURIComponent(platform)}`),
    staleTime: Infinity,
  })
}

export interface PromptTemplateDefinition {
  id: string
  label: string
  description: string
  instructions: string
}

export interface PromptProfileCatalog {
  roles: Array<PromptTemplateDefinition & { id: PromptRole }>
  risks: Array<PromptTemplateDefinition & { id: PromptRisk }>
  defaults: { role: PromptRole; risk: PromptRisk }
  hard_boundaries: string[]
}

export function usePromptProfiles() {
  return useQuery({
    queryKey: queryKeys.promptProfiles,
    queryFn: () => api.get<PromptProfileCatalog>("/api/prompt-profiles"),
    staleTime: Infinity,
  })
}

export interface GlobalSettings {
  language: string
  attachment_send: string
  log_level: string
  idle_timeout_mins: number
  thinking_messages: boolean
  thinking_max_len: number
  tool_messages: boolean
  tool_max_len: number
  stream_preview_enabled: boolean
  stream_preview_interval_ms: number
  rate_limit_max_messages: number
  rate_limit_window_secs: number
  queue_max_depth: number
  reply_disclaimer_enabled: boolean
  reply_disclaimer_text: string
  global_execution_rules: string
  global_reply_rules: string
  prompt_profile: PromptProfile
}

// Management API wraps responses in {ok, data}. Extract the inner payload,
// falling back to the raw response when the wrapper is absent.
function unwrapMgmt<T>(raw: unknown): T {
  if (raw && typeof raw === "object" && "data" in raw && (raw as { data: unknown }).data != null) {
    return (raw as { data: T }).data
  }
  return raw as T
}

export function useGlobalSettings() {
  return useQuery({
    queryKey: queryKeys.globalSettings,
    queryFn: async () => {
      const raw = await api.get<unknown>("/api/v1/settings")
      return unwrapMgmt<GlobalSettings>(raw)
    },
  })
}

export function useUpdateGlobalSettings() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: async (updates: Partial<GlobalSettings>) => {
      const raw = await api.patch<unknown>("/api/v1/settings", updates)
      return unwrapMgmt<GlobalSettings>(raw)
    },
    onMutate: async (updates) => {
      await Promise.all([
        qc.cancelQueries({ queryKey: queryKeys.globalSettings }),
        qc.cancelQueries({ queryKey: queryKeys.config }),
      ])
      const previous = qc.getQueryData<GlobalSettings>(queryKeys.globalSettings)
      const previousConfig = qc.getQueryData<Config>(queryKeys.config)
      if (previous) {
        qc.setQueryData<GlobalSettings>(queryKeys.globalSettings, {
          ...previous,
          ...updates,
        })
      }
      if (previousConfig) {
        qc.setQueryData<Config>(queryKeys.config, {
          ...previousConfig,
          global_execution_rules: updates.global_execution_rules ?? previousConfig.global_execution_rules,
          global_reply_rules: updates.global_reply_rules ?? previousConfig.global_reply_rules,
          prompt_profile: updates.prompt_profile ?? previousConfig.prompt_profile,
        })
      }
      return { previous, previousConfig }
    },
    onError: (_err, _updates, context) => {
      if (context?.previous) {
        qc.setQueryData(queryKeys.globalSettings, context.previous)
      }
      if (context?.previousConfig) {
        qc.setQueryData(queryKeys.config, context.previousConfig)
      }
    },
    onSettled: () => {
      qc.invalidateQueries({ queryKey: queryKeys.globalSettings })
      qc.invalidateQueries({ queryKey: queryKeys.config })
    },
  })
}

export function useSubscriptions() {
  return useQuery({
    queryKey: queryKeys.subscriptions,
    queryFn: () => api.get<Subscription[]>("/api/subscriptions"),
  })
}

// Both snapshots can contain complete rounds. Keep them only for quick back-navigation.
const TIMELINE_GC_MS = 15_000

export function useSubscriptionMessages(id: string | undefined) {
  const cleanupVersion = useQuery({
    queryKey: queryKeys.subscriptionCleanupVersion(id ?? ""),
    queryFn: () => 0,
    initialData: 0,
    enabled: false,
  })
  const messages = useQuery({
    queryKey: queryKeys.subscriptionMessages(id ?? ""),
    queryFn: ({ signal }) =>
      api.get<SubscriptionMessages>(
        `/api/subscriptions/${encodeURIComponent(id!)}/messages?limit=80&view=timeline`,
        { signal },
      ),
    gcTime: TIMELINE_GC_MS,
    enabled: !!id,
  })
  return { ...messages, cleanupVersion: cleanupVersion.data }
}

export function useSyncSubscriptionMessages(id: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: () =>
      api.post<{ subscription_id: string; new_messages: number }>(
        `/api/subscriptions/${encodeURIComponent(id)}/messages/sync`,
      ),
    onSuccess: (data) =>
      qc.invalidateQueries({
        queryKey: queryKeys.subscriptionMessages(data.subscription_id),
        exact: true,
      }),
  })
}

export function fetchOlderMessages(id: string, before: string) {
  return api.get<SubscriptionMessages>(
    `/api/subscriptions/${encodeURIComponent(id)}/messages?limit=80&before=${encodeURIComponent(before)}&view=timeline`,
  )
}

/** 和 Stand 直接对话的轮次不算对话里的处理：时间线、动态、计数都不含它，只在和 Stand 的对话里看 */
function withoutStandChat<T extends InboxRow>(items: T[]) {
  return items.some((item) => item.chat_session) ? items.filter((item) => !item.chat_session) : items
}

export function useInbox(opts?: { includeSystem?: boolean }) {
  const includeSystem = !!opts?.includeSystem
  return useQuery({
    queryKey: includeSystem ? [...queryKeys.inbox, "include-system"] : queryKeys.inbox,
    queryFn: () =>
      api.get<InboxRow[]>(
        includeSystem ? "/api/inbox?include_system=1" : "/api/inbox?view=activity",
      ),
    select: withoutStandChat<InboxRow>,
    refetchInterval: 15_000,
  })
}

/** 预览和详情分开缓存。轮次更改后，等新版详情加载完成才能再次操作。 */
export function useInboxDetail(row: InboxRow) {
  return useQuery({
    queryKey: [...queryKeys.inboxItem(row.id), row.revision, row.updated_at, row.status, row.plan_id],
    queryFn: () => api.get<InboxItem>(`/api/inbox/${encodeURIComponent(row.id)}`),
    gcTime: 15_000,
    retry: false,
  })
}

// Subscription-scoped inbox query for views that only render one subscription
// (timeline). The key stays under the ["inbox"] prefix, so the
// existing global inv.inbox() prefix invalidation still refreshes it, while the
// request and payload are limited to this subscription's items.
type TimelinePage = { items: InboxItem[]; next_before?: string }
type TimelineData = InfiniteData<TimelinePage, string>

function timelineItems(data: TimelineData) {
  return withoutStandChat(data.pages.flatMap(page => page.items))
}

export function useSubscriptionInbox(subscriptionId: string | undefined, focus?: string | null) {
  const key = [...queryKeys.inbox, subscriptionId ?? ""]
  return useInfiniteQuery({
    queryKey: focus ? [...key, "focus", focus] : key,
    meta: { timelineSubscription: subscriptionId },
    initialPageParam: "",
    queryFn: async ({ signal, pageParam }): Promise<TimelinePage> => {
      const params = new URLSearchParams({ subscription_id: subscriptionId!, view: "timeline", limit: "80" })
      if (focus) params.set("focus", focus)
      if (pageParam) params.set("before", pageParam)
      const data = await api.get<TimelinePage | InboxItem[]>(`/api/inbox?${params}`, { signal })
      // A previous bridge ignores the limit and returns the complete array.
      return Array.isArray(data) ? { items: data } : data
    },
    getNextPageParam: page => page.next_before,
    gcTime: focus ? 0 : TIMELINE_GC_MS,
    enabled: !!subscriptionId,
    select: timelineItems,
    refetchInterval: 15_000,
  })
}

/** 跨订阅阻塞条目汇总：failed / unknown / sending。 */
export function useBlockedInbox() {
  return useQuery({
    queryKey: queryKeys.blockedInbox,
    queryFn: () => api.get<BlockedInboxEntry[]>("/api/inbox/blocked"),
    refetchInterval: 15_000,
  })
}

export function useExecutionSessions() {
  return useQuery({
    queryKey: queryKeys.executionSessions,
    queryFn: () => api.get<ExecutionSessionInfo[]>("/api/execution-sessions"),
    refetchInterval: 15_000,
  })
}

export function useDaemonStatus() {
  return useQuery({
    queryKey: queryKeys.daemonStatus,
    queryFn: () => api.get<DaemonStatus>("/api/daemon/status"),
    refetchInterval: 20_000,
  })
}

export function fetchSelf() {
  return api.get<SelfInfo>("/api/self")
}

export function useAuthCheck() {
  return useQuery({
    queryKey: ["auth", "check"] as const,
    queryFn: () => api.get<SelfInfo>("/api/self"),
    retry: false,
    staleTime: 60_000,
  })
}

export function startDeviceLogin() {
  return api.post<DeviceLoginState>("/api/dws/device-login/start")
}

export function getDeviceLoginStatus() {
  return api.get<DeviceLoginState>("/api/dws/device-login")
}

export function cancelDeviceLogin() {
  return api.post<{ status: string }>("/api/dws/device-login/cancel")
}

export function useDwsStatus() {
  return useQuery({
    queryKey: queryKeys.dwsStatus,
    queryFn: () => api.get<DWSStatusResponse>("/api/dws/status"),
    retry: false,
    staleTime: 30_000,
  })
}

// 活跃组织清单（profile tag → 组织名）：侧栏据此把订阅绑定的组织显示成
// 组织名而非原始 profile id。
export function useActiveProfiles() {
  return useQuery({
    queryKey: queryKeys.activeProfiles,
    queryFn: fetchActiveProfiles,
    retry: false,
    staleTime: 30_000,
  })
}

export function useDwsAuthorization(enabled: boolean, polling = false) {
  return useQuery({
    queryKey: queryKeys.dwsAuthorization,
    queryFn: () => api.get<DWSAuthorizationDetails>("/api/dws/authorization"),
    enabled,
    retry: false,
    staleTime: 0,
    refetchInterval: polling ? 2_000 : false,
  })
}

export function useGrantDwsAuthorization() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (input: DWSAuthorizationGrantInput) =>
      api.post<DWSAuthorizationGrantResponse>("/api/dws/authorization", input),
    onSuccess: (data) => {
      qc.setQueryData(queryKeys.dwsAuthorization, data.details)
      qc.invalidateQueries({ queryKey: queryKeys.dwsStatus })
      qc.invalidateQueries({ queryKey: queryKeys.dwsAuthorization })
    },
  })
}

export function useDeleteDwsProfile() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (input: DWSProfileDeleteInput) =>
      api.post<DWSProfileDeleteResponse>("/api/dws/profiles/delete", input),
    onSuccess: (data) => {
      qc.setQueryData(queryKeys.dwsAuthorization, data.details)
      qc.invalidateQueries({ queryKey: queryKeys.dwsStatus })
      qc.invalidateQueries({ queryKey: queryKeys.dwsAuthorization })
      qc.invalidateQueries({ queryKey: queryKeys.subscriptions })
    },
  })
}

export function useDwsInstall() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: async (): Promise<DWSInstallState> => {
      let state = await api.post<DWSInstallState>("/api/dws/install")
      if (state.status !== "installing") return state
      // Windows 受控安装是后台任务；轮询到终态，避免 UI 只看到 installing。
      const deadline = Date.now() + 6 * 60_000
      while (Date.now() < deadline) {
        await new Promise((resolve) => setTimeout(resolve, 1000))
        state = await api.get<DWSInstallState>("/api/dws/install")
        if (state.status !== "installing") return state
      }
      throw new Error("DWS 安装超时，请稍后在设置页重新检测")
    },
    onSuccess: () => qc.invalidateQueries({ queryKey: queryKeys.dwsStatus }),
  })
}

export function useFixDws() {
  const qc = useQueryClient()
  return useMutation({
    // 一键到底：统一修复 + 存量固化一个动作完成（歧义订阅归入默认主组织）。
    mutationFn: () => api.post<DWSFixResponse>("/api/dws/fix", { one_click: true }),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: queryKeys.dwsStatus })
      // 统一修复一轮可能解除跨组织隔离：订阅上的警示标记与消息流要刷新。
      qc.invalidateQueries({ queryKey: queryKeys.subscriptions })
      qc.invalidateQueries({ queryKey: queryKeys.inbox })
      qc.invalidateQueries({ queryKey: queryKeys.dwsRepairPreview })
    },
  })
}

// useRepairPreview 只读拉取修复前态两分类计数，不触发任何修复动作。
export function useRepairPreview() {
  return useQuery({
    queryKey: queryKeys.dwsRepairPreview,
    queryFn: () => api.get<RepairPreview>("/api/dws/repair-preview"),
    refetchInterval: 60_000,
  })
}

// 存量固化一键确认：消费最近一轮统一修复产出的预填清单，确认后走窄增量
// 改绑（保 ID，记忆/游标零损失），订阅行的警示提示随之消失。
export function useConfirmStockMigration() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: () => api.post<StockMigrationConfirmResponse>("/api/dws/stock-migration/confirm"),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: queryKeys.dwsStatus })
      qc.invalidateQueries({ queryKey: queryKeys.subscriptions })
    },
  })
}

export interface SelfOverrideInput {
  userId?: string
  openId?: string
  name?: string
  profile?: string
}

// useOverrideSelf 支持用工号反推或直接填写当前用户 openDingTalkId。
export function useOverrideSelf() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: ({ userId, openId, name, profile }: SelfOverrideInput) =>
      api.post<SelfInfo>("/api/self/override", {
        user_id: userId,
        open_id: openId,
        name,
        ...(profile ? { profile } : {}),
      }),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: queryKeys.dwsStatus })
      qc.invalidateQueries({ queryKey: queryKeys.self })
      qc.invalidateQueries({ queryKey: queryKeys.subscriptions })
      qc.invalidateQueries({ queryKey: ["auth", "check"] })
    },
  })
}

export function searchPerson(q: string, platform?: string) {
  return api.get<Contact[]>(`/api/search/person?q=${encodeURIComponent(q)}${platform ? `&platform=${encodeURIComponent(platform)}` : ""}`)
}

export function searchGroup(q: string, platform?: string) {
  return api.get<Group[]>(`/api/search/group?q=${encodeURIComponent(q)}${platform ? `&platform=${encodeURIComponent(platform)}` : ""}`)
}

// 置顶会话列表不需要 query,直接拉。
export function fetchTopConversations(limit = 50, excludeMuted = false, platform?: string) {
  const params = new URLSearchParams({ limit: String(limit) })
  if (platform) params.set("platform", platform)
  if (excludeMuted) params.set("exclude-muted", "true")
  return api.get<ActiveConversation[]>(`/api/conversations/top?${params.toString()}`)
}

// 当前活跃组织清单（含组织名与主/当前标记）：候选行显式标注组织用。
export function fetchActiveProfiles() {
  return api.get<ActiveProfile[]>("/api/dws/active-profiles")
}

// ---------- Mutations ----------

function useInvalidate() {
  const qc = useQueryClient()
  return {
    config: () => qc.invalidateQueries({ queryKey: queryKeys.config }),
    subscriptions: () =>
      qc.invalidateQueries({ queryKey: queryKeys.subscriptions }),
    inbox: () => qc.invalidateQueries({ queryKey: queryKeys.inbox }),
    messages: (subscriptionId: string) =>
      qc.invalidateQueries({
        queryKey: queryKeys.subscriptionMessages(subscriptionId),
      }),
  }
}

export function useUpdateConfig() {
  const qc = useQueryClient()
  const inv = useInvalidate()
  return useMutation({
    mutationFn: async (config: Config) => {
      // 冲突未裁决时不再发起新的整份覆盖，避免静默丢掉另一侧改动。
      if (hasConfigConflict()) {
        throw new Error("存在未处理的配置冲突，请先在页面顶部的冲突提示中选择处理方式")
      }
      const etag = getConfigEtag()
      try {
        const { body, etag: nextEtag } = await api.putWithMeta<Config>(
          "/api/config",
          config,
          etag ? { "If-Match": etag } : undefined,
        )
        recordConfigSaved(body, nextEtag)
        return body
      } catch (err) {
        if (err instanceof ApiError && err.status === 409) {
          const details = err.details ?? {}
          const latestRaw = details.config
          const latest =
            latestRaw && typeof latestRaw === "object"
              ? (latestRaw as Config)
              : null
          // 409 body 里的 etag 由服务端直接写入，是权威强 ETag；响应头可能
          // 被压缩代理弱化，仅作兜底。
          const bodyEtag =
            typeof details.etag === "string" && details.etag.trim()
              ? details.etag.trim()
              : null
          recordConfigConflict({
            message: err.message,
            latest,
            latestEtag: bodyEtag ?? err.etag,
            pending: config,
          })
          // 不 invalidate / 不覆盖缓存：本地 dirty draft 保留，由用户显式裁决。
          throw new ApiError(
            409,
            "配置已被其他页面或窗口修改，本次改动未保存。请在页面顶部的冲突提示中查看最新配置，或保留当前草稿后重新保存。",
            details,
            err.etag,
          )
        }
        if (err instanceof ApiError && err.status === 428) {
          resetConfigVersion()
          throw new ApiError(
            428,
            "缺少配置版本信息，已重新加载最新配置，请确认改动后再次保存。",
            err.details,
          )
        }
        throw err
      }
    },
    onSuccess: (saved) => {
      // 保存成功后立即写回权威快照，避免「提示成功但刷新后内容不一致」。
      qc.setQueryData(queryKeys.config, saved)
      inv.config()
      inv.subscriptions()
      inv.inbox()
    },
    onError: (err) => {
      if (err instanceof ApiError && err.status === 428) {
        inv.config()
      }
    },
  })
}

export function useCreateSubscription() {
  const inv = useInvalidate()
  return useMutation({
    mutationFn: (sub: Partial<Subscription>) =>
      api.post<Subscription>("/api/subscriptions", sub),
    onSuccess: () => inv.subscriptions(),
  })
}

/**
 * 局部更新订阅：先读当前订阅，再合并 patch 后整体 PUT，
 * 避免局部 UI 保存覆盖未展示的 source / execution / prompt_profile 等字段
 * （契约要求）。
 */
export function useUpdateSubscription() {
  const qc = useQueryClient()
  const inv = useInvalidate()
  return useMutation({
    mutationFn: async ({
      id,
      patch,
    }: {
      id: string
      patch: Partial<Subscription>
    }) => {
      const current = await api.get<Subscription>(
        `/api/subscriptions/${encodeURIComponent(id)}`,
      )
      return api.put<Subscription>(
        `/api/subscriptions/${encodeURIComponent(id)}`,
        { ...current, ...patch },
      )
    },
    onSuccess: (subscription) => {
      qc.setQueryData(queryKeys.subscription(subscription.id), subscription)
      inv.subscriptions()
    },
  })
}

export function useDeleteSubscription() {
  const inv = useInvalidate()
  return useMutation({
    mutationFn: (id: string) =>
      api.delete<{ status: string }>(
        `/api/subscriptions/${encodeURIComponent(id)}`,
      ),
    onSuccess: () => inv.subscriptions(),
  })
}

export interface ConsoleTarget {
  cc_id: string
  stand_id: string
  binding_version: string
  task_id?: string
}

export interface ConsoleMessageInput {
  target?: ConsoleTarget
  content: string
  images?: File[]
}

export function consoleMessageBody(input: string | ConsoleMessageInput) {
  const message = typeof input === "string" ? { content: input } : input
  if (!message.images?.length) return { content: message.content, ...(message.target && { target: message.target }) }
  const form = new FormData()
  form.append("content", message.content)
  if (message.target) form.append("target", JSON.stringify(message.target))
  for (const image of message.images) form.append("images", image, image.name)
  return form
}

export function useDirectSend(subscriptionId: string) {
  const inv = useInvalidate()
  return useMutation({
    mutationFn: (input: string | ConsoleMessageInput) =>
      api.post<InboxItem>(
        `/api/subscriptions/${encodeURIComponent(subscriptionId)}/send`,
        consoleMessageBody(input),
      ),
    onSuccess: () => {
      inv.inbox()
      inv.messages(subscriptionId)
    },
    onError: () => { inv.inbox(); inv.messages(subscriptionId) },
  })
}

export function useProactiveSend(subscriptionId: string) {
  const inv = useInvalidate()
  return useMutation({
    mutationFn: (content: string) =>
      api.post<InboxItem>(
        `/api/subscriptions/${encodeURIComponent(subscriptionId)}/proactive`,
        { content },
      ),
    onSuccess: () => {
      inv.inbox()
      inv.messages(subscriptionId)
    },
  })
}

/** 控制台 Agent 轮次：默认私有；明确要求代发时仍由 Agent 提交 Turn 决策。 */
export function useStartAgentTurn(subscriptionId: string) {
  const inv = useInvalidate()
  const qc = useQueryClient()
  return useMutation({
    mutationKey: ["start-agent-turn", subscriptionId],
    onMutate: () => ({
      existingIds: qc.getQueriesData<TimelineData>({ predicate: q => q.meta?.timelineSubscription === subscriptionId })
        .flatMap(([, data]) => data ? timelineItems(data).map(i => i.id) : []),
    }),
    mutationFn: (input: string | ConsoleMessageInput) =>
      api.post<InboxItem>(
        `/api/subscriptions/${encodeURIComponent(subscriptionId)}/agent`,
        consoleMessageBody(input),
      ),
    onSuccess: (item) => {
      const filters = { predicate: (q: { meta?: Record<string, unknown> }) => q.meta?.timelineSubscription === subscriptionId }
      // Update only existing snapshots, including panes focused on an older round.
      void qc.cancelQueries(filters)
      qc.setQueriesData<TimelineData>(filters, (data) => {
        if (!data) return undefined
        const index = data.pages.findIndex(page => page.items.some(i => i.id === item.id))
        const pages = [...data.pages]
        const page = pages[Math.max(0, index)]
        const existing = page.items.find(i => i.id === item.id)
        // SSE may already have delivered a newer version than the POST receipt.
        if (existing && (existing.revision > item.revision || Date.parse(existing.updated_at) >= Date.parse(item.updated_at))) return data
        const items = existing ? page.items.map(i => i.id === item.id ? item : i) : [...page.items, item]
        pages[Math.max(0, index)] = { ...page, items }
        return { ...data, pages }
      })
      inv.inbox()
      inv.messages(subscriptionId)
    },
  })
}

/** 请求在途时的本地展示；不伪造 InboxItem 或 Agent 事件。 */
export function usePendingAgentTurns(subscriptionId: string) {
  return useMutationState({
    filters: { mutationKey: ["start-agent-turn", subscriptionId], status: "pending" },
    select: (mutation) => ({
      content: typeof mutation.state.variables === "string" ? mutation.state.variables : (mutation.state.variables as ConsoleMessageInput).content,
      target: typeof mutation.state.variables === "string" ? undefined : (mutation.state.variables as ConsoleMessageInput).target,
      images: typeof mutation.state.variables === "string" ? undefined : (mutation.state.variables as ConsoleMessageInput).images,
      submittedAt: mutation.state.submittedAt,
      existingIds: (mutation.state.context as { existingIds: string[] } | undefined)?.existingIds,
    }),
  })
}

function useInboxAction<TBody = void>(
  path: (id: string) => string,
) {
  const inv = useInvalidate()
  const qc = useQueryClient()
  return useMutation({
    mutationFn: ({
      id,
      body,
    }: {
      id: string
      subscriptionId?: string
      body?: TBody
    }) => api.post<{ status: string }>(path(id), body),
    onSettled: (_data, _error, vars) => {
      inv.inbox()
      qc.invalidateQueries({ queryKey: queryKeys.blockedInbox })
      if (vars.subscriptionId) inv.messages(vars.subscriptionId)
    },
  })
}

export function useApproveItem() {
  return useInboxAction<{ plan_id?: string }>((id) => `/api/inbox/${encodeURIComponent(id)}/approve`)
}

export function useReplyItem() {
  return useInboxAction<{ content: string }>(
    (id) => `/api/inbox/${encodeURIComponent(id)}/reply`,
  )
}

export function useIgnoreItem() {
  return useInboxAction((id) => `/api/inbox/${encodeURIComponent(id)}/ignore`)
}

export function useRetryActionPlan() {
  return useInboxAction((id) => `/api/inbox/${encodeURIComponent(id)}/action-plan/retry`)
}

export function useEditActionPlanReply() {
  return useInboxAction<{ plan_id: string; action_id: string; content: string }>(
    (id) => `/api/inbox/${encodeURIComponent(id)}/action-plan/reply`,
  )
}

export function useReconcileActionPlan() {
  return useInboxAction<{ executed: boolean }>(
    (id) => `/api/inbox/${encodeURIComponent(id)}/action-plan/reconcile`,
  )
}

export function useRecallSentAction() {
  return useInboxAction<{ plan_id: string; action_id: string }>(
    (id) => `/api/inbox/${encodeURIComponent(id)}/recall`,
  )
}

export function useInterruptItem() {
  return useInboxAction(
    (id) => `/api/inbox/${encodeURIComponent(id)}/interrupt`,
  )
}

export function useReprocessItem() {
  return useInboxAction(
    (id) => `/api/inbox/${encodeURIComponent(id)}/reprocess`,
  )
}

export function useSteerQueuedInstruction() {
  return useInboxAction<{ target_id: string }>(
    (id) => `/api/inbox/${encodeURIComponent(id)}/steer`,
  )
}

export function useAddInstruction() {
  return useInboxAction<{ content: string }>(
    (id) => `/api/inbox/${encodeURIComponent(id)}/instruction`,
  )
}

export function useConvertToDraft() {
  return useInboxAction(
    (id) => `/api/inbox/${encodeURIComponent(id)}/convert-to-draft`,
  )
}

export function useDismissAll() {
  const inv = useInvalidate()
  const qc = useQueryClient()
  return useMutation({
    mutationFn: () =>
      api.post<{ dismissed: number }>("/api/inbox/dismiss-all"),
    onSuccess: () => {
      inv.inbox()
      qc.invalidateQueries({ queryKey: queryKeys.blockedInbox })
    },
  })
}

function useBatchInbox<T extends BatchRetryResponse | BatchDismissResponse>(path: string, aggregate: (pages: T[]) => T) {
  const inv = useInvalidate()
  const qc = useQueryClient()
  return useMutation({
    mutationFn: async (ids: string[]) => {
      const pages: T[] = []
      // 每次请求最多 500 个不同的 ID。遇到通信错误立即停止，不重放。
      const unique = [...new Set(ids)]
      for (let index = 0; index < unique.length; index += 500) {
        const page = await api.post<T>(path, {
          ids: unique.slice(index, index + 500),
        })
        pages.push(page)
      }
      return aggregate(pages)
    },
    retry: false,
    onSettled: () => {
      inv.inbox()
      qc.invalidateQueries({ queryKey: queryKeys.blockedInbox })
    },
  })
}

export function useBatchRetryActionPlans() {
  return useBatchInbox<BatchRetryResponse>("/api/inbox/batch-retry", pages => ({
    retried: pages.reduce((sum, page) => sum + page.retried, 0),
    results: pages.flatMap(page => page.results),
  }))
}

export function useBatchDismissItems() {
  return useBatchInbox<BatchDismissResponse>("/api/inbox/batch-dismiss", pages => ({
    dismissed: pages.reduce((sum, page) => sum + page.dismissed, 0),
    results: pages.flatMap(page => page.results),
  }))
}

export function useDismissSubscription() {
  const inv = useInvalidate()
  return useMutation({
    mutationFn: (subscriptionId: string) =>
      api.post<{ dismissed: number }>(
        `/api/subscriptions/${encodeURIComponent(subscriptionId)}/dismiss-all`,
      ),
    onSuccess: (_data, subscriptionId) => {
      inv.inbox()
      inv.messages(subscriptionId)
    },
  })
}

export function usePollOnce() {
  const inv = useInvalidate()
  return useMutation({
    mutationFn: () => api.post<{ new_messages: number }>("/api/poll-once"),
    onSuccess: () => inv.inbox(),
  })
}

export function useDaemonControl() {
  const qc = useQueryClient()
  const invalidate = () =>
    qc.invalidateQueries({ queryKey: queryKeys.daemonStatus })
  const start = useMutation({
    mutationFn: () => api.post<{ status: string }>("/api/daemon/start"),
    onSuccess: invalidate,
  })
  const stop = useMutation({
    mutationFn: () => api.post<{ status: string }>("/api/daemon/stop"),
    onSuccess: invalidate,
  })
  return { start, stop }
}

// ---------- AGENTS.md + Memory ----------

export interface MemoryInitResult {
  subscription_id: string
  status: "completed" | "partial"
  message_count: number
  since: string
  until: string
  next_since?: string
  files: string[]
  dream_enabled: boolean
}

export interface DreamSummary {
  date: string
  report?: string
  diff?: string
  modified?: string
}

export function initSubscriptionMemory(
  subscriptionId: string,
  body: { since?: string; enable_dream?: boolean; async?: boolean },
) {
  return api.post<MemoryInitResult>(
    `/api/subscriptions/${encodeURIComponent(subscriptionId)}/init-memory`,
    body,
  )
}

export function useInitMemory(subscriptionId: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (body: { since?: string; enable_dream?: boolean; async?: boolean }) =>
      initSubscriptionMemory(subscriptionId, body),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: queryKeys.agentsMd(subscriptionId) })
      qc.invalidateQueries({ queryKey: queryKeys.memoryFiles(subscriptionId) })
      qc.invalidateQueries({ queryKey: queryKeys.dreams(subscriptionId) })
      qc.invalidateQueries({ queryKey: queryKeys.config })
    },
  })
}
