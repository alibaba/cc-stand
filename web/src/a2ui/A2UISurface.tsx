import { Component, useEffect, useRef, useState, type ReactNode } from "react"
import { A2uiSurface as Renderer, type ReactCatalogComponent } from "@a2ui/react"
import { MessageProcessor, type ProcessableMessage } from "@a2ui/web_core"
import { CopyableError } from "@/components/ui/copyable-error"
import { catalogs } from "./catalog"
import { McpAppGate } from "./McpAppGate"
import { describeForm, watchDraft, type DraftState, type Form, type SurfaceSnapshot } from "./form"
import { DraftBar, FormRecord } from "./FormRecord"

type Message = Record<string, unknown>
type Props = {
  instanceID?: string
  messages: Message[]
  summary?: string
  form?: Form
  onMessage: (message: Message, dataModel?: unknown) => Promise<unknown>
}

function object(value: unknown): value is Message {
  return !!value && typeof value === "object" && !Array.isArray(value)
}

function equal(a: unknown, b: unknown) {
  return JSON.stringify(a) === JSON.stringify(b)
}

// 只把远端变动应用到本地编辑中的模型。若同一字段两端都变了，保留输入，交给使用者选择。
function mergeModel(previous: unknown, current: unknown, next: unknown, conflict: () => void): unknown {
  if (equal(previous, current) || equal(next, current)) return next
  if (equal(previous, next)) return current
  if (object(previous) && object(next) && object(current)) {
    return Object.fromEntries([...new Set([...Object.keys(current), ...Object.keys(next)])]
      .map(key => [key, mergeModel(previous[key], current[key], next[key], conflict)])
      .filter(([, value]) => value !== undefined))
  }
  conflict()
  return current
}

function createProcessor(send: Props["onMessage"], report: (message: string) => void, pendingCalls: Set<string>) {
  const processor = new MessageProcessor<ReactCatalogComponent>(catalogs, undefined, {
    version: "1.0",
    validationConfig: { allowMissingRoot: false, allowDanglingReferences: false, allowOrphanComponents: true },
    unifiedOutbound: true,
    outboundListener: async message => {
      // HTML 的 ui/message 不能代替用户在原生卡片上发起操作。
      if ("action" in message && message.action.name === "a2ui.mcpAppMessage") return
      if ("error" in message) {
        report("界面内容不受支持")
        return
      }
      if ("callAgentFunction" in message) pendingCalls.add(message.callAgentFunction.functionCallId)
      const [surface] = processor.getSurfaces().values()
      await send(message, "action" in message && surface?.sendDataModel ? surface.dataModel.get("/") : undefined)
    },
  })
  return processor
}

type Processor = ReturnType<typeof createProcessor>
type Snapshot = { surfaceId: string; components?: Message[]; dataModel?: unknown; catalogId?: string }
type Session = {
  processor: Processor
  snapshot?: Snapshot
  draft?: ReturnType<typeof watchDraft>
  pendingCalls: Set<string>
  delivered: Set<unknown>
}

function applySnapshot(session: Session, next: Snapshot, reset: boolean, conflict: () => void) {
  const { processor, snapshot } = session
  const view = processor.getSurface(next.surfaceId)
  if (!snapshot || !view) {
    const { dataModel, ...definition } = next
    const createSurface = { ...definition, catalogId: next.catalogId ?? "cc-stand" }
    processor.processMessages({ version: "1.0", createSurface } as ProcessableMessage)
    if (dataModel !== undefined) processor.getSurface(next.surfaceId)?.dataModel.set("/", structuredClone(dataModel))
  } else {
    const last = new Map(snapshot.components?.map(item => [item.id, item]))
    const changed = next.components?.filter(item => !equal(item, last.get(item.id)))
    if (changed?.length) {
      processor.processMessages({ version: "1.0", updateComponents: {
        surfaceId: next.surfaceId, components: changed,
      } } as ProcessableMessage)
    }
    if (reset) {
      view.dataModel.set("/", next.dataModel ?? {})
    } else if (!equal(snapshot.dataModel, next.dataModel)) {
      const merged = mergeModel(snapshot.dataModel ?? {}, view.dataModel.get("/"), next.dataModel ?? {}, conflict)
      view.dataModel.set("/", structuredClone(merged))
    }
  }
  session.snapshot = next
}

