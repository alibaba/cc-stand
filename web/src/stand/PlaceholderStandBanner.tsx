import { useId, useState } from "react"
import { Link } from "@tanstack/react-router"
import { ChevronRight } from "lucide-react"
import { cn } from "@/lib/utils"
import { StandAvatar, StandCharacterPicker, type StandCharacter } from "@/components/stand-avatar"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { NewStandDialog } from "./NewStandDialog"
import { isNamedStand, nextStandCharacter, type Stand } from "./stands"
import { useReassign } from "./ReassignDialog"
import { useConversationStand, usePatchStand, useStands } from "./api"

// 本对话的 Stand 还没名字时的身份区：出现在对话的 CC 面板顶部和它自己的页面顶部。
// 起名字 → 转为正式 Stand（记忆保留）；绑定已有 Stand → 对话换人处理，它隐藏、记忆保留，解除绑定即可回来。
export function PlaceholderStandBanner({ stand, compact = false, onOpenConfig, focusId }: {
  stand: Stand
  /** 在 CC 面板里：紧凑展示，点身份打开它的配置 */
  compact?: boolean
  onOpenConfig?: () => void
  /** 从配置回到列表时，面板按这个标记把焦点还给身份按钮 */
  focusId?: string
}) {
  const id = useId()
  const stands = useStands()
  const patchStand = usePatchStand()
  const { takeover } = useConversationStand(stand.conversationId ?? "")
  const { reassign, dialog } = useReassign(stand.conversationId ?? "")
  const [mode, setMode] = useState<"idle" | "name" | "bind">("idle")
  // 起名时默认沿用它现在的形象
  const [form, setForm] = useState<{ name: string; character: StandCharacter }>(() => ({ name: "", character: stand.character ?? nextStandCharacter(stands) }))
  const candidates = stands.filter(item => item.global || isNamedStand(item))
  // 关掉「启用」后仍留在面板上，显示为已停用
  const disabled = takeover?.enabled === false
  const boundId = takeover && takeover.standIds[0] !== stand.id ? takeover.standIds[0] : undefined
  const bound = stands.find(item => item.id === boundId)
  const bind = (standId: string) => {
    if (takeover && stand.conversationId) void reassign({ ...takeover, standIds: [standId] })
    setMode("idle")
  }

  return (
    <section aria-label="本对话的 Stand" className={compact ? "space-y-3 rounded-lg bg-surface-muted/50 p-3" : "mb-7 space-y-4 rounded-xl bg-surface-muted/50 p-4"}>
      <div className="flex flex-wrap items-center gap-3">
        {compact ? (
          <button type="button" data-rule-focus={focusId} onClick={onOpenConfig} aria-label={`配置${stand.name}`}
            className="flex min-w-0 flex-1 items-center gap-2.5 rounded-md text-left hover:opacity-80">
            <StandAvatar name={stand.name} character={stand.character} placeholder className="size-10" />
            <span className="min-w-0 flex-1">
              <span className={cn("block truncate text-sm font-medium", disabled && "text-text-muted")}>{stand.name}</span>
              {bound ? <span className="block truncate text-xs text-text-muted">已交给 {bound.name}</span>
                : disabled && <span className="block truncate text-xs text-text-muted">已停用</span>}
            </span>
            <ChevronRight className="size-3.5 shrink-0 text-text-muted/70" aria-hidden />
          </button>
        ) : <>
          <StandAvatar name={stand.name} character={stand.character} placeholder className="size-12" />
          <div className="min-w-0 flex-1">
            <p className="text-sm font-medium">{stand.name}<span className="ml-2 text-xs font-normal text-text-muted">还没有名字</span></p>
            {bound && <p className="mt-0.5 text-xs text-text-muted">已交给 {bound.name}</p>}
          </div>
        </>}
        {mode === "idle" && (compact ? (
          // 面板里不常用，用文字链接，不占最显眼的位置
          <div className="flex w-full gap-4 pl-[3.125rem] text-xs">
            <button type="button" className="text-primary hover:underline" onClick={() => setMode("name")}>起名字</button>
            <button type="button" className="text-text-secondary hover:text-primary hover:underline" onClick={() => setMode("bind")}>绑定已有 Stand</button>
            <Link to="/stands/$standId" params={{ standId: stand.id }} className="text-text-secondary hover:text-primary hover:underline">记忆与配置</Link>
          </div>
        ) : (
          <div className="flex gap-2">
            <Button variant="secondary" size="sm" onClick={() => setMode("name")}>起名字</Button>
            <Button variant="ghost" size="sm" onClick={() => setMode("bind")}>绑定已有 Stand</Button>
            {/* 已经交给别的 Stand：在它自己的页面上也能要回来 */}
            {bound && <Button variant="ghost" size="sm" onClick={() => bind(stand.id)}>解除绑定</Button>}
          </div>
        ))}
      </div>
      {mode === "name" && (
        <form aria-label="给它起名字" className="max-w-md space-y-4" onSubmit={(event) => {
          event.preventDefault()
          if (!form.name.trim()) return
          patchStand({ standId: stand.id, name: form.name.trim(), character: form.character }, { onSuccess: () => setMode("idle") })
        }}>
          <label className="block space-y-1 text-sm">
            <span>名称</span>
            <Input value={form.name} maxLength={40} required placeholder="例如：评审对接 Stand" onChange={(event) => setForm({ ...form, name: event.target.value })} />
          </label>
          <StandCharacterPicker name={`${id}-character`} value={form.character} onChange={(character) => setForm({ ...form, character })} />
          <div className="flex justify-end gap-2">
            <Button variant="ghost" size="sm" onClick={() => setMode("idle")}>取消</Button>
            <Button size="sm" type="submit" disabled={!form.name.trim()}>起名字</Button>
          </div>
        </form>
      )}
      {mode === "bind" && stand.conversationId && (
        <div role="radiogroup" aria-label="绑定已有 Stand" className="max-w-md space-y-0.5">
          {candidates.map(candidate => (
            <label key={candidate.id} className="flex min-h-10 cursor-pointer items-center gap-2 rounded-md px-1 hover:bg-surface-muted">
              <StandAvatar name={candidate.name} character={candidate.character} className="size-8" />
              <span className="min-w-0 flex-1 truncate text-sm">{candidate.name}</span>
              <input type="radio" name={`${id}-bind`} className="size-4 accent-primary" checked={boundId === candidate.id}
                onChange={() => bind(candidate.id)} />
            </label>
          ))}
          <div className="flex items-center justify-between">
            {/* 没有合适的就新建一个，建好直接绑上 */}
            <NewStandDialog triggerLabel="新建 Stand" onCreated={bind} />
            <Button variant="ghost" size="sm" onClick={() => setMode("idle")}>取消</Button>
          </div>
        </div>
      )}
      {dialog}
    </section>
  )
}
