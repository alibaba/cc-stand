"use strict"

function setupShowcase() {
  const section = document.querySelector("#showcase")
  const wall = section.querySelector(".showcase-wall")
  const dialog = section.querySelector("dialog")
  const stage = dialog.querySelector(".showcase-stage")
  const preview = stage.querySelector("img")
  const wide = matchMedia("(min-width: 1100px) and (min-height: 760px)")
  const cases = [
    ["draft-approval", "草稿待审批"],
    ["agent-processing", "Agent 处理中"],
    ["runtime-events", "工具调用记录"],
    ["inspector-open", "订阅详情"],
    ["sent-success", "发送成功"],
    ["settings-overview", "设置与诊断"],
    ["action-plan-multiple", "多动作整组审批"],
    ["memory-panel", "Agent 记忆"],
    ["workspace-empty", "空工作台"],
    ["add-subscription", "添加订阅"],
    ["fullscreen-rule", "全屏规则编辑"],
    ["failed-retry", "失败与重试"],
  ]
  const imageURL = id => `./showcase/${id}-${document.documentElement.dataset.theme === "light" ? "light" : "dark"}.webp`
  const designURL = id => "./help.html?design=" + id
  let current = 0

  // 先显示已缓存的无损截图。大屏只为当前画面挂载一个只读演示，
  // 直接由浏览器渲染文字，在高像素密度屏幕上也能看清。
  function renderDetail() {
    stage.querySelector("iframe")?.remove()
    if (!dialog.open || !wide.matches) return
    const frame = document.createElement("iframe")
    frame.inert = true
    frame.tabIndex = -1
    frame.setAttribute("aria-hidden", "true")
    frame.title = preview.alt
    const params = new URLSearchParams({
      case: cases[current][0], preview: "1", theme: document.documentElement.dataset.theme || "dark",
    })
    frame.src = "./help.html?" + params
    stage.append(frame)
  }
  window.addEventListener("message", event => {
    if (event.origin !== location.origin || event.data?.type !== "cc-stand-preview-ready") return
    const frame = stage.querySelector("iframe")
    if (frame && event.source === frame.contentWindow && event.data.id === cases[current][0]) {
      frame.classList.add("ready")
    }
  })
  wide.addEventListener("change", renderDetail)
  dialog.addEventListener("close", () => stage.querySelector("iframe")?.remove())

  function show(index) {
    current = (index + cases.length) % cases.length
    const [id, title] = cases[current]
    preview.src = imageURL(id)
    preview.alt = title
    dialog.querySelector("strong").textContent = title
    dialog.querySelector("a").href = designURL(id)
    renderDetail()
  }

  // 每行第二组只负责衔接循环，读屏和 Tab 顺序中只保留一份。
  for (const start of [0, 6]) {
    const lane = document.createElement("div")
    lane.className = "showcase-lane"
    const strip = document.createElement("div")
    strip.className = "showcase-strip"
    cases.slice(start, start + 6).forEach(([id, title], i) => {
      const link = document.createElement("a")
      link.dataset.index = start + i
      link.dataset.title = title
      link.setAttribute("aria-label", title)
      link.href = designURL(id)
      const image = new Image(1440, 900)
      image.fetchPriority = "low"
      image.decoding = "async"
      image.alt = title
      image.src = imageURL(id)
      link.append(image)
      strip.append(link)
    })
    const repeat = strip.cloneNode(true)
    repeat.setAttribute("aria-hidden", "true")
    for (const link of repeat.children) link.tabIndex = -1
    lane.append(strip, repeat)
    wall.append(lane)
  }

  // The moving strips can enter the viewport together. Retry a dropped request once.
  wall.addEventListener("error", event => {
    const image = event.target
    if (!(image instanceof HTMLImageElement) || image.dataset.retried === image.src) return
    const src = image.src
    image.dataset.retried = src
    setTimeout(() => {
      if (image.src === src && !image.naturalWidth) image.src = src
    }, 200 + 60 * Number(image.parentElement.dataset.index))
  }, true)

  document.addEventListener("cc-stand-theme-change", () => {
    for (const link of wall.querySelectorAll("a")) {
      link.firstElementChild.src = imageURL(cases[link.dataset.index][0])
    }
    if (dialog.open) show(current)
  })

  wall.onclick = event => {
    const link = event.target.closest("a")
    if (!link || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || !dialog.showModal) return
    event.preventDefault()
    const pointerFocused = event.detail > 0 && document.activeElement === link
    dialog.showModal()
    show(Number(link.dataset.index))
    // Escape may restore :focus-visible after a pointer click. Keep the lane moving.
    if (pointerFocused) {
      link.classList.add("showcase-picked")
      link.addEventListener("blur", () => link.classList.remove("showcase-picked"), { once: true })
    }
  }
  dialog.querySelector("[data-close]").onclick = () => dialog.close()
  dialog.querySelector("[data-prev]").onclick = () => show(current - 1)
  dialog.querySelector("[data-next]").onclick = () => show(current + 1)
  dialog.onkeydown = event => {
    if (event.key === "ArrowLeft") show(current - 1)
    if (event.key === "ArrowRight") show(current + 1)
  }
  dialog.onclick = event => {
    if (event.target === dialog || event.target === stage || event.target === preview) dialog.close()
  }
}

setupShowcase()
