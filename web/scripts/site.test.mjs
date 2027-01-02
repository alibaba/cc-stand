import test from "node:test"
import assert from "node:assert/strict"
import { readFileSync } from "node:fs"
import { resolve } from "node:path"
import { JSDOM } from "jsdom"

const site = resolve(import.meta.dirname, "../../site")
const root = "https://example.org/cc-stand/"
const docPages = JSON.parse(readFileSync(resolve(import.meta.dirname, "docs-pages.json"), "utf8"))

const repo = "https://github.com/alibaba/cc-stand"

function openSite(t, path = "", repository, github) {
  const { window } = new JSDOM(readFileSync(resolve(site, "index.html"), "utf8"), {
    url: root + path, runScripts: "outside-only",
  })
  const { document } = window
  const themes = []
  const requested = []
  window.fetch = async (url, options) => {
    if (github && url.startsWith("https://api.github.com/")) return github(url, options)
    if (url === "./repository.json" && repository) return { ok: true, json: async () => repository }
    if (url !== "./contributors.json") throw new Error("offline")
    return { ok: true, json: async () => [
      { login: "Anna", html_url: "https://github.com/Anna", avatar_url: "https://avatars.githubusercontent.com/u/1" },
      { login: "Bao", html_url: repo + "/commit/example", avatar_url: null },
    ] }
  }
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
        if (message.type === "demo-language") return
        if (message.type === "demo-scene") return requested.push(message.id)
        assert.equal(message.type, "cc-stand-demo-theme")
        themes.push(message.theme)
      },
    } },
    contentDocument: { configurable: true, get: () => ({ URL: current }) },
  })
  for (const script of document.querySelectorAll("script[defer][src]")) {
    window.eval(readFileSync(resolve(site, script.getAttribute("src").split("?")[0]), "utf8"))
  }
  return { document, navigate, themes, requested, player: () => new URL(current) }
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
    for (const href of [homepage, homepage + "#demo", homepage + (file === "README.md" ? "docs/" : "docs/?lang=en"), npm]) {
      assert.ok(source.includes(`href="${href}"`), file + " 缺少 " + href)
    }
    for (const { slug } of docPages.filter(page => page.group === "场景问答")) {
      assert.ok(source.includes(`](${homepage}docs/${slug}/)`), file + " 缺少 " + slug)
    }
  }
})

test("首页与文档同步偏好，不重启播放中的演示，也不修改真实控制台主题", t => {
  const { document, player, themes, navigate } = openSite(t)
  const win = document.defaultView
  const key = "cc-stand-docs-theme"
  const before = player().href
  assert.equal(document.documentElement.dataset.theme, "light")
  assert.equal(win.localStorage.getItem(key), null)
  document.querySelector("#theme").click()
  assert.equal(player().href, before)
  assert.equal(themes.at(-1), "dark")
  assert.equal(win.localStorage.getItem(key), "dark")
  const scene = root + "help.html?player=agent-handoff&step=1#/"
  const sent = themes.length
  navigate(scene)
  assert.equal(themes.length, sent + 1)
  assert.equal(themes.at(-1), "dark")
  win.localStorage.setItem(key, "light")
  win.dispatchEvent(new win.StorageEvent("storage", { key, newValue: "light" }))
  assert.equal(themes.at(-1), "light")
  assert.equal(player().href, scene)
  assert.equal(document.documentElement.dataset.theme, "light")
  assert.equal(win.localStorage.getItem("cc-stand-theme"), null)
})

test("首页仅嵌入一个原生播放器，查看文档链接随场景切换", t => {
  const { document, player, requested } = openSite(t)
  assert.equal(document.querySelectorAll("iframe").length, 1)
  assert.ok(document.querySelector(".player iframe").title.trim())
  assert.equal(document.querySelector("#scenes, #scenarios select, #scenarios [data-scene]"), null)
  const guide = document.querySelector("#demo #steps")
  assert.equal(guide.textContent, "查看文档")
  assert.equal(guide.href, root + "help.html?doc=steer-reply")
  assert.equal(document.querySelector(".scene-info"), null)
  const url = player()
  assert.equal(url.origin + url.pathname, root + "help.html")
  assert.equal(url.searchParams.get("player"), "steer-reply")
  assert.equal(url.searchParams.get("lang"), "zh-CN")
  assert.equal(url.searchParams.get("tab"), "scene")
  assert.equal(url.searchParams.get("nav"), "wide")
  assert.equal(url.searchParams.get("theme"), "light")
  assert.equal(url.searchParams.has("autoplay"), false)
  assert.equal(url.searchParams.get("playlist"), "external")
  const list = document.querySelector(".player + #demo-playlist")
  const win = document.defaultView
  const scenes = [{ id: "steer-reply", label: "第三类气泡", labelEn: "Third Bubble" }, { id: "semantic-cc", label: "CC", labelEn: "CC" }]
  function announce(current) {
    win.dispatchEvent(new win.MessageEvent("message", {
      source: document.querySelector("iframe").contentWindow,
      origin: win.location.origin,
      data: { type: "demo-playlist", current, scenes },
    }))
  }
  announce("steer-reply")
  assert.equal(list.querySelector("[aria-current]").textContent, "第三类气泡")
  const target = list.lastElementChild
  target.click()
  assert.deepEqual(requested, ["semantic-cc"])
  announce("semantic-cc")
  assert.equal(list.childElementCount, 2)
  assert.equal(list.querySelector("[aria-current]"), target)
  assert.equal(guide.href, root + "help.html?doc=semantic-cc")
  document.querySelector('#language a[hreflang="en"]').click()
  assert.equal(list.querySelector("[aria-current]"), target)
  assert.equal(target.textContent, "CC")
  assert.equal(player().href, url.href)
  assert.equal(guide.href, root + "help.html?doc=semantic-cc&lang=en")
})

