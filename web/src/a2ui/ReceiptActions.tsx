import { useState } from "react"
import { useQueryClient } from "@tanstack/react-query"
import { Copy, Forward, Plus } from "lucide-react"
import { api } from "@/api/client"
import { useSubscriptions } from "@/api/queries"
import { useStands } from "@/stand/api"
import { Button } from "@/components/ui/button"
import { CopyableError } from "@/components/ui/copyable-error"
import { Input, Textarea } from "@/components/ui/input"
import { Dialog, DialogContent, DialogDescription, DialogTitle, DialogTrigger } from "@/components/ui/dialog"
import { formControlClass } from "@/components/ui/styles"
import { copyToClipboard } from "@/lib/clipboard"
import { invitationText, ShareSurface } from "./ShareSurface"

export function ReceiptActions({ invite }: { invite: URL }) {
  const [note, setNote] = useState("")
  const [created, setCreated] = useState<string>()
  const text = invitationText(note, invite.href)
  return <div className="flex flex-wrap items-center justify-end gap-2">
    <Dialog>
      <DialogTrigger asChild>
        <Button size="sm" variant="secondary"><Forward size={14} />转发这张表</Button>
      </DialogTrigger>
      <DialogContent className="w-[calc(100vw-2rem)] gap-3 overflow-y-auto">
        <DialogTitle>转发这张表</DialogTitle>
        <DialogDescription>收件人需能连接 {invite.host}。持有链接的人都能参与，答卷仍交给原分享人。原邀请撤销后，转发的链接也会失效。</DialogDescription>
        <Input aria-label="转发说明" value={note} placeholder="附一句说明（可选）" onChange={e => setNote(e.target.value)} />
        <p className="rounded-lg bg-surface-muted p-3 text-sm whitespace-pre-wrap [overflow-wrap:anywhere]">{text}</p>
        <Button className="self-end" onClick={() => void copyToClipboard(text)}><Copy size={14} />复制邀请</Button>
      </DialogContent>
    </Dialog>
    {created ? <>
      <span role="status" className="text-xs text-text-muted">新表已建在本机</span>
      <ShareSurface instanceID={created} initiallyOpen />
    </> : <Dialog>
      <DialogTrigger asChild>
        <Button size="sm" variant="secondary"><Plus size={14} />我也发起一个</Button>
      </DialogTrigger>
      <DialogContent className="w-[calc(100vw-2rem)] gap-3 overflow-y-auto">
        <DialogTitle>发起新的排期</DialogTitle>
        <DialogDescription>从空表开始。你选择的对话负责接收答卷。确认预览后才能分享。</DialogDescription>
        <Schedule onCreated={setCreated} />
      </DialogContent>
    </Dialog>}
  </div>
}

// 只从本机选择对话和填写题目。原邀请和来客题面都不进入创建请求。
function Schedule({ onCreated }: { onCreated: (id: string) => void }) {
  const stands = useStands()
  const subscriptions = useSubscriptions()
  const client = useQueryClient()
  const [target, setTarget] = useState("")
  const [summary, setSummary] = useState("")
  const [choices, setChoices] = useState("")
  const [busy, setBusy] = useState(false)
  const [problem, setProblem] = useState("")
  const options = [...new Set(choices.split("\n").map(line => line.trim()).filter(Boolean))]
  const [operation_id] = useState(() => crypto.getRandomValues(new Uint32Array(4)).join("-"))
  async function create() {
    setBusy(true)
    setProblem("")
    const index = target.indexOf(":")
    try {
      const { instance_id } = await api.post<{ instance_id: string }>("/api/ui/emit", {
        operation_id, [target.slice(0, index)]: target.slice(index + 1), summary: summary.trim(), submit_actions: ["confirm"],
        message: { version: "1.0", createSurface: {
          surfaceId: "schedule-" + operation_id, catalogId: "cc-stand", sendDataModel: true, dataModel: { days: [] },
          components: [
            { id: "root", component: "Column", children: ["days", "confirm"] },
            { id: "days", component: "ChoicePicker", label: "哪些时间方便？", variant: "multipleSelection",
              value: { "@path": "/days" }, options: options.map((label, i) => ({ label, value: String(i) })) },
            { id: "confirm", component: "Button", variant: "primary", child: "caption", action: { event: { name: "confirm" } } },
            { id: "caption", component: "Text", text: "提交" },
          ],
        } },
      })
      void client.invalidateQueries({ queryKey: ["ui-surfaces"] })
      onCreated(instance_id)
    } catch (error) {
      setProblem(error instanceof Error ? error.message : "未能创建排期，请重试")
      setBusy(false)
    }
  }
  return <form className="grid gap-3 text-sm" onSubmit={e => { e.preventDefault(); void create() }}>
    <label className="grid min-w-0 gap-1.5">接收答卷的对话
      <select className={formControlClass + " min-w-0"} value={target} onChange={e => setTarget(e.target.value)} required>
        <option value="">选择 Stand 或订阅</option>
        <optgroup label="Stand">{stands.filter(stand => !stand.placeholder).map(stand =>
          <option key={stand.id} value={"stand_id:" + stand.id}>{stand.name}</option>)}</optgroup>
        <optgroup label="订阅">{subscriptions.data?.filter(sub => sub.enabled !== false).map(sub =>
          <option key={sub.id} value={"subscription_id:" + sub.id}>{sub.name || sub.id}</option>)}</optgroup>
      </select>
    </label>
    <label className="grid gap-1.5">排期主题
      <Input placeholder="例如，读书会排期" value={summary} onChange={e => setSummary(e.target.value)} required />
    </label>
    <label className="grid gap-1.5">时间选项
      <Textarea placeholder="每行一个，至少两个选项" value={choices} onChange={e => setChoices(e.target.value)} required rows={4} />
    </label>
    {problem && <CopyableError copyText={problem} className="text-xs text-destructive" />}
    <Button type="submit" loading={busy} disabled={!target || !summary.trim() || options.length < 2}>创建并预览</Button>
  </form>
}
