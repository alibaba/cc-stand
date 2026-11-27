import assert from "node:assert/strict"
import { readFileSync } from "node:fs"
import { resolve } from "node:path"
import test from "node:test"

const webRoot = resolve(import.meta.dirname, "..")
const repoRoot = resolve(webRoot, "..")
const goTypesPath = resolve(repoRoot, "bridge/types.go")
const tsLabelsPath = resolve(webRoot, "src/lib/labels.ts")

// The "still needs the operator" predicate exists twice on purpose: once in Go
// (`bridge.InboxStatus.IsOpen()`, next to the status constants, used by
// `inbox list -open`) and once in TypeScript (`isOpenItem` in labels.ts, used by
// the console badge, sidebar counts and timeline navigation). P9 was exactly
// those two copies disagreeing about `pending_reply`.
//
// `bridge/types_open_status_test.go` pins the Go side: every declared status
// must take an explicit position in `openClass()`. Nothing pinned the pair, so
// adding a status and classifying it in Go while forgetting the TS mirror stayed
// green — the two sides only agreed by accident of both defaulting to "not a
// todo". This file closes that gap.
//
// Everything below is DERIVED from source, never restated: a hand-written status
// list here would drift the same way the two predicates did, and a guard whose
// own list is stale is worse than no guard because it reads as proof.

// Same declaration shape the Go guard scans, e.g.
//
//	StatusPendingReply InboxStatus = "pending_reply"
const declaredStatusRE = /^[ \t]*(Status\w+)\s+InboxStatus\s+=\s+"([^"]+)"/gm
// `openClass()` is the Go authority: `return true` marks an operator todo.
const openClassRE = /func \(s InboxStatus\) openClass\(\)[^{]*\{([\s\S]*?)\n\}/
const caseRE = /case ([^:]+):([\s\S]*?)(?=\n\s*case |\n\s*default:|$)/g
const returnTrueRE = /\breturn\s+true\b/
const isOpenItemRE = /export function isOpenItem\([^)]*\)[^{]*\{([\s\S]*?)\n\}/
const tsOpenStatusRE = /\.status\s*===\s*"([^"]+)"/g

// The declaration count the Go guard also asserts. Below it the regexp no longer
// matches the source shape, so every assertion downstream would pass vacuously.
const MIN_DECLARED_STATUSES = 8

function declaredStatuses() {
  const source = readFileSync(goTypesPath, "utf8")
  const byConst = new Map()
  for (const match of source.matchAll(declaredStatusRE)) {
    byConst.set(match[1], match[2])
  }
  assert.ok(
    byConst.size >= MIN_DECLARED_STATUSES,
    `found only ${byConst.size} InboxStatus declarations in bridge/types.go; ` +
      "the regexp no longer matches the source shape, so this guard would pass vacuously",
  )
  return byConst
}

// goOpenStatuses returns { open, classified } as status strings, both derived
// from openClass(): `open` from the cases that return true, `classified` from
// every status named in any case (the complement of `default`).
function goOpenStatuses(byConst) {
  const source = readFileSync(goTypesPath, "utf8")
  const fn = source.match(openClassRE)
  assert.ok(
    fn,
    "cannot find `func (s InboxStatus) openClass()` in bridge/types.go; " +
      "update this guard instead of deleting it",
  )
  const open = new Set()
  const classified = new Set()
  for (const clause of fn[1].matchAll(caseRE)) {
    const names = [...clause[1].matchAll(/Status\w+/g)].map((m) => m[0])
    assert.ok(
      names.length > 0,
      `case clause without any status constant in openClass(): ${clause[1].trim()}`,
    )
    for (const name of names) {
      const status = byConst.get(name)
      assert.ok(
        status,
        `openClass() references ${name}, which is not a declared InboxStatus`,
      )
      classified.add(status)
      if (returnTrueRE.test(clause[2])) open.add(status)
    }
  }
  assert.ok(
    open.size > 0,
    "openClass() classifies nothing as open; this guard would pass vacuously",
  )
  return { open, classified }
}

function tsOpenStatuses() {
  const source = readFileSync(tsLabelsPath, "utf8")
  const fn = source.match(isOpenItemRE)
  assert.ok(
    fn,
    "cannot find `export function isOpenItem(...)` in web/src/lib/labels.ts; " +
      "update this guard instead of deleting it",
  )
  const open = new Set([...fn[1].matchAll(tsOpenStatusRE)].map((m) => m[1]))
  assert.ok(
    open.size > 0,
    "isOpenItem() no longer exposes a derivable status whitelist (an exclusion " +
      "chain would silently make every unknown status a todo, which is the " +
      "pre-P9 shape); update this guard to the new form instead of deleting it",
  )
  return { open, body: fn[1] }
}

test("inbox status declarations are scanned, not restated", () => {
  const byConst = declaredStatuses()
  // Spot-check that the scan really reads the declarations rather than matching
  // something else that happens to occur eight times.
  assert.equal(byConst.get("StatusPendingReply"), "pending_reply")
  assert.equal(byConst.get("StatusDraft"), "draft")
})

test("Go openClass and TS isOpenItem agree on the operator-todo set", () => {
  const byConst = declaredStatuses()
  const go = goOpenStatuses(byConst)
  const ts = tsOpenStatuses()

  // Every declared status must be classified explicitly on the Go side, so a new
  // status cannot ride the conservative default into a silent disagreement.
  const unclassified = [...byConst.values()].filter((s) => !go.classified.has(s))
  assert.deepEqual(
    unclassified,
    [],
    "these InboxStatus values are not classified in openClass(): " +
      unclassified.join(", "),
  )

  // Every status the TS side calls open must exist in Go, catching typos that a
  // set comparison alone would report as a confusing two-sided difference.
  const unknownToGo = [...ts.open].filter((s) => ![...byConst.values()].includes(s))
  assert.deepEqual(
    unknownToGo,
    [],
    "isOpenItem() whitelists statuses bridge/types.go does not declare: " +
      unknownToGo.join(", "),
  )

  assert.deepEqual(
    [...ts.open].sort(),
    [...go.open].sort(),
    "isOpenItem() (web/src/lib/labels.ts) and InboxStatus.openClass() " +
      "(bridge/types.go) disagree about which statuses wait on the operator; " +
      "change both in the same commit",
  )
})

test("both sides document the guard that pins them", () => {
  // The reviewer's point was a comment promising a guard that did not exist. A
  // pointer that outlives the mechanism is the same failure one level up, so the
  // pointers are asserted too.
  const ts = readFileSync(tsLabelsPath, "utf8")
  assert.match(
    ts,
    /inbox-status-parity\.test\.mjs/,
    "labels.ts must name the parity guard, so the TS mirror is discoverable from the predicate",
  )
  assert.match(
    ts,
    /bridge\.InboxStatus\.IsOpen\(\)|bridge\/types\.go/,
    "labels.ts must point at the Go authority",
  )
  const go = readFileSync(goTypesPath, "utf8")
  assert.match(
    go,
    /web\/src\/lib\/labels\.ts/,
    "bridge/types.go must point at the TypeScript mirror",
  )
  assert.match(
    go,
    /inbox-status-parity\.test\.mjs/,
    "bridge/types.go must name the parity guard next to the Go-side exhaustiveness guard",
  )
})
