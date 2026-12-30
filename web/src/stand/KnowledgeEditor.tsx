import * as React from "react"
import CodeMirror, { EditorView, keymap, type ReactCodeMirrorRef } from "@uiw/react-codemirror"
import { markdown } from "@codemirror/lang-markdown"

// 知识库的编辑器：和 VS Code 打开文件一样，正文区直接变成源码编辑（行号、等宽、铺满），不套输入框。
// 颜色跟着界面的明暗主题走；Cmd/Ctrl+S 保存。
const theme = EditorView.theme({
  "&": { height: "100%", fontSize: "13px", backgroundColor: "transparent", color: "var(--color-text-primary)" },
  "&.cm-focused": { outline: "none" },
  ".cm-scroller": { fontFamily: "var(--font-mono, ui-monospace, SFMono-Regular, Menlo, monospace)", lineHeight: "1.7" },
  ".cm-content": { padding: "4px 0 6rem", caretColor: "var(--color-text-primary)" },
  ".cm-gutters": { backgroundColor: "transparent", border: "none", color: "var(--color-text-subtle)" },
  ".cm-lineNumbers .cm-gutterElement": { padding: "0 12px 0 4px", minWidth: "2.5em" },
  ".cm-activeLine, .cm-activeLineGutter": { backgroundColor: "color-mix(in srgb, var(--color-surface-muted) 70%, transparent)" },
  ".cm-activeLineGutter": { color: "var(--color-text-secondary)" },
  "&.cm-focused .cm-selectionBackground, .cm-selectionBackground, ::selection": { backgroundColor: "color-mix(in srgb, var(--color-primary) 22%, transparent) !important" },
  ".cm-cursor": { borderLeftColor: "var(--color-text-primary)" },
  // 默认高亮给标题加了下划线，像 VS Code 那样只保留加粗
  ".cm-line *": { textDecoration: "none" },
})

export type KnowledgeEditorHandle = { jumpTo: (offset: number) => void }

export const KnowledgeEditor = React.forwardRef<KnowledgeEditorHandle, {
  value: string
  onChange: (value: string) => void
  onSave: () => void
  /** Esc 放弃修改；不给就不响应 Esc */
  onCancel?: () => void
  ariaLabel: string
}>(function KnowledgeEditor({ value, onChange, onSave, onCancel, ariaLabel }, ref) {
  const editor = React.useRef<ReactCodeMirrorRef>(null)
  const save = React.useRef(onSave)
  save.current = onSave
  const cancel = React.useRef(onCancel)
  cancel.current = onCancel
  React.useImperativeHandle(ref, () => ({
    jumpTo: (offset) => {
      const view = editor.current?.view
      if (!view) return
      view.dispatch({ selection: { anchor: offset }, effects: EditorView.scrollIntoView(offset, { y: "start", yMargin: 24 }) })
      view.focus()
    },
  }), [])
  const extensions = React.useMemo(() => [
    markdown(),
    EditorView.lineWrapping,
    theme,
    EditorView.contentAttributes.of({ "aria-label": ariaLabel }),
    keymap.of([
      { key: "Mod-s", preventDefault: true, run: () => { save.current(); return true } },
      { key: "Escape", run: (view) => { if (view.composing || !cancel.current) return false; cancel.current(); return true } },
    ]),
  ], [ariaLabel])
  return (
    <CodeMirror ref={editor} value={value} onChange={onChange} extensions={extensions} autoFocus
      theme="none" basicSetup={{ foldGutter: false, highlightActiveLine: true, highlightActiveLineGutter: true }}
      className="min-h-[50vh]" />
  )
})
