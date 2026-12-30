import test from "node:test"
import assert from "node:assert/strict"
import { readFileSync, readdirSync } from "node:fs"
import { resolve } from "node:path"

test("示例截图与帮助中心对应，深浅两版均为原始尺寸的无损 WebP", () => {
  const dir = resolve(import.meta.dirname, "../../site/showcase")
  const designs = readFileSync(resolve(import.meta.dirname, "../src/demo/design.ts"), "utf8")
  const files = readdirSync(dir).filter(file => file.endsWith(".webp"))
  for (const name of files) {
    const id = name.replace(/-(dark|light)\.webp$/, "")
    assert.ok(designs.includes(`id: "${id}"`), name)
    assert.ok(files.includes(id + "-light.webp") && files.includes(id + "-dark.webp"), name)
    const data = readFileSync(resolve(dir, name))
    assert.equal(data.toString("ascii", 8, 16), "WEBPVP8L", name)
    const dimensions = data.readUInt32LE(21)
    assert.equal((dimensions & 0x3fff) + 1, 1440, name)
    assert.equal(((dimensions >> 14) & 0x3fff) + 1, 900, name)
  }
})
