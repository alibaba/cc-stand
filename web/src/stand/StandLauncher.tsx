import { useEffect, useRef, useState, type PointerEvent as ReactPointerEvent } from "react"
import { create } from "zustand"
import { Link } from "@tanstack/react-router"
import { AlertTriangle, Check, ChevronDown, Maximize2, SquarePen } from "lucide-react"
import { useSubscriptions } from "@/api/queries"
import { CcStandMark } from "@/components/cc-stand-mark"
import { StandAvatar } from "@/components/stand-avatar"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogTitle, DialogTrigger } from "@/components/ui/dialog"
import { errorToast } from "@/lib/error-toast"
import { isIMEComposing } from "@/lib/ime"
import { cn } from "@/lib/utils"
import { GlobalBadge } from "./CcStand"
import { StandChatLog } from "./StandChatLog"
import { useNewStandChat, useSendStandChat, useStandChat } from "./chat"
import { isNamedStand, useStandView } from "./stands"
import { usePlugins, useStands } from "./api"
import { isPluginAwaitingAttention, isPluginPendingReapproval, usePluginOverlayStore } from "./plugin-ui"

// 浮标的位置与当前对话的 Stand 记在本地：拖到哪、切到谁，刷新后保持。
// panel 是对话窗被拖过之后的位置（左上角）；没拖过就跟着浮标弹出。
type LauncherState = { standId?: string; side: "left" | "right"; bottom: number; panel?: { x: number; y: number } }
const storageKey = "cc-stand-launcher"
const fabSize = 56
const edge = 16
const dragThreshold = 4

function loadLauncher(): LauncherState {
  try {
    return { side: "right", bottom: edge, ...JSON.parse(localStorage.getItem(storageKey) ?? "{}") }
  } catch {
    return { side: "right", bottom: edge }
  }
}

// 左下角是全局工具（设置，底边 16px、高 36px），贴左边时停在它上方
const leftToolsHeight = edge + 36 + 8

function clampBottom(bottom: number, side: LauncherState["side"]) {
  return Math.min(Math.max(bottom, side === "left" ? leftToolsHeight : edge), window.innerHeight - fabSize - edge)
}

// 中英文之间留空格：名字以字母结尾时补一个
function spaced(name: string) {
  return /[A-Za-z0-9]$/.test(name) ? `${name} ` : name
}

// 外部触发打开浮标并切到指定 Stand（如插件页「让 Stand 帮你装」）
export const useStandLauncherControl = create<{
  signal: number
  targetStandId?: string
  openForStand: (standId?: string) => void
}>((set) => ({
  signal: 0,
  targetStandId: undefined,
  openForStand: (standId) => set((state) => ({ signal: state.signal + 1, targetStandId: standId })),
}))

