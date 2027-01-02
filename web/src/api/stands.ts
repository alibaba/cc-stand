import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { api } from "@/api/client"
import type { SendPolicy } from "@/types/api"

// Stand、知识库（workspace 树）、CC、动态的接口。字段与后端一致（snake_case），
// 模型说明见仓库 docs/workspace-tree-design.md。

export type TreeEntryKind = "stand" | "folder" | "file"

export interface TreeEntry {
  kind: TreeEntryKind
  name: string
  /** 相对 workspace 根目录，根为 "" */
  path: string
  /** 只有 Stand 有 */
  id?: string
  /** 只有文件有 */
  modified_at?: string
}

export interface TreeFile {
  path: string
  content: string
  etag: string
  /** 按规则不记版本的文件（工作指南、记忆等）才有 */
  unversioned?: boolean
}

/** 改动文档后有没有记下版本；不归版本管的文件（工作指南、记忆等）没有这些字段 */
export interface VersionReceipt {
  version_recorded?: boolean
  commit_sha?: string
  commit_error?: string
}

export interface KnowledgeVersion {
  commit_sha: string
  committed_at: string
  /** cc-stand 表示改动前补记的内容，不知道是谁改的 */
  author: "owner" | "stand" | "cc-stand"
  summary: string
  /** 这一版采纳的修改建议：哪个 Stand、在哪个对话里、为什么改 */
  proposal?: KnowledgeProposal
}

export interface StandInfo {
  id: string
  /** 目录名；根为 "root" */
  name: string
  /** 相对 workspace 根目录，根为 "" */
  path: string
  /** 最近的祖先 Stand；根为 "" */
  parent_id: string
  proxy_agent?: string
  execution_agent?: string
  /** 头像形象 */
  character?: string
  /** AGENTS.md 的第一行正文 */
  description?: string
  /** 为哪个对话建的：本对话的 Stand，起名后仍保留 */
  conversation_id?: string
  /** 本对话的 Stand 还没起名 */
  placeholder?: boolean
  cc_count: number
}

export interface RecentFile {
  path: string
  name: string
  modified_at: string
}

export const ROOT_STAND_ID = "root"

export type CCState = "active" | "paused"

/** 允许的对外动作；与后端 ccActionTypes 一致 */
export const CC_ACTION_TYPES = [
  "reply",
  "react",
  "react_text",
  "unreact",
  "todo_create",
  "todo_update",
  "todo_done",
  "recall",
  "attachment",
] as const
export type CCActionType = (typeof CC_ACTION_TYPES)[number] | `plugin:${string}:${string}`

export interface CCSchedule {
  interval_seconds?: number
  once_at?: string
  cron_expr?: string
}

export interface CCWhen {
  /** 源码只随本人打开的脚本详情返回 */
  script?: { language: "sh" | "bash" | "python3"; code?: string }
  schedule?: CCSchedule
  semantic_trigger?: { description: string }
  trigger_scope?: "all" | "others" | "me" | "none"
  trigger_keywords?: string[]
  trigger_match?: unknown
  reaction_emoji?: string
  plugin_params?: Record<string, unknown>
}

export interface CCBoundary {
  /** 不写：全部允许；空列表：只整理信息，不对外动作 */
  allowed_actions?: CCActionType[] | null
  /** 不写：请求批准 */
  send_policy?: SendPolicy | ""
}

export interface RouteDecision {
  id: string
  message_id: string
  at: number
  message_at: number
  elapsed_ms: number
  retryable?: boolean
  retry_count?: number
  retry_after_ms?: number
  error_kind?: string
  round_id?: string
  stage?: "evaluating" | "retry_wait" | "ready" | "aggregating" | "opened" | "resumed" | "closed" | "failed"
  status: "routing" | "matched" | "unmatched" | "timeout" | "error" | "unavailable"
}

