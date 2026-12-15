import assert from "node:assert/strict"
import test from "node:test"

import {
  createSearchSnippet,
  highlightSearchText,
  normalizeSearchText,
  searchDocs,
  tokenizeQuery,
} from "./docs-search.mjs"

test("docs search normalizes full-width text and splits multiple terms", () => {
  assert.equal(normalizeSearchText("  ＣＣ－ＳＴＡＮＤ，配置  "), "cc stand 配置")
  assert.deepEqual(tokenizeQuery("发送　策略 发送"), ["发送", "策略"])
})

test("docs search requires every term and ranks section titles first", () => {
  const entries = [
    {
      slug: "configuration",
      id: "configuration--send-policy",
      docTitle: "配置指南",
      title: "发送策略",
      text: "approval、auto 和 always 的行为说明。",
      kind: "section",
    },
    {
      slug: "getting-started",
      id: "getting-started--intro",
      docTitle: "入门指南",
      title: "开始使用",
      text: "配置订阅后检查发送内容。",
      kind: "section",
    },
    {
      slug: "deployment",
      id: "deployment--launchd",
      docTitle: "部署指南",
      title: "launchd",
      text: "后台服务配置。",
      kind: "section",
    },
  ]

  const ranked = searchDocs(entries, "配置 发送")
  assert.equal(ranked.length, 2)
  assert.equal(ranked[0].id, "configuration--send-policy")
  assert.ok(ranked[0].score > ranked[1].score)
})

test("docs search creates concise safe highlighted snippets", () => {
  const text = "这里是较长的开头说明。发送策略决定草稿是否需要审批，然后才会发送。"
  const snippet = createSearchSnippet(text, ["发送策略"], 24)
  assert.match(snippet, /发送策略/)
  assert.ok(snippet.length <= 24)

  assert.equal(
    highlightSearchText('<script>发送策略</script>', ["发送策略"]),
    "&lt;script&gt;<mark>发送策略</mark>&lt;/script&gt;",
  )
})