test("首页导航、品牌图标和文档可从 Pages 子目录访问", t => {
  const { document } = openSite(t)
  assert.equal(document.querySelector("header .brand").textContent.trim(), "cc-stand")
  assert.equal(document.querySelector("header .brand img").src, root + "brand/mark.svg")
  assert.equal(document.querySelector('#navigation a[href="#demo"]'), null)
  assert.equal(document.querySelector('footer a[href="#demo"]').textContent, "产品演示")
  assert.equal(document.querySelector('#navigation a[href="#ecosystem"]').textContent, "生态")
  assert.equal(document.querySelector('footer a[href="#ecosystem"]').textContent, "生态")
  for (const link of document.querySelectorAll('a[href^="#"], use')) {
    const id = link.getAttribute("href").slice(1)
    assert.ok(document.getElementById(id), "缺少 " + id)
  }
  assert.equal(document.querySelector('#navigation a[href^="./docs/"]').href, root + "docs/")
})

test("支持范围统计三类数量，仅平铺 IM 和 Agent 明细，首页不使用弹窗", t => {
  const { document } = openSite(t)
  assert.equal(document.querySelector('dialog, [role="dialog"], [popover], [popovertarget]'), null)
  const support = document.querySelector("#ecosystem .support")
  assert.equal(support.firstElementChild.textContent, "生态")
  assert.equal(support.querySelector("details, [hidden]"), null)
  const title = support.querySelector(".support-title")
  assert.equal(title.textContent, "1 个 IM 平台、15 款 Agent 和 3 款插件")
  assert.deepEqual(Array.from(title.querySelectorAll("b"), b => b.textContent), ["1", "15", "3"])
  assert.equal(title.querySelector("#im-label").textContent, "1 个 IM 平台")
  assert.equal(support.querySelector(".im").textContent.trim(), "钉钉")
  const agents = support.querySelectorAll(".agents li")
  assert.equal(agents.length, 15)
  const qwen = support.querySelector('a[href="./docs/qwenwork/"] img')
  assert.equal(qwen.src, root + "brand/qwenwork.svg")
  assert.ok(readFileSync(resolve(site, "brand/qwenwork.svg"), "utf8").includes("<svg"))
  assert.equal(title.querySelector("#agent-label").textContent, `${agents.length} 款 Agent`)
  assert.equal(support.querySelector('.agents li a[title="Pi Coding Agent"]').href, root + "docs/pi/")
  assert.equal(support.querySelector('.agents a[title="Pi Coding Agent"] img').src, "https://pi.dev/favicon.svg")
  assert.equal(support.querySelector('.agents img[src="https://www.deepseek.com/favicon.ico"]').parentNode.textContent, "DeepSeek Harness")
  assert.equal(title.querySelector("#plugin-label").textContent, "3 款插件")
  assert.deepEqual(Array.from(support.querySelectorAll(".group-name"), el => el.textContent), ["IM", "Agent"])
})

test("Agent 图标加载失败时用首字母占位，保留名称和文档链接", t => {
  const { document } = openSite(t)
  const pi = document.querySelector('.agents a[title="Pi Coding Agent"]')
  pi.querySelector("img").dispatchEvent(new document.defaultView.Event("error"))
  assert.equal(pi.querySelector('[aria-hidden="true"]').textContent, "P")
  assert.equal(pi.lastChild.textContent, "Pi Coding Agent")
  assert.equal(pi.href, root + "docs/pi/")
})

