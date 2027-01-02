"use strict"

let en = new URLSearchParams(location.search).get("lang") === "en"
const language = document.querySelector("#language")
const siteLinks = [...document.querySelectorAll('a[href^="./docs/"], a[href^="./help.html?doc="], a[href^="./gallery/"], a[href^="../"], a.brand')]
  .filter(link => !link.closest("#reader"))
const tagline = document.querySelector("#tagline")
const ogDescription = document.querySelector('meta[property="og:description"]')
const originalDescription = ogDescription?.content

function updateLanguageLinks() {
  for (const link of language.querySelectorAll("a")) {
    const url = new URL(location.href)
    if (link.hreflang === "en") url.searchParams.set("lang", "en")
    else url.searchParams.delete("lang")
    link.href = url.href
    if (link.hreflang === document.documentElement.lang) link.setAttribute("aria-current", "page")
    else link.removeAttribute("aria-current")
  }
}

function renderLanguage() {
  document.documentElement.lang = en ? "en" : "zh-CN"
  for (const el of document.querySelectorAll("[data-en]")) {
    const prop = el.tagName === "META" ? "content" : "textContent"
    el.dataset.zh ??= el[prop]
    el[prop] = en ? el.dataset.en : el.dataset.zh
  }
  for (const img of document.querySelectorAll("[data-alt-en]")) {
    img.dataset.altZh ??= img.alt
    img.alt = en ? img.dataset.altEn : img.dataset.altZh
  }
  if (tagline) {
    document.querySelector('meta[property="og:locale"]').content = en ? "en_US" : "zh_CN"
    document.querySelector('meta[property="og:title"]').content = document.title
    ogDescription.content = en ? tagline.textContent + " Try the interactive demo." : originalDescription
  }
  language.setAttribute("aria-label", en ? "Language" : "语言")
  document.querySelector(".toggle").setAttribute("aria-label", en ? "Menu" : "切换导航")
  document.querySelector("#navigation").setAttribute("aria-label", en ? "Main navigation" : "主导航")
  for (const link of siteLinks) {
    const url = new URL(link.href)
    if (en) url.searchParams.set("lang", "en")
    else url.searchParams.delete("lang")
    link.href = url.href
  }
  updateLanguageLinks()
  document.dispatchEvent(new Event("site-language"))
}

