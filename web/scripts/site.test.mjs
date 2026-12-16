import test from "node:test"
import assert from "node:assert/strict"
import { readFileSync, readdirSync } from "node:fs"
import { resolve } from "node:path"
import { JSDOM } from "jsdom"

const site = resolve(import.meta.dirname, "../../site")
const demo = resolve(import.meta.dirname, "../src/demo")
const scripts = readdirSync(demo).filter(name => name.endsWith(".script.json"))
  .map(name => JSON.parse(readFileSync(resolve(demo, name), "utf8")))
const root = "https://example.org/cc-stand/"
const docPages = JSON.parse(readFileSync(resolve(import.meta.dirname, "docs-pages.json"), "utf8"))

function openSite(t, reduced = false) {
  const { window } = new JSDOM(readFileSync(resolve(site, "index.html"), "utf8"), {
    url: root, runScripts: "outside-only",
  })
  const { document } = window
  const requests = []
  const themes = []
  window.matchMedia = () => ({ matches: reduced })
  window.fetch = async url => { requests.push(url); return { ok: false } }
  const frame = document.querySelector("iframe")
  t.after(() => {
    delete frame.contentWindow
    delete frame.contentDocument
    window.close()
  })
  let current = "about:blank"
  const navigate = href => {
    current = href
    frame.dispatchEvent(new window.Event("load"))
  }
  Object.defineProperties(frame, {
    contentWindow: { configurable: true, value: {
      location: { replace: navigate },
      postMessage(message, origin) {
        assert.equal(origin, window.location.origin)
        assert.equal(message.type, "cc-stand-demo-theme")
        themes.push(message.theme)
      },
    } },
    contentDocument: { configurable: true, get: () => ({ URL: current }) },
  })
  window.eval(readFileSync(resolve(site, "site.js"), "utf8"))
  return { document, navigate, requests, themes, player: () => new URL(current) }
}

test("首页分享、源码元数据和双语 README 指向同一套公开入口", t => {
  const { document } = openSite(t)
  const homepage = "https://alibaba.github.io/cc-stand/"
  const npm = "https://www.npmjs.com/package/cc-stand"
  const metadata = JSON.parse(document.querySelector('script[type="application/ld+json"]').textContent)
  assert.equal(document.querySelector('link[rel="canonical"]').href, homepage)
  assert.equal(document.querySelector('meta[property="og:url"]').content, homepage)
  assert.equal(metadata.url, homepage)
  assert.equal(metadata.codeRepository, document.querySelector("header .github").href)
  assert.equal(metadata.sameAs, npm)
  assert.ok(document.querySelector(`a[href="${npm}"]`))
  const image = document.querySelector('meta[property="og:image"]').content
  assert.ok(image.startsWith(homepage + "showcase/"))
  assert.ok(readFileSync(resolve(site, image.slice(homepage.length))).length > 0)
  for (const file of ["README.md", "README.en.md"]) {
    const source = readFileSync(resolve(site, "..", file), "utf8")
    for (const href of [homepage, homepage + "#demo", homepage + "docs/getting-started/", homepage + "help.html?doc=README", npm]) {
      assert.ok(source.includes(`href="${href}"`), file + " 缺少 " + href)
    }
    for (const { slug } of docPages.filter(page => page.group === "场景问答")) {
      assert.ok(source.includes(`](${homepage}docs/${slug}/)`), file + " 缺少 " + slug)
    }
  }
})

test("首页与文档同步偏好，不重启播放中的演示，也不修改真实控制台主题", t => {
  const { document, player, themes } = openSite(t)
  const win = document.defaultView
  const key = "cc-stand-docs-theme"
  const before = player().href
  document.querySelector("#theme").click()
  assert.equal(player().href, before)
  assert.equal(themes.at(-1), "light")
  assert.equal(win.localStorage.getItem(key), "light")
  document.querySelector('[data-scene="agent-handoff"]').click()
  assert.equal(player().searchParams.get("theme"), "light")
  win.localStorage.setItem(key, "dark")
  win.dispatchEvent(new win.StorageEvent("storage", { key, newValue: "dark" }))
  assert.equal(themes.at(-1), "dark")
  assert.equal(document.documentElement.dataset.theme, "dark")
  assert.equal(win.localStorage.getItem("cc-stand-theme"), null)
})

