import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import { cn } from "@/lib/utils"

interface SegmentedProps<T extends string> {
  value: T
  options: { value: T; label: string; description?: string }[]
  onChange: (value: T) => void
  disabled?: boolean
  "aria-label"?: string
  className?: string
}

/** Segmented control for compact option switching. */
export function Segmented<T extends string>({
  value,
  options,
  onChange,
  disabled,
  className,
  ...rest
}: SegmentedProps<T>) {
  const renderOption = (opt: { value: T; label: string; description?: string }) => {
    const active = opt.value === value
    const button = (
      <button
        key={opt.value}
        type="button"
        role="radio"
        aria-checked={active}
        disabled={disabled}
        onClick={() => onChange(opt.value)}
        className={cn(
          "h-7 cursor-pointer rounded-[5px] px-1 text-xs font-medium transition-colors duration-150 disabled:cursor-not-allowed disabled:opacity-50",
          active
            ? "bg-surface text-text-primary shadow-sm ring-1 ring-border"
            : "text-text-muted hover:text-text-primary",
        )}
      >
        {opt.label}
      </button>
    )

    if (!opt.description) return button

    return (
      <Tooltip key={opt.value}>
        <TooltipTrigger asChild>{button}</TooltipTrigger>
        <TooltipContent side="top" className="max-w-xs">
          {opt.description}
        </TooltipContent>
      </Tooltip>
    )
  }

  return (
    <div
      role="radiogroup"
      aria-label={rest["aria-label"]}
      className={cn(
        "grid w-full grid-flow-col auto-cols-fr gap-0.5 rounded-md bg-surface-muted p-0.5",
        className,
      )}
    >
      {options.map(renderOption)}
    </div>
  )
}
