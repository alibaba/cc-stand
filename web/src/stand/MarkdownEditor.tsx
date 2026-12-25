import { useEffect, useImperativeHandle, useRef, type Ref } from "react"
import { defaultKeymap, history, historyKeymap, indentLess, indentMore } from "@codemirror/commands"
import { deleteMarkupBackward, insertNewlineContinueMarkupCommand } from "@codemirror/lang-markdown"
import { syntaxTree } from "@codemirror/language"
import { Annotation, EditorSelection } from "@codemirror/state"
import { EditorView, keymap, placeholder, type Command } from "@codemirror/view"
import { closeFence, inCodeBlock } from "./codeBlocks"
import { headingsOf, livePreview, type Heading } from "./livePreview"

/** 不是人写的改动（别处改了、恢复了旧版本），不用再存 */
const external = Annotation.define<boolean>()

/** 给选中的文字加上或去掉标记；没选中时把光标放在标记中间 */
const wrap = (mark: string): Command => (view) => {
  view.dispatch(view.state.changeByRange((range) => {
    const { from, to } = range, size = mark.length
    const on = view.state.sliceDoc(from - size, from) === mark && view.state.sliceDoc(to, to + size) === mark
    return on
      ? { changes: [{ from: from - size, to: from }, { from: to, to: to + size }], range: EditorSelection.range(from - size, to - size) }
      : { changes: [{ from, insert: mark }, { from: to, insert: mark }], range: EditorSelection.range(from + size, to + size) }
  }), { userEvent: "input" })
  return true
}

const numbered = /^(\s*)(\d{1,3})([.)、])(\s*)(.*)$/

/**
 * 有序列表里回车接着编号。Markdown 认得的列表交给下面的 continueList；这里补上它不管、但人会这样写的：
 * 只写了「1. 」就回车、点后面没空格的「1.内容」、「1、内容」，以及紧跟在一段文字后面从 2 开始的。
 */
const continueNumbers: Command = (view) => {
  const { state } = view, { main } = state.selection
  const line = state.doc.lineAt(main.head)
  const item = numbered.exec(line.text)
  if (!item || state.selection.ranges.length > 1 || !main.empty) return false
  const [, indent, number, mark, space, content] = item
  // 光标还在编号里，或者是 3.14 这样的数字
  if (main.head < line.to - content.length || (!space && /^\d/.test(content))) return false
  const node = syntaxTree(state).resolveInner(line.from + indent.length, 1)
  for (let at: typeof node | null = node; at; at = at.parent) if (/Code/.test(at.name)) return false
  const isList = node.name === "ListMark"
  const follows = line.number > 1 && numbered.test(state.doc.line(line.number - 1).text)
  if (isList && (content || follows)) return false
  // 空的一项再回车就结束列表
  const change = !content && follows
    ? { from: line.from, to: line.to, insert: "" }
    : { from: main.head, insert: `\n${indent}${Number(number) + 1}${mark}${space || (content ? "" : " ")}` }
  view.dispatch({ changes: change, selection: { anchor: change.from + change.insert.length }, scrollIntoView: true, userEvent: "input" })
  return true
}

const continueList = insertNewlineContinueMarkupCommand({ nonTightLists: false })

/** Tab 只在列表和代码块里用来缩进，别处照常移动焦点 */
const indentCode: Command = (view) => {
  if (!inCodeBlock(view.state)) return false
  if (!view.state.selection.main.empty) return indentMore(view)
  view.dispatch(view.state.replaceSelection("  "), { userEvent: "input", scrollIntoView: true })
  return true
}
const inList = (command: Command): Command => (view) =>
  /^\s*([-*+]|\d+[.)])\s/.test(view.state.doc.lineAt(view.state.selection.main.head).text) && command(view)