test("首页六种场景与真实演示、分步指南和 Pages 子路径一致", t => {
  const { document, navigate, player } = openSite(t)
  const buttons = Array.from(document.querySelectorAll("[data-scene]"))
  assert.deepEqual(buttons.map(b => b.dataset.scene).sort(), scripts.map(s => s.id).sort())
  for (const button of buttons) {
    button.click()
    assert.equal(player().href.split("?")[0], root + "help.html")
    assert.equal(player().searchParams.get("theme"), "dark")
    assert.equal(player().searchParams.get("player"), button.dataset.scene)
    assert.equal(player().searchParams.get("autoplay"), "1")
    assert.equal(document.querySelector("#intro").textContent, button.dataset.intro)
    assert.equal(document.querySelector("#steps").href, root + "help.html?doc=" + button.dataset.scene)
    assert.deepEqual(buttons.filter(b => b.getAttribute("aria-pressed") === "true"), [button])
  }
  navigate(root + "help.html?player=group-support&step=1#/")
  assert.equal(document.querySelector("#steps").href, root + "help.html?doc=group-support")
  assert.equal(document.querySelector("[aria-pressed=true]").dataset.scene, "group-support")
})

test("偏好减少动态效果时不自动播放，站内链接和图标可解析", t => {
  const { document, player } = openSite(t, true)
  assert.equal(player().searchParams.has("autoplay"), false)
  for (const link of document.querySelectorAll('a[href^="#"], use')) {
    const id = link.getAttribute("href").slice(1)
    assert.ok(document.getElementById(id), "缺少 " + id)
  }
  assert.equal(document.querySelector('#navigation a[href^="./docs/"]').href, root + "docs/getting-started/")
  assert.equal(document.querySelector('footer a[href*="help"]').href, root + "help.html?doc=README")
})

test("不执行脚本也能从首页打开独立文档和场景问答，保留 Pages 子路径", t => {
  const { window } = new JSDOM(readFileSync(resolve(site, "index.html"), "utf8"), { url: root })
  t.after(() => window.close())
  const { document } = window
  const urls = new Set(docPages.map(page => root + "docs/" + page.slug + "/"))
  for (const link of document.querySelectorAll('a[href^="./docs/"]')) {
    assert.ok(urls.has(link.href.split("#")[0]), "未生成的文档链接 " + link.href)
  }
  for (const { slug, group } of docPages) {
    const selector = group === "场景问答" ? "#faq nav" : "body"
    const links = document.querySelectorAll(`${selector} a[href="./docs/${slug}/"]`)
    assert.ok([...links].some(link => !link.closest("noscript, [hidden], details")), "缺少可见的文档入口 " + slug)
  }
})

test("首屏保留替身与回复，紧接控制台全景、场景和工作流程", t => {
  const { document, requests } = openSite(t)
  assert.deepEqual(Array.from(document.querySelectorAll("main > section"), s => s.id || s.classList[0]),
    ["hero", "showcase", "scenarios", "flow", "ecosystem", "policy", "download", "faq", "contributors"])
  assert.equal(document.querySelector(".showcase-tools a").href, root + "help.html?design=all")
  assert.ok(document.querySelector(".hero .stand"))
  assert.ok(document.querySelector(".hero .incoming"))
  assert.equal(document.querySelector(".draft p").textContent, document.querySelector(".flow-result p").textContent)
  assert.equal(document.querySelector(".hero-visual :is(button, textarea)"), null)
  const target = document.querySelector(document.querySelector(".hero .play").hash)
  assert.equal(target.id, "demo")
  assert.ok(target.querySelector(".scenes"))
  assert.ok(target.querySelector(".player iframe"))
  assert.ok(target.querySelector("#steps"))
  assert.equal(target.querySelector("h2"), null)
  assert.equal(document.querySelector(".showcase-toggle"), null)
  assert.deepEqual(requests, ["./contributors.json"])
})

test("配置展示与实际字段、发送策略和 Pi 文档一致", t => {
  const { document } = openSite(t)
  const sample = document.querySelector(".agent-config pre").textContent
  assert.match(sample, /subscription_proxy:\s+type: claudecode/)
  assert.match(sample, /execution:\s+type: codex/)
  assert.match(sample, /dingtalkdws:\s+type: dingtalkdws/)
  assert.equal(document.querySelectorAll(".agents li").length, 15)
  assert.equal(document.querySelector(".pi-mark").closest("a").href, root + "docs/pi/")
  assert.deepEqual(Array.from(document.querySelectorAll(".policies code"), n => n.textContent), ["approval", "auto", "always"])
  assert.equal(document.querySelectorAll(".flow-steps li").length, 5)
  assert.equal(document.querySelectorAll("#faq details").length, 5)
})