export interface CCRule {
  active_task?: { id: string; summary: string }
  binding_version?: string
  unavailable?: boolean
  next_at?: string
  disabled_reason?: string
  script_status?: "pending" | "watching" | "paused" | "succeeded" | "failed" | "auth_required" | "blocked"
  script_detail?: string
  script_diagnostic?: string
  script_failures?: number
  id: string
  stand_id: string
  /** Stand 底下的工作子目录 */
  folder: string
  takeover?: boolean
  state: CCState
  source: { kind: "conversation" | "timer" | "script" | "plugin" | "document"; ref: string }
  when?: CCWhen
  prompt?: string
  boundary?: CCBoundary | null
  created_by?: string
  created_at?: number
  updated_at?: number
}

/** 新对话的默认规则：新私聊、新群聊各一份，形状和 CC 一样 */
export type CCDefaultKind = "direct" | "group_mentions"

export interface CCDefault {
  /** 是否自动建立这类对话 */
  enabled: boolean
  /** 交给谁；空为新对话自己的 Stand */
  stand_id: string
  when?: CCWhen
  prompt?: string
  boundary?: CCBoundary | null
}

export interface CCFilter {
  source_kind?: CCRule["source"]["kind"]
  source_ref?: string
  stand_id?: string
  takeover?: boolean
}

export interface ActivityEntry {
  id: string
  item_id: string
  subscription_id: string
  stand_id?: string
  cc_id?: string
  status: string
  title: string
  at: string
}

export interface ActivityFilter {
  subscription_id?: string
  stand_id?: string
  limit?: number
}

export const standKeys = {
  all: ["stand-workspace"] as const,
  stands: ["stand-workspace", "stands"] as const,
  tree: ["stand-workspace", "tree"] as const,
  treeDir: (path: string) => ["stand-workspace", "tree", "dir", path] as const,
  treeFile: (path: string) => ["stand-workspace", "tree", "file", path] as const,
  treeHistory: (path: string) => ["stand-workspace", "tree", "history", path] as const,
  treeSnapshot: (path: string, commit: string) => ["stand-workspace", "tree", "snapshot", path, commit] as const,
  standKnowledge: (standId: string) => ["stand-workspace", "tree", "stand-knowledge", standId] as const,
  sharedKnowledge: ["stand-workspace", "tree", "shared"] as const,
  origin: (path: string) => ["stand-workspace", "tree", "origin", path] as const,
  recentChanges: ["stand-workspace", "tree", "recent-changes"] as const,
  proposals: ["stand-workspace", "knowledge-proposals"] as const,
  docCC: (filter: { path?: string; stand_id?: string }) => ["stand-workspace", "doc-cc", filter] as const,
  treeRecent: (limit: number) => ["stand-workspace", "tree", "recent", limit] as const,
  cc: ["stand-workspace", "cc"] as const,
  ccList: (filter: CCFilter) => ["stand-workspace", "cc", "list", filter] as const,
  ccDefaults: ["stand-workspace", "cc", "defaults"] as const,
  activity: ["stand-workspace", "activity"] as const,
  activityList: (filter: ActivityFilter) => ["stand-workspace", "activity", filter] as const,
  plugins: ["stand-workspace", "plugins"] as const,
}

const enc = encodeURIComponent

function query(params: Record<string, string | number | boolean | undefined>): string {
  const search = new URLSearchParams()
  for (const [key, value] of Object.entries(params)) {
    if (value === undefined || value === "") continue
    search.set(key, String(value))
  }
  const text = search.toString()
  return text ? `?${text}` : ""
}

const noStands: StandInfo[] = []
const noEntries: TreeEntry[] = []
const noRules: CCRule[] = []
const noActivity: ActivityEntry[] = []

export function useStands() {
  const result = useQuery({
    queryKey: standKeys.stands,
    queryFn: () => api.get<{ stands: StandInfo[] }>("/api/stands"),
  })
  return { ...result, stands: result.data?.stands ?? noStands }
}

export function useStandById(standId: string | undefined) {
  const { stands, ...rest } = useStands()
  return { ...rest, stand: stands.find((s) => s.id === standId) }
}

/** Stand 的显示名：根 Stand 显示为「全局 Stand」 */
export function standLabel(stand: Pick<StandInfo, "id" | "name"> | undefined): string {
  if (!stand) return "未知 Stand"
  return stand.id === ROOT_STAND_ID ? "全局 Stand" : stand.name
}

