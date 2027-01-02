"use strict"

{
  const list = document.getElementById("community-plugin-list")
  const empty = document.getElementById("community-plugin-empty")
  let currentPlugins = []

  function isEnglish() {
    return document.documentElement.lang === "en"
  }

  function safeURL(raw, prefixes) {
    if (typeof raw !== "string") return ""
    const trimmed = raw.trim()
    if (!prefixes.some(prefix => trimmed.startsWith(prefix))) return ""
    try {
      const parsed = new URL(trimmed)
      return parsed.protocol === "https:" ? parsed.href : ""
    } catch {
      return ""
    }
  }

  function riskLabel(risk, en) {
    if (risk === "external_write") return en ? "External write" : "外部写入"
    if (risk === "local_write") return en ? "Local write" : "本地写入"
    return en ? "Read" : "读取"
  }

  function el(tag, className, text) {
    const node = document.createElement(tag)
    if (className) node.className = className
    if (text !== undefined) node.textContent = text
    return node
  }

  function externalLink(href, label) {
    const a = el("a", "link", label)
    a.href = href
    a.rel = "external noopener noreferrer"
    return a
  }

  function renderPlugins() {
    if (!list || !empty) return
    const en = isEnglish()
    list.replaceChildren()
    if (!currentPlugins.length) {
      list.hidden = true
      empty.hidden = false
      return
    }
    empty.hidden = true
    list.hidden = false
    for (const plugin of currentPlugins) {
      const card = el("article", "community-card")
      card.dataset.pluginId = plugin.id

      const header = el("div", "community-card-head")
      const titleGroup = el("div", "community-card-title")
      const nameText = plugin.name || plugin.id
      titleGroup.append(el("h3", "", nameText))
      if (plugin.version) titleGroup.append(el("span", "community-version", `v${plugin.version}`))
      header.append(titleGroup)
      const stars = Number.isFinite(Number(plugin.stars)) ? Number(plugin.stars) : 0
      header.append(el("span", "community-stars", `★ ${stars}`))
      card.append(header)

      const previewURL = safeURL(plugin.preview_url, ["https://raw.githubusercontent.com/", "https://github.com/"])
      if (previewURL) {
        const img = document.createElement("img")
        img.className = "community-preview"
        img.src = previewURL
        img.alt = nameText
        img.loading = "lazy"
        img.referrerPolicy = "no-referrer"
        img.onerror = () => img.remove()
        card.append(img)
      }

      if (plugin.summary) card.append(el("p", "community-summary", plugin.summary))

      if (Array.isArray(plugin.permissions) && plugin.permissions.length) {
        const perms = el("ul", "community-perms")
        for (const perm of plugin.permissions) {
          const text = perm?.label ? `${riskLabel(perm.risk, en)} · ${perm.label}` : perm?.id || ""
          if (text) perms.append(el("li", "", text))
        }
        if (perms.childElementCount) card.append(perms)
      }

      const footer = el("div", "community-card-foot")
      const author = el("div", "community-author")
      const avatarURL = safeURL(plugin.author_avatar, ["https://github.com/", "https://avatars.githubusercontent.com/"])
      if (avatarURL) {
        const avatar = document.createElement("img")
        avatar.src = avatarURL
        avatar.alt = ""
        avatar.width = 24
        avatar.height = 24
        avatar.loading = "lazy"
        avatar.referrerPolicy = "no-referrer"
        avatar.onerror = () => avatar.remove()
        author.append(avatar)
      }
      if (plugin.author) author.append(el("span", "", plugin.author))
      footer.append(author)

      const links = el("div", "community-links")
      const repoURL = safeURL(plugin.repo_url, ["https://github.com/"])
      const recipeURL = safeURL(plugin.recipe_url, ["https://github.com/"])
      if (recipeURL) links.append(externalLink(recipeURL, en ? "RECIPE" : "使用说明"))
      if (repoURL) links.append(externalLink(repoURL, en ? "Source" : "源码"))
      footer.append(links)
      card.append(footer)

      list.append(card)
    }
  }

  document.addEventListener("site-language", renderPlugins)

  async function loadCommunityPlugins() {
    if (!list || !empty) return
    const response = await fetch("../plugin-gallery/index.json", { cache: "no-cache" })
    if (!response.ok) return
    const payload = await response.json()
    if (!payload || !Array.isArray(payload.plugins)) return
    currentPlugins = payload.plugins.filter(item => item && typeof item.id === "string" && item.name)
    renderPlugins()
  }

  loadCommunityPlugins().catch(() => { /* 离线或索引暂不可用时保留空态说明，不影响官方插件展示。 */ })
}
