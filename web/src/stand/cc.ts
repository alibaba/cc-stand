import type { CCActionType, CCBoundary, CCDefault, CCRule, CCWhen } from "@/api/stands"
import type { Config, Subscription } from "@/types/api"
import type { ConversationTrigger, DelegationAction } from "./stands"

// 界面上的 CC（ConversationTrigger）和后端的 CC（CCRule）、默认规则（CCDefault）互转。
// 后端的触发条件沿用订阅的字段：「有人 @ 我」就是触发词 {me}；CC 一项触发条件都没写时沿用对话自己的。

export const semanticMatcher = "semantic_matcher"
export const apiOnly = "api_only"

export function isWorkerProfile(name: string, type?: string) {
  return name !== semanticMatcher && type !== apiOnly
}

export function supportsSmartMatching(type?: string) {
  return type === apiOnly || type === "codex" || type === "claudecode" || type === "pi"
}

export function hasSmartMatcher(config: Config) {
  const name = config.default_router_agent || semanticMatcher
  return supportsSmartMatching(config.agents[name]?.type)
}

const meToken = "{me}"

const actionGroups: Record<DelegationAction, CCActionType[]> = {
  reply: ["reply"],
  react: ["react", "react_text", "unreact"],
  todo: ["todo_create", "todo_update", "todo_done"],
  recall: ["recall"],
  attachment: ["attachment"],
}

function actionGroupsOf(actions: CCActionType[] | null | undefined): DelegationAction[] | undefined {
  if (actions == null) return undefined
  return (Object.keys(actionGroups) as DelegationAction[]).filter(group => actionGroups[group].some(action => actions.includes(action)))
}

function pluginActionsOf(actions: CCActionType[] | null | undefined): string[] | undefined {
  if (actions == null) return undefined
  const found = actions.filter((action): action is `plugin:${string}:${string}` => action.startsWith("plugin:"))
  return found.length ? found : undefined
}

type ConversationSource = Pick<Subscription, "name" | "trigger_scope" | "trigger_keywords" | "reaction_emoji">
type TriggerFields = Pick<ConversationTrigger, "condition" | "keywords" | "senderScope" | "reaction" | "ruleEnabled" | "smartEnabled" | "description">

function isEmptyWhen(when: CCWhen | undefined) {
  return !when || (!when.semantic_trigger && !when.trigger_scope && !when.trigger_keywords?.length && when.trigger_match == null && !when.reaction_emoji)
}

function triggerFields(when: CCWhen): TriggerFields {
  const keywords = when.trigger_keywords ?? []
  const mention = keywords.length === 1 && keywords[0] === meToken
  return {
    ...(when.semantic_trigger ? { smartEnabled: true, ruleEnabled: keywords.length > 0, description: when.semantic_trigger.description } : {}),
    condition: mention ? "mention" : keywords.length ? "keywords" : "all",
    keywords: mention ? [] : keywords,
    senderScope: when.trigger_scope && when.trigger_scope !== "others" ? when.trigger_scope : undefined,
    reaction: when.reaction_emoji || undefined,
  }
}

const sameList = (a: readonly string[] = [], b: readonly string[] = []) => a.length === b.length && a.every((item, index) => item === b[index])

export function ruleToTrigger(rule: CCRule, conversation?: ConversationSource): ConversationTrigger {
  const when = isEmptyWhen(rule.when)
    ? { trigger_scope: conversation?.trigger_scope, trigger_keywords: conversation?.trigger_keywords ?? undefined, reaction_emoji: conversation?.reaction_emoji }
    : rule.when!
  return {
    id: rule.id,
    standIds: [rule.stand_id],
    enabled: rule.state !== "paused",
    ...triggerFields(when),
    instruction: rule.prompt || undefined,
    allowedActions: actionGroupsOf(rule.boundary?.allowed_actions),
    ...(pluginActionsOf(rule.boundary?.allowed_actions) ? { pluginActions: pluginActionsOf(rule.boundary?.allowed_actions) } : {}),
    sendPolicy: rule.boundary?.send_policy || undefined,
    takeover: rule.takeover || undefined,
    folder: rule.folder,
    raw: rule,
  }
}

