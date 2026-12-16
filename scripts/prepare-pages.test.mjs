import assert from "node:assert/strict"
import { spawnSync } from "node:child_process"
import { createHash } from "node:crypto"
import { copyFileSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs"
import { tmpdir } from "node:os"
import { join } from "node:path"
import test from "node:test"

const base = "https://github.com/example/project/releases/download"

function fixture(t, tag = "v3.1.1") {
  const cwd = mkdtempSync(join(tmpdir(), "cc-stand-pages-"))
  t.after(() => rmSync(cwd, { recursive: true, force: true }))
  for (const dir of ["scripts", "web/scripts", "docs/user-guide", "site", "assets"]) {
    mkdirSync(join(cwd, dir), { recursive: true })
  }
  for (const script of ["build-public-pages.sh", "prepare-pages.mjs"]) {
    copyFileSync(join(import.meta.dirname, script), join(cwd, "scripts", script))
  }
  // No git checkout, npm package, web dependencies or local dist/ in this fixture.
  writeFileSync(join(cwd, "site/index.html"), "current homepage")
  writeFileSync(join(cwd, "docs/user-guide/README.md"), "current docs")
  writeFileSync(join(cwd, "web/scripts/render-docs.mjs"), `
    import { copyFileSync, mkdirSync } from "node:fs"
    import { dirname, join } from "node:path"
    const [output, flag] = process.argv.slice(2)
    copyFileSync("docs/user-guide/README.md", output)
    if (flag === "--pages") {
      const guide = join(dirname(output), "docs/getting-started")
      mkdirSync(guide, { recursive: true })
      copyFileSync(output, join(guide, "index.html"))
    }
  `)
  const src = name => join(cwd, "assets", name)
  const read = name => readFileSync(join(cwd, "public", name), "utf8")
  const manifest = { version: tag, commit: "1234abc", pub_date: "2026-11-11T00:00:00Z", notes: "old notes", downloads: {}, files: [] }
  const sums = []
  function add(name, data) {
    const url = `${base}/${tag}/${name}`
    writeFileSync(src(name), data)
    const sha256 = name === "checksums.txt" ? null : createHash("sha256").update(data).digest("hex")
    manifest.files.push({ name, url, size: data.length, sha256 })
    if (sha256 && !(tag === "v3.1.0" && name.endsWith(".tgz"))) sums.push(`${sha256}  ${name}\n`)
    return url
  }
  for (const platform of ["linux-amd64", "linux-arm64", "darwin-amd64", "darwin-arm64", "windows-amd64", "windows-arm64"]) {
    const ext = platform.startsWith("windows") ? "zip" : "tar.gz"
    manifest.downloads[platform] = add(`cc-stand-${tag}-${platform}.${ext}`, platform)
  }
  const launcher = `cc-stand-${tag.slice(1)}.tgz`
  add(launcher, "launcher")
  add("checksums.txt", sums.join(""))
  const render = () => {
    writeFileSync(src("latest.json"), JSON.stringify(manifest))
    return spawnSync("bash", ["scripts/build-public-pages.sh"], {
      cwd, encoding: "utf8",
      env: { ...process.env, GLOBAL_SITE_DIR: "site", PUBLISHED_RELEASE_DIR: "assets", RELEASE_TAG: tag,
        RELEASE_DOWNLOAD_BASE_URL: base, RELEASE_PAGES_OUT: "public" },
    })
  }
  return { manifest, src, read, render, launcher }
}

test("Pages keeps the current docs and the published release's exact bytes, commit and date", t => {
  const { manifest, read, render, launcher } = fixture(t)
  const result = render()
  assert.equal(result.status, 0, result.stderr)
  assert.equal(read("latest.json"), JSON.stringify(manifest))
  assert.deepEqual(JSON.parse(read("releases.json")), [manifest])
  assert.equal(read(`releases/v3.1.1/${launcher}`), "launcher")
  assert.equal(read("index.html"), "current homepage")
  assert.equal(read("docs.html"), "current docs")
  assert.equal(read("docs/getting-started/index.html"), "current docs")
  assert.ok(read("releases/index.html").includes(manifest.downloads["windows-arm64"]))
})

test("the first release still verifies its launcher against latest.json", t => {
  const { src, render, launcher } = fixture(t, "v3.1.0")
  const result = render()
  assert.equal(result.status, 0, result.stderr)
  writeFileSync(src(launcher), "modified")
  assert.match(render().stderr, /SHA256 mismatch/)
})

test("Pages rejects a mismatched release or a link to an unrelated asset", t => {
  const { manifest, render } = fixture(t)
  manifest.version = "v3.1.2"
  assert.match(render().stderr, /Release tag mismatch/)
  manifest.version = "v3.1.1"
  manifest.files[0].url = "https://example.org/other"
  assert.match(render().stderr, /Invalid release URL/)
})
