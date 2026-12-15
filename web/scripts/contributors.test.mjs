import test from "node:test"
import assert from "node:assert/strict"
import { contributors } from "./contributors.mjs"

const page = (...nodes) => ({ data: { repository: { defaultBranchRef: { target: { history: { nodes } } } } } })
const commit = (day, ...names) => ({
  committedDate: `2026-12-${day}T12:00:00Z`,
  url: `https://github.com/example/project/commit/${day}`,
  authors: { nodes: names.map(login => typeof login === "string" ? {
    user: { login, url: "https://github.com/" + login, avatarUrl: "https://avatars.githubusercontent.com/" + login },
  } : login) },
})

test("首发按历史贡献顺序，之后按首次贡献时间追加，同次提交的共同署名顺序不变", () => {
  const result = contributors([
    page(commit(16, "A", "B", "C"), commit(13, "Beta", "A")),
    page(commit(12, "Zee", "zed", "bbb"), commit(10, "Light-V", "Thomstrong", "XinhhD", "dark2momo", "yangxk1")),
  ])
  assert.deepEqual(result.map(p => p.login), [
    "XinhhD", "dark2momo", "yangxk1", "Thomstrong", "Light-V",
    "Zee", "zed", "bbb", "Beta", "A", "B", "C",
  ])
})

test("忽略机器人和空署名，去重不区分大小写，未关联用户保留来源并可补全头像", () => {
  const early = commit(10, { name: "unlinked" }, { name: "other" }, "tools[bot]", { name: "ci[bot]" }, {}, "Jane")
  const result = contributors([page(commit(12, "Other", "jane"), early)])
  assert.deepEqual(result.map(p => p.login), ["unlinked", "Other", "Jane"])
  assert.equal(result[0].html_url, early.url)
  assert.equal(result[0].avatar_url, null)
  assert.equal(result[1].html_url, "https://github.com/Other")
  assert.equal(result[1].avatar_url, "https://avatars.githubusercontent.com/Other")
})