/** 改 Stand 的名字、用的 Agent 和形象；字段不传表示不改，Agent 和形象传空串表示用默认。给本对话的 Stand 起名即转为正式 Stand */
export function usePatchStand() {
  const client = useQueryClient()
  return useMutation({
    mutationFn: ({ id, ...patch }: { id: string; name?: string; proxy_agent?: string; execution_agent?: string; character?: string }) =>
      api.patch<Omit<StandInfo, "cc_count">>(`/api/stands/${enc(id)}`, patch),
    onSuccess: () => client.invalidateQueries({ queryKey: standKeys.all }),
  })
}

export function useTreeDir(path: string, enabled = true) {
  const result = useQuery({
    queryKey: standKeys.treeDir(path),
    queryFn: () => api.get<{ entries: TreeEntry[] }>(`/api/tree${query({ path })}`),
    enabled,
    retry: false,
  })
  return { ...result, entries: result.data?.entries ?? noEntries }
}

export function useTreeFile(path: string | undefined) {
  return useQuery({
    queryKey: standKeys.treeFile(path ?? ""),
    queryFn: () => api.get<TreeFile>(`/api/tree/file${query({ path })}`),
    enabled: !!path,
    retry: false,
  })
}

const noRecent: RecentFile[] = []

/** 最近改过的文档，新的在前 */
export function useTreeRecent(limit = 20) {
  const result = useQuery({
    queryKey: standKeys.treeRecent(limit),
    queryFn: () => api.get<{ files: RecentFile[] }>(`/api/tree/recent${query({ limit })}`),
  })
  return { ...result, files: result.data?.files ?? noRecent }
}

function useInvalidateAll() {
  const client = useQueryClient()
  return () => client.invalidateQueries({ queryKey: standKeys.all })
}

/** 写文件；ifMatch 为读到的 ETag，不符时后端返回 409 */
export function useSaveTreeFile() {
  const client = useQueryClient()
  const invalidate = useInvalidateAll()
  return useMutation({
    mutationFn: ({ path, content, ifMatch }: { path: string; content: string; ifMatch?: string }) =>
      api
        .putWithMeta<{ path: string; etag: string } & VersionReceipt>(
          `/api/tree/file${query({ path })}`,
          { content },
          ifMatch ? { "If-Match": ifMatch } : undefined,
        )
        .then((res) => res.body),
    onSuccess: (res, { path, content }) => {
      client.setQueryData<TreeFile>(standKeys.treeFile(path), (old) => ({ ...old, path, content, etag: res.etag }))
      void invalidate()
    },
  })
}

/** 一份文档以前的版本，新的在前 */
export function useKnowledgeHistory(path: string) {
  return useQuery({
    queryKey: standKeys.treeHistory(path),
    queryFn: () => api.get<{ versioned: boolean; versions: KnowledgeVersion[] }>(`/api/knowledge/history${query({ path })}`),
    retry: false,
  })
}

/** 某个版本的正文和它相对上一版的改动 */
export function useKnowledgeVersion(path: string, commit: string | undefined) {
  return useQuery({
    queryKey: [...standKeys.treeHistory(path), commit],
    queryFn: () => api.get<KnowledgeVersion & { content: string; diff: string }>(`/api/knowledge/history${query({ path, commit_sha: commit })}`),
    enabled: !!commit,
    retry: false,
  })
}

/** 恢复到某个版本，恢复本身也记成新的一版；ifMatch 不符时后端返回 409 */
export function useRevertKnowledge() {
  const invalidate = useInvalidateAll()
  return useMutation({
    mutationFn: ({ path, commit, ifMatch }: { path: string; commit: string; ifMatch: string }) =>
      api.post<{ path: string; etag: string } & VersionReceipt>("/api/knowledge/revert", { path, commit_sha: commit }, { "If-Match": ifMatch }),
    onSettled: invalidate,
  })
}

function purgeTreeFileCache(client: ReturnType<typeof useQueryClient>, prefix: string, inactiveOnly = false) {
  client.removeQueries({
    queryKey: [...standKeys.tree, "file"],
    ...(inactiveOnly ? { type: "inactive" as const } : {}),
    predicate: ({ queryKey }) => {
      const p = String(queryKey[3] ?? "")
      return !prefix || p === prefix || p.startsWith(`${prefix}/`)
    },
  })
}

