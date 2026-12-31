import assert from "node:assert/strict"
import { readFileSync } from "node:fs"
import { test } from "node:test"
import { JSDOM } from "jsdom"

test("独立邀请页只尝试打开桌面端，不读取卡片、探测端口或把邀请传给下载地址", t => {
  const url = "https://forms.example.org/cc-stand/a2ui/#" + "A".repeat(32)
  const { window } = new JSDOM(readFileSync(new URL("../public/a2ui.html", import.meta.url), "utf8"), {
    url, runScripts: "dangerously",
  })
  t.after(() => window.close())
  const { document } = window
  assert.equal(document.querySelector("meta[http-equiv='Content-Security-Policy']").content.includes("connect-src 'none'"), true)
  assert.equal(document.querySelector("form,input,iframe,script[src]"), null)
  assert.equal(document.querySelector("#join").href, "cc-stand://a2ui/join#" + encodeURIComponent(url))
  assert.equal(document.querySelector("a[target]").href, "https://github.com/alibaba/cc-stand/releases/latest")
  assert.equal(document.querySelector("meta[name=referrer]").content, "no-referrer")
  window.location.hash = "#bad"
  window.dispatchEvent(new window.HashChangeEvent("hashchange"))
  assert.equal(document.querySelector("#invite").hidden, true)
  assert.equal(document.querySelector("#join").hasAttribute("href"), false)
})
