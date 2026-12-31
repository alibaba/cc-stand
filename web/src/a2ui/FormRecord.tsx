import { useEffect, useState } from "react"
import { CheckCircle2, FilePenLine } from "lucide-react"
import { Button } from "@/components/ui/button"
import { describeForm, type DraftState, type Submission, type SurfaceSnapshot } from "./form"

function Answers({ fields }: { fields: { label: string; answer: string }[] }) {
  return <dl className="divide-y divide-border text-sm">
    {fields.map(({ label, answer }, index) => (
      <div key={index} className="grid gap-1 py-2 first:pt-0 last:pb-0 sm:grid-cols-[minmax(0,1fr)_minmax(0,2fr)] sm:gap-3">
        <dt className="break-words text-text-secondary">{label}</dt>
        <dd className="whitespace-pre-wrap break-words font-medium text-text-primary">{answer}</dd>
      </div>
    ))}
  </dl>
}

export function DraftBar({ draft, clear, disabled }: { draft: DraftState; clear: () => void; disabled: boolean }) {
  return <div className="mt-2 text-xs text-text-muted">
    <div className="flex min-h-7 flex-wrap items-center gap-1.5">
      <FilePenLine className="size-3.5" aria-hidden />
      <span role="status" className="min-w-0 flex-1">{draft.hint}</span>
      {draft.canClear && <Button size="sm" variant="ghost" disabled={disabled} onClick={clear}>清除草稿</Button>}
    </div>
    {draft.previous && <details className="mt-1 rounded-lg bg-surface-muted p-2.5">
      <summary className="cursor-pointer text-text-secondary">查看旧版草稿</summary>
      <div className="mt-3"><Answers fields={draft.previous} /></div>
    </details>}
  </div>
}

export function FormRecord({ snapshot, submission, draftKey }: {
  snapshot: SurfaceSnapshot
  submission: Submission
  draftKey: string
}) {
  const [clearFailed, setClearFailed] = useState(false)
  useEffect(() => {
    try {
      localStorage.removeItem(draftKey)
    } catch {
      setClearFailed(true)
    }
  }, [draftKey])
  const { fields, texts, actions } = describeForm(submission.messages)
  const matches = actions.filter(({ id, name }) => name === submission.action &&
    (!submission.source_component_id || id === submission.source_component_id))
  const action = matches.length === 1 ? matches[0].label : ""
  const labels = new Set(fields.map(field => field.label))
  const prompts = [...texts].filter(([, value]) => value && value !== submission.summary && !labels.has(value))
  const summary = snapshot.summary !== submission.summary ? snapshot.summary : ""
  // 同版公共模型没有个人回答，不能把两份模型里的预览差异当成处理结果。
  const updates = snapshot.version > submission.version
    ? [...describeForm(snapshot.messages).texts].filter(([key, value]) => value && value !== summary && value !== texts.get(key))
    : []
  return <div className="space-y-3 break-words text-sm">
    <section aria-label="我的提交" className="space-y-3 rounded-lg bg-surface-muted/60 p-3">
      <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
        <span role="status" className="inline-flex items-center gap-1 rounded-md bg-primary-soft px-2 py-1 text-xs font-medium text-primary">
          <CheckCircle2 className="size-3.5" aria-hidden />已提交
        </span>
        {action && !/^(已提交|提交|确认提交|确认|submit|confirm)$/i.test(action.trim()) &&
          <span className="font-medium">{action}</span>}
        <time className="ml-auto text-xs text-text-muted" dateTime={submission.submitted_at}>
          {new Date(submission.submitted_at).toLocaleString("zh-CN", { hour12: false })}
        </time>
      </div>
      {prompts.map(([key, value]) => <p className="whitespace-pre-wrap" key={key}>{value}</p>)}
      {fields.length > 0 && <Answers fields={fields} />}
    </section>
    {(summary || updates.length > 0) && <section aria-label="最新进展" className="space-y-1 border-l-2 border-primary/40 pl-3">
      <h4 className="text-xs font-medium text-text-muted">最新进展</h4>
      {summary && <p className="whitespace-pre-wrap">{summary}</p>}
      {updates.map(([key, value]) => <p className="whitespace-pre-wrap" key={key}>{value}</p>)}
    </section>}
    {clearFailed && <p role="alert" className="text-xs text-destructive">未能清除本地草稿，请检查浏览器存储权限。</p>}
  </div>
}