/** 删除文档或文件夹：移到回收目录，用返回的 trash_id 撤销 */
export function useRemoveKnowledge() {
  const client = useQueryClient()
  const invalidate = useInvalidateAll()
  return useMutation({
    mutationFn: (path: string) => api.post<{ trash_id: string } & VersionReceipt>("/api/knowledge/remove", { path }),
    onSuccess: (_res, path) => {
      purgeTreeFileCache(client, path, true)
      invalidate()
    },
  })
}

export function useUnremoveKnowledge() {
  const client = useQueryClient()
  const invalidate = useInvalidateAll()
  return useMutation({
    mutationFn: (trashId: string) => api.post<TreeEntry & VersionReceipt>("/api/knowledge/unremove", { trash_id: trashId }),
    onSuccess: (res) => {
      purgeTreeFileCache(client, res.path)
      invalidate()
    },
  })
}

/** 导入一批 Markdown 文档到 target 目录下；已经有的不覆盖 */
export function useImportKnowledge() {
  const client = useQueryClient()
  const invalidate = useInvalidateAll()
  return useMutation({
    mutationFn: (input: { target: string; files: { path: string; content: string }[] }) =>
      api.post<{ imported: string[]; skipped: { path: string; reason: "exists" | "runtime" | "invalid" }[] } & VersionReceipt>("/api/knowledge/import", input),
    onSettled: (_res, _err, input) => {
      purgeTreeFileCache(client, input.target)
      invalidate()
    },
  })
}

/** Stand 查阅时看到的内容；current 表示现在还是这样 */
export function useKnowledgeSnapshot(path: string, commit: string) {
  return useQuery({
    queryKey: standKeys.treeSnapshot(path, commit),
    queryFn: () => api.get<{ content: string; current: boolean; exists: boolean }>(`/api/knowledge/snapshot${query({ path, commit_sha: commit })}`),
    retry: false,
  })
}

/** Stand 提的一条资料修改建议 */
export interface KnowledgeProposal {
  id: string
  path: string
  create?: boolean
  reason: string
  stand_id: string
  item_id?: string
  /** 提建议时 Stand 的名字；全局 Stand 没有 */
  stand_name?: string
  /** 在哪个对话里提的；和 Stand 直接说话时没有 */
  conversation?: string
  subscription_id?: string
  created_at: string
  status: "pending" | "applied" | "rejected"
}

/** 待批准的修改建议，新的在前 */
export function usePendingProposals() {
  const result = useQuery({
    queryKey: standKeys.proposals,
    queryFn: () => api.get<{ proposals: KnowledgeProposal[] }>("/api/knowledge/proposals"),
    retry: false,
  })
  return result.data?.proposals ?? noProposals
}
const noProposals: KnowledgeProposal[] = []

export function useKnowledgeProposal(id: string) {
  return useQuery({
    queryKey: [...standKeys.proposals, id],
    queryFn: () => api.get<KnowledgeProposal & { content: string; diff: string }>(`/api/knowledge/proposals/${enc(id)}`),
    retry: false,
  })
}

/** 批准或拒绝一条修改建议；和后来的修改合不上时后端返回 409，正文不变 */
export function useDecideProposal() {
  const invalidate = useInvalidateAll()
  return useMutation({
    mutationFn: ({ id, decision }: { id: string; decision: "approve" | "reject" }) =>
      api.post<KnowledgeProposal & VersionReceipt>(`/api/knowledge/proposals/${enc(id)}/decision`, { decision }),
    onSettled: invalidate,
  })
}

export interface StandKnowledgeInfo {
  /** 现在能查的全部文档，含它自己目录底下的 */
  docs: string[]
  /** 本人指定的文档和文件夹 */
  refs: KnowledgeRef[]
  /** 所有对话可用的 */
  shared: KnowledgeRef[]
  /** 有不经批准就发送的对话 */
  auto_send: boolean
}

