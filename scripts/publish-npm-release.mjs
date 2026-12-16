// Publish the verified release tarball unchanged. Never rebuild from a checkout.
import assert from "node:assert/strict"
import { execFileSync } from "node:child_process"
import { createHash } from "node:crypto"
import { readFileSync } from "node:fs"
import { resolve } from "node:path"
import { setTimeout } from "node:timers/promises"

const registry = "https://registry.npmjs.org/"
const stable = /^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)$/

function publish(args) {
  assert.ok(process.env.ACTIONS_ID_TOKEN_REQUEST_URL && process.env.ACTIONS_ID_TOKEN_REQUEST_TOKEN,
    "Publishing requires GitHub Actions OIDC")
  execFileSync("npm", args, { stdio: "inherit" })
}

export async function publishRelease(tag, directory, { request = fetch, run = publish, wait = setTimeout } = {}) {
  assert.ok(tag?.startsWith("v") && stable.test(tag.slice(1)), "Expected a stable vX.Y.Z tag")
  const version = tag.slice(1)
  const file = resolve(directory, `cc-stand-${version}.tgz`)
  const pkg = JSON.parse(execFileSync("tar", ["-xOzf", file, "package/package.json"], { encoding: "utf8" }))
  assert.equal(pkg.name, "cc-stand", "Unexpected npm package")
  assert.equal(pkg.version, version, "Release version mismatch")
  assert.match(pkg.repository?.url, /^(?:git\+)?https:\/\/github\.com\/alibaba\/cc-stand(?:\.git)?$/,
    "Unexpected provenance repository")
  assert.ok(!pkg.publishConfig?.tag && !pkg.publishConfig?.registry, "Unexpected publish destination")
  const integrity = "sha512-" + createHash("sha512").update(readFileSync(file)).digest("base64")

  async function lookup(ref) {
    const url = `${registry}cc-stand/${ref}`
    const response = await request(url, { redirect: "error", signal: AbortSignal.timeout(15_000) })
    if (response.status === 404) return null
    assert.equal(response.status, 200, `${url}: HTTP ${response.status}`)
    const data = await response.json()
    assert.equal(data.name, pkg.name, "Unexpected package from npm")
    return data
  }

  async function verified() {
    const data = await lookup(version)
    if (!data) return false
    assert.equal(data.version, version, "Unexpected version from npm")
    assert.equal(data.dist?.integrity, integrity, `cc-stand@${version} integrity mismatch`)
    return true
  }

  if (await verified()) {
    return `cc-stand@${version} already published with identical bytes`
  }

  const latest = await lookup("latest")
  assert.match(latest?.version, stable, "Cannot verify the existing latest version")
  assert.ok(version.localeCompare(latest.version, "en", { numeric: true }) > 0,
    `Refusing to replace latest ${latest.version} with ${version}`)
  // Keep npm's own downgrade check by leaving --tag unset.
  await run(["publish", file, "--ignore-scripts", "--access", "public", `--registry=${registry}`])

  // A successful publish can take minutes to become visible. Only retry reads.
  for (let seconds = 0; seconds <= 180; seconds += 10) {
    if (seconds) await wait(10_000)
    if (await verified()) return `Verified cc-stand@${version} on npm`
  }
  throw new Error(`cc-stand@${version} still unavailable after publish. Re-run the failed job to verify.`)
}

if (import.meta.main) console.log(await publishRelease(process.argv[2], process.argv[3]))
