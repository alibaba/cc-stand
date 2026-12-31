import type { SurfaceSnapshot } from "./form"

// 列表与分享弹窗只读声明，避免为判断能否分享提前加载渲染器。
export function mcpApps(messages?: SurfaceSnapshot["messages"]) {
  const create = messages?.[0]?.createSurface as { components?: Record<string, unknown>[] } | undefined
  return Array.isArray(create?.components) ? create.components.filter(c => c?.component === "McpApp") : []
}

// 本机服务校验整张卡片的连接和资源只能使用同一个来源。
export function mcpOrigin(apps: Record<string, unknown>[]) {
  for (const app of apps) {
    const csp = app.csp as { connectDomains?: string[]; resourceDomains?: string[] } | undefined
    const origin = csp?.connectDomains?.[0] ?? csp?.resourceDomains?.[0]
    if (origin) return origin
  }
}
