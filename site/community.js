"use strict"

{
  const repo = "https://github.com/alibaba/cc-stand"
  const gallery = document.getElementById("plugin-gallery")
  const controls = document.querySelector(".gallery-controls")
  const [previous, next] = controls.querySelectorAll("button")
  function updateLabels() {
    const en = document.documentElement.lang === "en"
    previous.setAttribute("aria-label", en ? "Previous plugin" : "上一个插件")
    next.setAttribute("aria-label", en ? "Next plugin" : "下一个插件")
  }
  document.addEventListener("site-language", updateLabels)

  function syncGallery() {
    const end = gallery.scrollWidth - gallery.clientWidth
    controls.hidden = end <= 1
    gallery.tabIndex = controls.hidden ? -1 : 0
    previous.disabled = gallery.scrollLeft < 1
    next.disabled = gallery.scrollLeft >= end - 1
  }
  function moveGallery(direction) {
    const [first, second] = gallery.children
    gallery.scrollBy({ left: direction * (second.offsetLeft - first.offsetLeft) })
  }
  previous.onclick = () => moveGallery(-1)
  next.onclick = () => moveGallery(1)
  gallery.onkeydown = event => {
    if (controls.hidden || !["ArrowLeft", "ArrowRight"].includes(event.key)) return
    event.preventDefault()
    moveGallery(event.key === "ArrowRight" ? 1 : -1)
  }
  gallery.addEventListener("scroll", syncGallery)
  window.addEventListener("resize", syncGallery)
  syncGallery()

  const community = document.getElementById("contributors")
  // Pages 提供含共同署名的贡献者列表。头像不可用时仍显示署名。
  async function loadContributors() {
    const response = await fetch("./contributors.json", { cache: "no-cache" })
    if (!response.ok) return
    const users = await response.json()
    const grid = community.querySelector(".contributors")
    for (const user of users) {
      if (user.login === "chnshanerao" && !user.avatar_url) {
        user.html_url = "https://github.com/chnshanerao"
        user.avatar_url = "https://avatars.githubusercontent.com/u/202647078?v=4"
      }
      const link = document.createElement("a")
      link.title = user.login
      link.setAttribute("aria-label", user.login)
      link.href = user.html_url?.startsWith("https://github.com/") ? user.html_url : repo + "/commits/main/"
      link.textContent = user.login[0].toUpperCase()
      if (user.avatar_url?.startsWith("https://avatars.githubusercontent.com/")) {
        const avatar = new Image(48, 48)
        avatar.alt = ""
        avatar.hidden = true
        avatar.referrerPolicy = "no-referrer"
        avatar.onload = () => {
          avatar.hidden = false
          link.replaceChildren(avatar)
        }
        avatar.onerror = () => avatar.remove()
        const url = new URL(user.avatar_url)
        url.searchParams.set("s", "96")
        avatar.src = url
        link.append(avatar)
      }
      grid.append(link)
    }
  }
  loadContributors().catch(() => { /* 离线时保留贡献指南和 Star History 入口。 */ })
}
