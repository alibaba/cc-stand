import type { ReactNode } from "react"
import { cn } from "@/lib/utils"

// Stand 角色：白底描边的几何身体 + 彩色偏移阴影 + 一张小脸，按设计稿还原比例、圆角与五官位置。
// 形状与颜色区分 Stand，脸部区分性格。core（核心，设计稿称 Core Twin）只作 cc-stand 品牌标识，不供 Stand 选用。

export type StandCharacter = "core" | "coding" | "search" | "memory" | "office" | "creative" | "data" | "security"

/** 圆角多边形：填充、描边与阴影共用同一路径，角都是圆的。 */
function roundedPolygon(points: [number, number][], radius: number) {
  const fixed = (value: number) => value.toFixed(2)
  return points.map((point, index) => {
    const previous = points[(index + points.length - 1) % points.length]
    const next = points[(index + 1) % points.length]
    const toward = (target: [number, number]) => {
      const dx = target[0] - point[0]
      const dy = target[1] - point[1]
      const length = Math.hypot(dx, dy)
      return [point[0] + dx / length * radius, point[1] + dy / length * radius]
    }
    const [ax, ay] = toward(previous)
    const [bx, by] = toward(next)
    return `${index ? "L" : "M"}${fixed(ax)} ${fixed(ay)} Q${fixed(point[0])} ${fixed(point[1])} ${fixed(bx)} ${fixed(by)}`
  }).join(" ") + "Z"
}

function scallop(cx: number, cy: number, radius: number, bumps: number) {
  const point = (index: number) => {
    const angle = (index / bumps) * Math.PI * 2 - Math.PI / 2
    return `${(cx + radius * Math.cos(angle)).toFixed(2)} ${(cy + radius * Math.sin(angle)).toFixed(2)}`
  }
  const bump = (radius * Math.sin(Math.PI / bumps) * 1.3).toFixed(2)
  return `M${point(0)}` + Array.from({ length: bumps }, (_, index) => ` A${bump} ${bump} 0 0 1 ${point(index + 1)}`).join("") + "Z"
}

const arcs = (d: string) => <path d={d} fill="none" strokeWidth="1.5" strokeLinecap="round" className="stroke-current" />

const characters: Record<StandCharacter, { label: string; shadow: string; body: ReactNode; face: ReactNode; brand?: boolean }> = {
  core: {
    label: "核心",
    shadow: "#9db3ae",
    brand: true,
    body: <rect x="12" y="5.5" width="17" height="28" rx="8.5" />,
    face: <><circle cx="20.3" cy="15.6" r="1.6" /><circle cx="25" cy="15.6" r="1.6" /></>,
  },
  coding: {
    label: "编码",
    shadow: "#74c9a0",
    body: <rect x="7.5" y="10" width="25" height="23" rx="5" />,
    face: <><rect x="17" y="18.8" width="4.2" height="2.2" rx="1.1" /><rect x="23.4" y="18.8" width="4.8" height="2.2" rx="1.1" /></>,
  },
  search: {
    label: "资料",
    shadow: "#d59a52",
    body: <path d={roundedPolygon([[19.5, 5.5], [35.5, 32.5], [4.5, 32.5]], 7.5)} />,
    face: <><circle cx="17.6" cy="22" r="2.4" /><circle cx="23.6" cy="22" r="1.5" /></>,
  },
  memory: {
    label: "记忆",
    shadow: "#a1a9cf",
    body: <circle cx="20.5" cy="20" r="12.5" />,
    face: arcs("M15.4 18 c0.9 2.3 3.3 2.3 4.2 0 M22.4 18 c0.9 2.3 3.3 2.3 4.2 0"),
  },
  office: {
    label: "办公",
    shadow: "#e1845f",
    body: <rect x="11" y="6" width="18.5" height="27.5" rx="3.4" />,
    face: <><rect x="16.4" y="14.2" width="2.3" height="5.6" rx="0.6" /><rect x="22.2" y="14.2" width="2.3" height="5.6" rx="0.6" /></>,
  },
  creative: {
    label: "创意",
    shadow: "#b496c6",
    body: <path d={scallop(20.5, 20, 11, 9)} />,
    face: arcs("M15.2 21.4 c0.9 -2.3 3.3 -2.3 4.2 0 M21.8 21.4 c0.9 -2.3 3.3 -2.3 4.2 0"),
  },
  data: {
    label: "数据",
    shadow: "#a0a967",
    body: <path d={roundedPolygon([[13, 9], [27.5, 9], [34.5, 21], [27.5, 33], [13, 33], [6, 21]], 4)} />,
    face: <><circle cx="15.8" cy="21" r="1.15" /><circle cx="24.4" cy="21" r="1.15" /></>,
  },
  security: {
    label: "安全",
    shadow: "#93a6b8",
    body: <path d={roundedPolygon([[20, 6], [34, 20], [20, 34], [6, 20]], 4.5)} />,
    face: <><rect x="13.6" y="18.6" width="6" height="2.7" rx="0.5" /><rect x="21.2" y="18.6" width="6.2" height="2.7" rx="0.5" /></>,
  },
}

