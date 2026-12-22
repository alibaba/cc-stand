import {
  type QueryClient,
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
  CleanupJob,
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
  PromptProfile,
  PromptRole,
  PromptRisk,
  ReactionEmojiOptions,
  RepairPreview,
  SelfInfo,
  SessionsMap,
  StatusResponse,
  StockMigrationConfirmResponse,
  Subscription,
  SubscriptionCategoriesResponse,
  SubscriptionCleanupInput,
  SubscriptionCleanupPreview,
  SubscriptionForkTarget,
  SubscriptionMessages,
  VersionCheckResponse,
  VersionUpdateResponse,
} from "@/types/api"

export const queryKeys = {
  sessionShortcuts: ["session-shortcuts"] as const,
  status: ["status"] as const,
  config: ["config"] as const,
  reactionEmojis: ["reaction-emojis"] as const,
  promptProfiles: ["prompt-profiles"] as const,
  globalSettings: ["global-settings"] as const,
  promptPreview: (draft: PromptPreviewDraft | undefined) => ["prompt-preview", draft ?? null] as const,
  subscriptionPromptPreview: (id: string) => ["subscription-prompt-preview", id] as const,
  subscriptions: ["subscriptions"] as const,
  subscription: (id: string) => ["subscriptions", id] as const,
  subscriptionMessages: (id: string) =>
    ["subscriptions", id, "messages"] as const,
  subscriptionCleanupPreview: (id: string) => ["subscription-cleanup", id, "preview"] as const,
  subscriptionCleanupJob: (id: string, jobId: string) => ["subscription-cleanup", id, "jobs", jobId] as const,
  subscriptionCleanupRequest: (id: string) => ["subscription-cleanup", id, "request"] as const,
  subscriptionCleanupVersion: (id: string) => ["subscription-cleanup", id, "version"] as const,
  inbox: ["inbox"] as const,
  blockedInbox: ["inbox-blocked"] as const,
  inboxItem: (id: string) => ["inbox", id] as const,
  sessions: ["sessions"] as const,
  executionSessions: ["execution-sessions"] as const,
  daemonStatus: ["daemon", "status"] as const,
  dwsStatus: ["dws", "status"] as const,
  dwsRepairPreview: ["dws", "repair-preview"] as const,
  dwsAuthorization: ["dws", "authorization"] as const,
  activeProfiles: ["dws", "active-profiles"] as const,
  subscriptionCategories: ["dws", "subscription-categories"] as const,
  self: ["self"] as const,
  agentsMd: (id: string) => ["subscriptions", id, "agents-md"] as const,
  memoryFiles: (id: string) => ["subscriptions", id, "memory"] as const,
  memoryFile: (id: string, name: string) =>
    ["subscriptions", id, "memory", name] as const,
  dreams: (id: string) => ["subscriptions", id, "dreams"] as const,
  dream: (id: string, date: string) => ["subscriptions", id, "dreams", date] as const,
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

export interface PromptRuleSource {
  scope: "global" | "subscription"
  label: string
  order: number
  rules: string
}

export interface PromptChannelPreview {
  sources: PromptRuleSource[]
  effective_rules: string
  system_prompt: string
  user_prompt: string
}

export interface SubscriptionPromptPreview {
  subscription_id: string
  profile: {
    role: ResolvedPromptModule
    risk: ResolvedPromptModule
    sources: ResolvedPromptSource[]
  }
  modules: PromptPreviewModule[]
  execution: PromptChannelPreview
  reply: PromptChannelPreview
}

export interface PromptPreviewDraft {
  subscription_id?: string
  prompt_profile: PromptProfile
  global_execution_rules: string
  global_reply_rules: string
  subscription_prompt_profile?: PromptProfile
  subscription_execution_rules?: string
  subscription_reply_rules?: string
}

export type PromptProfilePatch = Omit<Partial<PromptProfile>, "role" | "risk"> & {
  role?: PromptRole | ""
  risk?: PromptRisk | ""
}

export interface ResolvedPromptModule {
  id: string
  label: string
  source: "builtin" | "global" | "subscription" | "effective"
  instructions: string
}

export interface ResolvedPromptSource {
  scope: "global" | "subscription" | "effective"
  label: string
  content: string
}

export interface PromptPreviewModule {
  id: string
  title: string
  content: string
  editable: boolean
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
      qc.invalidateQueries({ queryKey: ["prompt-preview"] })
      qc.invalidateQueries({ queryKey: ["subscription-prompt-preview"] })
    },
  })
}

