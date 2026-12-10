import type { DWSStatusResponse } from "@/types/api"

export function isDwsHealthy(status?: DWSStatusResponse): boolean {
  return isDwsCoreHealthy(status)
    && status?.authorization?.all_granted === true
}

export function isDwsCoreHealthy(status?: DWSStatusResponse): boolean {
  return !!status?.installed
    && !!status.authenticated
    && !!status.version_ok
    && !!status.self_ok
    && !status.self_degraded
}

// dwsRepairLabel 是 DWS 本体不可用时刷新入口的标签（安装/升级/登录引导）。
// v2.2 起修复结果只在弹窗里反馈，不再有 toast 文案助手。
export function dwsRepairLabel(status?: DWSStatusResponse): string {
  return status?.installed && !status.version_ok ? "升级并修复" : "修复连接"
}
