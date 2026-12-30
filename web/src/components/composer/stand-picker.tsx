import { useState } from "react"
import { useConversationCC, useStands } from "@/api/stands"
import type { ConsoleTarget } from "@/api/queries"
import { StandAvatar, type StandCharacter } from "@/components/stand-avatar"

export type Recipient = { label: string; target: ConsoleTarget }

export function StandPicker({ subscriptionId, choose }: {
  subscriptionId: string
  choose: (recipient: Recipient) => void
}) {
  const cc = useConversationCC(subscriptionId)
  const list = useStands()
  const [selected, setSelected] = useState("")
  const rules = cc.takeover ? [cc.takeover, ...cc.stacked] : cc.stacked
  const groups = new Map<string, typeof rules>()
  for (const rule of rules) {
    if (rule.source.ref !== subscriptionId) continue
    const group = groups.get(rule.stand_id) ?? []
    group.push(rule)
    groups.set(rule.stand_id, group)
  }
  const status = cc.isError || list.isError ? "关联加载失败，请重新打开" :
    cc.isLoading || list.isLoading ? "正在加载…" : !groups.size ? "当前对话还没有关联 Stand" : ""
  return (
    <div role="group" data-stand-picker aria-label="选择关联 Stand" onMouseDown={e => e.preventDefault()} className="absolute bottom-full left-0 z-20 mb-2 max-h-64 w-80 max-w-full overflow-auto rounded-xl border border-border bg-surface p-1.5 shadow-lg">
      {status ? <p className="p-2 text-xs text-text-muted">{status}</p> : <>
        {selected && <button type="button" className="p-2 text-xs text-primary" onClick={() => setSelected("")}>‹ 返回关联 Stand</button>}
        {Array.from(groups, ([id, group]) => {
          if (selected && selected !== id) return null
          const stand = list.stands.find(s => s.id === id)
          const baseName = id === "root" ? "全局 Stand" : stand?.placeholder ? "等你命名的 Stand" : stand?.name || id
          const duplicate = stand && list.stands.some(s => s.id !== id && groups.has(s.id) && s.name === stand.name)
          const name = duplicate ? baseName + " · " + id : baseName
          const expand = !selected && group.length > 1
          group.sort((a, b) => Number(!!b.active_task) - Number(!!a.active_task))
          return (expand ? group.slice(0, 1) : group).map(rule => {
            const reason = rule.state === "paused" ? "已暂停" : !stand || rule.unavailable ? "关联失效" : !rule.binding_version ? "请更新服务" : ""
            const task = rule.active_task
            const detail = expand ? group.length + " 条 CC ›" : [reason, rule.takeover ? "对话 Stand" : "CC", rule.folder, rule.prompt, selected && rule.id].filter(Boolean).join(" · ")
            const label = [name, selected && (rule.folder || rule.id), task?.summary].filter(Boolean).join(" · ")
            return (
              <button key={rule.id} type="button" disabled={!expand && !!reason} title={detail + " · " + id}
                className="flex w-full items-center gap-2 rounded-lg p-2 text-left text-sm hover:bg-surface-muted disabled:opacity-50"
                onClick={() => {
                  if (expand) setSelected(id)
                  else if (rule.binding_version) choose({ label, target: { cc_id: rule.id, stand_id: id, binding_version: rule.binding_version, ...(task && { task_id: task.id }) } })
                }}>
                <StandAvatar name={name} character={stand?.character as StandCharacter} placeholder={stand?.placeholder} />
                <span className="min-w-0"><span className="block truncate">{name}</span>
                  {task && !expand && <span className="block truncate text-xs text-primary" title={task.summary}>处理中 · {task.summary || "当前任务"}</span>}
                  <span className="block truncate text-xs text-text-muted">{detail}</span></span>
              </button>
            )
          })
        })}
      </>}
    </div>
  )
}
