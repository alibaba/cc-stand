"use strict"

// 文档与官网共享阅读偏好。只通知演示窗口，不改工作台本身的主题。
function setupTheme(frame) {
  const key = "cc-stand-docs-theme"
  const root = document.documentElement
  const toggle = document.querySelector("#theme")
  const color = document.querySelector('meta[name="theme-color"]')
  function syncPlayer() {
    if (!frame.contentDocument || frame.contentDocument.URL === "about:blank") return
    frame.contentWindow.postMessage(
      { type: "cc-stand-demo-theme", theme: root.dataset.theme },
      location.protocol === "file:" ? "*" : location.origin,
    )
  }
  function apply(value) {
    const light = value === "light"
    root.dataset.theme = light ? "light" : "dark"
    const label = light ? "切换为暗色" : "切换为亮色"
    toggle.setAttribute("aria-label", label)
    toggle.title = label
    color.content = light ? "#ffffff" : "#0d0e10"
    document.dispatchEvent(new Event("cc-stand-theme-change"))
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
  frame.addEventListener("load", syncPlayer)
  read()
}

function setupPlayer() {
  const frame = document.querySelector(".player iframe")
  setupTheme(frame)
  const scenes = Array.from(document.querySelectorAll("[data-scene]"))
  const guide = document.querySelector("#steps")
  const intro = document.querySelector("#intro")
  const reduced = matchMedia("(prefers-reduced-motion: reduce)")
  let observer

  function select(scene) {
    for (const button of scenes) button.setAttribute("aria-pressed", String(button === scene))
    intro.textContent = scene.dataset.intro
    guide.href = "./help.html?doc=" + scene.dataset.scene
    frame.title = scene.textContent + " · 交互演示"
  }

  function start(scene) {
    observer?.disconnect()
    select(scene)
    const url = new URL(frame.dataset.src, location.href)
    url.searchParams.set("player", scene.dataset.scene)
    url.searchParams.set("theme", document.documentElement.dataset.theme)
    if (!reduced.matches) url.searchParams.set("autoplay", "1")
    // 不为每次切换场景增加一条页面后退记录。
    frame.contentWindow.location.replace(url.href)
  }

  // 导演台也能切换剧本，iframe 元素上的 src 不会反映其内部导航。
  frame.addEventListener("load", () => {
    const current = frame.contentDocument?.URL
    if (!current) return
    const params = new URL(current).searchParams
    const scene = scenes.find(button => button.dataset.scene === params.get("player"))
    if (scene) select(scene)
  })
  for (const scene of scenes) scene.onclick = () => start(scene)

  if ("IntersectionObserver" in window) {
    observer = new IntersectionObserver(([entry]) => {
      if (entry.intersectionRatio >= .3) start(scenes[0])
    }, { threshold: .3 })
    observer.observe(frame)
  } else start(scenes[0])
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

function setupInstall() {
  const install = document.querySelector("[data-install]")
  const tabs = Array.from(install.querySelectorAll('[role="tab"]'))
  const status = document.querySelector("#clipboard-status")
  let timer
  let revision = 0

  function clearFeedback() {
    clearTimeout(timer)
    status.textContent = ""
    for (const button of install.querySelectorAll(".copied")) {
      button.classList.remove("copied")
      button.textContent = "复制"
    }
  }

  function select(active) {
    revision++
    clearFeedback()
    for (const tab of tabs) {
      const selected = active === tab
      tab.tabIndex = selected ? 0 : -1
      tab.setAttribute("aria-selected", String(selected))
      document.getElementById(tab.getAttribute("aria-controls")).hidden = !selected
    }
    active.focus({ preventScroll: true })
  }

  tabs.forEach((tab, i) => {
    tab.onclick = () => select(tab)
    tab.onkeydown = event => {
      const next = {
        Home: 0, End: tabs.length - 1,
        ArrowLeft: (i + tabs.length - 1) % tabs.length,
        ArrowRight: (i + 1) % tabs.length,
      }[event.key]
      if (!Number.isInteger(next)) return
      event.preventDefault()
      select(tabs[next])
    }
  })

  for (const button of install.querySelectorAll("[data-copy]")) {
    button.onclick = async () => {
      const code = button.closest(".install-line").querySelector("code")
      const request = ++revision
      clearFeedback()
      try {
        await navigator.clipboard.writeText(code.textContent)
        if (request !== revision) return
        status.textContent = "已复制命令"
        button.classList.add("copied")
        button.textContent = "已复制"
      } catch {
        if (request !== revision) return
        const range = document.createRange()
        range.selectNodeContents(code)
        const selection = window.getSelection()
        selection.removeAllRanges()
        selection.addRange(range)
        status.textContent = "已选中命令，请手动复制"
      }
      timer = setTimeout(clearFeedback, 2000)
    }
  }
}

// 与 Pages 的公开贡献者清单保持一致。缺少头像或外部图片时仍然显示署名。
async function loadContributors() {
  const response = await fetch("./contributors.json", { cache: "no-cache" })
  if (!response.ok) return
  const users = await response.json()
  const grid = document.querySelector(".contributors")
  for (const user of users) {
    if (user.login === "chnshanerao" && !user.avatar_url) {
      user.html_url = "https://github.com/chnshanerao"
      user.avatar_url = "https://avatars.githubusercontent.com/u/202647078?v=4"
    }
    const link = document.createElement("a")
    link.title = user.login
    link.setAttribute("aria-label", user.login)
    link.href = user.html_url?.startsWith("https://github.com/")
      ? user.html_url : "https://github.com/alibaba/cc-stand/commits/main/"
    const initial = user.login[0].toUpperCase()
    if (user.avatar_url?.startsWith("https://avatars.githubusercontent.com/")) {
      const avatar = new Image(36, 36)
      avatar.alt = ""
      avatar.loading = "lazy"
      avatar.referrerPolicy = "no-referrer"
      avatar.onerror = () => { link.textContent = initial }
      const url = new URL(user.avatar_url)
      url.searchParams.set("s", "72")
      avatar.src = url
      link.append(avatar)
    } else link.textContent = initial
    grid.append(link)
  }
}

setupPlayer()
setupNavigation()
setupInstall()
for (const logo of document.querySelectorAll(".agents img")) {
  logo.onerror = () => logo.remove()
  if (logo.complete && !logo.naturalWidth) logo.remove()
}
loadContributors().catch(() => { /* 离线时保留 GitHub 和贡献指南入口。 */ })