test("未启用脚本时仍有独立指南、下载和演示入口", t => {
  const { window } = new JSDOM(readFileSync(resolve(site, "index.html"), "utf8"), { url: root })
  t.after(() => window.close())
  const { document } = window
  const urls = new Set(docPages.map(page => root + "docs/" + page.slug + "/"))
  urls.add(root + "docs/")
  for (const link of document.querySelectorAll('a[href^="./docs/"]')) {
    assert.ok(urls.has(link.href.split("#")[0]), "未生成的文档链接 " + link.href)
  }
  assert.equal(document.querySelector('#download a[href^="./docs/"]').href, root + "docs/getting-started/")
  assert.equal(document.querySelector("header .pill").href, root + "#download")
  const fallback = new URL(document.querySelector(".player noscript a").href)
  assert.equal(fallback.pathname, "/cc-stand/help.html")
  assert.equal(fallback.searchParams.get("player"), "steer-reply")
})

test("中英文入口标明当前语言，切换时保留查询参数和所在区块", t => {
  const zh = openSite(t, "?from=readme#plugins").document
  assert.equal(zh.querySelector("h1").textContent, "替身，还是数字员工，这是个问题。")
  const english = zh.querySelector('#language a[hreflang="en"]')
  assert.equal(english.href, root + "?from=readme&lang=en#plugins")
  const { document } = openSite(t, "?from=readme&lang=en#plugins")
  for (const [page, current] of [[zh, "zh-CN"], [document, "en"]]) {
    const links = page.querySelectorAll("#language a")
    assert.deepEqual(Array.from(links, a => [a.hreflang, a.textContent.trim()]), [["zh-CN", "中"], ["en", "EN"]])
    assert.deepEqual(Array.from(page.querySelectorAll('#language a[aria-current="page"]'), a => a.hreflang), [current])
  }
  assert.equal(document.documentElement.lang, "en")
  assert.equal(document.querySelector('#language a[hreflang="zh-CN"]').href, root + "?from=readme#plugins")
  const win = zh.defaultView
  win.history.replaceState(null, "", "#demo")
  win.dispatchEvent(new win.HashChangeEvent("hashchange"))
  assert.equal(zh.querySelector('#language a[hreflang="en"]').href, root + "?from=readme&lang=en#demo")
  for (const lang of ["en", "en", "zh-CN"]) {
    const link = zh.querySelector('#language a[hreflang="' + lang + '"]')
    const href = link.href
    const click = new win.MouseEvent("click", { bubbles: true, cancelable: true })
    link.dispatchEvent(click)
    assert.equal(click.defaultPrevented, true)
    assert.equal(win.location.href, href)
    assert.equal(zh.documentElement.lang, lang)
    assert.equal(zh.querySelector("#language [aria-current]"), link)
    assert.equal(zh.querySelector(".gallery-controls button").getAttribute("aria-label"), lang === "en" ? "Previous plugin" : "上一个插件")
  }
})

test("英文首页的帮助入口、插件和社区同步切换", t => {
  const { document } = openSite(t, "?lang=en#plugins")
  assert.equal(document.querySelector("#steps").textContent, "View docs")
  assert.equal(document.querySelector("#theme").title, "Dark mode")
  assert.equal(document.querySelector("#start-title").textContent, "Download")
  assert.equal(document.querySelector("h1").textContent, "A Stand or Digital Labor? That is the question.")
  assert.match(document.querySelector('meta[property="og:description"]').content, /^A Stand or Digital Labor\?/)
  assert.equal(document.querySelector("#plugins-title").textContent, "Ecosystem")
  assert.equal(document.querySelector("#plugin-label").textContent, "3 plugins")
  assert.equal(document.querySelector(".support-title").textContent, "1 IM platform, 15 agents and 3 plugins")
  assert.deepEqual(Array.from(document.querySelectorAll("#plugin-gallery figcaption span"), el => el.textContent), ["Calendar", "To-dos", "Workspace"])
  assert.equal(document.querySelector("#plugin-gallery small").textContent, "Development preview")
  assert.equal(document.querySelector("#community").textContent, "Community")
  assert.equal(document.querySelector('#navigation a[href*="/docs/"]').href, root + "docs/?lang=en")
  assert.equal(document.querySelector('#download a[href*="/docs/"]').href, root + "docs/getting-started/?lang=en")
})

