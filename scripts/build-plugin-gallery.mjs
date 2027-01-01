#!/usr/bin/env node
/**
 * 基于 GitHub Topic（cc-stand-plugin）构建静态插件 Gallery 索引（index.json）。
 *
 * 用法：
 *   GITHUB_TOKEN=... node scripts/build-plugin-gallery.mjs --out build/plugin-gallery/index.json
 *
 * 机制（参照 herdr.dev/gallery/）：
 * 1. 搜索带有 topic:cc-stand-plugin 的公开 GitHub 仓库；
 * 2. 扫描仓库根或子目录下的 plugin.yaml，做结构化清单校验（过滤空壳、官方保留 ID 抢注与非法声明）；
 * 3. 采集原仓库 stargazers_count、pushed_at、owner 头像与目录直链，用于按 Star / 最近更新排序与贡献者 credit。
 */

import fs from "node:fs"
import path from "node:path"
import { pathToFileURL } from "node:url"

export const DEFAULT_TOPIC = process.env.CC_STAND_PLUGIN_TOPIC || "cc-stand-plugin"
export const SUPPORTED_API_VERSION = "cc-stand.plugin/v1"
export const RESERVED_OFFICIAL_IDS = new Set(["todos", "calendar", "workspace"])

const ID_RE = /^[a-z0-9][a-z0-9-]{0,31}$/
const SUB_ID_RE = /^[a-z0-9][a-z0-9_-]{0,47}$/
const VALID_RISKS = new Set(["read", "local_write", "external_write"])
const VALID_SIDE_EFFECTS = new Set(["read", "local_write", "external_write"])

function stripQuotes(value) {
  const trimmed = String(value ?? "").trim()
  if ((trimmed.startsWith('"') && trimmed.endsWith('"')) || (trimmed.startsWith("'") && trimmed.endsWith("'"))) {
    return trimmed.slice(1, -1).trim()
  }
  return trimmed
}

function stripInlineComment(line) {
  let quote = ""
  for (let i = 0; i < line.length; i++) {
    const ch = line[i]
    if (quote) {
      if (ch === "\\") {
        i++
        continue
      }
      if (ch === quote) quote = ""
      continue
    }
    if (ch === '"' || ch === "'") {
      quote = ch
      continue
    }
    if (ch === "#" && (i === 0 || /\s/.test(line[i - 1]))) {
      return line.slice(0, i).trimEnd()
    }
  }
  return line.trimEnd()
}

function parseFlowList(raw) {
  const trimmed = raw.trim()
  if (!trimmed.startsWith("[") || !trimmed.endsWith("]")) return null
  const inner = trimmed.slice(1, -1).trim()
  if (!inner) return []
  return inner.split(",").map((part) => stripQuotes(part)).filter(Boolean)
}

function splitKeyValue(text) {
  const idx = text.indexOf(":")
  if (idx <= 0) return null
  const key = text.slice(0, idx).trim()
  if (!/^[a-zA-Z0-9_-]+$/.test(key)) return null
  const value = text.slice(idx + 1).trim()
  return { key, value }
}

/**
 * 零依赖的结构化缩进 YAML 解析器，仅覆盖 plugin.yaml Gallery 所需字段：
 * 顶层标量、tags 列表、page 块、permissions/triggers/actions/artifacts 对象列表。
 */
