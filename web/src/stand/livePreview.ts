import { markdown, markdownLanguage } from "@codemirror/lang-markdown"
import { ensureSyntaxTree, syntaxTree } from "@codemirror/language"
import { StateField, type EditorState, type Extension, type Range } from "@codemirror/state"
import { Decoration, EditorView, ViewPlugin, WidgetType, type DecorationSet, type ViewUpdate } from "@codemirror/view"
import { createRoot, type Root } from "react-dom/client"
import { createElement } from "react"
import Markdown from "react-markdown"
import remarkGfm from "remark-gfm"
import { codeBlocks, codeLanguages } from "./codeBlocks"

// 边写边显示效果：文件里始终是原样的 Markdown，这里只决定怎么画。标记（#、**、链接地址等）平时藏起来，
// 光标走到那一行才露出来，好让人改。写法和 Obsidian 的实时预览一致。

const hide = Decoration.replace({})
const line = (name: string) => Decoration.line({ class: name })
const mark = (name: string, attributes?: Record<string, string>) => Decoration.mark({ class: name, attributes })

class Bullet extends WidgetType {
  eq() { return true }
  toDOM() {
    const dot = document.createElement("span")
    dot.className = "md-bullet"
    dot.textContent = "•"
    return dot
  }
}

class Checkbox extends WidgetType {
  constructor(readonly checked: boolean) { super() }
  eq(other: Checkbox) { return other.checked === this.checked }
  toDOM(view: EditorView) {
    const box = document.createElement("input")
    box.type = "checkbox"
    box.checked = this.checked
    box.className = "md-checkbox"
    box.setAttribute("aria-label", this.checked ? "已完成" : "未完成")
    box.addEventListener("mousedown", (event) => {
      event.preventDefault()
      const at = view.posAtDOM(box)
      view.dispatch({ changes: { from: at + 1, to: at + 2, insert: this.checked ? " " : "x" }, userEvent: "input.toggle" })
    })
    return box
  }
  ignoreEvent() { return true }
}

class Rule extends WidgetType {
  eq() { return true }
  toDOM() {
    const rule = document.createElement("span")
    rule.className = "md-rule"
    return rule
  }
}

class Picture extends WidgetType {
  constructor(readonly url: string, readonly alt: string) { super() }
  eq(other: Picture) { return other.url === this.url && other.alt === this.alt }
  toDOM(view: EditorView) {
    const image = document.createElement("img")
    image.src = this.url
    image.alt = this.alt
    image.className = "md-image"
    image.addEventListener("load", () => view.requestMeasure())
    return image
  }
}

/** 表格整块画出来，用的是和别处一样的渲染；点一下回到源码 */
class Table extends WidgetType {
  private root?: Root
  constructor(readonly source: string) { super() }
  eq(other: Table) { return other.source === this.source }
  toDOM(view: EditorView) {
    const box = document.createElement("div")
    box.className = "md-table prose max-w-none dark:prose-invert"
    this.root = createRoot(box)
    this.root.render(createElement(Markdown, { remarkPlugins: [remarkGfm] }, this.source))
    requestAnimationFrame(() => view.requestMeasure())
    return box
  }
  destroy() {
    const { root } = this
    setTimeout(() => root?.unmount()) // 可能正在 React 的渲染里，不能当场卸
  }
  ignoreEvent() { return false }
}

/** 选区碰到的行：这些行显示源码 */
function touches(state: EditorState, from: number, to: number) {
  const start = state.doc.lineAt(from).from, end = state.doc.lineAt(to).to
  return state.selection.ranges.some((range) => range.from <= end && range.to >= start)
}

const isWebLink = (url: string) => /^https?:\/\//i.test(url)

/** 开头的 YAML 属性（--- 包起来的一段）到哪里结束；没有时是 0。Markdown 语法会把它认成分隔线和标题，要跳过 */
function propertiesEnd(state: EditorState) {
  if (state.doc.line(1).text !== "---") return 0
  for (let number = 2; number <= Math.min(state.doc.lines, 100); number++) {
    if (state.doc.line(number).text === "---") return state.doc.line(number).to
  }
  return 0
}

