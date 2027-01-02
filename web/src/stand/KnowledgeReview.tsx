import { Fragment, useState } from "react"
import { Link, useNavigate } from "@tanstack/react-router"
import { BookOpen, BookPlus, FilePen } from "lucide-react"
import { toast } from "sonner"
import { ApiError } from "@/api/client"
import { useAddInstruction } from "@/api/queries"
import { useDecideProposal, useDistillDraftToKnowledge, useKnowledgeProposal, useKnowledgeSnapshot, type KnowledgeProposal } from "@/api/stands"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Textarea } from "@/components/ui/input"
import { errorToast } from "@/lib/error-toast"
import type { ActionPlan, InboxItem, KnowledgeRead } from "@/types/api"
import { VersionBody } from "./KnowledgeHistoryDialog"
import { KnowledgeMarkdown } from "./KnowledgeMarkdown"
import { standOf } from "./KnowledgeOrigin"
import { whenLabel } from "./knowledge"
import { baseName, changedToast } from "./paths"

const docName = (path: string) => baseName(path).replace(/\.md$/i, "")

/** 这一轮查过哪些资料：只给本人看，点开是 Stand 当时读到的内容 */
export function KnowledgeBasis({ item }: { item: InboxItem }) {
  const [open, setOpen] = useState<KnowledgeRead>()
  const reads = item.knowledge_reads ?? []
  if (!reads.length) {
    // 等你批准的草稿才需要说明没查过；不是交给 Stand 的轮次没有知识工具
    return item.status === "draft" && item.stand_id
      ? <p className="text-xs text-text-muted">没有通过知识工具查阅的记录</p> : null
  }
  return (
    <div className="flex items-start gap-1.5 text-xs text-text-muted">
      <BookOpen className="mt-0.5 size-3 shrink-0" aria-hidden />
      <p className="min-w-0 break-words">
        查过：
        {reads.map((read, index) => (
          <Fragment key={`${read.path}@${read.commit_sha}`}>
            {index > 0 && "、"}
            <button type="button" title={read.path} onClick={() => setOpen(read)} className="cursor-pointer text-primary hover:underline">{docName(read.path)}</button>
            （{whenLabel(read.version_at)} 的版本{read.partial && "，只读了一部分"}）
          </Fragment>
        ))}
      </p>
      {open && <SnapshotDialog read={open} onClose={() => setOpen(undefined)} />}
    </div>
  )
}

function SnapshotDialog({ read, onClose }: { read: KnowledgeRead; onClose: () => void }) {
  return (
    <Dialog open onOpenChange={(open) => !open && onClose()}>
      <DialogContent className="max-w-3xl">
        <DialogHeader>
          <DialogTitle>{docName(read.path)}</DialogTitle>
          <DialogDescription className="text-xs text-text-muted">{read.path} · {whenLabel(read.version_at)} 的版本</DialogDescription>
        </DialogHeader>
        {read.commit_sha ? <Snapshot path={read.path} commit={read.commit_sha} /> : <p className="text-sm text-text-muted">当时没能记下版本，看不到 Stand 读到的内容。</p>}
        <div className="flex justify-end">
          <Link to="/knowledge" search={{ path: read.path }} onClick={onClose} className="text-sm text-primary hover:underline">打开这份文档</Link>
        </div>
      </DialogContent>
    </Dialog>
  )
}

function Snapshot({ path, commit }: { path: string; commit: string }) {
  const snapshot = useKnowledgeSnapshot(path, commit)
  if (snapshot.isLoading) return <p className="text-sm text-text-muted">读取中…</p>
  if (!snapshot.data) return <p role="alert" className="text-sm text-destructive">读取失败：{snapshot.error instanceof Error ? snapshot.error.message : String(snapshot.error)}</p>
  return <>
    {!snapshot.data.current && (
      <p className="rounded-md bg-warning-soft px-3 py-2 text-sm">
        {snapshot.data.exists ? "这份文档后来又改过，下面是 Stand 当时读到的内容。" : "这份文档后来改名、移走或删除了，下面是 Stand 当时读到的内容。"}
      </p>
    )}
    <div className="max-h-[60vh] overflow-y-auto"><KnowledgeMarkdown content={snapshot.data.content || "（空）"} /></div>
  </>
}

