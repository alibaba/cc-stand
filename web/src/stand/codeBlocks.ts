import { autocompletion, type Completion, type CompletionContext } from "@codemirror/autocomplete"
import { HighlightStyle, LanguageDescription, LanguageSupport, StreamLanguage, syntaxHighlighting, syntaxTree, type StreamParser } from "@codemirror/language"
import type { EditorState, Extension } from "@codemirror/state"
import type { Command, EditorView } from "@codemirror/view"
import { tags } from "@lezer/highlight"

// ``` 代码块：打 ``` 和语言名时给候选，回车补上结尾，按语言着色。每种语言用到时才下载。

type Load = () => Promise<StreamParser<unknown>>

// 常用的在前：候选按这个顺序排。第二项是别名，写哪个都认
const languages: [name: string, aliases: string[], load: Load | null][] = [
  ["python", ["py"], () => import("@codemirror/legacy-modes/mode/python").then((mode) => mode.python)],
  ["javascript", ["js", "jsx"], () => import("@codemirror/legacy-modes/mode/javascript").then((mode) => mode.javascript)],
  ["json", [], () => import("@codemirror/legacy-modes/mode/javascript").then((mode) => mode.json)],
  ["typescript", ["ts", "tsx"], () => import("@codemirror/legacy-modes/mode/javascript").then((mode) => mode.typescript)],
  ["bash", ["shell", "sh", "zsh"], () => import("@codemirror/legacy-modes/mode/shell").then((mode) => mode.shell)],
  ["go", [], () => import("@codemirror/legacy-modes/mode/go").then((mode) => mode.go)],
  ["java", [], () => import("@codemirror/legacy-modes/mode/clike").then((mode) => mode.java)],
  ["sql", [], () => import("@codemirror/legacy-modes/mode/sql").then((mode) => mode.standardSQL)],
  ["yaml", ["yml"], () => import("@codemirror/legacy-modes/mode/yaml").then((mode) => mode.yaml)],
  ["html", [], () => import("@codemirror/legacy-modes/mode/xml").then((mode) => mode.html)],
  ["css", [], () => import("@codemirror/legacy-modes/mode/css").then((mode) => mode.css)],
  ["markdown", ["md"], null],
  ["mermaid", [], null],
  ["text", [], null],
  ["c", [], () => import("@codemirror/legacy-modes/mode/clike").then((mode) => mode.c)],
  ["cpp", ["c++"], () => import("@codemirror/legacy-modes/mode/clike").then((mode) => mode.cpp)],
  ["csharp", ["c#", "cs"], () => import("@codemirror/legacy-modes/mode/clike").then((mode) => mode.csharp)],
  ["rust", ["rs"], () => import("@codemirror/legacy-modes/mode/rust").then((mode) => mode.rust)],
  ["kotlin", ["kt"], () => import("@codemirror/legacy-modes/mode/clike").then((mode) => mode.kotlin)],
  ["swift", [], () => import("@codemirror/legacy-modes/mode/swift").then((mode) => mode.swift)],
  ["objectivec", ["objc"], () => import("@codemirror/legacy-modes/mode/clike").then((mode) => mode.objectiveC)],
  ["dart", [], () => import("@codemirror/legacy-modes/mode/clike").then((mode) => mode.dart)],
  ["scala", [], () => import("@codemirror/legacy-modes/mode/clike").then((mode) => mode.scala)],
  ["php", [], null],
  ["ruby", ["rb"], () => import("@codemirror/legacy-modes/mode/ruby").then((mode) => mode.ruby)],
  ["perl", [], () => import("@codemirror/legacy-modes/mode/perl").then((mode) => mode.perl)],
  ["lua", [], () => import("@codemirror/legacy-modes/mode/lua").then((mode) => mode.lua)],
  ["r", [], () => import("@codemirror/legacy-modes/mode/r").then((mode) => mode.r)],
  ["groovy", ["gradle"], () => import("@codemirror/legacy-modes/mode/groovy").then((mode) => mode.groovy)],
  ["powershell", ["ps1"], () => import("@codemirror/legacy-modes/mode/powershell").then((mode) => mode.powerShell)],
  ["dockerfile", ["docker"], () => import("@codemirror/legacy-modes/mode/dockerfile").then((mode) => mode.dockerFile)],
  ["nginx", [], () => import("@codemirror/legacy-modes/mode/nginx").then((mode) => mode.nginx)],
  ["toml", [], () => import("@codemirror/legacy-modes/mode/toml").then((mode) => mode.toml)],
  ["properties", ["ini"], () => import("@codemirror/legacy-modes/mode/properties").then((mode) => mode.properties)],
  ["xml", [], () => import("@codemirror/legacy-modes/mode/xml").then((mode) => mode.xml)],
  ["scss", [], () => import("@codemirror/legacy-modes/mode/css").then((mode) => mode.sCSS)],
  ["less", [], () => import("@codemirror/legacy-modes/mode/css").then((mode) => mode.less)],
  ["diff", ["patch"], () => import("@codemirror/legacy-modes/mode/diff").then((mode) => mode.diff)],
  ["protobuf", ["proto"], () => import("@codemirror/legacy-modes/mode/protobuf").then((mode) => mode.protobuf)],
  ["latex", ["tex"], () => import("@codemirror/legacy-modes/mode/stex").then((mode) => mode.stex)],
]

