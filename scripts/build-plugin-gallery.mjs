#!/usr/bin/env node
/**
 * 基于 GitHub Topic（cc-stand-plugin）构建静态插件 Gallery 索引（index.json）。
 *
 * 用法：
 *   GITHUB_TOKEN=... node scripts/build-plugin-gallery.mjs --out build/plugin-gallery/index.json
 *
 * 机制（参照 herdr.dev/gallery/）：
 * 1. 搜索带有 topic:cc-stand-plugin 的公开 GitHub 仓库；
 * 2. 扫描仓库根或 plugins/<id>/ 下的 plugin.yaml，做基础结构与 ID 校验（过滤空壳库）；
 * 3. 采集原仓库 stargazers_count、pushed_at、owner 头像与目录直链，用于按 Star / 最近更新排序与贡献者 credit。
 */

import fs from "node:fs"
import path from "node:path"

const TOPIC = process.env.CC_STAND_PLUGIN_TOPIC || "cc-stand-plugin"
const ID_RE = /^[a-z0-9][a-z0-9-]{0,31}$/

function parseSimpleYamlScalar(text, key) {
  const m = text.match(new RegExp(`^${key}:\\s*(.+)$`, "m"))
  if (!m) return ""
  return m[1].trim().replace(/^["']|["']$/g, "")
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
  const manifestPaths = (tree.tree || [])
    .filter((n) => n.type === "blob" && (n.path === "plugin.yaml" || n.path.endsWith("/plugin.yaml")))
    .map((n) => n.path)
  const results = []
  for (const mfPath of manifestPaths) {
    const rawUrl = `https://raw.githubusercontent.com/${repo.full_name}/${branch}/${mfPath}`
    const res = await fetch(rawUrl)
    if (!res.ok) continue
    const yaml = await res.text()
    const apiVersion = parseSimpleYamlScalar(yaml, "api_version")
    const id = parseSimpleYamlScalar(yaml, "id")
    const name = parseSimpleYamlScalar(yaml, "name")
    if (apiVersion && apiVersion !== "cc-stand.plugin/v1") continue
    if (!ID_RE.test(id) || !name) continue
    const dir = path.posix.dirname(mfPath)
    const dirUrl = dir === "." ? repo.html_url : `${repo.html_url}/tree/${branch}/${dir}`
    const recipePath = dir === "." ? "RECIPE.md" : `${dir}/RECIPE.md`
    const hasRecipe = (tree.tree || []).some((n) => n.path === recipePath)
    const previewCandidate = ["preview.png", "preview.webp", "preview.jpg"]
      .map((f) => (dir === "." ? f : `${dir}/${f}`))
      .find((p) => (tree.tree || []).some((n) => n.path === p))
    results.push({
      id,
      name,
      version: parseSimpleYamlScalar(yaml, "version") || undefined,
      summary: parseSimpleYamlScalar(yaml, "summary") || repo.description || "",
      author: parseSimpleYamlScalar(yaml, "author") || repo.owner?.login || "",
      author_avatar: repo.owner?.login ? `https://github.com/${repo.owner.login}.png?size=64` : "",
      source: parseSimpleYamlScalar(yaml, "source") || repo.full_name,
      repo_url: dirUrl,
      recipe_url: hasRecipe ? `${repo.html_url}/blob/${branch}/${recipePath}` : undefined,
      preview_url: previewCandidate
        ? `https://raw.githubusercontent.com/${repo.full_name}/${branch}/${previewCandidate}`
        : undefined,
      stars: Number(repo.stargazers_count || 0),
      updated_at: repo.pushed_at || repo.updated_at || "",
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
  const plugins = []
  for (const repo of search.items || []) {
    try {
      const found = await inspectRepo(repo, token)
      plugins.push(...found)
    } catch (err) {
      console.error(`skip ${repo.full_name}:`, err.message)
    }
  }
  plugins.sort((a, b) => (b.stars - a.stars) || b.updated_at.localeCompare(a.updated_at) || a.id.localeCompare(b.id))

  const payload = {
    generated_at: new Date().toISOString(),
    topic: TOPIC,
    plugins,
  }
  fs.mkdirSync(path.dirname(outFile), { recursive: true })
  fs.writeFileSync(outFile, JSON.stringify(payload, null, 2) + "\n", "utf8")
  console.log(`wrote ${plugins.length} plugins to ${outFile}`)
}

main().catch((err) => {
  console.error(err)
  process.exit(1)
})