/** 判断这一轮的回复草稿是否经过本人手动修改（沿 supersedes_plan_id 链回溯改前原始计划并按 action_id 比对） */
export function editedReplyDiff(item: InboxItem): boolean {
  const current = item.action_plan
  const history = item.action_plan_history
  if (!current || !history?.length || current.continue_turn) return false
  const byPlanID = new Map<string, ActionPlan>()
  for (const entry of history) {
    if (entry.plan?.plan_id && !entry.plan.continue_turn) {
      byPlanID.set(entry.plan.plan_id, entry.plan)
    }
  }
  let original: ActionPlan | undefined
  let cursor: ActionPlan = current
  const visited = new Set<string>(current.plan_id ? [current.plan_id] : [])
  while (cursor.supersedes_plan_id) {
    const prevID = cursor.supersedes_plan_id.trim()
    if (!prevID || visited.has(prevID)) break
    const prev = byPlanID.get(prevID)
    if (!prev) break
    visited.add(prevID)
    original = prev
    cursor = prev
  }
  if (!original) return false
  for (const action of current.actions) {
    if (action.type !== "reply") continue
    const actionID = action.action_id?.trim() ?? ""
    const curText = action.content?.trim() ?? ""
    if (!actionID || !curText) continue
    const prevAction = original.actions.find(
      (candidate) => candidate.type === "reply" && (candidate.action_id?.trim() ?? "") === actionID,
    )
    const origText = prevAction?.content?.trim() ?? ""
    if (origText && origText !== curText) return true
  }
  return false
}

/** 本人修改回复草稿后提供的安静手动入口：点击后由 Stand 基于改稿差异起草知识修改建议，不点击不调用模型 */
export function DistillDraftButton({ item }: { item: InboxItem }) {
  const distill = useDistillDraftToKnowledge()
  const navigate = useNavigate()
  const [queued, setQueued] = useState(false)
  if (!item.stand_id || (item.status !== "draft" && item.status !== "sent") || !editedReplyDiff(item)) {
    return null
  }
  return (
    <div className="flex items-center justify-end">
      <Button
        type="button"
        variant="ghost"
        size="sm"
        className="h-7 gap-1 px-2 text-xs text-text-muted hover:text-text-primary"
        disabled={queued || distill.isPending}
        onClick={() =>
          distill.mutate(
            { item_id: item.id },
            {
              onSuccess: (res) => {
                setQueued(true)
                toast.success("已让 Stand 基于改稿起草知识更新建议，稍后在动态或知识库确认", {
                  duration: 8_000,
                  action: {
                    label: "去查看",
                    onClick: () => {
                      if (res?.stand_id) {
                        void navigate({ to: "/stand-chats/$standId", params: { standId: res.stand_id } })
                      } else {
                        void navigate({ to: "/knowledge", search: {} })
                      }
                    },
                  },
                })
              },
              onError: (error) => errorToast(`未能发起知识更新：${error.message}`),
            },
          )
        }
      >
        <BookPlus className="size-3.5" aria-hidden />
        {queued ? "已交给 Stand 整理" : "同时更新知识"}
      </Button>
    </div>
  )
}

/** 这一轮提的资料修改建议 */
export function RoundProposals({ item }: { item: InboxItem }) {
  if (!item.knowledge_proposals?.length) return null
  return <div className="space-y-2">{item.knowledge_proposals.map((id) => <ProposalCard key={id} id={id} />)}</div>
}

const decided: Record<KnowledgeProposal["status"], string> = { pending: "", applied: "已入库", rejected: "没有采纳" }

