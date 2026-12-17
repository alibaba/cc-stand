import { useMemo } from "react"
import { useMutation, useQueries, useQuery } from "@tanstack/react-query"
import { api } from "@/api/client"
import { missionRecordsQuery } from "@/api/missions"
import { useInbox, useSubscriptions, useUpdateSubscription } from "@/api/queries"
import {
  ROOT_STAND_ID, standKeys, useCCList, useCreateTreeNode, useDeleteCC, usePatchStand as usePatchStandInfo, usePutCC,
  useStands as useStandInfos, type CCRule, type StandInfo,
} from "@/api/stands"
import type { StandCharacter } from "@/components/stand-avatar"
import { errorToast } from "@/lib/error-toast"
import { toMillis } from "@/lib/time"
import type { InboxItem, MissionRecord, Subscription } from "@/types/api"
import type { ActivityEntry, ActivityStatus } from "./activity"
import { ruleToTrigger, triggerToRule } from "./cc"
import { conversationTriggerLabel, defaultStandInstructions, type ConversationTrigger, type Stand, type StandRound } from "./stands"
import type { PluginEntry } from "./plugins"

// 页面读写 Stand、CC、动态的唯一入口。数据全部来自后端：Stand 与知识库是 /api/stands、/api/tree，
// CC 是 /api/cc，动态由收件箱轮次（带着处理它的 Stand 和 CC）和事项现场拼成。

// 没数据时返回固定的空值，避免每次渲染都是新对象
const noStands: Stand[] = []
const noRecord = {}
const noSubscriptions: Subscription[] = []
const noInbox: InboxItem[] = []

function toStand(info: StandInfo): Stand {
  const global = info.id === ROOT_STAND_ID
  return {
    id: info.id,
    name: global ? "全局 Stand" : info.name,
    description: info.description ?? "",
    character: (info.character || (global ? "core" : undefined)) as StandCharacter | undefined,
    global: global || undefined,
    path: info.path,
    parentId: info.parent_id,
    proxyAgent: info.proxy_agent || undefined,
    executionAgent: info.execution_agent || undefined,
    ccCount: info.cc_count,
  }
}

/** 全部 Stand，按目录；全局 Stand 是根目录（路径为空），排在最前 */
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
  /** 接管 CC：整个对话交给它；没有时这个对话直接处理 */
  takeover?: ConversationTrigger
  /** 叠加的 CC：命中的消息另外交给别的 Stand */
  rules: ConversationTrigger[]
}

/** 全部对话的 CC（接管的和叠加的），按对话 id */
export function useAllCcRules(): Record<string, ConversationTrigger[]> {
  const { rules } = useCCList({})
  const subscriptions = useSubscriptionList()
  return useMemo(() => {
    if (rules.length === 0) return noRecord as Record<string, ConversationTrigger[]>
    const grouped: Record<string, ConversationTrigger[]> = {}
    for (const rule of rules) {
      const conversation = subscriptions.find(({ id }) => id === rule.source.ref)
      ;(grouped[rule.source.ref] ??= []).push(ruleToTrigger(rule, conversation))
    }
    return grouped
  }, [rules, subscriptions])
}

const noRules: ConversationTrigger[] = []

/** 某个对话的 CC：交给了谁（接管 CC），另外叠加了哪些 */
export function useConversationStand(subscriptionId: string): ConversationCc {
  const rules = useAllCcRules()[subscriptionId] ?? noRules
  return useMemo(() => ({ takeover: rules.find(rule => rule.takeover), rules: rules.filter(rule => !rule.takeover) }), [rules])
}

/** 每一轮处理是谁按哪条 CC 做的，按收件箱轮次 id；对话自己处理的轮次不在里面 */
export function useStandRounds(): Record<string, StandRound> {
  const inbox = useInbox().data ?? noInbox
  const allRules = useAllCcRules()
  return useMemo(() => {
    const rounds: Record<string, StandRound> = {}
    for (const item of inbox) {
      if (!item.stand_id) continue
      const rule = item.cc_id ? allRules[item.subscription_id]?.find(({ id }) => id === item.cc_id) : undefined
      rounds[item.id] = {
        standIds: [item.stand_id], ruleId: item.cc_id ?? "", subscriptionId: item.subscription_id, at: item.created_at,
        trigger: rule ? conversationTriggerLabel(rule) : "",
      }
    }
    return rounds
  }, [inbox, allRules])
}

function replyStatus(item: InboxItem): ActivityStatus {
  if (item.status === "draft" || item.status === "pending_reply") return "pending"
  if (item.status === "queued" || item.status === "processing") return "active"
  if (item.status === "failed") return "failed"
  return "done"
}

/** 回复类动态的标题直接用内容：草稿或已发出的回复；没有回复时用处理说明 */
function replyTitle(item: InboxItem) {
  const reply = item.action_plan?.actions.find(action => action.type === "reply")
  return item.reply_draft || (reply && "content" in reply ? String(reply.content ?? "") : "") || item.decision?.reasoning || item.message.content
}

/** 动态：不传对话即全部对话。收件箱轮次和事项现场拼成同一种条目，按时间倒序；跨对话的事项只算一次 */
export function useActivity(subscriptionIds?: string[]): { entries: ActivityEntry[] } {
  const inbox = useInbox().data ?? noInbox
  const rounds = useStandRounds()
  const subscriptions = useSubscriptionList()
  const scope = subscriptionIds ?? subscriptions.map(({ id }) => id)
  const scopeKey = scope.join("\n")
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
    // 两类时间的时区写法不同（事项是 UTC，轮次是本机时区），按时刻比，不按字符串比
    return { entries: [...replies, ...missions].sort((a, b) => toMillis(b.at) - toMillis(a.at)) }
    // scope、missionPages 每次渲染都是新数组，用内容做依赖
  }, [inbox, rounds, scopeKey, missionsKey])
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

/** 改 Stand 的形象和用的 Agent；Agent 传空串表示用全局默认 */
export function usePatchStand() {
  const patch = usePatchStandInfo()
  return ({ standId, character, proxyAgent, executionAgent }: { standId: string; character?: StandCharacter; proxyAgent?: string; executionAgent?: string },
    options?: { onSuccess?: () => void }) =>
    patch.mutate({ id: standId, character, proxy_agent: proxyAgent, execution_agent: executionAgent }, {
      onSuccess: options?.onSuccess,
      onError: (error) => errorToast(error instanceof Error ? error.message : "保存失败"),
    })
}

const noPlugins: PluginEntry[] = []
/** 已装的插件。底座还没有插件，后端返回空列表 */
export function usePlugins(): PluginEntry[] {
  return useQuery({ queryKey: standKeys.plugins, queryFn: () => api.get<{ plugins: PluginEntry[] }>("/api/plugins"), staleTime: 60_000 }).data?.plugins ?? noPlugins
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
