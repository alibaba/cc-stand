import { useState } from "react"
import { missionsStoppedBy } from "@/api/missions"
import type { CCRule } from "@/api/stands"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogTitle } from "@/components/ui/dialog"
import { errorToast } from "@/lib/error-toast"
import { missionStatusLabel } from "@/lib/mission"
import type { MissionRecord } from "@/types/api"
import { useReassignCcRule, useStands } from "./api"
import type { ConversationTrigger } from "./stands"

type SaveOptions = { onSuccess?: (saved: CCRule) => void }
type Asking = { rule: ConversationTrigger; records: MissionRecord[]; options?: SaveOptions }

/** 给一条 CC 换 Stand。它名下的事项会因此停住时先列出来，本人可以勾「接着跟」；默认都不勾，换完先停。 */
export function useReassign(subscriptionId: string) {
  const save = useReassignCcRule()
  const [asking, setAsking] = useState<Asking | null>(null)
  const reassign = async (rule: ConversationTrigger, options?: SaveOptions) => {
    let records: MissionRecord[] = []
    try {
      records = await missionsStoppedBy(subscriptionId, rule.id, rule.standIds[0])
    } catch {
      // 停住是安全的一边：查不到也照换，只是没法顺手确认
      errorToast("没能查到这条 CC 名下的事项。换了之后它们会先停住，在动态里等你确认")
    }
    if (records.length) setAsking({ rule, records, options })
    else save({ subscriptionId, rule, picked: [] }, options)
  }
  const confirm = ({ rule, options }: Asking, picked: MissionRecord[]) => {
    setAsking(null)
    save({ subscriptionId, rule, picked }, options)
  }
  return { reassign, dialog: asking && <ReassignDialog asking={asking} onCancel={() => setAsking(null)} onConfirm={picked => confirm(asking, picked)} /> }
}

function ReassignDialog({ asking: { rule, records }, onCancel, onConfirm }: { asking: Asking; onCancel: () => void; onConfirm: (picked: MissionRecord[]) => void }) {
  const [picked, setPicked] = useState<string[]>([])
  const name = useStands().find(stand => stand.id === rule.standIds[0])?.name ?? "新的 Stand"
  return (
    <Dialog open onOpenChange={open => { if (!open) onCancel() }}>
      <DialogContent className="max-w-md gap-4">
        <DialogTitle>换给 {name}</DialogTitle>
        <DialogDescription>
          这条 CC 还有 {records.length} 件没结束的事。换了之后它们会先停住：{name} 只能看，等你确认了才接着跟。勾上的，换好就由它接着跟。
        </DialogDescription>
        <ul aria-label="受影响的事项" className="min-h-0 space-y-1 overflow-y-auto">
          {records.map(record => (
            <li key={record.id}>
              <label className="flex cursor-pointer items-start gap-2.5 rounded-md px-1 py-1.5 text-sm hover:bg-surface-muted">
                <input type="checkbox" className="mt-0.5 size-4 shrink-0 accent-primary" aria-label={`由 ${name} 接着跟：${record.goal}`} checked={picked.includes(record.id)}
                  onChange={event => setPicked(event.target.checked ? [...picked, record.id] : picked.filter(id => id !== record.id))} />
                <span className="min-w-0 flex-1">
                  <span className="block break-words">{record.goal}</span>
                  <span className="block text-xs text-text-muted">{missionStatusLabel[record.work?.status ?? "following"]}{record.follow ? " · 长期跟进" : ""}</span>
                </span>
              </label>
            </li>
          ))}
        </ul>
        <div className="flex justify-end gap-2">
          <Button variant="ghost" onClick={onCancel}>取消</Button>
          <Button onClick={() => onConfirm(records.filter(record => picked.includes(record.id)))}>换给它</Button>
        </div>
      </DialogContent>
    </Dialog>
  )
}