test("插件画廊展示日历、待办和工作区实图，标明开发分支预览", t => {
  const { document } = openSite(t)
  const gallery = document.querySelector("#ecosystem .plugin-gallery")
  const toolbar = document.querySelector(".gallery-area > .gallery-toolbar")
  assert.equal(toolbar.nextElementSibling, gallery)
  assert.equal(toolbar.querySelector("button").getAttribute("aria-controls"), gallery.id)
  const figures = gallery.querySelectorAll("figure")
  assert.equal(figures.length, 3)
  assert.equal(figures[2].querySelector("small").textContent, "开发分支预览")
  assert.equal(gallery.querySelector("details, [hidden], button"), null)
  for (const [i, [id, name]] of [["calendar", "日历"], ["todo", "待办"], ["workspace", "工作区"]].entries()) {
    const caption = figures[i].querySelector("figcaption")
    assert.equal(caption.querySelector("span").textContent, name)
    assert.equal(caption.querySelector("svg use").getAttribute("href"), "#i-" + id)
    const images = figures[i].querySelectorAll("img")
    assert.equal(images.length, 1)
    assert.equal(images[0].src, root + "plugins/" + id + ".webp")
    const mobile = figures[i].querySelector("source").getAttribute("srcset")
    assert.equal(mobile, "./plugins/" + id + "-mobile.webp")
    for (const path of [images[0].getAttribute("src"), mobile]) {
      const file = readFileSync(resolve(site, path))
      assert.equal(file.toString("ascii", 8, 12), "WEBP")
    }
  }
})

test("独立插件画廊与首页互通，切换语言后保留站点子路径和指南锚点", t => {
  const html = readFileSync(resolve(site, "gallery/index.html"), "utf8")
  for (const query of ["", "?lang=en"]) {
    const home = openSite(t, query).document
    const url = home.querySelector("#ecosystem .gallery-toolbar a").href
    assert.equal(url, root + "gallery/" + query)
    assert.equal(home.querySelector('#navigation a[href*="/gallery/"]').href, url)
    const { window } = new JSDOM(html, { url, runScripts: "outside-only" })
    t.after(() => window.close())
    const { document } = window
    window.eval(readFileSync(resolve(site, "site.js"), "utf8"))
    assert.equal(document.querySelector("#navigation a[aria-current=page]").href, url)
    assert.equal(document.querySelector('#navigation a[href$="#demo"]'), null)
    assert.equal(document.querySelector('main a[href$="#ecosystem"]'), null)
    assert.equal(document.querySelector('#navigation a[href$="#ecosystem"]').href, root + query + "#ecosystem")
    assert.equal(document.querySelector("header .pill").href, root + query + "#download")
    const title = query ? "Plugin Gallery" : "插件画廊"
    assert.equal(document.title, title + " · cc-stand")
    assert.equal(document.querySelector("h1").textContent, title)
    assert.equal(home.querySelector("#ecosystem .gallery-toolbar a").textContent, query ? "Browse plugin gallery" : "浏览插件画廊")
    assert.equal(home.querySelector('#navigation a[href*="/gallery/"]').textContent, title)
    assert.equal(document.querySelector("#navigation a[aria-current=page]").textContent, title)
    assert.equal(document.querySelector('#navigation a[href$="#community"]').href, root + query + "#community")
    assert.equal(home.querySelector("#footer-community").textContent, query ? "Community" : "社区")
    assert.equal(home.querySelector("#footer-help").textContent, query ? "Docs" : "文档")
    for (const doc of [home, document]) {
      assert.ok(doc.querySelector(".resources #theme + #language + .pill"))
      assert.deepEqual([...doc.querySelectorAll("#navigation a")].map(a => a.textContent),
        query ? ["Ecosystem", "Plugin Gallery", "Docs", "Community"] : ["生态", "插件画廊", "文档", "社区"])
    }
    const plugins = document.querySelectorAll(".plugins article")
    assert.equal(plugins.length, Number(home.querySelector("#plugin-label b").textContent))
    for (const plugin of plugins) {
      const guide = new URL(plugin.querySelector("a").href)
      if (plugin.id === "workspace") {
        assert.equal(guide.origin, "https://github.com")
        assert.match(guide.pathname, /^\/alibaba\/cc-stand\/blob\/[a-f0-9]{40}\/docs\/user-guide\/plugins\.md$/)
        assert.equal(decodeURIComponent(guide.hash), "#工作区插件")
        assert.equal(plugin.querySelector("h2").textContent, query ? "Workspace" : "工作区")
        assert.match(plugin.querySelector("p").textContent, query ? /Development preview/ : /开发分支预览/)
        assert.equal(plugin.querySelector("img").src, root + "plugins/workspace.webp")
      } else {
        assert.equal(guide.pathname + guide.search, "/cc-stand/docs/plugins/" + query)
      }
      assert.ok(guide.hash)
      assert.ok(plugin.querySelector(".permissions").textContent.trim())
      assert.ok(plugin.querySelector("img").src.startsWith(root + "plugins/"))
    }
  }
})