/** 由对话名得到一个可用的工作子目录名 */
export function folderFromName(name: string, fallback = "对话"): string {
  const cleaned = name
    .replace(/[\\/:*?"<>|]+/g, "-")
    .replace(/\s+/g, "-")
    .replace(/^[.\-]+/, "")
    .replace(/-+$/, "")
    .slice(0, 40)
  return cleaned || fallback
}

/** 保存时界面没改的部分（触发条件、允许的动作）照后端原样写回，免得把界面上显示不出的细节（结构化条件、单个动作）抹掉 */
export function triggerToRule(trigger: ConversationTrigger, subscriptionId: string, conversation?: ConversationSource,
  /** 没有完整的原始记录时（默认规则），只给出存着的触发条件和边界 */
  stored?: Pick<CCRule, "when" | "boundary">): CCRule {
  const raw = trigger.raw ?? (stored && { ...stored, id: trigger.id, stand_id: trigger.standIds[0], folder: "", state: "active" as const, source: { kind: "conversation" as const, ref: subscriptionId } })
  const shown = raw ? ruleToTrigger(raw, conversation) : undefined
  const sameWhen = shown && (shown.ruleEnabled !== false) === (trigger.ruleEnabled !== false) && !!shown.smartEnabled === !!trigger.smartEnabled
    && (!trigger.smartEnabled || shown.description === trigger.description) && shown.condition === trigger.condition && sameList(shown.keywords, trigger.keywords)
    && (shown.senderScope ?? "others") === (trigger.senderScope ?? "others") && (shown.reaction ?? "") === (trigger.reaction ?? "")
  const keywords = trigger.ruleEnabled === false ? [] : trigger.condition === "mention" ? [meToken] : trigger.condition === "keywords" ? trigger.keywords : []
  const when: CCWhen = sameWhen ? raw!.when ?? {} : {
    trigger_scope: trigger.senderScope ?? "others",
    ...(trigger.smartEnabled ? { semantic_trigger: { description: trigger.description?.trim() ?? "" } } : {}),
    ...(keywords.length ? { trigger_keywords: keywords } : {}),
    ...(raw?.when?.trigger_match != null ? { trigger_match: raw.when.trigger_match } : {}),
    ...(trigger.reaction ? { reaction_emoji: trigger.reaction } : {}),
  }
  // 界面上五组都勾着且没有单独选插件动作时和「全部允许」是一回事
  const groups = (actions: DelegationAction[] | undefined) => [...(actions ?? Object.keys(actionGroups))].sort()
  const sortedPlugins = (actions: string[] | undefined) => [...(actions ?? [])].sort()
  const sameActions = shown
    && sameList(groups(shown.allowedActions), groups(trigger.allowedActions))
    && sameList(sortedPlugins(shown.pluginActions), sortedPlugins(trigger.pluginActions))
  const pluginList = (trigger.pluginActions ?? []) as CCActionType[]
  const allowedActions = sameActions
    ? raw!.boundary?.allowed_actions ?? null
    : trigger.allowedActions == null && pluginList.length === 0
      ? null
      : [
          ...(trigger.allowedActions ?? (Object.keys(actionGroups) as DelegationAction[])).flatMap(group => actionGroups[group]),
          ...pluginList,
        ]
  return {
    ...trigger.raw,
    id: trigger.id,
    stand_id: trigger.standIds[0],
    folder: trigger.folder || trigger.raw?.folder || folderFromName(conversation?.name ?? ""),
    takeover: trigger.takeover || undefined,
    state: trigger.enabled ? "active" : "paused",
    source: { kind: "conversation", ref: subscriptionId },
    when,
    prompt: trigger.instruction?.trim() || undefined,
    boundary: allowedActions == null && !trigger.sendPolicy ? null
      : { allowed_actions: allowedActions, ...(trigger.sendPolicy ? { send_policy: trigger.sendPolicy } : {}) },
  }
}

/** 默认规则在界面上用和 CC 同一份草稿：standIds 为空表示交给新对话自己的 Stand */
export function defaultToTrigger(rule: CCDefault): Omit<ConversationTrigger, "id"> {
  return {
    standIds: rule.stand_id ? [rule.stand_id] : [],
    enabled: rule.enabled,
    ...triggerFields(rule.when ?? {}),
    instruction: rule.prompt || undefined,
    allowedActions: actionGroupsOf(rule.boundary?.allowed_actions),
    ...(pluginActionsOf(rule.boundary?.allowed_actions) ? { pluginActions: pluginActionsOf(rule.boundary?.allowed_actions) } : {}),
    sendPolicy: rule.boundary?.send_policy || undefined,
  }
}

export function triggerToDefault(trigger: Omit<ConversationTrigger, "id">, stored?: CCDefault): CCDefault {
  const rule = triggerToRule({ ...trigger, id: "default", standIds: [trigger.standIds[0] ?? ""] }, "",
    undefined, stored && { when: stored.when, boundary: stored.boundary })
  return { enabled: trigger.enabled, stand_id: trigger.standIds[0] ?? "", when: rule.when, prompt: rule.prompt, boundary: rule.boundary as CCBoundary | null }
}