export interface KnowledgeRef {
  path: string
  folder?: boolean
  missing?: boolean
}

/** 所有对话可用的资料；auto_send 表示有不经批准就发送的对话 */
export function useSharedKnowledge() {
  return useQuery({
    queryKey: standKeys.sharedKnowledge,
    queryFn: () => api.get<{ refs: KnowledgeRef[]; auto_send: boolean }>("/api/knowledge/shared"),
    retry: false,
  })
}

export function useSetSharedKnowledge() {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (paths: string[]) => api.put<{ refs: KnowledgeRef[]; auto_send: boolean }>("/api/knowledge/shared", { paths }),
    onSuccess: (info) => {
      client.setQueryData(standKeys.sharedKnowledge, info)
      void client.invalidateQueries({ queryKey: [...standKeys.tree, "stand-knowledge"] })
    },
  })
}

/** 一份文档的出处：第一版，和最近一次改内容的那一版；没记过版本时都没有 */
export function useKnowledgeOrigin(path: string, enabled = true) {
  return useQuery({
    queryKey: standKeys.origin(path),
    queryFn: () => api.get<{ created: KnowledgeVersion | null; updated: KnowledgeVersion | null }>(`/api/knowledge/origin${query({ path })}`),
    enabled,
    retry: false,
  })
}

/** 最近改动里，每份文档最后一次是谁改的 */
export function useRecentChanges() {
  const result = useQuery({
    queryKey: standKeys.recentChanges,
    queryFn: () => api.get<{ changes: Record<string, KnowledgeVersion> }>("/api/knowledge/recent-changes"),
    retry: false,
  })
  return result.data?.changes ?? noChanges
}
const noChanges: Record<string, KnowledgeVersion> = {}

export function useStandKnowledge(standId: string) {
  return useQuery({
    queryKey: standKeys.standKnowledge(standId),
    queryFn: () => api.get<StandKnowledgeInfo>(`/api/stands/${enc(standId)}/knowledge`),
    retry: false,
  })
}

export function useSetStandKnowledge(standId: string) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (paths: string[]) => api.put<StandKnowledgeInfo>(`/api/stands/${enc(standId)}/knowledge`, { paths }),
    onSuccess: (info) => client.setQueryData(standKeys.standKnowledge(standId), info),
  })
}

/** 在运行 cc-stand 的电脑上打开；reveal 时只在文件管理器里显示 */
export function useOpenKnowledge() {
  return useMutation({
    mutationFn: (input: { path: string; reveal: boolean }) => api.post<{ status: string }>("/api/knowledge/open", input),
  })
}

export interface DocCCTriggerStatus {
  cc_id: string
  checking_from?: string
  last_success?: string
  next_check?: string
  last_error?: string
  backing_off?: boolean
  pending_hits?: number
  failed_hits?: number
  last_hit_error?: string
}

/** 文档变化触发 CC 列表及检查状态 */
export function useKnowledgeDocCC(filter: { path?: string; stand_id?: string } = {}, enabled = true) {
  return useQuery({
    queryKey: standKeys.docCC(filter),
    queryFn: () =>
      api.get<{ cc: CCRule[]; statuses: DocCCTriggerStatus[] }>(`/api/knowledge/doc-cc${query(filter)}`),
    enabled,
    retry: false,
  })
}

export function useCreateKnowledgeDocCC() {
  const invalidate = useInvalidateAll()
  return useMutation({
    mutationFn: (input: { path: string; stand_id: string; prompt?: string; state?: CCState; boundary?: CCBoundary | null }) =>
      api.post<CCRule>("/api/knowledge/doc-cc", input),
    onSuccess: invalidate,
  })
}

export function useUpdateKnowledgeDocCC() {
  const invalidate = useInvalidateAll()
  return useMutation({
    mutationFn: ({ id, ...body }: { id: string; prompt?: string; state?: CCState; boundary?: CCBoundary | null }) =>
      api.put<CCRule>(`/api/knowledge/doc-cc/${enc(id)}`, body),
    onSuccess: invalidate,
  })
}

