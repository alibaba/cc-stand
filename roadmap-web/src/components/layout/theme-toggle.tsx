import { Monitor, Moon, Sun } from "lucide-react"
import { useAppStore } from "@/stores/app-store"
import { cn } from "@/lib/utils"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import type { Theme } from "@/lib/theme"

const OPTIONS: Array<{
  value: Theme
  label: string
  icon: typeof Sun
}> = [
  { value: "light", label: "浅色主题", icon: Sun },
  { value: "system", label: "跟随系统", icon: Monitor },
  { value: "dark", label: "暗色主题", icon: Moon },
]

const THUMB_POSITION: Record<Theme, string> = {
  light: "translate-x-0",
  system: "translate-x-[25px]",
  dark: "translate-x-[50px]",
}

export function ThemeToggle() {
  const theme = useAppStore((s) => s.theme)
  const setTheme = useAppStore((s) => s.setTheme)

  return (
    <div
      role="radiogroup"
      aria-label="主题"
      className="relative mr-1 grid h-7 w-[78px] grid-cols-3 gap-px rounded-md bg-surface-muted p-0.5"
    >
      <span
        aria-hidden
        className={cn(
          "pointer-events-none absolute left-0.5 top-0.5 h-6 w-6 rounded bg-surface shadow-sm transition-transform duration-200",
          THUMB_POSITION[theme],
        )}
      />
      {OPTIONS.map(({ value, label, icon: Icon }) => (
        <Tooltip key={value}>
          <TooltipTrigger asChild>
            <button
              type="button"
              role="radio"
              aria-label={label}
              aria-checked={theme === value}
              onClick={() => setTheme(value)}
              className={cn(
                "relative z-10 inline-flex h-6 w-6 items-center justify-center rounded text-text-muted transition-colors hover:text-text-primary",
                theme === value && "text-primary",
              )}
            >
              <Icon className="h-3.5 w-3.5" aria-hidden />
            </button>
          </TooltipTrigger>
          <TooltipContent>{label}</TooltipContent>
        </Tooltip>
      ))}
    </div>
  )
}