/** 一条资料修改建议：看改了什么，入库、拒绝，或者说一句让 Stand 重写 */
export function ProposalCard({ id }: { id: string }) {
  const proposal = useKnowledgeProposal(id)
  const decide = useDecideProposal()
  const instruct = useAddInstruction()
  const [rewriting, setRewriting] = useState(false)
  const [note, setNote] = useState("")
  const [conflict, setConflict] = useState<string>()
  if (proposal.isLoading) return <p className="text-xs text-text-muted">读取修改建议…</p>
  if (!proposal.data) {
    // 版本库里没有这条：数据目录换过或被清理过
    return <p className="text-xs text-text-muted">{proposal.error instanceof ApiError && proposal.error.status === 404 ? "这条修改建议已经不在了" : `读取修改建议失败：${proposal.error?.message}`}</p>
  }
  const { path, create, reason, status, diff, content, item_id } = proposal.data
  const busy = decide.isPending || instruct.isPending
  const canRewrite = Boolean(item_id)

  const approve = () => decide.mutate({ id, decision: "approve" }, {
    onSuccess: (receipt) => changedToast("已入库", receipt),
    onError: (error) => {
      if (error instanceof ApiError && error.status === 409) setConflict(error.message)
      else errorToast(`入库失败：${error.message}`)
    },
  })
  const reject = () => decide.mutate({ id, decision: "reject" }, { onError: (error) => errorToast(`拒绝失败：${error.message}`) })
  // 先把意见交给 Stand，成功了才作废这一条：交办失败时建议还在
  const rewrite = async (text: string) => {
    try {
      await instruct.mutateAsync({ id: item_id!, body: { content: `我没有采纳你对《${docName(path)}》（${path}）的修改建议，请重新读一遍这份资料的最新内容，再提一条新的建议。${text}` } })
      await decide.mutateAsync({ id, decision: "reject" })
      setRewriting(false)
      toast.success("已让 Stand 重写")
    } catch (error) {
      errorToast(`没能让 Stand 重写：${error instanceof Error ? error.message : String(error)}`)
    }
  }

  return (
    <section aria-label={`${create ? "新建" : "修改"}资料：${docName(path)}`} className="space-y-2 rounded-lg border border-border bg-surface px-3 py-2.5 text-sm">
      <header className="flex items-start gap-2">
        <FilePen className="mt-1 size-3.5 shrink-0 text-text-muted" aria-hidden />
        <div className="min-w-0 flex-1">
          <p className="break-words font-medium">{create ? "新建资料" : "修改资料"}：{status !== "rejected" && !(create && status === "pending")
            ? <Link to="/knowledge" search={{ path }} className="text-primary hover:underline">{docName(path)}</Link> : docName(path)}</p>
          <p className="break-words text-xs text-text-muted">{path}</p>
          <p className="break-words text-xs text-text-muted">
            {standOf(proposal.data)}提出 ·{" "}
            {proposal.data.conversation && proposal.data.subscription_id ? (
              <>来自对话 <Link to="/subscriptions/$subscriptionId" params={{ subscriptionId: proposal.data.subscription_id }} className="text-primary hover:underline">{proposal.data.conversation}</Link></>
            ) : (
              <>来自你和它的 <Link to="/stand-chats/$standId" params={{ standId: proposal.data.stand_id }} className="text-primary hover:underline">对话</Link></>
            )}
          </p>
        </div>
        {status !== "pending" && <span className="shrink-0 text-xs text-text-muted">{decided[status]}</span>}
      </header>
      <p className="whitespace-pre-wrap break-words text-text-secondary">{reason}</p>
      {status === "pending"
        ? <VersionBody diff={diff} content={content} startFull={create} />
        : <details className="text-xs text-text-muted"><summary className="cursor-pointer hover:text-text-primary">看内容</summary><div className="mt-2"><VersionBody diff={diff} content={content} startFull={create} /></div></details>}
      {status === "pending" && (conflict ? (
        <div role="alert" className="space-y-2 rounded-md bg-warning-soft px-3 py-2">
          <p>{conflict}，没有入库，文档没有变。</p>
          <div className="flex flex-wrap justify-end gap-1">
            <Button variant="ghost" size="sm" disabled={busy} onClick={reject}>拒绝</Button>
            {canRewrite && <Button size="sm" loading={busy} onClick={() => void rewrite("")}>让 Stand 按最新的重写</Button>}
          </div>
        </div>
      ) : rewriting ? (
        <form className="space-y-2" onSubmit={(event) => { event.preventDefault(); void rewrite(`我的意见：${note.trim()}`) }}>
          <Textarea aria-label="想怎么改" placeholder="想怎么改" rows={2} autoFocus value={note} onChange={(event) => setNote(event.target.value)} />
          <div className="flex justify-end gap-1">
            <Button type="button" variant="ghost" size="sm" onClick={() => setRewriting(false)}>取消</Button>
            <Button type="submit" size="sm" loading={busy} disabled={!note.trim()}>交给 Stand</Button>
          </div>
        </form>
      ) : (
        <div className="flex justify-end gap-1">
          <Button variant="ghost" size="sm" disabled={busy} onClick={reject}>拒绝</Button>
          {canRewrite && <Button variant="ghost" size="sm" disabled={busy} onClick={() => setRewriting(true)}>重写</Button>}
          <Button size="sm" loading={decide.isPending} disabled={busy} onClick={approve}>入库</Button>
        </div>
      ))}
    </section>
  )
}
