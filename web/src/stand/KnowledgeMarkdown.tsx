import { isValidElement, useEffect, useMemo, useState, type ReactNode } from "react"
import Markdown, { type Components } from "react-markdown"
import remarkGfm from "remark-gfm"
import { Check, Copy } from "lucide-react"
import { ImageLightbox } from "@/components/ui/image-lightbox"
import { copyToClipboard } from "@/lib/clipboard"
import { cn } from "@/lib/utils"
import {
  hasLazyHighlighter,
  highlightCodeAsync,
  highlightCodeSync,
  type HighlightSegment,
} from "./codeHighlight"
import { MermaidBlock } from "./MermaidBlock"

/** 表格单元格内换行哨兵（私有区字符），由 remarkCellLineBreaks 还原为真实 <br /> */
const CELL_BREAK_SENTINEL = "\uE000"

const CALLOUT_LABELS: Record<string, string> = {
  info: "说明",
  note: "说明",
  tip: "提示",
  hint: "提示",
  warning: "注意",
  warn: "注意",
  caution: "警告",
  danger: "警告",
  important: "重要",
  success: "通过",
}

const CJK_OR_ASCII_PUNCT = /[。，、；：？！（）【】《》「」『』“”‘’—…·()[\]{}"'.,:;!?<>]/
const NON_SPACE_NON_PUNCT = /[^\s*。，、；：？！（）【】《》「」『』“”‘’—…·()[\]{}"'.,:;!?<>]/

function decodeNumericEntity(match: string, raw: string, radix: number): string {
  const cp = Number.parseInt(raw, radix)
  if (!Number.isFinite(cp) || cp < 9 || cp > 0x10ffff || (cp >= 0xd800 && cp <= 0xdfff)) {
    return match
  }
  if (cp < 0x20 && cp !== 9 && cp !== 10 && cp !== 13) return match
  return String.fromCodePoint(cp)
}

const NAMED_ENTITIES: Record<string, string> = {
  lt: "<",
  gt: ">",
  quot: '"',
  apos: "'",
  nbsp: " ",
  amp: "&",
}

function decodeBasicEntities(text: string): string {
  return text.replace(
    /&(?:#(\d+)|#x([0-9a-f]+)|(lt|gt|quot|apos|nbsp|amp));/gi,
    (match, dec?: string, hex?: string, named?: string) => {
      if (dec) return decodeNumericEntity(match, dec, 10)
      if (hex) return decodeNumericEntity(match, hex, 16)
      if (named) return NAMED_ENTITIES[named.toLowerCase()] ?? match
      return match
    },
  )
}

function wrapInlineCode(content: string): string {
  const sanitized = content.replace(/[\r\n]+/g, " ")
  const runs = sanitized.match(/`+/g)
  const maxRun = runs ? Math.max(...runs.map((r) => r.length)) : 0
  const ticks = "`".repeat(maxRun + 1)
  const pad = sanitized.startsWith("`") || sanitized.endsWith("`") ? " " : ""
  return `${ticks}${pad}${sanitized}${pad}${ticks}`
}

function parseMarginIndentLevel(attrs: string): number {
  const match = /margin-left\s*:\s*([0-9.]+)\s*(em|rem|px)/i.exec(attrs)
  if (!match) return 0
  const value = Number.parseFloat(match[1])
  if (!Number.isFinite(value) || value <= 0) return 0
  const unit = match[2].toLowerCase()
  const levels = unit === "px" ? Math.round(value / 16) : Math.round(value)
  return Math.min(4, Math.max(0, levels))
}

function startsWithListMarker(text: string): boolean {
  return /^(?:\d+\s*[.、)）]|[（(]\d+[)）]|[•◦▪\-*]\s)/.test(text.trimStart())
}

function formatTableListItem(attrs: string, rawBody: string): string {
  const body = rawBody.trim()
  if (!body) return ""
  const level = parseMarginIndentLevel(attrs)
  const indent = level > 0 ? "\u00A0\u00A0".repeat(level) : ""
  if (startsWithListMarker(body)) {
    return `${CELL_BREAK_SENTINEL}${indent}${body}`
  }
  const bullet = level > 0 ? "◦ " : "• "
  return `${CELL_BREAK_SENTINEL}${indent}${bullet}${body}`
}

function formatProseListItem(
  attrs: string,
  rawBody: string,
  orderedIndex: number | null,
  allowIndent: boolean,
): string {
  const body = rawBody.trim()
  if (!body) return ""
  const level = allowIndent ? Math.min(3, parseMarginIndentLevel(attrs)) : 0
  const indent = "  ".repeat(level)
  if (/^\d+\.\s+/.test(body)) {
    return `${indent}${body}`
  }
  if (orderedIndex !== null && !startsWithListMarker(body)) {
    return `${indent}${orderedIndex}. ${body}`
  }
  if (/^[•◦▪]\s+/.test(body)) {
    return `${indent}- ${body.replace(/^[•◦▪]\s+/, "")}`
  }
  return `${indent}- ${body}`
}

/** 仅在非代码区按 CommonMark 规则补齐被 CJK 标点阻断的 **粗体** 边界，并拆分紧邻的 **** */
function fixCjkBoldFlanking(text: string): string {
  if (!text.includes("**")) return text
  const separated = text.replace(/(?<=[^\s*])\*{4}(?=[^\s*])/g, "** **")
  return separated.replace(
    /\*\*((?:\*(?!\*)|[^*\n])+)\*\*/g,
    (full, inner: string, offset: number, source: string) => {
      if (!inner || /^\s/.test(inner) || /\s$/.test(inner)) return full
      const before = offset > 0 ? source[offset - 1] : ""
      const after = offset + full.length < source.length ? source[offset + full.length] : ""
      const first = inner[0]
      const last = inner[inner.length - 1]
      const lead = before && NON_SPACE_NON_PUNCT.test(before) && CJK_OR_ASCII_PUNCT.test(first) ? " " : ""
      const trail = after && NON_SPACE_NON_PUNCT.test(after) && CJK_OR_ASCII_PUNCT.test(last) ? " " : ""
      return `${lead}**${inner}**${trail}`
    },
  )
}

function normalizeSafeInlineTags(text: string, stashCode: (codeSpan: string) => string): string {
  let s = text
    .replace(/<a\b[^>]*\bname\s*=\s*["'][^"']*["'][^>]*>\s*<\/a>/gi, "")
    .replace(/<\/?(?:span|font|div|section|article|details|summary|u|center)\b[^>]*>/gi, "")

  // 仅转换安全的非嵌套行内标签；<script> / <iframe> / javascript: 保持原样由 react-markdown 转义
  s = s.replace(/<code\b[^>]*>([^<]+)<\/code>/gi, (_m, inner: string) =>
    stashCode(wrapInlineCode(decodeBasicEntities(inner))),
  )
  s = s.replace(/<(?:strong|b)\b[^>]*>([^<]+)<\/(?:strong|b)>/gi, (_m, inner: string) => {
    const lead = /^\s+/.exec(inner)?.[0] ?? ""
    const trail = /\s+$/.exec(inner)?.[0] ?? ""
    const core = inner.trim()
    return core ? `${lead}**${core}**${trail}` : inner
  })
  s = s.replace(/<(?:em|i)\b[^>]*>([^<]+)<\/(?:em|i)>/gi, (_m, inner: string) => {
    const lead = /^\s+/.exec(inner)?.[0] ?? ""
    const trail = /\s+$/.exec(inner)?.[0] ?? ""
    const core = inner.trim()
    return core ? `${lead}*${core}*${trail}` : inner
  })
  s = s.replace(/<(?:del|s)\b[^>]*>([^<]+)<\/(?:del|s)>/gi, (_m, inner: string) => {
    const lead = /^\s+/.exec(inner)?.[0] ?? ""
    const trail = /\s+$/.exec(inner)?.[0] ?? ""
    const core = inner.trim()
    return core ? `${lead}~~${core}~~${trail}` : inner
  })
  s = s.replace(
    /<a\b[^>]*\bhref\s*=\s*(?:"(https?:\/\/[^"]+)"|'(https?:\/\/[^']+)')[^>]*>([^<]+)<\/a>/gi,
    (_m, dqUrl: string | undefined, sqUrl: string | undefined, label: string) => {
      const url = dqUrl ?? sqUrl ?? ""
      const cleanLabel = label.trim()
      return cleanLabel ? `[${cleanLabel}](${url})` : url
    },
  )
  return s
}

function cleanTableSegment(text: string, stashCode: (codeSpan: string) => string): string {
  // 1) 表格单元格里的 <pre><code>...</code></pre> 转为带换行哨兵的行内代码片段
  let s = text.replace(
    /<pre\b[^>]*>\s*<code\b[^>]*>([\s\S]*?)<\/code>\s*<\/pre>/gi,
    (_m, inner: string) => {
      const lines = inner
        .replace(/<br\s*\/?>/gi, "\n")
        .split("\n")
        .map((part) => decodeBasicEntities(part).replace(/\|/g, "\\|").trimEnd())
        .filter((part) => part.trim().length > 0)
      if (!lines.length) return ""
      return lines.map((line) => stashCode(wrapInlineCode(line))).join(CELL_BREAK_SENTINEL)
    },
  )

  // 2) 剥离无害容器并转换安全行内标签
  s = normalizeSafeInlineTags(s, stashCode)

  // 3) 表格单元格内的 ul/ol/li（含 </li><br><li>、margin-left 缩进、避免重复 • 1.）
  s = s
    .replace(/<\/?(?:ul|ol)\b[^>]*>/gi, CELL_BREAK_SENTINEL)
    .replace(
      /<li\b([^>]*)>([\s\S]*?)<\/li>\s*(?:<br\s*\/?>\s*)*/gi,
      (_m, attrs: string, body: string) => formatTableListItem(attrs, body.replace(/<br\s*\/?>/gi, CELL_BREAK_SENTINEL)),
    )
    .replace(/<li\b([^>]*)>/gi, (_m, attrs: string) => {
      const level = parseMarginIndentLevel(attrs)
      const indent = level > 0 ? "\u00A0\u00A0".repeat(level) : ""
      return `${CELL_BREAK_SENTINEL}${indent}${level > 0 ? "◦ " : "• "}`
    })
    .replace(/<\/li>/gi, "")

  // 4) <p> 与 <br> 转为真实换行哨兵
  s = s
    .replace(/<\/p>\s*<p\b[^>]*>/gi, CELL_BREAK_SENTINEL)
    .replace(/<\/?p\b[^>]*>/gi, CELL_BREAK_SENTINEL)
    .replace(/<br\s*\/?>/gi, CELL_BREAK_SENTINEL)

  // 5) 清理连续哨兵与单元格边界多余哨兵
  s = s
    .replace(new RegExp(`${CELL_BREAK_SENTINEL}{2,}`, "g"), CELL_BREAK_SENTINEL)
    .replace(new RegExp(`(\\|[ \\t]*)${CELL_BREAK_SENTINEL}+`, "g"), "$1")
    .replace(new RegExp(`${CELL_BREAK_SENTINEL}+([ \\t]*\\|)`, "g"), "$1")
    .replace(new RegExp(`^${CELL_BREAK_SENTINEL}+|${CELL_BREAK_SENTINEL}+$`, "g"), "")

  // 6) 修复 CJK 标点阻断的 **粗体**（已由 stashCode 保护的代码片段不受影响）
  return fixCjkBoldFlanking(s)
}

function cleanProseSegment(
  text: string,
  allowListIndent: boolean,
  stashCode: (codeSpan: string) => string,
): { text: string; endedWithList: boolean } {
  let s = normalizeSafeInlineTags(text, stashCode)
  let endedWithList = false

  // 转换表格外独立导出的 ul/ol/li 为原生 Markdown 列表项
  if (/<\/?(?:ul|ol|li)\b/i.test(s)) {
    const isOrdered = /<ol\b/i.test(s) && !/<ul\b/i.test(s)
    let itemIdx = 0
    let seenList = allowListIndent
    const emitItem = (attrs: string, body: string) => {
      itemIdx += 1
      const cleanedBody = body.replace(/<br\s*\/?>/gi, "  \n")
      const item = formatProseListItem(attrs, cleanedBody, isOrdered ? itemIdx : null, seenList)
      if (!item) return ""
      seenList = true
      endedWithList = true
      return `\n${item}\n`
    }

    s = s
      .replace(/<li\b([^>]*)>([\s\S]*?)<\/li>\s*(?:<br\s*\/?>\s*)*/gi, (_m, attrs: string, body: string) =>
        emitItem(attrs, body),
      )
      .replace(/<li\b([^>]*)>([^\n<]*)/gi, (_m, attrs: string, body: string) => emitItem(attrs, body))
      .replace(/<\/?(?:ul|ol|li)\b[^>]*>/gi, "\n")
      .replace(/\n{2,}/g, "\n")
      .replace(/^\n+|\n+$/g, "")
  }

  s = s
    .replace(/<\/p>\s*<p\b[^>]*>/gi, "\n\n")
    .replace(/<\/?p\b[^>]*>/gi, "")
    .replace(/<br\s*\/?>/gi, "  \n")

  return { text: fixCjkBoldFlanking(s), endedWithList }
}

const CODE_SPAN_OPEN = "\uE001"
const CODE_SPAN_CLOSE = "\uE002"

function cleanLineOutsideCode(
  line: string,
  isTableRow: boolean,
  allowListIndent: boolean,
): { text: string; endedWithList: boolean } {
  const savedCode: string[] = []
  const stashCode = (codeSpan: string) => {
    const idx = savedCode.length
    savedCode.push(codeSpan)
    return `${CODE_SPAN_OPEN}${idx}${CODE_SPAN_CLOSE}`
  }
  const masked = line.replace(/`+[^`]*`+/g, (codeSpan) => stashCode(codeSpan))

  const cleaned = isTableRow
    ? { text: cleanTableSegment(masked, stashCode), endedWithList: false }
    : cleanProseSegment(masked, allowListIndent, stashCode)

  if (!savedCode.length) return cleaned
  return {
    text: cleaned.text.replace(
      new RegExp(`${CODE_SPAN_OPEN}(\\d+)${CODE_SPAN_CLOSE}`, "g"),
      (_m, idx: string) => savedCode[Number(idx)] ?? "",
    ),
    endedWithList: cleaned.endedWithList,
  }
}

function hasClosingCallout(lines: string[], startIndex: number): boolean {
  let inFence = false
  let fenceChar = ""
  let fenceLen = 0
  for (let i = startIndex + 1; i < lines.length; i += 1) {
    const line = lines[i]
    const fence = /^\s*(`{3,}|~{3,})/.exec(line)
    if (fence) {
      if (!inFence) {
        inFence = true
        fenceChar = fence[1][0]
        fenceLen = fence[1].length
      } else if (fence[1][0] === fenceChar && fence[1].length >= fenceLen && /^\s*(`{3,}|~{3,})\s*$/.test(line)) {
        inFence = false
      }
      continue
    }
    if (!inFence && /^\s*:{3,}\s*$/.test(line)) {
      return true
    }
  }
  return false
}

function formatPreCodeBlock(lang: string, rawInner: string): string[] {
  const code = decodeBasicEntities(rawInner.replace(/<br\s*\/?>/gi, "\n")).replace(/^\n+|\n+$/g, "")
  const safeLang = lang.replace(/[^a-zA-Z0-9_+#.-]/g, "")
  const runs = code.match(/`+/g)
  const maxRun = runs ? Math.max(...runs.map((r) => r.length)) : 0
  const fence = "`".repeat(Math.max(3, maxRun + 1))
  return [`${fence}${safeLang}`, ...code.split("\n"), fence]
}

/**
 * 清洗外部导出文档（钉钉文档 / 语雀等常见在线文档）里常见的无害 HTML、独立列表、
 * `<pre><code>` 块、`:::` 提示容器及 CJK 标点粗体边界；
 * 跳过围栏代码块与行内代码，并始终关闭 rehype-raw 守住 XSS 边界。
 */
export function sanitizeExportedMarkdown(raw: string): string {
  const lines = raw.replace(/\r\n?/g, "\n").split("\n")
  let fenced = false
  let fenceChar = ""
  let fenceLen = 0
  let inCallout = false
  let prevWasList = false
  const out: string[] = []

  for (let i = 0; i < lines.length; i += 1) {
    const line = lines[i]

    // 1) 围栏代码块原样保留
    const fence = /^\s*(`{3,}|~{3,})/.exec(line)
    if (fence) {
      if (!fenced) {
        fenced = true
        fenceChar = fence[1][0]
        fenceLen = fence[1].length
      } else if (fence[1][0] === fenceChar && fence[1].length >= fenceLen && /^\s*(`{3,}|~{3,})\s*$/.test(line)) {
        fenced = false
      }
      prevWasList = false
      out.push(inCallout ? `> ${line}` : line)
      continue
    }
    if (fenced) {
      out.push(inCallout ? `> ${line}` : line)
      continue
    }

    // 2) `:::` 提示容器块转为标准 blockquote
    if (inCallout && /^\s*:{3,}\s*$/.test(line)) {
      inCallout = false
      prevWasList = false
      out.push("")
      continue
    }
    if (!inCallout) {
      const openCallout = /^\s*:{3,}\s*([a-zA-Z0-9_-]*)(?:\s+(.*))?\s*$/.exec(line)
      if (openCallout && hasClosingCallout(lines, i)) {
        inCallout = true
        prevWasList = false
        const kind = (openCallout[1] ?? "").toLowerCase()
        const customTitle = (openCallout[2] ?? "").trim()
        const heading = customTitle || CALLOUT_LABELS[kind] || openCallout[1] || ""
        if (heading) {
          out.push(`> **${heading}**`)
          out.push(">")
        }
        continue
      }
    }

    const isTableRow = /^\s*\|/.test(line)

    // 3) 表格外的 <pre><code>...</code></pre> 转为标准围栏代码块（支持单行与跨行）
    if (!isTableRow && /<pre\b[^>]*>\s*<code\b/i.test(line)) {
      const singleLine =
        /^(.*?)<pre\b[^>]*>\s*<code(?:\s+[^>]*\bclass\s*=\s*["'](?:language-)?([^"'\s]+)["'])?[^>]*>([\s\S]*?)<\/code>\s*<\/pre>(.*)$/i.exec(
          line,
        )
      if (singleLine) {
        const [, before, lang = "", body, after] = singleLine
        if (before.trim()) out.push(cleanLineOutsideCode(before, false, prevWasList).text)
        const blockLines = formatPreCodeBlock(lang, body)
        for (const bl of blockLines) out.push(inCallout ? `> ${bl}` : bl)
        if (after.trim()) out.push(cleanLineOutsideCode(after, false, false).text)
        prevWasList = false
        continue
      }

      const openMatch =
        /^(.*?)<pre\b[^>]*>\s*<code(?:\s+[^>]*\bclass\s*=\s*["'](?:language-)?([^"'\s]+)["'])?[^>]*>([\s\S]*)$/i.exec(
          line,
        )
      if (openMatch) {
        const [, before, lang = "", firstChunk] = openMatch
        const chunks = [firstChunk]
        let endIdx = -1
        let after = ""
        for (let j = i + 1; j < lines.length; j += 1) {
          const closeMatch = /^([\s\S]*?)<\/code>\s*<\/pre>(.*)$/i.exec(lines[j])
          if (closeMatch) {
            chunks.push(closeMatch[1])
            after = closeMatch[2]
            endIdx = j
            break
          }
          chunks.push(lines[j])
        }
        if (endIdx !== -1) {
          if (before.trim()) out.push(cleanLineOutsideCode(before, false, prevWasList).text)
          const blockLines = formatPreCodeBlock(lang, chunks.join("\n"))
          for (const bl of blockLines) out.push(inCallout ? `> ${bl}` : bl)
          if (after.trim()) out.push(cleanLineOutsideCode(after, false, false).text)
          prevWasList = false
          i = endIdx
          continue
        }
      }
    }

    const { text: cleaned, endedWithList } = cleanLineOutsideCode(line, isTableRow, prevWasList)
    const isMarkdownList = /^\s*(?:[-*+]|\d+\.)\s+/.test(cleaned)
    prevWasList = endedWithList || isMarkdownList
    if (inCallout) {
      for (const sub of cleaned.split("\n")) {
        out.push(sub.trim() ? `> ${sub}` : ">")
      }
    } else {
      out.push(cleaned)
    }
  }
  return out.join("\n")
}

interface MdastNode {
  type: string
  value?: string
  children?: MdastNode[]
}

function splitSentinelInChildren(children: MdastNode[]): MdastNode[] {
  const next: MdastNode[] = []
  for (const child of children) {
    if (child.type === "text" && typeof child.value === "string" && child.value.includes(CELL_BREAK_SENTINEL)) {
      const parts = child.value.split(CELL_BREAK_SENTINEL)
      parts.forEach((part, index) => {
        if (part) next.push({ type: "text", value: part })
        if (index < parts.length - 1) next.push({ type: "break" })
      })
    } else {
      if (Array.isArray(child.children)) {
        child.children = splitSentinelInChildren(child.children)
      }
      next.push(child)
    }
  }
  return next
}

/** 将表格单元格内的换行哨兵还原为 mdast break 节点（渲染为原生 <br />） */
function remarkCellLineBreaks() {
  return (tree: MdastNode) => {
    const walk = (node: MdastNode) => {
      if (!Array.isArray(node.children)) return
      if (node.type === "tableCell") {
        node.children = splitSentinelInChildren(node.children)
        return
      }
      for (const child of node.children) walk(child)
    }
    walk(tree)
  }
}

function FencedCodeBlock({ language, code }: { language: string; code: string }) {
  const [copied, setCopied] = useState(false)
  const syncSegments = useMemo(() => highlightCodeSync(code, language), [code, language])
  const [asyncSegments, setAsyncSegments] = useState<{
    code: string
    language: string
    segments: HighlightSegment[] | null
  } | null>(null)

  useEffect(() => {
    if (syncSegments || !hasLazyHighlighter(language)) {
      setAsyncSegments(null)
      return
    }
    let cancelled = false
    setAsyncSegments(null)
    void highlightCodeAsync(code, language)
      .then((segments) => {
        if (!cancelled) setAsyncSegments({ code, language, segments })
      })
      .catch(() => {
        if (!cancelled) setAsyncSegments(null)
      })
    return () => {
      cancelled = true
    }
  }, [code, language, syncSegments])

  const matchedAsync =
    asyncSegments && asyncSegments.code === code && asyncSegments.language === language
      ? asyncSegments.segments
      : null
  const segments = syncSegments ?? matchedAsync

  const copy = async () => {
    const result = await copyToClipboard(code)
    if (result.ok) {
      setCopied(true)
      window.setTimeout(() => setCopied(false), 1500)
    }
  }
  return (
    <div
      onDoubleClick={(e) => e.stopPropagation()}
      className="md-wide-block my-4 overflow-hidden rounded-lg border border-border bg-surface-muted/55"
    >
      <div className="flex h-8 items-center justify-between border-b border-border/70 bg-surface-muted/75 px-3">
        <span className="font-mono text-[11px] text-text-muted">{language || "text"}</span>
        <button
          type="button"
          onClick={() => void copy()}
          aria-label={copied ? "已复制代码" : "复制代码"}
          className="inline-flex cursor-pointer items-center gap-1 rounded px-1.5 py-0.5 text-[11px] text-text-muted transition-colors hover:bg-surface hover:text-text-primary"
        >
          {copied ? <Check className="size-3 text-success" aria-hidden /> : <Copy className="size-3" aria-hidden />}
          <span>{copied ? "已复制" : "复制"}</span>
        </button>
      </div>
      <pre className="m-0 max-w-full overflow-x-auto bg-transparent p-3.5 font-mono text-[13px] leading-6 text-text-primary">
        <code className="bg-transparent p-0 font-mono text-inherit">
          {segments
            ? segments.map((seg, idx) =>
                seg.className ? (
                  <span key={idx} className={seg.className}>
                    {seg.text}
                  </span>
                ) : (
                  seg.text
                ),
              )
            : code}
        </code>
      </pre>
    </div>
  )
}

function ReadImage({ src, alt }: { src?: string; alt?: string }) {
  const [broken, setBroken] = useState(false)
  const [open, setOpen] = useState(false)
  if (!src || broken) {
    return <span className="inline-block rounded bg-surface-muted px-2 py-0.5 text-xs text-text-muted">图片暂无法显示{alt ? `：${alt}` : ""}</span>
  }
  return (
    <>
      <button
        type="button"
        aria-label={`查看图片：${alt || "图片"}`}
        onClick={() => setOpen(true)}
        className="my-3 inline-block max-w-full cursor-zoom-in overflow-hidden rounded-lg border border-border/80 bg-background align-middle focus-visible:outline-2 focus-visible:outline-primary"
      >
        <img
          src={src}
          alt={alt || ""}
          loading="lazy"
          decoding="async"
          referrerPolicy="no-referrer"
          onError={() => {
            setBroken(true)
            setOpen(false)
          }}
          className="m-0 block max-h-[480px] max-w-full object-contain"
        />
      </button>
      {open && <ImageLightbox src={src} alt={alt || "图片"} onClose={() => setOpen(false)} />}
    </>
  )
}

function extractPlainText(children: ReactNode): string {
  if (typeof children === "string" || typeof children === "number") return String(children)
  if (Array.isArray(children)) return children.map(extractPlainText).join("")
  if (isValidElement<{ children?: ReactNode }>(children)) {
    return extractPlainText(children.props.children)
  }
  return ""
}

function hasCellLineBreak(children: ReactNode): boolean {
  if (typeof children === "string") return children.includes("\n")
  if (Array.isArray(children)) return children.some(hasCellLineBreak)
  if (isValidElement<{ children?: ReactNode }>(children)) {
    if (children.type === "br") return true
    return hasCellLineBreak(children.props.children)
  }
  return false
}

const baseComponents: Components = {
  h1: ({ children }) => <h1 className="mb-3 mt-6 scroll-mt-4 text-2xl font-bold leading-snug tracking-tight text-text-primary first:mt-0">{children}</h1>,
  h2: ({ children }) => <h2 className="mb-2.5 mt-6 scroll-mt-4 text-xl font-semibold leading-snug text-text-primary first:mt-0">{children}</h2>,
  h3: ({ children }) => <h3 className="mb-2 mt-5 scroll-mt-4 text-base font-semibold leading-snug text-text-primary first:mt-0">{children}</h3>,
  h4: ({ children }) => <h4 className="mb-1.5 mt-4 scroll-mt-4 text-sm font-semibold leading-snug text-text-primary first:mt-0">{children}</h4>,
  h5: ({ children }) => <h5 className="mb-1 mt-3.5 scroll-mt-4 text-sm font-medium text-text-primary first:mt-0">{children}</h5>,
  h6: ({ children }) => <h6 className="mb-1 mt-3 scroll-mt-4 text-xs font-medium text-text-secondary first:mt-0">{children}</h6>,
  p: ({ children }) => <p className="my-3 text-[15px] leading-7 text-text-primary">{children}</p>,
  ul: ({ children, className }) => (
    <ul className={cn("my-2.5 space-y-1 text-[15px] leading-7 text-text-primary", className?.includes("contains-task-list") ? "list-none pl-1" : "list-disc pl-5")}>
      {children}
    </ul>
  ),
  ol: ({ children }) => <ol className="my-2.5 list-decimal space-y-1 pl-5 text-[15px] leading-7 text-text-primary">{children}</ol>,
  li: ({ children, className }) => (
    <li className={cn("leading-7 [&_ol]:my-1 [&_p]:my-1 [&_ul]:my-1", className?.includes("task-list-item") && "flex items-baseline gap-2")}>
      {children}
    </li>
  ),
  blockquote: ({ children }) => (
    <blockquote className="my-3.5 rounded-r-md border-l-3 border-border-strong bg-surface-muted/40 py-1.5 pl-4 pr-3 text-text-secondary [&_p]:my-1 [&_p]:text-text-secondary">
      {children}
    </blockquote>
  ),
  hr: () => <hr className="my-6 border-border/80" />,
  a: ({ href, children }) => (
    <a
      href={href || undefined}
      target={/^https?:\/\//i.test(href ?? "") ? "_blank" : undefined}
      rel={/^https?:\/\//i.test(href ?? "") ? "noreferrer" : undefined}
      className="text-primary underline decoration-primary/40 underline-offset-2 transition-colors hover:decoration-primary"
    >
      {children}
    </a>
  ),
  img: ({ src, alt }) => <ReadImage key={src} src={src} alt={alt} />,
  table: ({ children }) => (
    <div
      tabIndex={0}
      role="region"
      aria-label="数据表格"
      className="md-wide-block my-4 max-w-full overflow-x-auto rounded-lg border border-border focus-visible:outline-2 focus-visible:outline-primary"
    >
      <table className="w-full border-separate border-spacing-0 text-left text-sm text-text-primary">{children}</table>
    </div>
  ),
  thead: ({ children }) => <thead className="bg-surface-muted/70 text-text-primary">{children}</thead>,
  tbody: ({ children }) => <tbody className="[&_tr:last-child_td]:border-b-0">{children}</tbody>,
  tr: ({ children }) => <tr className="transition-colors hover:bg-surface-muted/30">{children}</tr>,
  th: ({ children, style }) => {
    const len = extractPlainText(children).trim().length
    const isShort = len <= 12 && !hasCellLineBreak(children)
    return (
      <th
        style={style}
        className={cn(
          "border-b border-r border-border px-3 py-2 font-medium text-text-primary last:border-r-0",
          isShort ? "min-w-[5rem] whitespace-nowrap" : "min-w-[7rem] max-w-[16rem]",
        )}
      >
        {children}
      </th>
    )
  },
  td: ({ children, style }) => {
    const len = extractPlainText(children).trim().length
    const multiline = hasCellLineBreak(children)
    const widthClass = !multiline && len <= 12
      ? "min-w-[4.5rem] whitespace-nowrap"
      : !multiline && len <= 36
        ? "min-w-[8rem]"
        : "min-w-[13rem] max-w-[28rem]"
    return (
      <td
        style={style}
        className={cn(
          "border-b border-r border-border/80 px-3 py-2 align-top text-text-secondary last:border-r-0 [&_a]:break-all [&_code]:[overflow-wrap:anywhere] [&_img]:max-h-40",
          widthClass,
        )}
      >
        {children}
      </td>
    )
  },
  pre: ({ children }) => {
    if (isValidElement<{ className?: string; children?: ReactNode }>(children)) {
      const className = children.props.className ?? ""
      const lang = /language-([^\s]+)/.exec(className)?.[1] ?? ""
      const rawCode = extractPlainText(children.props.children).replace(/\n$/, "")
      if (lang.toLowerCase() === "mermaid") {
        return <MermaidBlock code={rawCode} />
      }
      return <FencedCodeBlock language={lang} code={rawCode} />
    }
    return <pre className="md-wide-block my-4 max-w-full overflow-x-auto rounded-lg border border-border bg-surface-muted/55 p-3.5 font-mono text-[13px] leading-6">{children}</pre>
  },
  code: ({ children, className }) => (
    <code className={cn("rounded bg-surface-muted px-1.5 py-0.5 font-mono text-[0.86em] text-text-primary", className)}>
      {children}
    </code>
  ),
  input: ({ type, checked }) =>
    type === "checkbox" ? (
      <input type="checkbox" checked={!!checked} readOnly tabIndex={-1} className="pointer-events-none size-3.5 shrink-0 accent-primary" />
    ) : null,
}

const remarkPlugins = [remarkGfm, remarkCellLineBreaks]

/** 知识库文档只读阅读渲染：支持 GFM 响应式表格、语法高亮代码块、模块化 Mermaid 图表，并安全清洗外部导出文档的残留 HTML */
export function KnowledgeMarkdown({ content, onDoubleClick, className, onEditLink }: {
  content: string
  onDoubleClick?: () => void
  className?: string
  onEditLink?: () => void
}) {
  const cleaned = useMemo(() => sanitizeExportedMarkdown(content), [content])
  const components = useMemo<Components>(() => {
    if (!onEditLink) return baseComponents
    return {
      ...baseComponents,
      a: ({ href, children }) =>
        href === "#edit" ? (
          <button
            type="button"
            onClick={onEditLink}
            className="cursor-pointer text-text-muted no-underline hover:text-primary"
          >
            {children}
          </button>
        ) : (
          <a
            href={href || undefined}
            target={/^https?:\/\//i.test(href ?? "") ? "_blank" : undefined}
            rel={/^https?:\/\//i.test(href ?? "") ? "noreferrer" : undefined}
            className="text-primary underline decoration-primary/40 underline-offset-2 transition-colors hover:decoration-primary"
          >
            {children}
          </a>
        ),
    }
  }, [onEditLink])

  return (
    <div
      data-doc-body
      onDoubleClick={onDoubleClick}
      className={cn("min-w-0 max-w-none break-words select-text", className)}
    >
      <Markdown remarkPlugins={remarkPlugins} components={components}>
        {cleaned}
      </Markdown>
    </div>
  )
}