test("社区列出全部贡献者，头像不可用时保留署名和链接", async t => {
  const { document } = openSite(t)
  await new Promise(resolve => setImmediate(resolve))
  const people = document.querySelectorAll("#contributors .contributors a")
  assert.equal(people.length, 2)
  const [first, second] = people
  assert.equal(first.href, "https://github.com/Anna")
  first.querySelector("img").dispatchEvent(new document.defaultView.Event("error"))
  assert.equal(first.textContent, "A")
  assert.equal(second.textContent, "B")
  assert.equal(second.getAttribute("aria-label"), "Bao")
  assert.equal(second.href, repo + "/commit/example")
  assert.equal(document.querySelector("header .github").href, repo)
})

test("开页从 GitHub 读取 Star，跨页按日期绘图，优先于发布快照", async t => {
  const api = "https://api.github.com/repos/alibaba/cc-stand/stargazers/"
  const requests = []
  const github = (url, options) => {
    requests.push([url, options.cache])
    if (url === api + "count") return Response.json({ count: 7 })
    if (url === api + "history?per_page=30&page=1") {
      return Response.json([{ week: 1798329600, days: [0, 4, 0, 0, 0, 0, 0] }], {
        headers: { Link: '<https://api.github.com/repositories/1/stargazers/history?per_page=30&page=2>; rel="next"' },
      })
    }
    return Response.json([{ week: 1797724800, days: [0, 0, 0, 0, 0, 0, 3] }])
  }
  for (const snapshot of [{ stargazerCount: 1, starHistory: [] }, undefined]) {
    const { document } = openSite(t, "", snapshot, github)
    await new Promise(resolve => setImmediate(resolve))
    assert.equal(document.querySelector(".star-count").textContent, "7 Stars")
    assert.equal(document.querySelector(".history polyline").getAttribute("points"), "0,4 1,4 2,0")
    assert.deepEqual(Array.from(document.querySelectorAll(".star-ticks time"), tick => tick.dateTime),
      ["2026-12-26", "2026-12-27", "2026-12-28"])
    assert.deepEqual(requests.splice(0), ["count", "history?per_page=30&page=1", "history?per_page=30&page=2"]
      .map(path => [api + path, "no-cache"]))
  }
})

test("GitHub 限流或每日数字与总数不符时保留完整的发布快照", async t => {
  const starHistory = [{ date: "2026-12-02", count: 2 }, { date: "2026-12-04", count: 3 }]
  for (const history of [new Response(null, { status: 403 }), Response.json([{ week: 1798329600, days: [1, 2, 0, 0, 0, 0, 0] }])]) {
    const { document } = openSite(t, "", { stargazerCount: 5, starHistory },
      url => url.endsWith("/count") ? Response.json({ count: 6 }) : history)
    await new Promise(resolve => setImmediate(resolve))
    assert.equal(document.querySelector(".star-count").textContent, "5 Stars")
    assert.equal(document.querySelector(".history polyline").getAttribute("points"), "0,3 1,3 2,0")
  }
})

test("社区趋势图链接到 README 的 Star History，按日期累计，缺失日期持平", async t => {
  const starHistory = [{ date: "2026-12-02", count: 2 }, { date: "2026-12-04", count: 3 }]
  const readme = readFileSync(resolve(site, "../README.md"), "utf8").replaceAll("&amp;", "&")
  for (const query of ["", "?lang=en"]) {
    const { document } = openSite(t, query, { stargazerCount: 5, starHistory })
    await new Promise(resolve => setImmediate(resolve))
    const links = document.querySelectorAll('a[href*="star-history.com"]')
    assert.equal(links.length, 1)
    const link = links[0]
    assert.equal(link, document.querySelector("#contributors > :last-child"))
    assert.equal(link.href, "https://www.star-history.com/#alibaba/cc-stand&Date")
    assert.ok(readme.includes(link.href))
    assert.equal(link.querySelector(".star-heading").textContent, query ? "Star history" : "Star 趋势")
    assert.equal(link.querySelector(".history").hidden, false)
    assert.ok(link.classList.contains("inset-label"))
    assert.equal(link.querySelector("polyline").getAttribute("points"), "0,3 1,3 2,0")
    assert.equal(link.querySelector("polygon").getAttribute("points"), "0,5 0,3 1,3 2,0 2,5")
    assert.equal(link.querySelector(".history svg").getAttribute("viewBox"), "0 0 2 5")
    const dates = link.querySelector(".star-dates").textContent.replace(/\s/g, "")
    assert.equal(dates, query ? "Dec2–4,2026" : "2026年12月2日–4日")
    assert.deepEqual(Array.from(link.querySelectorAll("time"), time => time.dateTime), ["2026-12-02", "2026-12-03", "2026-12-04"])
    assert.equal(document.querySelector('a[href$="/stargazers"]'), null)
  }
})

