import { useEffect, useRef, useState } from "react"
import { useQueryClient } from "@tanstack/react-query"
import { ApiError } from "@/api/client"
import { standKeys, useSaveTreeFile, type TreeFile } from "@/api/stands"
import { errorToast } from "@/lib/error-toast"
import { documentTitle } from "./KnowledgeTree"

export type SaveStatus =
  | { state: "idle" | "saving" }
  | { state: "saved"; warning?: string }
  | { state: "failed"; reason: string }
  /** 别处也改了这份文档：由人决定留哪一份 */
  | { state: "conflict" }

const pause = 800

// 离开时没能存上的内容：再打开这份文档时接着写，不丢
const unsaved = new Map<string, { text: string; base?: TreeFile }>()

/**
 * 一份文档的正文和自动保存：停下来一会儿就存，失去焦点和离开时马上存。
 * file 是读到的内容，文件还不存在时没有；whileTyping 为 false 时不在打字的间隙存。
 */
export function useAutosave(path: string, file: TreeFile | undefined, whileTyping: boolean) {
  const client = useQueryClient()
  const save = useSaveTreeFile()
  const [kept] = useState(() => unsaved.get(path))
  const [text, setText] = useState(kept?.text ?? file?.content ?? "")
  const [status, setStatus] = useState<SaveStatus>({ state: "idle" })
  // base 是编辑器里的内容从哪一版改来的
  const live = useRef({ text, base: kept ? kept.base : file, saving: false, conflict: false, mounted: true, timer: 0 })

  const dirty = () => live.current.text !== (live.current.base?.content ?? "")

  /** 页面已经离开、还有没存上的：留在内存里并告诉人 */
  const keep = (reason: string) => {
    unsaved.set(path, { text: live.current.text, base: live.current.base })
    errorToast(`「${documentTitle(path)}」刚才的改动没有保存：${reason}。再打开它时内容还在`)
  }

  const flush = async (keepalive = false) => {
    const now = live.current
    window.clearTimeout(now.timer)
    if (now.saving || now.conflict || !dirty()) return
    const content = now.text
    now.saving = true
    setStatus({ state: "saving" })
    try {
      const saved = await save.mutateAsync({ path, content, ifMatch: now.base?.etag, draft: true, keepalive })
      now.base = { path, content, etag: saved.etag }
      now.saving = false
      setStatus({ state: "saved", warning: saved.version_recorded === false ? saved.commit_error : undefined })
      if (!dirty()) return
      if (now.mounted) schedule()
      else void flush()
    } catch (error) {
      now.saving = false
      if (error instanceof ApiError && error.status === 409) {
        now.conflict = true
        setStatus({ state: "conflict" })
        if (now.mounted) void client.invalidateQueries({ queryKey: standKeys.treeFile(path) })
        else keep("别处也改了它")
        return
      }
      const reason = error instanceof Error ? error.message : String(error)
      setStatus({ state: "failed", reason })
      if (!now.mounted) keep(reason)
    }
  }
  const schedule = () => {
    window.clearTimeout(live.current.timer)
    if (whileTyping) live.current.timer = window.setTimeout(() => void flush(), pause)
  }

  const change = (next: string) => {
    live.current.text = next
    setText(next)
    schedule()
  }

  // 读到了新内容：没有没存的改动就直接换上；有的话留给下一次保存，后端会说冲突
  useEffect(() => {
    const now = live.current
    if (!file || now.saving || file.etag === now.base?.etag) return
    if (now.text !== file.content && (now.conflict || dirty())) return
    accept(file)
  }, [file])

  useEffect(() => {
    const now = live.current
    now.mounted = true
    unsaved.delete(path)
    if (dirty()) void flush()
    const hide = () => void flush(true)
    window.addEventListener("pagehide", hide)
    return () => {
      window.removeEventListener("pagehide", hide)
      now.mounted = false
      if (now.conflict) keep("别处也改了它")
      else void flush()
    }
    // 换一份文档时整个页面会重新挂上
  }, [])

  /** 编辑器换成刚存好的一份，没存的改动不要了 */
  const accept = (next: TreeFile) => {
    const now = live.current
    window.clearTimeout(now.timer)
    now.base = next
    now.text = next.content
    now.conflict = false
    setText(next.content)
    setStatus({ state: "idle" })
  }

  /** 冲突时留哪一份。留自己的：别处那份会先记进历史 */
  const resolve = (mine: boolean) => {
    if (!file) return
    if (!mine) return accept(file)
    live.current.base = file
    live.current.conflict = false
    void flush()
  }

  return { text, status, change, flush: () => void flush(), resolve, accept }
}
