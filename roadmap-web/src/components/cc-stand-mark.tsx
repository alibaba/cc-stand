import { useId } from "react"
import { cn } from "@/lib/utils"

// cc-stand 标志（新版）：Core 的「C 形对话气泡」，一条细线勾出 C 的内外轮廓和左下角小尾巴，
// C 的里面透出背景（和设计稿一样，开口处不封口）；浅色主题奶白身体 + 橙、青两层薄阴影；深色主题只留浅色线稿和彩色描边阴影，带一点微光。
// 不带方块和边框。只用于左上角（和侧栏版导航顶部）；Stand 形象仍是 stand-avatar.tsx 那一套。

// 圆心 (20,19.5)；环外半径 15、内半径 9；右侧开口在 ±40°；两端圆头
const ring = "M31.49 9.86 A15 15 0 1 0 31.49 29.14 A3 3 0 0 0 26.89 25.29 A9 9 0 1 1 26.89 13.71 A3 3 0 0 0 31.49 9.86 Z"
const tail = "M14 29.9 L5.9 33.6 L9.1 24.6 Z"
const shadows = [
  { color: "#7fb3a3", offset: 2.2 },
  { color: "#d9a25f", offset: 1.2 },
]

export function CcStandMark({ className }: { className?: string }) {
  // 一页里可能有好几个（左上角、浮标），遮罩 id 各用各的
  const mask = `cc-stand-mark-shadow-${useId()}`
  return (
    <svg aria-hidden viewBox="0 0 40 40" className={cn("inline-block size-8 shrink-0 select-none dark:drop-shadow-[0_0_1.5px_rgba(170,225,205,0.55)]", className)}>
      <g transform="translate(1.8 0.6)">
        {/* 阴影只露在气泡外面，不从 C 的里面透出来 */}
        <defs>
          <mask id={mask} maskUnits="userSpaceOnUse" x="-4" y="-4" width="48" height="48">
            <rect x="-4" y="-4" width="48" height="48" fill="white" />
            <circle cx="20" cy="19.5" r="9" fill="black" />
          </mask>
        </defs>
        {/* 阴影：浅色主题是实心薄片，深色主题是彩色描边 */}
        <g mask={`url(#${mask})`}>
        {shadows.map(({ color, offset }) => (
          <g key={color} transform={`translate(${-offset} ${offset})`}>
            <g className="dark:hidden" fill={color}>
              <path d={ring} /><path d={tail} />
            </g>
            <g className="hidden dark:inline" fill="none" stroke={color} strokeWidth="1.4" strokeLinejoin="round">
              <path d={ring} /><path d={tail} />
            </g>
          </g>
        ))}
        </g>
        {/* 轮廓：先描一圈，再用身体颜色盖住里面，尾巴和 C 的接缝就消失了 */}
        <g className="stroke-[#1f3b3a] dark:stroke-[#cfe8de]" fill="none" strokeWidth="2.6" strokeLinejoin="round">
          <path d={ring} /><path d={tail} />
        </g>
        <g className="fill-[#fbfaf6] dark:fill-[#1b2c2b]">
          <path d={ring} /><path d={tail} />
        </g>
        <g className="fill-[#1f3b3a] dark:fill-[#cfe8de]">
          <circle cx="17.5" cy="19.6" r="1.35" /><circle cx="22.5" cy="19.6" r="1.35" />
        </g>
      </g>
    </svg>
  )
}