// 浮标：默认是全局 Stand，可以拖动并贴到左右边；点开即与当前 Stand 对话。左上角选一个 Stand 就是和它开一次新对话，
// 旁边的按钮也可以和当前 Stand 重新开始。
export function StandLauncher() {
  const [open, setOpen] = useState(false)
  const [menuOpen, setMenuOpen] = useState(false)
  const [draft, setDraft] = useState("")
  const [launcher, setLauncher] = useState(loadLauncher)
  const externalSignal = useStandLauncherControl((state) => state.signal)
  const externalStandId = useStandLauncherControl((state) => state.targetStandId)

  useEffect(() => {
    if (!externalSignal) return
    if (externalStandId) {
      setLauncher((current) => ({ ...current, standId: externalStandId }))
    }
    setOpen(true)
  }, [externalSignal, externalStandId])
  // 拖动中的实时位置（左上角坐标）；松手后贴边并清空
  const [dragAt, setDragAt] = useState<{ x: number; y: number } | null>(null)
  const drag = useRef<{ startX: number; startY: number; offsetX: number; offsetY: number; moved: boolean } | null>(null)
  const suppressClick = useRef(false)
  const log = useRef<HTMLDivElement>(null)
  const input = useRef<HTMLTextAreaElement>(null)
  // 拖动对话窗：按住标题栏空白处
  const [panelAt, setPanelAt] = useState<{ x: number; y: number } | null>(null)
  const panelDrag = useRef<{ offsetX: number; offsetY: number } | null>(null)
  const stands = useStands()
  const rememberStand = useStandView((state) => state.rememberStand)
  const ownConversation = useSubscriptions().data?.find((subscription) => subscription.owner_name)
  const globalStand = stands.find(({ global }) => global)
  const choices = [...(globalStand ? [globalStand] : []), ...stands.filter(isNamedStand)]
  const current = choices.find(({ id }) => id === launcher.standId) ?? globalStand
  const currentName = current?.name ?? "全局 Stand"
  // 开着才读这次对话的内容
  const chat = useStandChat(current?.id, open)
  const sendChat = useSendStandChat(current?.id ?? "")
  const newChat = useNewStandChat()
  const items = chat.data?.items ?? []
  const busy = items.some(item => item.status === "queued" || item.status === "processing")
  const pendingPlugins = usePlugins().filter(isPluginAwaitingAttention)
  const openPermissionModal = usePluginOverlayStore((s) => s.openPermissionModal)

  useEffect(() => {
    localStorage.setItem(storageKey, JSON.stringify(launcher))
  }, [launcher])

  useEffect(() => {
    if (log.current) log.current.scrollTop = log.current.scrollHeight
  }, [items.length, items[items.length - 1]?.updated_at, open])

  useEffect(() => {
    if (!open) setMenuOpen(false)
  }, [open])

  function submit() {
    const message = draft.trim()
    if (!message || !current || sendChat.isPending) return
    sendChat.mutate(message, {
      onSuccess: () => setDraft(""),
      onError: (error) => errorToast(`没发出去：${error.message}`),
    })
  }

  function choose(standId: string) {
    setMenuOpen(false)
    if (standId === current?.id) return
    setLauncher(state => ({ ...state, standId }))
    if (standId !== globalStand?.id) rememberStand(standId)
    // 在这里选一个 Stand 就是和它开一次新对话；它上一轮还没处理完时开不了，接着原来的看
    newChat.mutate(standId)
  }

  function onPointerDown(event: ReactPointerEvent<HTMLButtonElement>) {
    if (event.button !== 0) return
    const rect = event.currentTarget.getBoundingClientRect()
    drag.current = { startX: event.clientX, startY: event.clientY, offsetX: event.clientX - rect.left, offsetY: event.clientY - rect.top, moved: false }
    event.currentTarget.setPointerCapture(event.pointerId)
  }

  function onPointerMove(event: ReactPointerEvent<HTMLButtonElement>) {
    const state = drag.current
    if (!state) return
    if (!state.moved && Math.hypot(event.clientX - state.startX, event.clientY - state.startY) < dragThreshold) return
    state.moved = true
    setDragAt({ x: event.clientX - state.offsetX, y: event.clientY - state.offsetY })
  }

  function onPointerUp(event: ReactPointerEvent<HTMLButtonElement>) {
    const state = drag.current
    drag.current = null
    if (!state?.moved) return
    // 拖过就不算点击；松手时贴到最近的左边或右边
    suppressClick.current = true
    const x = event.clientX - state.offsetX + fabSize / 2
    const top = event.clientY - state.offsetY
    const side = x < window.innerWidth / 2 ? "left" : "right"
    setLauncher(current => ({ ...current, side, bottom: clampBottom(window.innerHeight - top - fabSize, side) }))
    setDragAt(null)
  }

  const fabStyle = dragAt
    ? { left: dragAt.x, top: dragAt.y, transition: "none" }
    : { [launcher.side]: edge, bottom: launcher.bottom }
  // 对话窗：拖过就停在拖到的地方；没拖过跟着浮标，浮标在下半屏时向上弹出，在上半屏时向下弹出
  const viewport = typeof window === "undefined" ? 800 : window.innerHeight
  const opensUp = launcher.bottom < viewport / 2
  const placed = panelAt ?? launcher.panel
  const panelStyle = placed
    ? { left: placed.x, top: placed.y, height: `min(36rem, calc(100dvh - ${placed.y + edge}px))` }
    : opensUp
      ? { [launcher.side]: edge, bottom: launcher.bottom + fabSize + 8, height: `min(36rem, calc(100dvh - ${launcher.bottom + fabSize + 8 + edge}px))` }
      : { [launcher.side]: edge, top: viewport - launcher.bottom + 8, height: `min(36rem, calc(100dvh - ${viewport - launcher.bottom + 8 + edge}px))` }

  function clampPanel(x: number, y: number, width: number) {
    return { x: Math.min(Math.max(x, edge), window.innerWidth - width - edge), y: Math.min(Math.max(y, edge), window.innerHeight - 160) }
  }

  function onPanelPointerDown(event: ReactPointerEvent<HTMLDivElement>) {
    // 标题栏里的按钮、链接照常点；按住空白处才拖
    if (event.button !== 0 || (event.target as HTMLElement).closest("button, a")) return
    const rect = (event.currentTarget.closest("[role=dialog]") as HTMLElement).getBoundingClientRect()
    panelDrag.current = { offsetX: event.clientX - rect.left, offsetY: event.clientY - rect.top }
    event.currentTarget.setPointerCapture(event.pointerId)
  }

  function onPanelPointerMove(event: ReactPointerEvent<HTMLDivElement>) {
    if (!panelDrag.current) return
    const width = (event.currentTarget.closest("[role=dialog]") as HTMLElement).offsetWidth
    setPanelAt(clampPanel(event.clientX - panelDrag.current.offsetX, event.clientY - panelDrag.current.offsetY, width))
  }

  function onPanelPointerUp() {
    if (!panelDrag.current) return
    panelDrag.current = null
    if (panelAt) setLauncher(state => ({ ...state, panel: panelAt }))
    setPanelAt(null)
  }

  return (
    <Dialog modal={false} open={open} onOpenChange={setOpen}>
      <DialogTrigger asChild>
        <button type="button" aria-label={currentName} title={currentName}
          onPointerDown={onPointerDown} onPointerMove={onPointerMove} onPointerUp={onPointerUp}
          onPointerCancel={() => { drag.current = null; setDragAt(null) }}
          onClick={(event) => {
            if (!suppressClick.current) return
            suppressClick.current = false
            event.preventDefault()
          }}
          style={fabStyle}
          // 浮标就是那个气泡本身，不再垫圆底；一点投影让它浮在内容上面
          className={cn("fixed z-30 grid size-14 cursor-pointer touch-none select-none place-items-center rounded-2xl",
            "drop-shadow-[0_2px_6px_rgba(31,59,58,0.25)] transition-transform duration-100 hover:-translate-y-0.5 active:translate-y-0.5",
            "focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-primary", dragAt && "cursor-grabbing")}>
          {/* 浮标本身用 CC 标志；打开后标题里才是当前 Stand */}
          <CcStandMark className="size-14" />
          {!open && pendingPlugins.length > 0 && (
            <span
              aria-hidden
              className="absolute right-0.5 top-0.5 inline-flex h-4 min-w-4 items-center justify-center rounded-full bg-warning px-1 text-[10px] font-semibold leading-4 text-white shadow-sm"
            >
              {pendingPlugins.length}
            </span>
          )}
        </button>
      </DialogTrigger>
      <DialogContent showClose={false} style={panelStyle}
        // 打开时直接能打字，不把焦点（和焦点框）放在切换按钮上
        onOpenAutoFocus={(event) => { event.preventDefault(); input.current?.focus() }}
        onEscapeKeyDown={(event) => {
          if (!menuOpen) return
          event.preventDefault()
          setMenuOpen(false)
        }}
        className="top-auto left-auto z-[70] max-h-none w-[calc(100vw-2rem)] max-w-96 translate-x-0 translate-y-0 flex-col gap-0 overflow-hidden border-0 p-0 shadow-xl ring-1 ring-border/40">
        <div className={cn("relative flex min-h-14 shrink-0 items-center gap-2 px-3", panelAt ? "cursor-grabbing" : "cursor-grab")}
          onPointerDown={onPanelPointerDown} onPointerMove={onPanelPointerMove} onPointerUp={onPanelPointerUp}
          onPointerCancel={() => { panelDrag.current = null; setPanelAt(null) }}>
          <button type="button" aria-haspopup="menu" aria-expanded={menuOpen} aria-label={`切换 Stand，当前：${currentName}`}
            onClick={() => setMenuOpen(!menuOpen)}
            className="flex min-w-0 cursor-pointer items-center gap-2 rounded-lg py-1 pl-1 pr-2 hover:bg-surface-muted focus-visible:outline-2 focus-visible:outline-primary/50">
            <StandAvatar name={current?.name} character={current?.character ?? "core"} className="size-9" />
            <DialogTitle className="truncate text-sm font-semibold">{currentName}</DialogTitle>
            {current?.global && <GlobalBadge />}
            <ChevronDown className={cn("size-3.5 shrink-0 text-text-muted transition-transform", menuOpen && "rotate-180")} aria-hidden />
          </button>
          {current && (
            <button type="button" aria-label="开新对话" title="开新对话：之前的内容不再显示，它从头开始" disabled={newChat.isPending || busy || !items.length}
              onClick={() => newChat.mutate(current.id, { onError: (error) => errorToast(`没开成：${error.message}`) })}
              className="ml-auto grid size-7 shrink-0 cursor-pointer place-items-center rounded-md text-text-muted hover:bg-surface-muted hover:text-text-primary disabled:cursor-default disabled:opacity-40">
              <SquarePen className="size-4" aria-hidden />
            </button>
          )}
          {current && (
            <Link to="/stand-chats/$standId" params={{ standId: current.id }} aria-label="展开完整对话" title="展开完整对话"
              onClick={() => setOpen(false)}
              className="grid size-7 shrink-0 place-items-center rounded-md text-text-muted hover:bg-surface-muted hover:text-text-primary">
              <Maximize2 className="size-4" aria-hidden />
            </Link>
          )}
          {menuOpen && <>
            <div aria-hidden className="fixed inset-0 z-10" onClick={() => setMenuOpen(false)} />
            <div role="menu" aria-label="切换 Stand" className="absolute top-full left-3 z-20 w-64 rounded-xl bg-surface p-1.5 shadow-lg ring-1 ring-border/50">
              <div className="max-h-72 overflow-y-auto">
                {choices.map((stand) => (
                  <button key={stand.id} type="button" role="menuitemradio" aria-checked={stand.id === current?.id}
                    onClick={() => choose(stand.id)}
                    className="flex w-full min-w-0 items-center gap-2.5 rounded-md px-2 py-1.5 text-left text-sm hover:bg-surface-muted">
                    <StandAvatar name={stand.name} character={stand.character} className="size-8" />
                    <span className="min-w-0 flex-1 truncate">{stand.name}</span>
                    {stand.global && <GlobalBadge />}
                    {stand.id === current?.id && <Check className="size-3.5 shrink-0 text-primary" aria-hidden />}
                  </button>
                ))}
              </div>
              <div className="mt-1 flex items-center justify-between gap-2 border-t border-border/60 px-2 pt-1.5 pb-0.5 text-xs">
                <Link to="/stands" role="menuitem" onClick={() => setOpen(false)} className="text-text-secondary hover:text-primary">管理 Stand</Link>
                {ownConversation && (
                  <Link to="/subscriptions/$subscriptionId" params={{ subscriptionId: ownConversation.id }} role="menuitem" onClick={() => setOpen(false)}
                    className="text-text-secondary hover:text-primary">我自己</Link>
                )}
              </div>
            </div>
          </>}
        </div>
        <DialogDescription className="sr-only">与 {currentName} 对话。</DialogDescription>
        <div ref={log} role="log" aria-label={`与${currentName}的对话`} className="min-h-0 flex-1 overflow-y-auto px-4 py-2">
          {chat.isError ? <p role="alert" className="py-6 text-center text-sm text-destructive">读取失败：{chat.error.message}</p>
            : current && <StandChatLog stand={current} items={items} compact
              empty={chat.isLoading ? "读取中…" : current.global ? "不知道交给谁时，先告诉我。我来接手、分派或汇总。" : `和${spaced(currentName)}说点什么。它在自己的目录和工作指南下回答。`} />}
        </div>
        {pendingPlugins.length > 0 && (
          <div
            role="status"
            className="mx-3 mb-2 flex shrink-0 items-center gap-2 rounded-xl border border-warning/35 bg-warning-soft/60 px-2.5 py-2 text-xs"
          >
            <AlertTriangle className="size-3.5 shrink-0 text-warning" aria-hidden />
            <div className="min-w-0 flex-1">
              <div className="truncate font-medium text-text-primary">
                「{pendingPlugins[0].name}」{isPluginPendingReapproval(pendingPlugins[0]) ? "有变化，待重新确认" : "已就绪，待确认安装"}
                {pendingPlugins.length > 1 ? ` 等 ${pendingPlugins.length} 个` : ""}
              </div>
            </div>
            <Button
              type="button"
              size="sm"
              className="h-7 shrink-0 px-2.5 text-xs"
              onClick={() => openPermissionModal(pendingPlugins[0].id)}
            >
              查看权限
            </Button>
          </div>
        )}
        <form className="mx-3 mb-3 flex shrink-0 items-end gap-2 rounded-2xl bg-surface-muted/70 p-1.5"
          onSubmit={(event) => { event.preventDefault(); submit() }}>
          <textarea ref={input} rows={1} value={draft} onChange={(event) => setDraft(event.target.value)}
            aria-label={`给${spaced(currentName)}发消息`} placeholder={`给${spaced(currentName)}发消息…`}
            className="min-w-0 flex-1 resize-none rounded-md bg-transparent px-2 py-1.5 text-sm focus-visible:outline-2 focus-visible:outline-primary/50"
            onKeyDown={(event) => {
              if (event.key !== "Enter" || event.shiftKey || isIMEComposing(event)) return
              event.preventDefault()
              submit()
            }} />
          <Button type="submit" size="sm" disabled={!draft.trim() || sendChat.isPending}>发送</Button>
        </form>
      </DialogContent>
    </Dialog>
  )
}
