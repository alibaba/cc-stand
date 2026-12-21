#!/usr/bin/env node
/**
 * 基于 GitHub Topic（cc-stand-plugin）构建静态插件社区索引（index.json）。
 *
 * 用法：
 *   GITHUB_TOKEN=... node scripts/build-plugin-gallery.mjs --out build/plugin-gallery/index.json
 *
 * 机制（参照 herdr.dev/gallery/）：
 * 1. 搜索带有 topic:cc-stand-plugin 的公开 GitHub 仓库；
 * 2. 扫描仓库根或子目录下的 plugin.yaml，解析完整元数据并过滤空壳/非法清单与保留 ID；
 * 3. 采集原仓库 stargazers_count、pushed_at、owner 头像、RECIPE.md/README.md 与可选 preview.png，
 *    用于按 Star / 最近更新排序与贡献者 credit。
 */

import fs from "node:fs"
import path from "node:path"
import { pathToFileURL } from "node:url"

const TOPIC = process.env.CC_STAND_PLUGIN_TOPIC || "cc-stand-plugin"
const ID_RE = /^[a-z0-9][a-z0-9-]{0,31}$/
const RESERVED_OFFICIAL_IDS = new Set(["todos", "calendar"])

function unquoteScalar(raw) {
  const s = String(raw || "").trim()
  if (!s) return ""
  if ((s.startsWith('"') && s.endsWith('"')) || (s.startsWith("'") && s.endsWith("'"))) {
    return s.slice(1, -1).trim()
  }
  // 去掉未加引号的行尾注释
  const hashIdx = s.search(/\s+#/)
  return (hashIdx >= 0 ? s.slice(0, hashIdx) : s).trim()
}

function parseFlowStringList(raw) {
  const s = String(raw || "").trim()
  if (!s.startsWith("[") || !s.endsWith("]")) return []
  return s
    .slice(1, -1)
    .split(",")
    .map((item) => unquoteScalar(item))
    .filter(Boolean)
}

/**
 * 零依赖轻量解析 plugin.yaml 中索引所需的顶层字段与常见列表项
 * （category/tags/permissions/triggers/actions/artifacts/page）。
 */
export function parsePluginManifestYAML(text) {
  const manifest = {
    api_version: "",
    id: "",
    name: "",
    version: "",
    category: "",
    summary: "",
    author: "",
    source: "",
    homepage: "",
    tags: [],
    permissions: [],
    triggers: [],
    actions: [],
    artifacts: [],
    page: null,
  }

  const lines = String(text || "").replace(/\r\n/g, "\n").split("\n")
  let section = ""
  let currentItem = null

  const flushItem = () => {
    if (!currentItem) return
    if (section === "permissions" && currentItem.id) {
      manifest.permissions.push({
        id: currentItem.id,
        label: currentItem.label || "",
        risk: currentItem.risk || "read",
      })
    } else if (section === "triggers" && currentItem.id) {
      manifest.triggers.push({
        id: currentItem.id,
        name: currentItem.name || currentItem.id,
        description: currentItem.description || "",
        requires_permission: currentItem.requires_permission || "",
      })
    } else if (section === "actions" && currentItem.id) {
      manifest.actions.push({
        id: currentItem.id,
        name: currentItem.name || currentItem.id,
        description: currentItem.description || "",
        requires_permission: currentItem.requires_permission || "",
        side_effect: currentItem.side_effect || "read",
        visibility: Array.isArray(currentItem.visibility) && currentItem.visibility.length > 0
          ? currentItem.visibility
          : undefined,
      })
    } else if (section === "artifacts" && currentItem.id) {
      manifest.artifacts.push({
        id: currentItem.id,
        name: currentItem.name || currentItem.id,
      })
    }
    currentItem = null
  }

  for (const rawLine of lines) {
    const trimmed = rawLine.trim()
    if (!trimmed || trimmed.startsWith("#")) continue
    const indent = rawLine.length - rawLine.trimStart().length

    // 顶层键
    if (indent === 0) {
      flushItem()
      const m = trimmed.match(/^([a-zA-Z0-9_]+):(.*)$/)
      if (!m) {
        section = ""
        continue
      }
      const key = m[1]
      const rest = m[2].trim()
      if (["tags", "permissions", "triggers", "actions", "artifacts", "page"].includes(key)) {
        section = key
        if (key === "tags" && rest.startsWith("[")) {
          manifest.tags = parseFlowStringList(rest)
        } else if (key === "page") {
          manifest.page = manifest.page || {}
        }
      } else {
        section = ""
        if (key in manifest && typeof manifest[key] === "string") {
          manifest[key] = unquoteScalar(rest)
        }
      }
      continue
    }

    if (!section) continue

    if (section === "tags") {
      const m = trimmed.match(/^-\s+(.+)$/)
      if (m) {
        const val = unquoteScalar(m[1])
        if (val) manifest.tags.push(val)
      }
      continue
    }

    if (section === "page") {
      if (indent <= 4) {
        const m = trimmed.match(/^([a-zA-Z0-9_]+):(.*)$/)
        if (m) {
          manifest.page = manifest.page || {}
          manifest.page[m[1]] = unquoteScalar(m[2])
        }
      }
      continue
    }

    if (["permissions", "triggers", "actions", "artifacts"].includes(section)) {
      // 列表新项（通常缩进 2 格的 `- key: val`）
      if (indent <= 2 && trimmed.startsWith("-")) {
        flushItem()
        currentItem = {}
        const afterDash = trimmed.slice(1).trim()
        const kv = afterDash.match(/^([a-zA-Z0-9_]+):(.*)$/)
        if (kv) {
          const k = kv[1]
          const v = kv[2].trim()
          currentItem[k] = k === "visibility" && v.startsWith("[") ? parseFlowStringList(v) : unquoteScalar(v)
        }
        continue
      }
      // 项内一级属性（忽略更深层嵌套如 when_schema / params 子字段）
      if (currentItem && indent >= 3 && indent <= 4 && !trimmed.startsWith("-")) {
        const kv = trimmed.match(/^([a-zA-Z0-9_]+):(.*)$/)
        if (kv) {
          const k = kv[1]
          const v = kv[2].trim()
          if (["id", "name", "label", "risk", "description", "requires_permission", "side_effect"].includes(k)) {
            currentItem[k] = unquoteScalar(v)
          } else if (k === "visibility" && v.startsWith("[")) {
            currentItem.visibility = parseFlowStringList(v)
          }
        }
      }
    }
  }
  flushItem()
  return manifest
}

/**
 * 对扫描到的候选社区插件做保留 ID 防冒用、合法性校验与重复 ID 去重（高 Star 优先）。
 */
export function dedupeAndFilterPlugins(candidates) {
  const valid = []
  for (const item of candidates || []) {
    if (!item || !ID_RE.test(String(item.id || "")) || !String(item.name || "").trim()) continue
    if (RESERVED_OFFICIAL_IDS.has(item.id)) continue
    valid.push(item)
  }
  valid.sort(
    (a, b) =>
      (Number(b.stars || 0) - Number(a.stars || 0)) ||
      String(b.updated_at || "").localeCompare(String(a.updated_at || "")) ||
      String(a.repo_url || "").localeCompare(String(b.repo_url || "")) ||
      String(a.id).localeCompare(String(b.id)),
  )
  const seen = new Set()
  const deduped = []
  for (const item of valid) {
    if (seen.has(item.id)) continue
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
  const nodes = tree.tree || []
  const nodePaths = new Set(nodes.map((n) => n.path))
  const manifestPaths = nodes
    .filter((n) => n.type === "blob" && (n.path === "plugin.yaml" || n.path.endsWith("/plugin.yaml")))
    .map((n) => n.path)
  const results = []
  for (const mfPath of manifestPaths) {
    const rawUrl = `https://raw.githubusercontent.com/${repo.full_name}/${branch}/${mfPath}`
    const res = await fetch(rawUrl)
    if (!res.ok) continue
    const yaml = await res.text()
    const parsed = parsePluginManifestYAML(yaml)
    if (parsed.api_version && parsed.api_version !== "cc-stand.plugin/v1") continue
    if (!ID_RE.test(parsed.id) || !parsed.name) continue
    if (RESERVED_OFFICIAL_IDS.has(parsed.id)) continue

    const dir = path.posix.dirname(mfPath)
    const dirUrl = dir === "." ? repo.html_url : `${repo.html_url}/tree/${branch}/${dir}`
    const docCandidate = ["RECIPE.md", "README.md", "readme.md"]
      .map((f) => (dir === "." ? f : `${dir}/${f}`))
      .find((p) => nodePaths.has(p))
    const previewCandidate = ["preview.png", "preview.webp", "preview.jpg"]
      .map((f) => (dir === "." ? f : `${dir}/${f}`))
      .find((p) => nodePaths.has(p))

    const pageRoute =
      parsed.page && (parsed.page.route || (parsed.page.kind === "html" ? `/plugins/app/${parsed.id}` : ""))

    results.push({
      id: parsed.id,
      name: parsed.name,
      version: parsed.version || undefined,
      category: parsed.category || undefined,
      summary: parsed.summary || repo.description || "",
      author: parsed.author || repo.owner?.login || "",
      author_avatar: repo.owner?.login ? `https://github.com/${repo.owner.login}.png?size=64` : "",
      source: parsed.source || repo.full_name,
      repo_url: dirUrl,
      recipe_url: docCandidate ? `${repo.html_url}/blob/${branch}/${docCandidate}` : undefined,
      preview_url: previewCandidate
        ? `https://raw.githubusercontent.com/${repo.full_name}/${branch}/${previewCandidate}`
        : undefined,
      stars: Number(repo.stargazers_count || 0),
      updated_at: repo.pushed_at || repo.updated_at || "",
      tags: parsed.tags.length > 0 ? parsed.tags : undefined,
      permissions: parsed.permissions.length > 0 ? parsed.permissions : undefined,
      triggers: parsed.triggers.length > 0 ? parsed.triggers : undefined,
      actions: parsed.actions.length > 0 ? parsed.actions : undefined,
      artifacts: parsed.artifacts.length > 0 ? parsed.artifacts : undefined,
      page: pageRoute || undefined,
    })
  }
  return results
}

async function main() {
  const args = process.argv.slice(2)
  const outIdx = args.indexOf("--out")
  const outFile = outIdx >= 0 && args[outIdx + 1] ? args[outIdx + 1] : "build/plugin-gallery/index.json"
  const token = process.env.GITHUB_TOKEN || ""

  const search = await ghFetch(
    `https://api.github.com/search/repositories?q=topic:${encodeURIComponent(TOPIC)}+archived:false+fork:false&sort=stars&order=desc&per_page=100`,
    token,
  )
  const rawPlugins = []
  for (const repo of search.items || []) {
    try {
      const found = await inspectRepo(repo, token)
      rawPlugins.push(...found)
    } catch (err) {
      console.error(`skip ${repo.full_name}:`, err.message)
    }
  }
  const plugins = dedupeAndFilterPlugins(rawPlugins)

  const payload = {
    generated_at: new Date().toISOString(),
    topic: TOPIC,
    plugins,
  }
  fs.mkdirSync(path.dirname(outFile), { recursive: true })
  fs.writeFileSync(outFile, JSON.stringify(payload, null, 2) + "\n", "utf8")
  console.log(`wrote ${plugins.length} plugins to ${outFile}`)
}

const isDirectRun = process.argv[1] && import.meta.url === pathToFileURL(path.resolve(process.argv[1])).href
if (isDirectRun) {
  main().catch((err) => {
    console.error(err)
    process.exit(1)
  })
}
