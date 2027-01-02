import assert from "node:assert/strict"
import { execFileSync } from "node:child_process"
import { existsSync, mkdtempSync, readFileSync, rmSync } from "node:fs"
import { tmpdir } from "node:os"
import { resolve } from "node:path"
import test from "node:test"
import { JSDOM } from "jsdom"

const webRoot = resolve(import.meta.dirname, "..")
const repoRoot = resolve(webRoot, "..")
const guideRoot = resolve(repoRoot, "docs/user-guide")
const renderer = resolve(import.meta.dirname, "render-docs.mjs")

const guides = [
  "README.md",
  "getting-started.md",
  "architecture.md",
  "configuration.md",
  "long-running.md",
  "peer-handoff.md",
  "codex-usage.md",
  "deployment.md",
  "troubleshooting.md",
]

test("user guide has stable Agent-readable Markdown sources", () => {
  for (const name of guides) {
    const path = resolve(guideRoot, name)
    assert.ok(existsSync(path), `missing ${name}`)
    assert.match(readFileSync(path, "utf8"), /^# /)
  }

  const architecture = readFileSync(
    resolve(guideRoot, "architecture.md"),
    "utf8",
  )
  assert.doesNotMatch(architecture, /13 个 IM|16 个 Agent/)
  for (const agent of ["claudecode", "codex", "qoder"]) {
    assert.match(architecture, new RegExp(`\\b${agent}\\b`))
  }
})

test("Docs SPA is generated from Agent-readable Markdown", () => {
  const output = resolve(tmpdir(), `cc-stand-docs-${process.pid}.html`)
  try {
    execFileSync(process.execPath, [renderer, output])
    const html = readFileSync(output, "utf8")
    assert.match(html, /cc-stand Docs/)
    assert.match(html, /data-doc="peer-handoff"/)
    assert.match(html, /data-doc="codex-usage"/)
    assert.match(html, /<span class="brand-wordmark"><span>cc<\/span>-stand<\/span><span class="brand-context">Docs<\/span>/)
    assert.doesNotMatch(html, /class="brand-mark"/)
    assert.match(html, /\.topbar\{[^}]*background:rgba\(246,248,251,\.85\)/)
    assert.match(html, /\.topbar-inner\{[^}]*max-width:980px/)
    assert.match(html, /aria-label="搜索文档"/)
    assert.match(html, /role="combobox"/)
    assert.match(html, /aria-autocomplete="list"/)
    assert.match(html, /searchDocs\(searchIndex, query, 10\)/)
    assert.match(html, /event\.key === "ArrowDown"/)
    assert.match(html, /highlightSearchText\(snippet, terms\)/)
    assert.match(html, /\.search-results\{[^}]*overscroll-behavior:contain/)
    assert.match(html, /id="toc-list"/)
    assert.match(html, /data-copy-prompt/)
    assert.match(html, /closest\("a\[data-doc\]"\)/)
    assert.match(html, /--grad:linear-gradient\(120deg,#0891b2 0%,#10b981 55%,#c026d3 120%\)/)
    assert.match(html, /\.doc article>h1\{[^}]*background:var\(--grad\)/)
    assert.match(html, /\.doc h2::before\{[^}]*background:var\(--grad\)/)
  } finally {
    rmSync(output, { force: true })
  }
})

test("Docs SPA opens linked headings and resolves standalone Markdown under the Pages base", () => {
  const output = resolve(tmpdir(), `cc-stand-doc-links-${process.pid}.html`)
  let dom
  let scrolledTo
  try {
    execFileSync(process.execPath, [renderer, output])
    dom = new JSDOM(readFileSync(output, "utf8"), {
      url: "https://example.org/cc-stand/docs.html#configuration--deepseek-harness",
      runScripts: "dangerously",
      beforeParse(window) {
        window.scrollTo = () => { scrolledTo = null }
        window.Element.prototype.scrollIntoView = function () { scrolledTo = this }
      },
    })
    const { document, location } = dom.window
    assert.equal(scrolledTo, document.querySelector(".doc.active h3#configuration--deepseek-harness"))
    document.querySelector('.doc-nav[data-doc="getting-started"]').click()
    const guide = document.querySelector(".doc.active")
    assert.equal(guide.dataset.doc, "getting-started")
    assert.ok(guide.querySelector('a[href^="#configuration--"]'))
    assert.ok(guide.querySelector('a[href^="#troubleshooting--"]'))
    assert.ok(guide.querySelector('a[href="./docs/user-guide/pi.md"]'))
    assert.ok(document.querySelector('a[href^="./docs/user-guide/qwenwork.md#"]'))
    assert.equal(document.querySelector('.doc a[href^="../"]'), null)
    const repoDocs = "https://github.com/alibaba/cc-stand/blob/main/docs/"
    const launchd = document.querySelector(`.doc a[href^="${repoDocs}launchd.md#"]`)
    assert.ok(launchd)
    assert.equal(decodeURIComponent(launchd.hash), "#dws-登录态与-launchd-环境")
    assert.equal(launchd.target, "_blank")
    assert.ok(launchd.relList.contains("noopener"))
    for (const link of document.querySelectorAll(`.doc a[href^="${repoDocs}"]`)) {
      const file = new URL(link.href).pathname.split("/blob/main/")[1]
      assert.ok(existsSync(resolve(repoRoot, decodeURIComponent(file))), link.href)
    }
    for (const link of document.querySelectorAll('.doc a[data-doc][href*="--"]')) {
      link.click()
      const article = document.querySelector(".doc.active")
      assert.equal(article.dataset.doc, link.dataset.doc)
      assert.ok(article.contains(scrolledTo), link.href)
      assert.equal(scrolledTo.id, decodeURIComponent(location.hash.slice(1)))
    }
  } finally {
    dom?.window.close()
    rmSync(output, { force: true })
  }
})

test("Pages serves readable articles at canonical URLs and keeps old bookmarks working", (t) => {
  const root = mkdtempSync(resolve(tmpdir(), "cc-stand-pages-"))
  t.after(() => rmSync(root, { recursive: true, force: true }))
  const output = resolve(root, "docs.html")
  execFileSync(process.execPath, [renderer, output])
  assert.ok(!existsSync(resolve(root, "docs")))
  const offline = readFileSync(output, "utf8")
  assert.equal(offline.match(/<article>/g).length, 8)
  assert.doesNotMatch(offline, /cc-stand-docs-theme/)
  execFileSync(process.execPath, [renderer, output, "--pages"])
  const entry = new JSDOM(readFileSync(output, "utf8")).window.document
  assert.equal(entry.querySelector("article"), null)
  assert.equal(entry.querySelector("a").getAttribute("href"), "./docs/")
  const go = new Function("location", entry.querySelector("script").textContent)
  for (const [hash, target] of [["#configuration--deepseek-harness", "configuration/?lang=en#deepseek-harness"],
    ["#README", "?lang=en"], ["#getting-started", "getting-started/?lang=en"]]) {
    let to
    go({ hash, search: "?lang=en", replace(value) { to = value } })
    assert.equal(to, "./docs/" + target)
  }
  const index = new JSDOM(readFileSync(resolve(root, "docs/index.html"), "utf8"))
  assert.equal(index.window.document.querySelector("#root").dataset.guide, "README")
  assert.equal(index.window.document.querySelector('script[type="module"]').getAttribute("src"), "./reader.js")

  const pages = JSON.parse(readFileSync(resolve(import.meta.dirname, "docs-pages.json"), "utf8"))
  const urls = pages.map(({ slug }) => `https://alibaba.github.io/cc-stand/docs/${slug}/`)
  const documents = new Map()
  pages.forEach(({ slug, navTitle, description, source }, index) => {
    const page = readFileSync(resolve(root, "docs", slug, "index.html"), "utf8")
    // JS stays disabled. Metadata, content and navigation must already be in the HTML.
    const { window } = new JSDOM(page, { url: urls[index] })
    t.after(() => window.close())
    const { document } = window
    documents.set(urls[index], document)
    assert.equal(document.documentElement.dataset.theme, "light")
    assert.equal(document.querySelector("details[open]"), null, "long navigation must start collapsed without JS")
    assert.equal(document.querySelector("#root").dataset.guide, slug)
    assert.equal(document.querySelector('script[type="module"]').src, new URL("../reader.js", urls[index]).href)
    assert.equal(document.querySelector('link[rel="stylesheet"]').href, new URL("../reader.css", urls[index]).href)
    assert.equal(window.getComputedStyle(document.querySelector(".doc.active")).display, "block")
    const heading = readFileSync(resolve(repoRoot, source), "utf8").split("\n", 1)[0].replace(/^# /, "")
    assert.equal(document.querySelectorAll("article").length, 1)
    assert.equal(document.querySelectorAll("h1").length, 1)
    assert.equal(document.querySelector(".doc.active article h1").textContent, heading)
    assert.equal(document.title, `${heading} · cc-stand`)
    assert.equal(document.querySelector('link[rel="canonical"]').href, urls[index])
    assert.ok(description.trim())
    assert.equal(document.querySelector('meta[name="description"]').content, description)
    assert.equal(document.querySelector('.doc-nav[aria-current="page"]').textContent, navTitle)
    assert.deepEqual([...document.querySelectorAll(".doc-nav")].map(link => link.href), urls)
    assert.equal(document.querySelector('a[rel="prev"]')?.href, urls[index - 1])
    assert.equal(document.querySelector('a[rel="next"]')?.href, urls[index + 1])
    const headings = [...document.querySelectorAll("article h2")]
    assert.ok(headings.length, slug)
    assert.deepEqual([...document.querySelectorAll(".toc a")].map(link => decodeURIComponent(link.hash)),
      headings.map(heading => "#" + heading.id))
    const ids = [...document.querySelectorAll("[id]")].map(node => node.id)
    assert.equal(new Set(ids).size, ids.length, slug)
  })

  for (const document of documents.values()) {
    for (const link of document.querySelectorAll("article a:not(.task-demo), .toc a")) {
      const url = new URL(link.href)
      if (url.origin !== document.location.origin) continue
      const anchor = decodeURIComponent(url.hash.slice(1))
      url.hash = ""
      const target = documents.get(url.href)
      assert.ok(target, link.href)
      if (anchor) assert.ok(target.getElementById(anchor), link.href)
    }
  }
})

test("translated guides share article and demo targets with the primary guide", t => {
  const root = mkdtempSync(resolve(tmpdir(), "cc-stand-languages-"))
  t.after(() => rmSync(root, { recursive: true, force: true }))
  execFileSync(process.execPath, [renderer, resolve(root, "docs.html"), "--pages"])
  const pages = JSON.parse(readFileSync(resolve(import.meta.dirname, "docs-pages.json"), "utf8"))
  const anchors = new Map()
  for (const { slug, demo } of pages) {
    const html = readFileSync(resolve(root, "docs", slug, "index.html"), "utf8")
    const { document } = new JSDOM(html).window
    const english = readFileSync(resolve(import.meta.dirname, "docs-en", slug + ".md"), "utf8")
    const ids = [...english.matchAll(/ \{#([^}]+)\}$/gm)].map(hit => hit[1])
    anchors.set(slug, ids)
    for (const id of ids) assert.ok(document.getElementById(id), slug + "#" + id)
    assert.equal(ids.length, new Set(ids).size, slug)
    if (demo) {
      assert.ok(ids.includes(demo.anchor), slug)
      const link = document.getElementById(demo.anchor).nextElementSibling
      assert.equal(link.getAttribute("href"), "../../help.html?doc=" + demo.example)
    }
  }
  for (const { slug } of pages) {
    const markdown = readFileSync(resolve(import.meta.dirname, "docs-en", slug + ".md"), "utf8")
    for (const [, target, id] of markdown.matchAll(/\]\(\.\/([\w-]+)\.md(?:#([^)]+))?\)/g)) {
      assert.ok(anchors.has(target), slug + " -> " + target)
      if (id) assert.ok(anchors.get(target).includes(id), slug + " -> " + target + "#" + id)
    }
  }
})

test("handoff guide documents both CLI flows and migration", () => {
  const guide = readFileSync(resolve(guideRoot, "peer-handoff.md"), "utf8")
  for (const command of ["cc-stand handoff-id", "task-intake work-item admit", "cc-stand subs send", "--request-id", "--stdin"]) {
    assert.ok(guide.includes(command), `missing ${command}`)
  }
  for (const status of ["accepted", "pending_approval", "sent", "failed", "unknown"]) {
    assert.ok(guide.includes("`" + status + "`"), `missing status ${status}`)
  }
  assert.match(guide, /从旧方案迁移/)
  assert.match(guide, /接入前应完成真实任务提交和消息投递联调/)
  assert.doesNotMatch(guide, /受理命令只写在 Execution 层|程序通知调用权限（默认关闭）/)

  // A notification is pinned to the subscription id, not to a snapshot of the
  // resolved conversation: after a rebind an operator's explicit resend of an
  // old record goes to the new conversation. That is deliberate, so it has to
  // stay written down where operators read it.
  assert.match(guide, /通知记录绑定的是订阅 ID/)
  assert.match(guide, /再重试这条旧通知会发到新会话/)

  // Execution-originated calls are refused locally by the CLI, and the docs must
  // keep saying it is not a general security boundary.
  assert.match(guide, /CC_STAND_EXEC_ID/)
  assert.match(guide, /不是通用安全边界/)
})

test("peer handoff epic pins the health verb failure and build-stamp rules", () => {
  const epic = readFileSync(resolve(repoRoot, "docs/peer-handoff-epic.md"), "utf8")

  // Health reads are fail-closed, and the three causes must stay distinguishable
  // in stderr because each has a different fix.
  assert.match(epic, /健康读失败一律 fail-closed/)
  for (const cause of ["配置文件不可读", "配置内容非法", "无法连接 cc-stand 服务"]) {
    assert.ok(epic.includes(cause), `missing health failure cause ${cause}`)
  }
  // An unstamped build must report null, never the dev/none placeholders.
  assert.match(epic, /不回显 `dev`\/`none` 占位串/)

  // The Execution guard and its honest boundary statement are normative: losing
  // either sentence would leave the entry documented as both open and closed.
  assert.match(epic, /Execution 环境（`CC_STAND_EXEC_ID` 已注入的 Agent 执行路径）内这条入口由 CLI 在本地按 `not_authorized` 拒绝/)
  assert.match(epic, /这不是通用安全边界/)
})

// The cross-repo handoff contract lives in docs/peer-handoff-epic.md §交接契约 and
// in task-intake:docs/cc-stand-cli-handoff.md. Per the cross-repository revision the
// two sides are no longer compared byte-for-byte — no frozen block, no line
// count, no sha256, no "must be the last section". Each repo pins its own
// judgement sentences with its own guard, and any change to a command shape, a
// key order, an enum spelling or an exit-code rule has to land in both docs in
// the same batch. This is the cc-stand half; the peer guard is
// task-intake:server/tests/test_cc_stand_cli_handoff_contract.py.
const contractHeading = "## 交接契约"

// Interval = heading line up to the next "## " line or EOF. Sub-headings ("### ")
// belong to the section, and the section is deliberately allowed to sit in the
// middle of the document.
function docSection(markdown, heading) {
  const lines = markdown.split("\n")
  const start = lines.findIndex((line) => line === heading)
  if (start < 0) return null
  let end = lines.length
  for (let index = start + 1; index < lines.length; index += 1) {
    if (lines[index].startsWith("## ")) {
      end = index
      break
    }
  }
  return { lines: lines.slice(start, end), text: lines.slice(start, end).join("\n") }
}

// Key order *is* the judgement, so it has to hold inside one line: a set
// assertion would also accept a reordered envelope or a reordered health
// envelope, which is exactly the drift the consumer decoders fail closed on.
function lineWithKeysInOrder(text, keys, label) {
  const line = text.split("\n").find((candidate) => {
    let from = 0
    for (const key of keys) {
      const at = candidate.indexOf("`" + key + "`", from)
      if (at < 0) return false
      from = at + key.length + 2
    }
    return true
  })
  assert.ok(line, `${label}: no single line carries ${keys.join(" → ")} in this order`)
  return line
}

// Enum tables are read off the document instead of being restated here, so an
// eighth code (or a renamed one) changes the derived list and fails the check.
function tableCodes(text, headerRE, label) {
  const lines = text.split("\n")
  const start = lines.findIndex((line) => headerRE.test(line))
  assert.ok(start >= 0, `${label}: enum table header not found`)
  const codes = []
  for (let index = start + 2; index < lines.length; index += 1) {
    if (!lines[index].startsWith("|")) break
    codes.push(lines[index].split("|")[1].trim().replace(/^`|`$/g, ""))
  }
  return codes
}

function tableRow(text, code, label) {
  const row = text
    .split("\n")
    .find((line) => line.startsWith("|") && line.split("|")[1].trim() === "`" + code + "`")
  assert.ok(row, `${label}: enum table has no row for ${code}`)
  return row
}

test("peer handoff epic pins the CLI contract judgements", () => {
  const epic = readFileSync(resolve(repoRoot, "docs/peer-handoff-epic.md"), "utf8")
  const guide = readFileSync(resolve(guideRoot, "peer-handoff.md"), "utf8")

  // (C.1) The section exists and keeps its six faces. Located by heading, so it
  // may sit anywhere in the document.
  const contract = docSection(epic, contractHeading)
  assert.ok(contract, "docs/peer-handoff-epic.md lost its 交接契约 section")
  assert.ok(contract.lines.length > 40, `contract section suspiciously short: ${contract.lines.length} lines`)
  for (const sub of [
    "### 提交面",
    "### 通知面",
    "### 去重与目标语义",
    "### 只读健康面",
    "### 鉴权口径",
    "### 变更纪律",
  ]) {
    assert.ok(contract.lines.some((line) => line.startsWith(sub)), `contract section lost ${sub}`)
  }
  const region = contract.text

  // (C.2) Command shapes. The three cc-stand verbs carry the optional --config
  // position (it selects which cc-stand instance to talk to, never authority).
  // task-intake's admit shape is pinned without it: --config is a cc-stand flag
  // and the peer CLI does not accept one, so requiring it there would pin a
  // shape that does not exist.
  for (const shape of [
    "cc-stand handoff-id --title <标题> --description <内容> --json",
    "cc-stand subs send <subscription-id> --source <label> --request-id <id> --stdin --json",
    "cc-stand health --json",
  ]) {
    const line = contract.lines.find((candidate) => candidate.includes(shape))
    assert.ok(line, `contract section lost the shape: ${shape}`)
    assert.ok(line.includes("[--config <path>]"), `shape lost its optional --config position: ${shape}`)
  }
  assert.ok(region.includes("task-intake work-item admit <request_id>"), "contract section lost the admit shape")
  for (const rule of [
    "在 Execution 进程内硬拒绝",
    "`CC_STAND_EXEC_ID` 非空即拒绝",
    "flag 可出现在订阅 ID 之前或之后",
    "正文只从 stdin 读取",
    "一律回机器结果 `invalid_request`",
    "stdout 只写单行机器结果 JSON，stderr 只写诊断",
    "fail-open 的来源标签，不是凭证",
  ]) {
    assert.ok(region.includes(rule), `contract section lost the judgement: ${rule}`)
  }

  // (C.3) Receipt and envelope key orders.
  lineWithKeysInOrder(region, ["subscription_id", "request_id"], "handoff-id 回执")
  lineWithKeysInOrder(
    region,
    ["work_item_id", "task_ids", "created", "routing_status", "routing_code", "routing_reason"],
    "admit 回执",
  )
  lineWithKeysInOrder(region, ["request_id", "delivery_id", "status", "error_code"], "通知信封")
  lineWithKeysInOrder(
    region,
    [
      "status",
      "daemon_running",
      "active_turns",
      "last_poll_at",
      "server_version",
      "server_commit",
      "cli_version",
      "cli_commit",
      "program_notify",
      "subscriptions",
    ],
    "健康信封十键",
  )
  for (const rule of [
    "`status` 非空 ⇔ `delivery_id` 非空 ⇔ 已受理",
    "`routing_status` ∈ {`matched`, `unmatched`, `null`}",
    "受理 ≠ 派发",
    "不重新路由",
    "`idempotency_conflict`",
    "仅 `invalid_request` 时允许为 `null`",
  ]) {
    assert.ok(region.includes(rule), `contract section lost the judgement: ${rule}`)
  }

  // (C.4) Enum closure, derived from the tables plus a negative check: no code
  // outside the two enums may show up anywhere in the section.
  assert.deepEqual(
    tableCodes(region, /^\|\s*status\s*\|/, "status 枚举"),
    ["accepted", "pending_approval", "sent", "failed", "unknown"],
    "status enum must stay closed at five values, in this order",
  )
  assert.deepEqual(
    tableCodes(region, /^\|\s*error_code\s*\|/, "error_code 枚举"),
    [
      "not_found",
      "disabled",
      "not_authorized",
      "extended_send_denied",
      "conflict",
      "invalid_request",
      "unknown_result",
    ],
    "error_code enum must stay closed at seven values, in this order",
  )
  for (const invented of ["rate_limited", "quota_exceeded", "too_large", "permission_denied"]) {
    assert.ok(!region.includes(invented), `contract section invented an out-of-enum code: ${invented}`)
  }
  assert.ok(region.includes("不得新增枚举之外的第 8 个错误码"), "contract section lost the no-eighth-code rule")

  // (C.5) Exit-code judgements and the internal_error shape.
  const exitRule = contract.lines.find((line) => line.includes("退出码判据"))
  assert.ok(exitRule, "contract section lost the exit-code judgement line")
  assert.ok(exitRule.includes("`accepted` / `pending_approval` / `sent` → 0"), "exit rule lost the three zero-exit statuses")
  assert.ok(exitRule.includes("`failed` / `unknown`"), "exit rule lost failed/unknown")
  assert.ok(exitRule.includes("非 0"), "exit rule lost the non-zero exit judgement")
  const internalError = contract.lines.find((line) => line.includes("`internal_error` 形状"))
  assert.ok(internalError, "contract section lost the internal_error shape")
  for (const rule of ["stdout 为空", "退出非 0", "stderr"]) {
    assert.ok(internalError.includes(rule), `internal_error shape lost ${rule}`)
  }

  // (C.6) Code↔doc parity for the one number both repos restate: the body limit.
  // The value is read out of the Go constant, never hardcoded here, so changing
  // the constant without the doc (or the doc without the constant) turns red.
  const notifySource = readFileSync(resolve(repoRoot, "bridge/program_notify.go"), "utf8")
  const limitMatch = notifySource.match(/ProgramNotifyMaxBodyBytes\s*=\s*(\d+)/)
  assert.ok(limitMatch, "cannot read ProgramNotifyMaxBodyBytes out of bridge/program_notify.go")
  const limit = limitMatch[1]
  const limitLines = contract.lines.filter((line) => line.includes("正文上限"))
  assert.equal(limitLines.length, 1, "exactly one body-limit judgement line is expected")
  assert.ok(
    limitLines[0].includes(`${limit} 字节`),
    `doc body limit must equal bridge.ProgramNotifyMaxBodyBytes = ${limit}: ${limitLines[0]}`,
  )
  assert.ok(limitLines[0].includes("ProgramNotifyMaxBodyBytes"), "body-limit line must name the Go constant it mirrors")
  assert.ok(region.includes("不截断发送"), "contract section lost the reject-not-truncate rule")

  // (C.7) The three semantics this round closed: disabled, not_authorized and
  // extended_send_denied each carry their full meaning in the enum table.
  const disabledRow = tableRow(region, "disabled", "error_code 枚举")
  assert.ok(disabledRow.includes("订阅停用"), "disabled lost its only meaning (订阅停用)")
  assert.ok(disabledRow.includes("唯一含义"), "disabled must stay the single-meaning code")
  const notAuthorizedRow = tableRow(region, "not_authorized", "error_code 枚举")
  for (const rule of [
    "非本机回环调用",
    "在 Execution 进程内调用",
    "`CC_STAND_EXEC_ID` 非空",
    "在读 stdin 与任何网络调用之前",
  ]) {
    assert.ok(notAuthorizedRow.includes(rule), `not_authorized lost the judgement: ${rule}`)
  }
  const extendedRow = tableRow(region, "extended_send_denied", "error_code 枚举")
  assert.ok(extendedRow.includes("不可寻址"), "extended_send_denied lost the unaddressable-target half")
  assert.ok(extendedRow.includes("`allow_extended_send=false`"), "extended_send_denied lost the subscription-flag half")

  // (C.8) Dedup key, trimming, and the rebind semantics operators read as a bug
  // unless the doc says it is deliberate.
  for (const rule of [
    "去重键为 `(source, subscription_id, request_id)`",
    "三段各自裁剪首尾空白后参与摘要",
    "受理时冻结的是订阅 ID，不是解析后的会话目标",
    "按当前配置重新解析目标",
    "有意语义，不是缺陷",
  ]) {
    assert.ok(region.includes(rule), `contract section lost the judgement: ${rule}`)
  }

  // (C.9) Read-only health face: success shape, failure shape, the three
  // distinguishable stderr causes, unstamped builds, and the honest reading of
  // the compatibility keys.
  for (const rule of [
    "成功恒 `status=ok`、退出 0",
    "失败形态：stdout 为空 + 退出非 0 + stderr",
    "配置文件不可读",
    "配置内容非法",
    "无法连接 cc-stand 服务",
    "`cli_version` / `cli_commit` 为 `null`",
    "不构成授权证明",
    "可发性只看 `subscriptions[].notify_allowed`",
    "= 订阅 `enabled` && `allow_extended_send`",
    "`active_turns` 只是数据",
    "`last_poll_at` 为 `null` 表示从未轮询",
  ]) {
    assert.ok(region.includes(rule), `health face lost the judgement: ${rule}`)
  }

  // (C.10) The retired mechanism must not come back on either side of the pair.
  for (const retired of [
    "契约冻结块",
    "两侧逐字一致",
    "shasum -a 256",
    "{f=1} f",
    "必须是末节",
    "必须始终是两侧文档的末节",
  ]) {
    assert.ok(!epic.includes(retired), `peer-handoff-epic.md resurrected the retired mechanism: ${retired}`)
    assert.ok(!guide.includes(retired), `user-guide/peer-handoff.md resurrected the retired mechanism: ${retired}`)
  }

  // 变更纪律: the batch rule names both guard files and the peer doc path, and
  // states plainly what is no longer compared.
  for (const rule of [
    "task-intake:docs/cc-stand-cli-handoff.md",
    "web/scripts/docs.test.mjs",
    "task-intake:server/tests/test_cc_stand_cli_handoff_contract.py",
    "不再比对逐字文本、行数或哈希",
    "必须在同一批修改两侧文档",
  ]) {
    assert.ok(region.includes(rule), `变更纪律 lost the judgement: ${rule}`)
  }
})

test("public release build renders docs.html from Markdown", () => {
  const releaseBuild = readFileSync(
    resolve(repoRoot, "scripts/build-public-pages.sh"),
    "utf8",
  )
  assert.match(releaseBuild, /render-docs\.mjs/)
  assert.match(releaseBuild, /docs\/user-guide/)
  assert.equal(
    existsSync(resolve(repoRoot, "web/public/docs.html")),
    false,
    "docs.html should be a generated artifact",
  )
})