test("Star 增长集中在前期时，标题移到图外以免遮挡曲线", async t => {
  const starHistory = [{ date: "2026-12-02", count: 4 }, { date: "2026-12-04", count: 1 }]
  const { document } = openSite(t, "", { stargazerCount: 5, starHistory })
  await new Promise(resolve => setImmediate(resolve))
  assert.equal(document.querySelector(".star-trend .history").hidden, false)
  assert.equal(document.querySelector(".star-trend").classList.contains("inset-label"), false)
})

test("Star 趋势按键逐日显示当天新增，空白日为零，失焦恢复日期区间", async t => {
  const starHistory = [{ date: "2026-12-02", count: 2 }, { date: "2026-12-04", count: 3 }]
  const { document } = openSite(t, "", { stargazerCount: 5, starHistory })
  await new Promise(resolve => setImmediate(resolve))
  const link = document.querySelector(".star-trend")
  const label = link.querySelector(".star-dates")
  const count = link.querySelector(".star-count")
  assert.equal(count.hidden, false)
  assert.equal(count.textContent, "5 Stars")
  const range = label.textContent
  const key = key => link.dispatchEvent(new document.defaultView.KeyboardEvent("keydown", { key, cancelable: true }))
  link.focus()
  key("ArrowLeft")
  assert.equal(label.textContent, "12月4日 · 当日 +3")
  key("ArrowLeft")
  assert.equal(label.textContent, "12月3日 · 当日 +0")
  assert.equal(count.textContent, "2 Stars")
  key("ArrowRight")
  assert.equal(label.textContent, "12月4日 · 当日 +3")
  assert.equal(key("Enter"), true)
  key("ArrowLeft")
  link.blur()
  assert.equal(count.textContent, "5 Stars")
  assert.equal(label.textContent, range)
})

test("不完整的每日记录不绘制趋势，保留原图入口", async t => {
  const { document } = openSite(t, "", { stargazerCount: 9, starHistory: [{ date: "2026-12-02", count: 3 }, { date: "2026-12-03", count: 4 }] })
  await new Promise(resolve => setImmediate(resolve))
  assert.equal(document.querySelector(".history").hidden, true)
  assert.equal(document.querySelector(".star-trend").hidden, false)
  assert.equal(document.querySelector(".star-count").textContent, "9 Stars")
})