export function useDeleteKnowledgeDocCC() {
  const invalidate = useInvalidateAll()
  return useMutation({
    mutationFn: (id: string) => api.delete<{ status: string }>(`/api/knowledge/doc-cc/${enc(id)}`),
    onSuccess: invalidate,
  })
}

/** 手动触发：让原 Stand 基于改稿差异起草知识修改建议（不点击不调用模型） */
export function useDistillDraftToKnowledge() {
  const invalidate = useInvalidateAll()
  return useMutation({
    mutationFn: (input: { item_id: string; note?: string }) =>
      api.post<{ status: string; stand_id: string; item_id: string }>("/api/knowledge/distill-draft", input),
    onSuccess: invalidate,
  })
}

export function useCreateTreeNode() {
  const invalidate = useInvalidateAll()
  return useMutation({
    mutationFn: (input: { parent: string; name: string; kind: "folder" | "stand" | "file"; agents?: string }) =>
      api.post<TreeEntry & VersionReceipt & { parent_id?: string }>("/api/tree/nodes", input),
    onSuccess: invalidate,
  })
}

export function useMoveTreeNode() {
  const invalidate = useInvalidateAll()
  return useMutation({
    mutationFn: (input: { path: string; new_parent: string }) => api.post<TreeEntry & VersionReceipt>("/api/tree/move", input),
    onSuccess: invalidate,
  })
}

export function useRenameTreeNode() {
  const invalidate = useInvalidateAll()
  return useMutation({
    mutationFn: (input: { path: string; new_name: string }) => api.post<TreeEntry & VersionReceipt>("/api/tree/rename", input),
    onSuccess: invalidate,
  })
}

export function useCCList(filter: CCFilter, { enabled = true, watchProgress = false, watchTasks = false, watchScriptsIn = "" } = {}) {
  const result = useQuery({
    queryKey: standKeys.ccList(filter),
    queryFn: () =>
      api.get<{ cc: CCRule[]; semantic_trigger?: boolean; pending_trigger?: boolean; pending_cc_ids?: string[]; aggregate_until_ms?: Record<string, number>; routing?: Record<string, RouteDecision[]> }>(
        `/api/cc${query({
          source_kind: filter.source_kind ?? (filter.source_ref ? "conversation" : undefined),
          source_ref: filter.source_ref,
          stand_id: filter.stand_id,
          takeover: filter.takeover,
        })}`,
      ),
    enabled,
    // active_task 在 Proxy 取到轮次后才出现，可能晚于 inbox_updated。
    refetchInterval: ({ state: { data } }) => {
      if (watchTasks) return 2000
      // 临时故障不入箱，只有打开的对话面板需要刷新脚本进度。
      if (watchScriptsIn && data?.cc.some(r => r.source.ref === watchScriptsIn && r.script_status === "watching" && !r.unavailable)) return 10000
      if (!watchProgress) return false
      const busy = data?.pending_trigger || data?.pending_cc_ids?.length || Object.values(data?.routing ?? {})
        .some(routes => routes.some(r => r.status === "routing" || r.stage === "aggregating" || r.stage === "ready"))
      return busy ? 2000 : false
    },
  })
  return { ...result, rules: result.data?.cc ?? noRules }
}

/** 预览只由服务端计算，和保存时的时区、校验及调度规则一致。 */
export async function previewTimer(schedule: CCSchedule, ccID?: string): Promise<{ next_at: string }> {
  return api.post(`/api/cc/timer/preview${query({ cc_id: ccID })}`, schedule)
}

/** 脚本详情只在本人查看时请求，离开面板即释放源码。 */
export function useScriptCC(id: string) {
  return useQuery({
    queryKey: [...standKeys.cc, "script", id],
    queryFn: () => api.get<CCRule>(`/api/cc/${enc(id)}`),
    refetchInterval: ({ state: { data } }) => data?.script_status === "watching" && !data.unavailable ? (data.next_at ? 10000 : 1000) : false,
    gcTime: 0,
    retry: false,
  })
}

export function useScriptTrial(id: string) {
  return useMutation({
    mutationFn: (version: string) =>
      api.post<{ status: string; detail: string; diagnostic?: string; elapsed_ms: number }>(`/api/cc/${enc(id)}/script`, { action: "test", binding_version: version }),
    retry: false,
  })
}

