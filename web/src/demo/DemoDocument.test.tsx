import { cleanup, fireEvent, render, screen, within } from "@testing-library/react"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import docPages from "../../scripts/docs-pages.json"
import { DemoDocument } from "./DemoDocument"
import { demoScripts, routineReplyScript } from "./scripts"

const publicNpx = "npx --registry=https://registry.npmjs.org/ cc-stand@4"
const launchCommand = "npx cc-stand@4"
const skillCommand = "npx skills add alibaba/cc-stand --skill cc-stand"
const globalInstall = "npm install -g cc-stand@4 --registry=https://registry.npmjs.org/\ncc-stand"
const sourceBuild = [
  "git clone --branch v4.0.0 --single-branch https://github.com/alibaba/cc-stand.git",
  "cd cc-stand",
  "make build CC_STAND_SKIP_BUNDLED_DWS=1",
  "./cc-stand server --addr 127.0.0.1:8420 --open",
].join("\n")

function openDocs(url: string, guideId?: string) {
  history.replaceState(null, "", url)
  render(<DemoDocument script={routineReplyScript} guideId={guideId} />)
}

describe("交互演示文档", () => {
  beforeEach(() => {
    Object.defineProperty(HTMLElement.prototype, "scrollIntoView", { configurable: true, value: vi.fn() })
  })

  afterEach(() => {
    cleanup()
    localStorage.removeItem("cc-stand-theme")
    localStorage.removeItem("cc-stand-docs-theme")
    history.replaceState(null, "", "/")
    Reflect.deleteProperty(HTMLElement.prototype, "scrollIntoView")
  })

  it("在 Pages 子路径内返回官网，保留全部使用指南和文档入口", () => {
    openDocs("/cc-stand/help.html?doc=README")
    expect(screen.getByRole<HTMLAnchorElement>("link", { name: "cc-stand 官网首页" }).href).toBe(location.origin + "/cc-stand/")
    const siteNav = screen.getByRole("navigation", { name: "主导航" })
    const destinations = within(siteNav).getAllByRole<HTMLAnchorElement>("link")
    expect(destinations.map(link => link.textContent)).toEqual(["生态", "插件画廊", "文档", "社区"])
    expect(destinations.map(link => link.href)).toEqual(["#ecosystem", "gallery/", "docs/", "#community"]
      .map(path => location.origin + "/cc-stand/" + path))
    expect(within(siteNav).getByRole("link", { name: "文档" })).toHaveAttribute("aria-current", "page")
    expect(screen.getByRole<HTMLAnchorElement>("link", { name: "下载" }).href).toBe(location.origin + "/cc-stand/#download")
    const nav = within(screen.getByRole("navigation", { name: "文档目录" }))
    for (const scenario of demoScripts) {
      expect(nav.getByRole("link", { name: scenario.name })).toHaveAttribute("href", `?doc=${scenario.id}`)
    }
    const article = within(screen.getByRole("article"))
    expect(article.getByRole("link", { name: "体验交互演示" })).toHaveAttribute("href", "#交互演示")
    expect(article.getAllByRole("heading", { level: 2 }).map(el => el.textContent)).toEqual(["快速开始", "交互演示"])
    expect(article.getByRole("link", { name: "安装与首次使用" })).toHaveAttribute("href", "?doc=getting-started")
    expect(nav.getByRole("heading", { name: "文档" })).toBeInTheDocument()
    expect(document.querySelectorAll(".docs-scenarios a")).toHaveLength(demoScripts.length)
  })

  it.each(docPages.filter(page => page.group === "场景问答"))("场景问答 $slug 可以从文档目录直接打开", ({ slug, navTitle }) => {
    openDocs(`/cc-stand/help.html?doc=${slug}`)
    const article = within(screen.getByRole("article"))
    expect(article.getByRole("heading", { level: 1, name: navTitle })).toBeInTheDocument()
    expect(article.getAllByRole("heading", { level: 2 }).length).toBeGreaterThan(0)
    const nav = within(screen.getByRole("navigation", { name: "文档目录" }))
    expect(nav.getByRole("link", { name: navTitle })).toHaveAttribute("aria-current", "page")
  })

  it("界面预览沿用文档的视觉主题，保留状态播放入口", () => {
    openDocs("/help.html?design=all")
    const example = screen.getByRole<HTMLAnchorElement>("link", { name: /草稿待审批/ })
    const params = () => new URL(example.href).searchParams
    expect(params().get("case")).toBe("draft-approval")
    expect(params().get("theme")).toBe("light")
    fireEvent.click(screen.getByRole("button", { name: "切换为暗色" }))
    expect(params().get("theme")).toBe("dark")
  })

  it("官网切换主题时同步静态预览和搜索入口，不重载 iframe", () => {
    localStorage.setItem("cc-stand-docs-theme", "light")
    openDocs("/help.html?design=draft-approval")
    const preview = screen.getByTitle(/草稿待审批 · /) as HTMLIFrameElement
    const post = vi.spyOn(preview.contentWindow!, "postMessage")
    const initialURL = preview.src
    expect(new URL(initialURL).searchParams.get("theme")).toBe("light")
    const search = screen.getByRole("combobox", { name: "搜索文档" })
    fireEvent.change(search, { target: { value: "草稿待审批" } })
    const result = screen.getAllByRole<HTMLAnchorElement>("option").find(hit => hit.href.includes("case=draft-approval"))
    expect(result?.href).toContain("&theme=light")
    fireEvent(window, new StorageEvent("storage", { key: "cc-stand-theme", newValue: "dark" }))
    expect(post).not.toHaveBeenCalled()
    fireEvent(window, new StorageEvent("storage", { key: "cc-stand-docs-theme", newValue: "dark" }))
    expect(screen.getByRole("banner").parentElement?.dataset.docsTheme).toBe("dark")
    expect(result?.href).toContain("&theme=dark")
    expect(screen.getByTitle(/草稿待审批 · /)).toBe(preview)
    expect(preview.src).toBe(initialURL)
    expect(post).toHaveBeenCalledWith({ type: "cc-stand-demo-theme", theme: "dark" }, location.origin)
    fireEvent.load(preview)
    expect(post).toHaveBeenCalledTimes(2)
  })

  it("从独立文档进入搜索时自动聚焦，并能检索新增问题", () => {
    openDocs("/cc-stand/help.html?doc=README#search-input")
    const search = screen.getByRole("combobox", { name: "搜索文档" })
    expect(search).toHaveFocus()
    fireEvent.change(search, { target: { value: "指定群" } })
    expect(screen.getAllByRole("option").some(hit => hit.getAttribute("href")?.startsWith("?doc=group-mentions"))).toBe(true)
  })

  it("提供键盘搜索，并把结果指向实际章节", () => {
    openDocs("/help.html?doc=README")
    const search = screen.getByRole("combobox", { name: "搜索文档" })
    fireEvent.keyDown(document, { key: "k", ctrlKey: true })
    expect(search).toHaveFocus()
    fireEvent.change(search, { target: { value: "发送策略" } })
    const results = screen.getAllByRole("option")
    expect(results.some(item => item.getAttribute("href")?.startsWith("?doc=configuration&section="))).toBe(true)
    fireEvent.keyDown(search, { key: "ArrowDown" })
    expect(results[1]).toHaveAttribute("aria-selected", "true")
    fireEvent.keyDown(search, { key: "Escape" })
    expect(screen.queryByRole("listbox")).toBeNull()
    expect(search).not.toHaveFocus()
  })

  it("旧场景书签定位到交互演示，大纲只列出当前栏目", () => {
    openDocs("/help.html?doc=README#按场景学习")
    const heading = screen.getByRole("heading", { name: "交互演示" })
    expect(vi.mocked(heading.scrollIntoView).mock.contexts).toContain(heading)
    expect(heading).toHaveAttribute("id", "交互演示")
    const outline = within(screen.getByRole("navigation", { name: "本页大纲" }))
    expect(outline.getByRole("link", { name: "交互演示" })).toHaveAttribute("href", "#交互演示")
  })

  it("官网入门文章共用演示目录、移动导航和搜索，旧章节书签定位到添加对话", () => {
    openDocs("/cc-stand/docs/getting-started/#添加第一个订阅", "getting-started")
    const target = screen.getByRole("heading", { name: "添加第一个对话" })
    expect(vi.mocked(target.scrollIntoView).mock.contexts).toContain(target)
    expect(screen.getByRole("link", { name: "交互演示 · 从收到消息到批准回复" }))
      .toHaveAttribute("href", "../../help.html?doc=routine-reply#demo")
    const nav = within(screen.getByRole("navigation", { name: "文档目录" }))
    expect(nav.getByRole("link", { name: "文档总览" })).toHaveAttribute("href", "../../docs/")
    expect(nav.getByRole("link", { name: "对话交互卡片" })).toHaveAttribute("href", "../../docs/a2ui/")
    expect(nav.getByRole("link", { name: "配置指南" })).toHaveAttribute("href", "../../docs/configuration/")
    const menu = screen.getByRole("button", { name: "切换文档导航" })
    fireEvent.click(menu)
    expect(menu).toHaveAttribute("aria-expanded", "true")
    fireEvent.click(nav.getByRole("button", { name: "播放：第三类气泡" }))
    expect(screen.getByTitle("第三类气泡 · 交互演示")).toHaveAttribute("src", expect.stringContaining("../../help.html?player=steer-reply"))
    expect(menu).toHaveAttribute("aria-expanded", "false")
  })

  it("英文文章不丢失章节、语言和站点前缀", () => {
    openDocs("/cc-stand/docs/getting-started/?lang=en#添加第一个对话", "getting-started")
    expect(screen.getByText(skillCommand, { selector: "pre" })).toBeInTheDocument()
    expect(screen.getByText(launchCommand, { selector: "pre" })).toBeInTheDocument()
    expect(screen.getByText(publicNpx, { selector: "code" })).toBeInTheDocument()
    expect(screen.getByText(/^npm install -g/).textContent).toBe(globalInstall)
    expect(screen.getByRole("link", { name: "A2UI cards in chat" })).toHaveAttribute("href", "../../docs/a2ui/?lang=en")
    const target = screen.getByRole("heading", { name: "Add the first chat" })
    expect(target.id).toBe("添加第一个对话")
    expect(vi.mocked(target.scrollIntoView).mock.contexts).toContain(target)
    expect(decodeURI(screen.getByRole<HTMLAnchorElement>("link", { name: "中" }).href))
      .toBe(location.origin + "/cc-stand/docs/getting-started/#添加第一个对话")
    expect(screen.getByRole("link", { name: "Interactive demo · Review a reply" }))
      .toHaveAttribute("href", "../../help.html?doc=steer-reply&lang=en#demo")
    const search = screen.getByRole("combobox", { name: "Search docs" })
    fireEvent.change(search, { target: { value: "Add the first chat" } })
    expect(screen.getAllByRole("option").some(hit => hit.getAttribute("href")?.includes("docs/getting-started/?lang=en&section="))).toBe(true)
  })

  it.each(docPages.filter(page => page.demo))("在 $slug 中能打开关联演示", ({ slug, demo }) => {
    openDocs("/cc-stand/docs/" + slug + "/", slug)
    const link = document.getElementById(demo!.anchor)?.nextElementSibling
    expect(link).toHaveAttribute("href", "../../help.html?doc=" + demo!.example + "#demo")
    expect(demoScripts.some(item => item.id === demo!.example)).toBe(true)
  })

  it("从总览体验演示时将播放器居中，保留下方的分步指南", () => {
    openDocs("/help.html?doc=routine-reply#demo")
    const stage = screen.getByTitle(`${routineReplyScript.name} · 交互演示`).parentElement!
    const calls = vi.mocked(stage.scrollIntoView).mock
    expect(calls.calls[calls.contexts.indexOf(stage)]).toEqual([{ block: "center" }])
    expect(screen.getByRole("heading", { name: /草稿待审批/ })).toBeInTheDocument()
  })

  it("使用指南可直接定位到搜索结果中的步骤", () => {
    localStorage.setItem("cc-stand-docs-theme", "dark")
    openDocs("/help.html?doc=routine-reply#step-5")
    const heading = screen.getByRole("heading", { name: /草稿待审批/ })
    const step = heading.closest("li")
    expect(vi.mocked(heading.scrollIntoView).mock.contexts).toContain(step)
    expect(step).toHaveAttribute("id", "step-5")
    const player = screen.getByTitle(`${routineReplyScript.name} · 交互演示`) as HTMLIFrameElement
    const initialURL = player.src
    const post = vi.spyOn(player.contentWindow!, "postMessage")
    fireEvent.click(screen.getByRole("button", { name: "切换为亮色" }))
    expect(player.src).toBe(initialURL)
    expect(post).toHaveBeenCalledWith({ type: "cc-stand-demo-theme", theme: "light" }, location.origin)
    expect(localStorage.getItem("cc-stand-docs-theme")).toBe("light")
  })

  it.each(["README", "getting-started"])("%s 提供可复制的启动命令，切换阅读主题不修改工作台偏好", (id) => {
    localStorage.setItem("cc-stand-theme", "system")
    openDocs(`/help.html?doc=${id}`)
    expect(screen.getByRole("banner").parentElement?.dataset.docsTheme).toBe("light")
    fireEvent.click(screen.getByRole("button", { name: "切换为暗色" }))
    expect(screen.getByRole("banner").parentElement?.dataset.docsTheme).toBe("dark")
    expect(localStorage.getItem("cc-stand-theme")).toBe("system")
    const command = screen.getByText(launchCommand, { selector: "pre" })
    expect(command.closest(".docs-code")?.querySelector("button")).toHaveAccessibleName("复制内容")
    if (id === "getting-started") {
      const skill = screen.getByText(skillCommand, { selector: "pre" })
      expect(skill.closest(".docs-code")?.querySelector("button")).toHaveAccessibleName("复制内容")
      expect(screen.getByText(publicNpx, { selector: "code" })).toBeInTheDocument()
      expect(screen.getByText(/^git clone /).textContent).toBe(sourceBuild)
      expect(screen.getByText(/^npm install -g/).textContent).toBe(globalInstall)
    }
  })

  it.each(["zh-CN", "en"])("%s 钉钉排障指令沿用公网 npm 的 4.x 版本", lang => {
    openDocs(`/cc-stand/docs/dws-diagnostics/?lang=${lang}`, "dws-diagnostics")
    expect(screen.getByText(/^npx /, { selector: "pre" }).textContent)
      .toBe(`${publicNpx} doctor --json\n${publicNpx} dws status --json`)
  })

  it("从文档直接播放其他演示，退出后仍能阅读原文", () => {
    openDocs("/help/demo?doc=README")
    expect(screen.getByRole("link", { name: "工作台" })).toHaveAttribute("href", "/")
    fireEvent.click(screen.getByRole("button", { name: "切换为暗色" }))
    const script = demoScripts[1]
    fireEvent.click(screen.getByRole("button", { name: `播放：${script.name}` }))
    const player = screen.getByTitle(`${script.name} · 交互演示`) as HTMLIFrameElement
    expect(new URL(player.src).searchParams.get("player")).toBe(script.id)
    expect(new URL(player.src).searchParams.get("theme")).toBe("dark")
    const post = vi.spyOn(player.contentWindow!, "postMessage")
    fireEvent(window, new StorageEvent("storage", { key: null, newValue: null }))
    expect(post).toHaveBeenCalledWith({ type: "cc-stand-demo-theme", theme: "light" }, location.origin)
    fireEvent(window, new MessageEvent("message", { source: player.contentWindow, data: "demo-return" }))
    expect(screen.queryByTitle(`${script.name} · 交互演示`)).toBeNull()
    expect(location.search).toBe("?doc=README")
  })
})