if (en) renderLanguage()
else updateLanguageLinks()
window.addEventListener("hashchange", updateLanguageLinks)
language.addEventListener("click", event => {
  const link = event.target.closest("a[hreflang]")
  if (!link || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
  event.preventDefault()
  if (link.hreflang === document.documentElement.lang) return

  // 保持屏幕上方正在阅读的章节，不重新加载演示，也不重新定位到旧 URL 锚点。
  const top = document.querySelector("header").getBoundingClientRect().bottom
  const section = [...document.querySelectorAll("main :is(section,article,h2,h3)[id]")]
    .findLast(el => el.getBoundingClientRect().top <= top + 24)
  const before = section?.getBoundingClientRect().top
  en = link.hreflang === "en"
  history.replaceState(history.state, "", link.href)
  renderLanguage()
  const after = section && document.getElementById(section.id)?.getBoundingClientRect().top
  if (after != null && after !== before) window.scrollBy({ top: after - before, behavior: "instant" })
})

// 文档与官网共享阅读偏好。只通知演示窗口，不改工作台本身的主题。
function setupTheme(frame) {
  const key = "cc-stand-docs-theme"
  const root = document.documentElement
  const toggle = document.querySelector("#theme")
  const color = document.querySelector('meta[name="theme-color"]')
  function syncPlayer() {
    if (!frame?.contentDocument || frame.contentDocument.URL === "about:blank") return
    frame.contentWindow.postMessage(
      { type: "cc-stand-demo-theme", theme: root.dataset.theme },
      location.protocol === "file:" ? "*" : location.origin,
    )
  }
  function updateLabel() {
    const light = root.dataset.theme === "light"
    const label = en ? (light ? "Dark mode" : "Light mode") : (light ? "切换为暗色" : "切换为亮色")
    toggle.setAttribute("aria-label", label)
    toggle.title = label
  }
  document.addEventListener("site-language", updateLabel)
  function apply(value) {
    root.dataset.theme = value === "dark" ? "dark" : "light"
    updateLabel()
    color.content = getComputedStyle(root).getPropertyValue("--bg").trim()
    syncPlayer()
  }
  function read() {
    try { apply(localStorage.getItem(key)) } catch { apply(root.dataset.theme) }
  }
  toggle.onclick = () => {
    apply(root.dataset.theme === "light" ? "dark" : "light")
    try { localStorage.setItem(key, root.dataset.theme) } catch { /* 当前标签页仍可使用。 */ }
  }
  window.addEventListener("storage", event => {
    if (event.key === key || event.key === null) read()
  })
  window.addEventListener("pageshow", event => { if (event.persisted) read() })
  frame?.addEventListener("load", syncPlayer)
  read()
}

function setupPlayer(frame) {
  const guide = document.querySelector("#steps")
  const playlist = document.querySelector("#demo-playlist")
  function updateLabels() {
    frame.title = en ? "cc-stand 4.0 demo" : "cc-stand 4.0 产品演示"
    playlist.setAttribute("aria-label", en ? "Scenes" : "演示场景")
  }
  updateLabels()
  document.addEventListener("site-language", () => {
    updateLabels()
    frame.contentWindow.postMessage({ type: "demo-language", en }, location.origin)
  })
  // 剧本、选中状态和播放行为由原生播放器提供。切换时保留按钮和键盘焦点。
  window.addEventListener("message", event => {
    if (event.source !== frame.contentWindow || event.origin !== location.origin || event.data?.type !== "demo-playlist") return
    const { scenes, current } = event.data
    if (!playlist.childElementCount) {
      for (const { id, label, labelEn } of scenes) {
        const button = document.createElement("button")
        button.type = "button"
        button.value = id
        button.dataset.zh = label
        button.dataset.en = labelEn
        button.textContent = en ? labelEn : label
        button.onclick = () => frame.contentWindow.postMessage({ type: "demo-scene", id }, location.origin)
        playlist.append(button)
      }
    }
    for (const button of playlist.children) {
      if (button.value === current) button.setAttribute("aria-current", "true")
      else button.removeAttribute("aria-current")
    }
    guide.href = "./help.html?doc=" + encodeURIComponent(current) + (en ? "&lang=en" : "")
  })
  const url = new URL(frame.dataset.src, location.href)
  if (en) url.searchParams.set("lang", "en")
  url.searchParams.set("theme", document.documentElement.dataset.theme)
  frame.contentWindow.location.replace(url.href)
}

function setupNavigation() {
  const toggle = document.querySelector(".toggle")
  const menu = document.querySelector("#navigation")
  function expand(open) {
    menu.classList.toggle("open", open)
    toggle.setAttribute("aria-expanded", String(open))
  }
  toggle.onclick = () => expand(!menu.classList.contains("open"))
  document.addEventListener("click", e => {
    if (!toggle.contains(e.target)) expand(false)
  })
  document.addEventListener("keydown", e => {
    if (e.key === "Escape" && menu.classList.contains("open")) {
      expand(false)
      toggle.focus()
    }
  })
}

const player = document.querySelector(".player iframe")
setupTheme(player)
if (player) setupPlayer(player)
setupNavigation()

for (const logo of document.querySelectorAll(".integrations img")) {
  const showInitial = () => {
    const initial = document.createElement("span")
    initial.className = "agent-initial"
    initial.setAttribute("aria-hidden", "true")
    initial.textContent = logo.parentElement.textContent.trim()[0]
    logo.replaceWith(initial)
  }
  if (logo.complete) {
    if (!logo.naturalWidth) showInitial()
  } else {
    logo.addEventListener("error", showInitial, { once: true })
  }
}

for (const copy of document.querySelectorAll(".install-line [data-copy]")) {
  const command = copy.closest(".install-line").querySelector("code")
  const label = copy.querySelector("span")
  let reset
  copy.addEventListener("click", async () => {
    clearTimeout(reset)
    try {
      await navigator.clipboard.writeText(command.textContent)
      label.textContent = en ? "Copied" : "已复制"
    } catch {
      window.getSelection().selectAllChildren(command)
      label.textContent = en ? "Selected" : "已选中"
    }
    reset = setTimeout(() => { label.textContent = en ? "Copy" : "复制" }, 2000)
  })
}

function starDates(start, end) {
  if (en) {
    return new Intl.DateTimeFormat("en-US", { year: "numeric", month: "short", day: "numeric", timeZone: "UTC" })
      .formatRange(new Date(start), new Date(end))
  }
  const [year, month, day] = start.split("-").map(Number)
  const [lastYear, lastMonth, lastDay] = end.split("-").map(Number)
  const yearPart = lastYear === year ? "" : lastYear + "年"
  const monthPart = !yearPart && lastMonth === month ? "" : lastMonth + "月"
  return `${year}年${month}月${day}日 – ${yearPart}${monthPart}${lastDay}日`
}

function showStarHistory(days, total) {
  const link = document.querySelector(".star-trend")
  if (!Number.isInteger(total) || total < 0) return
  const count = link.querySelector(".star-count strong")
  const format = new Intl.NumberFormat(en ? "en-US" : "zh-CN")
  count.textContent = format.format(total)
  count.parentElement.hidden = false
  if (!total || !days?.length || days.reduce((sum, day) => sum + day.count, 0) !== total) return
  const graph = link.querySelector(".history")
  const plot = graph.querySelector(".star-plot")
  const start = days[0].date
  const end = days.at(-1).date
  if (start === end) return
  const counts = new Map(days.map(day => [Date.parse(day.date), day.count]))
  const series = []
  let stars = 0
  for (let date = Date.parse(start); date <= Date.parse(end); date += 86400000) {
    const added = counts.get(date) ?? 0
    stars += added
    series.push({ date, added, stars })
  }
  const last = series.length - 1
  // 累计曲线的前三分之一都在下半区时，左上角才留得下标题和日期。
  link.classList.toggle("inset-label", series[Math.ceil(last / 3)].stars <= total / 2)
  const line = series.map((day, i) => i + "," + (total - day.stars)).join(" ")
  graph.querySelector("svg").setAttribute("viewBox", `0 0 ${last} ${total}`)
  graph.querySelector("polyline").setAttribute("points", line)
  graph.querySelector("polygon").setAttribute("points", `0,${total} ${line} ${last},${total}`)
  const dates = link.querySelector(".star-dates")
  let shortDate
  const ticks = graph.querySelector(".star-ticks")
  const intervals = Math.min(4, last)
  for (let i = 0; i <= intervals; i++) {
    const index = Math.round(last * i / intervals)
    const tick = document.createElement("time")
    tick.dateTime = new Date(series[index].date).toISOString().slice(0, 10)
    tick.style.left = index / last * 100 + "%"
    ticks.append(tick)
  }
  dates.hidden = false
  graph.hidden = false

  link.setAttribute("aria-keyshortcuts", "ArrowLeft ArrowRight")
  function updateDates() {
    shortDate = new Intl.DateTimeFormat(en ? "en-US" : "zh-CN", { month: "short", day: "numeric", timeZone: "UTC" })
    for (const tick of ticks.children) tick.textContent = shortDate.format(Date.parse(tick.dateTime))
    dates.textContent = starDates(start, end)
    link.setAttribute("aria-description", en
      ? "Star history by day, as reported by GitHub. Use the left and right arrow keys to explore each day."
      : "按 GitHub 提供的日期统计星标。用左右方向键逐日查看。")
  }
  updateDates()
  document.addEventListener("site-language", updateDates)
  let selected = null
  function inspect(index) {
    if (selected === index) return
    selected = index
    const day = series[index ?? last]
    count.textContent = format.format(day.stars)
    plot.classList.toggle("inspecting", index !== null)
    plot.style.setProperty("--day", (index ?? last) / last * 100 + "%")
    plot.style.setProperty("--level", (1 - day.stars / total) * 100 + "%")
    dates.textContent = index === null ? starDates(start, end) : shortDate.format(day.date) + (en ? " · +" + day.added + " that day" : " · 当日 +" + day.added)
  }
  plot.addEventListener("pointermove", event => {
    if (event.pointerType !== "mouse") return
    const box = plot.getBoundingClientRect()
    const x = Math.max(0, Math.min(1, (event.clientX - box.left) / box.width))
    inspect(Math.round(x * last))
  })
  plot.addEventListener("pointerleave", () => inspect(null))
  link.addEventListener("blur", () => inspect(null))
  link.addEventListener("keydown", event => {
    if (event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) return
    if (event.key === "ArrowLeft") inspect(Math.max(0, (selected ?? last + 1) - 1))
    else if (event.key === "ArrowRight") inspect(Math.min(last, (selected ?? -1) + 1))
    else return
    event.preventDefault()
  })
}

// GitHub 按周倒序返回，周内从星期日开始。只取汇总，不请求用户明细。
async function liveStars() {
  const signal = AbortSignal.timeout(5000)
  async function request(path) {
    const response = await fetch("https://api.github.com/repos/alibaba/cc-stand/stargazers/" + path, {
      cache: "no-cache", signal,
    })
    if (!response.ok) throw new Error("GitHub " + response.status)
    return response
  }
  async function history() {
    const days = []
    for (let page = 1; ; page++) {
      const response = await request("history?per_page=30&page=" + page)
      for (const { week, days: counts } of await response.json()) {
        counts.forEach((count, i) => {
          if (!count) return
          const date = new Date((week + i * 86400) * 1000).toISOString().slice(0, 10)
          days.push({ date, count })
        })
      }
      if (!response.headers.get("Link")?.includes('rel="next"')) break
    }
    return days.sort((a, b) => a.date.localeCompare(b.date))
  }
  const [total, days] = await Promise.all([request("count").then(r => r.json()), history()])
  if (days.reduce((sum, day) => sum + day.count, 0) !== total.count) throw new Error("Incomplete star history")
  return { stargazerCount: total.count, starHistory: days }
}

function showRelease(release) {
  if (!release) return
  const links = Array.from(document.querySelectorAll("[data-asset]"))
  const assets = links.map(link => release.releaseAssets.nodes.find(asset =>
    asset.name === "cc-stand-" + release.tagName + "-" + link.dataset.asset +
      (link.dataset.asset.startsWith("windows") ? ".zip" : ".tar.gz")))
  if (!assets.every(Boolean)) return
  links.forEach((link, index) => { link.href = assets[index].downloadUrl })
  document.querySelector("#version").textContent = release.tagName
}

if (document.querySelector("#version")) {
  const snapshot = fetch("./repository.json").then(response => response.json()).catch(() => null)
  snapshot.then(data => showRelease(data?.latestRelease))
  liveStars().catch(() => snapshot).then(data => {
    if (data) showStarHistory(data.starHistory, data.stargazerCount)
  })
}
