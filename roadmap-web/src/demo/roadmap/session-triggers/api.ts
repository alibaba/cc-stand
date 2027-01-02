import { keepPreviousData, useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { api } from "@/api/client"
import type { Subscription } from "@/types/api"
import type { StandCharacter } from "@/components/stand-avatar"
import { isDemoMode } from "../../transport"
import type { ActivityEntry } from "./activity"
import { isRoadmapMode } from "../mode"
import { definedOnly, templateRuleDefaults, type ConversationTrigger, type DefaultDelegation, type Stand, type StandRound, type StandSettings, type TemplateKind, type TemplateRule } from "./stands"
import type { PluginEntry, PluginId, PluginState } from "./plugins"
import type { KnowledgeCc, KnowledgeDoc } from "./knowledge"
import type { ConversationRule } from "./conversation-rules"
import type { BatchOp, BatchPreview, BatchPreviewItem, BatchResult, RulePreview, StopResult } from "./conversation-rules-backend"
import type { SkippedConversation } from "./backend"

// 页面读写 Stand、CC、动态的唯一入口：/api/roadmap/*，演示模式下由 mock 后端（backend.ts）回答。

const roadmapKey = ["roadmap"] as const
/** 只有路线图模式才有这组接口；正式产品里共用的页面不发请求 */
export const roadmapApiEnabled = () => isDemoMode && isRoadmapMode()
const enc = encodeURIComponent
// 没数据时返回固定的空值，避免每次渲染都是新对象
const noStands: Stand[] = []
const noRecord = {}

export type ConversationStandInfo = { standId: string; config: DefaultDelegation; rules: ConversationTrigger[] }
export type ActivityPage = { entries: ActivityEntry[] }

export function useStands() {
  const query = useQuery({ queryKey: [...roadmapKey, "stands"], queryFn: () => api.get<Stand[]>("/api/roadmap/stands"), enabled: roadmapApiEnabled() })
  return query.data ?? noStands
}

export function useStand(standId: string | undefined) {
  return useStands().find(({ id }) => id === standId)
}

/** 某个对话的 Stand 信息：本对话的 Stand、它的配置、这个对话的 CC */
export function useConversationStand(subscriptionId: string) {
  return useQuery({
    queryKey: [...roadmapKey, "conversation", subscriptionId],
    queryFn: () => api.get<ConversationStandInfo>(`/api/roadmap/conversations/${enc(subscriptionId)}`),
    enabled: !!subscriptionId && roadmapApiEnabled(),
  }).data
}

/** 全部对话的 CC，按对话 id */
export function useAllCcRules() {
  return useQuery({ queryKey: [...roadmapKey, "cc"], queryFn: () => api.get<Record<string, ConversationTrigger[]>>("/api/roadmap/cc"), enabled: roadmapApiEnabled() }).data ?? noRecord as Record<string, ConversationTrigger[]>
}

/** 默认规则的触发器与允许的动作；没存过的按出厂值 */
export function useTemplateRules(): Record<TemplateKind, TemplateRule> {
  const saved = useQuery({ queryKey: [...roadmapKey, "template-rules"], queryFn: () => api.get<Partial<Record<TemplateKind, TemplateRule>>>("/api/roadmap/template-rules"), enabled: roadmapApiEnabled() }).data
  return {
    direct: { ...templateRuleDefaults.direct, ...definedOnly(saved?.direct ?? {}) },
    group_mentions: { ...templateRuleDefaults.group_mentions, ...definedOnly(saved?.group_mentions ?? {}) },
  }
}
export const useSaveTemplateRule = () => useRoadmapMutation(({ kind, rule }: { kind: TemplateKind; rule: TemplateRule }) =>
  api.put(`/api/roadmap/template-rules/${kind}`, rule))

export function useTemplateHandlers() {
  return useQuery({ queryKey: [...roadmapKey, "templates"], queryFn: () => api.get<Partial<Record<TemplateKind, string>>>("/api/roadmap/templates"), enabled: roadmapApiEnabled() }).data ?? noRecord as Partial<Record<TemplateKind, string>>
}

export function useStandRounds() {
  return useQuery({ queryKey: [...roadmapKey, "rounds"], queryFn: () => api.get<Record<string, StandRound>>("/api/roadmap/rounds"), enabled: roadmapApiEnabled() }).data ?? noRecord as Record<string, StandRound>
}

/** 动态：不传对话即全部对话 */
export function useActivity(subscriptionIds?: string[]) {
  const params = new URLSearchParams((subscriptionIds ?? []).map(id => ["subscription_id", id]))
  return useQuery({
    queryKey: [...roadmapKey, "activity", ...(subscriptionIds ?? ["all"])],
    queryFn: () => api.get<ActivityPage>(`/api/roadmap/activity?${params}`),
    enabled: roadmapApiEnabled(),
  }).data
}

/** 写操作统一刷新 Stand 相关的查询 */
function useRoadmapMutation<T>(run: (input: T) => Promise<unknown>) {
  const client = useQueryClient()
  return useMutation({ mutationFn: run, onSuccess: () => client.invalidateQueries({ queryKey: roadmapKey }) }).mutate
}

export function useCreateStand() {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (input: { name: string; description: string; preset: string; character?: StandCharacter }) => api.post<Stand>("/api/roadmap/stands", input),
    onSuccess: () => client.invalidateQueries({ queryKey: roadmapKey }),
  })
}

