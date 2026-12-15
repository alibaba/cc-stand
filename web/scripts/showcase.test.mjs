import test from "node:test"
import assert from "node:assert/strict"
import { readFileSync, readdirSync } from "node:fs"
import { resolve } from "node:path"
import { JSDOM } from "jsdom"

const site = resolve(import.meta.dirname, "../../site")
const base = "https://example.org/cc-stand/"

function openGallery(t) {
  const { window } = new JSDOM(readFileSync(resolve(site, "index.html"), "utf8"), {
    url: base, runScripts: "outside-only",
  })
  t.after(() => window.close())
  const { document } = window
  const gallery = document.getElementById("showcase")
  const dialog = gallery.querySelector("dialog")
  window.matchMedia = () => ({ matches: true, addEventListener() {} })
  dialog.showModal = () => { dialog.open = true }
  dialog.close = () => { dialog.open = false; dialog.dispatchEvent(new window.Event("close")) }
  window.eval(readFileSync(resolve(site, "showcase.js"), "utf8"))
  return { window, document, gallery, dialog }
}

test("双排截图与帮助中心一致，循环副本不重复参与键盘导航", t => {
  const { gallery } = openGallery(t)
  const designs = readFileSync(resolve(import.meta.dirname, "../src/demo/design.ts"), "utf8")
  const files = []
  const lanes = gallery.querySelectorAll(".showcase-lane")
  assert.equal(lanes.length, 2)
  for (const lane of lanes) {
    const [original, repeat] = lane.children
    assert.equal(original.children.length, 6)
    assert.equal(repeat.getAttribute("aria-hidden"), "true")
    for (const link of original.children) {
      const id = new URL(link.href).searchParams.get("design")
      assert.equal(link.href, base + "help.html?design=" + id)
      assert.ok(designs.includes(`id: "${id}"`))
      assert.equal(link.querySelector("img").src, base + "showcase/" + id + "-dark.webp")
      files.push(id + "-light.webp", id + "-dark.webp")
    }
    assert.deepEqual([...repeat.children].map(a => a.href), [...original.children].map(a => a.href))
    assert.ok([...repeat.children].every(a => a.tabIndex === -1))
  }
  assert.deepEqual(files.sort(), readdirSync(resolve(site, "showcase")).filter(f => f.endsWith(".webp")).sort())
})

test("切换主题、放大预览与前后循环", t => {
  const { window, document, gallery, dialog } = openGallery(t)
  const wall = gallery.querySelector(".showcase-wall")
  wall.querySelector("img").click()
  assert.ok(dialog.open)
  const image = dialog.querySelector("img")
  assert.ok(image.src.endsWith("draft-approval-dark.webp"))
  dialog.dispatchEvent(new window.KeyboardEvent("keydown", { key: "ArrowLeft" }))
  assert.equal(dialog.querySelector("a").href, base + "help.html?design=failed-retry")
  document.documentElement.dataset.theme = "light"
  document.dispatchEvent(new window.Event("cc-stand-theme-change"))
  assert.ok([...wall.querySelectorAll("img")].every(img => img.src.endsWith("-light.webp")))
  assert.ok(image.src.endsWith("failed-retry-light.webp"))
  dialog.querySelector("[data-next]").click()
  assert.ok(image.src.endsWith("draft-approval-light.webp"))
  dialog.querySelector("[data-close]").click()
  assert.ok(!dialog.open)
})

test("鼠标点击后返回焦点不锁定滚动，再次键盘导航时恢复静态布局", t => {
  const { gallery, dialog, window } = openGallery(t)
  const link = gallery.querySelector(".showcase-wall a")
  link.focus()
  link.dispatchEvent(new window.MouseEvent("click", { detail: 1, bubbles: true, cancelable: true }))
  assert.ok(dialog.open)
  dialog.close()
  assert.ok(link.classList.contains("showcase-picked"))
  link.blur()
  link.focus()
  link.click()
  assert.ok(dialog.open)
  assert.ok(!link.classList.contains("showcase-picked"))
})

test("高分屏按需渲染当前界面，切换和关闭后释放旧窗口", t => {
  const { gallery, dialog } = openGallery(t)
  assert.equal(gallery.querySelector("iframe"), null)
  gallery.querySelector(".showcase-wall a").click()
  const first = dialog.querySelector("iframe")
  assert.equal(first.src, base + "help.html?case=draft-approval&preview=1&theme=dark")
  assert.equal(first.inert, true)
  dialog.querySelector("[data-next]").click()
  assert.equal(first.isConnected, false)
  assert.equal(dialog.querySelectorAll("iframe").length, 1)
  assert.equal(new URL(dialog.querySelector("iframe").src).searchParams.get("case"), "agent-processing")
  dialog.close()
  assert.equal(dialog.querySelector("iframe"), null)
})

test("截图墙的所有深浅主题资源都是原始尺寸的无损 WebP", () => {
  const dir = resolve(site, "showcase")
  for (const name of readdirSync(dir).filter(file => file.endsWith(".webp"))) {
    const data = readFileSync(resolve(dir, name))
    assert.equal(data.toString("ascii", 8, 16), "WEBPVP8L", name)
    const dimensions = data.readUInt32LE(21)
    assert.equal((dimensions & 0x3fff) + 1, 1440, name)
    assert.equal(((dimensions >> 14) & 0x3fff) + 1, 900, name)
  }
})

test("大图等当前同源演示完成操作后再显示，迟到的消息不会串图", t => {
  const { gallery, dialog, window } = openGallery(t)
  const ready = (source, id, origin = window.location.origin) => {
    window.dispatchEvent(new window.MessageEvent("message", {
      source, origin, data: { type: "cc-stand-preview-ready", id },
    }))
  }
  gallery.querySelector(".showcase-wall a").click()
  const previous = dialog.querySelector("iframe").contentWindow
  dialog.querySelector("[data-next]").click()
  const frame = dialog.querySelector("iframe")
  frame.dispatchEvent(new window.Event("load"))
  ready(previous, "agent-processing")
  ready(frame.contentWindow, "draft-approval")
  ready(frame.contentWindow, "agent-processing", "https://other.example")
  assert.equal(frame.classList.contains("ready"), false)
  ready(frame.contentWindow, "agent-processing")
  assert.equal(frame.classList.contains("ready"), true)
})