export function useScriptAction(id: string) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (request: { action: "enable" | "pause" | "resume" | "check"; binding_version: string; boundary?: CCBoundary }) =>
      api.post<CCRule>(`/api/cc/${enc(id)}/script`, request),
    onSettled: () => client.invalidateQueries({ queryKey: standKeys.cc }),
  })
}

/** 本人可点名的消息 CC。定时和脚本 CC 即便绑定同一 Stand，也不参与点名。 */
export function useConversationCC(subscriptionId: string) {
  const { rules, ...rest } = useCCList({ source_ref: subscriptionId }, { enabled: !!subscriptionId, watchTasks: true })
  return {
    ...rest,
    takeover: rules.find((r) => r.takeover),
    stacked: rules.filter((r) => !r.takeover),
  }
}

async function putWithMatching<T extends { when?: CCWhen }>(path: string, rule: T) {
  const semantic = rule.when?.semantic_trigger
  if (semantic) {
    const support = await api.get<{ semantic_trigger?: boolean }>("/api/cc?source_kind=conversation")
    if (!support.semantic_trigger) throw new Error("当前服务不支持语义匹配，请先更新服务")
  }
  const stored = await api.put<T>(path, rule)
  if (stored.when?.semantic_trigger?.description !== semantic?.description) throw new Error("触发描述未正确保存，请重新检查")
  return stored
}

export function useRetryRoute() {
  const client = useQueryClient()
  return useMutation({
    mutationFn: ({ ccId, routeId }: { ccId: string; routeId: string }) =>
      api.post(`/api/cc/${enc(ccId)}/retry-route`, { route_id: routeId }),
    onSettled: () => client.invalidateQueries({ queryKey: standKeys.cc }),
  })
}

export function usePutCC() {
  const invalidate = useInvalidateAll()
  return useMutation({
    mutationFn: ({ active_task: _task, binding_version, unavailable: _unavailable, next_at: _next, disabled_reason: _reason, ...rule }: CCRule) =>
      putWithMatching<CCRule>(`/api/cc/${enc(rule.id)}`, rule.source.kind === "timer" && binding_version ? { ...rule, binding_version } : rule),
    onSuccess: invalidate,
  })
}

export function useDeleteCC() {
  const invalidate = useInvalidateAll()
  return useMutation({
    mutationFn: (id: string) => api.delete<{ status: string }>(`/api/cc/${enc(id)}`),
    onSuccess: invalidate,
  })
}

export function useCCDefaults() {
  return useQuery({
    queryKey: standKeys.ccDefaults,
    queryFn: () => api.get<Record<CCDefaultKind, CCDefault>>("/api/cc-defaults"),
  })
}

export function usePutCCDefault() {
  const invalidate = useInvalidateAll()
  return useMutation({
    mutationFn: ({ kind, rule }: { kind: CCDefaultKind; rule: CCDefault }) => putWithMatching<CCDefault>(`/api/cc-defaults/${kind}`, rule),
    onSuccess: invalidate,
  })
}

/** 新 CC 的 id：前端生成，后端按路径里的 id 存 */
export function newCCId(): string {
  const random =
    typeof crypto !== "undefined" && "randomUUID" in crypto
      ? crypto.randomUUID().replace(/-/g, "").slice(0, 12)
      : Math.random().toString(16).slice(2, 14)
  return `cc_${random}`
}

export function useActivity(filter: ActivityFilter = {}) {
  const result = useQuery({
    queryKey: standKeys.activityList(filter),
    queryFn: () =>
      api.get<{ entries: ActivityEntry[] }>(
        `/api/activity${query({ subscription_id: filter.subscription_id, stand_id: filter.stand_id, limit: filter.limit })}`,
      ),
  })
  return { ...result, entries: result.data?.entries ?? noActivity }
}

export function usePlugins() {
  const result = useQuery({
    queryKey: standKeys.plugins,
    queryFn: () => api.get<{ plugins: unknown[] }>("/api/plugins"),
  })
  return { ...result, plugins: result.data?.plugins ?? [] }
}