export const usePatchStand = () => useRoadmapMutation(({ standId, ...patch }: { standId: string; name?: string; character?: StandCharacter; settings?: Partial<StandSettings> }) =>
  api.patch(`/api/roadmap/stands/${enc(standId)}`, patch))

const noDocs: KnowledgeDoc[] = []
/** 知识库的文档 */
export function useKnowledgeDocs() {
  return useQuery({ queryKey: [...roadmapKey, "knowledge-docs"], queryFn: () => api.get<KnowledgeDoc[]>("/api/roadmap/knowledge-docs"), enabled: roadmapApiEnabled() }).data ?? noDocs
}
export const useUpdateKnowledgeDoc = () => useRoadmapMutation(({ docId, ...patch }: { docId: string; markdown?: string; cc?: KnowledgeCc[] }) =>
  api.put(`/api/roadmap/knowledge-docs/${enc(docId)}`, patch))

const noPlugins: PluginEntry[] = []
/** 插件目录和安装状态 */
export function usePlugins() {
  return useQuery({ queryKey: [...roadmapKey, "plugins"], queryFn: () => api.get<PluginEntry[]>("/api/roadmap/plugins"), enabled: roadmapApiEnabled() }).data ?? noPlugins
}
export const useUpdatePlugin = () => useRoadmapMutation(({ pluginId, ...patch }: { pluginId: PluginId } & Partial<PluginState>) =>
  api.put(`/api/roadmap/plugins/${enc(pluginId)}`, patch))
export const useSaveKnowledge = () => useRoadmapMutation(({ standId, path, content }: { standId: string; path: string; content: string }) =>
  api.put(`/api/roadmap/stands/${enc(standId)}/knowledge`, { path, content }))
export const useSendStandChat = () => useRoadmapMutation(({ standId, text }: { standId: string; text: string }) =>
  api.post(`/api/roadmap/stands/${enc(standId)}/chat`, { text }))
export const useStartStandSession = () => useRoadmapMutation((standId: string) =>
  api.post(`/api/roadmap/stands/${enc(standId)}/sessions`))
export const useSaveCcRule = () => useRoadmapMutation(({ subscriptionId, rule }: { subscriptionId: string; rule: ConversationTrigger }) =>
  api.put(`/api/roadmap/conversations/${enc(subscriptionId)}/cc/${enc(rule.id)}`, rule))
export const useRemoveCcRule = () => useRoadmapMutation(({ subscriptionId, ruleId }: { subscriptionId: string; ruleId: string }) =>
  api.delete(`/api/roadmap/conversations/${enc(subscriptionId)}/cc/${enc(ruleId)}`))
