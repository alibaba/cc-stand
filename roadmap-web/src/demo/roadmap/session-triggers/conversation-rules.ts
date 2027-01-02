import type { DefaultDelegation } from "./stands"

// 对话规则：一类对话建不建立、能不能外发、常不常驻。这里只有形状和判定，规则存在 mock 后端（backend.ts），接口在 conversation-rules-backend.ts。
// 规则的字段照对话规则设计；模板用原型自己的 CC 形状，和默认规则同一套，没有执行目标和代码目录。

export type ConversationKind = "direct" | "group"

/** 一组条件：组内同时满足。人数含上下限本身，只对群有意义 */
export type RuleClause = {
  kinds?: ConversationKind[]
  /** 我用哪个组织的身份看到这个对话；primary 是主组织 */
  profiles?: string[]
  title_contains?: string[]
  member_count_gte?: number
  member_count_lte?: number
  /** 指定的已有对话；管不到以后的新对话 */
  conversation_ids?: string[]
}

/** 几组条件之间满足其一 */
export type RuleWhen = { any: RuleClause[] }

/** 新对话的接管 CC 建出来时的样子；是完整的一份，不叠加在默认规则上，建好之后各走各的 */
export type RuleTemplate = Omit<DefaultDelegation, "enabled">

export type ConversationRule = {
  id: string
  name: string
  enabled: boolean
  when: RuleWhen
  /** 新对话准入；不写表示这条规则不管建不建立 */
  admission?: { action: "skip" } | { action: "create"; template?: RuleTemplate }
  /** 运行时约束：不外发、不常驻 */
  effects?: { no_outbound?: boolean; one_shot?: boolean }
  /** 例外：这条规则的运行时约束不作用于这几个已有对话 */
  except_conversation_ids?: string[]
}

/** 判定用的对话属性。平台没给标题、查不到人数就是未知，不拿别的顶替 */
export type MatchAttrs = { kind: ConversationKind; profile: string; title?: string; member_count?: number }
export type MissingAttr = "title" | "member_count"
export type Match = { result: "hit" | "miss" | "unknown"; clause?: RuleClause; missing: MissingAttr[] }

/** 对话上的只读标记：现在受哪些规则约束；unknown 是只因为属性未知才按不外发处理的那几项，另有规则明确命中时为空 */
export type RuleEffects = { no_outbound: boolean; one_shot: boolean; rule_ids: string[]; unknown: MissingAttr[] }

const primaryProfile = "primary"
const unique = <T,>(items: T[]) => [...new Set(items)]
const contains = (title: string, word: string) => title.toLowerCase().includes(word.trim().toLowerCase())

function matchClause(clause: RuleClause, attrs: MatchAttrs, id?: string): Match {
  const { kinds, profiles, title_contains: words, member_count_gte: min, member_count_lte: max, conversation_ids: ids } = clause
  const { title, member_count: count } = attrs
  const counted = min !== undefined || max !== undefined
  const miss = (kinds && !kinds.includes(attrs.kind))
    || (profiles && !profiles.some(profile => (profile === primaryProfile ? "" : profile) === attrs.profile))
    || (ids && !(id && ids.includes(id)))
    || (words && title !== undefined && !words.some(word => contains(title, word)))
    || (counted && (attrs.kind !== "group" || (count !== undefined && (count < (min ?? 0) || count > (max ?? Infinity)))))
  if (miss) return { result: "miss", missing: [] }
  const missing: MissingAttr[] = [
    ...(words && title === undefined ? ["title" as const] : []),
    ...(counted && count === undefined ? ["member_count" as const] : []),
  ]
  return { result: missing.length ? "unknown" : "hit", clause, missing }
}

/** 三值判定：有一组命中就是命中；否则有一组未知就是未知。未知往哪边走由用的地方定 */
export function matchWhen(when: RuleWhen, attrs: MatchAttrs, id?: string): Match {
  const matches = when.any.map(clause => matchClause(clause, attrs, id))
  const unknown = matches.filter(({ result }) => result === "unknown")
  return matches.find(({ result }) => result === "hit")
    ?? (unknown.length ? { ...unknown[0], missing: unique(unknown.flatMap(({ missing }) => missing)) } : { result: "miss", missing: [] })
}