function decorate(view: EditorView): DecorationSet {
  const { state } = view
  const out: Range<Decoration>[] = []
  const properties = propertiesEnd(state)
  const add = (from: number, to: number, value: Decoration) => {
    // 藏起来或换成别的样子的，只能在一行之内
    if (from < to && (value.spec.class || to <= state.doc.lineAt(from).to)) out.push(value.range(from, to))
  }
  const eachLine = (from: number, to: number, value: Decoration) => {
    for (let at = state.doc.lineAt(from); ; at = state.doc.line(at.number + 1)) {
      out.push(value.range(at.from))
      if (at.to >= to || at.number === state.doc.lines) return
    }
  }
  if (properties) eachLine(0, properties, line("md-properties"))
  for (const { from, to } of view.visibleRanges) {
    syntaxTree(state).iterate({ from, to, enter: (node) => {
      if (node.name !== "Document" && node.from < properties) return false
      const editing = view.hasFocus && touches(state, node.from, node.to)
      const heading = /^(?:ATX|Setext)Heading(\d)$/.exec(node.name)
      if (heading) {
        out.push(line(`md-heading md-h${heading[1]}`).range(state.doc.lineAt(node.from).from))
        return
      }
      switch (node.name) {
        case "HeaderMark": {
          if (editing) return add(node.from, node.to, mark("md-mark"))
          // 连同后面的空格一起藏
          const end = state.doc.lineAt(node.from).to
          return add(node.from, Math.min(end, node.to + (state.sliceDoc(node.to, node.to + 1) === " " ? 1 : 0)), hide)
        }
        case "StrongEmphasis": return add(node.from, node.to, mark("md-strong"))
        case "Emphasis": return add(node.from, node.to, mark("md-em"))
        case "Strikethrough": return add(node.from, node.to, mark("md-strike"))
        case "InlineCode": return add(node.from, node.to, mark("md-code"))
        case "EmphasisMark": case "StrikethroughMark":
          return add(node.from, node.to, editing ? mark("md-mark") : hide)
        case "CodeMark": {
          // 代码块的 ``` 要等光标离开整个代码块才藏
          const block = node.node.parent?.name === "FencedCode" ? node.node.parent : node
          return add(node.from, node.to, view.hasFocus && touches(state, block.from, block.to) ? mark("md-mark") : hide)
        }
        case "FencedCode": case "CodeBlock":
          out.push(line("md-codeblock-first").range(state.doc.lineAt(node.from).from), line("md-codeblock-last").range(state.doc.lineAt(node.to).from))
          return eachLine(node.from, node.to, line("md-codeblock"))
        case "CodeInfo": return add(node.from, node.to, mark("md-codeinfo"))
        case "Blockquote": return eachLine(node.from, node.to, line("md-quote"))
        case "QuoteMark":
          return add(node.from, node.to + (state.sliceDoc(node.to, node.to + 1) === " " ? 1 : 0), editing ? mark("md-mark") : hide)
        case "ListMark": {
          const item = node.node.parent
          if (item?.getChild("Task") && !editing) return add(node.from, node.to + 1, hide)
          if (item?.parent?.name === "BulletList" && !editing) return add(node.from, node.to, Decoration.replace({ widget: new Bullet() }))
          return add(node.from, node.to, mark("md-listmark"))
        }
        case "TaskMarker":
          return add(node.from, node.to, Decoration.replace({ widget: new Checkbox(/x/i.test(state.sliceDoc(node.from, node.to))) }))
        case "HorizontalRule":
          return editing ? undefined : add(node.from, node.to, Decoration.replace({ widget: new Rule() }))
        case "Image": {
          const url = node.node.getChild("URL")
          const address = url ? state.sliceDoc(url.from, url.to) : ""
          if (editing || !isWebLink(address)) return false
          add(node.from, node.to, Decoration.replace({ widget: new Picture(address, /^!\[([^\]]*)/.exec(state.sliceDoc(node.from, node.to))?.[1] ?? "") }))
          return false
        }
        case "Link": {
          const url = node.node.getChild("URL")
          const marks = node.node.getChildren("LinkMark")
          if (!url || marks.length < 2) return // 只是方括号，不一定是链接
          const address = state.sliceDoc(url.from, url.to)
          add(marks[0].to, marks[1].from, mark("md-link", isWebLink(address) ? { "data-url": address, title: address } : undefined))
          if (editing) {
            add(node.from, marks[0].to, mark("md-mark"))
            add(marks[1].from, node.to, mark("md-mark"))
          } else {
            add(node.from, marks[0].to, hide)
            add(marks[1].from, node.to, hide)
          }
          return
        }
        case "URL": {
          // 直接写在正文里的网址
          if (node.node.parent?.name === "Link" || node.node.parent?.name === "Image") return
          const address = state.sliceDoc(node.from, node.to)
          return add(node.from, node.to, mark("md-link", isWebLink(address) ? { "data-url": address } : undefined))
        }
      }
    } })
  }
  return Decoration.set(out, true)
}

