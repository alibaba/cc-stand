import ReactMarkdown from "react-markdown"
import remarkGfm from "remark-gfm"
import { MarkdownCodeBlock } from "@/components/ui/code-block"

/** Operator notes: no images, HTML, local resources or implicit source reads. */
export function ReviewBasis({ basis }: { basis?: string }) {
  if (!basis?.trim()) return null
  return (
    <details open className="mt-2 min-w-0 rounded-md border border-border/60 bg-surface px-3 py-2">
      <summary className="cursor-pointer text-xs font-medium text-text-secondary focus-visible:outline-primary">
        AI 生成依据
        <span className="ml-2 font-normal text-text-muted">仅供审核，不随回复发送</span>
      </summary>
      <div className="prose prose-sm dark:prose-invert mt-2 max-w-none break-words text-text-secondary select-text [&_pre]:max-w-full [&_pre]:overflow-x-auto [&_a]:break-all">
        <ReactMarkdown
          remarkPlugins={[remarkGfm]}
          skipHtml
          urlTransform={(url) => /^(https?:\/\/|file:|\/(?!\/)|\.{1,2}\/)/i.test(url) ? url : ""}
          components={{
            pre: MarkdownCodeBlock,
            img: ({ alt }) => <span>{alt ? `[图片：${alt}]` : "[图片]"}</span>,
            a: ({ href, children }) => href && /^https?:\/\//i.test(href)
              ? <a href={href} target="_blank" rel="noopener noreferrer">{children}</a>
              : <span>{children}{href && <>（<code className="break-all">{href}</code>）</>}</span>,
          }}
        >
          {basis}
        </ReactMarkdown>
      </div>
    </details>
  )
}