/** 运行时约束：命中的规则取并集。未知时各往安全的一边：不外发按命中，不常驻按没命中 */
export function ruleEffects(rules: ConversationRule[], attrs: MatchAttrs, id: string): RuleEffects {
  const effects: RuleEffects = { no_outbound: false, one_shot: false, rule_ids: [], unknown: [] }
  let certain = false
  for (const rule of rules) {
    if (!rule.enabled || !rule.effects || rule.except_conversation_ids?.includes(id)) continue
    const { result, missing } = matchWhen(rule.when, attrs, id)
    const noOutbound = Boolean(rule.effects.no_outbound) && result !== "miss"
    const oneShot = Boolean(rule.effects.one_shot) && result === "hit"
    if (!noOutbound && !oneShot) continue
    certain ||= noOutbound && result === "hit"
    effects.no_outbound ||= noOutbound
    effects.one_shot ||= oneShot
    effects.rule_ids.push(rule.id)
    effects.unknown = unique([...effects.unknown, ...missing])
  }
  if (certain) effects.unknown = []
  return effects
}

export type Admission = { action: "skip" | "create" | "unknown"; rule: ConversationRule; missing: MissingAttr[] } | { action: "default" }

/** 新对话准入：按顺序看，遇到第一条命中或未知的就停；都没命中的按默认规则 */
export function admit(rules: ConversationRule[], attrs: MatchAttrs): Admission {
  for (const rule of rules) {
    if (!rule.enabled || !rule.admission) continue
    const { result, missing } = matchWhen(rule.when, attrs)
    if (result === "miss") continue
    return { action: result === "unknown" ? "unknown" : rule.admission.action, rule, missing }
  }
  return { action: "default" }
}

/** 新来的对话怎么办：default 是这条规则不管，照默认规则；hold 就是模板里「谁发的」写成先不处理 */
export type AdmissionKind = "default" | "skip" | "hold" | "process"
export const admissionLabels: Record<AdmissionKind, string> = { default: "按默认规则", skip: "不建立", hold: "建立但先不处理", process: "建立并处理" }

export function admissionKind({ admission }: Pick<ConversationRule, "admission">): AdmissionKind {
  if (!admission) return "default"
  if (admission.action === "skip") return "skip"
  return admission.template?.senderScope === "none" ? "hold" : "process"
}

/** 换一种做法；模板里别的内容照旧。template 里不带「先不处理」 */
export function admissionOf(kind: AdmissionKind, template: RuleTemplate = {}): ConversationRule["admission"] {
  if (kind === "default") return undefined
  if (kind === "skip") return { action: "skip" }
  return { action: "create", template: kind === "hold" ? { ...template, senderScope: "none" } : template }
}

/** 条件里可能出现哪几类对话；没写类型的那组两类都算 */
export const ruleKinds = ({ any }: RuleWhen): ConversationKind[] => unique(any.flatMap(({ kinds }) => kinds ?? ["direct", "group"]))

export const kindLabels: Record<ConversationKind, string> = { direct: "私聊", group: "群聊" }
export const missingLabels: Record<MissingAttr, string> = { title: "名字未知", member_count: "人数未知" }

/** 一组条件的摘要：规则列表和预览里说明为什么命中 */
export function clauseLabel({ kinds, profiles, title_contains: words, member_count_gte: min, member_count_lte: max, conversation_ids: ids }: RuleClause) {
  return [
    kinds?.map(kind => kindLabels[kind]).join("或"),
    profiles && `组织：${profiles.map(profile => profile === primaryProfile ? "主组织" : profile).join("、")}`,
    words && `名字含${words.map(word => `「${word}」`).join("或")}`,
    min !== undefined && `${min} 人以上`,
    max !== undefined && `${max} 人以下`,
    ids && `指定的 ${ids.length} 个对话`,
  ].filter(Boolean).join("，")
}

/** 条件的摘要：几组条件满足其一就算 */
export const whenLabel = ({ any }: RuleWhen) => any.map(clauseLabel).join("；或者")

export type EffectKind = "no_outbound" | "one_shot"
export const effectLabels: Record<EffectKind, string> = { no_outbound: "不外发", one_shot: "不常驻" }
export const effectKinds = Object.keys(effectLabels) as EffectKind[]

export const ruleNames = (rules: ConversationRule[]) => rules.map(({ name }) => `「${name}」`).join("")

