import { createContext, useContext, useLayoutEffect, useRef, useState } from "react"
import { useBlocker } from "@tanstack/react-router"
import { toast } from "sonner"
import type { Recipient } from "@/components/composer/stand-picker"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogTitle } from "@/components/ui/dialog"
import type { LayoutState, Pane } from "./model"

export type MessageDraft = { text: string; images: File[]; recipient?: Recipient }
type MessageEdit = { kind: "message"; undoDirect: () => void; keep: () => void }
type DocumentEdit = { kind: "document"; path: string; saving: boolean; save: () => Promise<boolean>; discard: () => void }
export type PaneEditor = { drafts: Map<string, MessageDraft>; edit?: MessageEdit | DocumentEdit }
export type PaneEditors = Map<string, PaneEditor>

// 编辑器拥有实时输入。工作区只在离开时调用对应窗格的操作，打字不触发布局更新。
export const PaneEditing = createContext<PaneEditor | null>(null)

export function usePaneEditor(edit?: MessageEdit | DocumentEdit): Map<string, MessageDraft> | undefined {
  const pane = useContext(PaneEditing)
  useLayoutEffect(() => {
    if (!pane || !edit) return
    pane.edit = edit
    return () => { delete pane.edit }
  }, [pane, edit])
  return pane?.drafts
}

type PendingDocument = { id: string; edit: DocumentEdit }
type Decision = { leave: () => void; cancel?: () => void } & (
  | { message: MessageEdit; title: string }
  | { documents: PendingDocument[]; discardMessages?: boolean }
)

export function usePaneEditing(openPanes: LayoutState["panes"], focusPane: (id: string) => void) {
  const editors = useRef<PaneEditors>(new Map()).current
  const [decision, setDecision] = useState<Decision>()
  const [saving, setSaving] = useState(false)

  // 已关闭的文档已在关闭前处理完。可撤销的消息草稿则要在离开工作区时才会丢失。
  function pendingEdit(id: string, edit: PaneEditor["edit"]) {
    return edit?.kind === "document" && !openPanes[id] ? undefined : edit
  }

  useBlocker({
    enableBeforeUnload: () => Array.from(editors).some(([id, pane]) => !!pendingEdit(id, pane.edit) || pane.drafts.size > 0),
    shouldBlockFn: ({ current, next }) => {
      if (current.pathname === next.pathname) return false
      if (decision) return true
      const documents: PendingDocument[] = []
      let discardMessages = false
      for (const [id, pane] of editors) {
        const edit = pendingEdit(id, pane.edit)
        if (edit?.kind === "document") documents.push({ id, edit })
        if (edit?.kind === "message") edit.undoDirect()
        if (edit?.kind === "message" || pane.drafts.size > 0) discardMessages = true
      }
      if (!documents.length && !discardMessages) return false
      if (documents.some(({ edit }) => edit.saving)) {
        toast.info("文档正在保存，请稍后再试")
        return true
      }
      return new Promise<boolean>(resolve => setDecision({
        documents, discardMessages, leave: () => resolve(false), cancel: () => resolve(true),
      }))
    },
  })

  function beforeLeave(panes: Pane[], closing: boolean, leave: () => void) {
    const documents: PendingDocument[] = []
    for (const { id, resource } of panes) {
      const edit = editors.get(id)?.edit
      if (edit?.kind === "document") documents.push({ id, edit })
      if (edit?.kind === "message") {
        edit.undoDirect()
        // 关闭可撤销，输入框随窗格保留。只有替换资源才会卸载它。
        if (!closing) return setDecision({ message: edit, title: resource.title, leave })
      }
    }
    if (documents.some(({ edit }) => edit.saving)) {
      toast.info("文档正在保存，请稍后再试")
      return
    }
    if (documents.length) setDecision({ documents, leave })
    else leave()
  }

  function cancel() {
    if (saving) return
    decision?.cancel?.()
    setDecision(undefined)
  }

  async function resolve(keep: boolean) {
    if (!decision) return
    if ("message" in decision) {
      if (keep) decision.message.keep()
    } else if (keep) {
      setSaving(true)
      for (const { id, edit } of decision.documents) {
        if (!await edit.save()) {
          setSaving(false)
          decision.cancel?.()
          setDecision(undefined)
          focusPane(id)
          return
        }
      }
      setSaving(false)
    } else {
      for (const { edit } of decision.documents) edit.discard()
    }
    setDecision(undefined)
    decision.leave()
  }

  const message = decision && "message" in decision
  const discarding = decision && !message && decision.discardMessages
  const dialog = decision && <Dialog open onOpenChange={open => { if (!open) cancel() }}>
    <DialogContent className="w-[min(92vw,26rem)]" showClose={false}>
      <DialogTitle>{message ? "保留未发送的消息？" : discarding ? "离开工作区？" : "保存文档修改？"}</DialogTitle>
      <DialogDescription className="overflow-y-auto break-words">
        {message ? `在这个窗格切回「${decision.title}」时恢复草稿。刷新页面后草稿会清空。`
          : decision.documents.length > 0 && decision.documents.map(({ edit }) => edit.path).join("、") + " 有未保存的修改。"}
        {discarding && "离开后将清空工作区内未发送的消息和保留的草稿。"}
      </DialogDescription>
      <div className="mt-4 flex flex-wrap justify-end gap-2">
        <Button size="sm" variant="ghost" disabled={saving} onClick={cancel}>取消</Button>
        <Button size="sm" variant="secondary" disabled={saving} onClick={() => resolve(false)}>
          {message ? "放弃草稿" : discarding ? "放弃并离开" : "放弃修改"}
        </Button>
        {(message || decision.documents.length > 0) && <Button size="sm" loading={saving} onClick={() => resolve(true)}>
          {message ? "保留草稿" : discarding ? "保存文档并放弃草稿" : "保存并离开"}
        </Button>}
      </div>
    </DialogContent>
  </Dialog>
  return { editors, beforeLeave, dialog }
}
