import { useId } from "react"
import { SEND_POLICY_FILTERS, type SendPolicyFilter as Policy } from "@/lib/labels"
import { cn } from "@/lib/utils"

interface SendPolicyFilterProps {
  value: Policy
  onChange: (value: Policy) => void
  counts?: Record<string, number>
  disabled?: boolean
}

/** 原生 radio 保留方向键操作。 */
export function SendPolicyFilter({ value, onChange, counts, disabled }: SendPolicyFilterProps) {
  const id = useId()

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
