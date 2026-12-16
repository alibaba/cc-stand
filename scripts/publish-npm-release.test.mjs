import assert from "node:assert/strict"
import { execFileSync } from "node:child_process"
import { createHash } from "node:crypto"
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs"
import { tmpdir } from "node:os"
import { join } from "node:path"
import test from "node:test"
import { publishRelease } from "./publish-npm-release.mjs"

const registry = "https://registry.npmjs.org/"
const latest = { name: "cc-stand", version: "3.9.0" }

function fixture(t, fields = {}) {
  const dir = mkdtempSync(join(tmpdir(), "cc-stand-npm-"))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const pkg = { name: "cc-stand", version: "3.10.0", repository: { url: "https://github.com/alibaba/cc-stand.git" }, ...fields }
  const file = join(dir, "cc-stand-3.10.0.tgz")
  mkdirSync(join(dir, "package"))
  writeFileSync(join(dir, "package/package.json"), JSON.stringify(pkg))
  execFileSync("tar", ["-czf", file, "-C", dir, "package"])
  const integrity = "sha512-" + createHash("sha512").update(readFileSync(file)).digest("base64")
  const published = { ...pkg, dist: { integrity } }
  const calls = []
  const requests = []
  const release = (responses, tag = "v3.10.0", run = args => calls.push(args)) => publishRelease(tag, dir, {
    request: async url => {
      requests.push(url)
      const next = responses.shift()
      if (next instanceof Error) throw next
      assert.ok(next, "Unexpected registry request")
      return typeof next === "number" ? new Response(null, { status: next }) : Response.json(next)
    },
    run,
    wait: async () => {},
  })
  return { file, published, calls, requests, release }
}

test("publishes the exact stable tarball once and waits for matching npm integrity", async t => {
  const { release, published, file, requests, calls } = fixture(t)
  await release([404, latest, 404, published])
  assert.deepEqual(requests, ["3.10.0", "latest", "3.10.0", "3.10.0"].map(ref => `${registry}cc-stand/${ref}`))
  assert.deepEqual(calls, [["publish", file, "--ignore-scripts", "--access", "public", `--registry=${registry}`]])
})

test("existing versions are idempotent only when bytes match", async t => {
  const { release, published, calls } = fixture(t)
  await release([published])
  await assert.rejects(release([{ ...published, dist: { integrity: "different" } }]), /integrity mismatch/)
  assert.deepEqual(calls, [])
})

test("rejects prereleases, invalid tags and unexpected tarball metadata before registry access", async t => {
  const { release, requests } = fixture(t)
  for (const tag of ["3.10.0", "v3.10.0-rc.1", "v3.10.0+build", "v3.010.0"]) {
    await assert.rejects(release([], tag), /stable/)
  }
  assert.deepEqual(requests, [])
  for (const fields of [{ name: "@alibaba/cc-stand" }, { version: "3.9.0" },
    { repository: { url: "https://github.com/example/cc-stand.git" } }, { publishConfig: { tag: "next" } }]) {
    const invalid = fixture(t, fields)
    await assert.rejects(invalid.release([]), /Unexpected|mismatch/)
    assert.deepEqual(invalid.requests, [])
  }
})

test("registry failures, missing latest and downgrades never authorize publication", async t => {
  const { release, calls } = fixture(t)
  for (const responses of [[401], [403], [500], [new Error("offline")], [404, 404], [404, 503],
    [404, { ...latest, version: "3.11.0" }], [404, { ...latest, version: "3.10.0" }]]) {
    await assert.rejects(release(responses), /HTTP|offline|latest/)
  }
  assert.deepEqual(calls, [])
})

test("post-publish integrity mismatch and prolonged 404 fail without a second publish", async t => {
  const { release, calls, published } = fixture(t)
  await assert.rejects(release([404, latest, { ...published, dist: {} }]), /integrity mismatch/)
  assert.equal(calls.length, 1)
  await assert.rejects(release([404, latest, ...Array(30).fill(404)]), /still unavailable/)
  assert.equal(calls.length, 2)
})

test("a failed npm command stops immediately", async t => {
  const { release, requests } = fixture(t)
  await assert.rejects(release([404, latest], "v3.10.0", () => {
    throw new Error("publish failed")
  }), /publish failed/)
  assert.equal(requests.length, 2)
})
