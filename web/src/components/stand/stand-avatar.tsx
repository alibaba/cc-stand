import { ROOT_STAND_ID, standLabel, type StandInfo } from "@/api/stands"
import { cn } from "@/lib/utils"

// 后端没有 Stand 形象数据；头像只按 id 算出固定颜色，显示名称首字，不代表任何设定。
const palette = ["#74c9a0", "#d59a52", "#a1a9cf", "#e08a8a", "#6fb3d2", "#c79ad6", "#9db3ae", "#c9b458"]

function hash(text: string): number {
  let h = 0
  for (const ch of text) h = (h * 31 + ch.codePointAt(0)!) >>> 0
  return h
}

export function StandAvatar({
  stand,
  size = "md",
  className,
}: {
  stand: Pick<StandInfo, "id" | "name">
  size?: "sm" | "md" | "lg"
  className?: string
}) {
  const label = standLabel(stand)
  const color = stand.id === ROOT_STAND_ID ? "#8a8f98" : palette[hash(stand.id) % palette.length]
  return (
    <span
      aria-hidden
      className={cn(
        "grid shrink-0 place-items-center rounded-md border border-border bg-surface font-semibold text-text-primary",
        size === "sm" && "size-6 text-xs",
        size === "md" && "size-8 text-sm",
        size === "lg" && "size-11 text-lg",
        className,
      )}
      style={{ boxShadow: `2px 2px 0 ${color}` }}
    >
      {Array.from(label)[0]?.toUpperCase()}
    </span>
  )
}
