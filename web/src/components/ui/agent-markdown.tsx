import { useState } from "react"
import Markdown, { defaultUrlTransform, type Components } from "react-markdown"
import remarkGfm from "remark-gfm"
import { cn } from "@/lib/utils"
import { MarkdownCodeBlock } from "./code-block"
import { CopyButton } from "./copy-button"
import { ImageLightbox } from "./image-lightbox"

export function agentImageURL(source: string, itemId?: string): string {
  if (!source || source.startsWith("//")) return ""
  if (/^https?:\/\//i.test(source)) return defaultUrlTransform(source)
  const local = !/^[a-z][a-z0-9+.-]*:/i.test(source) || /^file:\/\//i.test(source) || /^[a-z]:[\\/]/i.test(source)
  if (!local || source.startsWith("#") || !itemId) return ""
  return `/api/inbox/${encodeURIComponent(itemId)}/image?source=${encodeURIComponent(source)}`
}

function isImageLink(source: string): boolean {
  return /\.(png|jpe?g|gif|webp)$/i.test(source.split(/[?#]/)[0])
}

function MarkdownImage({ src, alt }: { src: string; alt: string }) {
  const [failed, setFailed] = useState(false)
  const [attempt, setAttempt] = useState(0)
  const [open, setOpen] = useState(false)
  if (!src) return <span className="text-text-muted">图片暂时不可用{alt ? `：${alt}` : ""}</span>
  if (failed) return <span role="status" className="my-2 inline-flex max-w-full flex-wrap items-center gap-2 text-xs text-text-muted">
    图片暂时不可用{alt ? `：${alt}` : ""}
    <button type="button" className="text-primary hover:underline" onClick={() => { setFailed(false); setAttempt((value) => value + 1) }}>重新加载图片</button>
  </span>
  return <>
    <button type="button" aria-label={`查看图片：${alt || "图片"}`} className="my-2 block max-w-full cursor-zoom-in overflow-hidden rounded-lg border border-border bg-background" onClick={() => setOpen(true)}>
      <img key={`${src}-${attempt}`} src={src} alt={alt || "图片"} onError={() => { setFailed(true); setOpen(false) }} referrerPolicy="no-referrer" loading="lazy" decoding="async" className="m-0 max-h-[420px] max-w-full object-contain" />
    </button>
    {open && <ImageLightbox src={src} alt={alt || "图片"} onClose={() => setOpen(false)} />}
  </>
}

const agentMarkdownComponents: Components = {
  pre: MarkdownCodeBlock,
  img: ({ src, alt }) => <MarkdownImage key={src} src={src ?? ""} alt={alt ?? ""} />,
  a: ({ href, children }) => {
    if (href && (isImageLink(href) || /^\/api\/inbox\/[^/]+\/image\?source=/.test(href))) {
      return <MarkdownImage key={href} src={href} alt={typeof children === "string" ? children : "图片"} />
    }
    return <a href={href || undefined} target={/^https?:\/\//i.test(href ?? "") ? "_blank" : undefined} rel="noreferrer">{children}</a>
  },
}

/** Read-only Markdown presentation; editing/sending always uses original text. */
export function AgentMarkdown({ content, itemId, className }: { content: string; itemId?: string; className?: string }) {
  return <div className={cn("prose prose-neutral dark:prose-invert min-w-0 max-w-none break-words text-sm leading-relaxed text-text-primary select-text prose-p:my-2 prose-p:whitespace-pre-wrap prose-strong:text-text-primary prose-a:text-primary prose-code:rounded prose-code:bg-surface-muted prose-code:px-1 prose-code:before:content-none prose-code:after:content-none prose-pre:max-w-full prose-pre:overflow-x-auto prose-pre:bg-surface-muted prose-pre:text-text-primary", className)}>
    <Markdown remarkPlugins={[remarkGfm]} urlTransform={(url, key, node) => {
      if (key === "src" || (node.tagName === "a" && isImageLink(url))) return agentImageURL(url, itemId)
      return defaultUrlTransform(url)
    }} components={agentMarkdownComponents}>{content}</Markdown>
    <CopyButton text={content} showLabel className="not-prose -ml-1.5 align-middle" />
  </div>
}
