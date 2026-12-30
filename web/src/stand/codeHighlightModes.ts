import { StreamLanguage, type StreamParser } from "@codemirror/language"
import type { CodeParser } from "./codeHighlight"
import { c, cpp, csharp, java, kotlin, scala } from "@codemirror/legacy-modes/mode/clike"
import { diff } from "@codemirror/legacy-modes/mode/diff"
import { dockerFile } from "@codemirror/legacy-modes/mode/dockerfile"
import { go } from "@codemirror/legacy-modes/mode/go"
import { properties } from "@codemirror/legacy-modes/mode/properties"
import { python } from "@codemirror/legacy-modes/mode/python"
import { shell } from "@codemirror/legacy-modes/mode/shell"
import { msSQL, mySQL, pgSQL, plSQL, sqlite, standardSQL } from "@codemirror/legacy-modes/mode/sql"
import { toml } from "@codemirror/legacy-modes/mode/toml"
import { xml } from "@codemirror/legacy-modes/mode/xml"
import { yaml } from "@codemirror/legacy-modes/mode/yaml"

type LegacyMode = typeof standardSQL

const MODE_MAP: Record<string, LegacyMode> = {
  sql: standardSQL,
  mysql: mySQL,
  plsql: plSQL,
  pgsql: pgSQL,
  postgresql: pgSQL,
  postgres: pgSQL,
  sqlite,
  mssql: msSQL,
  java,
  c,
  h: c,
  cpp,
  cc: cpp,
  cxx: cpp,
  hpp: cpp,
  "c++": cpp,
  cs: csharp,
  csharp,
  "c#": csharp,
  kt: kotlin,
  kotlin,
  scala,
  xml,
  svg: xml,
  plist: xml,
  pom: xml,
  bash: shell,
  sh: shell,
  shell,
  zsh: shell,
  yaml,
  yml: yaml,
  go,
  golang: go,
  python,
  py: python,
  diff,
  patch: diff,
  dockerfile: dockerFile,
  docker: dockerFile,
  properties,
  ini: properties,
  env: properties,
  conf: properties,
  toml,
}

const parserCache = new Map<LegacyMode, CodeParser>()

export function getLazyParser(normalizedLanguage: string): CodeParser | null {
  const mode = MODE_MAP[normalizedLanguage]
  if (!mode) return null
  let parser = parserCache.get(mode)
  if (!parser) {
    // @codemirror/legacy-modes ships types referencing @codemirror/streamparser while runtime matches @codemirror/language
    parser = StreamLanguage.define(mode as unknown as StreamParser<unknown>).parser
    parserCache.set(mode, parser)
  }
  return parser
}
