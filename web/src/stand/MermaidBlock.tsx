import { useCallback, useEffect, useId, useMemo, useRef, useState, type CSSProperties } from "react"
import * as ReactDOM from "react-dom"
import { AlertTriangle, Check, Code2, Copy, Eye, Maximize2, Minimize2, RotateCcw, ZoomIn, ZoomOut } from "lucide-react"
import { copyToClipboard } from "@/lib/clipboard"
import { cn } from "@/lib/utils"

const WIDE_DIAGRAM_THRESHOLD = 960
const FORBIDDEN_TAGS = new Set([
  "script",
  "iframe",
  "object",
  "embed",
  "animate",
  "set",
  "animatetransform",
  "animatemotion",
  "discard",
  "base",
  "meta",
  "link",
  "applet",
  "frame",
  "frameset",
  "handler",
])
const URL_ATTRS = new Set(["href", "xlink:href", "src", "action", "formaction", "poster", "background"])

export interface SanitizedSvg {
  element: SVGSVGElement
  width: number | null
  height: number | null
}

function isDangerousUrl(raw: string): boolean {
  const normalized = raw.replace(/[\u0000-\u001F\u007F\s]+/g, "").toLowerCase()
  return (
    normalized.startsWith("javascript:") ||
    normalized.startsWith("vbscript:") ||
    normalized.startsWith("data:")
  )
}

