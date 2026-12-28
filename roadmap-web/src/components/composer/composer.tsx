import * as React from "react"
import { Bot, ImagePlus, Send, Undo2 } from "lucide-react"
import { toast } from "sonner"
import { errorToast } from "@/lib/error-toast"
import { isIMEComposing } from "@/lib/ime"
import { cn } from "@/lib/utils"
import {
  useDirectSend,
  useStartAgentTurn,
  type ConsoleMessageInput,
} from "@/api/queries"
import { ApiError } from "@/api/client"
import type { InboxItem, Subscription } from "@/types/api"
import { Button } from "@/components/ui/button"
import { Textarea } from "@/components/ui/input"
import { QueuedMessages, type QueuedAgentMessage } from "./queued-messages"
import { ImagePreviews } from "./image-previews"

const DIRECT_UNDO_MS = 1500
const IMAGE_TYPES = new Set(["image/png", "image/jpeg", "image/gif", "image/webp"])

/**
 * 单一对话框（D5）：
 * - Enter：给 Agent，忙时排队；在输入框上方选择消息立即干预当前轮次
 * - Shift+Enter：换行（保持 IM 肌肉记忆）
 * - ⌘/Ctrl+Enter：直发对方，1.5s 本地撤销窗
 */
export function UnifiedComposer({
  subscription,
  activeItem,
  queuedMessages = [],
  agentOnly = false,
  roadmap = false,
  inputRef,
}: {
  subscription: Subscription
  /** 当前订阅正在处理的轮次，用于排队提示和显式干预 */
  activeItem: InboxItem | null
  queuedMessages?: QueuedAgentMessage[]
  agentOnly?: boolean
  /** 路线图预览：界面称呼统一为 Stand */
  roadmap?: boolean
  /** 从别处把光标放进输入框 */
  inputRef?: React.Ref<HTMLTextAreaElement>
}) {
  const agent = roadmap ? "Stand" : "Agent"
  const toAgent = roadmap ? "交给 Stand" : "给 Agent"
  const inputId = React.useId()
  const [text, setText] = React.useState("")
  const [images, setImages] = React.useState<File[]>([])
  const [pendingDirect, setPendingDirect] = React.useState<ConsoleMessageInput | null>(null)
  const directTimer = React.useRef<ReturnType<typeof setTimeout> | null>(null)
  const fileInput = React.useRef<HTMLInputElement>(null)
  const currentSubscription = React.useRef(subscription.id)
  currentSubscription.current = subscription.id

  const agentTurn = useStartAgentTurn(subscription.id)
  const direct = useDirectSend(subscription.id)

  // 切订阅时丢弃未提交状态
  React.useEffect(() => {
    setText("")
    setImages([])
    setPendingDirect(null)
    if (directTimer.current) clearTimeout(directTimer.current)
  }, [subscription.id])

  React.useEffect(
    () => () => {
      if (directTimer.current) clearTimeout(directTimer.current)
    },
    [],
  )

  const busy = agentTurn.isPending || direct.isPending
  const frozen = busy || !!pendingDirect
  const hasInput = !!text.trim() || images.length > 0

  const addImages = (files: File[]) => {
    if (frozen) return
    if (files.some((file) => !IMAGE_TYPES.has(file.type))) {
      errorToast("请选择 PNG、JPEG、GIF 或 WebP 图片")
      return
    }
    if (files.some((file) => file.size > 10 * 1024 * 1024)) {
      errorToast("每张图片不能超过 10 MiB")
      return
    }
    if (images.length + files.length > 6) {
      errorToast("每次最多添加 6 张图片")
      return
    }
    setImages((current) => [...current, ...files])
  }

  const submitToAgent = () => {
    const content = text.trim()
    if (!hasInput || frozen) return
    const submittedTo = subscription.id
    agentTurn.mutate(images.length ? { content, images } : content, {
      onSuccess: () => {
        if (currentSubscription.current !== submittedTo) return
        setText("")
        setImages([])
        toast.success(activeItem ? "已加入队列" : `已交给 ${agent}`)
      },
      onError: (err) => errorToast(`发起失败：${err.message}`),
    })
  }

  const stageDirectSend = () => {
    const content = text.trim()
    if (!hasInput || frozen) return
    // 1.5s 撤销窗：超时才真正出手
    const message = { content, images }
    const submittedTo = subscription.id
    setPendingDirect(message)
    setText("")
    setImages([])
    directTimer.current = setTimeout(() => {
      direct.mutate(images.length ? message : content, {
        onSuccess: () => toast.success("已直发"),
        onError: (err) => {
          if (currentSubscription.current === submittedTo && !(err instanceof ApiError && err.details?.accepted)) {
            setText(content)
            setImages(message.images) // 受理前失败恢复草稿；受理后去原记录核对
          }
          errorToast(`直发失败：${err.message}`)
        },
        onSettled: () => { if (currentSubscription.current === submittedTo) setPendingDirect(null) },
      })
    }, DIRECT_UNDO_MS)
  }

  const undoDirect = () => {
    if (directTimer.current) clearTimeout(directTimer.current)
    if (pendingDirect) { setText(pendingDirect.content); setImages(pendingDirect.images ?? []) }
    setPendingDirect(null)
  }

  const onKeyDown = (e: React.KeyboardEvent<HTMLTextAreaElement>) => {
    if (e.key !== "Enter") return
    if (isIMEComposing(e)) return
    if (e.shiftKey) return // Shift+Enter = 换行
    e.preventDefault()
    if (e.metaKey || e.ctrlKey) {
      if (!agentOnly) stageDirectSend()
    } else {
      submitToAgent()
    }
  }

  return (
    <div className={cn("shrink-0 bg-background px-4 pb-3 pt-2 sm:px-6", !agentOnly && "max-[1140px]:pb-16")}>
      <div className="mx-auto max-w-conversation-input">
        {pendingDirect && (
          <div
            role="status"
            className="mb-2 flex items-center gap-2 rounded-md bg-warning-soft px-3 py-1.5 text-xs text-warning"
          >
            <span className="min-w-0 flex-1 truncate">
              即将直发：{pendingDirect.content}{pendingDirect.images?.length ? ` · ${pendingDirect.images.length} 张图片（文件附件）` : ""}
            </span>
            <button
              type="button"
              onClick={undoDirect}
              className="flex shrink-0 cursor-pointer items-center gap-1 font-medium underline-offset-2 hover:underline"
            >
              <Undo2 className="h-3 w-3" aria-hidden />
              撤销
            </button>
          </div>
        )}
        <QueuedMessages messages={queuedMessages} target={activeItem} />
        <div className="relative rounded-2xl bg-surface-muted/70 focus-within:outline-2 focus-within:outline-primary/50">
          <label htmlFor={inputId} className="sr-only">
            {agentOnly ? "问助理" : `${toAgent} 或直发`}
          </label>
          <Textarea
            ref={inputRef}
            id={inputId}
            rows={2}
            value={text}
            onChange={(e) => setText(e.target.value)}
            onKeyDown={onKeyDown}
            disabled={frozen}
            onPaste={(e) => {
              const items = Array.from(e.clipboardData.items ?? [])
              const files = items.filter((item) => item.kind === "file").map((item) => item.getAsFile()).filter((file): file is File => file !== null)
              if (!files.length) return
              e.preventDefault()
              addImages(files)
            }}
            placeholder={
              agentOnly
                ? "问助理…"
                : activeItem
                ? `补充任务，或告诉 ${agent} 接下来做什么…`
                : roadmap ? "交给 Stand" : "问 Agent 或让它处理；要代发请明确说“发群里”"
            }
            className="block min-h-[76px] rounded-2xl border-0 bg-transparent px-4 pb-2 pt-3 focus-visible:outline-none"
          />
          {images.length > 0 && <div className="px-4 pb-2">
            <ImagePreviews images={images} onRemove={frozen ? undefined : (index) => setImages((current) => current.filter((_, i) => i !== index))} />
            {!agentOnly && <p className="mt-1 text-[11px] text-text-muted">{toAgent} 可分析图片；直发会发送为文件附件</p>}
          </div>}
          <div className="flex items-center justify-between gap-2 px-3 pb-2">
            <div className="flex items-center gap-1">
            <input ref={fileInput} type="file" multiple accept="image/png,image/jpeg,image/gif,image/webp" className="sr-only" aria-label="选择图片" disabled={frozen} onChange={(e) => { addImages(Array.from(e.target.files ?? [])); e.target.value = "" }} />
            <Button variant="ghost" size="sm" className="h-11 w-11 rounded-full p-0 text-text-muted" onClick={() => fileInput.current?.click()} disabled={frozen} aria-label="添加图片" title="添加图片，也可直接粘贴截图">
              <ImagePlus className="h-4 w-4" aria-hidden />
            </Button>
            {!agentOnly && <Button
              variant="ghost"
              size="sm"
              className="h-11 rounded-full px-3 text-text-muted active:bg-surface-muted"
              onClick={stageDirectSend}
              loading={direct.isPending}
              disabled={!hasInput || frozen}
              aria-label="直发对方"
            >
              <Send className="h-3.5 w-3.5" aria-hidden />
              直发
            </Button>}
            </div>
            <Button
              size="sm"
              className="h-11 rounded-full px-4 active:bg-primary/80"
              onClick={submitToAgent}
              loading={agentTurn.isPending}
              disabled={!hasInput || frozen}
              aria-label={toAgent}
              title={roadmap ? "Enter 交给 Stand · Shift+Enter 换行 · ⌘Enter 直发对方" : undefined}
            >
              <Bot className="h-3.5 w-3.5" aria-hidden />
              {toAgent}
            </Button>
          </div>
        </div>
        {/* 路线图里快捷键只在按钮的悬停提示里 */}
        {!agentOnly && !roadmap && <p className="mt-1.5 px-3 text-[11px] text-text-muted">
          Enter {activeItem ? `排队${toAgent}` : `${toAgent}（默认不发群）`} · Shift+Enter 换行 ·
          ⌘Enter 直发对方 · 可粘贴图片
        </p>}
      </div>
    </div>
  )
}