test("三种安装方式同步切换命令、示例与说明，只复制当前面板的命令", async t => {
  const { document } = openSite(t)
  const win = document.defaultView
  const copied = []
  Object.defineProperty(win.navigator, "clipboard", { value: { writeText: async text => copied.push(text) } })
  const tabs = Array.from(document.querySelectorAll('#download [role="tab"]'))
  assert.deepEqual(tabs.map(tab => tab.textContent), ["npx", "npm 全局安装", "Go 工具链"])
  const commands = ["npx cc-stand", "npm install -g cc-stand\ncc-stand", document.querySelector("#install").textContent]
  const notes = [/npx/, /全局安装/, /GNU Make/]
  for (const [i, tab] of tabs.entries()) {
    if (i) tab.click()
    const panels = document.querySelectorAll('#download [role="tabpanel"]:not([hidden])')
    assert.equal(panels.length, 1)
    const panel = panels[0]
    assert.equal(panel.id, tab.getAttribute("aria-controls"))
    assert.equal(panel.getAttribute("aria-labelledby"), tab.id)
    assert.deepEqual(tabs.filter(t => t.getAttribute("aria-selected") === "true"), [tab])
    assert.deepEqual(tabs.filter(t => t.tabIndex === 0), [tab])
    assert.match(panel.querySelector(".install-note").textContent, notes[i])
    assert.match(panel.querySelector(".install-output").textContent, /示例/)
    assert.match(panel.querySelector(".install-output").textContent, i < 2 ? /daemon 已启动/ : /「启动 daemon」/)
    const button = panel.querySelector("[data-copy]")
    button.click()
    await new Promise(resolve => setImmediate(resolve))
    assert.equal(copied[i], commands[i])
    assert.equal(button.textContent, "已复制")
  }
  const key = (tab, name) => tab.dispatchEvent(new win.KeyboardEvent("keydown", { key: name }))
  key(tabs[2], "ArrowRight")
  assert.equal(document.activeElement, tabs[0])
  assert.equal(document.querySelector(".copied"), null)
  key(tabs[0], "ArrowLeft")
  assert.equal(document.activeElement, tabs[2])
  key(tabs[2], "Home")
  assert.equal(document.activeElement, tabs[0])
  key(tabs[0], "End")
  assert.equal(document.activeElement, tabs[2])
})

test("剪贴板不可用时只选中当前命令，不包含示例和终端提示符", t => {
  const { document } = openSite(t)
  document.querySelector("#tab-npm").click()
  document.querySelector("#panel-npm [data-copy]").click()
  assert.equal(document.defaultView.getSelection().toString(), "npm install -g cc-stand\ncc-stand")
  assert.match(document.querySelector("#clipboard-status").textContent, /手动复制/)
})

test("所有入门命令与帮助链接可用于 Pages 子路径", t => {
  const { document } = openSite(t)
  const install = document.querySelector("#install").textContent
  assert.ok(document.querySelector("#download [data-copy]"))
  assert.match(install, /make build CC_STAND_SKIP_BUNDLED_DWS=1/)
  assert.match(install, /server --addr 127\.0\.0\.1:8420 --open/)
  for (const readme of ["README.md", "README.en.md"]) {
    const source = readFileSync(resolve(site, "..", readme), "utf8")
    for (const code of document.querySelectorAll("#download .install-line code")) {
      assert.ok(source.includes(code.textContent), readme + " 的安装步骤与官网不同")
    }
    assert.match(source, /## Star History\s+<a [^]+<\/a>\s*$/)
  }
  const pages = new Set(readdirSync(resolve(site, "../docs/user-guide")).map(file => file.replace(/\.md$/, "")))
  for (const link of document.querySelectorAll('a[href^="./help.html?doc="]')) {
    const url = new URL(link.href)
    const doc = url.searchParams.get("doc")
    assert.equal(url.pathname, "/cc-stand/help.html")
    assert.ok(pages.has(doc) || scripts.some(s => s.id === doc), "未知章节 " + doc)
  }
})
