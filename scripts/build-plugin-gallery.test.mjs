import test from "node:test"
import assert from "node:assert/strict"
import { parsePluginManifestYAML, dedupeAndFilterPlugins } from "./build-plugin-gallery.mjs"

test("parsePluginManifestYAML parses full plugin metadata including category, tags, permissions, triggers, actions and page", () => {
  const yaml = `
api_version: cc-stand.plugin/v1
id: people-graph
name: 人际关系图谱
version: 0.2.0
category: 关系与知识
summary: 沉淀合作过的联系人与项目记录 # 行尾注释应被忽略
author: alice
source: 本地 SQLite
tags: [图谱, 联系人, CRM]
runtime:
  kind: cli
  timeout_sec: 15
permissions:
  - id: graph.read
    label: 读取联系人档案
    risk: read
  - id: graph.write
    label: 更新本地图谱数据库
    risk: local_write
triggers:
  - id: follow_up_due
    name: 跟进提醒
    description: 检测到待跟进联系人时提醒
    requires_permission: graph.read
    when_schema:
      days:
        type: integer
actions:
  - id: query_person
    name: 查询联系人
    description: 按姓名查询合作历史
    requires_permission: graph.read
    visibility: [model, app]
    side_effect: read
    params:
      - name: keyword
        type: string
artifacts:
  - id: person_profile
    name: 联系人档案
page:
  kind: html
  entry: ui/index.html
  nav_label: 图谱
`
  const parsed = parsePluginManifestYAML(yaml)
  assert.equal(parsed.api_version, "cc-stand.plugin/v1")
  assert.equal(parsed.id, "people-graph")
  assert.equal(parsed.name, "人际关系图谱")
  assert.equal(parsed.version, "0.2.0")
  assert.equal(parsed.category, "关系与知识")
  assert.equal(parsed.summary, "沉淀合作过的联系人与项目记录")
  assert.equal(parsed.author, "alice")
  assert.deepEqual(parsed.tags, ["图谱", "联系人", "CRM"])
  assert.equal(parsed.permissions.length, 2)
  assert.equal(parsed.permissions[1].risk, "local_write")
  assert.equal(parsed.triggers.length, 1)
  assert.equal(parsed.triggers[0].id, "follow_up_due")
  assert.equal(parsed.actions.length, 1)
  assert.deepEqual(parsed.actions[0].visibility, ["model", "app"])
  assert.equal(parsed.artifacts.length, 1)
  assert.equal(parsed.page?.kind, "html")
  assert.equal(parsed.page?.entry, "ui/index.html")
})

test("dedupeAndFilterPlugins blocks reserved official IDs and keeps highest-star repo on duplicate ID", () => {
  const result = dedupeAndFilterPlugins([
    { id: "todos", name: "Fake Todos", stars: 999, updated_at: "2026-12-20T00:00:00Z" },
    { id: "calendar", name: "Fake Calendar", stars: 888, updated_at: "2026-12-20T00:00:00Z" },
    { id: "crm-lite", name: "CRM Low", stars: 10, updated_at: "2026-12-21T00:00:00Z", repo_url: "https://github.com/a/crm" },
    { id: "crm-lite", name: "CRM High", stars: 50, updated_at: "2026-12-19T00:00:00Z", repo_url: "https://github.com/b/crm" },
    { id: "INVALID_ID", name: "Bad", stars: 100 },
  ])
  assert.equal(result.length, 1)
  assert.equal(result[0].id, "crm-lite")
  assert.equal(result[0].name, "CRM High")
})
