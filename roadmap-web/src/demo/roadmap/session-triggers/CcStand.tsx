import { forwardRef, type ComponentProps, type ReactNode } from "react"
import { ChevronRight, MessageSquare } from "lucide-react"
import { StandAvatar, standStickerClass } from "@/components/stand-avatar"
import { cn } from "@/lib/utils"
import type { Stand } from "./stands"

// cc-stand 是"把一件事CC 给 Stand"的标志操作。各入口的触发器和执行配置不同，
// 但入口标识、编辑器分段、列表行和执行结果都从这里取，保证一眼能认出来。

export function CcStandMark({ className, label = "CC" }: { className?: string; label?: string }) {
  return (
    <span className={cn("inline-flex items-center gap-1 font-medium text-primary", className)}>
      <StandAvatar character="core" className="size-[1.6em]" />
      {label}
    </span>
  )
}

/** cc-stand 标志按钮：与 Stand 形象同一套贴纸语言，按下时压进阴影。只用于"CC 给 Stand"这个动作。 */
export const CcStandButton = forwardRef<HTMLButtonElement, ComponentProps<"button"> & { mark?: boolean }>(({ className, children, mark = true, ...props }, ref) => (
  <button ref={ref} type="button" {...props} className={cn(
    standStickerClass, "inline-flex h-9 shrink-0 items-center gap-1 rounded-full pr-3 text-sm font-semibold", mark ? "pl-1" : "pl-3.5", className,
  )}>
    {mark && <StandAvatar character="core" className="size-7" />}
    CC
    {children}
  </button>
))
CcStandButton.displayName = "CcStandButton"

/** 「这个对话直接处理」的标识：没有交给 Stand 时，由对话自己按现有方式处理。 */
export function ConversationMark({ className }: { className?: string }) {
  return (
    <span aria-hidden className={cn("grid size-7 shrink-0 place-items-center rounded-full bg-surface-muted text-text-muted ring-1 ring-border/60", className)}>
      <MessageSquare className="size-3.5" />
    </span>
  )
}

/** 全局 Stand 的标识，跟在名字后面。 */
export function GlobalBadge() {
  return <span className="shrink-0 rounded-full bg-primary-soft px-1.5 py-px text-[10px] font-medium leading-4 text-primary">全局</span>
}

export const delegationSteps = ["交给谁", "触发器", "要求", "边界"] as const

export function DelegationSection({ step, number, children }: {
  step: (typeof delegationSteps)[number]
  /** 显示的序号；不填按四段的位置 */
  number?: number
  children: ReactNode
}) {
  return (
    <fieldset className="min-w-0 space-y-2">
      <legend className="mb-2 flex min-h-7 items-center gap-2 text-xs font-semibold text-text-secondary">
        <span aria-hidden className="grid size-4 place-items-center rounded-full bg-primary-soft text-[10px] tabular-nums text-primary">
          {number ?? delegationSteps.indexOf(step) + 1}
        </span>
        {step}
      </legend>
      {children}
    </fieldset>
  )
}

export function StandStack({ stands }: { stands: Pick<Stand, "id" | "name" | "character" | "placeholder">[] }) {
  return (
    <span aria-hidden className="flex shrink-0 -space-x-1">
      {stands.map(stand => <StandAvatar key={stand.id} name={stand.name} character={stand.character} placeholder={stand.placeholder} className="size-9" />)}
    </span>
  )
}

export function delegationStatus(enabled: boolean) {
  return enabled ? "已启用" : "已暂停"
}

export const delegationRowClass =
  "group -mx-2 flex w-[calc(100%+1rem)] min-w-0 items-center gap-3 rounded-md px-2 py-2.5 text-left hover:bg-surface-muted/60"

/** 一条 CC：何时（触发器）为标题，交给谁/在哪里与指令为说明。 */
export function DelegationRow({ leading, trigger, meta, enabled, note, status, className, ...props }: {
  leading: ReactNode
  trigger: string
  meta: string
  enabled: boolean
  note?: string
  status?: string
} & ComponentProps<"button">) {
  return (
    <button type="button" {...props} className={cn(delegationRowClass, className)}>
      <DelegationRowBody leading={leading} trigger={trigger} meta={meta} enabled={enabled} note={note} status={status} />
    </button>
  )
}

export function DelegationRowBody({ leading, trigger, meta, enabled, note, status }: {
  leading: ReactNode
  trigger: string
  meta: string
  enabled: boolean
  /** 状态下方的补充，例如最近触发时间 */
  note?: string
  /** 替换「已启用 / 已暂停」，例如默认 CC显示「默认」 */
  status?: string
}) {
  return (
    <>
      {leading}
      <span className="min-w-0 flex-1">
        <span className="block break-words text-sm font-medium">{trigger}</span>
        <span className="mt-0.5 line-clamp-2 text-xs text-text-muted">{meta}</span>
      </span>
      <span className="flex shrink-0 flex-col items-end gap-0.5 text-xs">
        <span className={enabled ? "text-primary" : "text-text-muted"}>{status ?? delegationStatus(enabled)}</span>
        {note && <span className="text-[11px] text-text-muted">{note}</span>}
      </span>
      <ChevronRight className="size-3.5 shrink-0 text-text-muted/70 group-hover:text-text-primary" aria-hidden />
    </>
  )
}

export function delegationMeta(...parts: (string | undefined)[]) {
  return parts.map(part => part?.split("\n").find(line => line.trim())?.trim()).filter(Boolean).join(" · ")
}

/** Agent 气泡头部的 Stand 署名：主处理 Stand 与协助的 Stand。触发器作为可点击的标识放在署名旁。 */
export function StandSignature({ stands, trigger }: { stands: Pick<Stand, "id" | "name" | "character" | "placeholder">[]; trigger?: string }) {
  const [lead, ...helpers] = stands
  if (!lead) return null
  return (
    <span className="flex min-w-0 items-center gap-1.5 text-xs">
      <span aria-hidden className="flex shrink-0 -space-x-1">
        {stands.map(stand => <StandAvatar key={stand.id} name={stand.name} character={stand.character} placeholder={stand.placeholder} className="size-7" />)}
      </span>
      <span className="text-[13px] font-medium text-text-primary">{lead.name}</span>
      {helpers.length > 0 && <span className="text-text-muted">· {helpers.map(({ name }) => name).join("、")} 协助</span>}
      {trigger && <CcStandMark className="text-[11px]" label={trigger} />}
    </span>
  )
}

/** CC 行左侧：固定宽度放 Stand 头像，保证各行文字对齐。 */
export function DelegationLeading({ stands }: { stands: Pick<Stand, "id" | "name" | "character" | "placeholder">[] }) {
  // 按实际头像数收缩，只有一个 Stand 时不留空
  return <span className="flex shrink-0"><StandStack stands={stands} /></span>
}
