import type { ReactNode } from "react"
import { Link } from "@tanstack/react-router"
import { useKnowledgeOrigin, type KnowledgeProposal, type KnowledgeVersion } from "@/api/stands"
import { whenLabel } from "./knowledge"

/** 提建议的 Stand；全局 Stand 没有另外的名字 */
export const standOf = (proposal: KnowledgeProposal) => proposal.stand_name || "全局 Stand"

/** 「动态」里一份文档时间后面的那句：谁改的、为什么。在应用外又改过的说不清是谁，不写 */
export function originLabel(change: KnowledgeVersion | undefined, modifiedAt: string) {
  // 版本的时间只到秒，留一点余量
  if (!change || new Date(modifiedAt).getTime() > new Date(change.committed_at).getTime() + 2000) return ""
  if (change.proposal) return ` · ${standOf(change.proposal)} 改的：${change.proposal.reason}`
  return change.author === "owner" ? ` · 你${change.summary === "导入" ? "导入的" : "改的"}` : ""
}

/** 一次采纳的来历：在哪个对话里、因为什么 */
export function ProposalSource({ proposal }: { proposal: KnowledgeProposal }) {
  return (
    <p className="break-words text-xs text-text-subtle">
      {proposal.conversation && proposal.subscription_id
        ? <>来自对话 <Link to="/subscriptions/$subscriptionId" params={{ subscriptionId: proposal.subscription_id }} className="text-primary hover:underline">{proposal.conversation}</Link></>
        : <>来自你和它的 <Link to="/stand-chats/$standId" params={{ standId: proposal.stand_id }} className="text-primary hover:underline">对话</Link></>}
      ：{proposal.reason}
    </p>
  )
}

function renderStep(version: KnowledgeVersion, verb: string): ReactNode {
  if (version.proposal) {
    return (
      <div className="space-y-0.5">
        <p>{standOf(version.proposal)} {verb}，你批准 · {whenLabel(version.committed_at)}</p>
        <ProposalSource proposal={version.proposal} />
      </div>
    )
  }
  if (version.author === "owner") return <p>你{version.summary === "导入" ? "导入" : verb} · {whenLabel(version.committed_at)}</p>
  if (version.author === "stand") return <p>全局 Stand {verb} · {whenLabel(version.committed_at)}</p>
  return null // 补记的内容不知道是谁写的
}

/** 文档的出处：谁添加的，后来谁改的 */
export function DocumentOrigin({ path, badge }: { path: string; badge?: ReactNode }) {
  const { data } = useKnowledgeOrigin(path)
  if (!data?.created) {
    return badge ? <div className="flex flex-wrap items-center gap-2">{badge}</div> : null
  }
  const { created, updated } = data
  const createdNode = renderStep(created, "添加")
  const updatedNode = updated && updated.commit_sha !== created.commit_sha ? renderStep(updated, "最近改过") : null
  return (
    <section aria-label="出处" className="space-y-1 text-xs leading-5 text-text-muted empty:hidden">
      {(createdNode || badge) && (
        <div className="flex flex-wrap items-center gap-x-2.5 gap-y-1">
          {createdNode}
          {badge}
        </div>
      )}
      {updatedNode}
    </section>
  )
}