export function usePromptPreview(draft: PromptPreviewDraft | undefined) {
  return useQuery({
    queryKey: queryKeys.promptPreview(draft),
    queryFn: () => api.post<SubscriptionPromptPreview>("/api/prompt-preview", draft),
    enabled: Boolean(draft),
    placeholderData: (previous) => previous,
  })
}

export function useSubscriptionPromptPreview(id: string | undefined) {
  return useQuery({
    queryKey: queryKeys.subscriptionPromptPreview(id ?? ""),
    queryFn: () => api.get<SubscriptionPromptPreview>(`/api/subscriptions/${id}/prompt-preview`),
    enabled: Boolean(id),
  })
}

export function useSubscriptions() {
  return useQuery({
    queryKey: queryKeys.subscriptions,
    queryFn: () => api.get<Subscription[]>("/api/subscriptions"),
  })
}

export function useSubscription(id: string | undefined) {
  return useQuery({
    queryKey: queryKeys.subscription(id ?? ""),
    queryFn: () =>
      api.get<Subscription>(
        `/api/subscriptions/${encodeURIComponent(id!)}`,
      ),
    enabled: !!id,
  })
}

export function useSubscriptionMessages(id: string | undefined) {
  const cleanupVersion = useQuery({
    queryKey: queryKeys.subscriptionCleanupVersion(id ?? ""),
    queryFn: () => 0,
    initialData: 0,
    enabled: false,
  })
  const messages = useQuery({
    queryKey: queryKeys.subscriptionMessages(id ?? ""),
    queryFn: () =>
      api.get<SubscriptionMessages>(
        `/api/subscriptions/${encodeURIComponent(id!)}/messages?limit=80`,
      ),
    enabled: !!id,
  })
  return { ...messages, cleanupVersion: cleanupVersion.data }
}

export function isCleanupJobActive(job: CleanupJob) {
  return job.status === "queued" || job.status === "running"
}

function recordCleanupJob(qc: QueryClient, job: CleanupJob) {
  const key = queryKeys.subscriptionCleanupJob(job.subscription_id, job.id)
  const previous = qc.getQueryData<CleanupJob>(key)
  qc.setQueryData(key, job)
  if (isCleanupJobActive(job) || (previous && !isCleanupJobActive(previous))) return

  // reset 而非仅 invalidate：服务重启或回读失败时也不能继续展示已删正文。
  void qc.resetQueries({
    predicate: ({ queryKey: [scope, id] }) =>
      (scope === "subscriptions" && id === job.subscription_id) ||
      scope === "inbox" || scope === "inbox-blocked" ||
      scope === "sessions" || scope === "session-shortcuts" || scope === "execution-sessions" || scope === "missions" ||
      (typeof scope === "string" && (scope === "usage" || scope.startsWith("usage-"))),
  })
  qc.setQueryData<number>(queryKeys.subscriptionCleanupVersion(job.subscription_id), (version = 0) => version + 1)
  void qc.invalidateQueries({ queryKey: queryKeys.subscriptions, exact: true })
}

export function useSubscriptionCleanupPreview(subscriptionId: string, enabled: boolean) {
  const qc = useQueryClient()
  return useQuery({
    queryKey: queryKeys.subscriptionCleanupPreview(subscriptionId),
    queryFn: async () => {
      const preview = await api.get<SubscriptionCleanupPreview>(
        `/api/subscriptions/${encodeURIComponent(subscriptionId)}/cleanup`,
      )
      if (preview.latest_job) recordCleanupJob(qc, preview.latest_job)
      return preview
    },
    enabled,
    staleTime: 0,
    retry: false,
    networkMode: "always",
    refetchOnWindowFocus: false,
  })
}