class SurfaceBoundary extends Component<{ children: ReactNode; fallback: ReactNode }, { failed: boolean }> {
  state = { failed: false }
  static getDerivedStateFromError() { return { failed: true } }
  render() { return this.state.failed ? this.props.fallback : this.props.children }
}

type View = {
  surface?: ReturnType<Processor["getSurface"]>
  canPreview?: boolean
  draft?: DraftState
  sending?: boolean
  accepted?: boolean
  problem?: string
  conflict?: boolean
}

// 同一实例可以同时出现在对话页与浮窗。两处共用处理器、编辑中的输入和待答调用。
class SurfaceSession {
  private readers = new Map<(view: View) => void, React.MutableRefObject<Props["onMessage"]>>()
  private view: View = {}
  private live?: Session
  private messages?: Message[]

  attach(setView: (view: View) => void, submit: React.MutableRefObject<Props["onMessage"]>) {
    this.readers.set(setView, submit)
    setView(this.view)
  }

  detach(setView: (view: View) => void) {
    this.readers.delete(setView)
    if (this.readers.size) return false
    this.live?.draft?.unsubscribe()
    this.live?.processor.dispose()
    return true
  }

  private update(patch: View) {
    this.view = { ...this.view, ...patch }
    this.readers.forEach((_, setView) => setView(this.view))
  }

  resolveConflict(useLatest: boolean) {
    if (useLatest) this.view.surface?.dataModel.set("/", structuredClone(this.live?.snapshot?.dataModel ?? {}))
    this.update({ conflict: false })
  }

  clearDraft() {
    this.live?.draft?.clear()
  }

  private send = async (message: Message, model?: unknown) => {
    const action = "action" in message
    if (this.view.accepted || (action && this.view.sending)) return
    const [submit] = this.readers.values()
    if (!submit) return
    this.update({ sending: action || this.view.sending, problem: "" })
    try {
      await submit.current(message, model)
      if (object(message.action) && this.live?.draft?.submitActions.includes(String(message.action.name))) {
        this.update({ accepted: true })
      }
    } catch (error) {
      this.update({ problem: error instanceof Error ? error.message : "未能提交，请重试" })
    } finally {
      if (action) this.update({ sending: false })
    }
  }

  apply(messages: Message[], form?: Form) {
    const version = this.live?.draft?.version
    if (messages === this.messages && version === form?.version) return
    if (version !== undefined && form && form.version < version) return
    this.messages = messages
    const first = messages[0]?.createSurface as Snapshot | undefined
    const previous = this.live?.snapshot
    if (!first || !this.live || first.surfaceId !== previous?.surfaceId || first.catalogId !== previous?.catalogId) {
      this.live?.processor.dispose()
      this.view = {}
      const pendingCalls = new Set<string>()
      this.live = {
        processor: createProcessor(this.send, problem => this.update({ problem }), pendingCalls),
        pendingCalls,
        delivered: new Set(),
      }
    }
    const live = this.live
    try {
      if (!first || messages[0].version !== "1.0") throw new Error("无法识别的界面")
      // 表单换版只重置输入，不重建处理器，保留待答和已处理的函数调用。
      const reset = !!form && form.version !== live.draft?.version
      if (reset) live.draft?.unsubscribe()
      const actions = form?.guest ? describeForm(messages).actions : []
      const submits = actions.filter(action => form?.submitActions.includes(action.name))
      // 只突出唯一的提交按钮，保留题面指定的样式和多个选项的同等权重。
      const primary = submits.length === 1 && !first.components?.some(c => c.variant === "primary") && submits[0]
      const display = primary ? { ...first, components: first.components?.map(c =>
        c.id === primary.id && !c.variant ? { ...c, variant: "primary" } : c) } : first
      applySnapshot(live, display, reset, () => this.update({ conflict: true }))
      const surface = live.processor.getSurface(first.surfaceId)
      if (form && surface && reset) {
        live.draft = watchDraft(form, messages, surface.dataModel, draft => this.update({ draft }))
      }
      for (const message of messages.slice(1)) {
        if (object(message.agentFunctionResponse) && !live.pendingCalls.delete(String(message.agentFunctionResponse.functionCallId))) continue
        if (object(message.callRendererFunction)) {
          const id = message.callRendererFunction.functionCallId
          if (live.delivered.has(id)) continue
          live.delivered.add(id)
        }
        live.processor.processMessages(message as ProcessableMessage)
      }
      const model = live.processor.getSurface(first.surfaceId)
      this.update({ surface: model?.componentsModel.has("root") ? model : undefined, canPreview: actions.length > submits.length })
    } catch {
      live.processor.dispose()
      this.live = undefined
      this.update({ surface: undefined })
    }
  }
}

