import { describe, expect, it } from "vitest"
import { dwsRepairLabel, isDwsCoreHealthy, isDwsHealthy } from "@/lib/dws-health"
import type { DWSStatusResponse } from "@/types/api"

const oldDws: DWSStatusResponse = {
  installed: true,
  bin: "/tmp/dws",
  authenticated: true,
  version_ok: false,
  minimum_version: "1.0.55",
  self_ok: true,
  authorization: {
    state: "all_granted",
    all_granted: true,
    profile_count: 1,
    pending_count: 0,
    blocked_count: 0,
    login: "ready",
    organization_policy: "allowed",
    application_permission: "ready",
    behavior_authorization: "granted",
  },
  install_command: "install",
  login_command: "login",
}

describe("DWS health and repair labels", () => {
  it("treats an authenticated old version as unhealthy and labels the upgrade path", () => {
    expect(isDwsHealthy(oldDws)).toBe(false)
    // v2.2：入口统一为「刷新连接」，禁词「一键修复」不再出现。
    expect(dwsRepairLabel(oldDws)).toBe("升级并修复")
  })

  it("labels the generic repair path without the banned one-click wording", () => {
    expect(dwsRepairLabel({ ...oldDws, version_ok: true, self_ok: false })).toBe("修复连接")
    expect(dwsRepairLabel(undefined)).toBe("修复连接")
  })

  it("keeps core connectivity healthy but marks partial behavior authorization as degraded", () => {
    const partial = {
      ...oldDws,
      version_ok: true,
      authorization: {
        ...oldDws.authorization!,
        state: "partial" as const,
        all_granted: false,
        pending_count: 1,
        behavior_authorization: "partial" as const,
      },
    }
    expect(isDwsCoreHealthy(partial)).toBe(true)
    expect(isDwsHealthy(partial)).toBe(false)
  })
})