export function useSubscriptionCleanupJob(subscriptionId: string, job: CleanupJob | undefined) {
  const qc = useQueryClient()
  return useQuery({
    queryKey: queryKeys.subscriptionCleanupJob(subscriptionId, job?.id ?? ""),
    queryFn: async () => {
      const result = await api.get<CleanupJob>(
        `/api/subscriptions/${encodeURIComponent(subscriptionId)}/cleanup/${encodeURIComponent(job!.id)}`,
      )
      recordCleanupJob(qc, result)
      return result
    },
    initialData: job,
    enabled: !!job && isCleanupJobActive(job),
    retry: false,
    networkMode: "always",
    refetchOnWindowFocus: false,
    refetchIntervalInBackground: true,
    refetchInterval: (query) => !query.state.data || isCleanupJobActive(query.state.data) ? 2_000 : false,
  })
}

export function useStartSubscriptionCleanup(subscriptionId: string) {
  const qc = useQueryClient()
  const requestKey = queryKeys.subscriptionCleanupRequest(subscriptionId)
  type PendingRequest = { input: SubscriptionCleanupInput; previousJobId?: string }
  const request = useQuery<PendingRequest | null>({
    queryKey: requestKey,
    queryFn: () => null,
    initialData: null,
    enabled: false,
    gcTime: Infinity,
  })
  const mutation = useMutation({
    mutationFn: (input: SubscriptionCleanupInput) => {
      // 不确定的提交保留完整请求快照和前一任务 ID，恢复时区分旧结果与本次任务。
      if (qc.getQueryData<PendingRequest | null>(requestKey)?.input.request_id !== input.request_id) {
        qc.setQueryData<PendingRequest>(requestKey, {
          input,
          previousJobId: qc.getQueryData<SubscriptionCleanupPreview>(queryKeys.subscriptionCleanupPreview(subscriptionId))?.latest_job?.id,
        })
      }
      return api.post<CleanupJob>(
        `/api/subscriptions/${encodeURIComponent(subscriptionId)}/cleanup`, input,
      )
    },
    // 不允许默认 mutation 重试或离线排队在用户不知情时再次 POST。
    retry: false,
    networkMode: "always",
    onSuccess: (job) => {
      recordCleanupJob(qc, job)
      qc.setQueryData(queryKeys.subscriptionCleanupRequest(subscriptionId), null)
      qc.setQueryData<SubscriptionCleanupPreview>(queryKeys.subscriptionCleanupPreview(subscriptionId),
        (preview) => preview ? { ...preview, latest_job: job } : preview)
    },
    onError: (error) => {
      if (error instanceof ApiError && error.details?.code === "cleanup_preview_expired") {
        qc.setQueryData(requestKey, null)
        void qc.invalidateQueries({ queryKey: queryKeys.subscriptionCleanupPreview(subscriptionId), exact: true })
      }
    },
  })
  return {
    ...mutation,
    request: request.data?.input,
    previousJobId: request.data?.previousJobId,
    clearRequest: () => qc.setQueryData(requestKey, null),
  }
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
    `/api/subscriptions/${encodeURIComponent(id)}/messages?limit=80&before=${encodeURIComponent(before)}`,
  )
}

export function useInbox(opts?: { includeSystem?: boolean }) {
  const includeSystem = !!opts?.includeSystem
  return useQuery({
    queryKey: includeSystem ? [...queryKeys.inbox, "include-system"] : queryKeys.inbox,
    queryFn: () =>
      api.get<InboxItem[]>(
        includeSystem ? "/api/inbox?include_system=1" : "/api/inbox",
      ),
    refetchInterval: 15_000,
  })
}