export function parsePluginManifestYaml(text) {
  const manifest = {}
  const lines = String(text ?? "").replace(/\r\n?/g, "\n").split("\n")
  let section = ""
  let sectionIndent = -1
  let currentItem = null
  let itemListKey = ""
  let itemListIndent = -1

  for (const rawLine of lines) {
    const line = stripInlineComment(rawLine)
    if (!line.trim()) continue
    const indent = line.search(/\S/)
    const content = line.trim()

    if (indent === 0) {
      section = ""
      sectionIndent = -1
      currentItem = null
      itemListKey = ""
      itemListIndent = -1
      const kv = splitKeyValue(content)
      if (!kv) continue
      const { key, value } = kv
      if (value === "") {
        section = key
        sectionIndent = 0
        if (key === "page") manifest.page = {}
        else if (["permissions", "triggers", "actions", "artifacts", "tags"].includes(key)) manifest[key] = []
      } else if (key === "tags") {
        const list = parseFlowList(value)
        manifest.tags = list ?? [stripQuotes(value)].filter(Boolean)
      } else if (key === "page") {
        manifest.page = value
      } else {
        manifest[key] = stripQuotes(value)
      }
      continue
    }

    if (!section || indent <= sectionIndent) continue

    if (section === "page" && manifest.page && typeof manifest.page === "object") {
      const kv = splitKeyValue(content)
      if (kv) manifest.page[kv.key] = stripQuotes(kv.value)
      continue
    }

    if (section === "tags") {
      if (content.startsWith("- ")) {
        const v = stripQuotes(content.slice(2))
        if (v) manifest.tags.push(v)
      }
      continue
    }

    if (!Array.isArray(manifest[section])) continue

    if (content.startsWith("- ") && (itemListIndent < 0 || indent <= itemListIndent)) {
      itemListKey = ""
      itemListIndent = -1
      const rest = content.slice(2).trim()
      if (itemListKey === "" && section === "artifacts" && !splitKeyValue(rest)) {
        manifest[section].push({ id: stripQuotes(rest) })
        currentItem = manifest[section].at(-1)
        continue
      }
      currentItem = {}
      manifest[section].push(currentItem)
      const kv = splitKeyValue(rest)
      if (kv) assignItemField(currentItem, kv.key, kv.value, () => {
        itemListKey = kv.key
        itemListIndent = indent
      })
      continue
    }

    if (!currentItem) continue

    if (itemListKey && indent > itemListIndent) {
      if (content.startsWith("- ")) {
        const v = stripQuotes(content.slice(2))
        if (!Array.isArray(currentItem[itemListKey])) currentItem[itemListKey] = []
        currentItem[itemListKey].push(v)
        continue
      }
      itemListKey = ""
      itemListIndent = -1
    }

    const kv = splitKeyValue(content)
    if (kv) {
      assignItemField(currentItem, kv.key, kv.value, () => {
        itemListKey = kv.key
        itemListIndent = indent
      })
    }
  }

  return manifest
}

function assignItemField(item, key, value, onNested) {
  if (key === "command") {
    const list = parseFlowList(value)
    if (list) {
      item.command = list
      return
    }
    if (value === "") {
      item.command = []
      onNested()
      return
    }
    item.command = [stripQuotes(value)]
    return
  }
  if (key === "visibility") {
    const list = parseFlowList(value)
    if (list) {
      item.visibility = list
      return
    }
    if (value === "") {
      item.visibility = []
      onNested()
      return
    }
  }
  if (value === "") {
    onNested()
    return
  }
  item[key] = stripQuotes(value)
}

function isSafeRelativePath(raw) {
  if (typeof raw !== "string") return false
  const trimmed = raw.trim()
  if (!trimmed) return false
  if (trimmed.startsWith("/") || trimmed.startsWith("\\") || /^[a-zA-Z]:[\\/]/.test(trimmed)) return false
  if (trimmed.includes("\0")) return false
  const normalized = path.posix.normalize(trimmed.replaceAll("\\", "/"))
  if (normalized === ".." || normalized.startsWith("../") || normalized.startsWith("/")) return false
  return true
}

function isGitHubRepoURL(raw) {
  return typeof raw === "string" && raw.startsWith("https://github.com/")
}

function isGitHubRawURL(raw) {
  return typeof raw === "string" && raw.startsWith("https://raw.githubusercontent.com/")
}

function safeAuthorAvatar(ownerLogin) {
  if (typeof ownerLogin !== "string" || !/^[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,38})$/.test(ownerLogin)) return ""
  return `https://github.com/${ownerLogin}.png?size=64`
}

/**
 * 校验单份清单并构造与 bridge.GalleryEntry 对齐的条目。
 * 返回 { entry } 或 { error }。
 */