function sanitizeCssText(raw: string): string {
  let css = raw
  for (let pass = 0; pass < 3; pass += 1) {
    const next = css
      .replace(/\/\*[\s\S]*?\*\//g, "")
      .replace(/@import\b[^;{}]*(?:;|$)/gi, "")
      .replace(/url\s*\(\s*([^)]*)\)/gi, (match, inner: string) => {
        const unquoted = inner.trim().replace(/^(['"])([\s\S]*)\1$/, "$2").trim()
        const compact = unquoted.replace(/[\u0000-\u001F\u007F\s]+/g, "")
        return compact.startsWith("#") ? match : ""
      })
      .replace(/expression\s*\(/gi, "")
      .replace(/(?:javascript|vbscript|data)\s*:/gi, "")
    if (next === css) break
    css = next
  }
  return css
}

function hasDangerousInlineStyle(raw: string): boolean {
  const stripped = raw.replace(/\/\*[\s\S]*?\*\//g, "")
  if (/(?:javascript|vbscript|data)\s*:|expression\s*\(|@import\b/i.test(stripped)) {
    return true
  }
  let badUrl = false
  stripped.replace(/url\s*\(\s*([^)]*)\)/gi, (_match, inner: string) => {
    const unquoted = inner.trim().replace(/^(['"])([\s\S]*)\1$/, "$2").trim()
    const compact = unquoted.replace(/[\u0000-\u001F\u007F\s]+/g, "")
    if (!compact.startsWith("#")) badUrl = true
    return ""
  })
  return badUrl
}

function removeAttr(node: Element, attr: Attr) {
  if (attr.namespaceURI) {
    node.removeAttributeNS(attr.namespaceURI, attr.localName)
  }
  node.removeAttribute(attr.name)
}

function parsePositiveNumber(value: string | null): number | null {
  if (!value) return null
  const trimmed = value.trim()
  if (!trimmed || trimmed.endsWith("%")) return null
  const parsed = Number.parseFloat(trimmed)
  return Number.isFinite(parsed) && parsed > 0 ? parsed : null
}

function extractSvgDimensions(svg: SVGSVGElement): { width: number | null; height: number | null } {
  const viewBox = svg.getAttribute("viewBox")
  if (viewBox) {
    const parts = viewBox
      .trim()
      .split(/[\s,]+/)
      .map((part) => Number.parseFloat(part))
    if (parts.length === 4 && Number.isFinite(parts[2]) && parts[2] > 0 && Number.isFinite(parts[3]) && parts[3] > 0) {
      return { width: parts[2], height: parts[3] }
    }
  }
  return {
    width: parsePositiveNumber(svg.getAttribute("width")),
    height: parsePositiveNumber(svg.getAttribute("height")),
  }
}

/**
 * 解析并清洗 Mermaid 产出的 SVG：
 * - 拒绝解析错误或非 <svg> 根节点
 * - 剥离 script / iframe / object / embed、SMIL 动画及可影响宿主页面的 XHTML 节点（保留 <foreignObject>）
 * - 按属性名与 localName 剥离所有 on* 事件属性、javascript:/vbscript:/data: URL 及外部 <use>
 * - 清洗 <style> 文本与内联 style 中的 @import / expression() / 非片段 url(...) / 危险协议
 * - 返回干净的 DOM 节点，供 document.importNode 挂载（零 innerHTML / dangerouslySetInnerHTML）
 */
export function sanitizeMermaidSvg(svgText: string): SanitizedSvg | null {
  if (!svgText || typeof DOMParser === "undefined") return null
  const doc = new DOMParser().parseFromString(svgText, "image/svg+xml")
  if (doc.querySelector("parsererror")) return null
  const root = doc.documentElement
  if (!root || root.localName.toLowerCase() !== "svg") return null

  const nodes = [root, ...Array.from(root.querySelectorAll("*"))]
  for (const node of nodes) {
    const tag = node.localName.toLowerCase()
    if (FORBIDDEN_TAGS.has(tag)) {
      node.remove()
      continue
    }
    if (tag === "style") {
      node.textContent = sanitizeCssText(node.textContent ?? "")
    }
    for (const attr of Array.from(node.attributes)) {
      const lowerName = attr.name.toLowerCase()
      const lowerLocal = attr.localName.toLowerCase()
      if (lowerName.startsWith("on") || lowerLocal.startsWith("on")) {
        removeAttr(node, attr)
        continue
      }
      if (URL_ATTRS.has(lowerName) || URL_ATTRS.has(lowerLocal)) {
        const isUseHref = tag === "use" && (lowerName === "href" || lowerName === "xlink:href" || lowerLocal === "href")
        if (isUseHref) {
          const compact = attr.value.replace(/[\u0000-\u001F\u007F\s]+/g, "")
          if (!compact.startsWith("#")) {
            removeAttr(node, attr)
          }
          continue
        }
        if (isDangerousUrl(attr.value)) {
          removeAttr(node, attr)
        }
        continue
      }
      if ((lowerName === "style" || lowerLocal === "style") && hasDangerousInlineStyle(attr.value)) {
        removeAttr(node, attr)
      }
    }
  }

  const svgRoot = root as unknown as SVGSVGElement
  const { width, height } = extractSvgDimensions(svgRoot)
  return { element: svgRoot, width, height }
}

/** 响应式监听 <html class="dark"> 变化，同步主题切换与系统深浅色变更 */
export function useIsDarkTheme(): boolean {
  const [dark, setDark] = useState(() =>
    typeof document !== "undefined" ? document.documentElement.classList.contains("dark") : false,
  )

  useEffect(() => {
    if (typeof document === "undefined") return
    const root = document.documentElement
    const sync = () => setDark(root.classList.contains("dark"))
    sync()
    if (typeof MutationObserver === "undefined") return
    const observer = new MutationObserver(sync)
    observer.observe(root, { attributes: true, attributeFilter: ["class"] })
    return () => observer.disconnect()
  }, [])

  return dark
}

const DIAGRAM_KIND_LABELS: Record<string, string> = {
  flowchart: "Flowchart",
  "flowchart-v2": "Flowchart",
  graph: "Flowchart",
  sequence: "Sequence",
  sequencediagram: "Sequence",
  class: "Class",
  classdiagram: "Class",
  state: "State",
  statediagram: "State",
  "statediagram-v2": "State",
  er: "ER",
  erdiagram: "ER",
  gantt: "Gantt",
  pie: "Pie",
  mindmap: "Mindmap",
  gitgraph: "GitGraph",
}

function detectDiagramKindLabel(code: string, reportedType?: string): string {
  if (reportedType) {
    const mapped = DIAGRAM_KIND_LABELS[reportedType.toLowerCase()]
    if (mapped) return mapped
  }
  for (const rawLine of code.split(/\r?\n/)) {
    const line = rawLine.trim()
    if (!line || line.startsWith("%%")) continue
    const token = line.split(/[\s(:-]/)[0]?.toLowerCase() ?? ""
    if (token && DIAGRAM_KIND_LABELS[token]) {
      return DIAGRAM_KIND_LABELS[token]
    }
    break
  }
  return "Mermaid"
}

function computeLightboxDimensions(
  vbWidth: number | null,
  vbHeight: number | null,
): { width: number; height: number } | null {
  if (!vbWidth || !vbHeight || vbWidth <= 0 || vbHeight <= 0) return null
  const viewportW = typeof window !== "undefined" && window.innerWidth > 0 ? window.innerWidth : 1280
  const viewportH = typeof window !== "undefined" && window.innerHeight > 0 ? window.innerHeight : 800
  const maxW = Math.max(480, Math.floor(viewportW * 0.84))
  const maxH = Math.max(320, Math.floor(viewportH * 0.74))
  const fitScale = Math.min(maxW / vbWidth, maxH / vbHeight)
  // 大图等比铺满视口（避免 flex 收缩成 ~300px），小图适度放大至清晰可读但不过度失真
  const targetScale = fitScale < 1 ? fitScale : Math.min(fitScale, 1.5)
  return {
    width: Math.max(1, Math.round(vbWidth * targetScale)),
    height: Math.max(1, Math.round(vbHeight * targetScale)),
  }
}

const clampLightboxScale = (next: number) => Math.min(Math.max(next, 0.5), 4)

function MermaidLightbox({
  svgElement,
  label,
  onClose,
}: {
  svgElement: SVGSVGElement
  label: string
  onClose: () => void
}) {
  const [scale, setScale] = useState(1)
  const [translate, setTranslate] = useState({ x: 0, y: 0 })
  const [dragging, setDragging] = useState(false)
  const dragRef = useRef<{ startX: number; startY: number; origX: number; origY: number } | null>(null)
  const canvasRef = useRef<HTMLDivElement>(null)
  const hostRef = useRef<HTMLDivElement>(null)

  const resetTransform = useCallback(() => {
    setScale(1)
    setTranslate({ x: 0, y: 0 })
  }, [])

  useEffect(() => {
    const host = hostRef.current
    if (!host) return
    const imported = document.importNode(svgElement, true) as SVGSVGElement
    const { width: vbW, height: vbH } = extractSvgDimensions(imported)
    const fitted = computeLightboxDimensions(vbW, vbH)
    if (fitted) {
      imported.style.width = `${fitted.width}px`
      imported.style.height = `${fitted.height}px`
    } else {
      imported.style.width = "100%"
      imported.style.height = "auto"
    }
    imported.style.maxWidth = "none"
    host.replaceChildren(imported)
    return () => {
      host.replaceChildren()
    }
  }, [svgElement])

  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        e.preventDefault()
        e.stopPropagation()
        e.stopImmediatePropagation()
        onClose()
      } else if (e.key === "+" || e.key === "=") {
        setScale((s) => clampLightboxScale(s * 1.2))
      } else if (e.key === "-") {
        setScale((s) => clampLightboxScale(s / 1.2))
      } else if (e.key === "0") {
        resetTransform()
      }
    }
    window.addEventListener("keydown", onKeyDown, true)
    return () => window.removeEventListener("keydown", onKeyDown, true)
  }, [onClose, resetTransform])

  useEffect(() => {
    const canvas = canvasRef.current
    if (!canvas) return
    const onWheel = (e: WheelEvent) => {
      e.preventDefault()
      e.stopPropagation()
      const factor = e.deltaY > 0 ? 0.9 : 1.1
      setScale((s) => clampLightboxScale(s * factor))
    }
    canvas.addEventListener("wheel", onWheel, { passive: false })
    return () => canvas.removeEventListener("wheel", onWheel)
  }, [])

  const onPointerDown = (e: React.PointerEvent<HTMLDivElement>) => {
    if (e.button !== 0) return
    e.stopPropagation()
    if (typeof e.currentTarget.setPointerCapture === "function") {
      try {
        e.currentTarget.setPointerCapture(e.pointerId)
      } catch {
        // jsdom / unsupported pointer id
      }
    }
    setDragging(true)
    dragRef.current = { startX: e.clientX, startY: e.clientY, origX: translate.x, origY: translate.y }
  }

  const onPointerMove = (e: React.PointerEvent<HTMLDivElement>) => {
    if (!dragRef.current) return
    e.stopPropagation()
    setTranslate({
      x: dragRef.current.origX + (e.clientX - dragRef.current.startX),
      y: dragRef.current.origY + (e.clientY - dragRef.current.startY),
    })
  }

  const onPointerUp = () => {
    dragRef.current = null
    setDragging(false)
  }

  return ReactDOM.createPortal(
    <div
      role="dialog"
      aria-modal="true"
      aria-label={`${label} 放大查看`}
      className="pointer-events-auto fixed inset-0 z-[100] flex items-center justify-center bg-black/75 p-6"
      onClick={(e) => {
        if (e.target === e.currentTarget) onClose()
      }}
    >
      <div className="fixed right-4 top-4 z-10 flex items-center gap-2">
        <button
          type="button"
          onClick={onClose}
          aria-label="关闭放大查看"
          className="cursor-pointer rounded-full bg-black/70 px-4 py-1.5 text-xs font-medium text-white backdrop-blur transition-colors hover:bg-black/85"
        >
          关闭
        </button>
      </div>

      <div
        ref={canvasRef}
        className="flex h-[82vh] w-[90vw] items-center justify-center overflow-hidden rounded-xl border border-border bg-surface p-6 shadow-2xl"
        onPointerDown={onPointerDown}
        onPointerMove={onPointerMove}
        onPointerUp={onPointerUp}
        onPointerCancel={onPointerUp}
        onLostPointerCapture={onPointerUp}
        onClick={(e) => e.stopPropagation()}
        style={{ cursor: dragging ? "grabbing" : "grab" }}
      >
        <div
          ref={hostRef}
          className="select-none"
          style={{
            transform: `translate(${translate.x}px, ${translate.y}px) scale(${scale})`,
            transition: dragging ? "none" : "transform 0.12s ease-out",
          }}
        />
      </div>

      <div
        className="fixed bottom-6 left-1/2 z-10 flex -translate-x-1/2 items-center gap-1 rounded-full bg-black/75 px-3 py-1.5 text-xs text-white backdrop-blur"
        onClick={(e) => e.stopPropagation()}
      >
        <button
          type="button"
          aria-label="缩小"
          onClick={() => setScale((s) => clampLightboxScale(s / 1.2))}
          className="grid size-6 cursor-pointer place-items-center rounded-full hover:bg-white/15"
        >
          <ZoomOut className="size-3.5" aria-hidden />
        </button>
        <span className="min-w-[3.25rem] text-center font-mono">{Math.round(scale * 100)}%</span>
        <button
          type="button"
          aria-label="放大"
          onClick={() => setScale((s) => clampLightboxScale(s * 1.2))}
          className="grid size-6 cursor-pointer place-items-center rounded-full hover:bg-white/15"
        >
          <ZoomIn className="size-3.5" aria-hidden />
        </button>
        <button
          type="button"
          aria-label="复位缩放"
          onClick={resetTransform}
          className="ml-1 inline-flex cursor-pointer items-center gap-1 rounded-full px-2 py-0.5 hover:bg-white/15"
        >
          <RotateCcw className="size-3" aria-hidden />
          <span>复位</span>
        </button>
      </div>
    </div>,
    document.body,
  )
}

type RenderState =
  | { status: "loading" }
  | { status: "ready"; svg: SVGSVGElement; width: number | null; diagramType?: string }
  | { status: "error"; unsupported: boolean; message: string }

/** Mermaid 图表渲染块：按需懒加载核心 9 种图表，双主题实例隔离，安全 DOMParser/importNode 挂载，支持源码切换与放大查看 */
export function MermaidBlock({ code }: { code: string }) {
  const dark = useIsDarkTheme()
  const rawId = useId()
  const baseId = useMemo(() => `mmd-${rawId.replace(/[^a-zA-Z0-9_-]/g, "")}`, [rawId])
  const seqRef = useRef(0)
  const containerRef = useRef<HTMLDivElement>(null)

  const [state, setState] = useState<RenderState>({ status: "loading" })
  const [showSource, setShowSource] = useState(false)
  const [actualSize, setActualSize] = useState(false)
  const [lightboxOpen, setLightboxOpen] = useState(false)
  const [copied, setCopied] = useState(false)

  useEffect(() => {
    setLightboxOpen(false)
  }, [code])

  useEffect(() => {
    let cancelled = false
    seqRef.current += 1
    const renderId = `${baseId}-${seqRef.current}`
    setState({ status: "loading" })

    void import("./mermaidRuntime")
      .then(({ renderMermaid }) => renderMermaid(renderId, code, dark))
      .then((output) => {
        if (cancelled) return
        const sanitized = sanitizeMermaidSvg(output.svg)
        if (!sanitized) {
          setLightboxOpen(false)
          setState({ status: "error", unsupported: false, message: "图表 SVG 解析失败" })
          return
        }
        const intrinsicWidth = sanitized.width ?? output.width
        setState({
          status: "ready",
          svg: sanitized.element,
          width: intrinsicWidth,
          diagramType: output.diagramType,
        })
      })
      .catch((err: unknown) => {
        if (cancelled) return
        const errCode = typeof err === "object" && err !== null && "code" in err
          ? String((err as { code?: unknown }).code ?? "")
          : ""
        const message = err instanceof Error ? err.message : String(err)
        const unsupported = errCode === "UNSUPPORTED_DIAGRAM" || /not supported/i.test(message)
        setLightboxOpen(false)
        setState({ status: "error", unsupported, message })
      })

    return () => {
      cancelled = true
    }
  }, [baseId, code, dark])

  useEffect(() => {
    const container = containerRef.current
    if (!container) return
    if (state.status !== "ready" || showSource) {
      container.replaceChildren()
      return
    }
    const imported = document.importNode(state.svg, true) as SVGSVGElement
    container.replaceChildren(imported)
  }, [state, showSource])

  const kindLabel = detectDiagramKindLabel(code, state.status === "ready" ? state.diagramType : undefined)
  const isWide = state.status === "ready" && state.width !== null && state.width > WIDE_DIAGRAM_THRESHOLD

  const copy = async () => {
    const result = await copyToClipboard(code)
    if (result.ok) {
      setCopied(true)
      window.setTimeout(() => setCopied(false), 1500)
    }
  }

  const canvasStyle: CSSProperties | undefined =
    state.status === "ready" && actualSize && state.width
      ? ({ "--mermaid-intrinsic-width": `${Math.ceil(state.width)}px` } as CSSProperties)
      : undefined

  return (
    <div
      onDoubleClick={(e) => e.stopPropagation()}
      className="md-wide-block my-4 overflow-hidden rounded-lg border border-border bg-surface-muted/40"
    >
      <div className="flex h-8 items-center justify-between gap-2 border-b border-border/70 bg-surface-muted/75 px-3">
        <span className="truncate font-mono text-[11px] text-text-muted">
          {kindLabel === "Mermaid" ? "mermaid" : `mermaid · ${kindLabel}`}
        </span>
        <div className="flex shrink-0 items-center gap-1">
          {state.status === "ready" && (
            <>
              <button
                type="button"
                onClick={() => setShowSource((prev) => !prev)}
                aria-pressed={showSource}
                className="inline-flex cursor-pointer items-center gap-1 rounded px-1.5 py-0.5 text-[11px] text-text-muted transition-colors hover:bg-surface hover:text-text-primary"
              >
                {showSource ? <Eye className="size-3" aria-hidden /> : <Code2 className="size-3" aria-hidden />}
                <span>{showSource ? "图表" : "源码"}</span>
              </button>
              {!showSource && isWide && (
                <button
                  type="button"
                  onClick={() => setActualSize((prev) => !prev)}
                  className="inline-flex cursor-pointer items-center gap-1 rounded px-1.5 py-0.5 text-[11px] text-text-muted transition-colors hover:bg-surface hover:text-text-primary"
                >
                  {actualSize ? <Minimize2 className="size-3" aria-hidden /> : <Maximize2 className="size-3" aria-hidden />}
                  <span>{actualSize ? "适应宽度" : "原始尺寸"}</span>
                </button>
              )}
              {!showSource && (
                <button
                  type="button"
                  onClick={() => setLightboxOpen(true)}
                  aria-label="放大查看图表"
                  className="inline-flex cursor-pointer items-center gap-1 rounded px-1.5 py-0.5 text-[11px] text-text-muted transition-colors hover:bg-surface hover:text-text-primary"
                >
                  <ZoomIn className="size-3" aria-hidden />
                  <span>放大查看</span>
                </button>
              )}
            </>
          )}
          <button
            type="button"
            onClick={() => void copy()}
            aria-label={copied ? "已复制图表源码" : "复制图表源码"}
            className="inline-flex cursor-pointer items-center gap-1 rounded px-1.5 py-0.5 text-[11px] text-text-muted transition-colors hover:bg-surface hover:text-text-primary"
          >
            {copied ? <Check className="size-3 text-success" aria-hidden /> : <Copy className="size-3" aria-hidden />}
            <span>{copied ? "已复制" : "复制"}</span>
          </button>
        </div>
      </div>

      {state.status === "loading" && (
        <div className="flex items-center justify-center px-4 py-8 text-xs text-text-muted">
          正在渲染图表…
        </div>
      )}

      {state.status === "ready" && !showSource && (
        <div
          style={canvasStyle}
          className={cn(
            "overflow-x-auto bg-surface p-4",
            actualSize
              ? "[&_svg]:!h-auto [&_svg]:!max-w-none [&_svg]:!w-[var(--mermaid-intrinsic-width)]"
              : "flex justify-center [&_svg]:!h-auto [&_svg]:!max-w-full",
          )}
        >
          <div ref={containerRef} data-mermaid-svg className={cn(actualSize ? "inline-block" : "w-full flex justify-center")} />
        </div>
      )}

      {state.status === "ready" && showSource && (
        <pre className="m-0 max-w-full overflow-x-auto bg-transparent p-3.5 font-mono text-[13px] leading-6 text-text-primary">
          <code className="bg-transparent p-0 font-mono text-inherit">{code}</code>
        </pre>
      )}

      {state.status === "error" && (
        <div>
          <div
            role="note"
            className="flex items-start gap-2 border-b border-border/70 bg-warning-soft/70 px-3 py-2 text-xs text-text-secondary"
          >
            <AlertTriangle className="mt-0.5 size-3.5 shrink-0 text-warning" aria-hidden />
            <div className="min-w-0">
              <div className="font-medium text-text-primary">
                {state.unsupported ? "暂不支持该 Mermaid 图表类型，已展示源码" : "Mermaid 图表渲染失败，已展示源码"}
              </div>
              {state.message && (
                <div className="mt-0.5 truncate text-[11px] text-text-muted" title={state.message}>
                  {state.message}
                </div>
              )}
            </div>
          </div>
          <pre className="m-0 max-w-full overflow-x-auto bg-transparent p-3.5 font-mono text-[13px] leading-6 text-text-primary">
            <code className="bg-transparent p-0 font-mono text-inherit">{code}</code>
          </pre>
        </div>
      )}

      {lightboxOpen && state.status === "ready" && (
        <MermaidLightbox
          svgElement={state.svg}
          label={kindLabel}
          onClose={() => setLightboxOpen(false)}
        />
      )}
    </div>
  )
}