const inline = ViewPlugin.fromClass(class {
  decorations: DecorationSet
  stale = false
  constructor(view: EditorView) { this.decorations = decorate(view) }
  update(update: ViewUpdate) {
    // 输入法正在组字时重画会打断它：先跟着文字移位置，组完再画
    if (update.view.composing) {
      this.decorations = this.decorations.map(update.changes)
      this.stale = true
    } else if (this.stale || update.docChanged || update.viewportChanged || update.selectionSet || update.focusChanged || syntaxTree(update.startState) !== syntaxTree(update.state)) {
      this.decorations = decorate(update.view)
      this.stale = false
    }
  }
}, {
  decorations: (plugin) => plugin.decorations,
  eventHandlers: {
    compositionend(_event, view) {
      setTimeout(() => { if (this.stale && view.dom.isConnected) view.dispatch({}) }, 60)
    },
    mousedown(event) {
      const target = event.target as HTMLElement
      const link = target.closest?.("[data-url], .md-table a")
      const url = link?.getAttribute("data-url") ?? link?.getAttribute("href") ?? ""
      // 没在改这一行时点链接就是打开；正在改时按住 ⌘ 或 Ctrl 再点
      if (!isWebLink(url) || event.button !== 0 || (target.closest(".cm-line")?.querySelector(".md-mark") && !event.metaKey && !event.ctrlKey)) return false
      event.preventDefault()
      window.open(url, "_blank", "noopener,noreferrer")
      return true
    },
  },
})

function tablesOf(state: EditorState): DecorationSet {
  const out: Range<Decoration>[] = []
  // 表格要整块替换，只能一次算完整篇
  wholeTree(state).iterate({ enter: (node) => {
    if (node.name === "Document") return
    if (node.name === "Table" && !touches(state, node.from, node.to)) {
      const from = state.doc.lineAt(node.from).from, to = state.doc.lineAt(node.to).to
      out.push(Decoration.replace({ widget: new Table(state.sliceDoc(from, to)), block: true }).range(from, to))
    }
    return false
  } })
  return Decoration.set(out)
}

/** 整篇的语法树。解析有时间上限，超大的文档先拿到一部分，后台解析完会再更新 */
const wholeTree = (state: EditorState) => ensureSyntaxTree(state, state.doc.length, 50) ?? syntaxTree(state)

const tables = StateField.define<DecorationSet>({
  create: tablesOf,
  update: (value, transaction) =>
    transaction.docChanged || transaction.selection || syntaxTree(transaction.startState) !== syntaxTree(transaction.state)
      ? tablesOf(transaction.state) : value,
  provide: (field) => EditorView.decorations.from(field),
})

export type Heading = { title: string; level: number; from: number }

/** 正文里的标题，给大纲用 */
export function headingsOf(state: EditorState): Heading[] {
  const out: Heading[] = []
  const properties = propertiesEnd(state)
  wholeTree(state).iterate({ enter: ({ name, from, to }) => {
    const level = /^(?:ATX|Setext)Heading(\d)$/.exec(name)?.[1]
    if (level && from >= properties) {
      const title = state.sliceDoc(from, to).split("\n")[0].replace(/^\s*#+\s*/, "").replace(/\s+#+\s*$/, "").replace(/[*_`~]/g, "")
      if (title) out.push({ title, level: Number(level), from })
    }
    return name === "Document"
  } })
  return out
}

export const livePreview: Extension = [markdown({ base: markdownLanguage, codeLanguages, addKeymap: false }), codeBlocks, inline, tables]