export const useSaveStandConfig = () => useRoadmapMutation(({ subscriptionId, config }: { subscriptionId: string; config: DefaultDelegation }) =>
  api.put(`/api/roadmap/conversations/${enc(subscriptionId)}/config`, config))
/** 会改到对话本身的写操作：同时刷新对话列表 */
function useConversationMutation<T, R>(run: (input: T) => Promise<R>) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: run,
    onSuccess: () => {
      void client.invalidateQueries({ queryKey: roadmapKey })
      void client.invalidateQueries({ queryKey: ["subscriptions"] })
    },
  })
}
/** 暂停 / 恢复整个对话 */
export const usePauseConversation = () => useConversationMutation(({ subscriptionId, paused }: { subscriptionId: string; paused: boolean }) =>
  api.put(`/api/roadmap/conversations/${enc(subscriptionId)}/paused`, { paused })).mutate

const noRules: ConversationRule[] = []
/** 对话规则，有先后 */
export function useConversationRules() {
  return useQuery({ queryKey: [...roadmapKey, "conversation-rules"], queryFn: () => api.get<{ rules: ConversationRule[] }>("/api/roadmap/conversation-rules"), enabled: roadmapApiEnabled() }).data?.rules ?? noRules
}
/** 整份替换：有一条不对就整份不保存 */
export const useSaveConversationRules = () => useConversationMutation((rules: ConversationRule[]) => api.put("/api/roadmap/conversation-rules", { rules }))
/** 一条规则现在管到哪些已有对话；不保存。没有规则时不问 */
export function useRulePreview(rule: ConversationRule | undefined) {
  return useQuery({
    queryKey: [...roadmapKey, "conversation-rule-preview", rule],
    queryFn: () => api.post<RulePreview>("/api/roadmap/conversation-rules/preview", { rule }),
    enabled: !!rule && roadmapApiEnabled(), retry: false, placeholderData: keepPreviousData,
  })
}
const noSkipped: SkippedConversation[] = []
/** 没有自动建立的对话：规则挡下的，和名字、人数查不到判不了的 */
export function useSkippedConversations() {
  return useQuery({ queryKey: [...roadmapKey, "conversations-skipped"], queryFn: () => api.get<{ items: SkippedConversation[] }>("/api/roadmap/conversation-rules/skipped"), enabled: roadmapApiEnabled() }).data?.items ?? noSkipped
}
/** 把没有自动建立的对话建起来：和手动添加同一个接口，不受准入阻拦 */
export const useAdoptConversation = () => useConversationMutation(({ conversation_id, kind, name, profile }: SkippedConversation) =>
  api.post<Subscription>("/api/subscriptions", { name, source: { type: kind === "group" ? "group" : "user", target: name, conversation_id, profile } }))
/** 批量修改的预览：每个对话从什么变成什么；不写入 */
export function useBatchPreview(op: BatchOp, ids: string[]) {
  return useQuery({
    queryKey: [...roadmapKey, "batch-preview", op, ids],
    queryFn: () => api.post<BatchPreview>("/api/roadmap/conversations/batch-preview", { op, select: { ids } }),
    enabled: roadmapApiEnabled(), retry: false,
  })
}
/** 只应用预览给出的那份清单，逐个返回结果 */
export const useBatchApply = () => useConversationMutation(({ op, items }: { op: BatchOp; items: BatchPreviewItem[] }) =>
  api.post<{ items: BatchResult[] }>("/api/roadmap/conversations/batch-apply", { op, items: items.map(({ id, revision }) => ({ id, revision })) }))
/** 结束后台进程：不改配置，逐个返回结果 */
export const useStopProcesses = () => useConversationMutation((ids: string[]) =>
  api.post<{ items: StopResult[] }>("/api/roadmap/conversations/batch-stop", { ids }))

export const useSaveTemplateHandler = () => useRoadmapMutation(({ kind, standId }: { kind: TemplateKind; standId: string | undefined }) =>
  api.put(`/api/roadmap/templates/${kind}`, { standId: standId ?? "" }))
