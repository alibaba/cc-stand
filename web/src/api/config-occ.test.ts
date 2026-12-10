import { beforeEach, describe, expect, it } from "vitest"
import {
  adoptLatestConfig,
  getConfigConflict,
  getConfigEtag,
  hasConfigConflict,
  reapplyDraftConfig,
  recordConfigConflict,
  recordConfigRead,
  recordConfigSaved,
  resetConfigVersion,
  resolveConfigConflict,
} from "./config-occ"
import type { Config } from "@/types/api"

function makeConfig(tag: string): Config {
  return {
    runtime: { tag },
    agents: {},
    platforms: {},
    subscriptions: [],
    notifications: {
      enabled: false,
      reply_sent: false,
      draft_ready: false,
      execution_done: false,
      failed: false,
      agent_notify: false,
    },
  }
}

describe("config OCC state", () => {
  beforeEach(() => {
    resetConfigVersion()
    resolveConfigConflict()
  })

  it("stores the ETag from reads and ignores missing headers", () => {
    expect(getConfigEtag()).toBeNull()
    recordConfigRead(makeConfig("a"), '"v1"')
    expect(getConfigEtag()).toBe('"v1"')
    recordConfigRead(makeConfig("b"), null)
    expect(getConfigEtag()).toBe('"v1"')
  })

  it("advances the ETag after a successful save and clears pending conflicts", () => {
    recordConfigConflict({
      message: "changed",
      latest: makeConfig("server"),
      latestEtag: '"v9"',
      pending: makeConfig("draft"),
    })
    recordConfigSaved(makeConfig("saved"), '"v10"')
    expect(getConfigEtag()).toBe('"v10"')
    expect(hasConfigConflict()).toBe(false)
  })

  it("records the conflict snapshot and keeps the local draft as pending", () => {
    recordConfigRead(makeConfig("base"), '"v1"')
    recordConfigConflict({
      message: "config changed",
      latest: makeConfig("server"),
      latestEtag: '"v5"',
      pending: makeConfig("draft"),
    })
    const conflict = getConfigConflict()
    expect(conflict?.latest).toEqual(makeConfig("server"))
    expect(conflict?.pending).toEqual(makeConfig("draft"))
    expect(conflict?.latestEtag).toBe('"v5"')
    // 冲突时直接把版本基线推进到最新，供裁决后重新保存使用
    expect(getConfigEtag()).toBe('"v5"')
  })

  it("adoptLatestConfig returns the latest snapshot and clears the conflict", () => {
    recordConfigConflict({
      message: "changed",
      latest: makeConfig("server"),
      latestEtag: '"v5"',
      pending: makeConfig("draft"),
    })
    const adopted = adoptLatestConfig()
    expect(adopted?.config).toEqual(makeConfig("server"))
    expect(adopted?.etag).toBe('"v5"')
    expect(hasConfigConflict()).toBe(false)
    expect(adoptLatestConfig()).toBeNull()
  })

  it("reapplyDraftConfig returns the pending draft with the latest ETag", () => {
    recordConfigConflict({
      message: "changed",
      latest: makeConfig("server"),
      latestEtag: '"v5"',
      pending: makeConfig("draft"),
    })
    const reapplied = reapplyDraftConfig()
    expect(reapplied?.draft).toEqual(makeConfig("draft"))
    expect(reapplied?.etag).toBe('"v5"')
    expect(getConfigEtag()).toBe('"v5"')
    expect(hasConfigConflict()).toBe(false)
    expect(reapplyDraftConfig()).toBeNull()
  })

  it("resetConfigVersion drops the ETag baseline and any pending conflict", () => {
    recordConfigRead(makeConfig("base"), '"v1"')
    recordConfigConflict({
      message: "changed",
      latest: null,
      latestEtag: null,
      pending: makeConfig("draft"),
    })
    resetConfigVersion()
    expect(getConfigEtag()).toBeNull()
    expect(hasConfigConflict()).toBe(false)
  })
})