/** Runtime 底部 composer：引导当前执行轮次 */
export function InstructionComposer({
  onSubmit,
  pending,
  disabled,
  disabledReason,
}: {
  onSubmit: (content: string) => void
  pending: boolean
  disabled?: boolean
  disabledReason?: string
}) {
  const [content, setContent] = React.useState("")

  const submit = () => {
    const trimmed = content.trim()
    if (!trimmed) return
    onSubmit(trimmed)
    setContent("")
  }

  return (
    <div className="shrink-0 bg-surface px-4 py-3">
      <label
        htmlFor="instruction-composer"
        className="mb-1 block text-xs font-medium text-text-muted"
      >
        引导 · 注入当前执行轮次（打断并重新决策）
      </label>
      <div className="flex items-end gap-2">
        <Textarea
          id="instruction-composer"
          rows={2}
          value={content}
          onChange={(e) => setContent(e.target.value)}
          onKeyDown={(e) => {
            if (isIMEComposing(e)) return
            if (e.key === "Enter" && !e.shiftKey) {
              e.preventDefault()
              submit()
            }
          }}
          disabled={disabled}
          placeholder={
            disabled
              ? (disabledReason ?? "当前没有可干预的处理轮次")
              : "例如：简短点，不要提 MR。Enter 提交"
          }
          className="min-h-[52px] font-mono text-xs"
        />
        <Button
          onClick={submit}
          loading={pending}
          disabled={disabled || !content.trim()}
          aria-label="注入引导"
        >
          注入
        </Button>
      </div>
    </div>
  )
}
