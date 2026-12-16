// Mirror a published release. Never derive the tag's bytes, commit, or date
// from the checkout that happens to contain the current site.
import assert from "node:assert/strict"
import { createHash } from "node:crypto"
import { copyFileSync, mkdirSync, readFileSync } from "node:fs"
import { join } from "node:path"

const [source, output, tag, base] = process.argv.slice(2)
assert.match(tag, /^v\d+\.\d+\.\d+$/, "Expected a stable release tag")
const manifest = JSON.parse(readFileSync(join(source, "latest.json"), "utf8"))
assert.equal(manifest.version, tag, "Release tag mismatch")
assert.match(manifest.commit, /^[0-9a-f]{7,40}$/i, "Invalid release commit")
assert.ok(Number.isFinite(Date.parse(manifest.pub_date)), "Invalid release date")

const launcher = `cc-stand-${tag.slice(1)}.tgz`
const names = [launcher, "checksums.txt"]
const url = name => `${base.replace(/\/$/, "")}/${tag}/${name}`
for (const os of ["linux", "darwin", "windows"]) {
  for (const arch of ["amd64", "arm64"]) {
    const platform = `${os}-${arch}`
    const name = `cc-stand-${tag}-${platform}.${os === "windows" ? "zip" : "tar.gz"}`
    names.push(name)
    assert.equal(manifest.downloads[platform], url(name), `Invalid link for ${platform}`)
  }
}

const sums = readFileSync(join(source, "checksums.txt"), "utf8").trim().split(/\r?\n/)
const files = new Map(manifest.files.map(file => [file.name, file]))
assert.equal(manifest.files.length, names.length, "Unexpected number of release files")
for (const name of names) {
  const file = files.get(name)
  assert.equal(file?.url, url(name), `Invalid release URL for ${name}`)
  if (name === "checksums.txt") continue
  const data = readFileSync(join(source, name))
  const digest = createHash("sha256").update(data).digest("hex")
  assert.equal(data.length, file.size, `Size mismatch for ${name}`)
  assert.equal(digest, file.sha256, `SHA256 mismatch for ${name}`)
  // v3.1.0 only recorded the launcher digest in latest.json.
  if (name !== launcher || tag !== "v3.1.0") {
    assert.ok(sums.includes(`${digest}  ${name}`), `Missing or invalid checksum for ${name}`)
  }
}

const dest = join(output, "releases", tag)
mkdirSync(dest, { recursive: true })
for (const name of names) copyFileSync(join(source, name), join(dest, name))
copyFileSync(join(source, "latest.json"), join(output, "latest.json"))