// Subscription-scoped inbox query for views that only render one subscription
// (timeline, inspector). The key stays under the ["inbox"] prefix, so the
// existing global inv.inbox() prefix invalidation still refreshes it, while the
// request and payload are limited to this subscription's items.
export function useSubscriptionInbox(subscriptionId: string | undefined) {
  return useQuery({
    queryKey: [...queryKeys.inbox, subscriptionId ?? ""],
    queryFn: () =>
      api.get<InboxItem[]>(
        `/api/inbox?subscription_id=${encodeURIComponent(subscriptionId!)}`,
      ),
    enabled: !!subscriptionId,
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



export function useSessions() {
  return useQuery({
    queryKey: queryKeys.sessions,
    queryFn: () => api.get<SessionsMap>("/api/sessions"),
  })
}

export function useExecutionSessions() {
  return useQuery({
    queryKey: queryKeys.executionSessions,
    queryFn: () => api.get<ExecutionSessionInfo[]>("/api/execution-sessions"),
    refetchInterval: 15_000,
  })
}

export function useResetExecutionSession() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (key: string) =>
      api.post<{ status: string }>(
        `/api/execution-sessions/${encodeURIComponent(key)}/new-session`,
      ),
    onSuccess: () =>
      qc.invalidateQueries({ queryKey: queryKeys.executionSessions }),
  })
}

export function useExecutionCommand(execKey: string) {
  const inv = useInvalidate()
  return useMutation({
    mutationFn: (body: { content: string; subscription_id: string; mode?: "continue" | "fork"; name?: string }) =>
      api.post<{ status: string; item_id: string }>(
        `/api/execution-sessions/${encodeURIComponent(execKey)}/command`,
        body,
      ),
    onSuccess: () => inv.inbox(),
  })
}