export function validateManifestForGallery(manifest, repo, mfPath, treePaths = []) {
  if (!manifest || typeof manifest !== "object") return { error: "manifest is not an object" }
  const apiVersion = typeof manifest.api_version === "string" ? manifest.api_version.trim() : ""
  if (apiVersion && apiVersion !== SUPPORTED_API_VERSION) {
    return { error: `unsupported api_version: ${apiVersion}` }
  }
  const id = typeof manifest.id === "string" ? manifest.id.trim() : ""
  if (!ID_RE.test(id)) return { error: `invalid id: ${id || "(empty)"}` }
  if (RESERVED_OFFICIAL_IDS.has(id)) return { error: `reserved official id: ${id}` }

  const name = typeof manifest.name === "string" ? manifest.name.trim() : ""
  if (!name) return { error: "missing name" }

  const declaredPerms = new Set()
  const permissions = []
  for (const perm of Array.isArray(manifest.permissions) ? manifest.permissions : []) {
    const pid = typeof perm?.id === "string" ? perm.id.trim() : ""
    const label = typeof perm?.label === "string" ? perm.label.trim() : ""
    const risk = typeof perm?.risk === "string" ? perm.risk.trim() : ""
    if (!pid || !label || !VALID_RISKS.has(risk)) {
      return { error: `invalid permission entry in ${id}` }
    }
    declaredPerms.add(pid)
    permissions.push({ id: pid, label, risk })
  }

  const triggers = []
  for (const trig of Array.isArray(manifest.triggers) ? manifest.triggers : []) {
    const tid = typeof trig?.id === "string" ? trig.id.trim() : ""
    const tname = typeof trig?.name === "string" ? trig.name.trim() : ""
    if (!SUB_ID_RE.test(tid) || !tname) {
      return { error: `invalid trigger entry in ${id}` }
    }
    const reqPerm = typeof trig?.requires_permission === "string" ? trig.requires_permission.trim() : ""
    if (reqPerm && !declaredPerms.has(reqPerm)) {
      return { error: `trigger ${tid} references undeclared permission ${reqPerm}` }
    }
    if (Array.isArray(trig?.command) && trig.command.length > 0) {
      const cmd0 = String(trig.command[0] ?? "").trim()
      if (!cmd0) return { error: `trigger ${tid} has empty command` }
      if ((cmd0.includes("/") || cmd0.includes("\\")) && !isSafeRelativePath(cmd0)) {
        return { error: `trigger ${tid} command escapes plugin directory: ${cmd0}` }
      }
    }
    const out = { id: tid, name: tname }
    if (trig.description) out.description = String(trig.description).trim()
    if (reqPerm) out.requires_permission = reqPerm
    triggers.push(out)
  }

  const actions = []
  for (const act of Array.isArray(manifest.actions) ? manifest.actions : []) {
    const aid = typeof act?.id === "string" ? act.id.trim() : ""
    const aname = typeof act?.name === "string" ? act.name.trim() : ""
    if (!SUB_ID_RE.test(aid) || !aname) {
      return { error: `invalid action entry in ${id}` }
    }
    const reqPerm = typeof act?.requires_permission === "string" ? act.requires_permission.trim() : ""
    if (reqPerm && !declaredPerms.has(reqPerm)) {
      return { error: `action ${aid} references undeclared permission ${reqPerm}` }
    }
    const sideEffect = typeof act?.side_effect === "string" ? act.side_effect.trim() : ""
    if (sideEffect && !VALID_SIDE_EFFECTS.has(sideEffect)) {
      return { error: `action ${aid} has invalid side_effect: ${sideEffect}` }
    }
    const out = { id: aid, name: aname }
    if (act.description) out.description = String(act.description).trim()
    if (reqPerm) out.requires_permission = reqPerm
    if (sideEffect) out.side_effect = sideEffect
    actions.push(out)
  }

  const artifacts = []
  for (const art of Array.isArray(manifest.artifacts) ? manifest.artifacts : []) {
    const kind = typeof art?.kind === "string" ? art.kind.trim() : ""
    const aid = typeof art?.id === "string" ? art.id.trim() : ""
    if (kind || aid) {
      const out = {}
      if (aid) out.id = aid
      if (kind) out.kind = kind
      if (art.label) out.label = String(art.label).trim()
      artifacts.push(out)
    }
  }

  let page = undefined
  if (typeof manifest.page === "string") {
    page = manifest.page.trim() || undefined
  } else if (manifest.page && typeof manifest.page === "object") {
    if (manifest.page.entry !== undefined && !isSafeRelativePath(manifest.page.entry)) {
      return { error: `page.entry escapes plugin directory: ${manifest.page.entry}` }
    }
    if (manifest.page.route) page = String(manifest.page.route).trim()
  }

  const branch = repo.default_branch || "main"
  const repoURL = isGitHubRepoURL(repo.html_url) ? repo.html_url.replace(/\/+$/, "") : ""
  if (!repoURL) return { error: `non-GitHub repo_url for ${id}` }

  const dir = path.posix.dirname(mfPath)
  const dirURL = dir === "." ? repoURL : `${repoURL}/tree/${branch}/${dir}`
  const pathSet = new Set(treePaths)
  const recipePath = dir === "." ? "RECIPE.md" : `${dir}/RECIPE.md`
  const hasRecipe = pathSet.has(recipePath)
  const recipeURL = hasRecipe ? `${repoURL}/blob/${branch}/${recipePath}` : undefined
  const previewCandidate = ["preview.png", "preview.webp", "preview.jpg"]
    .map((f) => (dir === "." ? f : `${dir}/${f}`))
    .find((p) => pathSet.has(p))
  const rawPreview = previewCandidate
    ? `https://raw.githubusercontent.com/${repo.full_name}/${branch}/${previewCandidate}`
    : undefined
  const previewURL = rawPreview && isGitHubRawURL(rawPreview) ? rawPreview : undefined

  const entry = {
    id,
    name,
    version: manifest.version || undefined,
    category: manifest.category || undefined,
    summary: manifest.summary || repo.description || "",
    author: manifest.author || repo.owner?.login || "",
    author_avatar: safeAuthorAvatar(repo.owner?.login),
    source: manifest.source || repo.full_name,
    repo_url: dirURL,
    recipe_url: recipeURL,
    preview_url: previewURL,
    stars: Number(repo.stargazers_count || 0),
    updated_at: repo.pushed_at || repo.updated_at || "",
    tags: Array.isArray(manifest.tags) && manifest.tags.length > 0 ? manifest.tags : undefined,
    permissions: permissions.length > 0 ? permissions : undefined,
    triggers: triggers.length > 0 ? triggers : undefined,
    actions: actions.length > 0 ? actions : undefined,
    artifacts: artifacts.length > 0 ? artifacts : undefined,
    page,
  }
  return { entry }
}