/** 不外发是哪几条规则要求的；没有这项约束时返回 undefined */
export function noOutboundReason(rules: ConversationRule[], { no_outbound, rule_ids }: RuleEffects) {
  if (!no_outbound) return undefined
  return `对话规则${ruleNames(rules.filter(({ id, effects }) => effects?.no_outbound && rule_ids.includes(id)))}不让这个对话外发`
}

// 不认识的字段一律拒绝：条件少一项命中面就变宽；模板里写执行目标、代码目录也在这里被挡下
const knownKeys = {
  rule: ["id", "name", "enabled", "when", "admission", "effects", "except_conversation_ids"],
  when: ["any"],
  clause: ["kinds", "profiles", "title_contains", "member_count_gte", "member_count_lte", "conversation_ids"],
  admission: ["action", "template"],
  template: ["standId", "condition", "keywords", "senderScope", "reaction", "instruction", "allowedActions", "sendPolicy"],
  effects: ["no_outbound", "one_shot"],
}
const unknownKey = (value: object | undefined, part: keyof typeof knownKeys) => Object.keys(value ?? {}).find(key => !knownKeys[part].includes(key))

/** 筛选条件哪里不对；没问题时返回 undefined */
export function whenError(when: RuleWhen | undefined): string | undefined {
  const clauses = when?.any
  if (!Array.isArray(clauses) || !clauses.length) return "至少要有一组条件"
  const strange = unknownKey(when, "when") ?? clauses.map(clause => unknownKey(clause, "clause")).find(Boolean)
  if (strange) return `不认识的条件：${strange}`
  for (const clause of clauses) {
    const values = Object.values(clause).filter(value => value !== undefined)
    if (!values.length || values.some(value => Array.isArray(value) && !value.length)) return "每组条件至少要写一项，写了的不能是空的"
    if (clause.title_contains?.some(word => !word.trim())) return "名字里要找的词不能是空的"
    const counts = [clause.member_count_gte, clause.member_count_lte].filter(value => value !== undefined)
    if (counts.some(value => !Number.isInteger(value) || value < 1)) return "人数要写成正整数"
    if ((clause.member_count_gte ?? 0) > (clause.member_count_lte ?? Infinity)) return "人数的下限不能大于上限"
  }
}

function ruleError(rule: ConversationRule, known: { conversations: string[]; stands: string[] }): string | undefined {
  const admission = rule.admission
  const template = admission?.action === "create" ? admission.template : undefined
  const strange = unknownKey(rule, "rule") ?? unknownKey(admission, "admission") ?? unknownKey(template, "template") ?? unknownKey(rule.effects, "effects")
  if (strange) return `不认识的字段：${strange}`
  const invalid = whenError(rule.when)
  if (invalid) return invalid
  if (!admission && !rule.effects) return "要选建不建立，或者加一项约束"
  if (admission && !["skip", "create"].includes(admission.action)) return "只能选不建立或建立"
  if (admission?.action === "skip" && "template" in admission) return "不建立的规则不带模板"
  if (admission && rule.when.any.some(clause => clause.conversation_ids)) return "指定的对话只能用来约束已有对话，管不到以后的新对话"
  if (template?.standId && !known.stands.includes(template.standId)) return "模板里的 Stand 不存在"
  if (template?.condition === "keywords" && !template.keywords?.length) return "按关键词触发的，要写关键词"
  if (rule.effects && !rule.effects.no_outbound && !rule.effects.one_shot) return "约束至少要选一项"
  if (rule.except_conversation_ids?.length && !rule.effects) return "例外只对不外发、不常驻有意义"
  if (rule.except_conversation_ids?.some(id => !known.conversations.includes(id))) return "例外里有不存在的对话"
}

/** 整份规则哪里不对：有一条不对就整份不保存 */
export function rulesError(rules: ConversationRule[], known: { conversations: string[]; stands: string[] }): string | undefined {
  if (!Array.isArray(rules)) return "规则要是一份列表"
  if (rules.some(({ id }) => !id) || unique(rules.map(({ id }) => id)).length !== rules.length) return "规则的 id 不能为空，也不能重复"
  for (const rule of rules) {
    const error = ruleError(rule, known)
    if (error) return `规则「${rule.name}」：${error}`
  }
}