/** Stand 贴纸按钮：奶白底、墨色描边、品牌色实心偏移阴影，按下时压进阴影。 */
export const standStickerClass = cn(
  "cursor-pointer select-none border-[1.5px] border-[#1f3b3a] bg-[#fbfaf6] text-[#1f3b3a]",
  "shadow-[-3px_3px_0_0_var(--color-primary)] transition-[transform,box-shadow] duration-100",
  "hover:-translate-y-px hover:translate-x-px hover:shadow-[-4px_4px_0_0_var(--color-primary)]",
  "active:-translate-x-[3px] active:translate-y-[3px] active:shadow-none",
  "focus-visible:outline-2 focus-visible:outline-offset-4 focus-visible:outline-primary",
)

/** 可供 Stand 选用的形象；core 是品牌标识，不在其中。 */
export const standCharacters = (Object.keys(characters) as StandCharacter[]).filter(character => !characters[character].brand)

export function standCharacterLabel(character: StandCharacter) {
  return (characters[character] ?? characters.core).label
}

function characterForName(name = "") {
  const hash = Array.from(name).reduce((sum, char) => sum + char.codePointAt(0)!, 0)
  return standCharacters[hash % standCharacters.length]
}

export function StandAvatar({ name, character, placeholder, className }: { name?: string; character?: StandCharacter; placeholder?: boolean; className?: string }) {
  // 认不出的形象（比如本机存着的旧数据）按名字挑一个，不让页面崩
  const { shadow, body, face } = (character && characters[character]) || characters[characterForName(name?.trim())]
  // 占位 Stand：虚线轮廓、没有阴影，表示「默认 Stand 的位置」还空着
  if (placeholder) return (
    <svg aria-hidden viewBox="0 0 40 40" className={cn("inline-block size-8 shrink-0 select-none text-text-muted", className)}>
      <g className="fill-surface stroke-current" strokeWidth="2" strokeDasharray="3.2 2.6">{body}</g>
      <g className="fill-current opacity-60">{face}</g>
    </svg>
  )
  return (
    <svg aria-hidden viewBox="0 0 40 40" className={cn("inline-block size-8 shrink-0 select-none text-[#1f3b3a]", className)}>
      <g transform="translate(1.5 -1.5)">
        <g transform="translate(-3 3)" fill={shadow} stroke="none">{body}</g>
        <g className="fill-[#fbfaf6] stroke-current" strokeWidth="2">{body}</g>
        <g className="fill-current">{face}</g>
      </g>
    </svg>
  )
}

export function StandCharacterPicker({ name, value, defaultValue, onChange, label = "形象", legendClassName = "mb-2 text-sm" }: {
  name: string
  legendClassName?: string
  value?: StandCharacter
  defaultValue?: StandCharacter
  onChange?: (character: StandCharacter) => void
  label?: string
}) {
  return (
    <fieldset>
      <legend className={legendClassName}>{label}</legend>
      <div className="grid grid-cols-7 gap-1.5">
        {standCharacters.map(character => (
          <label key={character} className="relative block cursor-pointer" title={characters[character].label}>
            <input type="radio" name={name} value={character} className="peer sr-only"
              checked={value === undefined ? undefined : value === character}
              defaultChecked={value === undefined ? defaultValue === character : undefined}
              onChange={() => onChange?.(character)} />
            <span className="flex items-center justify-center rounded-md p-1.5 ring-1 ring-border/60 hover:bg-surface-muted peer-checked:bg-primary-soft peer-checked:ring-2 peer-checked:ring-primary peer-focus-visible:outline-2 peer-focus-visible:outline-primary">
              <StandAvatar character={character} className="size-9" />
              {/* 只显示形象；中文名在悬停提示和读屏里 */}
              <span className="sr-only">{characters[character].label}</span>
            </span>
          </label>
        ))}
      </div>
    </fieldset>
  )
}