/**
 * 汇总多个仓库候选条目：按 Star → 最近更新 → ID 排序，并按 ID 去重（保留排序更靠前的一条）。
 */
export function finalizeGalleryEntries(entries) {
  const sorted = [...entries].sort(
    (a, b) =>
      (Number(b.stars || 0) - Number(a.stars || 0)) ||
      String(b.updated_at || "").localeCompare(String(a.updated_at || "")) ||
      String(a.id || "").localeCompare(String(b.id || "")),
  )
  const seen = new Set()
  const deduped = []
  for (const item of sorted) {
    if (!item?.id || RESERVED_OFFICIAL_IDS.has(item.id) || seen.has(item.id)) continue
    seen.add(item.id)
    deduped.push(item)
  }
  return deduped
}

async function ghFetch(url, token) {
  const headers = {
    Accept: "application/vnd.github+json",
    "User-Agent": "cc-stand-plugin-gallery-builder",
  }
  if (token) headers.Authorization = `Bearer ${token}`
  const res = await fetch(url, { headers })
  if (!res.ok) throw new Error(`GitHub API ${res.status} for ${url}`)
  return res.json()
}

async function inspectRepo(repo, token) {
  const branch = repo.default_branch || "main"
  const tree = await ghFetch(
    `https://api.github.com/repos/${repo.full_name}/git/trees/${encodeURIComponent(branch)}?recursive=1`,
    token,
  )
  const treePaths = (tree.tree || []).filter((n) => n.type === "blob").map((n) => n.path)
  const manifestPaths = treePaths.filter((p) => p === "plugin.yaml" || p.endsWith("/plugin.yaml"))
  const results = []
  for (const mfPath of manifestPaths) {
    const rawUrl = `https://raw.githubusercontent.com/${repo.full_name}/${branch}/${mfPath}`
    const res = await fetch(rawUrl)
    if (!res.ok) continue
    const yaml = await res.text()
    const manifest = parsePluginManifestYaml(yaml)
    const { entry, error } = validateManifestForGallery(manifest, repo, mfPath, treePaths)
    if (error) {
      console.error(`skip ${repo.full_name}/${mfPath}: ${error}`)
      continue
    }
    results.push(entry)
  }
  return results
}

export async function buildGalleryIndex({ topic = DEFAULT_TOPIC, token = "", repos = null, inspect = inspectRepo } = {}) {
  const items = repos ?? (await ghFetch(
    `https://api.github.com/search/repositories?q=topic:${encodeURIComponent(topic)}+archived:false+fork:false&sort=stars&order=desc&per_page=100`,
    token,
  )).items ?? []
  const candidates = []
  for (const repo of items) {
    try {
      const found = await inspect(repo, token)
      candidates.push(...found)
    } catch (err) {
      console.error(`skip ${repo.full_name}:`, err.message)
    }
  }
  return {
    generated_at: new Date().toISOString(),
    topic,
    plugins: finalizeGalleryEntries(candidates),
  }
}

async function main() {
  const args = process.argv.slice(2)
  const outIdx = args.indexOf("--out")
  const outFile = outIdx >= 0 && args[outIdx + 1] ? args[outIdx + 1] : "build/plugin-gallery/index.json"
  const token = process.env.GITHUB_TOKEN || ""
  const payload = await buildGalleryIndex({ topic: DEFAULT_TOPIC, token })
  fs.mkdirSync(path.dirname(outFile), { recursive: true })
  fs.writeFileSync(outFile, JSON.stringify(payload, null, 2) + "\n", "utf8")
  console.log(`wrote ${payload.plugins.length} plugins to ${outFile}`)
}

if (process.argv[1] && import.meta.url === pathToFileURL(path.resolve(process.argv[1])).href) {
  main().catch((err) => {
    console.error(err)
    process.exit(1)
  })
}