test("社区导航定位到社区标题，保留文章锚点、原文和作者链接", t => {
  const { document } = openSite(t)
  const community = '#navigation a[href="#community"]'
  assert.equal(document.querySelector(community).textContent, "社区")
  assert.equal(openSite(t, "?lang=en").document.querySelector(community).textContent, "Community")
  assert.equal(document.querySelector("#contributors .posts h3").id, "blog")
  assert.equal(document.querySelectorAll("#contributors h2").length, 1)
  assert.equal(document.querySelector("#community").textContent, "社区")
  assert.deepEqual(Array.from(document.querySelectorAll("#contributors h3"), el => el.textContent), ["开发者文章", "贡献者"])
  const articles = document.querySelectorAll("#contributors article")
  assert.ok(articles.length)
  for (const article of articles) {
    const [post, author] = article.querySelectorAll("a")
    assert.ok(post.textContent.trim())
    assert.match(post.href, /^https:\/\//)
    assert.equal(author.href, "https://github.com/" + author.textContent.slice(1))
    assert.notEqual(post.href, author.href)
  }
})

test("首页下载入口定位到下载区，各平台架构与压缩包随本地发布数据一起更新", async t => {
  const tagName = "v4.1.2"
  const nodes = []
  const platforms = ["darwin", "windows", "linux"]
  for (const platform of platforms) {
    for (const arch of ["amd64", "arm64"]) {
      const asset = platform + "-" + arch
      const suffix = platform === "windows" ? ".zip" : ".tar.gz"
      const name = `cc-stand-${tagName}-${asset}${suffix}`
      nodes.push({ name, downloadUrl: `${repo}/releases/download/${tagName}/${name}` })
    }
  }
  const { document } = openSite(t, "", { stargazerCount: 123, latestRelease: { tagName, releaseAssets: { nodes } } })
  assert.equal(document.querySelector("#start-title").textContent, "下载")
  assert.equal(document.querySelector("#version").href, repo + "/releases/latest")
  const links = document.querySelectorAll("#download [data-asset]")
  assert.equal(links.length, 6)
  await new Promise(resolve => setImmediate(resolve))
  for (const selector of ["header .pill", ".intro .pill"]) {
    assert.equal(document.querySelector(selector).href, root + "#download")
  }
  assert.equal(document.querySelector('.intro a[href$="/stargazers"]'), null)
  assert.equal(document.querySelector('.platform-summary[href="#download"]').textContent,
    Array.from(document.querySelectorAll(".platforms strong"), el => el.textContent).join(" · "))
  assert.equal(document.querySelector("#version").textContent, tagName)
  assert.equal(document.querySelector("#stars"), null)
  assert.doesNotMatch(document.body.textContent, /GitHub (快照|snapshot)/)
  for (const link of links) {
    const asset = nodes.find(node => node.name.includes("-" + link.dataset.asset + "."))
    assert.equal(link.href, asset.downloadUrl)
  }
})

const installCommands = [
  "npx skills add alibaba/cc-stand --skill cc-stand",
  "npx cc-stand@4",
]
const desktopDownload = repo + "/releases/download/v4.0.0/cc-stand-4.0.0-macos-universal.dmg"

test("Skill、CLI 和 Desktop 与双语入门文档和 README 保持一致", t => {
  const { document } = openSite(t)
  const download = document.querySelector("#download")
  assert.deepEqual([...download.querySelectorAll("h3")].map(h => h.textContent.trim()), ["Skill", "CLI", "Desktop"])
  assert.equal(download.querySelector("#version").textContent, "v4.0.0")
  assert.ok(download.querySelector('a[href="https://skills.sh/alibaba/cc-stand/cc-stand"]'))
  assert.equal(download.querySelector("a[download]").href, desktopDownload)
  assert.ok(download.querySelector('a[href="' + desktopDownload + '.sha256"]'))
  assert.match(download.textContent, /未公证/)
  assert.equal(download.querySelectorAll("details [data-asset]").length, 6)
  for (const link of download.querySelectorAll("[data-asset]")) {
    assert.ok(link.href.startsWith(repo + "/releases/download/v4.0.0/cc-stand-v4.0.0-"))
  }
  for (const file of ["README.md", "README.en.md", "docs/user-guide/getting-started.md", "web/scripts/docs-en/getting-started.md"]) {
    const source = readFileSync(resolve(site, "..", file), "utf8")
    for (const entry of [...installCommands, desktopDownload]) {
      assert.ok(source.includes(entry), file + " 缺少 " + entry)
    }
    assert.doesNotMatch(source, /@alibaba\/cc-stand/)
    if (file.startsWith("README")) assert.match(source, /## Star History\s+<a [^]+<\/a>\s*$/)
  }
})

test("两个复制按钮分别复制本行命令并独立反馈，切换语言不改变命令", async t => {
  const { document } = openSite(t, "?lang=en")
  const copied = []
  Object.defineProperty(document.defaultView.navigator, "clipboard", { value: { writeText: async text => copied.push(text) } })
  const buttons = [...document.querySelectorAll("#download [data-copy]")]
  assert.equal(buttons.length, 2)
  for (const [index, button] of buttons.entries()) {
    assert.equal(button.textContent.trim(), "Copy")
    assert.equal(document.getElementById(button.getAttribute("aria-describedby")).textContent, installCommands[index])
    button.click()
    await new Promise(resolve => setImmediate(resolve))
    assert.equal(button.textContent.trim(), "Copied")
  }
  assert.deepEqual(copied, installCommands)
  document.querySelector('#language a[hreflang="zh-CN"]').click()
  assert.deepEqual([...document.querySelectorAll("#download code")].map(c => c.textContent), installCommands)
})

test("剪贴板不可用时只选中当前命令", t => {
  const { document } = openSite(t)
  for (const [index, button] of document.querySelectorAll("#download [data-copy]").entries()) {
    button.click()
    assert.equal(document.defaultView.getSelection().toString(), installCommands[index])
    assert.equal(button.textContent.trim(), "已选中")
  }
})

test("窄屏进入理念时保持播放器视口尺寸，正反向滚动均能切幕", t => {
  const { document } = openSite(t)
  const win = document.defaultView
  win.innerWidth = 390
  win.matchMedia = () => ({ matches: false, addEventListener() {} })
  win.ResizeObserver = class { observe() {} }
  const stage = document.querySelector(".story-stage")
  const box = document.querySelector(".player")
  stage.style.minHeight = "784px"
  Object.defineProperty(stage, "offsetHeight", { value: 784 })
  Object.defineProperty(box.parentElement, "clientWidth", { value: 358 })
  Object.defineProperty(box, "offsetHeight", { value: 430 })
  const steps = []
  box.querySelector("iframe").contentWindow.postMessage = msg => steps.push(msg.index)
  win.eval(readFileSync(resolve(site, "story.js"), "utf8"))
  for (const y of [40, 180, 275, 660, 2200, 400, 0]) {
    win.scrollY = y
    win.dispatchEvent(new win.Event("scroll"))
    assert.equal(box.style.width, "")
  }
  assert.deepEqual(steps, [0, 1, 5, 0, null])
})

test("从顶栏或首屏进入生态时只切换画面，不向播放器发出逐幕跳转指令", t => {
  const { document } = openSite(t)
  const win = document.defaultView
  const stage = document.querySelector(".story-stage")
  stage.style.minHeight = "800px"
  Object.defineProperty(stage, "offsetHeight", { value: 800 })
  win.matchMedia = () => ({ matches: false, addEventListener() {} })
  win.ResizeObserver = class { observe() {} }
  let transitions = 0
  document.startViewTransition = update => { transitions++; update() }
  const ecosystem = document.querySelector("#ecosystem")
  ecosystem.scrollIntoView = ({ behavior }) => {
    assert.equal(behavior, "instant")
    win.scrollY = stage.offsetHeight + parseFloat(document.querySelector("#demo").style.getPropertyValue("--distance"))
    win.dispatchEvent(new win.Event("scroll"))
  }
  const steps = []
  document.querySelector(".player iframe").contentWindow.postMessage = msg => steps.push(msg)
  win.eval(readFileSync(resolve(site, "story.js"), "utf8"))
  for (const selector of ['#navigation a[href="#ecosystem"]', '.story-start']) {
    win.scrollY = 0
    document.querySelector(selector).click()
    assert.equal(ecosystem.hasAttribute("tabindex"), false)
    assert.notEqual(document.activeElement, ecosystem)
    assert.equal(win.location.hash, "#ecosystem")
  }
  assert.equal(transitions, 2)
  assert.deepEqual(steps, [])
})

test("减少动态效果时可手动切换六个理念画面，沿用原播放器和当前语言的对应文档", t => {
  const { document, player } = openSite(t)
  const win = document.defaultView
  const frame = document.querySelector(".player iframe")
  const source = player().href
  const positions = []
  frame.contentWindow.postMessage = (message, origin) => {
    assert.equal(origin, win.location.origin)
    if (message.type === "demo-language") return
    assert.equal(message.type, "demo-concept")
    positions.push(message.index)
  }
  win.matchMedia = () => ({ matches: true, addEventListener() {} })
  win.ResizeObserver = class { observe() {} }
  win.scrollTo = document.querySelector("#demo").scrollIntoView = () => {}
  win.eval(readFileSync(resolve(site, "story.js"), "utf8"))
  const start = document.querySelector(".story-start")
  assert.equal(start.textContent.trim(), "探索生态")
  assert.equal(start.hash, "#ecosystem")
  document.querySelector(".story-enter").click()
  const chapters = document.querySelectorAll(".story-chapters button")
  assert.equal(chapters.length, 6)
  assert.ok(!frame.closest(".player").inert)
  chapters[1].click()
  assert.equal(document.querySelector(".story-chapters [aria-current]"), chapters[1])
  assert.equal(document.querySelector(".story-links a:not([hidden])").href, root + "help.html?doc=semantic-cc")
  chapters[5].click()
  assert.equal(document.querySelector(".story-chapters [aria-current]").textContent, "插件生态")
  for (const caption of document.querySelectorAll(".story-captions p")) {
    assert.doesNotMatch(caption.textContent, /。$/m)
    assert.doesNotMatch(caption.dataset.en, /\.$/m)
  }
  const caption = document.querySelector(".story-captions p:not([hidden])")
  assert.equal(caption.textContent, "Raw Context 之上，皆为 Context 应用")
  const ending = document.querySelector("#demo + p.story-ending")
  assert.equal(ending.textContent, "一千个人，一千个替身")
  const emphasis = () => [...ending.querySelectorAll("em")].map(el => el.textContent)
  assert.deepEqual(emphasis(), ["人", "替身"])
  assert.equal(ending.nextElementSibling.id, "ecosystem")
  document.querySelector('#language a[hreflang="en"]').click()
  assert.equal(caption.textContent, "Raw context gives rise to applications")
  assert.equal(ending.textContent, "A thousand people, a thousand Stands")
  assert.deepEqual(emphasis(), ["people", "Stands"])
  assert.equal(document.querySelector(".story-links a:not([hidden])").href, root + "help.html?doc=todo-event&lang=en")
  chapters[5].dispatchEvent(new win.KeyboardEvent("keydown", { key: "ArrowLeft" }))
  assert.equal(document.querySelector(".story-chapters [aria-current]").textContent, "Proactive & Always-On")
  const skip = document.querySelector(".story-skip")
  assert.equal(skip.textContent, "Explore the ecosystem")
  assert.equal(skip.href, start.href)
  const ecosystem = document.querySelector("#ecosystem")
  let scrolled = false
  ecosystem.scrollIntoView = options => { scrolled = options.behavior === "instant" }
  skip.click()
  assert.ok(scrolled)
  assert.notEqual(document.activeElement, ecosystem)
  assert.deepEqual(positions, [0, 1, 5, 4, null])
  assert.equal(document.querySelector(".player iframe"), frame)
  assert.equal(player().href, source)
})