const theme = EditorView.theme({
  "&": { fontSize: "15px" },
  "&.cm-focused": { outline: "none" },
  ".cm-scroller": { fontFamily: "inherit", lineHeight: "28px", overflow: "visible" },
  ".cm-content": { padding: "0", minHeight: "60vh", caretColor: "var(--color-text-primary)", color: "var(--color-text-secondary)" },
  ".cm-line": { padding: "0" },
  ".cm-placeholder": { color: "var(--color-text-subtle)" },
  ".md-heading": { fontWeight: "600", color: "var(--color-text-primary)" },
  ".md-h1": { fontSize: "24px", lineHeight: "36px" },
  ".md-h2": { fontSize: "19px", lineHeight: "30px", paddingTop: "8px" },
  ".md-h3": { fontSize: "16px", paddingTop: "4px" },
  ".md-strong": { fontWeight: "600", color: "var(--color-text-primary)" },
  ".md-em": { fontStyle: "italic" },
  ".md-strike": { textDecoration: "line-through" },
  ".md-code": { fontFamily: "var(--font-mono)", fontSize: "13px", backgroundColor: "var(--color-surface-muted)", borderRadius: "4px", padding: "2px 4px" },
  ".md-codeblock": { fontFamily: "var(--font-mono)", fontSize: "13px", lineHeight: "24px", backgroundColor: "var(--color-surface-muted)", padding: "0 14px" },
  ".md-codeblock-first": { borderRadius: "8px 8px 0 0", paddingTop: "6px" },
  ".md-codeblock-last": { borderRadius: "0 0 8px 8px", paddingBottom: "6px" },
  ".md-codeblock-first.md-codeblock-last": { borderRadius: "8px" },
  ".md-codeinfo": { color: "var(--color-text-muted)", fontSize: "12px" },
  ".cm-tooltip.cm-tooltip-autocomplete": { border: "1px solid var(--color-border)", borderRadius: "8px", backgroundColor: "var(--color-surface)", boxShadow: "0 8px 24px rgb(0 0 0 / 0.12)", padding: "4px", overflow: "hidden" },
  ".cm-tooltip.cm-tooltip-autocomplete > ul": { fontFamily: "inherit", minWidth: "180px", maxHeight: "240px" },
  ".cm-tooltip.cm-tooltip-autocomplete > ul > li": { padding: "4px 10px", borderRadius: "6px", fontSize: "14px", lineHeight: "22px", color: "var(--color-text-secondary)" },
  ".cm-tooltip.cm-tooltip-autocomplete > ul > li[aria-selected]": { backgroundColor: "var(--color-surface-muted)", color: "var(--color-text-primary)" },
  ".md-quote": { borderLeft: "3px solid var(--color-border-strong)", paddingLeft: "14px", color: "var(--color-text-muted)" },
  ".md-properties": { fontFamily: "var(--font-mono)", fontSize: "12px", lineHeight: "22px", color: "var(--color-text-muted)" },
  ".md-mark": { color: "var(--color-text-subtle)", fontWeight: "400" },
  ".md-listmark": { color: "var(--color-text-muted)" },
  ".md-bullet": { color: "var(--color-text-muted)", display: "inline-block", width: "0.8em", fontWeight: "700", transform: "scale(1.4)", transformOrigin: "left center" },
  ".md-checkbox": { margin: "0 6px 0 0", verticalAlign: "-1px", cursor: "pointer", accentColor: "var(--color-primary)" },
  ".md-link": { color: "var(--color-primary)", textDecoration: "underline", textUnderlineOffset: "3px" },
  ".md-link[data-url]": { cursor: "pointer" },
  ".md-rule": { display: "inline-block", width: "100%", verticalAlign: "middle", borderTop: "1px solid var(--color-border-strong)" },
  ".md-image": { display: "inline-block", maxWidth: "100%", borderRadius: "6px" },
  ".md-table": { fontSize: "14px", overflowX: "auto", cursor: "text", padding: "4px 0" },
  ".md-table table": { margin: "0" },
})

export type MarkdownEditorHandle = { goTo: (heading: Heading) => void }

/** 文档正文：直接就是效果，点进去就能改，用 Markdown 语法写（见 livePreview.ts） */
export function MarkdownEditor({ value, onChange, onSave, onBlur, onHeadings, autoFocus, ariaLabel, handle }: {
  value: string
  onChange: (value: string) => void
  onSave: () => void
  onBlur: () => void
  onHeadings: (headings: Heading[]) => void
  autoFocus?: boolean
  ariaLabel: string
  handle?: Ref<MarkdownEditorHandle>
}) {
  const parent = useRef<HTMLDivElement>(null)
  const view = useRef<EditorView>(undefined)
  // 编辑器内部一律用 \n，写出去时换回文件原来的换行
  const crlf = value.includes("\r\n")
  const text = crlf ? value.replaceAll("\r\n", "\n") : value
  const latest = useRef({ text, crlf, onChange, onSave, onBlur, onHeadings })
  latest.current = { text, crlf, onChange, onSave, onBlur, onHeadings }

  useEffect(() => {
    const editor = new EditorView({
      parent: parent.current!,
      doc: latest.current.text,
      extensions: [
        keymap.of([
          { key: "Mod-s", run: () => { latest.current.onSave(); return true } },
          { key: "Mod-b", run: wrap("**") },
          { key: "Mod-i", run: wrap("*") },
          { key: "Enter", run: (target) => closeFence(target) || continueNumbers(target) || continueList(target) },
          { key: "Backspace", run: deleteMarkupBackward },
          { key: "Tab", run: (target) => indentCode(target) || inList(indentMore)(target), shift: (target) => inCodeBlock(target.state) ? indentLess(target) : inList(indentLess)(target) },
        ]),
        livePreview,
        history(),
        keymap.of([...defaultKeymap, ...historyKeymap]),
        EditorView.lineWrapping,
        placeholder("开始写，支持 Markdown"),
        EditorView.contentAttributes.of({ "aria-label": ariaLabel }),
        EditorView.domEventHandlers({ blur: () => { latest.current.onBlur() } }),
        EditorView.updateListener.of((update) => {
          if (update.docChanged && !update.transactions.some((transaction) => transaction.annotation(external))) {
            const written = update.state.doc.toString()
            latest.current.onChange(latest.current.crlf ? written.replaceAll("\n", "\r\n") : written)
          }
          if (update.docChanged || syntaxTree(update.startState) !== syntaxTree(update.state)) latest.current.onHeadings(headingsOf(update.state))
        }),
        theme,
      ],
    })
    view.current = editor
    latest.current.onHeadings(headingsOf(editor.state))
    if (autoFocus) editor.focus()
    return () => editor.destroy()
    // 只建一次：内容的变化在下面同步，回调走 latest
  }, [])

  useEffect(() => {
    const editor = view.current!
    const before = editor.state.doc.toString()
    if (before === text) return
    // 只换掉不一样的那一段，光标和滚动位置留在原处
    let from = 0, end = before.length, newEnd = text.length
    while (from < Math.min(end, newEnd) && before[from] === text[from]) from++
    while (end > from && newEnd > from && before[end - 1] === text[newEnd - 1]) { end--; newEnd-- }
    editor.dispatch({ changes: { from, to: end, insert: text.slice(from, newEnd) }, annotations: external.of(true) })
  }, [text])

  useImperativeHandle(handle,() => ({
    goTo: ({ from }) => view.current?.dispatch({ effects: EditorView.scrollIntoView(Math.min(from, view.current.state.doc.length), { y: "start", yMargin: 16 }) }),
  }), [])

  return <div ref={parent} />
}