const names = languages.flatMap(([name, aliases]) => [name, ...aliases])

/** 给 Markdown 解析器用：按 ``` 后面的名字找语言 */
export const codeLanguages = languages.flatMap(([name, alias, load]) => load ? [LanguageDescription.of({
  name, alias, load: async () => new LanguageSupport(StreamLanguage.define(await load())),
})] : [])

const fence = /^(\s*)(`{3,}|~{3,})\s*([^\s`]*)$/

/** 光标在一个代码块开头那一行的末尾时，返回这一行拆开的样子 */
function openingFence(state: EditorState, pos: number) {
  const line = state.doc.lineAt(pos)
  const match = fence.exec(line.text)
  if (!match || pos !== line.to) return null
  for (let node: ReturnType<typeof syntaxTree>["topNode"] | null = syntaxTree(state).resolveInner(line.from + match[1].length, 1); node; node = node.parent) {
    if (node.name === "FencedCode") {
      return node.from >= line.from ? { line, indent: match[1], mark: match[2], language: match[3] } : null
    }
  }
  return null
}

/** 填上语言名；还没有结尾时补上，光标放进代码块里 */
function openBlock(view: EditorView, at: NonNullable<ReturnType<typeof openingFence>>, language: string) {
  const { state } = view, { line, indent, mark } = at
  // 后面可能还有别的代码块，解析器会把它们的 ``` 当成这个的结尾；所以数整篇里的，成单说明这个还没结尾
  let fences = 0
  for (const text of state.doc.iterLines()) if (/^\s*(`{3,}|~{3,})/.test(text)) fences++
  const head = indent + mark + language
  const body = fences % 2 ? `\n${indent}\n${indent}${mark}${line.to === state.doc.length ? "\n" : ""}` : ""
  view.dispatch({
    changes: { from: line.from, to: line.to, insert: head + body },
    selection: { anchor: line.from + head.length + (body ? 1 + indent.length : 0) },
    scrollIntoView: true, userEvent: "input",
  })
}

/** 在 ``` 那一行回车：补上结尾。已经有结尾时照常换行 */
export const closeFence: Command = (view) => {
  const { state } = view, { main } = state.selection
  const at = main.empty ? openingFence(state, main.head) : null
  if (!at) return false
  const before = state.doc.length
  openBlock(view, at, at.language)
  return view.state.doc.length > before
}

export const inCodeBlock = (state: EditorState) => {
  for (let node: ReturnType<typeof syntaxTree>["topNode"] | null = syntaxTree(state).resolveInner(state.selection.main.head, -1); node; node = node.parent) {
    if (node.name === "FencedCode") return true
  }
  return false
}

function completeLanguage({ state, pos }: CompletionContext) {
  const at = openingFence(state, pos)
  if (!at?.language) return null
  const typed = at.language.toLowerCase()
  const options: Completion[] = names.filter((name) => name.startsWith(typed))
    .sort((a, b) => Number(b === typed) - Number(a === typed))
    .map((label) => ({
      label,
      apply: (view) => {
        const now = openingFence(view.state, view.state.selection.main.head)
        if (now) openBlock(view, now, label)
      },
    }))
  return options.length ? { from: pos - at.language.length, options, filter: false } : null
}

const colors = HighlightStyle.define([
  { tag: [tags.keyword, tags.modifier, tags.operatorKeyword, tags.tagName], color: "var(--color-decision)" },
  { tag: [tags.string, tags.special(tags.string), tags.regexp, tags.inserted], color: "var(--color-success)" },
  { tag: [tags.number, tags.bool, tags.null, tags.atom, tags.attributeName], color: "var(--color-warning)" },
  { tag: [tags.definition(tags.variableName), tags.function(tags.variableName), tags.propertyName, tags.typeName, tags.className, tags.standard(tags.variableName)], color: "var(--color-primary)" },
  { tag: tags.deleted, color: "var(--color-destructive)" },
  { tag: [tags.comment, tags.meta], color: "var(--color-text-muted)" },
])

export const codeBlocks: Extension = [
  syntaxHighlighting(colors),
  autocompletion({ override: [completeLanguage], icons: false }),
]