const sessions = new Map<string, SurfaceSession>()

export function SurfaceContent({ snapshot, participant, onMessage }: {
  participant?: string
  snapshot: SurfaceSnapshot
  onMessage: Props["onMessage"]
}) {
  const { messages, instance_id, version, submit_actions, submission } = snapshot
  const key = "cc-stand:a2ui:draft:" + (participant ? participant + ":" : "") + instance_id
  if (submission) return <SurfaceBoundary fallback={<p role="status">已提交，暂时无法显示回答。</p>}>
    <FormRecord snapshot={snapshot} submission={submission} draftKey={key} />
  </SurfaceBoundary>
  const readOnly = !!submit_actions?.length && participant === ""
  const form = submit_actions?.length && !readOnly
    ? { key, version, submitActions: submit_actions, guest: !!participant } : undefined
  return <McpAppGate snapshot={snapshot} guest={participant !== undefined} session={form?.key ?? participant ?? instance_id}>
    {session => readOnly ? <>
      <p role="status" className="text-xs text-text-muted">当前只能查看表单，请允许浏览器使用本地存储后刷新。</p>
      <fieldset disabled className="min-w-0"><A2UISurface messages={messages} onMessage={async () => {}} /></fieldset>
    </> : <A2UISurface key={form?.key} instanceID={session} messages={messages} form={form} onMessage={onMessage} />}
  </McpAppGate>
}

export function A2UISurface({ messages, onMessage, summary, instanceID, form }: Props) {
  const [{ surface, conflict, sending, accepted, problem, draft, canPreview }, setView] = useState<View>({})
  const current = useRef<SurfaceSession>()
  const submit = useRef(onMessage)
  submit.current = onMessage
  const fallback = <p role="status" className="whitespace-pre-wrap text-sm text-text-secondary">{summary || "界面暂时不可用"}</p>

  useEffect(() => {
    const session = (instanceID && sessions.get(instanceID)) || new SurfaceSession()
    current.current = session
    if (instanceID) sessions.set(instanceID, session)
    session.attach(setView, submit)
    return () => {
      if (session.detach(setView) && instanceID) sessions.delete(instanceID)
    }
  }, [instanceID])

  useEffect(() => current.current?.apply(messages, form), [instanceID, messages, form])

  if (!surface) return fallback
  return (
    <SurfaceBoundary key={surface.id} fallback={fallback}>
      {form && <p className="mb-3 text-xs leading-5 text-text-muted">{form.guest
        ? canPreview ? "试算和提交都会将填写内容发给分享人。" : "提交后，分享人会收到你的回答。"
        : "试算或提交会将全部字段（含预填值）交给 Stand。"}</p>}
      <fieldset className="min-w-0 text-sm text-text-primary" disabled={sending || conflict || accepted} aria-busy={sending}>
        <Renderer surface={surface} />
      </fieldset>
      {draft && (accepted || sending
        ? <p role="status" className="mt-2 text-xs text-text-muted">{accepted ? "已提交，正在同步回执…" : "正在提交…"}</p>
        : <DraftBar draft={draft} clear={() => current.current?.clearDraft()} disabled={!!conflict} />)}
      {conflict && <div role="alert" className="mt-2 space-x-2 text-xs">
        <span>输入内容也在别处更新了。</span>
        <button type="button" className="text-primary" onClick={() => current.current?.resolveConflict(false)}>保留输入</button>
        <button type="button" className="text-primary" onClick={() => current.current?.resolveConflict(true)}>使用最新值</button>
      </div>}
      {problem && <CopyableError copyText={problem} className="mt-2 py-2 text-xs text-destructive" />}
    </SurfaceBoundary>
  )
}