export function useNewExecutionCommand() {
  const inv = useInvalidate()
  return useMutation({
    mutationFn: (body: { content: string; subscription_id: string; agent: string; name: string }) =>
      api.post<{ status: string; item_id: string }>("/api/execution-sessions", body),
    onSuccess: () => inv.inbox(),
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

export function fetchSubscriptionCategories(refresh = false) {
  return api.get<SubscriptionCategoriesResponse>(
    `/api/dws/subscription-categories${refresh ? "?refresh=1" : ""}`,
  )
}

export function useSubscriptionCategories(enabled = true) {
  return useQuery({
    queryKey: queryKeys.subscriptionCategories,
    queryFn: () => fetchSubscriptionCategories(),
    enabled,
    retry: false,
    staleTime: 30_000,
  })
}

export function useRefreshSubscriptionCategories() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: () => fetchSubscriptionCategories(true),
    onSuccess: (data) => {
      qc.setQueryData(queryKeys.subscriptionCategories, data)
    },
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

export function useForkSubscription(sourceId: string | undefined) {
  const inv = useInvalidate()
  return useMutation({
    mutationFn: (target: SubscriptionForkTarget) =>
      api.post<Subscription>(
        `/api/subscriptions/${encodeURIComponent(sourceId!)}/fork`,
        target,
      ),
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
      qc.invalidateQueries({ queryKey: queryKeys.subscriptionPromptPreview(subscription.id) })
      inv.subscriptions()
    },
  })
}

/** Narrow Prompt update shared with the CLI editor. It only mutates the
 * subscription Prompt profile, so a long-running Markdown edit cannot
 * overwrite unrelated subscription settings saved in the meantime. */
export function useUpdateSubscriptionPromptProfile() {
  const qc = useQueryClient()
  const inv = useInvalidate()
  return useMutation({
    mutationFn: ({ id, patch }: { id: string; patch: PromptProfilePatch }) =>
      api.patch<PromptProfile>(
        `/api/subscriptions/${encodeURIComponent(id)}/prompt-profile`,
        patch,
      ),
    onSuccess: (profile, variables) => {
      qc.setQueryData<Subscription>(
        queryKeys.subscription(variables.id),
        (current) => current ? { ...current, prompt_profile: profile } : current,
      )
      qc.invalidateQueries({ queryKey: queryKeys.subscriptionPromptPreview(variables.id) })
      qc.invalidateQueries({ queryKey: ["prompt-preview"] })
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

export function useNewSession(subscriptionId: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: () =>
      api.post<{ status: string; session_id: string; work_dir: string; agent_type?: string }>(
        `/api/subscriptions/${encodeURIComponent(subscriptionId)}/new-session`,
      ),
    onSuccess: () =>
      qc.invalidateQueries({
        queryKey: queryKeys.subscription(subscriptionId),
      }),
  })
}

export function useOpenCodexProject() {
  return useMutation({
    mutationFn: (path: string) =>
      api.post<{ status: string; path: string }>("/api/codex/projects/open", { path }),
  })
}

/** 直发：绕过 proxy 走 DWS 发送层（⌘+Enter） */
export interface ConsoleMessageInput {
  content: string
  images?: File[]
}

function consoleMessageBody(input: string | ConsoleMessageInput) {
  const message = typeof input === "string" ? { content: input } : input
  if (!message.images?.length) return { content: message.content }
  const form = new FormData()
  form.append("content", message.content)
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
      existingIds: (qc.getQueryData<InboxItem[]>([...queryKeys.inbox, subscriptionId]) ?? []).map((item) => item.id),
    }),
    mutationFn: (input: string | ConsoleMessageInput) =>
      api.post<InboxItem>(
        `/api/subscriptions/${encodeURIComponent(subscriptionId)}/agent`,
        consoleMessageBody(input),
      ),
    onSuccess: (item) => {
      const queryKey = [...queryKeys.inbox, subscriptionId]
      // 直接呈现受理结果，避免等下一次快照；旧的在途读取不能覆盖它。
      void qc.cancelQueries({ queryKey, exact: true })
      qc.setQueryData<InboxItem[]>(queryKey, (items = []) => {
        const existing = items.find((current) => current.id === item.id)
        if (!existing) return [...items, item]
        // SSE 触发的读取可能先于 POST 返回，保留已经看到的更新快照。
        if (existing.revision > item.revision || Date.parse(existing.updated_at) >= Date.parse(item.updated_at)) return items
        return items.map((current) => current.id === item.id ? item : current)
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
  return useMutation({
    mutationFn: ({
      id,
      body,
    }: {
      id: string
      subscriptionId?: string
      body?: TBody
    }) => api.post<{ status: string }>(path(id), body),
    onSuccess: (_data, vars) => {
      inv.inbox()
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

/** 批量重试确定失败的 Action Plan；unknown/sending 会被逐条拒绝。 */
export function useBatchRetryActionPlans() {
  const inv = useInvalidate()
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (ids: string[]) =>
      api.post<BatchRetryResponse>("/api/inbox/batch-retry", { ids }),
    onSuccess: () => {
      inv.inbox()
      qc.invalidateQueries({ queryKey: queryKeys.blockedInbox })
    },
  })
}

/** 批量忽略 draft/failed 条目；其余状态会被逐条拒绝。 */
export function useBatchDismissItems() {
  const inv = useInvalidate()
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (ids: string[]) =>
      api.post<BatchDismissResponse>("/api/inbox/batch-dismiss", { ids }),
    onSuccess: () => {
      inv.inbox()
      qc.invalidateQueries({ queryKey: queryKeys.blockedInbox })
    },
  })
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

export interface MemoryFileInfo {
  name: string
  size: number
  modified: string
}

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

export interface DreamResult {
  subscription_id: string
  date: string
  dates?: string[]
  status: "committed" | "no_op" | "dry_run" | "rejected" | "blocked_capability" | "failed"
  dry_run: boolean
  after_message_seq: number
  through_message_seq: number
  message_count: number
  files: string[]
  diff: string
  report: string
  error_summary?: string
}

export interface DreamSummary {
  date: string
  report?: string
  diff?: string
  modified?: string
}

export function useAgentsMd(subscriptionId: string | undefined) {
  return useQuery({
    queryKey: queryKeys.agentsMd(subscriptionId ?? ""),
    queryFn: () =>
      api.get<{ content: string }>(
        `/api/subscriptions/${encodeURIComponent(subscriptionId!)}/agents-md`,
      ),
    enabled: !!subscriptionId,
  })
}

export function useSaveAgentsMd(subscriptionId: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (content: string) =>
      api.put<{ status: string }>(
        `/api/subscriptions/${encodeURIComponent(subscriptionId)}/agents-md`,
        { content },
      ),
    onSuccess: () =>
      qc.invalidateQueries({
        queryKey: queryKeys.agentsMd(subscriptionId),
      }),
  })
}

export function useMemoryFiles(subscriptionId: string | undefined) {
  return useQuery({
    queryKey: queryKeys.memoryFiles(subscriptionId ?? ""),
    queryFn: () =>
      api.get<MemoryFileInfo[]>(
        `/api/subscriptions/${encodeURIComponent(subscriptionId!)}/memory`,
      ),
    enabled: !!subscriptionId,
  })
}

export function useMemoryFile(
  subscriptionId: string | undefined,
  name: string | undefined,
) {
  return useQuery({
    queryKey: queryKeys.memoryFile(subscriptionId ?? "", name ?? ""),
    queryFn: () =>
      api.get<{ name: string; content: string }>(
        `/api/subscriptions/${encodeURIComponent(subscriptionId!)}/memory/${encodeURIComponent(name!)}`,
      ),
    enabled: !!subscriptionId && !!name,
  })
}

export function useSaveMemoryFile(subscriptionId: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: ({ name, content }: { name: string; content: string }) =>
      api.put<{ status: string }>(
        `/api/subscriptions/${encodeURIComponent(subscriptionId)}/memory/${encodeURIComponent(name)}`,
        { content },
      ),
    onSuccess: () =>
      qc.invalidateQueries({
        queryKey: queryKeys.memoryFiles(subscriptionId),
      }),
  })
}

export function useDeleteMemoryFile(subscriptionId: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (name: string) =>
      api.delete<{ status: string }>(
        `/api/subscriptions/${encodeURIComponent(subscriptionId)}/memory/${encodeURIComponent(name)}`,
      ),
    onSuccess: () =>
      qc.invalidateQueries({
        queryKey: queryKeys.memoryFiles(subscriptionId),
      }),
  })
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
    mutationFn: (body: { since?: string; enable_dream?: boolean }) =>
      initSubscriptionMemory(subscriptionId, body),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: queryKeys.agentsMd(subscriptionId) })
      qc.invalidateQueries({ queryKey: queryKeys.memoryFiles(subscriptionId) })
      qc.invalidateQueries({ queryKey: queryKeys.dreams(subscriptionId) })
      qc.invalidateQueries({ queryKey: queryKeys.config })
    },
  })
}

