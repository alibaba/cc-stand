"use strict"

;(() => {
  const story = document.querySelector("#demo")
  if (!story || !window.ResizeObserver) return

  const stage = story.querySelector(".story-stage")
  const box = stage.querySelector(".player")
  const frame = box.querySelector("iframe")
  const enter = stage.querySelector(".story-enter")
  const guide = stage.querySelector(".story-guide")
  const controls = guide.querySelector(".story-controls")
  const nav = guide.querySelector("nav")
  const buttons = [...nav.children]
  const captions = guide.querySelector(".story-captions").children
  const links = guide.querySelector(".story-links").children
  const opening = stage.querySelectorAll(".intro, .demo-head, #demo-playlist, .story-actions")
  const manual = matchMedia("(max-height: 560px), (prefers-reduced-motion: reduce)")
  let current = null
  let origin, lead, stride, storyEnd, stacked, width, targetWidth, zoom, dx, dy
  let lastZoom = -1

  function sendFrame() {
    frame.contentWindow.postMessage({ type: "demo-concept", index: current }, location.origin)
  }

  function show(index) {
    if (index === current) return
    current = index
    const active = index !== null
    for (const el of opening) el.inert = active
    guide.inert = !active
    buttons.forEach((button, i) => {
      if (i === index) button.setAttribute("aria-current", "step")
      else button.removeAttribute("aria-current")
      captions[i].hidden = links[i].hidden = i !== index
    })
    sendFrame()
  }

  // 深链接或刷新后，等内嵌播放器就绪再恢复所在幕。幕内播放不会推进页面滚动。
  frame.addEventListener("load", () => {
    if (current !== null) sendFrame()
  })

  const clamp = n => Math.min(1, Math.max(0, n))
  function draw() {
    if (manual.matches || window.scrollY >= storyEnd) return
    const offset = window.scrollY - origin
    const t = clamp(offset / lead)
    const k = t * t * (3 - 2 * t)
    if (lastZoom !== k) {
      lastZoom = k
      stage.style.setProperty("--opening", clamp(1 - k * 3))
      stage.style.setProperty("--shift", -42 * k + "px")
      stage.style.setProperty("--guide", clamp((k - .55) / .45))
      const scale = 1 + (zoom - 1) * k
      // 窄屏只平移，避免每帧改变 iframe 的视口，触发内部应用重排。
      box.style.width = !stacked && k ? (width + (targetWidth - width) * k) / scale + "px" : ""
      box.style.transform = k ? `translate(${dx * k}px, ${dy * k}px) scale(${scale})` : ""
    }
    const position = Math.max(0, (offset - lead) / stride)
    show(k < .55 ? null : Math.min(buttons.length - 1, Math.floor(position)))
    if (current !== null) {
      const begin = current === 0 ? lead * .54 : lead + current * stride
      const end = lead + (current + 1) * stride
      nav.style.setProperty("--progress", clamp((offset - begin) / (end - begin)) * 100 + "%")
    }
  }

  function measure() {
    if (manual.matches) return
    const vh = parseFloat(getComputedStyle(stage).minHeight)
    // 窄屏先按实际行数给章节按钮留出空间，再量首屏需要自然滚出的高度。
    width = box.parentElement.clientWidth
    stacked = innerWidth <= 1000
    if (stacked) stage.style.setProperty("--theater-width", width + "px")
    const top = Math.max(86, Math.min(114, vh * .14))
    const bottom = controls.offsetHeight + 18
    const available = vh - top - bottom
    box.style.maxHeight = stacked ? available + "px" : ""
    const overhang = Math.max(0, stage.offsetHeight - vh)
    const h = stacked ? box.offsetHeight : Math.min(available, box.offsetHeight * 1.32)
    targetWidth = stacked ? width : Math.min(innerWidth * .8, 1160, Math.max(width, h * 2.02))
    const above = (vh - h + top - bottom) / 2
    zoom = h / box.offsetHeight
    dx = (stage.clientWidth - targetWidth) / 2 - box.offsetLeft
    dy = overhang + above - box.offsetTop
    origin = story.getBoundingClientRect().top + window.scrollY - document.querySelector("header").offsetHeight + overhang
    lead = vh * (stacked ? .35 : .56)
    stride = vh * .47
    storyEnd = origin + lead + stride * buttons.length + vh - 1
    stage.style.setProperty("--overhang", overhang + "px")
    stage.style.setProperty("--theater-width", targetWidth + "px")
    stage.style.setProperty("--theater-height", h + "px")
    stage.style.setProperty("--above", above + "px")
    story.style.setProperty("--distance", lead + stride * buttons.length + "px")
    lastZoom = -1
    draw()
  }

  function scrollToChapter(index) {
    window.scrollTo({ top: origin + lead + stride * (index + .35), behavior: "instant" })
    draw()
  }

  function go(index) {
    if (manual.matches) {
      show(index)
      story.scrollIntoView({ behavior: "instant" })
    } else scrollToChapter(index)
    buttons[index].focus({ preventScroll: true })
  }
  enter.onclick = () => go(0)
  // 锚点直接定位。只让新旧画面上下交替，不沿着演示时间线滚动。
  for (const link of document.querySelectorAll('header a[href^="#"], #demo a[href^="#"]')) {
    link.addEventListener("click", event => {
      if (event.defaultPrevented || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
      if (!manual.matches && window.scrollY >= storyEnd) return
      if (manual.matches && !stage.contains(link)) return
      const target = document.getElementById(link.hash.slice(1))
      function jump() {
        if (manual.matches) show(null)
        target.scrollIntoView({ behavior: "instant" })
      }
      if (manual.matches || !document.startViewTransition) return jump()
      event.preventDefault()
      document.startViewTransition(() => {
        // 同一锚点再次跳转时，Tab 也应从目标段落继续。
        location.assign(link.hash)
        jump()
      })
    })
  }
  document.querySelector('footer a[href="#demo"]').addEventListener("click", () => {
    if (manual.matches) show(null)
  })
  buttons.forEach((button, index) => {
    button.onclick = () => go(index)
    button.onkeydown = event => {
      if (event.key === "ArrowLeft" || event.key === "ArrowRight") {
        event.preventDefault()
        go(Math.max(0, Math.min(buttons.length - 1, index + (event.key === "ArrowLeft" ? -1 : 1))))
      }
    }
  })
  function translate() {
    nav.setAttribute("aria-label", document.documentElement.lang === "en" ? "Design principles" : "设计理念")
    measure()
  }
  // 横屏手机和“减少动态效果”模式用同一份剧本直接选章，不固定页面。
  function layout() {
    story.classList.toggle("ready", !manual.matches)
    if (manual.matches) {
      show(null)
      nav.style.removeProperty("--progress")
      box.style.width = box.style.maxHeight = box.style.transform = ""
    }
    translate()
  }
  enter.hidden = guide.hidden = false
  layout()
  document.addEventListener("site-language", translate)
  manual.addEventListener("change", layout)
  new ResizeObserver(measure).observe(stage)
  window.addEventListener("resize", measure)
  window.addEventListener("scroll", draw, { passive: true })
})()
