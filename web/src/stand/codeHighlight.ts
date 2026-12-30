import { parser as cssParser } from "@lezer/css"
import { highlightTree, tagHighlighter, tags } from "@lezer/highlight"
import { parser as htmlParser } from "@lezer/html"
import { parser as jsParser } from "@lezer/javascript"
import { parser as jsonParser } from "@lezer/json"

export type HighlightTreeInput = Parameters<typeof highlightTree>[0]

export interface CodeParser {
  parse(input: string): HighlightTreeInput
}

export interface HighlightSegment {
  text: string
  className?: string
}

const MAX_HIGHLIGHT_CHARS = 100_000

const highlighter = tagHighlighter([
  {
    tag: [
      tags.keyword,
      tags.controlKeyword,
      tags.moduleKeyword,
      tags.definitionKeyword,
      tags.operatorKeyword,
    ],
    class: "tok-keyword",
  },
  { tag: [tags.string, tags.special(tags.string), tags.character], class: "tok-string" },
  { tag: [tags.number, tags.bool, tags.atom, tags.null, tags.integer, tags.float], class: "tok-number" },
  { tag: [tags.typeName, tags.className, tags.tagName, tags.namespace, tags.macroName], class: "tok-type" },
  {
    tag: [
      tags.function(tags.variableName),
      tags.definition(tags.variableName),
      tags.definition(tags.propertyName),
      tags.labelName,
    ],
    class: "tok-fn",
  },
  { tag: [tags.propertyName, tags.attributeName], class: "tok-prop" },
  { tag: [tags.comment, tags.lineComment, tags.blockComment, tags.docComment], class: "tok-comment" },
  { tag: [tags.meta, tags.processingInstruction, tags.annotation], class: "tok-meta" },
  {
    tag: [
      tags.operator,
      tags.compareOperator,
      tags.logicOperator,
      tags.arithmeticOperator,
      tags.bitwiseOperator,
      tags.updateOperator,
      tags.definitionOperator,
    ],
    class: "tok-operator",
  },
  { tag: tags.regexp, class: "tok-regexp" },
  { tag: [tags.deleted, tags.invalid], class: "tok-deleted" },
  { tag: tags.inserted, class: "tok-inserted" },
])

const tsParser = jsParser.configure({ dialect: "ts" })
const jsxParser = jsParser.configure({ dialect: "jsx" })
const tsxParser = jsParser.configure({ dialect: "ts jsx" })

const SYNC_PARSERS: Record<string, CodeParser> = {
  js: jsParser,
  javascript: jsParser,
  mjs: jsParser,
  cjs: jsParser,
  jsx: jsxParser,
  ts: tsParser,
  typescript: tsParser,
  mts: tsParser,
  cts: tsParser,
  tsx: tsxParser,
  json: jsonParser,
  jsonc: jsonParser,
  json5: jsonParser,
  html: htmlParser,
  htm: htmlParser,
  css: cssParser,
  scss: cssParser,
  less: cssParser,
}

const LAZY_LANGUAGES = new Set([
  "sql",
  "mysql",
  "plsql",
  "pgsql",
  "postgresql",
  "postgres",
  "sqlite",
  "mssql",
  "java",
  "c",
  "h",
  "cpp",
  "cc",
  "cxx",
  "hpp",
  "c++",
  "cs",
  "csharp",
  "c#",
  "kt",
  "kotlin",
  "scala",
  "xml",
  "svg",
  "plist",
  "pom",
  "bash",
  "sh",
  "shell",
  "zsh",
  "yaml",
  "yml",
  "go",
  "golang",
  "python",
  "py",
  "diff",
  "patch",
  "dockerfile",
  "docker",
  "properties",
  "ini",
  "env",
  "conf",
  "toml",
])

type LazyModesModule = typeof import("./codeHighlightModes")

let lazyModesLoaded: LazyModesModule | null = null
let lazyModesPromise: Promise<LazyModesModule> | null = null

export function normalizeLanguage(language: string): string {
  return language.trim().toLowerCase()
}

function tokenizeWithParser(code: string, parser: CodeParser): HighlightSegment[] {
  const tree = parser.parse(code)
  const segments: HighlightSegment[] = []
  let cursor = 0

  highlightTree(tree, highlighter, (from, to, classes) => {
    if (from > cursor) {
      segments.push({ text: code.slice(cursor, from) })
    }
    if (to > from) {
      segments.push({ text: code.slice(from, to), className: classes || undefined })
    }
    cursor = Math.max(cursor, to)
  })

  if (cursor < code.length) {
    segments.push({ text: code.slice(cursor) })
  }
  return segments
}

/** 同步高亮 JS/TS/JSON/HTML/CSS，以及已缓存的懒加载语言 */
export function highlightCodeSync(code: string, language: string): HighlightSegment[] | null {
  if (!code || code.length > MAX_HIGHLIGHT_CHARS) return null
  const lang = normalizeLanguage(language)
  if (!lang) return null
  const syncParser = SYNC_PARSERS[lang]
  if (syncParser) return tokenizeWithParser(code, syncParser)
  if (lazyModesLoaded && LAZY_LANGUAGES.has(lang)) {
    const parser = lazyModesLoaded.getLazyParser(lang)
    if (parser) return tokenizeWithParser(code, parser)
  }
  return null
}

export function hasLazyHighlighter(language: string): boolean {
  return LAZY_LANGUAGES.has(normalizeLanguage(language))
}

/** 懒加载 `@codemirror/legacy-modes` 并输出纯文本/类名分段（零 innerHTML） */
export async function highlightCodeAsync(code: string, language: string): Promise<HighlightSegment[] | null> {
  if (!code || code.length > MAX_HIGHLIGHT_CHARS) return null
  const lang = normalizeLanguage(language)
  if (!LAZY_LANGUAGES.has(lang)) return highlightCodeSync(code, lang)

  lazyModesPromise ??= import("./codeHighlightModes")
    .then((mod) => {
      lazyModesLoaded = mod
      return mod
    })
    .catch((err) => {
      lazyModesPromise = null
      throw err
    })

  const mod = await lazyModesPromise
  const parser = mod.getLazyParser(lang)
  return parser ? tokenizeWithParser(code, parser) : null
}
