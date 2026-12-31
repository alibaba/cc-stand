import * as React from "react"
import { AtSign, Bot, ImagePlus, Send, Undo2, X } from "lucide-react"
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
import { StandPicker, type Recipient } from "./stand-picker"
import { ImagePreviews } from "./image-previews"
import { useSendStandChat } from "@/stand/chat"
import { usePaneEditor } from "@/workspace/editing"
import { InvitePrompt } from "@/a2ui/InvitePrompt"

const DIRECT_UNDO_MS = 1500
const IMAGE_TYPES = new Set(["image/png", "image/jpeg", "image/gif", "image/webp"])

/**
 * 单一对话框（D5）：
 * - Enter：交给 Stand，优先补充当前任务，仍在排队时可手动调整方向
 * - Shift+Enter：换行（保持 IM 肌肉记忆）
 * - ⌘/Ctrl+Enter：直发对方，1.5s 本地撤销窗
 * 和 Stand 的对话也用它（传 stand）：只有「发送」，没有 @ 和直发。
 */
export function UnifiedComposer({
  subscription,
  stand,
  activeItem,
  queuedMessages = [],
  agentOnly: agentOnlyProp = false,
  compact = false,
}: {
  subscription?: Subscription
  /** 和这个 Stand 的对话：话发给它，不属于任何钉钉对话 */
  stand?: { id: string; name: string }
  /** 默认通道的活跃轮次，仅用于输入提示。各排队项持有独立的引导目标 */
  activeItem: InboxItem | null
  queuedMessages?: QueuedAgentMessage[]
  agentOnly?: boolean
  compact?: boolean
}) {
  const agentOnly = agentOnlyProp || !!stand
  const toAgent = stand ? "发送" : "交给 Stand"
  const scopeId = stand ? `stand:${stand.id}` : `conversation:${subscription?.id ?? ""}`
  const inputId = React.useId()
  const [text, setText] = React.useState("")
  const [recipient, setRecipient] = React.useState<Recipient>()
  const directLabel = subscription?.source?.type === "group" ? "直发群聊" :
    subscription?.name && !subscription.owner_name ? "直发给" + subscription.name : "直发对方"
  const agentLabel = recipient ? "交给 " + recipient.label : toAgent
  const [picking, setPicking] = React.useState(false)
  const textarea = React.useRef<HTMLTextAreaElement>(null)
  const mentionAt = React.useRef<number | null>(null)
  const [images, setImages] = React.useState<File[]>([])
  const [pendingDirect, setPendingDirect] = React.useState<ConsoleMessageInput | null>(null)
  const directTimer = React.useRef<ReturnType<typeof setTimeout> | null>(null)
  const fileInput = React.useRef<HTMLInputElement>(null)
  const currentSubscription = React.useRef(scopeId)
  currentSubscription.current = scopeId

  const subscriptionTurn = useStartAgentTurn(subscription?.id ?? "")
  const standTurn = useSendStandChat(stand?.id ?? "")
  const agentTurn = stand ? standTurn : subscriptionTurn
  const direct = useDirectSend(subscription?.id ?? "")

  const busy = agentTurn.isPending || direct.isPending
  const frozen = busy || !!pendingDirect
  const hasInput = !!text.trim() || images.length > 0

  const undoDirect = () => {
    if (directTimer.current === null || !pendingDirect) return
    clearTimeout(directTimer.current)
    directTimer.current = null
    setText(pendingDirect.content)
    setImages(pendingDirect.images ?? [])
    setPendingDirect(null)
  }

  const drafts = usePaneEditor(!busy && (text || images.length || recipient || pendingDirect) ? {
    kind: "message", undoDirect,
    keep: () => {
      drafts?.set(scopeId, { text: pendingDirect?.content ?? text, images: pendingDirect?.images ?? images, recipient })
    },
  } : undefined)

  React.useLayoutEffect(() => {
    // 工作区按资源重新挂载，只取回本人选择保留的草稿。整页切订阅仍清空输入。
    const draft = drafts?.get(scopeId)
    if (!drafts || draft) {
      drafts?.delete(scopeId)
      setText(draft?.text ?? "")
      setImages(draft?.images ?? [])
      setRecipient(draft?.recipient)
      setPendingDirect(null)
      setPicking(false)
    }
    return () => {
      if (directTimer.current !== null) clearTimeout(directTimer.current)
      directTimer.current = null
    }
  }, [scopeId, drafts])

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
    if (!hasInput || frozen || picking) return
    const submittedTo = scopeId
    const message = recipient ? { content, target: recipient.target, ...(images.length && { images }) } : images.length ? { content, images } : content
    agentTurn.mutate(message, {
      onSuccess: item => {
        if (currentSubscription.current !== submittedTo) return
        setText("")
        setRecipient(undefined)
        setImages([])
        const queued = item?.status === "queued" && (recipient ? item.console_target_task_id : activeItem)
        if (item?.steered_to) toast.success("已补充到当前任务")
        else if (queued) toast.success("已加入队列")
        else if (!stand) toast.success("已交给 Stand")
      },
      onError: (err) => errorToast(`发起失败：${err.message}`),
    })
  }

  const stageDirectSend = () => {
    const content = text.trim()
    if (!hasInput || frozen || recipient || picking || agentOnly) return
    // 1.5s 撤销窗：超时才真正出手
    const message = { content, images }
    const submittedTo = scopeId
    setPendingDirect({ content: text, images })
    setText("")
    setImages([])
    directTimer.current = setTimeout(() => {
      directTimer.current = null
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

  const onKeyDown = (e: React.KeyboardEvent<HTMLTextAreaElement>) => {
    if (isIMEComposing(e)) return
    if (e.key !== "Enter") return
    if (e.shiftKey) return // Shift+Enter = 换行
    e.preventDefault()
    if (e.metaKey || e.ctrlKey) {
      if (!agentOnly) stageDirectSend()
    } else {
      submitToAgent()
    }
  }

  return (
    <div className={cn("shrink-0 bg-background", compact ? "pl-2 pr-[var(--composer-inset-right,0.5rem)] pb-2 pt-1" : ["px-4 pb-3 pt-2 sm:px-6", !agentOnlyProp && "max-[1140px]:pb-16"])}>
      <div className="@container/compose mx-auto max-w-conversation-input">
        {pendingDirect && !direct.isPending && (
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
        <QueuedMessages messages={queuedMessages} />
        <div className="relative rounded-2xl bg-surface-muted/70 focus-within:outline-2 focus-within:outline-primary/50"
          onBlur={e => { if (!e.currentTarget.contains(e.relatedTarget)) setPicking(false) }}
          onKeyDown={e => {
            if (!picking || isIMEComposing(e)) return
            if (e.key === "ArrowDown" || e.key === "ArrowUp") {
              const options = Array.from(e.currentTarget.querySelectorAll<HTMLButtonElement>("[data-stand-picker] button:enabled"))
              if (!options.length) return
              e.preventDefault()
              const index = options.findIndex(button => button === e.target)
              const next = e.key === "ArrowDown" ? index + 1 : index <= 0 ? options.length - 1 : index - 1
              options[next % options.length].focus()
            }
            if (e.key === "Escape") {
              e.stopPropagation()
              setPicking(false)
              textarea.current?.focus()
            }
          }}>
          {picking && !agentOnly && subscription && <StandPicker subscriptionId={subscription.id} choose={choice => {
            const at = mentionAt.current
            if (at !== null) setText(text.slice(0, at) + text.slice(at + 1))
            setRecipient(choice)
            setPicking(false)
            textarea.current?.focus()
          }} />}
          {recipient && <button type="button" aria-label="移除指定 Stand" disabled={frozen}
            className="ml-3 mt-2 inline-flex max-w-[90%] items-center gap-1 rounded-full bg-primary/10 px-2.5 py-1 text-xs text-primary"
            onClick={() => { setRecipient(undefined); textarea.current?.focus() }}>
            <span className="truncate">@{recipient.label}</span><X className="size-3" aria-hidden />
          </button>}
          <label htmlFor={inputId} className="sr-only">
            {agentOnly ? toAgent : `${toAgent} 或直发`}
          </label>
          <Textarea
            ref={textarea}
            id={inputId}
            rows={2}
            value={text}
            onChange={e => {
              const { value, selectionStart } = e.currentTarget
              const event = e.nativeEvent as InputEvent
              const at = selectionStart - 1
              const open = !agentOnly && !event.isComposing && event.inputType === "insertText" && event.data === "@"
                && value[at] === "@" && (at === 0 || /\s/.test(value[at - 1]))
              mentionAt.current = open ? at : null
              setPicking(open)
              setText(value)
            }}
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
              stand
                ? activeItem ? `${stand.name} 正在处理，这时发的话会并进这一轮` : `给${stand.name}发消息…`
                : agentOnly
                ? "跟全局 Stand 说…"
                : (recipient ? recipient.target.task_id : activeItem)
                ? "补充当前任务…"
                : recipient ? "交给指定的 Stand" : "交给 Stand"
            }
            className={cn("block rounded-2xl border-0 bg-transparent focus-visible:outline-none", compact ? "min-h-12 px-2 py-1.5" : "min-h-[76px] px-4 pb-2 pt-3")}
          />
          <InvitePrompt text={text} />
          {images.length > 0 && <div className="px-4 pb-2">
            <ImagePreviews images={images} onRemove={frozen ? undefined : (index) => setImages((current) => current.filter((_, i) => i !== index))} />
            {!agentOnly && !recipient && <p className="mt-1 text-[11px] text-text-muted">{toAgent} 可分析图片；直发会发送为文件附件</p>}
          </div>}
          <div className={cn("flex items-center justify-between gap-1", compact ? "flex-wrap px-1 pb-1 [&_button]:h-8 [&_button]:px-2 [&_button]:text-xs [&_button.w-11]:w-8" : "px-2 pb-2 @max-[330px]/compose:px-1")}>
            <div className={cn("flex min-w-0 items-center", compact ? "flex-wrap gap-x-0 gap-y-1" : "gap-0.5")}>
            {!agentOnly && <Button variant="ghost" size="sm" className="h-11 w-11 rounded-full p-0 text-text-muted @max-[330px]/compose:h-9 @max-[400px]/compose:w-8"
              aria-label="@Stand" aria-expanded={picking} disabled={frozen} title="选择关联 Stand"
              onClick={() => { mentionAt.current = null; setPicking(!picking) }}><AtSign className="h-4 w-4" aria-hidden /></Button>}
            <input ref={fileInput} type="file" multiple accept="image/png,image/jpeg,image/gif,image/webp" className="sr-only" aria-label="选择图片" disabled={frozen} onChange={(e) => { addImages(Array.from(e.target.files ?? [])); e.target.value = "" }} />
            <Button variant="ghost" size="sm" className="h-11 w-11 rounded-full p-0 text-text-muted @max-[330px]/compose:h-9 @max-[400px]/compose:w-8" onClick={() => fileInput.current?.click()} disabled={frozen} aria-label="添加图片" title="添加图片，也可直接粘贴截图">
              <ImagePlus className="h-4 w-4" aria-hidden />
            </Button>
            {!agentOnly && !recipient && <Button
              variant="secondary"
              size="sm"
              className="h-9 min-w-0 rounded-full px-3 text-text-secondary active:bg-surface-muted @max-[400px]/compose:px-2"
              onClick={stageDirectSend}
              loading={direct.isPending}
              disabled={!hasInput || frozen || !!recipient || picking}
              aria-label="直发对方"
              title={directLabel + " · ⌘/Ctrl+Enter · 1.5 秒内可撤销"}
            >
              <Send className="h-3.5 w-3.5" aria-hidden />
              <span className="max-w-28 truncate @max-[330px]/compose:max-w-16">{directLabel}</span>
            </Button>}
            </div>
            <Button
              size="sm"
              className="ml-auto h-9 min-w-0 max-w-full rounded-full px-4 active:bg-primary/80 @max-[400px]/compose:px-2"
              onClick={submitToAgent}
              loading={agentTurn.isPending}
              disabled={!hasInput || frozen || picking}
              aria-label={agentLabel}
              title={agentOnly || recipient ? "Enter 交给 Stand · Shift+Enter 换行" : "Enter 交给 Stand · Shift+Enter 换行 · ⌘Enter 直发对方"}
            >
              {stand ? <Send className="h-3.5 w-3.5" aria-hidden /> : <Bot className="h-3.5 w-3.5" aria-hidden />}
              <span className="truncate">{agentLabel}</span>
            </Button>
          </div>
        </div>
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
