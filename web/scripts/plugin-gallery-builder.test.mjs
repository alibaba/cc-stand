import test from "node:test"
import assert from "node:assert/strict"
import {
  finalizeGalleryEntries,
  parsePluginManifestYaml,
  validateManifestForGallery,
} from "../../scripts/build-plugin-gallery.mjs"

const baseRepo = {
  full_name: "alice/cc-stand-sample",
  html_url: "https://github.com/alice/cc-stand-sample",
  default_branch: "main",
  description: "Sample plugin repo",
  stargazers_count: 42,
  pushed_at: "2027-01-01T08:00:00Z",
  owner: { login: "alice" },
}

test("解析根目录单插件并提取权限、触发器、动作、标签与预览链接", () => {
  const yaml = `
api_version: cc-stand.plugin/v1
id: stand-brief
name: 晨间简报
version: 1.2.0
category: 效率
summary: 每天汇总待办与日程
author: Alice
tags: [简报, 自动化]
page:
  kind: html
  entry: ui/index.html
  route: /plugins/app/stand-brief
permissions:
  - id: brief.read
    label: 读取待办摘要
    risk: read
  - id: brief.send
    label: 发送简报消息
    risk: external_write
triggers:
  - id: morning_tick
    name: 晨间检查
    description: 工作日早上触发
    requires_permission: brief.read
    command: ["./check.sh"]
actions:
  - id: send_brief
    name: 发送简报
    requires_permission: brief.send
    side_effect: external_write
`
  const manifest = parsePluginManifestYaml(yaml)
  const { entry, error } = validateManifestForGallery(
    manifest,
    baseRepo,
    "plugin.yaml",
    ["plugin.yaml", "RECIPE.md", "preview.webp", "ui/index.html"],
  )
  assert.equal(error, undefined)
  assert.equal(entry.id, "stand-brief")
  assert.equal(entry.name, "晨间简报")
  assert.equal(entry.version, "1.2.0")
  assert.equal(entry.repo_url, "https://github.com/alice/cc-stand-sample")
  assert.equal(entry.recipe_url, "https://github.com/alice/cc-stand-sample/blob/main/RECIPE.md")
  assert.equal(entry.preview_url, "https://raw.githubusercontent.com/alice/cc-stand-sample/main/preview.webp")
  assert.equal(entry.author_avatar, "https://github.com/alice.png?size=64")
  assert.equal(entry.stars, 42)
  assert.equal(entry.page, "/plugins/app/stand-brief")
  assert.deepEqual(entry.tags, ["简报", "自动化"])
  assert.equal(entry.permissions.length, 2)
  assert.equal(entry.triggers[0].requires_permission, "brief.read")
  assert.equal(entry.actions[0].side_effect, "external_write")
})

test("支持多插件子目录扫描且单个无效清单不影响其余合法插件", () => {
  const valid = parsePluginManifestYaml(`
api_version: cc-stand.plugin/v1
id: helper-one
name: 助手一
permissions:
  - id: read.ok
    label: 只读
    risk: read
`)
  const bad = parsePluginManifestYaml(`
api_version: cc-stand.plugin/v99
id: helper-bad
name: 坏插件
`)
  const tree = [
    "plugins/helper-one/plugin.yaml",
    "plugins/helper-one/RECIPE.md",
    "plugins/helper-bad/plugin.yaml",
  ]
  const resValid = validateManifestForGallery(valid, baseRepo, "plugins/helper-one/plugin.yaml", tree)
  const resBad = validateManifestForGallery(bad, baseRepo, "plugins/helper-bad/plugin.yaml", tree)
  assert.equal(resValid.error, undefined)
  assert.equal(resValid.entry.repo_url, "https://github.com/alice/cc-stand-sample/tree/main/plugins/helper-one")
  assert.equal(resValid.entry.recipe_url, "https://github.com/alice/cc-stand-sample/blob/main/plugins/helper-one/RECIPE.md")
  assert.match(resBad.error, /api_version/)
})

test("拒绝官方保留 ID、未声明权限、非法路径和重复 ID", () => {
  for (const reserved of ["todos", "calendar", "workspace"]) {
    const { error } = validateManifestForGallery(
      parsePluginManifestYaml(`id: ${reserved}\nname: 仿冒`),
      baseRepo,
      "plugin.yaml",
      ["plugin.yaml"],
    )
    assert.match(error, /reserved official id/)
  }

  const undeclared = validateManifestForGallery(
    parsePluginManifestYaml(`
id: bad-perm
name: 越权
triggers:
  - id: run
    name: 执行
    requires_permission: missing.perm
`),
    baseRepo,
    "plugin.yaml",
    ["plugin.yaml"],
  )
  assert.match(undeclared.error, /undeclared permission/)

  const escapeCmd = validateManifestForGallery(
    parsePluginManifestYaml(`
id: bad-cmd
name: 越界命令
triggers:
  - id: run
    name: 执行
    command: ["../../etc/passwd"]
`),
    baseRepo,
    "plugin.yaml",
    ["plugin.yaml"],
  )
  assert.match(escapeCmd.error, /escapes plugin directory/)

  const escapePage = validateManifestForGallery(
    parsePluginManifestYaml(`
id: bad-page
name: 越界页面
page:
  kind: html
  entry: ../secret.html
`),
    baseRepo,
    "plugin.yaml",
    ["plugin.yaml"],
  )
  assert.match(escapePage.error, /escapes plugin directory/)

  const deduped = finalizeGalleryEntries([
    { id: "dup", name: "旧版低星", stars: 5, updated_at: "2026-12-01T00:00:00Z" },
    { id: "dup", name: "新版高星", stars: 20, updated_at: "2027-01-01T00:00:00Z" },
    { id: "todos", name: "仿冒待办", stars: 999, updated_at: "2027-01-01T00:00:00Z" },
    { id: "alpha", name: "Alpha", stars: 10, updated_at: "2026-12-10T00:00:00Z" },
  ])
  assert.deepEqual(deduped.map((x) => [x.id, x.name]), [
    ["dup", "新版高星"],
    ["alpha", "Alpha"],
  ])
})