export function useRunDream(subscriptionId: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (body: { date?: string; dry_run?: boolean }) =>
      api.post<DreamResult>(
        `/api/subscriptions/${encodeURIComponent(subscriptionId)}/dream`,
        body,
      ),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: queryKeys.memoryFiles(subscriptionId) })
      qc.invalidateQueries({ queryKey: queryKeys.dreams(subscriptionId) })
    },
  })
}

export function useDreams(subscriptionId: string | undefined) {
  return useQuery({
    queryKey: queryKeys.dreams(subscriptionId ?? ""),
    queryFn: () =>
      api.get<DreamSummary[]>(
        `/api/subscriptions/${encodeURIComponent(subscriptionId!)}/dreams`,
      ),
    enabled: !!subscriptionId,
  })
}

export function useDream(subscriptionId: string | undefined, date: string | undefined) {
  return useQuery({
    queryKey: queryKeys.dream(subscriptionId ?? "", date ?? ""),
    queryFn: () =>
      api.get<{ date: string; report: string; diff: string }>(
        `/api/subscriptions/${encodeURIComponent(subscriptionId!)}/dreams/${encodeURIComponent(date!)}`,
      ),
    enabled: !!subscriptionId && !!date,
  })
}

export interface SessionShortcut {
  key: string
  name: string
  role: string
  source: string
  agent_type: string
  session_id: string
  work_dir: string
  state_dir: string
  status: string
  blocked_reason: string
  resume_command?: string
}
export function useSessionShortcuts() {
  return useQuery({ queryKey: queryKeys.sessionShortcuts, queryFn: () => api.get<SessionShortcut[]>("/api/session-shortcuts"), refetchInterval: 15_000 })
}
export function useOpenSessionTerminal() {
  return useMutation({ mutationFn: (row: Pick<SessionShortcut, "key" | "session_id">) => api.post("/api/session-shortcuts/open", row) })
}
