import { reviewArtifacts, reviewPreparation } from "./background"
import { globalStandId, reviewConversationId, reviewStandId, reviewThreadTitle } from "./stands"

// 知识库里的文档：正文、放在哪个文件夹、出处（哪个 Stand 在哪个对话因为什么写的，或你添加的）、CC 给了哪些 Stand。
// 数据在 mock 后端，页面经 /api/roadmap/knowledge-docs 读写。

export type KnowledgeSource =
  | { by: "user"; at: string }
  | { by: "stand"; standId: string; subscriptionId: string; reason: string; at: string }
  /** 原型仓库里的文档（路线图的开发拆分等）：只读，以仓库为准 */
  | { by: "repo"; path: string; at: string }

export type KnowledgeDoc = {
  id: string
  title: string
  /** 所在文件夹，从根往下 */
  folders: string[]
  /** 文件名，路径里显示 */
  file: string
  markdown: string
  source: KnowledgeSource
  /** CC 给了哪些 Stand */
  cc: KnowledgeCc[]
}

/** 文档的 CC：交给哪个 Stand；只作资料（它处理事情时参考），或文档改了时让它按要求处理 */
export type KnowledgeCc = {
  standId: string
  trigger: "reference" | "changed"
  /** 文档改了时让它做什么 */
  ask: string
}

const reference = (standId: string): KnowledgeCc => ({ standId, trigger: "reference", ask: "" })

/** 本机存着的旧数据只有 usedBy：当成只作资料的 CC */
export function withKnowledgeCc(doc: KnowledgeDoc & { usedBy?: string[] }): KnowledgeDoc {
  if (doc.cc) return doc
  const { usedBy = [], ...rest } = doc
  return { ...rest, cc: usedBy.map(reference) }
}

const researchStandId = "research"

function todayAt(time: string) {
  const [hours, minutes] = time.split(":").map(Number)
  const date = new Date()
  date.setHours(hours, minutes, 0, 0)
  return date.toISOString()
}

function daysAgo(days: number, time: string) {
  const date = new Date(todayAt(time))
  date.setDate(date.getDate() - days)
  return date.toISOString()
}

export function seedKnowledgeDocs(): KnowledgeDoc[] {
  const project = ["projects", reviewPreparation.session]
  return [
    {
      id: "overview", title: "项目概况", folders: project, file: "MEMORY.md",
      markdown: `## 当前评审\n\n当前议题是**${reviewThreadTitle}**。设计稿和走查记录已备齐，会议链接待发送。\n\n## 核对重点\n\n会前先核对新版登录页的关键状态，评审中再确认移动端键盘弹出后的布局。`,
      source: { by: "user", at: daysAgo(3, "10:00") }, cc: [reference(reviewStandId)],
    },
    {
      id: "review-plan", title: "评审安排", folders: [...project, "plan"], file: "评审安排.md",
      markdown: `## 时间安排\n\n- **${reviewPreparation.time}**　核对评审时间和材料。\n- **16:00**　评审新版登录页。\n\n## 会议链接\n\n会议链接由本人提前发出。`,
      source: { by: "stand", standId: reviewStandId, subscriptionId: reviewConversationId, reason: reviewPreparation.title, at: todayAt(reviewPreparation.time) },
      cc: [reference(reviewStandId)],
    },
    {
      id: "design", title: "新版登录页设计稿", folders: [...project, "docs"], file: "新版登录页设计稿.md",
      markdown: "包含登录页的默认、加载中和登录失败状态。评审时核对输入提示和错误恢复。",
      source: { by: "user", at: daysAgo(1, "14:20") },
      cc: [
        { standId: reviewStandId, trigger: "changed", ask: "设计稿改了时，对照走查记录列出要重新走查的地方，发到产品评审等我确认。" },
        reference(researchStandId),
      ],
    },
    {
      id: reviewArtifacts.document.id, title: reviewArtifacts.document.title, folders: [...project, "memory"], file: `${reviewArtifacts.document.title}.md`,
      markdown: "已走查表单默认焦点、密码显隐和错误提示。移动端键盘弹出后的布局留到评审时确认。",
      source: { by: "stand", standId: reviewStandId, subscriptionId: reviewConversationId, reason: reviewPreparation.title, at: todayAt(reviewPreparation.time) },
      cc: [reference(reviewStandId)],
    },
  ]
}

// 原型仓库 roadmap/docs 下的 md：放在知识库「cc-stand 路线图」文件夹，每次读取都用仓库里的原文，只有 CC 存在 mock 后端
const repoSources = import.meta.glob("../docs/*.md", { eager: true, query: "?raw", import: "default" }) as Record<string, string>
const repoFolder = "cc-stand 路线图"
const repoDocs: KnowledgeDoc[] = Object.entries(repoSources).map(([path, raw]) => {
  const file = path.split("/").pop()!
  // 页面自己显示标题，正文去掉第一行的 # 标题
  const [first, ...rest] = raw.split("\n")
  return {
    id: `roadmap-${file.replace(/\.md$/, "")}`, title: first.replace(/^# /, ""), folders: [repoFolder], file,
    markdown: rest.join("\n").trim(), source: { by: "repo", path: `roadmap-web/src/demo/roadmap/docs/${file}`, at: "" },
    cc: [reference(globalStandId)],
  }
})

/** 知识库的全部文档：mock 后端里的，加上仓库里的（仓库的正文总是最新的，CC 沿用存过的） */
export function withRepoDocs(docs: KnowledgeDoc[]): KnowledgeDoc[] {
  return [
    ...docs.filter(({ source }) => source.by !== "repo"),
    ...repoDocs.map(doc => ({ ...doc, cc: docs.find(({ id }) => id === doc.id)?.cc ?? doc.cc })),
  ]
}

/** 文件夹在界面上的叫法：memory 和 Stand 的「记忆」是一回事 */
export function folderLabel(name: string) {
  return name === "memory" ? "记忆" : name
}

const timeOnly = new Intl.DateTimeFormat("zh-CN", { hour: "2-digit", minute: "2-digit" })
const dateOnly = new Intl.DateTimeFormat("zh-CN", { month: "numeric", day: "numeric" })

/** 今天 15:30 / 昨天 14:20 / 12月12日 10:00 */
export function whenLabel(at: string) {
  const date = new Date(at)
  const start = (time: Date) => new Date(time).setHours(0, 0, 0, 0)
  const days = Math.round((start(new Date()) - start(date)) / 86_400_000)
  const day = days === 0 ? "今天" : days === 1 ? "昨天" : dateOnly.format(date)
  return `${day} ${timeOnly.format(date)}`
}
