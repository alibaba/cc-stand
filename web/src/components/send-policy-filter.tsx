import { useId } from "react"
import { ChevronDown } from "lucide-react"
import { SEND_POLICY_FILTERS, type SendPolicyFilter as Policy } from "@/lib/labels"
import { cn } from "@/lib/utils"

interface SendPolicyFilterProps {
  value: Policy
  onChange: (value: Policy) => void
  counts?: Record<string, number>
  compact?: boolean
  disabled?: boolean
}

/** 原生 radio 保留方向键操作；两种展示共用策略文案与筛选状态。 */
export function SendPolicyFilter({ value, onChange, counts, compact, disabled }: SendPolicyFilterProps) {
  const id = useId()

  if (compact) {
    return (
      <label className="relative flex h-9 items-center gap-2 rounded-md border border-border bg-surface px-2.5 text-xs text-text-muted">
        <span className="shrink-0">发送策略</span>
        <select
          aria-label="发送策略筛选"
          value={value}
          onChange={(event) => onChange(event.target.value as Policy)}
          disabled={disabled}
          className="h-full min-w-0 flex-1 appearance-none bg-transparent pr-4 text-text-primary disabled:cursor-not-allowed disabled:opacity-50"
        >
          {SEND_POLICY_FILTERS.map(({ key, label }) => (
            <option key={key} value={key}>{key === "all" ? "全部策略" : label}</option>
          ))}
        </select>
        <ChevronDown className="pointer-events-none absolute right-2.5 h-3.5 w-3.5" aria-hidden />
      </label>
    )
  }

  return (
    <fieldset
      role="radiogroup"
      aria-label="发送策略筛选"
      disabled={disabled}
      className="grid min-w-0 grid-cols-4 gap-1 rounded-lg bg-surface-muted/70 p-1 sm:max-w-lg"
    >
      {SEND_POLICY_FILTERS.map(({ key, label, description }) => {
        const count = counts?.[key] ?? 0
        return (
          <label key={key} className="relative min-w-0" title={description}>
            <input
              type="radio"
              name={id}
              value={key}
              checked={value === key}
              onChange={() => onChange(key)}
              className="peer sr-only"
            />
            <span className={cn(
              "flex min-h-11 cursor-pointer items-center justify-center gap-1 whitespace-nowrap rounded-md px-1 text-xs font-medium text-text-muted sm:min-h-9 sm:gap-1.5 sm:px-3",
              "hover:bg-surface/70 hover:text-text-primary active:bg-surface",
              "peer-checked:bg-surface peer-checked:text-primary peer-checked:shadow-sm peer-checked:ring-1 peer-checked:ring-border",
              "peer-focus-visible:outline-2 peer-focus-visible:outline-offset-2 peer-focus-visible:outline-primary",
              "peer-disabled:cursor-not-allowed peer-disabled:opacity-50",
            )}>
              {key === "all" ? "全部策略" : label}
              {count > 0 && <span className="text-[11px] font-normal tabular-nums">{count}</span>}
            </span>
          </label>
        )
      })}
    </fieldset>
  )
}
