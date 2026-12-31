import { useState, type ReactNode } from "react"
import { MCP_CATALOG_ID } from "@a2ui/catalog-mcp"
import { z } from "zod"
import { Button } from "@/components/ui/button"
import { mcpApps, mcpOrigin } from "./mcp"
import { describeForm, type SurfaceSnapshot } from "./form"

// 分享地址由他人提供，不能假定对端也执行了 cc-stand 的公开字段校验。
// 只接受固定文档，避免获准后通过模型绑定把脚本换成另一份。
const sharedApp = z.object({
  id: z.string(),
  component: z.literal("McpApp"),
  "@catalogId": z.literal(MCP_CATALOG_ID),
  title: z.string().optional(),
  htmlContent: z.string().min(1),
  data: z.object({ paths: z.record(z.string()) }).strict().optional(),
}).strict()

function canRunSharedApps(apps: Record<string, unknown>[], snapshot: SurfaceSnapshot) {
  const parsed = sharedApp.array().safeParse(apps)
  if (!parsed.success) return false
  try {
    const paths = new Set(describeForm(snapshot.messages).fields.filter(field => !field.hidden).map(field => field.path))
    return parsed.data.every(app => {
      const entries = Object.entries(app.data?.paths ?? {})
      return new Set(entries.map(([, path]) => path)).size === entries.length &&
        entries.every(([key, path]) => key && !["toolInput", "toolResult", "modelContext"].includes(key) &&
          path.startsWith("/") && path !== "/" && paths.has(path))
    })
  } catch {
    return false
  }
}

export function McpAppGate({ snapshot, guest, session, children }: {
  snapshot: SurfaceSnapshot
  guest: boolean
  session?: string
  children: (session?: string) => ReactNode
}) {
  const apps = mcpApps(snapshot.messages)
  if (!apps.length) return children(session)

  if (guest && !canRunSharedApps(apps, snapshot)) {
    return <p role="alert" className="text-sm text-text-secondary">此共享应用请求了不支持的权限或数据，已停止加载。</p>
  }

  const origin = mcpOrigin(apps)
  if (!guest && !origin) return children(session)

  // 两个窗格只有在确认相同代码、来源和绑定时才能共用处理器，避免一处确认让另一处静默换页。
  const key = JSON.stringify([session, snapshot.instance_id, apps])
  return <RunApp key={key} origin={origin}>{children(session && key)}</RunApp>
}

function RunApp({ origin, children }: { origin?: string; children: ReactNode }) {
  const [accepted, setAccepted] = useState(false)
  if (accepted) return children
  return <div className="flex flex-wrap items-center gap-3">
    <p className="min-w-0 flex-1 basis-48 text-sm text-text-secondary">
      {origin ? <>此应用会连接 <bdi className="font-medium text-text-primary">{origin}</bdi>。</> :
        "分享人提供的应用包含脚本。仅在信任分享人时运行。"}
    </p>
    <Button type="button" size="sm" onClick={() => setAccepted(true)}>运行应用</Button>
  </div>
}
