import * as React from "react"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import { cn } from "@/lib/utils"

// 订阅标题在多处被单行 truncate，群名常很长。这里统一渲染：始终包一层
// Radix Tooltip，hover 显示完整名称。是否真的溢出由容器宽度和 CSS
// truncate 决定，不能用名称字符数提前判断——容器很窄时短名称也会被截断。
// TooltipProvider 已在 root.tsx 全局挂载。

type AsTag = "p" | "span" | "h1" | "h2" | "h3" | "div"

export interface SubscriptionNameProps
  extends React.HTMLAttributes<HTMLElement> {
  name: string
  as?: AsTag
  // TooltipContent 的额外 className，用于控制最大宽度等
  tooltipContentClassName?: string
}

export function SubscriptionName({
  name,
  as = "span",
  className,
  tooltipContentClassName,
  ...rest
}: SubscriptionNameProps) {
  return (
    <Tooltip>
      <TooltipTrigger asChild>
        {/* Radix asChild 会合并 ref/props到这个元素 */}
        {React.createElement(as, {
          className: cn("truncate", className),
          ...rest,
        }, name)}
      </TooltipTrigger>
      <TooltipContent side="top" className={cn("max-w-xs", tooltipContentClassName)}>
        {name}
      </TooltipContent>
    </Tooltip>
  )
}
